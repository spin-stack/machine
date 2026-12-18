// SPDX-License-Identifier: Apache-2.0

package main

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/spin-stack/machine/machine"
)

// monitor is a QMP socket that answers from a script and keeps what it was asked, so a test can
// hold a command to the conversation QEMU needs - which commands, in which order, with what -
// and not only to the replies it got back.
type monitor struct {
	socket string
	done   chan served
}

type served struct {
	asked []qmpRequest
	err   error
}

// greeting is what a monitor greets with: QEMU 11.2.0, the version the records here say.
const greeting = `{"QMP": {"version": {"qemu": {"major": 11, "minor": 2, "micro": 0}, "package": ""}, "capabilities": []}}`

func newMonitor(t *testing.T, replies ...string) *monitor {
	t.Helper()
	return greetedBy(t, greeting, replies...)
}

// greetedBy is newMonitor with the greeting hello, which says which QEMU it is.
func greetedBy(t *testing.T, hello string, replies ...string) *monitor {
	t.Helper()
	// A socket's path fits in 108 bytes, and t.TempDir() under a TMPDIR on disk
	// (/var/tmp/..., AGENTS.md) does not: a short directory of its own in /tmp.
	dir, err := os.MkdirTemp("/tmp", "mon")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	m := &monitor{socket: filepath.Join(dir, "qmp.sock"), done: make(chan served, 1)}
	l, err := net.Listen("unix", m.socket)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = l.Close() })
	// The goroutine sends what serve said instead of reporting it: a t.Error after the
	// test has already given up on it panics.
	go func() {
		c, err := l.Accept()
		if err != nil {
			m.done <- served{err: err}
			return
		}
		asked, err := serve(c, hello, replies)
		m.done <- served{asked, err}
	}()
	return m
}

// commands is what the command under test asked, once it has let the monitor go.
func (m *monitor) commands(t *testing.T) []qmpRequest {
	t.Helper()
	select {
	case s := <-m.done:
		if s.err != nil {
			t.Error(s.err)
		}
		return s.asked
	case <-time.After(5 * time.Second):
		t.Fatal("the monitor was never let go")
		return nil
	}
}

const ok = `{"return": {}}`

