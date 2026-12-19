// SPDX-License-Identifier: Apache-2.0

package lab

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"
	"unsafe"

	"golang.org/x/sys/unix"

	"github.com/spin-stack/machine/internal/build"
	"github.com/spin-stack/machine/machine"
)

// machineSpin is the machine a spin host boots a shirudo workspace on, made by a released spin's
// own code (versions.yaml's spin) and booted with the tree's release: the goal is measured on it
// (spin-stack/machine#1148). Nothing of it is written here. spin's runner makes the machine a
// start makes - vminitd's initrd with shirudo and its bootstrap in front, the Spec in the
// canonical shape, the TPM it enrolls - and asks the guest to hand off as a start does (spin's
// `runner lab`); spin's control plane makes the shirudo bootstrap and root extension a first
// installation's control plane makes (`controlplane lab-shirudo`); the supervisor's extension is
// spin's own. The lab boots spin's Spec as it is, in one launch as a start's (Measurement.Boot), and gives
// only what is each launch's own. It stands in for what needs spin's host or control plane
// (spinSupervisor). With nic=true the machine has a workspace's NIC, on a TAP in a namespace of the
// lab's (spinNet, #1150); without it, none.
const machineSpin = "spin"

// Spin is a released spin, unpacked: what makes machineSpin.
type Spin struct {
	// Version is versions.yaml's, the tag and file it was fetched as.
	Version string
	// Dir is where its tarball (release.SpinTarball) was unpacked.
	Dir string
}

// Runner is spin's runner, which needs CAP_NET_BIND_SERVICE: a handoff is dialled from a reserved
// port, the only one vminitd answers.
func (s *Spin) Runner() string {
	return filepath.Join(s.Dir, "usr", "libexec", "spin-stack", "spin-runner")
}

// ControlPlane is spin's control plane.
func (s *Spin) ControlPlane() string {
	return filepath.Join(s.Dir, "usr", "local", "bin", "controlplane")
}

// Supervisor is spin's supervisor's extension.
func (s *Spin) Supervisor() string {
	return filepath.Join(s.Dir, "usr", "share", "spin-stack", "spin-supervisor.qcow2")
}

// spinMachine is a tree's machineSpin, made by spin for one experiment: what spin's runner wrote
// (spin's vmm.LabMachine), which the lab boots as it is (Measurement.Boot).
type spinMachine struct {
	Guest string
	Spec  machine.Spec
	Root  string
	// Extensions are attached before the boot, in order, as a start attaches them.
	Extensions []struct{ Serial, Path string }
	// Checkpoint is what spin records of the machine beside a checkpoint's state, from spin
	// v20261219.01 on. A boot takes nothing from it, and a resume as spin's would (#1152).
	Checkpoint json.RawMessage

	plan string
	// dir is where it was made, its sealed extensions mounted there until the experiment ends.
	dir string
	// spec is Spec, written for spin-machine boot --spec.
	spec string
	// tpm is the TPM spin's runner enrolled for the machine, which each boot is given a copy of.
	tpm string
	// net is the namespace a machine with a NIC is made and booted in, and tap the TAP in it
	// spin's runner read the NIC from; with no NIC, nil and none.
	net *spinNet
	tap string
}

// spinSupervisor stands for spin's supervisor's binary in its own extension, every unit of which
// is spin's: the daemon cannot run here, as it fetches its run's credentials from the runner's
// metadata service and dials the control plane before it forwards a port. As the daemon it does
// what spin's does before a login: installs the user CA, which touches no service
// since spin v20261219.01 (internal/guest/supervisor/handler/userca.go: sshd reads it at each
// authentication), then lets the login in. spin's forwarder listens on
// vsock ForwardPort with a port-forward header and holds port 22 until the CA arrives; this one
// listens on vsock port 22 itself (#1153). The credentials' oneshot ends at once. Everything else - growing the root, the reclaimer, an
// extension attached - is the real binary's, which runs under another name.
const spinSupervisor = `#!/bin/sh
case "$1" in
bootstrap) exit 0 ;;
"") exec /usr/bin/socat VSOCK-LISTEN:22,fork,reuseaddr TCP:127.0.0.1:22,nodelay ;;
*) exec /run/spin-stack/supervisor/bin/spin-supervisor.real "$@" ;;
esac
`

