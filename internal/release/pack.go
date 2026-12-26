// SPDX-License-Identifier: Apache-2.0

// Package release packs the machine into one tarball with one version - QEMU, its firmware, the
// kernel, the base image, the tools that make and read its filesystem and spin-machine, which boots
// them by hand - and says what a
// release is: its version, its manifest, its sources, its SBOM and what changed since the one
// before it.
//
// One tarball, not because it is tidy: the parts are checked together (boot:compat, boot:record),
// and shipped separately they could drift apart and leave the last one to notice.
package release

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"time"

	cdx "github.com/CycloneDX/cyclonedx-go"
	"github.com/spin-stack/go-tools/sbom"
	"github.com/spin-stack/go-tools/versions"

	"github.com/spin-stack/machine/internal/build"
	"github.com/spin-stack/machine/internal/patched"
	"github.com/spin-stack/machine/machine"
)

// Name is the release's name, which its tarball and directory carry.
func Name(version string) string { return "spin-machine-" + version + "-linux-" + build.Arch }

// OperatorTarball is the name of the release's second tarball: shirudo's operator half
// (build.ShirudoOperator), under the same top directory as the first, so it unpacks over it.
// Apart, because only a shirudo operator wants its clang: 89 MB more for every host, image and
// lab that unpacks the machine and never runs it (#800).
func OperatorTarball(version string) string { return Name(version) + ".shirudo-operator.tar.gz" }

// TraceableVmlinux is the name the lab's kernel of release version is published under beside the
// release: its vmlinux built from the same source and config with lockdown forced to none, so the
// ledger can read a scheduler trace (kernel/README.md), and entered through PVH as the release's is.
// Never in the tarball nor anything spin boots, and named lab-only for whoever reads the release's
// files.
func TraceableVmlinux(version string) string { return Name(version) + ".lab-only-traceable.vmlinux" }

// TraceableBzImage is the name the traceable kernel was published under until #697: a bzImage,
// which releases up to v20261123.07 boot, and the lab still fetches for a ledger of one of them.
func TraceableBzImage(version string) string { return Name(version) + ".lab-only-traceable.bzImage" }

// Options is what a release is packed from.
type Options struct {
	// Root is the repository: its LICENSE, NOTICE and patches ship.
	Root string
	// Out is the build's output, absolute; the release is packed into Out/release.
	Out     string
	Version string
	Pins    *versions.Versions
	// Commit is the commit the release was built from, and Epoch its time: the SBOM's clock, so
	// a release built twice from one commit carries the same bytes.
	Commit string
	Epoch  time.Time
	// Now is when the release was packed, for the manifest.
	Now time.Time
	// Alpine is where the sources of the Alpine libraries the static binaries link are fetched
	// from for their licence texts (AlpineLicenses).
	Alpine AlpineSources
	Stderr io.Writer
}

// Packed is what Pack left.
type Packed struct {
	Tarball  string            `json:"tarball"`
	Manifest map[string]string `json:"manifest"`
}

// file is one thing the release ships: from src, in the tree at dest, with mode.
type file struct {
	src, dest, what string
	mode            os.FileMode
}

