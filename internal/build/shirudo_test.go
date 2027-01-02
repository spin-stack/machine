// SPDX-License-Identifier: Apache-2.0

package build

import (
	"context"
	"debug/elf"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/spin-stack/go-tools/versions"
)

// patchText is a format-patch of one file, the line it adds placed after context, with or
// without format-patch's signature and with a note in the message when carried.
func patchText(subject, context, added string, note, signature bool) string {
	s := "From: A <a@example.com>\nDate: Tue, 3 Nov 2026 13:52:42 +0000\nSubject: [PATCH] " + subject + "\n\nWhy.\n"
	if note {
		s += "[ spin-stack/machine: " + shirudoNote + ", at\n  versions.yaml's shirudo pin. ]\n"
	}
	s += "---\n f.c | 1 +\n\ndiff --git a/f.c b/f.c\nindex 1111111..2222222 100644\n--- a/f.c\n+++ b/f.c\n@@ -10,2 +10,3 @@\n " + context + "\n+" + added + "\n };\n"
	if signature {
		s += "-- \n2.53.0\n"
	}
	return s
}

func mustParse(t *testing.T, file, text string) kernelPatch {
	t.Helper()
	p, err := parseKernelPatch(file, text)
	if err != nil {
		t.Fatal(err)
	}
	return p
}

// A carried patch is shirudo's when its change is, wherever its context sits and whether or not
// format-patch signed it; anything else needs a person, named.
func TestACarriedPatchIsComparedWithShirudosBySubject(t *testing.T) {
	declined := ""
	for s := range shirudoDeclined {
		declined = s
	}
	upstream := []kernelPatch{
		mustParse(t, "0020-a.patch", patchText("tpm: a", "struct inode *d_inode;", "x;", false, false)),
		mustParse(t, "0002-k.patch", patchText(declined, "c", "y;", false, true)),
	}
	moved := mustParse(t, "0027-a.patch", strings.NewReplacer("@@ -10,2 +10,3 @@", "@@ -99,2 +99,3 @@", "index 1111111..2222222", "index 3333333..4444444").
		Replace(patchText("tpm: a", "struct inode *d_inode;", "x;", true, true)))
	for _, tc := range []struct {
		name     string
		upstream []kernelPatch
		carried  []kernelPatch
		says     []string
		fails    []string
	}{
		{name: "the same change, signed and moved", upstream: upstream, carried: []kernelPatch{moved},
			says: []string{"0027-a.patch: as shirudo's 0020-a.patch", "shirudo's 0002-k.patch: not carried"}},
		{name: "a change upstream rewrote", upstream: upstream,
			carried: []kernelPatch{mustParse(t, "0027-a.patch", patchText("tpm: a", "struct inode *d_inode;", "z;", true, true))},
			fails:   []string{"0027-a.patch: shirudo's 0020-a.patch changes it"}},
		{name: "a patch upstream dropped", upstream: upstream[1:], carried: []kernelPatch{moved},
			fails: []string{`0027-a.patch: shirudo at pin no longer has "tpm: a"`}},
		{name: "an upstream patch nobody decided", carried: []kernelPatch{moved},
			upstream: append(slices.Clone(upstream), mustParse(t, "0025-new.patch", patchText("bpf: new", "c", "n;", false, false))),
			fails:    []string{"shirudo's 0025-new.patch: neither carried nor declined"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			out, err := compareShirudo(tc.upstream, tc.carried, "pin")
			for _, s := range tc.says {
				if !strings.Contains(out, s) {
					t.Errorf("says\n%s\nwant %q", out, s)
				}
			}
			if len(tc.fails) == 0 && err != nil {
				t.Fatalf("fails: %v", err)
			}
			for _, s := range tc.fails {
				if err == nil || !strings.Contains(err.Error(), s) {
					t.Errorf("fails with %v, want %q", err, s)
				}
			}
		})
	}
}