// makeSpin makes t's spin machine in dir with spin: the shirudo bootstrap and root extension by
// spin's control plane (as root only for the key's locked memory and the tree's tools in its unit,
// run as the caller), spin's supervisor extension with spinSupervisor in place of its binary, and
// the machine by spin's runner, which the tree's spin-machine is asked whether it boots as it is.
// mutate-lane: TestEveryProbeMeasuresATree
func (t *Tree) makeSpin(ctx context.Context, spin *Spin, dir string, o Options, log io.Writer) (_ *spinMachine, err error) {
	t0 := time.Now()
	// A run before this one left its machine here, its extensions read-only and maybe still on
	// their filesystem.
	unmountSealed(dir)
	if err := os.RemoveAll(dir); err != nil {
		return nil, fmt.Errorf("clearing %s: %w", dir, err)
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return nil, fmt.Errorf("making %s: %w", dir, err)
	}
	sealed, err := mountSealed(t, dir)
	if err != nil {
		return nil, err
	}
	defer func() {
		if err != nil {
			unmountSealed(dir)
		}
	}()
	keys := "spin-lab-" + strconv.Itoa(os.Getpid()) + "-" + strconv.FormatInt(time.Now().UnixNano(), 36)
	// The control plane's signer runs the gen scripts with a PATH of its own: the release's tools,
	// then the host's /usr/sbin and /usr/bin, where a spin host's image keeps what they run. Two of
	// a bench host's tools fail them, so the tree's own stand in, and nothing is written to the host.
	// The tree's e2fsprogs is bound over the host's, with the mke2fs.conf its mkfs.ext4 reads: a spin
	// host's is 1.47.4, as the tree's is, and a bench host's 1.47.0 is one shirudo-gen-image refuses
	// (lab.yml 49821435475). The llvm-strip of the tree's operator half, which shirudo-gen-runtime
	// runs and a bench host has none of (lab.yml 49824187813), is added to /usr by a system
	// extension that adds nothing else: an extension's usr/sbin hides a /usr/sbin linked to bin.
	ext := filepath.Join(dir, "spin-host")
	strip := filepath.Join(ext, "usr", "bin", "llvm-strip")
	about := filepath.Join(ext, "usr", "lib", "extension-release.d", "extension-release.spin-host")
	if err := errors.Join(os.MkdirAll(filepath.Dir(strip), 0o755), os.MkdirAll(filepath.Dir(about), 0o755),
		os.WriteFile(about, []byte("ID=_any\n"), 0o644), //nolint:gosec // systemd reads it, as any extension's
		os.Symlink(filepath.Join(t.Dir, build.ShirudoOperator, filepath.Dir(build.ShirudoClang), "llvm-strip"), strip)); err != nil {
		return nil, fmt.Errorf("making the control plane's extension: %w", err)
	}
	if err := run("sudo", "systemd-run", "--quiet", "--wait", "--pipe", "--collect",
		"--uid="+strconv.Itoa(os.Getuid()), "--gid="+strconv.Itoa(os.Getgid()),
		"-p", "LimitMEMLOCK=infinity", "-p", "RuntimeDirectory="+keys,
		"-p", "BindReadOnlyPaths="+filepath.Join(t.Dir, "bin", "mkfs.ext4")+":/usr/sbin/mkfs.ext4",
		"-p", "BindReadOnlyPaths="+filepath.Join(t.Dir, "bin", "debugfs")+":/usr/sbin/debugfs",
		"-p", "BindReadOnlyPaths="+filepath.Join(t.Dir, "e2fsprogs", "mke2fs.conf")+":/etc/mke2fs.conf",
		"-p", "ExtensionDirectories="+ext,
		spin.ControlPlane(), "lab-shirudo", "--machine", t.Dir, "--keys", "/run/"+keys, "--out", dir); err != nil {
		return nil, fmt.Errorf("spin's control plane making the shirudo bootstrap: %w", err)
	}
	supervisor, err := standInSupervisor(t, spin, dir)
	if err != nil {
		return nil, err
	}
	if supervisor, err = sealExtension(supervisor, sealed); err != nil {
		return nil, err
	}
	shirudo, err := sealExtension(filepath.Join(dir, "shirudo.qcow2"), sealed)
	if err != nil {
		return nil, err
	}
	plan := filepath.Join(dir, "plan.json")
	runner := []string{spin.Runner(), "lab", "machine", "--machine", t.Dir, "--state", filepath.Join(dir, "state"),
		"--guest", machineShirudo, "--root", t.Rootfs(), "--supervisor", supervisor,
		"--shirudo-bootstrap", filepath.Join(dir, "bootstrap.pb"), "--shirudo-extension", shirudo}
	var net *spinNet
	var tap string
	if o.Bool("nic") {
		if net, tap, err = spinNIC(); err != nil {
			return nil, err
		}
		defer func() {
			if err != nil {
				net.close()
			}
		}()
		runner = net.in(append(runner, "--tap", tap)...)
	}
	out, err := exec.CommandContext(ctx, runner[0], runner[1:]...).Output() //nolint:gosec // spin's runner, as the lab runs it
	if err != nil {
		return nil, fmt.Errorf("spin's runner making the machine: %w: %s", err, stderrOf(err))
	}
	if err := os.WriteFile(plan, out, 0o644); err != nil { //nolint:gosec // the machine, for a person to read
		return nil, fmt.Errorf("keeping spin's machine: %w", err)
	}
	sm, err := readSpinMachine(out)
	if err != nil {
		return nil, err
	}
	sm.plan, sm.dir, sm.spec, sm.net, sm.tap = plan, dir, filepath.Join(dir, "spec.json"), net, tap
	if err := writeJSON(sm.spec, sm.Spec); err != nil {
		return nil, err
	}
	// The tree's spin-machine says now, from the same flags a boot gives, whether it boots spin's
	// machine as spin made it: one that cannot read the Spec, or a tree's or a run's flag that
	// would change the machine, is refused before anything is measured.
	if err := checkShape(sm, o); err != nil {
		return nil, fmt.Errorf("spin %s's machine: %w", spin.Version, err)
	}
	for _, f := range append(o.Fields("flags"), t.Manifest.Boot...) {
		if f == "--append" || strings.HasPrefix(f, "--append=") {
			return nil, fmt.Errorf("spin %s's machine: a tree's parameters are its --append, and the tree or the run gives another", spin.Version)
		}
	}
	if out, err := exec.Command(t.SpinMachine(), sm.checkArgs(t, o, dir)...).CombinedOutput(); err != nil {
		return nil, fmt.Errorf("spin %s's machine: the tree's spin-machine would not boot it: %w: %s", spin.Version, err, bytes.TrimSpace(out))
	}
	// A start enrolls its workspace's TPM before it launches the machine: spin's runner did, making
	// the machine, and each boot gets a copy of it, a new workspace's.
	if sm.tpm, err = spinTPM(spin, t, filepath.Join(dir, "state")); err != nil {
		return nil, err
	}
	sum, err := build.FileSHA256(sm.Spec.Initrd)
	if err != nil {
		return nil, err
	}
	t.Manifest.Spin = &Part{Source: "made by spin " + spin.Version, SHA256: sum}
	_, _ = fmt.Fprintf(log, "%s: its spin machine made by spin %s in %v\n", t.Name(), spin.Version, time.Since(t0).Round(time.Second))
	return sm, nil
}