// Pack copies every artefact into the release tree - every one required, because a release
// missing a piece is worse than no release: it installs, and the thing it left out fails somewhere
// else, a VM that will not start for want of an option ROM, a container with nowhere to write for
// want of qemu-img - and writes its manifest, SOURCES and SBOM, then the tarball and its sha256.
func Pack(ctx context.Context, o Options) (Packed, error) {
	name := Name(o.Version)
	rel := filepath.Join(o.Out, "release")
	share := filepath.Join(rel, name, "usr", "share", "spin-stack")
	if err := os.RemoveAll(rel); err != nil {
		return Packed{}, fmt.Errorf("emptying %s: %w", rel, err)
	}
	files, err := shipped(o, filepath.Join(rel, name), share)
	if err != nil {
		return Packed{}, err
	}
	for _, f := range files {
		if err := install(f); err != nil {
			return Packed{}, err
		}
	}
	say(o.Stderr, "packed %d files into %s", len(files), name)
	if err := WriteObjects(share); err != nil {
		return Packed{}, err
	}

	manifest, err := Manifest(o, share)
	if err != nil {
		return Packed{}, err
	}
	if err := os.WriteFile(filepath.Join(share, "machine.env"), []byte(FormatEnv(manifest)), 0o644); err != nil { //nolint:gosec // shipped, read by everyone
		return Packed{}, fmt.Errorf("writing the manifest: %w", err)
	}
	sources, err := Sources(o.Version, o.Pins)
	if err != nil {
		return Packed{}, err
	}
	if err := os.WriteFile(filepath.Join(share, "SOURCES"), []byte(sources), 0o644); err != nil { //nolint:gosec // shipped, read by everyone
		return Packed{}, fmt.Errorf("writing SOURCES: %w", err)
	}
	licenses, err := GoLicenses(ctx, o.Root, filepath.Join(share, "bin", "spin-machine"))
	if err != nil {
		return Packed{}, err
	}
	if err := os.WriteFile(filepath.Join(share, "go-licenses.txt"), []byte(licenses), 0o644); err != nil { //nolint:gosec // shipped, read by everyone
		return Packed{}, fmt.Errorf("writing go-licenses.txt: %w", err)
	}
	alpine, err := AlpineLicenses(ctx, o, AlpineDatabases())
	if err != nil {
		return Packed{}, err
	}
	if err := os.WriteFile(filepath.Join(share, "alpine-licenses.txt"), []byte(alpine), 0o644); err != nil { //nolint:gosec // shipped, read by everyone
		return Packed{}, fmt.Errorf("writing alpine-licenses.txt: %w", err)
	}
	machineBOM, err := BOM(o, share)
	if err != nil {
		return Packed{}, err
	}
	if err := os.MkdirAll(filepath.Join(share, "sbom"), 0o755); err != nil {
		return Packed{}, fmt.Errorf("making the SBOM's directory: %w", err)
	}
	if err := sbom.Write(filepath.Join(share, "sbom", "machine.cdx.json"), machineBOM); err != nil {
		return Packed{}, err
	}

	tarball := filepath.Join(rel, name+".tar.gz")
	tar := exec.CommandContext(ctx, "tar", "-czf", tarball, "-C", rel, name)
	if out, err := tar.CombinedOutput(); err != nil {
		return Packed{}, fmt.Errorf("packing %s: %w: %s", tarball, err, out)
	}
	sum, err := build.FileSHA256(tarball)
	if err != nil {
		return Packed{}, err
	}
	if err := os.WriteFile(tarball+".sha256", []byte(sum+"  "+name+".tar.gz\n"), 0o644); err != nil { //nolint:gosec // published
		return Packed{}, fmt.Errorf("writing %s.sha256: %w", tarball, err)
	}
	// And beside it, of the tarball by its hash: what the release's attestation is made of.
	subject, err := hashed(name+".tar.gz", o.Version, tarball)
	if err != nil {
		return Packed{}, err
	}

	tarBOM, err := sbom.Merge(subject, o.Epoch, machineBOM)
	if err != nil {
		return Packed{}, err
	}
	if err := sbom.Check(tarBOM); err != nil {
		return Packed{}, fmt.Errorf("the tarball's SBOM: %w", err)
	}
	if err := sbom.Write(filepath.Join(rel, name+".cdx.json"), tarBOM); err != nil {
		return Packed{}, err
	}
	if err := packOperator(ctx, o, rel, name); err != nil {
		return Packed{}, err
	}
	// The manifest again, beside the tarball rather than inside it, so it is published as an
	// asset of its own and read without the gigabyte around it.
	if err := os.WriteFile(filepath.Join(rel, "machine.env"), []byte(FormatEnv(manifest)), 0o644); err != nil { //nolint:gosec // published
		return Packed{}, fmt.Errorf("writing the manifest beside the tarball: %w", err)
	}
	return Packed{Tarball: tarball, Manifest: manifest}, nil
}

