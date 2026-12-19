// SPDX-License-Identifier: Apache-2.0

package lab

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	xssh "golang.org/x/crypto/ssh"
	"golang.org/x/sys/unix"

	"github.com/spin-stack/machine/machine"
)

// certificateFor is the certificate line spin's runner writes for the public key login, an
// authorized_keys line: one for root, signed by a CA of its own.
func certificateFor(t *testing.T, login []byte) []byte {
	t.Helper()
	ca, err := NewKey()
	if err != nil {
		t.Fatal(err)
	}
	key, _, _, _, err := xssh.ParseAuthorizedKey(login)
	if err != nil {
		t.Fatal(err)
	}
	cert := &xssh.Certificate{Key: key, CertType: xssh.UserCert, ValidPrincipals: []string{"owner"}, ValidBefore: xssh.CertTimeInfinity}
	if err := cert.SignCert(rand.Reader, ca.Signer); err != nil {
		t.Fatal(err)
	}
	return xssh.MarshalAuthorizedKey(cert)
}

// A login to spin's machine is root's, with the certificate spin's runner wrote for the
// experiment's key, in the machine's namespace; a line that is no certificate of that key is none.
func TestTheLoginToSpinsMachineIsTheCertificateSpinsRunnerWrote(t *testing.T) {
	k, err := NewKey()
	if err != nil {
		t.Fatal(err)
	}
	line, net := certificateFor(t, k.public), &SpinNet{}
	got, err := k.certified(line, net)
	if err != nil {
		t.Fatal(err)
	}
	if offered := xssh.MarshalAuthorizedKey(got.Signer.PublicKey()); !bytes.Equal(offered, line) || got.User() != "root" || got.net != net {
		t.Errorf("the login offers %s as %s in %v; want spin's runner's certificate, as root, in the machine's namespace", offered, got.User(), got.net)
	}
	other, err := NewKey()
	if err != nil {
		t.Fatal(err)
	}
	for name, tc := range map[string]struct {
		line []byte
		why  string
	}{
		"nothing read":                {nil, "reading the login's certificate"},
		"a key":                       {k.public, "the login's certificate is a " + xssh.KeyAlgoMLDSA44Ed25519},
		"a certificate for other key": {certificateFor(t, other.public), "logging in with the certificate"},
	} {
		if got, err := k.certified(tc.line, net); err == nil || !strings.Contains(err.Error(), tc.why) {
			t.Errorf("%s: certified = %+v, %v; want %q", name, got, err, tc.why)
		}
	}
}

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
// spinRelease's machine: one the tree's spin-machine boots when made is true, and otherwise
// refuses, as a spin-machine with no boot --spec does. The spin-machine keeps what it was asked,
// one argument a line, in spin-machine.args beside it.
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
	answer := "exit 0"
	if !made {
		answer = "echo 'flag provided but not defined: -spec' >&2; exit 2"
	}
	write(t, tree.SpinMachine(), []byte("#!/bin/sh\nprintf '%s\\n' \"$@\" > "+tree.SpinMachine()+".args\n"+answer+"\n"))
	return tree
}

// spinShape is the run's shape spinRelease's machine is in.
func spinShape() Options {
	return Options{"cpus": "1", "max-cpus": "16", "memory": "2048", "max-memory": "8192", "hotplug-disks": "16"}
}

