// SPDX-License-Identifier: Apache-2.0

package lab

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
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
// spin's own. The lab stands in for what needs spin's host or control plane (spinSupervisor), and
// the machine has no NIC, where spin's has a TAP (#1150).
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
// (spin's vmm.LabMachine) and the boot flags it is booted with.
type spinMachine struct {
	Guest string
	Spec  machine.Spec
	Root  string
	// Extensions are attached before the boot, in order, as a start attaches them.
	Extensions []struct{ Serial, Path string }

	plan string
	// dir is where it was made, its sealed extensions mounted there until the experiment ends.
	dir string
	// tpm is the TPM spin's runner enrolled for the machine, which each boot is given a copy of.
	tpm string
	// flags are spin-machine boot's for Spec (spinBoot), without what each boot gives its own.
	flags []string
}

// spinSupervisor stands for spin's supervisor's binary in its own extension, every unit of which
// is spin's: the daemon cannot run here, as it fetches its run's credentials from the runner's
// metadata service and dials the control plane before it forwards a port. As the daemon it does
// what spin's does before a login: installs the user CA, which restarts ssh.service
// (internal/guest/supervisor/handler/userca.go), then lets the login in. spin's forwarder listens on
// vsock ForwardPort with a port-forward header and holds port 22 until the CA arrives; this one
// listens on vsock port 22 itself (#1153). The credentials' oneshot ends at once. Everything else - growing the root, the reclaimer, an
// extension attached - is the real binary's, which runs under another name.
const spinSupervisor = `#!/bin/sh
case "$1" in
bootstrap) exit 0 ;;
"") systemctl reload-or-restart ssh.service
    exec /usr/bin/socat VSOCK-LISTEN:22,fork,reuseaddr TCP:127.0.0.1:22,nodelay ;;
*) exec /run/spin-stack/supervisor/bin/spin-supervisor.real "$@" ;;
esac
`