// shipped is every file the release carries, each one required.
func shipped(o Options, top, share string) ([]file, error) {
	at := func(dir string) string { return filepath.Join(share, dir) }
	fromOut := func(p string) string { return filepath.Join(o.Out, p) }
	// The licence travels with the artefacts: a tarball of GPL binaries and an Ubuntu userland
	// handed over without the terms is the one packaging mistake the recipient cannot recover from.
	files := []file{
		{filepath.Join(o.Root, "LICENSE"), filepath.Join(top, "LICENSE"), "the licence", 0o644},
		{filepath.Join(o.Root, "NOTICE"), filepath.Join(top, "NOTICE"), "the notice", 0o644},
	}
	for _, b := range build.QEMUBinaries {
		files = append(files, file{fromOut("bin/" + b), at("bin/" + b), "the " + b + " binary", 0o755})
	}
	files = append(files, file{fromOut("bin/" + build.SWTPMBinary), at("bin/" + build.SWTPMBinary), "the swtpm binary", 0o755})
	files = append(files, file{fromOut("bin/" + build.PasstBinary), at("bin/" + build.PasstBinary), "the passt binary", 0o755})
	files = append(files, file{fromOut("bin/spin-machine"), at("bin/spin-machine"), "the spin-machine binary", 0o755})
	// shirudo's guest binary, from the commit the kernel's hooks come from, and the licences of
	// what is linked into it: a guest's, beside the kernel, for the initrd and runtime image an
	// operator makes around it (build.ShirudoBinary).
	files = append(files,
		file{fromOut(build.ShirudoBinary), at(build.ShirudoBinary), "the shirudo binary", 0o755},
		file{fromOut(build.ShirudoRuntime), at(build.ShirudoRuntime), "shirudo's runtime entry", 0o755},
		file{fromOut(build.ShirudoLicenses), at(build.ShirudoLicenses), "shirudo's licence texts", 0o644})
	// The objects an installation signs, each the build of its source (build.ShirudoObjects), every
	// one the directory holds: ObjectsRecord names what is packed, and a list here could leave one out.
	objects, _ := filepath.Glob(fromOut(build.ShirudoObjects + "/*.o"))
	if len(objects) == 0 {
		return nil, fmt.Errorf("missing every shirudo object in %s (spin-machine-dev build shirudo makes them)", fromOut(build.ShirudoObjects))
	}
	decoders, _ := filepath.Glob(fromOut(build.ShirudoObjects + "/decoders/*.lua"))
	for _, p := range objects {
		files = append(files, file{p, at(build.ShirudoObjects + "/" + filepath.Base(p)), "the shirudo object " + filepath.Base(p), 0o644})
	}
	// The decoders a confidential object carries, beside it under ShirudoObjects/decoders: the Lua
	// the shirudo part copied from each object's manifests, which objects.json names by source so
	// that spin's control plane signs the object with exactly these (spin-stack/spin#4129).
	for _, p := range decoders {
		rel := build.ShirudoObjects + "/decoders/" + filepath.Base(p)
		files = append(files, file{p, at(rel), "the shirudo decoder " + filepath.Base(p), 0o644})
	}
	// The units a shirudo workspace's root runs (build.ShirudoUnits), every one the directory holds.
	units, _ := filepath.Glob(fromOut(build.ShirudoUnits + "/*"))
	if len(units) == 0 {
		return nil, fmt.Errorf("missing every shirudo unit in %s (spin-machine-dev build shirudo renders them)", fromOut(build.ShirudoUnits))
	}
	for _, p := range units {
		files = append(files, file{p, at(build.ShirudoUnits + "/" + filepath.Base(p)), "the shirudo unit " + filepath.Base(p), 0o644})
	}
	// shirudo's signing subset (build.ShirudoSigning), whatever the directory holds, each a regular
	// file because spin's install drops links. No clang: the control plane signs the objects above
	// and compiles nothing.
	signing := fromOut(build.ShirudoSigning)
	if _, err := os.Stat(filepath.Join(signing, "shirudo-build")); err != nil {
		return nil, fmt.Errorf("missing shirudo's signing subset (spin-machine-dev build shirudo makes it): %w", err)
	}
	err := filepath.WalkDir(signing, func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		if !d.Type().IsRegular() {
			return fmt.Errorf("%s is not a regular file, and spin's install places only those", p)
		}
		info, err := d.Info()
		if err != nil {
			return fmt.Errorf("reading %s: %w", p, err)
		}
		mode := os.FileMode(0o644)
		if info.Mode()&0o111 != 0 {
			mode = 0o755
		}
		rel, err := filepath.Rel(signing, p)
		if err != nil {
			return err
		}
		files = append(files, file{p, at(build.ShirudoSigning + "/" + filepath.ToSlash(rel)), "shirudo's " + d.Name(), mode})
		return nil
	})
	if err != nil {
		return nil, err
	}
	// mkfs.ext4 and the configuration it reads together: what an ext4 is made with is what both
	// default to. debugfs, e2fsck and dumpe2fs from the same build: the probes edit a copy of the
	// base image with this debugfs, because an older one refuses features it does not know.
	for _, b := range build.E2fsprogsBinaries {
		files = append(files, file{fromOut("bin/" + b), at("bin/" + b), "the " + b + " binary", 0o755})
	}
	files = append(files, file{fromOut("e2fsprogs/mke2fs.conf"), at("e2fsprogs/mke2fs.conf"), "mke2fs.conf", 0o644})
	for _, f := range build.Firmware {
		files = append(files, file{fromOut("qemu/" + f), at("qemu/" + f), "firmware " + f, 0o644})
	}
	// Every patch of every part the machine patches (patched.Parts), never a list of patches:
	// mtrr.patch was added to the build and not to a list here, and v20261001.01 shipped a qboot.bin
	// without the change it was built with. A changed GPL source is distributed with its changes. A
	// directory with no patch is a part built as upstream has it (systemd since 262, #791); a missing
	// directory is a build or checkout that is not there.
	for _, p := range patched.Parts {
		at, ok := patchesShipped[p.Name]
		if !ok {
			return nil, fmt.Errorf("%s's patches have no place in the release: patchesShipped names none", p.Name)
		}
		found, err := patchesOf(o, p)
		if err != nil {
			return nil, fmt.Errorf("missing every %s: %w", at.what, err)
		}
		for _, f := range found {
			files = append(files, file{f, filepath.Join(share, at.prefix+filepath.Base(f)), at.what + " " + filepath.Base(f), 0o644})
		}
	}
	files = append(files,
		file{filepath.Join(o.Root, "qemu/qboot/COPYING"), at("qemu/qboot-COPYING"), "qboot's licence", 0o644},
		// vmlinux is what the machine boots, through PVH, the kernel moving itself to a random
		// base (#645), and what a reader of the kernel's symbols opens. No bzImage since #660.
		file{fromOut("kernel/vmlinux"), at("kernel/vmlinux"), "the guest kernel", 0o644},
		file{fromOut("kernel/kernel-config"), at("kernel/kernel-config"), "the kernel config", 0o644},
		// What the kernel compiled, one source or header a line: what `cves` judges a release's
		// kernel against the kernel CNA's CVEs with.
		file{fromOut("kernel/sources"), at("kernel/sources"), "the kernel's sources list", 0o644},
		// What QEMU linked, one source or header a line: what qemu-cves judges a release's QEMU
		// against the CVEs QEMU's commits name with.
		file{fromOut("qemu/sources"), at("qemu/sources"), "QEMU's sources list", 0o644},
		file{fromOut("image/rootfs.qcow2"), at("image/rootfs.qcow2"), "the base image", 0o444},
		file{fromOut("packages.txt"), at("packages.txt"), "the image's package list", 0o644},
		file{fromOut("licenses.txt"), at("licenses.txt"), "the image's licence texts", 0o644},
	)
	return files, nil
}

