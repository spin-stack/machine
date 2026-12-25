// SPDX-License-Identifier: Apache-2.0

package build

import (
	"bytes"
	"context"
	"fmt"
	"io/fs"
	"maps"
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
	return docker(ctx, o, buildx(o, "shirudo", "shirudo/Dockerfile", "extract", args,
		"--build-context", "kernel="+filepath.Join(o.Out, "kernel"), "--output", "type=local,dest="+o.Out)...)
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

// verifyObjects holds ShirudoObjects to the objects shirudo/Dockerfile compiles of this tree's seal
// and the operator half's headers and sources, and the decoders it copies beside a confidential
// object from that object's own manifests: a stale object or decoder, a missing one, an extra one
// and one it does not compile are each refused, since the release ships whatever the directory
// holds. In a container, as the build compiled them, because nothing of the operator half runs on
// the host.
func verifyObjects(o Options) error {
	dir := filepath.Join(o.Out, ShirudoObjects)
	if _, err := os.Stat(dir); err != nil {
		return fmt.Errorf("missing the shirudo objects: %w", err)
	}
	built, err := os.MkdirTemp("", "shirudo-objects-")
	if err != nil {
		return fmt.Errorf("compiling the shirudo objects: %w", err)
	}
	defer func() { _ = os.RemoveAll(built) }()
	args, err := partArgs(o, Part{Name: "shirudo", Pins: shirudoPins})
	if err != nil {
		return err
	}
	// Written back, this target's few layers would take the place of the part's in its cache.
	o.Export = false
	if err := docker(context.Background(), o, buildx(o, "shirudo", "shirudo/Dockerfile", "objects", args,
		"--build-context", "kernel="+filepath.Join(o.Out, "kernel"),
		"--build-context", "headers="+filepath.Join(o.Out, ShirudoOperator, "share/shirudo"),
		"--output", "type=local,dest="+built)...); err != nil {
		return fmt.Errorf("compiling the shirudo objects: %w", err)
	}
	// Every regular file under each tree, by its path relative to the tree: the objects and the
	// decoders of a confidential one (ShirudoObjects/decoders).
	tree := func(root string) (map[string][]byte, error) {
		files := map[string][]byte{}
		err := filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
			if err != nil || d.IsDir() {
				return err
			}
			rel, err := filepath.Rel(root, p)
			if err != nil {
				return err
			}
			b, err := os.ReadFile(p) // #nosec G304 -- a file this build made
			if err != nil {
				return err
			}
			files[filepath.ToSlash(rel)] = b
			return nil
		})
		return files, err
	}
	have, err := tree(dir)
	if err != nil {
		return fmt.Errorf("reading the shirudo objects: %w", err)
	}
	want, err := tree(built)
	if err != nil {
		return fmt.Errorf("compiling the shirudo objects: %w", err)
	}
	if h, w := slices.Sorted(maps.Keys(have)), slices.Sorted(maps.Keys(want)); !slices.Equal(h, w) {
		return fmt.Errorf("%s holds %v, and the shirudo part compiles %v", ShirudoObjects, h, w)
	}
	for name, compiled := range want {
		if !bytes.Equal(have[name], compiled) {
			return fmt.Errorf("%s/%s is not the build of its source in this tree: build the shirudo part again", ShirudoObjects, name)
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
	// Read and not run, as the binaries above: nothing of the operator half runs on the host that
	// builds it. clang's version is a string of it, the end of "clang version".
	clang, err := os.ReadFile(filepath.Join(op, ShirudoClang)) // #nosec G304 -- a binary this build made
	if err != nil {
		return fmt.Errorf("reading %s: %w", ShirudoClang, err)
	}
	if !bytes.Contains(clang, []byte(" version "+llvm.Version+"\x00")) {
		return fmt.Errorf("%s is not clang %s, which versions.yaml pins", ShirudoClang, llvm.Version)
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