// The real path: shirudo's repository fetched at the pinned commit, kernel/patches read for the
// patches whose note says they are its.
func TestShirudoPatchesFetchesThePinnedCommit(t *testing.T) {
	repo := t.TempDir()
	git := func(args ...string) string {
		t.Helper()
		cmd := exec.Command("git", append([]string{"-C", repo, "-c", "user.name=t", "-c", "user.email=t@t"}, args...)...)
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v: %s", args, err, out)
		}
		return strings.TrimSpace(string(out))
	}
	git("init", "-q")
	git("config", "uploadpack.allowAnySHA1InWant", "true")
	if err := os.MkdirAll(filepath.Join(repo, shirudoPatches), 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(repo, shirudoPatches, "0020-a.patch"), []byte(patchText("tpm: a", "c", "x;", false, false)), 0o600); err != nil {
		t.Fatal(err)
	}
	git("add", "-A")
	git("commit", "-qm", "patches")
	commit := git("rev-parse", "HEAD")

	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, "kernel", "patches"), 0o750); err != nil {
		t.Fatal(err)
	}
	for name, text := range map[string]string{
		"0001-ours.patch": patchText("x86: ours", "c", "o;", false, true),
		"0027-a.patch":    patchText("tpm: a", "c", "x;", true, true),
	} {
		if err := os.WriteFile(filepath.Join(root, "kernel", "patches", name), []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	v := pins(t)
	w := *v
	w.Entries = slices.Clone(v.Entries)
	for i := range w.Entries {
		if w.Entries[i].Name == "shirudo" {
			w.Entries[i].Source, w.Entries[i].Pin = repo, commit
		}
	}
	out, err := ShirudoPatches(context.Background(), root, &w)
	if err != nil || out != "0027-a.patch: as shirudo's 0020-a.patch" {
		t.Errorf("ShirudoPatches = %q, %v", out, err)
	}
	for i := range w.Entries {
		if w.Entries[i].Name == "shirudo" {
			w.Entries[i].Pin = strings.Repeat("0", 40)
		}
	}
	if _, err := ShirudoPatches(context.Background(), root, &w); err == nil || !strings.Contains(err.Error(), "fetching shirudo") {
		t.Errorf("a commit the repository does not have: %v", err)
	}
}

// A patch with no Subject or no diff is not a patch to compare.
func TestAKernelPatchHasASubjectAndADiff(t *testing.T) {
	if _, err := parseKernelPatch("p", "diff --git a/f b/f\n+x\n"); err == nil {
		t.Error("no Subject")
	}
	if _, err := parseKernelPatch("p", "Subject: [PATCH] s\n\nno diff\n"); err == nil {
		t.Error("no diff")
	}
}

func mustCopy(t *testing.T, from, to string) {
	t.Helper()
	b, err := os.ReadFile(from)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(to, b, 0o755); err != nil {
		t.Fatal(err)
	}
}

// shirudoTree lays out what the shirudo part leaves in out: bin as the guest's shirudo and the
// operator's shirudo-build, their licences and packages, a clang of the pinned LLVM, the rest of
// the operator half and the objects, each as objectsDocker compiles it.
func shirudoTree(t *testing.T, out, bin string, v *versions.Versions) {
	t.Helper()
	b, err := os.ReadFile(bin)
	if err != nil {
		t.Fatal(err)
	}
	llvm, _ := v.Get("llvm")
	op := func(p string) string { return filepath.Join(ShirudoOperator, p) }
	sign := func(p string) string { return filepath.Join(ShirudoSigning, p) }
	for f, content := range map[string][]byte{
		ShirudoBinary: b, ShirudoRuntime: b, ShirudoLicenses: []byte("licences"), ShirudoPackages: []byte("libc6-dev 2.43 amd64\n"),
		ShirudoOperatorPackages: []byte("dracut-core 110 amd64\n"),
		op(ShirudoBuild):        b, op(ShirudoClang): []byte("clang -cc1 version " + llvm.Version + "\x00"),
		op("install"): []byte("#!/bin/sh\n"), op("licenses.txt"): []byte("licences"),
		op("debs/Packages"): []byte("Package: dracut-core\n"), op("debs/wanted"): []byte("dracut-core\n"),
		op("libexec/shirudo/gen-initrd/shirudo-gen-initrd"): []byte("#!/bin/sh\n"),
		sign("shirudo-build"):                               b, sign("gen-image/shirudo-gen-image"): []byte("#!/bin/sh\n"), sign("gen-image/shirudo-gen-runtime"): []byte("#!/bin/sh\n"),
		sign("gen-image/shirudo-gen-verity"): []byte("#!/bin/sh\n"), sign("gen-image/common.sh"): []byte("x=1\n"),
		sign("gen-image/shirudo-runtime-elf"):                   []byte("#!/usr/bin/python3\n"),
		op("share/shirudo/vmlinux.h"):                           []byte("struct x;\n"),
		filepath.Join(ShirudoUnits, "shirudo.service"):          []byte("[Service]\nExecStart=/run/shirudo/runtime/usr/bin/shirudo init\n"),
		filepath.Join(ShirudoUnits, "shirudo-handover.service"): []byte("[Service]\nExecStart=/run/shirudo/runtime/usr/bin/shirudo init\n"),
		op(obsSource): []byte("kernel-obs\n"), filepath.Join(ShirudoObjects, "kernel-obs.o"): []byte("kernel-obs\n"),
		filepath.Join(ShirudoObjects, "spin-seal.o"):    mustReadFile(t, filepath.Join(repo, "seal/bpf/seal.bpf.c")),
		filepath.Join(ShirudoObjects, "af-alg-block.o"): mustReadFile(t, filepath.Join(repo, "seal/bpf/af-alg-block.bpf.c")),
	} {
		if err := os.MkdirAll(filepath.Dir(filepath.Join(out, f)), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(out, f), content, 0o755); err != nil {
			t.Fatal(err)
		}
	}
}

// repo is the repository, from this package's directory: the seal's source is in it.
var repo = filepath.Join("..", "..")

// obsSource is kernel-obs's source in the operator half.
const obsSource = "share/shirudo/upatches/kernel-obs/kernel-obs.bpf.c"

// objectsDocker is a docker that leaves each source as its object: the seal and af-alg-block of the
// repository it runs in, and kernel-obs of the headers it is handed.
var objectsDocker = `for a; do case "$a" in headers=*) h=${a#headers=};; type=local,dest=*) d=${a#type=local,dest=};; esac; done
case "$*" in *"--target objects "*) cat seal/bpf/seal.bpf.c >"$d/spin-seal.o"; cat seal/bpf/af-alg-block.bpf.c >"$d/af-alg-block.o"; cat "$h/` + strings.TrimPrefix(obsSource, "share/shirudo/") + `" >"$d/kernel-obs.o";; esac`

// namedELF is an executable with progs as its program headers that names commit, as shirudo's do.
func namedELF(t *testing.T, progs []elf.Prog64, commit string) string {
	t.Helper()
	path := writeELF(t, progs)
	if err := os.WriteFile(path, append(mustReadFile(t, path), "shirudo version "+commit+"\n"...), 0o755); err != nil {
		t.Fatal(err)
	}
	return path
}

// Nothing of the operator half, which shirudo's own Makefile made, runs on the host that builds or
// verifies it: in release.yml that host holds the role that signs the kernel's modules.
func TestNothingOfTheOperatorHalfRunsOnTheHost(t *testing.T) {
	v := pins(t)
	e, _ := v.Get("shirudo")
	made, out, ran := t.TempDir(), t.TempDir(), filepath.Join(t.TempDir(), "ran")
	shirudoTree(t, made, namedELF(t, []elf.Prog64{{Type: uint32(elf.PT_LOAD)}}, e.Pin[:7]), v)
	clang := filepath.Join(made, ShirudoOperator, ShirudoClang)
	if err := os.WriteFile(clang, append([]byte("#!/bin/sh\necho \"$0 $*\" >>"+ran+"\nexit 0\n"), mustReadFile(t, clang)...), 0o755); err != nil {
		t.Fatal(err)
	}
	fakeDocker(t, `case "$*" in *"--target extract "*) cp -r `+made+`/. `+out+`/;; esac
`+objectsDocker)
	part := Parts[slices.IndexFunc(Parts, func(p Part) bool { return p.Name == "shirudo" })]
	o := Options{Root: repo, Out: out, Pins: v}
	if err := errors.Join(part.make(context.Background(), o, part), part.check(o)); err != nil {
		t.Error(err)
	}
	if b, err := os.ReadFile(ran); err == nil {
		t.Errorf("ran on the host:\n%s", b)
	}
}

// The clang that ships, and the one that compiles the objects, are the checked LLVM tarball's: no
// stage they come from runs shirudo's Makefile, which is root in its own and could replace them.
func TestTheShippedClangIsFromNoStageThatRunsShirudosMakefile(t *testing.T) {
	stage, from := "", map[string][]string{}
	uses := regexp.MustCompile(`(?m)^FROM (\S+) AS (\S+)|--from=(\S+)|[, ]from=([^\s,]+)`)
	dockerfile := string(mustReadFile(t, filepath.Join(repo, "shirudo/Dockerfile")))
	for _, m := range uses.FindAllStringSubmatch(dockerfile, -1) {
		if m[2] != "" {
			stage = m[2]
		}
		from[stage] = append(from[stage], m[1]+m[3]+m[4])
	}
	var reach func(stage string) []string
	reach = func(stage string) []string {
		all := []string{stage}
		for _, s := range from[stage] {
			// headers is data, with nothing in it to run: vmlinux.h and the sources.
			if s != "headers" {
				all = append(all, reach(s)...)
			}
		}
		return all
	}
	if got := reach("operator"); !slices.Contains(got, "build") || !slices.Contains(got, "source") {
		t.Fatalf("the operator half comes from %v, and not from shirudo's build: this test reads the Dockerfile wrong", got)
	}
	for _, s := range []string{"llvm-shipped", "compile"} {
		if got := reach(s); slices.Contains(got, "source") || !slices.Contains(got, "llvm") {
			t.Errorf("stage %s comes from %v", s, got)
		}
	}
	into := regexp.MustCompile(`(?m)^COPY --from=(\S+) \S+ /(?:shirudo-operator/libexec/shirudo/llvm/)?$`).FindAllStringSubmatch(dockerfile, -1)
	if len(into) == 0 || into[len(into)-1][1] != "llvm-shipped" {
		t.Errorf("the clang of the extracted tree comes from %v, want llvm-shipped last", into)
	}
}

// The shirudo a release ships is a static binary that names the pinned commit, with its licences
// and the packages it links beside it; anything else is refused, naming what is wrong.
func TestShirudoVerifiesAsAStaticBinaryOfThePin(t *testing.T) {
	v := pins(t)
	e, _ := v.Get("shirudo")
	log := fakeDocker(t, objectsDocker)
	load := []elf.Prog64{{Type: uint32(elf.PT_LOAD)}}
	out := t.TempDir()
	shirudoTree(t, out, namedELF(t, load, e.Pin[:7]), v)
	o := Options{Root: repo, Out: out, Pins: v, Registry: true, Export: true}
	if err := VerifyShirudo(o); err != nil {
		t.Errorf("a static shirudo of the pin: %v", err)
	}
	// Its docker builds one target, whose cache would take the place of the part's.
	if asked := string(mustReadFile(t, log)); !strings.Contains(asked, "--target objects ") || strings.Contains(asked, "--cache-to") {
		t.Errorf("verifying asked docker\n%s", asked)
	}
	for name, want := range map[string]string{
		ShirudoLicenses: "missing " + ShirudoLicenses, ShirudoPackages: "missing " + ShirudoPackages,
		ShirudoOperatorPackages:                       "missing " + ShirudoOperatorPackages,
		filepath.Join(ShirudoOperator, "install"):     "missing " + filepath.Join(ShirudoOperator, "install"),
		filepath.Join(ShirudoOperator, "debs/wanted"): "missing " + filepath.Join(ShirudoOperator, "debs/wanted"),
		filepath.Join(ShirudoOperator, ShirudoClang):  "missing clang",
		filepath.Join(ShirudoOperator, ShirudoBuild):  "missing shirudo-build",
		ShirudoRuntime: "missing shirudo-runtime",
		filepath.Join(ShirudoSigning, "gen-image/shirudo-gen-runtime"): "missing " + filepath.Join(ShirudoSigning, "gen-image/shirudo-gen-runtime"),
		filepath.Join(ShirudoSigning, "shirudo-build"):                 "missing shirudo-build",
		filepath.Join(ShirudoUnits, "shirudo-handover.service"):        "missing " + filepath.Join(ShirudoUnits, "shirudo-handover.service"),
	} {
		out := t.TempDir()
		shirudoTree(t, out, namedELF(t, load, e.Pin[:7]), v)
		_ = os.Remove(filepath.Join(out, name))
		if err := VerifyShirudo(Options{Root: repo, Out: out, Pins: v}); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("no %s: %v", name, err)
		}
	}
	for what, c := range map[string]struct {
		bin, want string
	}{
		"a dynamic shirudo":      {namedELF(t, append(load, elf.Prog64{Type: uint32(elf.PT_INTERP)}), e.Pin[:7]), "is linked dynamically"},
		"another commit's":       {namedELF(t, load, "0000000"), "built from another commit"},
		"a shirudo that is none": {filepath.Join(t.TempDir(), "none"), "missing shirudo"},
	} {
		out := t.TempDir()
		if _, err := os.Stat(c.bin); err == nil {
			shirudoTree(t, out, c.bin, v)
		}
		if err := VerifyShirudo(Options{Root: repo, Out: out, Pins: v}); err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: %v, want %q", what, err, c.want)
		}
	}
	dynamic := t.TempDir()
	shirudoTree(t, dynamic, namedELF(t, load, e.Pin[:7]), v)
	mustCopy(t, namedELF(t, append(load, elf.Prog64{Type: uint32(elf.PT_INTERP)}), e.Pin[:7]), filepath.Join(dynamic, ShirudoOperator, ShirudoBuild))
	if err := VerifyShirudo(Options{Root: repo, Out: dynamic, Pins: v}); err == nil || !strings.Contains(err.Error(), "is linked dynamically") {
		t.Errorf("a dynamic shirudo-build: %v", err)
	}
	// A unit is the one a workspace's root runs: no placeholder left, and running the
	// runtime image's shirudo, not the root file system's.
	for unit, want := range map[string]string{
		"[Service]\nExecStart=@bindir@/shirudo init\n": "leaves @bindir@ unrendered",
		"[Service]\nExecStart=/usr/bin/shirudo init\n": "does not run /run/shirudo/runtime/usr/bin/shirudo",
	} {
		out := t.TempDir()
		shirudoTree(t, out, namedELF(t, load, e.Pin[:7]), v)
		if err := os.WriteFile(filepath.Join(out, ShirudoUnits, "shirudo.service"), []byte(unit), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := VerifyShirudo(Options{Root: repo, Out: out, Pins: v}); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("a unit %q: %v, want %q", unit, err, want)
		}
	}
	other := t.TempDir()
	shirudoTree(t, other, namedELF(t, load, e.Pin[:7]), v)
	llvm, _ := v.Get("llvm")
	if err := os.WriteFile(filepath.Join(other, ShirudoOperator, ShirudoClang), []byte("clang -cc1 version "+llvm.Version+"0\x00"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := VerifyShirudo(Options{Root: repo, Out: other, Pins: v}); err == nil || !strings.Contains(err.Error(), "is not clang "+llvm.Version) {
		t.Errorf("another clang: %v", err)
	}
	if err := VerifyShirudo(Options{Root: repo, Out: out, Pins: pinsWithout(t, "llvm")}); err == nil {
		t.Error("no llvm pin gave no error")
	}
	if err := VerifyShirudo(Options{Root: repo, Out: out, Pins: pinsWithout(t, "shirudo")}); err == nil {
		t.Error("no shirudo pin gave no error")
	}
}

// The objects an installation signs are each the build of its source in this tree, and the
// directory holds nothing else: a stale object, a missing one, one nothing compiles and a source
// that no longer compiles are each refused, naming it.
func TestShirudoObjectsAreTheBuildOfTheirSource(t *testing.T) {
	v := pins(t)
	e, _ := v.Get("shirudo")
	bin := namedELF(t, []elf.Prog64{{Type: uint32(elf.PT_LOAD)}}, e.Pin[:7])
	objects := func(t *testing.T) string {
		out := t.TempDir()
		shirudoTree(t, out, bin, v)
		return out
	}
	for what, c := range map[string]struct {
		change       func(out string) error
		docker, want string
	}{
		"a stale object": {func(out string) error {
			return os.WriteFile(filepath.Join(out, ShirudoObjects, "spin-seal.o"), []byte("old"), 0o644)
		}, objectsDocker, ShirudoObjects + "/spin-seal.o is not the build of"},
		"a missing object": {func(out string) error {
			return os.Remove(filepath.Join(out, ShirudoObjects, "af-alg-block.o"))
		}, objectsDocker, "holds [kernel-obs.o spin-seal.o], and the shirudo part compiles [af-alg-block.o kernel-obs.o spin-seal.o]"},
		"an object nothing compiles": {func(out string) error {
			return os.WriteFile(filepath.Join(out, ShirudoObjects, "other.o"), nil, 0o644)
		}, objectsDocker, "holds [af-alg-block.o kernel-obs.o other.o spin-seal.o]"},
		"no objects": {func(out string) error {
			return os.RemoveAll(filepath.Join(out, ShirudoObjects))
		}, objectsDocker, "missing the shirudo objects"},
		"an object shirudo's source no longer makes": {func(out string) error {
			return os.WriteFile(filepath.Join(out, ShirudoOperator, obsSource), []byte("new"), 0o644)
		}, objectsDocker, ShirudoObjects + "/kernel-obs.o is not the build of"},
		"a source that does not compile": {func(string) error { return nil }, "exit 1", "compiling the shirudo objects"},
	} {
		out := objects(t)
		if err := c.change(out); err != nil {
			t.Fatal(err)
		}
		fakeDocker(t, c.docker)
		if err := VerifyShirudo(Options{Root: repo, Out: out, Pins: v}); err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: %v, want %q", what, err, c.want)
		}
	}
}

