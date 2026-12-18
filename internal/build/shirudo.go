// SPDX-License-Identifier: Apache-2.0

package build

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"github.com/spin-stack/go-tools/versions"
)

// shirudoPatches is where shirudo keeps the kernel patches it needs, in its repository.
const shirudoPatches = "kernel/patches"

// shirudoNote marks a kernel patch carried from shirudo, in the note this repository adds to it.
// The marker is part of each carried patch's bytes, which are the kernel's build inputs, so it
// keeps the directory it names rather than following shirudoPatches.
const shirudoNote = "from shirudo's testing/kernel/patches"

// shirudoDeclined is each patch of shirudo's not carried here, by Subject, and why. An upstream
// patch neither carried nor here fails `bump shirudo` until it is one or the other.
var shirudoDeclined = map[string]string{
	"kbuild: drop a .0 sublevel and the -rc suffix from the kernel release": "it names shirudo's nodes' packages and module directory; this kernel has no packages, its modules are in the image's /lib/modules under the release it reports, and that release keeps the sublevel its tarball names (7.4.0-rc4), which libbpf's get_kernel_version reads as three numbers",
	"riscv: build without LLVM's GlobalMerge pass":                          "riscv only; this machine is x86-64",
}

// A kernelPatch is one patch by its Subject and the change it makes: the files it touches and
// the lines it adds and removes, without context, hunk positions or blob ids, so a patch carried
// onto another tree with only its context moved is the same change.
type kernelPatch struct {
	file, subject, change string
}

var subjectLine = regexp.MustCompile(`(?m)^Subject: \[PATCH\] (.*(?:\n .*)*)`)

func parseKernelPatch(file, text string) (kernelPatch, error) {
	m := subjectLine.FindStringSubmatch(text)
	if m == nil {
		return kernelPatch{}, fmt.Errorf("%s: no Subject: [PATCH] line", file)
	}
	var change []string
	inDiff := false
	for _, l := range strings.Split(text, "\n") {
		switch {
		case l == "-- ":
			// format-patch's signature, which only some of shirudo's patches carry.
			inDiff = false
		case strings.HasPrefix(l, "diff --git "):
			inDiff = true
			change = append(change, l)
		case !inDiff:
		case strings.HasPrefix(l, "+++ "), strings.HasPrefix(l, "--- "):
		case strings.HasPrefix(l, "+"), strings.HasPrefix(l, "-"):
			change = append(change, l)
		}
	}
	if len(change) == 0 {
		return kernelPatch{}, fmt.Errorf("%s: no diff", file)
	}
	return kernelPatch{file: file, subject: strings.Join(strings.Fields(m[1]), " "), change: strings.Join(change, "\n")}, nil
}

// ShirudoPatches compares shirudo's kernel patches at the pinned commit with the ones
// kernel/patches carries from it, under root. It answers one line for each, and fails naming
// every one that needs a person: a carried patch whose change upstream rewrote or no longer has,
// and an upstream patch neither carried nor in shirudoDeclined.
func ShirudoPatches(ctx context.Context, root string, pins *versions.Versions) (string, error) {
	e, err := pins.Get("shirudo")
	if err != nil {
		return "", err
	}
	upstream, err := fetchShirudoPatches(ctx, e.Source, e.Pin)
	if err != nil {
		return "", err
	}
	carried, err := carriedFromShirudo(filepath.Join(root, "kernel", "patches"))
	if err != nil {
		return "", err
	}
	return compareShirudo(upstream, carried, e.Pin)
}

func compareShirudo(upstream, carried []kernelPatch, pin string) (string, error) {
	bySubject := map[string]kernelPatch{}
	for _, p := range upstream {
		bySubject[p.subject] = p
	}
	var lines, act []string
	seen := map[string]bool{}
	for _, c := range carried {
		u, ok := bySubject[c.subject]
		seen[c.subject] = true
		switch {
		case !ok:
			act = append(act, fmt.Sprintf("%s: shirudo at %s no longer has %q: merged upstream or dropped; take it out or say why it stays", c.file, pin, c.subject))
		case u.change != c.change:
			act = append(act, fmt.Sprintf("%s: shirudo's %s changes it: carry upstream's change again", c.file, u.file))
		default:
			lines = append(lines, fmt.Sprintf("%s: as shirudo's %s", c.file, u.file))
		}
	}
	for _, u := range upstream {
		if seen[u.subject] {
			continue
		}
		if why, ok := shirudoDeclined[u.subject]; ok {
			lines = append(lines, fmt.Sprintf("shirudo's %s: not carried, %s", u.file, why))
			continue
		}
		act = append(act, fmt.Sprintf("shirudo's %s: neither carried nor declined (internal/build/shirudo.go)", u.file))
	}
	out := strings.Join(lines, "\n")
	if len(act) > 0 {
		return out, fmt.Errorf("shirudo's kernel patches at %s:\n%s", pin, strings.Join(act, "\n"))
	}
	return out, nil
}