// spinNIC is the namespace a spin machine with a NIC is made and booted in, and the TAP in it
// spin's runner reads the NIC from.
// mutate-lane: TestSpinsMachineHasANICInANamespaceOfTheLabs, which makes a namespace
func spinNIC() (*spinNet, string, error) {
	mtu, err := uplinkMTU("/")
	if err != nil {
		return nil, "", err
	}
	net, err := newSpinNet(mtu)
	if err != nil {
		return nil, "", err
	}
	tap, err := net.tap()
	if err != nil {
		net.close()
		return nil, "", err
	}
	return net, tap, nil
}

// readSpinMachine is the machine spin's runner wrote, refused when it says anything the lab's
// machine.Spec has no field for: a field spin sets that the lab cannot read is one it would not
// boot.
func readSpinMachine(b []byte) (*spinMachine, error) {
	d := json.NewDecoder(bytes.NewReader(b))
	d.DisallowUnknownFields()
	var sm spinMachine
	if err := d.Decode(&sm); err != nil {
		return nil, fmt.Errorf("reading spin's machine: %w", err)
	}
	if sm.Guest != machineShirudo {
		return nil, fmt.Errorf("spin made a %q machine, not a shirudo one", sm.Guest)
	}
	return &sm, nil
}

// stderrOf is what a command that failed said on stderr.
func stderrOf(err error) string {
	if ee, ok := err.(*exec.ExitError); ok { //nolint:errorlint // Output returns it unwrapped
		return strings.TrimSpace(string(ee.Stderr))
	}
	return ""
}