// release is a tree OpenRelease accepts, of empty files: spec never runs what it names.
func release(t *testing.T) string {
	t.Helper()
	// A machine with a TPM keeps its kernel's digest in the user's cache, which a test keeps apart.
	t.Setenv("XDG_CACHE_HOME", t.TempDir())
	dir := t.TempDir()
	for _, f := range []string{"bin/qemu-system-x86_64", "bin/qemu-system-x86_64-tcg", "bin/qemu-img", "kernel/bzImage", "qemu/linuxboot_dma.bin", "qemu/qboot.bin", "image/rootfs.qcow2", "bin/swtpm", "bin/passt"} {
		p := filepath.Join(dir, f)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		var b []byte
		if f == "kernel/bzImage" {
			b = append(make([]byte, 0x202), "HdrS"...)
		}
		if err := os.WriteFile(p, b, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

func digestOf(t *testing.T, path string) [32]byte {
	t.Helper()
	d, err := machine.FileSHA256(path)
	if err != nil {
		t.Fatal(err)
	}
	return d
}

// The flags are the machine: each one lands in the field of the Spec it names, and a flag not
// given is the default a person running a machine by hand expects.
func TestFlagsAreTheSpec(t *testing.T) {
	dir := release(t)
	rel, err := machine.OpenRelease(dir)
	if err != nil {
		t.Fatal(err)
	}
	base, err := rel.Spec("")
	if err != nil {
		t.Fatal(err)
	}
	// --kernel is a bzImage, and a file without its setup header is refused (Args) before QEMU sees it.
	bz := filepath.Join(t.TempDir(), "k")
	header := make([]byte, 0x206)
	copy(header[0x202:], "HdrS")
	if err := os.WriteFile(bz, header, 0o644); err != nil {
		t.Fatal(err)
	}

	defaults := base
	defaults.BootCPUs = 2
	defaults.Memory = machine.Memory{BaseMB: 2048}
	defaults.Console = "mon:stdio"
	defaults.Places = []machine.Place{{Serial: "root"}}
	defaults.Cmdline = machine.DefaultCmdline()
	defaults.Cmdline.Root = "/dev/vda"

	every := base
	every.QEMU, every.Kernel, every.Initrd, every.Firmware = "/q", bz, "/i", "/f"
	every.BIOS = "bios-256k.bin"
	every.CPU, every.BootCPUs, every.MaxCPUs = "Skylake-Server-v4", 3, 8
	every.Accel = "tcg"
	every.Memory = machine.Memory{BaseMB: 1024, CeilingMB: 4096}
	every.HotplugDisks, every.VsockCID = 2, 7
	every.Monitors = []machine.Monitor{{Socket: "/qmp"}}
	every.Restore = true
	every.Console = ""
	every.Places = []machine.Place{{Serial: "ser", Readonly: true}}
	every.Cmdline = machine.DefaultCmdline()
	every.Cmdline.Init, every.Cmdline.Root, every.Cmdline.RootReadonly = "/bin/sh", "/dev/vdb", true
	every.Cmdline = every.Cmdline.Profiling()
	every.Cmdline.Extra = append(every.Cmdline.Extra, "a=1", "b")
	every.Cmdline.Console = ""
	every.Cmdline.Lockdown = machine.LockdownShirudo

	emulated := defaults
	emulated.Accel, emulated.QEMU = "tcg", filepath.Join(dir, "bin/qemu-system-x86_64-tcg")

	withTPM := defaults
	kernel, err := machine.FileSHA256(defaults.Kernel)
	if err != nil {
		t.Fatal(err)
	}
	withTPM.TPM = machine.TPM{SWTPM: filepath.Join(dir, "bin/swtpm"), State: "/tpm", Kernel: kernel}

	// A boot's TPM measures what it boots: the initrd too, hashed as the kernel is. A restore's
	// measures nothing, so nothing is hashed.
	withInitrd := withTPM
	withInitrd.Initrd = bz
	withInitrd.TPM.Initrd = digestOf(t, bz)
	restoredTPM := defaults
	restoredTPM.Restore = true
	restoredTPM.Monitors = []machine.Monitor{{Socket: "/qmp"}}
	restoredTPM.TPM = machine.TPM{SWTPM: filepath.Join(dir, "bin/swtpm"), State: "/tpm"}

	withNet := defaults
	withNet.NICs = []machine.NIC{{Passt: filepath.Join(dir, "bin/passt"), MAC: "52:54:00:12:34:56"}}

	noDisk := defaults
	noDisk.Places = nil
	noDisk.Cmdline = machine.DefaultCmdline()

	for _, tc := range []struct {
		name  string
		flags []string
		want  machine.Spec
	}{
		{"nothing given", nil, defaults},
		{"everything given", []string{"--qemu", "/q", "--kernel", bz, "--initrd", "/i", "--firmware", "/f", "--bios", "bios-256k.bin",
			"--disk", "/d", "--disk-format", "raw", "--disk-readonly", "--disk-serial", "ser",
			"--accel", "tcg", "--memory", "1024", "--max-memory", "4096", "--cpu", "Skylake-Server-v4",
			"--cpus", "3", "--max-cpus", "8", "--hotplug-disks", "2",
			"--vsock-cid", "7", "--qmp", "/qmp", "--restore", "--console", "", "--init", "/bin/sh",
			"--root", "/dev/vdb", "--profile", "--append", "a=1 b", "--lockdown", "shirudo"}, every},
		{"tcg runs the release's TCG build", []string{"--accel", "tcg"}, emulated},
		{"no disk mounts no root", []string{"--disk", "-"}, noDisk},
		{"a TPM is its state, emulated by the release's swtpm", []string{"--tpm", "/tpm"}, withTPM},
		{"a TPM measures the initrd", []string{"--tpm", "/tpm", "--initrd", bz}, withInitrd},
		{"a restore's TPM measures nothing", []string{"--tpm", "/tpm", "--restore", "--qmp", "/qmp"}, restoredTPM},
		{"a network is a NIC on the release's passt", []string{"--net"}, withNet},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var o machineFlags
			if err := parse("boot", append([]string{"--release", dir}, tc.flags...), o.register); err != nil {
				t.Fatal(err)
			}
			got, err := o.spec()
			if err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(got, tc.want) {
				t.Errorf("spec\n got %+v\nwant %+v", got, tc.want)
			}
		})
	}

	var o machineFlags
	if err := parse("boot", []string{"--release", dir, "--qmp", "/q", "--kernel", filepath.Join(dir, "bin/qemu-img")}, o.register); err != nil {
		t.Fatal(err)
	}
	s, err := o.spec()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.Args(); err == nil || !strings.Contains(err.Error(), "neither a bzImage") {
		t.Errorf("a --kernel that is not a bzImage: %v", err)
	}

	// The keyrings come with the lockdown, so there is no flag that asks for integrity alone.
	if err := parse("boot", []string{"--release", dir, "--lockdown", "integrity"}, o.register); err == nil ||
		!strings.Contains(err.Error(), "none of confidentiality, kernel, shirudo") {
		t.Errorf("a --lockdown that is no machine's: %v", err)
	}
}

// What run does with the commands that build a machine: args prints the line boot would exec,
// and a release that is not whole, or a machine that cannot be, is an error before anything
// runs.
func TestRunBuildsTheMachineOrSaysWhyNot(t *testing.T) {
	dir := release(t)

	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	stdout := os.Stdout
	os.Stdout = w
	err = run([]string{"args", "--release", dir})
	os.Stdout = stdout
	_ = w.Close()
	printed, _ := io.ReadAll(r)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(string(printed), filepath.Join(dir, "bin/qemu-system-x86_64")) ||
		!strings.HasSuffix(string(printed), "  -S\n") {
		t.Errorf("args printed %q, want the release's QEMU, held", printed)
	}
	if strings.Contains(string(printed), "tpm") {
		t.Errorf("args without --tpm printed a TPM: %q", printed)
	}

	// pcrs needs no TPM named, and prints each bank's PCRs 4 and 9 as the machine computes them.
	r, w, err = os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	os.Stdout = w
	err = run([]string{"pcrs", "--release", dir})
	os.Stdout = stdout
	_ = w.Close()
	printed, _ = io.ReadAll(r)
	if err != nil {
		t.Fatal(err)
	}
	var want strings.Builder
	var o machineFlags
	if err := parse("pcrs", []string{"--release", dir, "--tpm", "-"}, o.register); err != nil {
		t.Fatal(err)
	}
	measured, err := o.spec()
	if err != nil {
		t.Fatal(err)
	}
	printPCRs(&want, measured)
	kernel, err := machine.FileSHA256(measured.Kernel)
	if err != nil {
		t.Fatal(err)
	}
	pcr4 := sha256.Sum256(append(make([]byte, 32), kernel[:]...))
	if !strings.Contains(string(printed), fmt.Sprintf("sha256 4 %x\n", pcr4)) {
		t.Errorf("pcrs printed %q, want PCR 4 of SHA-256 the kernel's digest extended from zero, %x", printed, pcr4)
	}
	if lines := strings.Count(string(printed), "\n"); string(printed) != want.String() || lines != 8 {
		t.Errorf("pcrs printed %q (%d lines), want %q", printed, lines, want.String())
	}

	// The TPM's channel is a descriptor Start makes, shown where Start hands it.
	r, w, err = os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	os.Stdout = w
	err = run([]string{"args", "--release", dir, "--tpm", "/tpm"})
	os.Stdout = stdout
	_ = w.Close()
	printed, _ = io.ReadAll(r)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(printed), "-chardev \\\n  socket,id=tpm,fd=4 \\\n  -tpmdev \\\n  emulator,id=tpm0,chardev=tpm \\\n  -device \\\n  tpm-crb,tpmdev=tpm0 ") {
		t.Errorf("args --tpm printed %q, want the TPM's backend on descriptor 4 and its device", printed)
	}
	// passt's socket too, at the descriptor after the TPM's.
	r, w, err = os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	os.Stdout = w
	err = run([]string{"args", "--release", dir, "--tpm", "/tpm", "--net"})
	os.Stdout = stdout
	_ = w.Close()
	printed, _ = io.ReadAll(r)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(printed), "socket,id=tpm,fd=4 ") || !strings.Contains(string(printed), "-netdev \\\n  stream,id=net0,server=off,addr.type=fd,addr.str=5 ") {
		t.Errorf("args --tpm --net printed %q, want the TPM's channel on descriptor 4 and passt's socket on 5", printed)
	}
	noPasst := release(t)
	if err := os.Remove(filepath.Join(noPasst, "bin/passt")); err != nil {
		t.Fatal(err)
	}
	noSWTPM := release(t)
	if err := os.Remove(filepath.Join(noSWTPM, "bin/swtpm")); err != nil {
		t.Fatal(err)
	}

	for _, tc := range []struct {
		name string
		argv []string
		want string
	}{
		{"no command", nil, "no command given"},
		{"a network from a release without passt", []string{"args", "--release", noPasst, "--net"}, "passt, a NIC's network without root"},
		{"a profile for a release without passt", []string{"apparmor", "--release", noPasst}, "passt, a NIC's network without root"},
		{"a profile for a release that is not whole", []string{"apparmor", "--release", t.TempDir()}, "is not a whole machine"},
		{"a TPM from a release without swtpm", []string{"args", "--release", noSWTPM, "--tpm", "/tpm"}, "swtpm, the TPM's emulator"},
		{"a release that is not whole", []string{"args", "--release", t.TempDir()}, "is not a whole machine"},
		{"a machine that cannot be", []string{"args", "--release", dir, "--memory", "0"}, "memory is 0"},
		{"a flag args does not take", []string{"args", "--nope"}, "flag provided but not defined"},
		{"a command there is no more", []string{"fingerprint"}, `unknown command "fingerprint"`},
		{"restore without its socket", []string{"restore", "--from", "x"}, "are required"},
		{"target without its socket", []string{"target"}, "target: --qmp is required"},
		{"detach without its socket", []string{"detach"}, "--qmp and --disk-serial are required"},
		{"start without its socket", []string{"start"}, "--qmp is required"},
		{"save without its socket", []string{"save", "--to", "x"}, "are required"},
		{"attach without a disk", []string{"attach", "--qmp", "/q"}, "--qmp and --disk are required"},
		{"memory without a size", []string{"memory", "--qmp", "/q"}, "--qmp and --to are required"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if err := run(tc.argv); err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Errorf("run(%q) returned %v, want an error containing %q", tc.argv, err, tc.want)
			}
		})
	}
}