// A confidential object's decoders are held to the build the same way: the directory the shirudo
// part compiles holds them beside the objects, and a shipped decoder that is not that build, or one
// the build did not compile, is refused (spin-stack/machine#1265).
func TestShirudoObjectDecodersAreTheBuildOfTheirSource(t *testing.T) {
	v := pins(t)
	e, _ := v.Get("shirudo")
	bin := namedELF(t, []elf.Prog64{{Type: uint32(elf.PT_LOAD)}}, e.Pin[:7])
	// The build compiles a decoder beside the objects; the release ships the same bytes.
	docker := strings.Replace(objectsDocker, `;; esac`, `; mkdir -p "$d/decoders"; printf 'net decoder\n' >"$d/decoders/net.lua";; esac`, 1)
	ship := func(t *testing.T) string {
		out := t.TempDir()
		shirudoTree(t, out, bin, v)
		p := filepath.Join(out, ShirudoObjects, "decoders", "net.lua")
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte("net decoder\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		return out
	}
	out := ship(t)
	fakeDocker(t, docker)
	if err := VerifyShirudo(Options{Root: repo, Out: out, Pins: v}); err != nil {
		t.Fatalf("a decoder that is the build of its source: %v", err)
	}
	for what, c := range map[string]struct {
		change func(out string) error
		want   string
	}{
		"a stale decoder": {func(out string) error {
			return os.WriteFile(filepath.Join(out, ShirudoObjects, "decoders", "net.lua"), []byte("old"), 0o644)
		}, ShirudoObjects + "/decoders/net.lua is not the build of"},
		"a decoder the build did not compile": {func(out string) error {
			return os.WriteFile(filepath.Join(out, ShirudoObjects, "decoders", "extra.lua"), []byte("x"), 0o644)
		}, "decoders/extra.lua"},
	} {
		out := ship(t)
		if err := c.change(out); err != nil {
			t.Fatal(err)
		}
		fakeDocker(t, docker)
		if err := VerifyShirudo(Options{Root: repo, Out: out, Pins: v}); err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: %v, want %q", what, err, c.want)
		}
	}
}

func mustReadFile(t *testing.T, path string) []byte {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return b
}