// standInSupervisor is spin's supervisor's extension with spinSupervisor in place of its binary,
// the binary kept beside it: made raw with the tree's qemu-img and debugfs, and read-only, as
// spin's runner hands an extension.
func standInSupervisor(t *Tree, spin *Spin, dir string) (string, error) {
	raw, script := filepath.Join(dir, "supervisor.raw"), filepath.Join(dir, "spin-supervisor")
	defer func() { _ = os.Remove(raw) }()
	if err := run(t.QEMUImg(), "convert", "-O", "raw", spin.Supervisor(), raw); err != nil {
		return "", err
	}
	if err := os.WriteFile(script, []byte(spinSupervisor), 0o755); err != nil { //nolint:gosec // a program, for the guest to run
		return "", fmt.Errorf("writing the supervisor's stand-in: %w", err)
	}
	cmds := filepath.Join(dir, "supervisor.debugfs")
	if err := os.WriteFile(cmds, []byte("ln /bin/spin-supervisor /bin/spin-supervisor.real\nunlink /bin/spin-supervisor\n"+
		"write "+script+" /bin/spin-supervisor\nsif /bin/spin-supervisor mode 0100755\n"+
		"sif /bin/spin-supervisor uid 0\nsif /bin/spin-supervisor gid 0\n"), 0o600); err != nil {
		return "", fmt.Errorf("writing debugfs's commands: %w", err)
	}
	if err := run(filepath.Join(t.Dir, "bin", "debugfs"), "-w", "-f", cmds, raw); err != nil {
		return "", err
	}
	if err := run(filepath.Join(t.Dir, "bin", "e2fsck"), "-fn", raw); err != nil {
		return "", fmt.Errorf("the supervisor's extension with its stand-in: %w", err)
	}
	ext := filepath.Join(dir, "supervisor.qcow2")
	if err := run(t.QEMUImg(), "convert", "-f", "raw", "-O", "qcow2", raw, ext); err != nil {
		return "", err
	}
	return ext, os.Chmod(ext, 0o444)
}

// sealedSize is the filesystem the sealed extensions are on: the supervisor's and shirudo's, tens
// of MiB each, in a sparse file.
const sealedSize = 1 << 30

