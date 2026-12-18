// SPDX-License-Identifier: Apache-2.0

package lab

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	xssh "golang.org/x/crypto/ssh"
	"golang.org/x/sys/unix"

	"github.com/spin-stack/machine/machine"
)

// fill sets every leaf of v to a value that is not its zero.
func fill(v reflect.Value) {
	switch v.Kind() {
	case reflect.Struct:
		for i := range v.NumField() {
			if v.Type().Field(i).IsExported() {
				fill(v.Field(i))
			}
		}
	case reflect.String:
		v.SetString("x")
	case reflect.Int:
		v.SetInt(7)
	case reflect.Bool:
		v.SetBool(true)
	case reflect.Array:
		fill(v.Index(0))
	case reflect.Uint8:
		v.SetUint(7)
	case reflect.Slice:
		s := reflect.MakeSlice(v.Type(), 1, 1)
		fill(s.Index(0))
		v.Set(s)
	default:
		panic("fill: a machine.Spec leaf of kind " + v.Kind().String())
	}
}

// Every field of a machine.Spec spin's runner writes is one the lab boots as spin made it, one the
// tree's release decides and is held to, or drift that stops the experiment: a field machine.Spec
// gains is drift until the lab boots it, so the lab never boots a machine spin did not make.
func TestEveryFieldOfASpinMachineIsBootedOrRefused(t *testing.T) {
	var made machine.Spec
	fill(reflect.ValueOf(&made).Elem())
	made.Cmdline.Quiet = !machine.DefaultCmdline().Quiet // the command line's defaults are the release's
	booted := map[string]bool{}
	for _, f := range spinFields(made, machine.Spec{}, "") {
		if f.drift == "" {
			booted[f.name] = true
		}
	}
	want := map[string]bool{"Initrd": true, "BootCPUs": true, "MaxCPUs": true, "Memory.BaseMB": true, "Memory.CeilingMB": true,
		"HotplugDisks": true, "Places": true, "Cmdline.Init": true, "Cmdline.Extra": true, "Cmdline.Lockdown": true,
		"TPM.Kernel": true, "TPM.Initrd": true}
	if !reflect.DeepEqual(booted, want) {
		t.Errorf("against a release that sets nothing, the fields booted as spin set them are %v, not %v", booted, want)
	}
	// What the release decides is drift only where it differs from the tree's.
	released := made
	released.TPM.SWTPM = "x"
	released.Cmdline.Console, released.Cmdline.Quiet, released.Cmdline.LogLevel = machine.DefaultCmdline().Console, machine.DefaultCmdline().Quiet, machine.DefaultCmdline().LogLevel
	var drift []string
	for _, f := range spinFields(released, made, "x") {
		if f.drift != "" {
			drift = append(drift, f.name)
		}
	}
	for _, d := range drift {
		if strings.HasPrefix(d, "QEMU") || d == "Kernel" || d == "Firmware" || d == "BIOS" || d == "CPU" || d == "CPUWithout" ||
			d == "Accel" || d == "TPM.SWTPM" || strings.HasPrefix(d, "Cmdline.Console") || d == "Cmdline.Quiet" || d == "Cmdline.LogLevel" {
			t.Errorf("%s is the tree's release's, and is drift where spin's is the same", d)
		}
	}
	// Each boot's own and what spin must leave alone are drift whenever spin sets them.
	for _, name := range []string{"VsockCID", "Monitors", "Console", "TPM.State", "NICs", "Restore", "Cmdline.Root"} {
		if !strings.Contains(strings.Join(drift, " "), name) {
			t.Errorf("%s set by spin is not drift: %v", name, drift)
		}
	}
}

// A tree's or a run's boot flag that spin's machine gives is refused, as spin-machine would boot
// the last one given; any other flag is the experiment's.
func TestAFlagSpinsMachineGivesIsNotGivenAgain(t *testing.T) {
	got := overriding([]string{"--append", "ftrace=x", "--lockdown=none", "--net", "-v", "--cpu=host"})
	want := []string{"--append is spin's, and the tree or the run gives its own", "--lockdown is spin's, and the tree or the run gives its own"}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("overriding = %q, want %q", got, want)
	}
}