// patchesShipped is where in usr/share/spin-stack the release ships each patched part's patches,
// and what an error calls one.
var patchesShipped = map[string]struct{ prefix, what string }{
	"qboot":   {"qemu/qboot-", "qboot's patch"},
	"swtpm":   {"qemu/swtpm-", "swtpm's patch"},
	"qemu":    {"qemu/patches/", "QEMU patch"},
	"kernel":  {"kernel/patches/", "kernel patch"},
	"openssh": {"openssh/", "OpenSSH patch"},
	"systemd": {"systemd/", "systemd patch"},
}

// patchesOf are part p's patches, sorted, as the release ships them and the SBOM names them: the
// checkout's, and the kernel's as its build left them in Out, which is what its Dockerfile applied.
// A part's directory that is not there is an error.
func patchesOf(o Options, p patched.Part) ([]string, error) {
	dir := o.Root
	if p.Name == "kernel" {
		dir = o.Out
	}
	glob := filepath.Join(dir, p.Patches)
	if _, err := os.Stat(filepath.Dir(glob)); err != nil {
		return nil, err
	}
	found, _ := filepath.Glob(glob)
	slices.Sort(found)
	return found, nil
}

// ObjectsRecord is the release's record of what an installation may sign, under
// usr/share/spin-stack: one Object for each file in build.ShirudoObjects, which an installation's
// control plane signs and nothing else (spin-stack/spin#2043). The tarball's provenance covers it.
const ObjectsRecord = "shirudo/objects.json"

// An Object is one entry of ObjectsRecord: the upatch name the object is signed under, its path
// under usr/share/spin-stack and its sha256, and, where the release marks it, whether it is signed
// as confidential and the decoders it carries. spin's control plane reads this and signs each
// object with exactly the mark and decoders it names (spin-stack/spin's internal/controlplane/shirudo,
// which refuses a field it does not know, so an older spin refuses a release that marks an object).
type Object struct {
	Name         string    `json:"name"`
	Path         string    `json:"path"`
	SHA256       string    `json:"sha256"`
	Confidential bool      `json:"confidential,omitempty"`
	Decoders     []Decoder `json:"decoders,omitempty"`
}

// A Decoder is one entry of an Object's decoders: the source the object's decoder manifest names it
// by (a path relative to the object, which spin lays the Lua at), its path under usr/share/spin-stack
// and its sha256.
type Decoder struct {
	Source string `json:"source"`
	Path   string `json:"path"`
	SHA256 string `json:"sha256"`
}