// mountSealed mounts at dir/sealed a filesystem that measures by fs-verity, owned by the caller,
// for the extensions spin's runner is handed (sealExtension): an ext4 in dir/sealed.img made with
// the tree's mkfs.ext4. A bench host's scratch has no fs-verity (lab.yml 50189641138), and a spin
// host's does.
func mountSealed(t *Tree, dir string) (string, error) {
	img, mnt := filepath.Join(dir, "sealed.img"), filepath.Join(dir, "sealed")
	f, err := os.Create(img)
	if err != nil {
		return "", err
	}
	err = errors.Join(f.Truncate(sealedSize), f.Close(), os.Mkdir(mnt, 0o755))
	if err != nil {
		return "", fmt.Errorf("making the sealed extensions' filesystem: %w", err)
	}
	if err := run(filepath.Join(t.Dir, "bin", "mkfs.ext4"), "-q", "-O", "verity",
		"-E", "root_owner="+strconv.Itoa(os.Getuid())+":"+strconv.Itoa(os.Getgid()), img); err != nil {
		return "", err
	}
	if err := run("sudo", "mount", "-o", "loop", img, mnt); err != nil {
		return "", err
	}
	return mnt, nil
}

// unmountSealed unmounts dir's sealed extensions' filesystem, if dir has one; umount says nothing
// of one that is not mounted.
func unmountSealed(dir string) {
	mnt := filepath.Join(dir, "sealed")
	if _, err := os.Stat(mnt); err != nil {
		return
	}
	_ = run("sudo", "umount", "-q", mnt) // a filesystem left mounted is only space, freed with the host
}

// sealExtension moves the extension file at path into sealed and makes it what a host hands spin's
// runner: read-only, which `runner lab machine` requires of an extension, and measured by fs-verity,
// the digest `runner lab handoff` claims the launch with (spin-stack/spin#3484). It returns where
// the extension is now.
func sealExtension(path, sealed string) (string, error) {
	to := filepath.Join(sealed, filepath.Base(path))
	if err := errors.Join(copyFile(path, to), os.Remove(path)); err != nil {
		return "", fmt.Errorf("sealing the extension %s: %w", path, err)
	}
	// fs-verity is turned on by one who may write the file, so before it is made read-only.
	if err := enableVerity(to); err != nil {
		return "", fmt.Errorf("measuring the extension %s by fs-verity, which spin's handoff claims it by: %w", to, err)
	}
	if err := os.Chmod(to, 0o444); err != nil {
		return "", fmt.Errorf("making the extension %s read-only: %w", to, err)
	}
	return to, nil
}

// copyFile copies the file at from to a new file at to.
func copyFile(from, to string) error {
	in, err := os.Open(from)
	if err != nil {
		return err
	}
	defer func() { _ = in.Close() }()
	out, err := os.OpenFile(to, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o644)
	if err != nil {
		return err
	}
	_, err = io.Copy(out, in)
	return errors.Join(err, out.Close())
}

// enableVerity turns fs-verity on for the file at path, SHA-256 over 4 KiB blocks as `fsverity
// enable` does by default; a file that has it already is left as it is. A test whose scratch is a
// tmpfs, which has no fs-verity, records what it is asked instead.
var enableVerity = func(path string) error {
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer func() { _ = f.Close() }()
	arg := unix.FsverityEnableArg{Version: 1, Hash_algorithm: unix.FS_VERITY_HASH_ALG_SHA256, Block_size: 4096}
	_, _, errno := unix.Syscall(unix.SYS_IOCTL, f.Fd(), unix.FS_IOC_ENABLE_VERITY, uintptr(unsafe.Pointer(&arg))) //nolint:gosec // the ioctl's argument, as the kernel takes it
	if errno != 0 && errno != unix.EEXIST {
		return errno
	}
	return nil
}

// checkShape is an error unless the run's shape options are the shape spin made the machine in:
// the result names the shape it was taken in, and spin's is the one booted.
func checkShape(sm *spinMachine, o Options) error {
	s := sm.Spec
	var why []string
	for name, v := range map[string]int{"cpus": s.BootCPUs, "max-cpus": s.MaxCPUs, "memory": s.Memory.BaseMB,
		"max-memory": s.Memory.CeilingMB, "hotplug-disks": s.HotplugDisks} {
		if o.Int(name) != v {
			why = append(why, fmt.Sprintf("the run's %s is %d, and spin boots %d", name, o.Int(name), v))
		}
	}
	if len(why) > 0 {
		slices.Sort(why)
		return errors.New(strings.Join(why, "; "))
	}
	return nil
}