// The login to spin's machine is a certificate of the experiment's CA for spin's owner principal,
// the one spin's sshd lets in, and the CA is what the overlay installs as the user CA.
func TestTheLoginToSpinsMachineIsTheOwnersCertificate(t *testing.T) {
	k, err := NewKey()
	if err != nil {
		t.Fatal(err)
	}
	cert, ok := k.Certified().Signer.PublicKey().(*xssh.Certificate)
	if !ok {
		t.Fatal("the certified key offers no certificate")
	}
	checker := xssh.CertChecker{IsUserAuthority: func(a xssh.PublicKey) bool { return bytes.Equal(a.Marshal(), k.ca.Marshal()) }}
	// sshd reads root's principals from its AuthorizedPrincipalsFile: the user here is that principal.
	if _, err := checker.Authenticate(fakeConn{user: "spin-owner"}, cert); err != nil {
		t.Errorf("spin's sshd would refuse it: %v", err)
	}
	if !reflect.DeepEqual(cert.ValidPrincipals, []string{"spin-owner"}) {
		t.Errorf("principals %v", cert.ValidPrincipals)
	}
	if got := k.caEdit().Files["/etc/ssh/spin_user_ca.pub"]; got != string(xssh.MarshalAuthorizedKey(k.ca)) {
		t.Errorf("the overlay's user CA is %q", got)
	}
	if k.Signer == k.Certified().Signer {
		t.Error("certifying the key changed every login's")
	}
	// sshd logs a certificate's serial: each login's is its own.
	other, err := NewKey()
	if err != nil {
		t.Fatal(err)
	}
	if cert.Serial == other.Certified().Signer.PublicKey().(*xssh.Certificate).Serial {
		t.Errorf("two logins' certificates are both serial %d", cert.Serial)
	}
}

// fakeConn is the connection metadata CertChecker reads: who logs in.
type fakeConn struct {
	xssh.ConnMetadata
	user string
}

func (c fakeConn) User() string { return c.user }

// spinRelease is a tree whose release spin-machine opens, with a swtpm, and the machine spin's
// runner would make of it: everything the release decides as the release has it.
func spinRelease(t *testing.T) (*Tree, *spinMachine) {
	t.Helper()
	dir := t.TempDir()
	compatDir(t, dir, "10.0")
	write(t, filepath.Join(dir, "bin", "swtpm"), nil)
	rel, err := machine.OpenRelease(dir)
	if err != nil {
		t.Fatal(err)
	}
	s, err := rel.Spec("")
	if err != nil {
		t.Fatal(err)
	}
	s.TPM.SWTPM = filepath.Join(dir, "bin", "swtpm")
	s.Initrd, s.BootCPUs, s.MaxCPUs, s.HotplugDisks = "/spin/initrd", 1, 16, 16
	s.Memory.BaseMB, s.Memory.CeilingMB = 2048, 8192
	s.Places = []machine.Place{{Serial: "root"}}
	s.Cmdline = machine.DefaultCmdline()
	s.Cmdline.Init, s.Cmdline.Extra = "/sbin/vminitd", []string{"spin.a=1"}
	return &Tree{Dir: dir, Manifest: Manifest{Name: "A", Append: "lab.b=2"}}, &spinMachine{Guest: machineShirudo, Spec: s, Root: "root"}
}

// spinMakes is a spin whose runner makes of a tree the machine the tree's spin.json says
// (spinTree), its control plane under a sudo that runs nothing and keeps what it was asked, one
// argument a line, in sudo.args beside the spin.
func spinMakes(t *testing.T) *Spin {
	t.Helper()
	bin := t.TempDir()
	spin := &Spin{Version: "v1", Dir: t.TempDir()}
	write(t, filepath.Join(bin, "sudo"), []byte("#!/bin/sh\nprintf '%s\\n' \"$@\" > "+filepath.Join(spin.Dir, "sudo.args")+
		"\n[ \"$1\" = systemd-run ] || exit 0\nfor a; do out=$a; done\n: > \"$out/shirudo.qcow2\"\n"))
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	write(t, spin.Supervisor(), []byte("spin's supervisor"))
	write(t, spin.Runner(), []byte("#!/bin/sh\n[ \"$1 $2 $3\" = 'lab machine --machine' ] && exec cat \"$4/spin.json\"\n"+
		"[ \"$1 $2\" = 'lab tpm' ] && echo \"$6/tpm\"\n"))
	sealed(t)
	return spin
}

// sealed records each file enableVerity is asked to measure, in place of measuring it: a test's
// scratch may be a tmpfs, which has no fs-verity.
func sealed(t *testing.T) *[]string {
	t.Helper()
	var asked []string
	was := enableVerity
	enableVerity = func(path string) error { asked = append(asked, path); return nil }
	t.Cleanup(func() { enableVerity = was })
	return &asked
}