// apparmor prints passt's profile for the release's bin/passt, attached to it alone.
func TestAppArmorPrintsTheProfileOfTheReleasesPasst(t *testing.T) {
	dir, err := filepath.EvalSymlinks(release(t))
	if err != nil {
		t.Fatal(err)
	}
	var b strings.Builder
	if err := passtProfile(dir, &b); err != nil {
		t.Fatal(err)
	}
	if want := "profile spin-machine-passt \"" + filepath.Join(dir, "bin/passt") + "\" "; !strings.Contains(b.String(), want) {
		t.Errorf("apparmor printed no %q:\n%s", want, b.String())
	}
}

// A machine another program composed (--spec) is booted as it made it: the flags give only a
// launch's own - its context id, monitor, console and TPM's state - and --append adds to its
// command line. A flag that would change the machine, a field this spin-machine has not, a NIC it
// has no TAP for, or a TPM state for a machine with no TPM is refused.
func TestASpecIsBootedAsItIs(t *testing.T) {
	dir := release(t)
	rel, err := machine.OpenRelease(dir)
	if err != nil {
		t.Fatal(err)
	}
	composed, err := rel.Spec("")
	if err != nil {
		t.Fatal(err)
	}
	composed.Initrd, composed.BootCPUs, composed.MaxCPUs, composed.HotplugDisks = "/spin/initrd", 1, 16, 16
	composed.Memory = machine.Memory{BaseMB: 2048, CeilingMB: 8192}
	composed.Places = []machine.Place{{Serial: "root"}}
	composed.Cmdline = machine.DefaultCmdline()
	composed.Cmdline.Init, composed.Cmdline.Extra, composed.Cmdline.Lockdown = "/sbin/vminitd", []string{"spin.a=1"}, machine.LockdownShirudo
	composed.TPM = machine.TPM{SWTPM: filepath.Join(dir, "bin/swtpm"), Kernel: [32]byte{1}, Initrd: [32]byte{2}}
	specFile := func(s machine.Spec) string {
		b, err := json.Marshal(s)
		if err != nil {
			t.Fatal(err)
		}
		p := filepath.Join(t.TempDir(), "spec.json")
		if err := os.WriteFile(p, b, 0o600); err != nil {
			t.Fatal(err)
		}
		return p
	}
	file := specFile(composed)
	specOf := func(flags ...string) (machine.Spec, error) {
		var o machineFlags
		if err := parse("boot", append([]string{"--spec", file}, flags...), o.register); err != nil {
			return machine.Spec{}, err
		}
		return o.spec()
	}

	got, err := specOf("--release", dir, "--vsock-cid", "9", "--qmp", "/qmp", "--tpm", "/tpm", "--console", "file:/c",
		"--append", "lab.b=2", "--disk", "/d", "--disk-serial", "root", "--extension", "supervisor=/s")
	if err != nil {
		t.Fatal(err)
	}
	want := composed
	want.VsockCID, want.Console = 9, "file:/c"
	want.Monitors = []machine.Monitor{{Socket: "/qmp"}}
	want.TPM.State = "/tpm"
	want.Cmdline.Extra = []string{"spin.a=1", "lab.b=2"}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("spec\n got %+v\nwant %+v", got, want)
	}

	withNIC := composed
	withNIC.NICs = []machine.NIC{{TapFD: 3, MAC: "52:54:00:12:34:56", MTU: 1400}}
	file = specFile(withNIC)
	if got, err := specOf("--tap", "tap0"); err != nil || !reflect.DeepEqual(got.NICs, withNIC.NICs) {
		t.Errorf("a NIC on the TAP given: %+v, %v", got.NICs, err)
	}

	if _, err := (&machineFlags{tap: "tap0", release: dir}).spec(); err == nil || !strings.Contains(err.Error(), "--tap is the TAP of a --spec machine's NIC") {
		t.Errorf("--tap without --spec: %v", err)
	}
	if out, err := stdoutOf(func() error {
		return run([]string{"args", "--spec", file, "--release", dir, "--tpm", "/tpm", "--tap", "tap0"})
	}); err != nil ||
		!strings.Contains(out, "tap,id=net0,fd=3,") || !strings.Contains(out, "socket,id=qmp0,fd=4,") || !strings.Contains(out, "socket,id=tpm,fd=5") {
		t.Errorf("args of a NIC on --tap printed %s, %v: want its TAP at 3, then the monitor and the TPM", out, err)
	}

	launched := composed
	launched.VsockCID, launched.Console, launched.Monitors = 3, "stdio", []machine.Monitor{{Socket: "/theirs"}}
	launched.TPM.State = "/theirs"
	file = specFile(launched)
	if got, err := specOf("--console", ""); err != nil || got.VsockCID != 0 || got.Monitors != nil || got.TPM.State != "" ||
		got.Console != "" || got.Cmdline.Console != "" {
		t.Errorf("a launch's own left as the Spec had them: %+v, %v", got, err)
	}

	for name, tc := range map[string]struct {
		spec  string
		flags []string
		why   string
	}{
		"a flag that changes the machine": {specFile(composed), []string{"--cpus", "2"}, "--cpus changes the machine"},
		"a lockdown of its own":           {specFile(composed), []string{"--lockdown", "kernel"}, "--lockdown changes the machine"},
		"a field it has not":              {writeFile(t, `{"Balloon": true}`), nil, "unknown field"},
		"no Spec":                         {filepath.Join(t.TempDir(), "none"), nil, "no such file"},
		"a NIC and no TAP":                {specFile(machine.Spec{NICs: []machine.NIC{{TapFD: 3}}}), nil, "no --tap names its TAP"},
		"a TAP and no NIC":                {specFile(machine.Spec{}), []string{"--tap", "tap0"}, "no NIC for --tap tap0"},
		"two NICs":                        {specFile(machine.Spec{NICs: []machine.NIC{{TapFD: 3}, {TapFD: 4}}}), []string{"--tap", "tap0"}, "one NIC its TAP"},
		"a TAP at another descriptor":     {specFile(machine.Spec{NICs: []machine.NIC{{TapFD: 4}}}), []string{"--tap", "tap0"}, "at descriptor 3"},
		"a NIC on passt":                  {specFile(machine.Spec{NICs: []machine.NIC{{Passt: "/passt"}}}), []string{"--tap", "tap0"}, "one NIC its TAP"},
		"a vhost-net of its own":          {specFile(machine.Spec{NICs: []machine.NIC{{TapFD: 3, VhostFD: 5}}}), []string{"--tap", "tap0"}, "one NIC its TAP"},
		"a TPM state with no TPM":         {specFile(machine.Spec{}), []string{"--tpm", "/tpm"}, "has no TPM"},
	} {
		file = tc.spec
		if got, err := specOf(tc.flags...); err == nil || !strings.Contains(err.Error(), tc.why) {
			t.Errorf("%s: spec = %+v, %v; want it refused saying %q", name, got, err, tc.why)
		}
	}

	var o machineFlags
	for _, bad := range []string{"supervisor", "=/s", "supervisor="} {
		if err := parse("boot", []string{"--extension", bad}, o.register); err == nil || !strings.Contains(err.Error(), "SERIAL=PATH") {
			t.Errorf("an extension %q: %v", bad, err)
		}
	}
	if err := parse("boot", []string{"--extension", "a=/a", "--extension", "b=/b"}, o.register); err != nil ||
		!reflect.DeepEqual(o.extensions, []machine.DiskPath{{Serial: "a", Readonly: true, Path: "/a", Format: "qcow2"}, {Serial: "b", Readonly: true, Path: "/b", Format: "qcow2"}}) {
		t.Errorf("two extensions: %+v, %v", o.extensions, err)
	}
}

// stdoutOf is what f wrote to stdout, and its error.
func stdoutOf(f func() error) (string, error) {
	r, w, err := os.Pipe()
	if err != nil {
		return "", err
	}
	stdout := os.Stdout
	os.Stdout = w
	err = f()
	os.Stdout = stdout
	_ = w.Close()
	b, _ := io.ReadAll(r)
	_ = r.Close()
	return string(b), err
}

func writeFile(t *testing.T, body string) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "f")
	if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}