// bootArgs are spin-machine boot's arguments for sm on tree t with options o: spin's Spec as it is,
// its root bound at overlay and its extensions attached, and only what is each launch's own given
// here - its TPM's state, monitor and context id - with the tree's own kernel parameters after
// spin's. The probe's flags, the run's and the tree's come after them; spin-machine refuses any
// that would change the machine.
func (sm *spinMachine) bootArgs(t *Tree, o Options, overlay, tpm, qmp string, cid uint32, extra ...string) []string {
	args := []string{"boot", "--spec", sm.spec, "--release", t.Dir, "--disk", overlay, "--disk-serial", sm.Root,
		"--tpm", tpm, "--qmp", qmp, "--vsock-cid", strconv.FormatUint(uint64(cid), 10)}
	for _, e := range sm.Extensions {
		args = append(args, "--extension", e.Serial+"="+e.Path)
	}
	if a := strings.TrimSpace(t.Manifest.Append); a != "" {
		args = append(args, "--append", a)
	}
	return append(append(append(args, extra...), o.Fields("flags")...), t.Manifest.Boot...)
}

// checkArgs are spin-machine args's arguments for the command line a boot of sm on tree t with
// options o would run, which boots nothing: what makeSpin asks before anything is measured.
func (sm *spinMachine) checkArgs(t *Tree, o Options, dir string) []string {
	var tap []string
	if sm.tap != "" {
		tap = []string{"--tap", sm.tap}
	}
	return append([]string{"args"}, sm.bootArgs(t, o, t.Rootfs(), "-", filepath.Join(dir, "check.qmp"), 3, tap...)[1:]...)
}

// spinNeeds are the commands and flags a boot of machineSpin runs.
var spinNeeds = []Need{{"boot", "spec"}, {"boot", "extension"}, {"boot", "release"}, {"boot", "disk"},
	{"boot", "disk-serial"}, {"boot", "tpm"}, {"boot", "qmp"}, {"boot", "vsock-cid"}, {"boot", "console"},
	{"boot", "append"}, {"args", "spec"}}

// spinNICNeeds are what a boot of machineSpin with a NIC runs besides.
var spinNICNeeds = []Need{{"boot", "tap"}, {"args", "tap"}}

// spinTPM is the TPM spin's runner enrolled for tree t's machine under state, as a start enrolls
// a workspace's before its launch. A runner from before spin-stack/spin#3484 enrolls it when asked
// here; a later one enrolled it making the machine, and says where.
func spinTPM(spin *Spin, t *Tree, state string) (string, error) {
	out, err := exec.Command(spin.Runner(), "lab", "tpm", "--machine", t.Dir, "--state", state).Output()
	if err != nil {
		return "", fmt.Errorf("spin's runner enrolling the TPM: %w: %s", err, stderrOf(err))
	}
	return strings.TrimSpace(string(out)), nil
}

// spinTPM is a copy of the TPM spin's runner enrolled for m's spin machine, in a directory of m's
// own for this boot: a new workspace's, which is what a boot of it is given. Each boot writes its
// TPM's state, and neither the next nor one running beside it, as density's crowd does, may start
// from what another wrote.
func (m *Measurement) spinTPM() (string, error) {
	m.tpms++
	dir := filepath.Join(m.Dir, fmt.Sprintf("spin-tpm%d", m.tpms))
	if err := os.CopyFS(dir, os.DirFS(m.spin.tpm)); err != nil {
		return "", fmt.Errorf("copying the TPM spin's runner enrolled: %w", err)
	}
	return dir, nil
}

// spinEdits are what a boot of the spin machine logged into with k needs in its overlay: k's own
// edit and its CA where spin's supervisor installs the installation's. The login is root's with
// k's certificate (Key.Certified), as spin's is; spin's handoff, its sshd policy, its supervisor
// and systemd's vsock sshd turned off are spin's, not the overlay's.
func spinEdits(k *Key) []Edit { return []Edit{k.Edit(), k.caEdit()} }