// spinTree is a tree named name, of spinRelease's release, of which spinMakes's spin makes
// spinRelease's machine: one the firmware measures as the lab's boot of it when made is true, and
// otherwise not, which spin's machine cannot be made with (samePCRs).
func spinTree(t *testing.T, name string, made bool) *Tree {
	t.Helper()
	tree, sm := spinRelease(t)
	tree.Manifest.Name = name
	for _, tool := range []string{"qemu-img", "debugfs", "e2fsck", "mkfs.ext4"} {
		write(t, filepath.Join(tree.Dir, "bin", tool), []byte("#!/bin/sh\nfor a; do last=$a; done\n: > \"$last\"\n"))
	}
	sm.Spec.Initrd = filepath.Join(tree.Dir, "spin", "initrd")
	write(t, sm.Spec.Initrd, nil)
	b, err := json.Marshal(sm)
	if err != nil {
		t.Fatal(err)
	}
	write(t, filepath.Join(tree.Dir, "spin.json"), b)
	measured := ""
	if made {
		measured = measures(sm.Spec, tree.Manifest.Append)
	}
	write(t, pcrsSay(t, tree), []byte(measured))
	return tree
}

// spinShape is the run's shape spinRelease's machine is in.
func spinShape() Options {
	return Options{"cpus": "1", "max-cpus": "16", "memory": "2048", "max-memory": "8192", "hotplug-disks": "16"}
}

// spin's machine is booted with the flags that make what spin made, the tree's own parameters
// after spin's; anything the lab would boot otherwise - a field the lab does not boot, a root it
// does not bind, a shape the run does not ask for, a flag that would boot past spin's, or no
// release to boot it with - is refused, each by itself, saying what.
func TestSpinsMachineIsBootedAsSpinMadeItOrNotAtAll(t *testing.T) {
	tree, sm := spinRelease(t)
	got, err := spinBoot(tree, sm, spinShape())
	want := []string{"--initrd", "/spin/initrd", "--init", "/sbin/vminitd", "--root", "", "--lockdown", sm.Spec.Cmdline.Lockdown.String(),
		"--cpus", "1", "--max-cpus", "16", "--memory", "2048", "--max-memory", "8192", "--hotplug-disks", "16", "--disk-serial", "root",
		"--append", "spin.a=1 lab.b=2"}
	if err != nil || !slices.Equal(got, want) {
		t.Fatalf("spinBoot = %q, %v; want %q", got, err, want)
	}
	for name, tc := range map[string]struct {
		edit func(*Tree, *spinMachine, Options)
		why  string
	}{
		"a field the lab does not boot": {func(_ *Tree, sm *spinMachine, _ Options) { sm.Spec.VsockCID = 3 }, "VsockCID: 3"},
		"another QEMU":                  {func(_ *Tree, sm *spinMachine, _ Options) { sm.Spec.QEMU = "/qemu" }, "QEMU: /qemu, and the tree's release has"},
		"no root":                       {func(_ *Tree, sm *spinMachine, _ Options) { sm.Spec.Places = nil }, "Places: []"},
		"a second place": {func(_ *Tree, sm *spinMachine, _ Options) {
			sm.Spec.Places = append(sm.Spec.Places, machine.Place{Serial: "b"})
		}, "Places: ["},
		"a read-only root":          {func(_ *Tree, sm *spinMachine, _ Options) { sm.Spec.Places[0].Readonly = true }, "Places: ["},
		"a root not the one bound":  {func(_ *Tree, sm *spinMachine, _ Options) { sm.Root = "other" }, `one writable root, "other"`},
		"another shape":             {func(_ *Tree, _ *spinMachine, o Options) { o["memory"] = "128" }, "the run's memory is 128, and spin boots 2048"},
		"a tree's flag past spin's": {func(t *Tree, _ *spinMachine, _ Options) { t.Manifest.Boot = []string{"--lockdown=none"} }, "--lockdown is spin's"},
		"a run's flag past spin's":  {func(_ *Tree, _ *spinMachine, o Options) { o["flags"] = "--append x" }, "--append is spin's"},
		"no swtpm":                  {func(t *Tree, _ *spinMachine, _ Options) { _ = os.Remove(filepath.Join(t.Dir, "bin", "swtpm")) }, "swtpm"},
		"no release":                {func(t *Tree, _ *spinMachine, _ Options) { t.Dir = filepath.Join(t.Dir, "none") }, "not a whole machine"},
	} {
		tree, sm := spinRelease(t)
		o := spinShape()
		tc.edit(tree, sm, o)
		if got, err := spinBoot(tree, sm, o); err == nil || !strings.Contains(err.Error(), tc.why) || got != nil {
			t.Errorf("%s: spinBoot = %q, %v; want it refused saying %q", name, got, err, tc.why)
		}
	}
}

// pcrsSay is a tree's spin-machine that prints what is in the file said, or fails when there is
// none: a release's `spin-machine pcrs`, its answer the test's.
func pcrsSay(t *testing.T, tree *Tree) (said string) {
	t.Helper()
	said = filepath.Join(t.TempDir(), "pcrs")
	write(t, tree.SpinMachine(), []byte("#!/bin/sh\nexec cat "+said+"\n"))
	return said
}