// A spin machine is what spin's runner wrote of a shirudo guest: anything the lab's Spec has no
// field for, or another guest, is refused.
func TestSpinsMachineIsReadOnlyWhenTheLabKnowsAllOfIt(t *testing.T) {
	sm, err := readSpinMachine([]byte(`{"Guest":"shirudo","Spec":{"Initrd":"/i","BootCPUs":1},"Root":"root","Extensions":[{"Serial":"supervisor","Path":"/s"}],"Checkpoint":{"any":1}}`))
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
// workspace's: what a boot before it or beside it wrote to its copy is not in the next one's.
func TestEachBootOfASpinMachineHasACopyOfTheEnrolledTPM(t *testing.T) {
	enrolled := t.TempDir()
	write(t, filepath.Join(enrolled, "tpm2-00.permall"), []byte("enrolled"))
	m := &Measurement{Dir: t.TempDir()}
	dir, err := m.copyTPM(enrolled)
	if err != nil || dir == enrolled || read(t, filepath.Join(dir, "tpm2-00.permall")) != "enrolled" {
		t.Fatalf("copyTPM = %q, %v; want a copy of %s", dir, err, enrolled)
	}
	write(t, filepath.Join(dir, "tpm2-00.permall"), []byte("booted"))
	write(t, filepath.Join(dir, "written"), nil)
	again, err := m.copyTPM(enrolled)
	if err != nil || again == dir || read(t, filepath.Join(again, "tpm2-00.permall")) != "enrolled" {
		t.Errorf("the next boot's TPM = %q, %v; want the enrolled one again, beside %s", again, err, dir)
	}
	if _, err := os.Stat(filepath.Join(again, "written")); err == nil {
		t.Error("the next boot's TPM holds what the boot before it wrote")
	}
	if read(t, filepath.Join(dir, "tpm2-00.permall")) != "booted" {
		t.Error("the next boot's TPM took the place of one a boot beside it may be running on")
	}
	if read(t, filepath.Join(enrolled, "tpm2-00.permall")) != "enrolled" {
		t.Error("a boot wrote to the TPM spin's runner enrolled")
	}
	if _, err := m.copyTPM(filepath.Join(enrolled, "none")); err == nil {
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
	p = &spinProbe{recorder{phases: 1, rows: []string{"x"}}}
	spin := spinMakes(t)
	if _, err := (Experiment{Probe: p, Trees: []*Tree{spinTree(t, "A", true)}, Reps: 1, Spin: func(context.Context) (*Spin, error) { return spin, nil },
		Scratch: t.TempDir(), Log: io.Discard}).Run(t.Context()); err != nil || len(p.calls) != 1 {
		t.Errorf("a run on spin's machine: %v, measuring %v", err, p.calls)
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
	want := []string{filepath.Join(sealedAt, "spin-supervisor.qcow2"), filepath.Join(sealedAt, "shirudo.qcow2")}
	if !slices.Equal(*asked, want) {
		t.Errorf("fs-verity was turned on for %q, want %q", *asked, want)
	}
	for _, ext := range want {
		if fi, err := os.Stat(ext); err != nil || fi.Mode().Perm() != 0o444 {
			t.Errorf("%s is %v, %v; want read-only", ext, fi, err)
		}
	}
	if got := read(t, filepath.Join(sealedAt, "spin-supervisor.qcow2")); got != "spin's supervisor" || read(t, spin.Supervisor()) != got {
		t.Errorf("the supervisor's extension is %q; want spin's own, which the next machine is made with too", got)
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

// spin's machine is booted as spin's runner made it, in one spin-machine boot of its Spec: its root
// bound and its extensions attached, the launch's own given, the tree's parameters after spin's,
// then the probe's flags, the run's and the tree's.
func TestSpinsMachineIsBootedAsOneLaunchOfItsSpec(t *testing.T) {
	tree, sm := spinRelease(t)
	sm.spec = "/m/spec.json"
	sm.Extensions = []struct{ Serial, Path string }{{"supervisor", "/m/supervisor.qcow2"}, {"shirudo", "/m/shirudo.qcow2"}}
	tree.Manifest.Boot = []string{"--tree"}
	o := spinShape()
	o["flags"] = "--run"
	o["nic"] = "true"
	got := sm.launchArgs(tree, o, "/tpm", "/q", 11, append(sm.diskArgs("/o.qcow2"), "--console", "file:/dev/stdout")...)
	want := []string{"boot", "--spec", "/m/spec.json", "--release", tree.Dir, "--tpm", "/tpm", "--qmp", "/q", "--vsock-cid", "11",
		"--tap", "spin0", "--append", "lab.b=2", "--disk", "/o.qcow2", "--disk-serial", "root", "--extension", "supervisor=/m/supervisor.qcow2",
		"--extension", "shirudo=/m/shirudo.qcow2", "--console", "file:/dev/stdout", "--run", "--tree"}
	if !slices.Equal(got, want) {
		t.Errorf("launchArgs =\n%q\nwant\n%q", got, want)
	}
	tree.Manifest.Append = ""
	if got := sm.launchArgs(tree, spinShape(), "/t", "/q", 9); slices.Contains(got, "--append") || slices.Contains(got, "--tap") {
		t.Errorf("a tree with no parameters of its own, with no NIC, is booted with %q", got)
	}
}

// spin's machine is made only when the tree's spin-machine boots its Spec with the flags a boot
// gives, the run's shape is spin's, and no tree or run gives parameters past the tree's own; the
// machine's Spec is written for the boot, as spin's runner made it.
func TestSpinsMachineIsMadeOnlyWhenTheTreeBootsItAsSpinMadeIt(t *testing.T) {
	spin := spinMakes(t)
	tree := spinTree(t, "A", true)
	dir := t.TempDir()
	sm, err := tree.makeSpin(t.Context(), spin, dir, spinShape(), io.Discard)
	if err != nil {
		t.Fatal(err)
	}
	var spec machine.Spec
	if err := readJSON(sm.spec, &spec); err != nil || !reflect.DeepEqual(spec, sm.Spec) {
		t.Errorf("the Spec written for the boot is %+v, %v; want spin's %+v", spec, err, sm.Spec)
	}
	asked := strings.Split(strings.TrimSpace(read(t, tree.SpinMachine()+".args")), "\n")
	want := append([]string{"args"}, sm.launchArgs(tree, spinShape(), "-", filepath.Join(dir, "check.qmp"), 3, sm.diskArgs(tree.Rootfs())...)[1:]...)
	if !slices.Equal(asked, want) {
		t.Errorf("the tree's spin-machine was asked %q, want %q: its command line, booting nothing", asked, want)
	}
	for name, tc := range map[string]struct {
		edit func(*Tree, Options)
		made bool
		why  string
	}{
		"a spin-machine that cannot boot it": {func(*Tree, Options) {}, false, "would not boot it: exit status 2: flag provided but not defined: -spec"},
		"another shape":                      {func(_ *Tree, o Options) { o["memory"] = "128" }, true, "the run's memory is 128, and spin boots 2048"},
		"a tree's parameters past its own":   {func(t *Tree, _ Options) { t.Manifest.Boot = []string{"--append=x"} }, true, "the tree or the run gives another"},
		"a run's parameters past the tree's": {func(_ *Tree, o Options) { o["flags"] = "--append x" }, true, "the tree or the run gives another"},
	} {
		tree, o := spinTree(t, "A", tc.made), spinShape()
		tc.edit(tree, o)
		if sm, err := tree.makeSpin(t.Context(), spin, t.TempDir(), o, io.Discard); err == nil || !strings.Contains(err.Error(), tc.why) {
			t.Errorf("%s: makeSpin = %+v, %v; want it refused saying %q", name, sm, err, tc.why)
		}
	}
}

// onSpins is a Measurement on spin's machine of a tree whose spin-machine is the script boots, with
// a runner that says what it was asked, one line a verb, in the file returned, certifies the
// experiment's login and serves on (carry), and otherwise runs the script verbs.
func onSpins(t *testing.T, boots, verbs string) (*Measurement, string) {
	t.Helper()
	tree, sm := spinTree(t, "A", true), &spinMachine{Root: "root", spec: "/m/spec.json", plan: "/m/plan.json", tpm: t.TempDir()}
	write(t, tree.SpinMachine(), []byte("#!/bin/sh\nprintf '%s\\n' \"$@\" > "+tree.SpinMachine()+".args\n"+boots+"\n"))
	key, err := NewKey()
	if err != nil {
		t.Fatal(err)
	}
	spin := &Spin{Dir: t.TempDir()}
	cert, asked := filepath.Join(spin.Dir, "cert"), filepath.Join(spin.Dir, "asked")
	write(t, cert, certificateFor(t, key.public))
	write(t, spin.Runner(), []byte("#!/bin/sh\necho \"$*\" >> "+asked+"\n"+verbs+"\n[ \"$2\" = carry ] && cat "+cert+" && exec sleep 300\nexit 0\n"))
	m := &Measurement{Tree: tree, Options: spinShape(), Dir: t.TempDir(), Key: key, Spin: spin, spin: sm, log: io.Discard}
	t.Cleanup(func() {
		for _, f := range m.cleanup {
			f()
		}
	})
	return m, asked
}

// A workspace on spin's machine has what a start gives one before its launch: a root with nothing
// of the lab's in it, a TPM of its own, and spin's runner serving its guest its run, with the login
// it certified. Its machine is then launched as a start launches it - spin's Spec, the workspace's
// own, the probe's launch flags - with spin's runner asked for the guest's handoff, and the runner
// serves until the machine is stopped.
func TestABootIsSpinsLaunchOfItsSpecServedByItsRunner(t *testing.T) {
	m, asked := onSpins(t, "", "")
	ws, err := m.Workspace(t.Context(), "o.qcow2") // an edit of its overlay would want root
	if err != nil {
		t.Fatal(err)
	}
	cid := fmt.Sprint(ws.CID)
	carry := strings.Fields(read(t, asked))
	if want := []string{"lab", "carry", "--cid", cid, "--login"}; len(carry) != 6 || !slices.Equal(carry[:5], want) || read(t, carry[5]) != string(m.Key.public) {
		t.Errorf("spin's runner was asked %q; want %q with the experiment's key", carry, want)
	}
	if _, certified := ws.Key.Signer.PublicKey().(*xssh.Certificate); !certified || ws.Overlay != filepath.Join(m.Dir, "o.qcow2") || filepath.Dir(ws.tpm) != m.Dir {
		t.Errorf("the workspace is %+v; want it logged into with a certificate, with a TPM of its own", ws)
	}
	mc, handedOff, err := m.Boot(nil, ws, "/q", "--console", "file:/c")
	if err != nil {
		t.Fatal(err)
	}
	<-mc.Done()
	booted := strings.Split(strings.TrimSpace(read(t, m.Tree.SpinMachine()+".args")), "\n")
	if want := m.spin.launchArgs(m.Tree, m.Options, ws.tpm, "/q", ws.CID, append(m.spin.diskArgs(ws.Overlay), "--console", "file:/c")...); !slices.Equal(booted, want) {
		t.Errorf("spin's machine was booted with %q, want %q", booted, want)
	}
	if err := handedOff(); err != nil || !strings.HasSuffix(read(t, asked), "\nlab handoff --plan /m/plan.json --cid "+cid+"\n") {
		t.Errorf("the guest's handoff: %v; spin's runner was asked %q", err, read(t, asked))
	}
	select {
	case <-ws.carry.ended:
		t.Errorf("spin's runner stopped serving the guest with its machine not stopped: %v", ws.carry.lost)
	default:
	}
	mc.Stop()
	<-ws.carry.ended
}

// A checkpoint of spin's machine is resumed on the machine spin's runner makes for it, from what it
// launched, the state and the claim of the handoff: held with nothing of its disks, the checkpoint's
// overlay and extensions given at the load, its TPM the one enrolled for it, its context id and run
// its own. What spin's Resume does once the guest runs, spin's runner does over the monitor, and one
// that cannot loses the measurement.
func TestARestoreIsSpinsResumeOfTheCheckpoint(t *testing.T) {
	resumes := `[ $2 = resume ] && echo '{"Guest": "shirudo", "Spec": {"Restore": true}, "Root": "root", "Extensions": [{"Serial": "supervisor", "Path": "/s"}], "Record": {}}'
[ $2 = tpm ] && echo $6/tpm`
	m, asked := onSpins(t, "", resumes)
	m.spin.dir = "/made"
	booted, err := m.Workspace(t.Context(), "o.qcow2")
	if err != nil {
		t.Fatal(err)
	}
	c := &checkpoint{Workspace: booted, state: filepath.Join(m.Dir, "state"), claim: "/claim"}
	ws, err := m.resumption(t.Context(), c)
	if err != nil {
		t.Fatal(err)
	}
	made := filepath.Join(m.Dir, "r") + "/"
	if ws.Overlay != booted.Overlay || ws.CID == booted.CID || ws.tpm != made+"state/tpm" || ws.Key == booted.Key {
		t.Errorf("the workspace resumed is %+v, of %+v", ws, booted)
	}
	said := strings.Split(strings.TrimSpace(read(t, asked)), "\n")
	if want := "lab resume --machine " + m.Tree.Dir + " --state " + made + "state --plan /m/plan.json --from " + c.state + " --saved " + c.state +
		".json --boot-claim /claim --shirudo-bootstrap /made/bootstrap.pb"; !slices.Contains(said, want) {
		t.Errorf("spin's runner was asked %q, want %q", said, want)
	}
	if last := said[len(said)-1]; !strings.HasPrefix(last, "lab carry --cid "+fmt.Sprint(ws.CID)) {
		t.Errorf("spin's runner was last asked %q, want the resumed guest's run served", last)
	}
	mc, err := m.hold(ws, "/q")
	if err != nil {
		t.Fatal(err)
	}
	<-mc.Done()
	held := strings.Split(strings.TrimSpace(read(t, m.Tree.SpinMachine()+".args")), "\n")
	if want := ws.spin.launchArgs(m.Tree, m.Options, ws.tpm, "/q", ws.CID, "--console", "file:/q.console", "--restore"); ws.spin.spec != made+"spec.json" || !slices.Equal(held, want) {
		t.Errorf("held with %q, want %q", held, want)
	}
	if got, want := m.restoreArgs(ws, c.state, "/q"), []string{"restore", "--release", m.Tree.Dir, "--qmp", "/q", "--from", c.state,
		"--disk", ws.Overlay, "--disk-serial", "root", "--extension", "supervisor=/s"}; !slices.Equal(got, want) {
		t.Errorf("restored with %q, want %q", got, want)
	}
	m.Socks, m.values = "/socks", map[string]float64{}
	if err := m.resumed(mc, ws, "/q")(time.Now().Add(-time.Minute)); err != nil || m.values["resumed"] < 60_000 {
		t.Errorf("the resume's end: %v, recorded at %v ms", err, m.values["resumed"])
	}
	if want := "lab resumed --plan " + made + "plan.json --cid " + fmt.Sprint(ws.CID) + " --state /socks --qmp /q\n"; !strings.HasSuffix(read(t, asked), want) {
		t.Errorf("spin's runner was asked %q, want %q last", read(t, asked), want)
	}
	write(t, m.Spin.Runner(), []byte("#!/bin/sh\necho 'no monitor' >&2\nexit 1\n"))
	if err := m.resumed(mc, ws, "/q")(time.Now()); !isMiss(err) || !strings.Contains(err.Error(), "did not finish the resume: exit status 1: no monitor") {
		t.Errorf("a resume spin's runner could not finish: %v", err)
	}
	if ws, err := m.resumption(t.Context(), c); err == nil || !strings.Contains(err.Error(), "making the machine of its lab resume: exit status 1: no monitor") {
		t.Errorf("a checkpoint spin's runner does not resume: %+v, %v", ws, err)
	}
}

// The lab's machine is booted by the lab's own flags with the login's init, logged into with the
// experiment's key, and hands off as its init does.
func TestABootOfTheLabsMachineIsTheLabsOwn(t *testing.T) {
	m, asked := onSpins(t, "", "")
	m.spin, m.Options = nil, Options{"memory": "2048", "cpus": "1", "max-memory": "0", "max-cpus": "0", "hotplug-disks": "0"}
	mc, handedOff, err := m.Boot(nil, &Workspace{Overlay: "/o.qcow2", CID: 13, Key: m.Key}, "/q", "--console", "file:/c")
	if err != nil || handedOff() != nil {
		t.Fatalf("the lab's machine: %v", err)
	}
	<-mc.Done()
	booted := strings.Split(strings.TrimSpace(read(t, m.Tree.SpinMachine()+".args")), "\n")
	if want := m.BootArgs("/o.qcow2", "--vsock-cid", "13", "--qmp", "/q", "--append", m.Tree.Cmdline("/sbin/init"), "--console", "file:/c"); !slices.Equal(booted, want) {
		t.Errorf("the lab's machine was booted with %q, want %q", booted, want)
	}
	mc.Stop()
	if _, err := os.Stat(asked); err == nil {
		t.Errorf("spin's runner was asked %q of the lab's machine", read(t, asked))
	}
}

// A workspace spin's runner does not serve is none, and the runner's own words say why.
func TestAWorkspaceSpinsRunnerDoesNotServeIsNone(t *testing.T) {
	m, _ := onSpins(t, "", "echo 'no vsock of its own' >&2; exit 1")
	if ws, err := m.Workspace(t.Context(), "o.qcow2"); err == nil || !strings.Contains(err.Error(), "certified no login") || !strings.Contains(err.Error(), "exit status 1: no vsock of its own") {
		t.Errorf("Workspace = %+v, %v; want none, saying what spin's runner said", ws, err)
	}
}

// A verb of spin's runner's that fails beside a machine loses its measurement as soon as it says so,
// with what it said, whatever the probe is waiting for: a login that will never come, or the
// machine, which is stopped. spin v20261219.01's runner refused every guest's handoff at once, and
// the lab said 60 s later that sshd never accepted (lab 50527147282).
func TestAVerbOfSpinsRunnerThatFailsLosesItsMeasurementAtOnce(t *testing.T) {
	for _, waits := range []struct {
		name string
		wait func(*Measurement, *Machine, *Workspace) error
	}{
		{"the machine", func(_ *Measurement, mc *Machine, _ *Workspace) error {
			select {
			case <-mc.Done():
				return mc.Exited()
			case <-time.After(5 * time.Second):
				return errors.New("it still runs")
			}
		}},
		{"a first login", func(m *Measurement, mc *Machine, ws *Workspace) error {
			_, err := m.firstLogin(mc, ws, time.Now(), time.Now().Add(time.Minute), "true")
			return err
		}},
		{"a login", func(_ *Measurement, mc *Machine, ws *Workspace) error {
			_, err := ws.Key.LoggedIn(mc, ws.CID, time.Now())
			return err
		}},
	} {
		for verb, lost := range map[string]struct{ fails, why string }{
			"handoff": {"[ $2 = handoff ] && echo 'no guest' >&2 && exit 1", "did not see the guest hand off: exit status 1: no guest"},
			"carry":   {"[ $2 = carry ] && cat ${0%/usr/*}/cert && sleep 0.2 && echo 'no port' >&2 && exit 1", "stopped serving the guest's run: exit status 1: no port"},
		} {
			m, _ := onSpins(t, "exec sleep 300", lost.fails)
			ws, err := m.Workspace(t.Context(), "o.qcow2")
			if err != nil {
				t.Fatal(err)
			}
			t0 := time.Now()
			mc, handedOff, err := m.Boot(nil, ws, "/q")
			if err != nil {
				t.Fatal(err)
			}
			err = waits.wait(m, mc, ws)
			if took := time.Since(t0); !isMiss(err) || !strings.Contains(err.Error(), lost.why) || took > 30*time.Second {
				t.Fatalf("%s failing, waiting for %s: %v after %v; want a miss at once saying %q", verb, waits.name, err, took, lost.why)
			}
			if err := handedOff(); (err != nil) != (verb == "handoff") {
				t.Errorf("%s failing: the handoff is %v", verb, err)
			}
		}
	}
}

// isMiss is whether err loses the measurement rather than failing the experiment.
func isMiss(err error) bool {
	var miss *MissError
	return errors.As(err, &miss)
}

// Every probe boots spin's machine unless a run asks for another, or its About says why it boots
// the lab's: a number taken on a machine no workspace boots can be a lab-only win (#1151).
func TestEveryProbeBootsSpinsMachineOrSaysWhyNot(t *testing.T) {
	for _, name := range ProbeNames() {
		p := Probes[name]
		o, err := settle(p, nil)
		if err != nil {
			t.Fatal(err)
		}
		switch spin := o["machine"] == machineSpin; {
		case spin && !slices.Equal(p.Needs(o)[:len(spinNeeds)], spinNeeds):
			t.Errorf("%s boots spin's machine and does not run its Spec: %v", name, p.Needs(o))
		case !spin && !strings.Contains(p.About(), "on the lab's machine, not spin's"):
			t.Errorf("%s boots the lab's machine and does not say why: %q", name, p.About())
		}
	}
}