// WriteObjects writes ObjectsRecord under share from the objects packed there, each named by its
// file. A lab tree that builds its own shirudo writes it again: spin's control plane reads it.
func WriteObjects(share string) error {
	packed, _ := filepath.Glob(filepath.Join(share, build.ShirudoObjects, "*.o"))
	var objects []Object
	named := map[string]bool{}
	for _, p := range packed {
		sum, err := build.FileSHA256(p)
		if err != nil {
			return err
		}
		name := strings.TrimSuffix(filepath.Base(p), ".o")
		o := Object{Name: name, Path: build.ShirudoObjects + "/" + filepath.Base(p), SHA256: sum,
			Confidential: build.ConfidentialObjects[name]}
		sources, err := build.ObjectDecoders(p)
		if err != nil {
			return err
		}
		for _, src := range sources {
			dp := filepath.Join(share, build.ShirudoObjects, src)
			dsum, err := build.FileSHA256(dp)
			if err != nil {
				return fmt.Errorf("%s names the decoder %s, which the shirudo part did not pack beside it: %w", name, src, err)
			}
			o.Decoders = append(o.Decoders, Decoder{Source: src, Path: build.ShirudoObjects + "/" + src, SHA256: dsum})
			named[filepath.Join(build.ShirudoObjects, src)] = true
		}
		objects = append(objects, o)
	}
	// A decoder packed beside the objects that no object's manifests name has no place in the
	// release: spin signs an object with the decoders it names, so a stray Lua would ship unsigned
	// and unread. Refuse it here, where the objects themselves are held to what the build compiles.
	decoders, _ := filepath.Glob(filepath.Join(share, build.ShirudoObjects, "decoders", "*.lua"))
	for _, p := range decoders {
		rel, err := filepath.Rel(share, p)
		if err != nil {
			return err
		}
		if !named[filepath.ToSlash(rel)] {
			return fmt.Errorf("%s is packed beside the objects, and no object's manifests name it", filepath.ToSlash(rel))
		}
	}
	b, err := json.MarshalIndent(objects, "", "  ")
	if err != nil {
		return fmt.Errorf("encoding %s: %w", ObjectsRecord, err)
	}
	if err := os.WriteFile(filepath.Join(share, ObjectsRecord), append(b, '\n'), 0o644); err != nil { //nolint:gosec // shipped, read by everyone
		return fmt.Errorf("writing %s: %w", ObjectsRecord, err)
	}
	return nil
}

// packOperator packs shirudo's operator half into OperatorTarball beside the main tarball, with its
// .sha256 and its SBOM, inside it and beside it, as the main tarball has them. Packed from Out as
// it is, each name put under the main tarball's tree: only names, so llvm-strip still links to the
// llvm-objcopy beside it.
func packOperator(ctx context.Context, o Options, rel, name string) error {
	if _, err := os.Stat(filepath.Join(o.Out, build.ShirudoOperator, "install")); err != nil {
		return fmt.Errorf("missing shirudo's operator half (spin-machine-dev build shirudo makes it): %w", err)
	}
	opBOM, err := OperatorBOM(o)
	if err != nil {
		return err
	}
	const inner = "sbom/shirudo-operator.cdx.json"
	if err := sbom.Write(filepath.Join(o.Out, inner), opBOM); err != nil {
		return err
	}
	file := OperatorTarball(o.Version)
	tarball := filepath.Join(rel, file)
	// The modes are the build's and the SBOM's is set, whatever the packer's umask.
	tar := exec.CommandContext(ctx, "tar", "-czf", tarball, "--mode=go-w",
		"--transform", "flags=r;s,^,"+name+"/usr/share/spin-stack/,", "-C", o.Out, build.ShirudoOperator, inner)
	if out, err := tar.CombinedOutput(); err != nil {
		return fmt.Errorf("packing %s: %w: %s", tarball, err, out)
	}
	sum, err := build.FileSHA256(tarball)
	if err != nil {
		return err
	}
	if err := os.WriteFile(tarball+".sha256", []byte(sum+"  "+file+"\n"), 0o644); err != nil { //nolint:gosec // published
		return fmt.Errorf("writing %s.sha256: %w", tarball, err)
	}
	subject, err := hashed(file, o.Version, tarball)
	if err != nil {
		return err
	}
	tarBOM, err := sbom.Merge(subject, o.Epoch, opBOM)
	if err != nil {
		return err
	}
	// release sign attests each tarball with the .cdx.json of its name.
	return sbom.Write(filepath.Join(rel, strings.TrimSuffix(file, ".tar.gz")+".cdx.json"), tarBOM)
}