// measures is what the firmware measures of a boot of s with a TPM, the parameters appended after
// spin's, as `spin-machine pcrs` prints it.
func measures(s machine.Spec, appended string) string {
	s.Cmdline.Extra = append(slices.Clone(s.Cmdline.Extra), strings.Fields(appended)...)
	s.TPM.State = "/a/tpm"
	var b strings.Builder
	for _, bank := range machine.PCRBanks {
		pcrs := s.PCRs(bank)
		for _, pcr := range slices.Sorted(maps.Keys(pcrs)) {
			fmt.Fprintf(&b, "%s %d %x\n", bank.Name, pcr, pcrs[pcr])
		}
	}
	return b.String()
}

// The lab boots spin's machine only when what the firmware measures of its boot, the tree's own
// parameters added, is what it measures of spin's machine with a TPM: a boot measured otherwise,
// or not measured at all, is refused.
func TestSpinsMachineIsMeasuredAsTheLabBootsIt(t *testing.T) {
	tree, sm := spinRelease(t)
	said := pcrsSay(t, tree)
	want := measures(sm.Spec, "lab.b=2")
	if want == "" {
		t.Fatal("a machine with a TPM measures nothing")
	}
	write(t, said, []byte(want))
	if err := tree.samePCRs(sm); err != nil {
		t.Errorf("the boot measured as spin's machine: %v", err)
	}
	if sm.Spec.TPM.State != "" || len(sm.Spec.Cmdline.Extra) != 1 {
		t.Errorf("measuring changed spin's machine: %+v", sm.Spec)
	}
	write(t, said, []byte(strings.Replace(want, "sha256 4 ", "sha256 4 00", 1)))
	if err := tree.samePCRs(sm); err == nil || !strings.Contains(err.Error(), "spin's machine measures") {
		t.Errorf("a boot measured otherwise: %v", err)
	}
	_ = os.Remove(said)
	if err := tree.samePCRs(sm); err == nil || !strings.Contains(err.Error(), "its PCRs") {
		t.Errorf("a boot not measured: %v", err)
	}
}

// A spin machine is what spin's runner wrote of a shirudo guest: anything the lab's Spec has no
// field for, or another guest, is refused.
func TestSpinsMachineIsReadOnlyWhenTheLabKnowsAllOfIt(t *testing.T) {
	sm, err := readSpinMachine([]byte(`{"Guest":"shirudo","Spec":{"Initrd":"/i","BootCPUs":1},"Root":"root","Extensions":[{"Serial":"supervisor","Path":"/s"}]}`))
	if err != nil || sm.Spec.Initrd != "/i" || sm.Spec.BootCPUs != 1 || sm.Root != "root" || len(sm.Extensions) != 1 || sm.Extensions[0].Path != "/s" {
		t.Fatalf("readSpinMachine = %+v, %v", sm, err)
	}
	for name, tc := range map[string]struct{ json, why string }{
		"a field the lab has not": {`{"Guest":"shirudo","Spec":{"Balloon":true}}`, "unknown field"},
		"a plain guest":           {`{"Guest":"plain"}`, `a "plain" machine`},
		"not a machine":           {`[]`, "reading spin's machine"},
	} {
		if sm, err := readSpinMachine([]byte(tc.json)); err == nil || !strings.Contains(err.Error(), tc.why) {
			t.Errorf("%s: readSpinMachine = %+v, %v; want it refused saying %q", name, sm, err, tc.why)
		}
	}
}

// supervisorTools is a tree whose qemu-img, debugfs and e2fsck write their output and record their
// arguments, except fails, which exits 1, and a spin with a supervisor's extension.
func supervisorTools(t *testing.T, fails string) (*Tree, *Spin, string) {
	t.Helper()
	dir, calls := t.TempDir(), filepath.Join(t.TempDir(), "calls")
	for _, tool := range []string{"qemu-img", "debugfs", "e2fsck"} {
		body := "#!/bin/sh\necho " + tool + " \"$@\" >> " + calls + "\nfor a; do last=$a; done\n: > \"$last\"\n"
		if tool == fails {
			body = "#!/bin/sh\nexit 1\n"
		}
		write(t, filepath.Join(dir, "bin", tool), []byte(body))
	}
	spin := &Spin{Version: "v1", Dir: t.TempDir()}
	write(t, spin.Supervisor(), []byte("spin's supervisor"))
	sealed(t)
	return &Tree{Dir: dir}, spin, calls
}