// carriedFromShirudo is every patch in dir whose note says it is shirudo's.
func carriedFromShirudo(dir string) ([]kernelPatch, error) {
	files, err := filepath.Glob(filepath.Join(dir, "*.patch"))
	if err != nil {
		return nil, err
	}
	var carried []kernelPatch
	for _, f := range files {
		b, err := os.ReadFile(f) // #nosec G304 -- a patch in this repository
		if err != nil {
			return nil, fmt.Errorf("reading %s: %w", f, err)
		}
		if !strings.Contains(string(b), shirudoNote) {
			continue
		}
		p, err := parseKernelPatch(filepath.Base(f), string(b))
		if err != nil {
			return nil, err
		}
		carried = append(carried, p)
	}
	if len(carried) == 0 {
		return nil, fmt.Errorf("no patch in %s says it is %s", dir, strings.TrimPrefix(shirudoNote, "from "))
	}
	return carried, nil
}

// fetchShirudoPatches reads shirudo's kernel patches at commit, fetched by its id: git checks
// that what it got is that commit.
func fetchShirudoPatches(ctx context.Context, source, commit string) ([]kernelPatch, error) {
	dir, err := os.MkdirTemp("", "shirudo")
	if err != nil {
		return nil, fmt.Errorf("making a place for shirudo's repository: %w", err)
	}
	defer func() { _ = os.RemoveAll(dir) }()
	git := func(args ...string) (string, error) {
		out, err := exec.CommandContext(ctx, "git", append([]string{"-C", dir}, args...)...).Output() // #nosec G204 -- git with fixed verbs
		if err != nil {
			var stderr string
			if x, ok := err.(*exec.ExitError); ok {
				stderr = strings.TrimSpace(string(x.Stderr))
			}
			return "", fmt.Errorf("git %s: %w: %s", strings.Join(args, " "), err, stderr)
		}
		return string(out), nil
	}
	if _, err := git("init", "-q"); err != nil {
		return nil, err
	}
	if _, err := git("fetch", "-q", "--depth", "1", source, commit); err != nil {
		return nil, fmt.Errorf("fetching shirudo at %s: %w", commit, err)
	}
	names, err := git("ls-tree", "--name-only", commit, shirudoPatches+"/")
	if err != nil {
		return nil, err
	}
	var patches []kernelPatch
	for _, name := range strings.Fields(names) {
		if path.Ext(name) != ".patch" {
			continue
		}
		text, err := git("show", commit+":"+name)
		if err != nil {
			return nil, err
		}
		p, err := parseKernelPatch(path.Base(name), text)
		if err != nil {
			return nil, err
		}
		patches = append(patches, p)
	}
	if len(patches) == 0 {
		return nil, fmt.Errorf("shirudo at %s has no patch in %s", commit, shirudoPatches)
	}
	slices.SortFunc(patches, func(a, b kernelPatch) int { return strings.Compare(a.file, b.file) })
	return patches, nil
}

// ShirudoBinary is the shirudo a release ships, under Out: the static binary a guest runs, built
// from the commit kernel/patches carries shirudo's hooks from (shirudo/Dockerfile). Beside the
// kernel and not in the image: shirudo's init runs from the initrd and from a dm-verity runtime
// image, both of which the operator makes and signs around this binary with a key a release does
// not have, and spin's guests, which boot the same image, run none of it.
const ShirudoBinary = "guest/shirudo"

// ShirudoRuntime is the runtime image's entry, under Out: the same objects as ShirudoBinary linked
// again by shirudo's `make runtime`, static too. shirudo-gen-runtime takes it as --binary and
// ShirudoBinary as --bootstrap-binary, and only an exec of this entry gets shirudo's full role. A
// release from before shirudo's authenticated runtime entry ships none.
const ShirudoRuntime = "guest/shirudo-runtime"

