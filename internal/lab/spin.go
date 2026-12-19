// SPDX-License-Identifier: Apache-2.0

package lab

import (
	"bufio"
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
// spin's own, and spin's runner serves it its run and its control plane, as a host serves a
// workspace's (Measurement.carry). The lab boots spin's Spec as it is, in one launch as a start's
// (Measurement.Boot), and gives only what is each launch's own. A checkpoint of it is resumed on the
// machine spin's runner makes for a resume of one (Measurement.resumption). Each machine is in a network
// namespace of the lab's whose vsock is its own (SpinNet), with a workspace's NIC on a TAP there
// (#1150); with nic=false, none.
const machineSpin = "spin"

// Spin is a released spin, unpacked: what makes machineSpin.
type Spin struct {
	// Version is versions.yaml's, the tag and file it was fetched as.
	Version string
	// Dir is where its tarball (release.SpinTarball) was unpacked.
	Dir string
	// Net is what the namespaces its machines are in are made from.
	Net *SpinNet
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

// spinMachine is a machineSpin made by spin: what spin's runner wrote, which the lab launches as it
// is. A tree's, for one experiment, is a start's (spin's vmm.LabMachine, Measurement.Boot), and a
// checkpoint's is a resume's (spin's vmm.LabResume, Measurement.resumption).
type spinMachine struct {
	Guest string
	Spec  machine.Spec
	Root  string
	// Extensions are attached before the boot, in order, as a start attaches them.
	Extensions []struct{ Serial, Path string }
	// Checkpoint is what spin records of the machine beside a checkpoint's state, and Record, of a
	// machine made for a resume, the checkpoint's. Each is for spin's runner, which reads it in plan.
	Checkpoint, Record json.RawMessage

	// plan is what spin's runner wrote, and spec is Spec, written for spin-machine boot --spec.
	plan, spec string
	// dir is where makeSpin made it, its sealed extensions mounted there until the experiment ends.
	dir string
	// tpm is the TPM spin's runner enrolled for the machine, which each boot is given a copy of.
	tpm string
}

// makeSpin makes t's spin machine in dir with spin: the shirudo bootstrap and root extension by
// spin's control plane (as root only for the key's locked memory and the tree's tools in its unit,
// run as the caller), and the machine by spin's runner, with spin's supervisor's extension, which
// the tree's spin-machine is asked whether it boots as it is.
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
	supervisor, err := sealExtension(spin.Supervisor(), sealed)
	if err != nil {
		return nil, err
	}
	shirudo, err := sealExtension(filepath.Join(dir, "shirudo.qcow2"), sealed)
	if err != nil {
		return nil, err
	}
	// Its NIC is made from a TAP, which each boot has another of, in a namespace of its own.
	net, err := spin.Net.another()
	if err != nil {
		return nil, err
	}
	defer net.close()
	if o.Bool("nic") {
		if err := net.tap(); err != nil {
			return nil, err
		}
	}
	sm, err := spin.machine(ctx, t, net, o, dir, "machine", "--guest", machineShirudo, "--root", t.Rootfs(), "--supervisor", supervisor,
		"--shirudo-bootstrap", filepath.Join(dir, spinBootstrap), "--shirudo-extension", shirudo)
	if err != nil {
		return nil, err
	}
	sm.dir = dir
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
	sum, err := build.FileSHA256(sm.Spec.Initrd)
	if err != nil {
		return nil, err
	}
	t.Manifest.Spin = &Part{Source: "made by spin " + spin.Version, SHA256: sum}
	_, _ = fmt.Fprintf(log, "%s: its spin machine made by spin %s in %v\n", t.Name(), spin.Version, time.Since(t0).Round(time.Second))
	return sm, nil
}

// spinRoot is an overlay made as spin makes a workspace's root disk: a layer of its volume
// (internal/storage/qcow's LayerOptions) the size its default workspace's disk is (installconfig's
// ReleaseDefault, 20 GB), which the guest grows the base's filesystem to as it boots
// (spin-grow.service).
const spinRoot = "extended_l2=on,cluster_size=128k,size=20G"

// spinBootstrap is the shirudo bootstrap spin's control plane makes in a spin machine's directory.
const spinBootstrap = "bootstrap.pb"

// machine has spin's runner make, in net, the machine its lab's verb makes of t with args: `machine`,
// which a start launches, or `resume`, which a resume does. It is kept in dir, with the state a host's
// runner keeps of it, the TPM it enrolled for the launch among it.
func (s *Spin) machine(ctx context.Context, t *Tree, net *SpinNet, o Options, dir, verb string, args ...string) (*spinMachine, error) {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return nil, fmt.Errorf("making %s: %w", dir, err)
	}
	state := filepath.Join(dir, "state")
	args = append([]string{"lab", verb, "--machine", t.Dir, "--state", state}, args...)
	if o.Bool("nic") {
		args = append(args, "--tap", spinTap)
	}
	var out []byte
	if err := net.do(func() (err error) { out, err = exec.CommandContext(ctx, s.Runner(), args...).Output(); return err }); err != nil { //nolint:gosec // spin's runner, as the lab runs it
		return nil, fmt.Errorf("spin's runner making the machine of its lab %s: %w: %s", verb, err, stderrOf(err))
	}
	sm, err := readSpinMachine(out)
	if err != nil {
		return nil, err
	}
	sm.plan, sm.spec = filepath.Join(dir, "plan.json"), filepath.Join(dir, "spec.json")
	if err := os.WriteFile(sm.plan, out, 0o644); err != nil { //nolint:gosec // the machine, for a person to read
		return nil, fmt.Errorf("keeping spin's machine: %w", err)
	}
	if err := writeJSON(sm.spec, sm.Spec); err != nil {
		return nil, err
	}
	sm.tpm, err = spinTPM(s, t, state)
	return sm, err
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

// sealExtension copies the extension file at path into sealed and makes it what a host hands spin's
// runner: read-only, which `runner lab machine` requires of an extension, and measured by fs-verity,
// the digest `runner lab handoff` claims the launch with (spin-stack/spin#3484). It returns where
// the extension is now.
func sealExtension(path, sealed string) (string, error) {
	to := filepath.Join(sealed, filepath.Base(path))
	if err := copyFile(path, to); err != nil {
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

// launchArgs are spin-machine boot's arguments for sm on tree t with options o: spin's Spec as it
// is, and only what is each launch's own given here - its TPM's state, monitor and context id, and
// the TAP its NIC is on - with the tree's own kernel parameters after spin's. extra, the run's flags
// and the tree's come after them; spin-machine refuses any that would change the machine.
func (sm *spinMachine) launchArgs(t *Tree, o Options, tpm, qmp string, cid uint32, extra ...string) []string {
	args := []string{"boot", "--spec", sm.spec, "--release", t.Dir, "--tpm", tpm, "--qmp", qmp, "--vsock-cid", strconv.FormatUint(uint64(cid), 10)}
	if o.Bool("nic") {
		args = append(args, "--tap", spinTap)
	}
	if a := strings.TrimSpace(t.Manifest.Append); a != "" {
		args = append(args, "--append", a)
	}
	return append(append(append(args, extra...), o.Fields("flags")...), t.Manifest.Boot...)
}

// diskArgs are what gives sm its disks: overlay bound as spin's root, and its extensions attached.
func (sm *spinMachine) diskArgs(overlay string) []string {
	args := []string{"--disk", overlay, "--disk-serial", sm.Root}
	for _, e := range sm.Extensions {
		args = append(args, "--extension", e.Serial+"="+e.Path)
	}
	return args
}

// checkArgs are spin-machine args's arguments for the command line a boot of sm on tree t with
// options o would run, which boots nothing: what makeSpin asks before anything is measured.
func (sm *spinMachine) checkArgs(t *Tree, o Options, dir string) []string {
	return append([]string{"args"}, sm.launchArgs(t, o, "-", filepath.Join(dir, "check.qmp"), 3, sm.diskArgs(t.Rootfs())...)[1:]...)
}

// spinNeeds are the commands and flags a boot of machineSpin runs.
var spinNeeds = []Need{{"boot", "spec"}, {"boot", "extension"}, {"boot", "release"}, {"boot", "disk"},
	{"boot", "disk-serial"}, {"boot", "tpm"}, {"boot", "qmp"}, {"boot", "vsock-cid"}, {"boot", "console"},
	{"boot", "append"}, {"args", "spec"}}

// spinNICNeeds are what a boot of machineSpin with a NIC runs besides.
var spinNICNeeds = []Need{{"boot", "tap"}, {"args", "tap"}}

// spinTPM is the TPM spin's runner enrolled making tree t's machine under state, as it enrolls a
// workspace's before its launch.
func spinTPM(spin *Spin, t *Tree, state string) (string, error) {
	out, err := exec.Command(spin.Runner(), "lab", "tpm", "--machine", t.Dir, "--state", state).Output()
	if err != nil {
		return "", fmt.Errorf("spin's runner naming the TPM it enrolled: %w: %s", err, stderrOf(err))
	}
	return strings.TrimSpace(string(out)), nil
}

// verb is one of spin's runner's lab verbs, run beside a machine of spin's.
type verb struct {
	ended chan struct{}
	// Once it has ended, at is when, out what it wrote, and lost the measurement lost if it failed.
	at   time.Time
	out  bytes.Buffer
	lost error
}

// runner starts `runner lab` with args in ws's namespace, until ws is closed. What it writes goes to
// stdout, or with none is kept (verb.out); fails says what its failure is of spin's runner.
// mutate-lane: TestEveryProbeMeasuresATree
func (m *Measurement) runner(ws *Workspace, stdout io.Writer, fails string, args ...string) *verb {
	v := &verb{ended: make(chan struct{})}
	cmd := exec.CommandContext(ws.ctx, m.Spin.Runner(), append([]string{"lab"}, args...)...) //nolint:gosec // spin's runner, as the lab runs it
	var said bytes.Buffer
	cmd.Stdout, cmd.Stderr = stdout, &said
	if stdout == nil {
		cmd.Stdout = &v.out
	}
	err := ws.net.do(cmd.Start)
	go func() {
		if err == nil {
			err = cmd.Wait()
		}
		if err != nil {
			v.lost = Miss("spin's runner %s: %v: %s", fails, err, bytes.TrimSpace(said.Bytes()))
		}
		v.at = time.Now()
		close(v.ended)
	}()
	return v
}

// onSpin gives ws what a start or a resume gives a workspace before it launches its machine: a
// network namespace and its TAP, the machine and its TPM, which made gives it there, and its run and
// control plane served there (carry).
// mutate-lane: TestEveryProbeMeasuresATree
func (m *Measurement) onSpin(ctx context.Context, ws *Workspace, made func() error) (err error) {
	ws.ctx, ws.close = context.WithCancel(ctx)
	m.Cleanup(ws.close)
	if ws.net, err = m.Spin.Net.another(); err != nil {
		return err
	}
	context.AfterFunc(ws.ctx, ws.net.close)
	if m.Options.Bool("nic") {
		if err := ws.net.tap(); err != nil {
			return err
		}
	}
	if err := made(); err != nil {
		return err
	}
	return m.carry(ws)
}

// carry has spin's runner serve ws's guest what a host serves a workspace's supervisor: its run and
// its stream to a control plane (spin's `runner lab carry`). The supervisor lets nobody log in
// before it registers there and installs the run's user CA, and ws.Key is m.Key certified by that
// CA, as a user's key is. A start has both ready before the launch, so nothing of it is timed.
//
// The certificate is good for 5 minutes, spin's, so a workspace is made just before its launch.
// mutate-lane: TestEveryProbeMeasuresATree
func (m *Measurement) carry(ws *Workspace) error {
	login := ws.Overlay + ".login.pub"
	if err := os.WriteFile(login, m.Key.public, 0o644); err != nil { //nolint:gosec // a public key
		return fmt.Errorf("writing the login's key for spin's runner: %w", err)
	}
	r, w := io.Pipe()
	ws.carry = m.runner(ws, w, "stopped serving the guest's run", "carry", "--cid", strconv.FormatUint(uint64(ws.CID), 10), "--login", login)
	go func() {
		<-ws.carry.ended
		_ = w.CloseWithError(ws.carry.lost) // a pipe's always nil
	}()
	cert, err := bufio.NewReader(r).ReadBytes('\n')
	if err != nil {
		return fmt.Errorf("spin's runner certified no login: %w", err)
	}
	ws.Key, err = m.Key.certified(cert, ws.net)
	return err
}

// copyTPM is a copy of the TPM spin's runner enrolled in the directory enrolled, in one of m's own
// for this launch: a new workspace's. Each launch writes its TPM's state, and neither the next nor
// one running beside it, as density's crowd does, may start from what another wrote.
func (m *Measurement) copyTPM(enrolled string) (string, error) {
	m.tpms++
	dir := filepath.Join(m.Dir, fmt.Sprintf("spin-tpm%d", m.tpms))
	if err := os.CopyFS(dir, os.DirFS(enrolled)); err != nil {
		return "", fmt.Errorf("copying the TPM spin's runner enrolled: %w", err)
	}
	return dir, nil
}