// The supervisor's stand-in is spin's extension with spinSupervisor in place of its binary, the
// binary kept beside it, checked whole and handed read-only; a step that fails makes none.
func TestTheSupervisorsStandInIsSpinsExtensionWithItsBinaryReplaced(t *testing.T) {
	tree, spin, calls := supervisorTools(t, "")
	dir := t.TempDir()
	ext, err := standInSupervisor(tree, spin, dir)
	if err != nil || ext != filepath.Join(dir, "supervisor.qcow2") {
		t.Fatalf("standInSupervisor = %q, %v", ext, err)
	}
	if fi, err := os.Stat(ext); err != nil || fi.Mode().Perm() != 0o444 {
		t.Errorf("the extension is %v, %v; want read-only", fi, err)
	}
	if got := read(t, filepath.Join(dir, "spin-supervisor")); got != spinSupervisor {
		t.Errorf("the stand-in written is %q", got)
	}
	if got := read(t, filepath.Join(dir, "supervisor.debugfs")); !strings.HasPrefix(got, "ln /bin/spin-supervisor /bin/spin-supervisor.real\nunlink /bin/spin-supervisor\nwrite ") {
		t.Errorf("debugfs was asked %q", got)
	}
	raw := filepath.Join(dir, "supervisor.raw")
	wantCalls := "qemu-img convert -O raw " + spin.Supervisor() + " " + raw + "\n" +
		"debugfs -w -f " + filepath.Join(dir, "supervisor.debugfs") + " " + raw + "\n" +
		"e2fsck -fn " + raw + "\n" +
		"qemu-img convert -f raw -O qcow2 " + raw + " " + ext + "\n"
	if got := read(t, calls); got != wantCalls {
		t.Errorf("the tools ran\n%s\nwant\n%s", got, wantCalls)
	}
	if _, err := os.Stat(raw); err == nil {
		t.Error("the raw image was left behind")
	}
	for _, tool := range []string{"qemu-img", "debugfs", "e2fsck"} {
		tree, spin, _ := supervisorTools(t, tool)
		if ext, err := standInSupervisor(tree, spin, t.TempDir()); err == nil {
			t.Errorf("with %s failing, the stand-in is %q", tool, ext)
		}
	}
	for _, f := range []string{"spin-supervisor", "supervisor.debugfs"} {
		tree, spin, _ := supervisorTools(t, "")
		dir := t.TempDir()
		if err := os.Mkdir(filepath.Join(dir, f), 0o755); err != nil {
			t.Fatal(err)
		}
		if ext, err := standInSupervisor(tree, spin, dir); err == nil || !strings.Contains(err.Error(), "writing") {
			t.Errorf("with no %s written, the stand-in is %q, %v", f, ext, err)
		}
	}
}

// spin's control plane makes the shirudo bootstrap with the tree's e2fsprogs, where its signer
// finds e2fsprogs and the config mkfs.ext4 reads, never the host's: a bench host's mkfs.ext4 is
// 1.47.0, which shirudo-gen-image refuses (lab.yml 49821435475).
func TestSpinsControlPlaneMakesTheBootstrapWithTheTreesE2fsprogs(t *testing.T) {
	spin, tree := spinMakes(t), spinTree(t, "A", true)
	if _, err := tree.makeSpin(t.Context(), spin, t.TempDir(), spinShape(), io.Discard); err != nil {
		t.Fatal(err)
	}
	binds := map[string]string{}
	for _, arg := range strings.Split(read(t, filepath.Join(spin.Dir, "sudo.args")), "\n") {
		if bind, ok := strings.CutPrefix(arg, "BindReadOnlyPaths="); ok {
			from, at, _ := strings.Cut(bind, ":")
			binds[at] = from
		}
	}
	want := map[string]string{
		"/usr/sbin/mkfs.ext4": filepath.Join(tree.Dir, "bin", "mkfs.ext4"),
		"/usr/sbin/debugfs":   filepath.Join(tree.Dir, "bin", "debugfs"),
		"/etc/mke2fs.conf":    filepath.Join(tree.Dir, "e2fsprogs", "mke2fs.conf"),
	}
	if !reflect.DeepEqual(binds, want) {
		t.Errorf("spin's control plane runs with %v bound, want %v", binds, want)
	}
}

// spin's control plane makes the shirudo bootstrap with the llvm-strip shirudo-gen-runtime runs,
// which a bench host has none of, from the tree's own LLVM: added to its unit's /usr as a system
// extension any host takes, which holds that and nothing else, so no directory of the host's /usr is
// hidden (lab.yml 49824187813).
func TestSpinsControlPlaneMakesTheBootstrapWithTheTreesStrip(t *testing.T) {
	spin, tree := spinMakes(t), spinTree(t, "A", true)
	if _, err := tree.makeSpin(t.Context(), spin, t.TempDir(), spinShape(), io.Discard); err != nil {
		t.Fatal(err)
	}
	var extensions []string
	for _, arg := range strings.Split(read(t, filepath.Join(spin.Dir, "sudo.args")), "\n") {
		if dir, ok := strings.CutPrefix(arg, "ExtensionDirectories="); ok {
			extensions = append(extensions, dir)
		}
	}
	if len(extensions) != 1 {
		t.Fatalf("spin's control plane runs with the extensions %q, want one", extensions)
	}
	ext := extensions[0]
	files := map[string]string{}
	err := filepath.WalkDir(ext, func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		rel, _ := filepath.Rel(ext, path)
		if d.Type()&fs.ModeSymlink != 0 {
			to, err := os.Readlink(path)
			files[rel] = "-> " + to
			return err
		}
		files[rel] = read(t, path)
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]string{
		"usr/bin/llvm-strip": "-> " + filepath.Join(tree.Dir, "shirudo-operator", "libexec", "shirudo", "llvm", "bin", "llvm-strip"),
		"usr/lib/extension-release.d/extension-release." + filepath.Base(ext): "ID=_any\n",
	}
	if !reflect.DeepEqual(files, want) {
		t.Errorf("the extension holds %q, want %q", files, want)
	}
}