// ShirudoLicenses is the licence text of everything linked into ShirudoBinary, under Out.
const ShirudoLicenses = "shirudo-licenses.txt"

// ShirudoPackages is the Ubuntu packages whose static archives ShirudoBinary links, under Out, as
// packages.txt lists the image's.
const ShirudoPackages = "sbom/shirudo.dpkg"

// ShirudoOperator is shirudo's operator half, under Out and in the release's tree: what makes the
// key, the signed images, the upatches and the initrd around ShirudoBinary, run as root in a guest
// of the release (docs/shirudo.md). The release ships it as a tarball of its own, so the main one,
// and every file a machine boots, is the same with it or without it.
const ShirudoOperator = "shirudo-operator"

// ShirudoOperatorPackages is the Ubuntu packages ShirudoOperator carries in its debs/, as
// ShirudoPackages lists the archives ShirudoBinary links.
const ShirudoOperatorPackages = "sbom/shirudo-operator.dpkg"

// ShirudoBuild and ShirudoClang are the operator half's two binaries, under ShirudoOperator:
// shirudo-build signs and compiles, and execs that clang at the path it was built with.
const (
	ShirudoBuild = "libexec/shirudo/shirudo-build"
	ShirudoClang = "libexec/shirudo/llvm/bin/clang"
)

// shirudoPins are the versions.yaml entries shirudo/Dockerfile is handed.
var shirudoPins = strings.Fields("alpine ubuntu ubuntu-snapshot llvm llvm-license shirudo openssl curl tpm2-tss")

func makeShirudo(ctx context.Context, o Options, p Part) error {
	if err := emptied(o.Out, ShirudoBinary, ShirudoRuntime, ShirudoLicenses, ShirudoPackages, ShirudoOperator, ShirudoOperatorPackages, ShirudoObjects, ShirudoSigning, ShirudoUnits); err != nil {
		return err
	}
	args, err := partArgs(o, p)
	if err != nil {
		return err
	}
	if err := docker(ctx, o, buildx(o, "shirudo", "shirudo/Dockerfile", "extract", args,
		"--build-context", "kernel="+filepath.Join(o.Out, "kernel"), "--output", "type=local,dest="+o.Out)...); err != nil {
		return err
	}
	return compileObjects(o)
}

// compileObjects compiles every object into ShirudoObjects.
func compileObjects(o Options) error {
	dir := filepath.Join(o.Out, ShirudoObjects)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return fmt.Errorf("making %s: %w", dir, err)
	}
	for _, obj := range shirudoObjects(o) {
		b, err := compileObject(o, obj)
		if err != nil {
			return err
		}
		if err := os.WriteFile(filepath.Join(dir, obj.name+".o"), b, 0o644); err != nil { //nolint:gosec // shipped, read by everyone
			return fmt.Errorf("writing the %s object: %w", obj.name, err)
		}
	}
	return nil
}

// ShirudoObjects is where the BPF objects an installation signs are, under Out and under the
// release's usr/share/spin-stack: one <upatch name>.o each, unsigned, because a release carries no
// key. An installation's control plane signs these and compiles nothing (spin-stack/spin#2043).
const ShirudoObjects = "shirudo/objects"

// ShirudoSigning is shirudo's signing subset, under Out and under the main tarball's
// usr/share/spin-stack: the operator half's shirudo-build, and gen-image/ beside it with
// shirudo-gen-image, shirudo-gen-runtime and shirudo-gen-verity and what they source, as
// shirudo-build looks for them beside itself. With it, an installation's control plane signs
// ShirudoObjects and makes the config and runtime images from the main tarball alone, without the
// operator half's clang (#886).
const ShirudoSigning = "shirudo/libexec"

// ShirudoUnits is where the units a shirudo workspace's root runs are, under Out and under the
// main tarball's usr/share/spin-stack: the pinned commit's systemd/<unit>.in, which start the
// runtime image's shirudo themselves. spin's control plane publishes these in the shirudo
// extension, so it keeps no copies that drift from the pin (#905).
const ShirudoUnits = "shirudo/units"

// ShirudoRootUnits are the units ShirudoUnits holds, as shirudo/Dockerfile copies them.
var ShirudoRootUnits = []string{"shirudo.service", "shirudo-handover.service"}

// placeholder is a substitution of shirudo's systemd/*.in, such as @bindir@, left unrendered.
var placeholder = regexp.MustCompile(`@[a-z_]+@`)