// OperatorBOM is what shirudo's operator half is made of, under Out: shirudo-build and clang by
// their hashes, the libraries shirudo-build links, which are guest/shirudo's, the Ubuntu packages
// in its debs/, and the sources they were built from.
func OperatorBOM(o Options) (*cdx.BOM, error) {
	shirudo, err := o.Pins.Get("shirudo")
	if err != nil {
		return nil, err
	}
	llvm, err := o.Pins.Get("llvm")
	if err != nil {
		return nil, err
	}
	var parts []*cdx.BOM
	for _, l := range []struct{ name, list string }{
		{"shirudo-build-libraries", build.ShirudoPackages},
		{"shirudo-operator-packages", build.ShirudoOperatorPackages},
	} {
		raw, err := os.ReadFile(filepath.Join(o.Out, l.list))
		if err != nil {
			return nil, fmt.Errorf("missing %s (spin-machine-dev build shirudo makes it): %w", l.list, err)
		}
		pkgs, err := sbom.Dpkg(raw, "ubuntu")
		if err != nil {
			return nil, err
		}
		parts = append(parts, sbom.New(subject(l.name, shirudo.Pin), pkgs, nil, o.Epoch))
	}
	pins, err := sbom.Pins(o.Pins, strings.Fields("shirudo llvm openssl curl tpm2-tss ubuntu")...)
	if err != nil {
		return nil, err
	}
	parts = append(parts, sbom.New(subject("shirudo-operator-sources", o.Version), pins, nil, o.Epoch))
	op := filepath.Join(o.Out, build.ShirudoOperator)
	for _, f := range []struct{ path, version string }{
		{build.ShirudoBuild, shirudo.Pin},
		{build.ShirudoClang, llvm.Version},
		{"libexec/shirudo/llvm/bin/llvm-objcopy", llvm.Version},
	} {
		c, err := sbom.File(filepath.Base(f.path), f.version, filepath.Join(op, f.path))
		if err != nil {
			return nil, err
		}
		parts = append(parts, sbom.New(c, nil, nil, o.Epoch))
	}
	b, err := sbom.Merge(subject("shirudo-operator", o.Version), o.Epoch, parts...)
	if err != nil {
		return nil, err
	}
	if err := sbom.Check(b); err != nil {
		return nil, fmt.Errorf("the operator half's SBOM: %w", err)
	}
	return b, nil
}

// install copies f, refusing one that is not there.
func install(f file) error {
	in, err := os.Open(f.src)
	if err != nil {
		return fmt.Errorf("missing %s: %w (spin-machine-dev build makes it)", f.what, err)
	}
	defer func() { _ = in.Close() }()
	if err := os.MkdirAll(filepath.Dir(f.dest), 0o755); err != nil {
		return fmt.Errorf("packing %s: %w", f.what, err)
	}
	out, err := os.OpenFile(f.dest, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, f.mode) //nolint:gosec // the release tree
	if err != nil {
		return fmt.Errorf("packing %s: %w", f.what, err)
	}
	if _, err := io.Copy(out, in); err != nil {
		_ = out.Close()
		return fmt.Errorf("packing %s: %w", f.what, err)
	}
	if err := out.Close(); err != nil {
		return fmt.Errorf("packing %s: %w", f.what, err)
	}
	return os.Chmod(f.dest, f.mode)
}

// ManifestKeys are machine.env's keys, in the order it is written.
var ManifestKeys = []string{"version", "source_commit", "qemu_version", "kernel_version", "e2fsprogs_version", "built",
	"qemu_sha256", "kernel_sha256", "bios_sha256", "image_sha256"}

// Manifest is what the release is, in a form something other than a human reads: the files'
// checksums say what it is made of, and decide nothing about checkpoints, which the machine's
// record does (machine.CanResume). source_commit says which tree it came out of, which the
// version alone does not: a manifest that cannot be read without the repository it came from is
// half a manifest.
func Manifest(o Options, share string) (map[string]string, error) {
	m := map[string]string{
		"version":       o.Version,
		"source_commit": o.Commit,
		"built":         o.Now.UTC().Format(time.RFC3339),
	}
	for _, p := range []string{"qemu", "kernel", "e2fsprogs"} {
		e, err := o.Pins.Get(p)
		if err != nil {
			return nil, err
		}
		m[p+"_version"] = e.Version
	}
	// The files the release is read as by machine.OpenRelease, the one description of its tree: a
	// tree it does not open is not packed.
	r, err := machine.OpenRelease(share)
	if err != nil {
		return nil, fmt.Errorf("the packed tree is not a machine: %w", err)
	}
	s, err := r.Spec("")
	if err != nil {
		return nil, err
	}
	rootfs, err := r.Rootfs()
	if err != nil {
		return nil, err
	}
	for k, path := range map[string]string{
		"qemu_sha256":   s.QEMU,
		"kernel_sha256": s.Kernel,
		"bios_sha256":   filepath.Join(s.Firmware, machine.DefaultBIOS),
		"image_sha256":  rootfs,
	} {
		sum, err := build.FileSHA256(path)
		if err != nil {
			return nil, err
		}
		m[k] = sum
	}
	return m, nil
}

// FormatEnv is a manifest as machine.env is written: key=value lines, in ManifestKeys' order.
func FormatEnv(m map[string]string) string {
	var b strings.Builder
	for _, k := range ManifestKeys {
		fmt.Fprintf(&b, "%s=%s\n", k, m[k])
	}
	return b.String()
}

// ParseEnv reads a machine.env: key=value lines, the first of a key winning.
func ParseEnv(text string) map[string]string {
	m := map[string]string{}
	for line := range strings.Lines(text) {
		k, v, ok := strings.Cut(strings.TrimRight(line, "\n"), "=")
		if _, seen := m[k]; ok && !seen {
			m[k] = v
		}
	}
	return m
}