// A spin machine's TPM is the one spin's runner says it enrolled under the machine's state, and
// none when the runner fails.
func TestASpinMachinesTPMIsTheOneSpinsRunnerEnrolled(t *testing.T) {
	spin := &Spin{Dir: t.TempDir()}
	write(t, spin.Runner(), []byte("#!/bin/sh\n[ \"$*\" = \"lab tpm --machine /tree --state /state\" ] || exit 1\necho /state/tpm\n"))
	if dir, err := spinTPM(spin, &Tree{Dir: "/tree"}, "/state"); err != nil || dir != "/state/tpm" {
		t.Errorf("spinTPM = %q, %v", dir, err)
	}
	write(t, spin.Runner(), []byte("#!/bin/sh\necho no swtpm >&2\nexit 1\n"))
	if dir, err := spinTPM(spin, &Tree{Dir: "/tree"}, "/state"); err == nil || !strings.Contains(err.Error(), "no swtpm") {
		t.Errorf("spinTPM of a runner that failed = %q, %v", dir, err)
	}
}

// Each boot of a spin machine is given its own copy of the TPM spin's runner enrolled, as a new
// workspace's: what a boot before it wrote to its copy is not in the next one's.
func TestEachBootOfASpinMachineHasACopyOfTheEnrolledTPM(t *testing.T) {
	enrolled := t.TempDir()
	write(t, filepath.Join(enrolled, "tpm2-00.permall"), []byte("enrolled"))
	m := &Measurement{Dir: t.TempDir(), spin: &spinMachine{tpm: enrolled}}
	dir, err := m.spinTPM()
	if err != nil || dir == enrolled || read(t, filepath.Join(dir, "tpm2-00.permall")) != "enrolled" {
		t.Fatalf("spinTPM = %q, %v; want a copy of %s", dir, err, enrolled)
	}
	write(t, filepath.Join(dir, "tpm2-00.permall"), []byte("booted"))
	write(t, filepath.Join(dir, "written"), nil)
	if again, err := m.spinTPM(); err != nil || read(t, filepath.Join(again, "tpm2-00.permall")) != "enrolled" {
		t.Errorf("the next boot's TPM = %q, %v; want the enrolled one again", again, err)
	}
	if _, err := os.Stat(filepath.Join(dir, "written")); err == nil {
		t.Error("the next boot's TPM holds what the boot before it wrote")
	}
	if read(t, filepath.Join(enrolled, "tpm2-00.permall")) != "enrolled" {
		t.Error("a boot wrote to the TPM spin's runner enrolled")
	}
	m.spin.tpm = filepath.Join(enrolled, "none")
	if _, err := m.spinTPM(); err == nil {
		t.Error("a TPM spin's runner did not enroll was copied")
	}
}

// fs-verity is turned on for a file, which then measures, and left on for one that has it; a
// filesystem without it is skipped, as a tmpfs is.
func TestAnExtensionIsMeasuredByFsVerity(t *testing.T) {
	path := filepath.Join(t.TempDir(), "extension")
	write(t, path, bytes.Repeat([]byte("x"), 8192))
	if err := enableVerity(path); errors.Is(err, unix.EOPNOTSUPP) || errors.Is(err, unix.ENOTTY) {
		t.Skipf("%s has no fs-verity: %v", filepath.Dir(path), err)
	} else if err != nil {
		t.Fatal(err)
	}
	var st unix.Statx_t
	if err := unix.Statx(unix.AT_FDCWD, path, 0, unix.STATX_BASIC_STATS, &st); err != nil || st.Attributes&unix.STATX_ATTR_VERITY == 0 {
		t.Errorf("the file is not measured: %#x, %v", st.Attributes, err)
	}
	if err := enableVerity(path); err != nil {
		t.Errorf("a file measured already: %v", err)
	}
	if err := enableVerity(filepath.Join(t.TempDir(), "none")); err == nil {
		t.Error("a file that is not there was measured")
	}
}