// A shirudoObject is one object an installation signs: the upatch name it is signed under, and the
// C file it is compiled from.
type shirudoObject struct{ name, source string }

// shirudoObjects is every object the shirudo part compiles: spin's seal, its egress seal and its
// guard, from the source package seal exports, which spin reads its agent range, DSCP and guard
// from (spin-stack/spin#1913), and shirudo's CVE-2026-31431 mitigation, which refuses every AF_ALG
// socket, from the operator half's upatches as shirudo-operator.sh builds it.
func shirudoObjects(o Options) []shirudoObject {
	return []shirudoObject{
		{"spin-seal", filepath.Join(o.Root, "seal/bpf/seal.bpf.c")},
		{"af-alg-block", filepath.Join(o.Out, ShirudoOperator, "share/shirudo/upatches/kernel-cve/sources",
			"cve-2026-31431-crypto-algif-aead-copy-fail/mitigation/cve-2026-31431-af-alg-block.bpf.c")},
	}
}

// compileObject compiles obj with the operator half's clang, against its BPF headers and the
// vmlinux.h of the release's kernel, with the flags shirudo-build compiles an upatch with
// (tools/shirudo-build/compile.c at the pin, read 2026-11-30). In a directory of its own, with
// that directory and the operator half mapped to fixed paths, so the object does not depend on
// where either is: built from two paths, both objects had the same bytes, and without
// -ffile-prefix-map they did not (2026-11-30).
func compileObject(o Options, obj shirudoObject) ([]byte, error) {
	src, err := os.ReadFile(obj.source)
	if err != nil {
		return nil, fmt.Errorf("reading the %s object's source: %w", obj.name, err)
	}
	scratch, err := os.MkdirTemp("", "shirudo-object-")
	if err != nil {
		return nil, fmt.Errorf("compiling the %s object: %w", obj.name, err)
	}
	defer func() { _ = os.RemoveAll(scratch) }()
	file := filepath.Base(obj.source)
	if err := os.WriteFile(filepath.Join(scratch, file), src, 0o600); err != nil {
		return nil, fmt.Errorf("compiling the %s object: %w", obj.name, err)
	}
	op := filepath.Join(o.Out, ShirudoOperator)
	share := filepath.Join(op, "share/shirudo")
	clang := exec.Command(filepath.Join(op, ShirudoClang), "-target", "bpf", "-mcpu=v4", "-fno-jump-tables", "-O2", "-g", //nolint:gosec // the clang this build made
		"-Wall", "-Wextra", "-Wshadow", "-Wtype-limits", "-Wno-missing-declarations", "-Wno-unused-parameter",
		"-I"+share, "-I"+filepath.Join(share, "bpf/include"),
		"-ffile-prefix-map="+scratch+"=.", "-ffile-prefix-map="+op+"=/usr/local",
		"-c", file, "-o", obj.name+".o")
	clang.Dir = scratch
	if b, err := clang.CombinedOutput(); err != nil {
		return nil, fmt.Errorf("compiling the %s object from %s: %w\n%s", obj.name, obj.source, err, b)
	}
	b, err := os.ReadFile(filepath.Join(scratch, obj.name+".o"))
	if err != nil {
		return nil, fmt.Errorf("compiling the %s object: %w", obj.name, err)
	}
	return b, nil
}

// verifyObjects holds ShirudoObjects to the objects the part compiles, each to a build of its
// source in this tree: a stale object, a missing one and one the part does not compile are each
// refused, since the release ships whatever the directory holds.
func verifyObjects(o Options) error {
	dir := filepath.Join(o.Out, ShirudoObjects)
	entries, err := os.ReadDir(dir)
	if err != nil {
		return fmt.Errorf("missing the shirudo objects: %w", err)
	}
	var have, want []string
	for _, e := range entries {
		have = append(have, e.Name())
	}
	objs := shirudoObjects(o)
	for _, obj := range objs {
		want = append(want, obj.name+".o")
	}
	slices.Sort(want)
	if !slices.Equal(have, want) {
		return fmt.Errorf("%s holds %v, and the shirudo part compiles %v", ShirudoObjects, have, want)
	}
	for _, obj := range objs {
		built, err := compileObject(o, obj)
		if err != nil {
			return err
		}
		shipped, err := os.ReadFile(filepath.Join(dir, obj.name+".o")) // #nosec G304 -- an object this build made
		if err != nil {
			return fmt.Errorf("reading the %s object: %w", obj.name, err)
		}
		if !bytes.Equal(shipped, built) {
			return fmt.Errorf("%s/%s.o is not the build of %s in this tree: build the shirudo part again", ShirudoObjects, obj.name, obj.source)
		}
	}
	return nil
}