// BOM is what the release is made of, as a scanner reads it: CycloneDX, one component per thing
// shipped and the version it was built from. Read from what the builds recorded - the apk
// databases the static binaries were linked in, the image's dpkg database, versions.yaml's pins -
// never from a list kept here. A component with no version fails it: a scanner cannot match it.
func BOM(o Options, share string) (*cdx.BOM, error) {
	version := func(name string) string { e, _ := o.Pins.Get(name); return e.Version }
	var parts []*cdx.BOM
	// The packages each static binary links (apkLinked).
	for _, a := range apkLinked {
		raw, err := os.ReadFile(filepath.Join(o.Out, "sbom", a.db))
		if err != nil {
			return nil, fmt.Errorf("missing the apk database %s (spin-machine-dev build makes it): %w", a.db, err)
		}
		shippedPkgs, built, err := sbom.Apk(raw, "alpine", strings.Split(a.only, ","))
		if err != nil {
			return nil, err
		}
		parts = append(parts, sbom.New(subject(a.name, version(a.pin)), shippedPkgs, built, o.Epoch))
	}
	// The Ubuntu packages whose static archives shirudo links, as the build recorded them.
	raw, err := os.ReadFile(filepath.Join(o.Out, build.ShirudoPackages))
	if err != nil {
		return nil, fmt.Errorf("missing %s (spin-machine-dev build shirudo makes it): %w", build.ShirudoPackages, err)
	}
	linked, err := sbom.Dpkg(raw, "ubuntu")
	if err != nil {
		return nil, err
	}
	shirudo, err := o.Pins.Get("shirudo")
	if err != nil {
		return nil, err
	}
	parts = append(parts, sbom.New(subject("shirudo-libraries", shirudo.Pin), linked, nil, o.Epoch))
	raw, err = os.ReadFile(filepath.Join(share, "packages.txt"))
	if err != nil {
		return nil, fmt.Errorf("reading the image's package list: %w", err)
	}
	image, err := sbom.Dpkg(raw, "ubuntu")
	if err != nil {
		return nil, err
	}
	if err := fromTheirRepositories(o.Pins, image); err != nil {
		return nil, err
	}
	parts = append(parts, sbom.New(subject("base-image", o.Version), image, nil, o.Epoch))
	// Each part the machine patches (patched.Parts) is built with this repository's patches, when
	// its directory holds any: they are in its source's pedigree, so the SBOM does not say
	// upstream's source is what was compiled.
	pins, err := sbom.Pins(o.Pins, strings.Fields("qemu qboot swtpm libtpms json-glib passt e2fsprogs kernel shirudo openssl curl tpm2-tss ubuntu systemd-source openssh-source task git-lfs gh uv mise go node pnpm buildkit kasmvnc-source kasmvnc-novnc")...)
	if err != nil {
		return nil, err
	}
	for _, p := range patched.Parts {
		i := slices.IndexFunc(pins, func(c cdx.Component) bool { return c.Name == p.Pin })
		if i < 0 {
			return nil, fmt.Errorf("%s is patched, and the SBOM names no source %s", p.Name, p.Pin)
		}
		found, err := patchesOf(o, p)
		if err != nil {
			return nil, fmt.Errorf("%s's patches: %w", p.Pin, err)
		}
		if pins[i], err = sbom.Patched(pins[i], found...); err != nil {
			return nil, err
		}
	}
	parts = append(parts, sbom.New(subject("sources", o.Version), pins, nil, o.Epoch))
	// The files themselves, by their hashes: the firmware is the QEMU tarball's own build of it.
	var each []struct{ path, version string }
	for _, b := range build.QEMUBinaries {
		each = append(each, struct{ path, version string }{"bin/" + b, version("qemu")})
	}
	for _, f := range build.Firmware {
		if f != "qboot.bin" {
			each = append(each, struct{ path, version string }{"qemu/" + f, version("qemu")})
		}
	}
	for _, b := range build.E2fsprogsBinaries {
		each = append(each, struct{ path, version string }{"bin/" + b, version("e2fsprogs")})
	}
	each = append(each, struct{ path, version string }{"bin/" + build.SWTPMBinary, version("swtpm")})
	each = append(each, struct{ path, version string }{"bin/" + build.PasstBinary, version("passt")})
	qboot, err := o.Pins.Get("qboot")
	if err != nil {
		return nil, err
	}
	each = append(each,
		struct{ path, version string }{build.ShirudoBinary, shirudo.Pin},
		struct{ path, version string }{build.ShirudoRuntime, shirudo.Pin},
		struct{ path, version string }{build.ShirudoSigning + "/shirudo-build", shirudo.Pin},
		struct{ path, version string }{"qemu/qboot.bin", qboot.Pin},
		struct{ path, version string }{"kernel/vmlinux", version("kernel")},
		struct{ path, version string }{"image/rootfs.qcow2", o.Version},
	)
	for _, f := range each {
		c, err := sbom.File(filepath.Base(f.path), f.version, filepath.Join(share, f.path))
		if err != nil {
			return nil, err
		}
		parts = append(parts, sbom.New(c, nil, nil, o.Epoch))
	}
	// spin-machine by its hash and the modules its build info lists: the one Go binary shipped.
	tool, err := sbom.Go(o.Version, filepath.Join(share, "bin", "spin-machine"))
	if err != nil {
		return nil, err
	}
	parts = append(parts, sbom.New(tool, nil, nil, o.Epoch))
	// The machine, as the manifest describes it.
	machine, err := hashed("spin-machine", o.Version, filepath.Join(share, "machine.env"))
	if err != nil {
		return nil, err
	}

	b, err := sbom.Merge(machine, o.Epoch, parts...)
	if err != nil {
		return nil, err
	}
	if err := sbom.Check(b); err != nil {
		return nil, fmt.Errorf("the release's SBOM: %w", err)
	}
	return b, nil
}