// spinProbe is a recorder whose machine is spin's unless the run asks for another, as ssh-first's.
type spinProbe struct{ recorder }

func (*spinProbe) Options() []Option { return sshFirst{}.Options() }

// Only a probe whose machine is spin's boots it, and only logged into on spin's path.
func TestSpinsMachineIsBootedOnlyByAProbeThatBootsItAndOnSpinsPath(t *testing.T) {
	if _, err := settle(&recorder{}, Options{"machine": machineSpin}); err == nil || !strings.Contains(err.Error(), "recorder does not boot spin's machine") {
		t.Errorf("a probe whose machine is shirudo asked for spin's: %v", err)
	}
	if _, err := settle(&spinProbe{}, Options{"login": "lane"}); err == nil || !strings.Contains(err.Error(), `login=spin, not "lane"`) {
		t.Errorf("spin's machine logged into on the lane's path: %v", err)
	}
	if o, err := settle(&spinProbe{}, nil); err != nil || o["machine"] != machineSpin || o["login"] != "spin" {
		t.Errorf("settle = %v, %v; want spin's machine on spin's path", o, err)
	}
	if o, err := settle(&spinProbe{}, Options{"machine": machinePlain, "login": "lane"}); err != nil || o["machine"] != machinePlain {
		t.Errorf("a probe whose machine is spin's asked for the plain one: %v, %v", o, err)
	}
}

// An experiment that boots spin's machine makes it with the spin release it was given, before
// anything is measured: with none, or one that cannot be had, or a machine that cannot be made,
// nothing is measured. A tree that does not boot it asks for no spin release.
func TestAnExperimentMakesSpinsMachineWithTheSpinItWasGiven(t *testing.T) {
	file := filepath.Join(t.TempDir(), "a file")
	write(t, file, nil)
	unfetchable := func(context.Context) (*Spin, error) { return nil, errors.New("no such release") }
	for name, tc := range map[string]struct {
		spin    func(context.Context) (*Spin, error)
		scratch string
		why     string
	}{
		"no spin given":      {nil, t.TempDir(), "tree A boots spin's machine, and the experiment was given no spin release to make it"},
		"a spin not fetched": {unfetchable, t.TempDir(), "the spin release that makes spin's machine: no such release"},
		"a machine not made": {func(context.Context) (*Spin, error) { return &Spin{Dir: t.TempDir()}, nil }, file, "making tree A's spin machine"},
	} {
		p := &spinProbe{recorder{phases: 1, rows: []string{"x"}}}
		_, err := Experiment{Probe: p, Trees: trees("A"), Reps: 1, Spin: tc.spin, Scratch: tc.scratch, Log: io.Discard}.Run(t.Context())
		if err == nil || !strings.Contains(err.Error(), tc.why) || len(p.calls) != 0 {
			t.Errorf("%s: %v, measuring %v; want nothing measured and %q", name, err, p.calls, tc.why)
		}
	}
	p := &spinProbe{recorder{phases: 1, rows: []string{"x"}}}
	if _, err := (Experiment{Probe: p, Trees: trees("A"), Reps: 1, Options: Options{"machine": machinePlain, "login": "lane"}, Spin: unfetchable,
		Scratch: t.TempDir(), Log: io.Discard}).Run(t.Context()); err != nil || len(p.calls) != 1 {
		t.Errorf("a run on the plain machine: %v, measuring %v", err, p.calls)
	}
}

// spin's machine is made with each extension read-only and measured by fs-verity, on a filesystem
// of the tree's mkfs.ext4 that has it, as a host hands spin's runner one, and with the TPM spin's
// runner enrolled under the machine's state.
func TestSpinsMachineIsMadeWithSealedExtensionsAndItsEnrolledTPM(t *testing.T) {
	spin, tree := spinMakes(t), spinTree(t, "A", true)
	asked := sealed(t)
	dir := t.TempDir()
	sm, err := tree.makeSpin(t.Context(), spin, dir, spinShape(), io.Discard)
	if err != nil {
		t.Fatal(err)
	}
	sealedAt := filepath.Join(dir, "sealed")
	want := []string{filepath.Join(sealedAt, "supervisor.qcow2"), filepath.Join(sealedAt, "shirudo.qcow2")}
	if !slices.Equal(*asked, want) {
		t.Errorf("fs-verity was turned on for %q, want %q", *asked, want)
	}
	for _, ext := range want {
		if fi, err := os.Stat(ext); err != nil || fi.Mode().Perm() != 0o444 {
			t.Errorf("%s is %v, %v; want read-only", ext, fi, err)
		}
	}
	for _, left := range []string{"supervisor.qcow2", "shirudo.qcow2"} {
		if _, err := os.Stat(filepath.Join(dir, left)); err == nil {
			t.Errorf("%s was left beside its sealed copy", left)
		}
	}
	if sm.tpm != filepath.Join(dir, "state", "tpm") || sm.dir != dir {
		t.Errorf("the machine's TPM is %q in %q, want the one spin's runner enrolled under its state", sm.tpm, sm.dir)
	}
}