// VerifyShirudo asserts the shirudo part left a static binary and its static runtime entry that say
// they are the pinned commit,
// with its licences and the packages it links, and the operator half: a static shirudo-build of
// the same commit, the pinned clang, the install and the packages it installs, the signing subset
// with its own static shirudo-build, and the objects an installation signs, each the build of its
// source (verifyObjects).
func VerifyShirudo(o Options) error {
	e, err := o.Pins.Get("shirudo")
	if err != nil {
		return err
	}
	op := filepath.Join(o.Out, ShirudoOperator)
	for _, bin := range []string{filepath.Join(o.Out, ShirudoBinary), filepath.Join(o.Out, ShirudoRuntime), filepath.Join(op, ShirudoBuild), filepath.Join(o.Out, ShirudoSigning, "shirudo-build")} {
		if err := executable(bin); err != nil {
			return err
		}
		if err := static(bin); err != nil {
			return err
		}
		// Read, not run: every shirudo command locks its memory first, and a build host's or
		// runner's memlock limit (8 MiB) refuses it. The version is git describe's, the commit
		// abbreviated.
		b, err := os.ReadFile(bin) // #nosec G304 -- a binary this build made
		if err != nil {
			return fmt.Errorf("reading %s: %w", bin, err)
		}
		if !bytes.Contains(b, []byte(e.Pin[:7])) {
			return fmt.Errorf("%s does not name shirudo %s: built from another commit", bin, e.Pin)
		}
	}
	llvm, err := o.Pins.Get("llvm")
	if err != nil {
		return err
	}
	if err := executable(filepath.Join(op, ShirudoClang)); err != nil {
		return err
	}
	clang, err := output(filepath.Join(op, ShirudoClang), "-dumpversion")
	if err != nil {
		return err
	}
	if strings.TrimSpace(clang) != llvm.Version {
		return fmt.Errorf("%s is clang %s, and versions.yaml pins %s", ShirudoClang, strings.TrimSpace(clang), llvm.Version)
	}
	for _, f := range []string{ShirudoLicenses, ShirudoPackages, ShirudoOperatorPackages,
		filepath.Join(ShirudoOperator, "install"), filepath.Join(ShirudoOperator, "licenses.txt"),
		filepath.Join(ShirudoOperator, "debs", "Packages"), filepath.Join(ShirudoOperator, "debs", "wanted"),
		filepath.Join(ShirudoOperator, "libexec/shirudo/gen-initrd/shirudo-gen-initrd"),
		filepath.Join(ShirudoSigning, "gen-image/shirudo-gen-image"), filepath.Join(ShirudoSigning, "gen-image/shirudo-gen-runtime"),
		filepath.Join(ShirudoSigning, "gen-image/shirudo-gen-verity"), filepath.Join(ShirudoSigning, "gen-image/common.sh"),
		filepath.Join(ShirudoSigning, "gen-image/shirudo-runtime-elf"),
		filepath.Join(ShirudoOperator, "share/shirudo/vmlinux.h")} {
		if _, err := os.Stat(filepath.Join(o.Out, f)); err != nil {
			return fmt.Errorf("missing %s: %w", f, err)
		}
	}
	if err := verifyUnits(o); err != nil {
		return err
	}
	return verifyObjects(o)
}

// verifyUnits asserts each of ShirudoRootUnits runs the runtime image's shirudo and leaves no
// substitution unmade: started from the root file system, shirudo has no runtime authority.
func verifyUnits(o Options) error {
	for _, u := range ShirudoRootUnits {
		f := filepath.Join(ShirudoUnits, u)
		b, err := os.ReadFile(filepath.Join(o.Out, f)) // #nosec G304 -- a unit this build rendered
		if err != nil {
			return fmt.Errorf("missing %s: %w", f, err)
		}
		if m := placeholder.Find(b); m != nil {
			return fmt.Errorf("%s leaves %s unrendered", f, m)
		}
		if !bytes.Contains(b, []byte("\nExecStart=/run/shirudo/runtime/usr/bin/shirudo ")) {
			return fmt.Errorf("%s does not run /run/shirudo/runtime/usr/bin/shirudo", f)
		}
	}
	return nil
}