// debRepositories are where versions.yaml pins a .deb from, each with the vendor a package URL names
// for it and the qualifier that says which of the vendor's: Debian's advisories are by release.
var debRepositories = []struct{ url, vendor, qualifier string }{
	{"https://download.docker.com/linux/ubuntu", "docker", "repository_url=https://download.docker.com/linux/ubuntu"},
	{"https://snapshot.debian.org/archive", "debian", "distro=debian-13"},
	{"https://github.com/spin-stack/KasmVNC", "spin-stack", "repository_url=https://github.com/spin-stack/KasmVNC"},
}

// fromTheirRepositories names each package versions.yaml pins as a .deb by who published it rather
// than as Ubuntu's: Docker's six (#609) as pkg:deb/docker, the desktop's Chromium and the library it
// links as pkg:deb/debian, with the .deb's URL and SHA-256. Named pkg:deb/ubuntu, a scanner looks
// for them in Ubuntu's advisories, where they are not, and misses their vendor's (#621). A pinned
// .deb the image did not record, or recorded at another version, is an image that did not install
// what versions.yaml says it did.
func fromTheirRepositories(v *versions.Versions, image []cdx.Component) error {
	for _, e := range v.Entries {
		file := filepath.Base(e.URL())
		if e.Kind != versions.Download || !strings.HasSuffix(file, ".deb") {
			continue
		}
		n := slices.IndexFunc(debRepositories, func(r struct{ url, vendor, qualifier string }) bool {
			return strings.HasPrefix(e.URL(), r.url+"/")
		})
		if n < 0 {
			return fmt.Errorf("%s: %s is from no repository the SBOM knows a vendor for", e.Name, e.URL())
		}
		repository := debRepositories[n]
		pkg, _, _ := strings.Cut(file, "_")
		i := slices.IndexFunc(image, func(c cdx.Component) bool { return c.Name == pkg })
		if i < 0 {
			return fmt.Errorf("%s: versions.yaml pins %s, and the image's package list does not have it", e.Name, pkg)
		}
		c := &image[i]
		// dpkg's version is the pinned one between an epoch and Docker's -1~ubuntu suffix.
		rest, ok := strings.CutPrefix(c.Version[strings.Index(c.Version, ":")+1:], e.Version)
		if !ok || !(rest == "" || rest[0] == '-' || rest[0] == '~') {
			return fmt.Errorf("%s: versions.yaml pins %s %s, and the image has %s", e.Name, pkg, e.Version, c.Version)
		}
		_, arch, _ := strings.Cut(c.PackageURL, "?arch=")
		c.PackageURL = "pkg:deb/" + repository.vendor + "/" + pkg + "@" + c.Version + "?arch=" + arch + "&" + repository.qualifier
		c.Hashes = &[]cdx.Hash{{Algorithm: cdx.HashAlgoSHA256, Value: e.Pin}}
		c.ExternalReferences = &[]cdx.ExternalReference{{Type: cdx.ERTypeDistribution, URL: e.URL()}}
	}
	return nil
}

// subject is a BOM's subject as go-tools' sbom command names one.
func subject(name, version string) cdx.Component {
	return cdx.Component{Type: cdx.ComponentTypeApplication, Name: name, Version: version,
		PackageURL: "pkg:generic/" + name + "@" + version}
}

// hashed is a merged BOM's subject: the generic component, with path's hashes - the file the BOM
// describes.
func hashed(name, version, path string) (cdx.Component, error) {
	f, err := sbom.File(name, version, path)
	if err != nil {
		return cdx.Component{}, err
	}
	s := subject(name, version)
	s.Hashes = f.Hashes
	return s, nil
}

func say(w io.Writer, format string, a ...any) {
	if w != nil {
		_, _ = fmt.Fprintf(w, format+"\n", a...)
	}
}