// The sealed extensions' filesystem is an ext4 with fs-verity, owned by the caller, mounted by
// loop; one that cannot be made or mounted makes no spin machine.
func TestTheSealedExtensionsAreOnAFilesystemWithFsVerity(t *testing.T) {
	tree := spinTree(t, "A", true)
	mkfs := filepath.Join(tree.Dir, "bin", "mkfs.ext4")
	write(t, mkfs, []byte("#!/bin/sh\nprintf '%s\\n' \"$@\" > "+mkfs+".args\n"))
	bin := t.TempDir()
	write(t, filepath.Join(bin, "sudo"), []byte("#!/bin/sh\nprintf '%s\\n' \"$@\" > "+filepath.Join(bin, "sudo.args")+"\n"))
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	dir := t.TempDir()
	mnt, err := mountSealed(tree, dir)
	if err != nil || mnt != filepath.Join(dir, "sealed") {
		t.Fatalf("mountSealed = %q, %v", mnt, err)
	}
	img := filepath.Join(dir, "sealed.img")
	if fi, err := os.Stat(img); err != nil || fi.Size() != sealedSize {
		t.Errorf("the filesystem's image is %v, %v", fi, err)
	}
	owner := fmt.Sprintf("root_owner=%d:%d", os.Getuid(), os.Getgid())
	if got, want := read(t, mkfs+".args"), "-q\n-O\nverity\n-E\n"+owner+"\n"+img+"\n"; got != want {
		t.Errorf("mkfs.ext4 was asked %q, want %q", got, want)
	}
	if got, want := read(t, filepath.Join(bin, "sudo.args")), "mount\n-o\nloop\n"+img+"\n"+mnt+"\n"; got != want {
		t.Errorf("sudo was asked %q, want %q", got, want)
	}
	for name, fail := range map[string]string{"mkfs.ext4": mkfs, "sudo": filepath.Join(bin, "sudo")} {
		write(t, fail, []byte("#!/bin/sh\nexit 1\n"))
		if mnt, err := mountSealed(tree, t.TempDir()); err == nil {
			t.Errorf("with %s failing, the filesystem is %q", name, mnt)
		}
		write(t, fail, []byte("#!/bin/sh\n"))
	}
	if mnt, err := mountSealed(tree, filepath.Join(dir, "none")); err == nil {
		t.Errorf("a filesystem made where there is no directory: %q", mnt)
	}
}

// The sealed extensions' filesystem is unmounted where a machine was made, and nothing is asked
// where none was.
func TestTheSealedExtensionsAreUnmountedWhereAMachineWasMade(t *testing.T) {
	bin := t.TempDir()
	asked := filepath.Join(bin, "sudo.args")
	write(t, filepath.Join(bin, "sudo"), []byte("#!/bin/sh\nprintf '%s\\n' \"$@\" >> "+asked+"\n"))
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	unmountSealed(t.TempDir())
	if _, err := os.Stat(asked); err == nil {
		t.Errorf("sudo was asked %q where no machine was made", read(t, asked))
	}
	dir := t.TempDir()
	if err := os.Mkdir(filepath.Join(dir, "sealed"), 0o755); err != nil {
		t.Fatal(err)
	}
	unmountSealed(dir)
	if got, want := read(t, asked), "umount\n-q\n"+filepath.Join(dir, "sealed")+"\n"; got != want {
		t.Errorf("sudo was asked %q, want %q", got, want)
	}
}

// An extension is sealed only once, and only one that is there: a second of the same name, or one
// not made, is refused.
func TestAnExtensionIsSealedOnce(t *testing.T) {
	sealed(t)
	dir, to := t.TempDir(), t.TempDir()
	ext := filepath.Join(dir, "shirudo.qcow2")
	write(t, ext, []byte("shirudo"))
	got, err := sealExtension(ext, to)
	if err != nil || got != filepath.Join(to, "shirudo.qcow2") || read(t, got) != "shirudo" {
		t.Fatalf("sealExtension = %q, %v", got, err)
	}
	write(t, ext, []byte("again"))
	if got, err := sealExtension(ext, to); err == nil || read(t, filepath.Join(to, "shirudo.qcow2")) != "shirudo" {
		t.Errorf("a second extension of the name was sealed over the first: %q, %v", got, err)
	}
	if got, err := sealExtension(filepath.Join(dir, "none"), to); err == nil {
		t.Errorf("an extension not made was sealed: %q", got)
	}
}