// makeSpin makes t's spin machine in dir with spin: the shirudo bootstrap and root extension by
// spin's control plane (as root only for the key's locked memory and the tree's tools in its unit,
// run as the caller), spin's supervisor extension with spinSupervisor in place of its binary, and
// the machine by spin's runner, checked against what the lab can boot (spinBoot).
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
	out, err := exec.CommandContext(ctx, spin.Runner(), "lab", "machine", "--machine", t.Dir, "--state", filepath.Join(dir, "state"),
		"--guest", machineShirudo, "--root", t.Rootfs(), "--supervisor", supervisor,
		"--shirudo-bootstrap", filepath.Join(dir, "bootstrap.pb"), "--shirudo-extension", shirudo).Output()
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
	sm.plan, sm.dir = plan, dir
	if sm.flags, err = spinBoot(t, sm, o); err != nil {
		return nil, fmt.Errorf("spin %s's machine: %w", spin.Version, err)
	}
	if err := t.samePCRs(sm); err != nil {
		return nil, fmt.Errorf("spin %s's machine: %w", spin.Version, err)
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

// spinBoot is spin-machine boot's flags for sm on tree t, with options o, or why the lab cannot
// boot it as spin made it. Every field of machine.Spec is one of four: given as a flag; the
// release's, which spin-machine fills in from the tree as spin's runner did; one each boot gives
// its own (vsock, monitors, console, the TPM's state); or one spin must leave alone. A field spin
// sets that is none of these, or a value the lab would boot otherwise, is drift, and the
// experiment stops on it; TestEveryFieldOfASpinMachineIsBootedOrRefused holds every field to one.
func spinBoot(t *Tree, sm *spinMachine, o Options) ([]string, error) {
	s := sm.Spec
	rel, err := machine.OpenRelease(t.Dir)
	if err != nil {
		return nil, err
	}
	want, err := rel.Spec("")
	if err != nil {
		return nil, err
	}
	swtpm, err := rel.SWTPM()
	if err != nil {
		return nil, err
	}
	var why []string
	for _, f := range spinFields(s, want, swtpm) {
		if f.drift != "" {
			why = append(why, f.name+": "+f.drift)
		}
	}
	if len(s.Places) != 1 || s.Places[0] != (machine.Place{Serial: sm.Root}) {
		why = append(why, fmt.Sprintf("Places: %v, where the lab binds one writable root, %q", s.Places, sm.Root))
	}
	for name, v := range map[string]int{"cpus": s.BootCPUs, "max-cpus": s.MaxCPUs, "memory": s.Memory.BaseMB,
		"max-memory": s.Memory.CeilingMB, "hotplug-disks": s.HotplugDisks} {
		if o.Int(name) != v {
			why = append(why, fmt.Sprintf("the run's %s is %d, and spin boots %d", name, o.Int(name), v))
		}
	}
	why = append(why, overriding(append(o.Fields("flags"), t.Manifest.Boot...))...)
	if len(why) > 0 {
		slices.Sort(why)
		return nil, fmt.Errorf("the lab would not boot what spin made: %s", strings.Join(why, "; "))
	}
	c := s.Cmdline
	return []string{"--initrd", s.Initrd, "--init", c.Init, "--root", "", "--lockdown", c.Lockdown.String(),
		"--cpus", strconv.Itoa(s.BootCPUs), "--max-cpus", strconv.Itoa(s.MaxCPUs),
		"--memory", strconv.Itoa(s.Memory.BaseMB), "--max-memory", strconv.Itoa(s.Memory.CeilingMB),
		"--hotplug-disks", strconv.Itoa(s.HotplugDisks), "--disk-serial", sm.Root,
		"--append", strings.TrimSpace(strings.Join(c.Extra, " ") + " " + t.Manifest.Append)}, nil
}

// spinBootFlags are the flags spinBoot gives from spin's machine, and the boot's own launchSpin
// gives: a tree's or a run's flag of the same name would boot past them, spin-machine's flags
// being last-wins.
var spinBootFlags = []string{"initrd", "init", "root", "lockdown", "cpus", "max-cpus", "memory", "max-memory",
	"hotplug-disks", "disk-serial", "append", "release", "held", "qmp", "tpm", "vsock-cid"}

// overriding is why each of flags would boot past one spinBoot or launchSpin gives.
func overriding(flags []string) []string {
	var why []string
	for _, f := range flags {
		flag, _, _ := strings.Cut(f, "=")
		if name, ok := strings.CutPrefix(flag, "--"); ok && slices.Contains(spinBootFlags, name) {
			why = append(why, fmt.Sprintf("--%s is spin's, and the tree or the run gives its own", name))
		}
	}
	return why
}

// spinField is one leaf of a machine.Spec spin made, and why the lab would not boot it so, if it
// would not.
type spinField struct{ name, drift string }

// spinFields are s's leaves, each with its drift: against want, the Spec the tree's release makes,
// for those the release decides, and against nothing for those spin must not set.
func spinFields(s, want machine.Spec, swtpm string) []spinField {
	booted := map[string]bool{ // given as a flag by spinBoot, or checked by it (Places)
		"Initrd": true, "BootCPUs": true, "MaxCPUs": true, "Memory.BaseMB": true, "Memory.CeilingMB": true,
		"HotplugDisks": true, "Places": true, "Cmdline.Init": true, "Cmdline.Extra": true, "Cmdline.Lockdown": true,
		// What the firmware measures, held by samePCRs to what the lab's boot measures.
		"TPM.Kernel": true, "TPM.Initrd": true,
	}
	released := map[string]any{"QEMU": want.QEMU, "Kernel": want.Kernel, "Firmware": want.Firmware, "BIOS": want.BIOS,
		"CPU": want.CPU, "CPUWithout": want.CPUWithout, "Accel": want.Accel, "TPM.SWTPM": swtpm,
		"Cmdline.Console": machine.DefaultCmdline().Console, "Cmdline.Quiet": machine.DefaultCmdline().Quiet,
		"Cmdline.LogLevel": machine.DefaultCmdline().LogLevel}
	var fields []spinField
	var walk func(prefix string, v reflect.Value)
	walk = func(prefix string, v reflect.Value) {
		for i := range v.NumField() {
			name := prefix + v.Type().Field(i).Name
			f := v.Field(i)
			if !v.Type().Field(i).IsExported() {
				continue
			}
			if f.Kind() == reflect.Struct && !booted[name] {
				walk(name+".", f)
				continue
			}
			sf := spinField{name: name}
			if w, ok := released[name]; ok {
				if !reflect.DeepEqual(f.Interface(), w) && !(f.IsZero() && reflect.ValueOf(w).IsZero()) {
					sf.drift = fmt.Sprintf("%v, and the tree's release has %v", f.Interface(), w)
				}
			} else if !booted[name] && !f.IsZero() {
				sf.drift = fmt.Sprintf("%v, which the lab does not boot", f.Interface())
			}
			fields = append(fields, sf)
		}
	}
	walk("", reflect.ValueOf(s))
	return fields
}

// samePCRs is an error unless what the firmware measures of the lab's boot of sm - its kernel, its
// initrd and its command line, as the tree's spin-machine computes them from the boot's flags - is
// what it measures of spin's machine, with the tree's own kernel parameters added as the boot adds
// them.
func (t *Tree) samePCRs(sm *spinMachine) error {
	spec := sm.Spec
	spec.Cmdline.Extra = append(slices.Clone(spec.Cmdline.Extra), strings.Fields(t.Manifest.Append)...)
	spec.TPM.State = "-"
	var want strings.Builder
	for _, bank := range machine.PCRBanks {
		pcrs := spec.PCRs(bank)
		for _, pcr := range slices.Sorted(maps.Keys(pcrs)) {
			_, _ = fmt.Fprintf(&want, "%s %d %x\n", bank.Name, pcr, pcrs[pcr])
		}
	}
	args := append([]string{"pcrs", "--release", t.Dir, "--tpm", "-"}, sm.flags...)
	got, err := exec.Command(t.SpinMachine(), args...).Output()
	if err != nil {
		return fmt.Errorf("its PCRs: %w: %s", err, stderrOf(err))
	}
	if string(got) != want.String() {
		return fmt.Errorf("the lab's boot measures\n%sand spin's machine measures\n%s", got, want.String())
	}
	return nil
}

// spinNeeds are the commands and flags a boot of machineSpin runs.
var spinNeeds = []Need{{"boot", "release"}, {"boot", "held"}, {"boot", "qmp"}, {"boot", "tpm"}, {"boot", "initrd"},
	{"boot", "init"}, {"boot", "root"}, {"boot", "lockdown"}, {"boot", "append"}, {"boot", "disk-serial"},
	{"boot", "vsock-cid"}, {"boot", "console"}, {"boot", "cpus"}, {"boot", "max-cpus"}, {"boot", "memory"},
	{"boot", "max-memory"}, {"boot", "hotplug-disks"}, {"attach", "disk-serial"}, {"attach", "disk-readonly"},
	{"start", "disk"}, {"start", "disk-serial"}, {"pcrs", "tpm"}}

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

// spinTPM is a copy of the TPM spin's runner enrolled for m's spin machine, in a directory of m's:
// a new workspace's, which is what a boot of it is given. Each boot writes its TPM's state, and the
// next must not start from what one before it wrote.
func (m *Measurement) spinTPM() (string, error) {
	dir := filepath.Join(m.Dir, "spin-tpm")
	if err := os.RemoveAll(dir); err != nil {
		return "", err
	}
	if err := os.CopyFS(dir, os.DirFS(m.spin.tpm)); err != nil {
		return "", fmt.Errorf("copying the TPM spin's runner enrolled: %w", err)
	}
	return dir, nil
}

// launchSpin boots m's spin machine as a spin start does, the root overlay at overlay: held, its
// extensions attached, the root bound and the boot let go, then the guest asked to hand off by
// spin's runner, beside the boot. extra are the probe's flags. handedOff says whether the guest
// did; a measurement of one that did not is lost.
// mutate-lane: TestEveryProbeMeasuresATree
// A miss after the launch returns the machine with it, for the caller to stop; the handoff's runner
// ends with ctx.
func (m *Measurement) launchSpin(ctx context.Context, stdout io.Writer, overlay, tpm, qmp string, cid uint32, extra ...string) (mc *Machine, handedOff func() error, err error) {
	sm := m.spin
	args := append([]string{"boot", "--release", m.Tree.Dir, "--held", "--qmp", qmp, "--tpm", tpm,
		"--vsock-cid", strconv.FormatUint(uint64(cid), 10)}, sm.flags...)
	args = append(append(append(args, extra...), m.Options.Fields("flags")...), m.Tree.Manifest.Boot...)
	if mc, err = m.Launch(stdout, args...); err != nil {
		return nil, nil, err
	}
	if err := waitSocket(qmp, time.Now().Add(30*time.Second)); err != nil {
		return mc, nil, Miss("the held machine's monitor never listened: %v", err)
	}
	for _, e := range sm.Extensions {
		if err := m.SpinMachine("attach", "--qmp", qmp, "--release", m.Tree.Dir, "--disk", e.Path, "--disk-serial", e.Serial, "--disk-readonly"); err != nil {
			return mc, nil, Miss("attaching spin's %s extension: %v", e.Serial, err)
		}
	}
	if err := m.SpinMachine("start", "--qmp", qmp, "--release", m.Tree.Dir, "--disk", overlay, "--disk-serial", sm.Root); err != nil {
		return mc, nil, Miss("starting the held machine: %v", err)
	}
	done := make(chan error, 1)
	// ctx-lifetime: the measurement's; the handoff's runner is killed when the measurement ends
	go func() {
		out, err := exec.CommandContext(ctx, m.Spin.Runner(), "lab", "handoff", "--plan", sm.plan, "--cid", strconv.FormatUint(uint64(cid), 10)).CombinedOutput()
		if err != nil {
			err = fmt.Errorf("%w: %s", err, bytes.TrimSpace(out))
		}
		done <- err
	}()
	return mc, func() error {
		if err := <-done; err != nil {
			return Miss("spin's runner did not see the guest hand off: %v", err)
		}
		return nil
	}, nil
}

// spinEdits are what a boot of the spin machine logged into with k needs in its overlay: k's own
// edit and its CA where spin's supervisor installs the installation's. The login is root's with
// k's certificate (Key.Certified), as spin's is; spin's handoff, its sshd policy, its supervisor
// and systemd's vsock sshd turned off are spin's, not the overlay's.
func spinEdits(k *Key) []Edit { return []Edit{k.Edit(), k.caEdit()} }
