// SPDX-License-Identifier: Apache-2.0

package release

import (
	"archive/tar"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	cdx "github.com/CycloneDX/cyclonedx-go"
	"github.com/spin-stack/go-tools/sbom"
	"github.com/spin-stack/go-tools/versions"

	"github.com/spin-stack/machine/internal/build"
	"github.com/spin-stack/machine/internal/elftest"
	"github.com/spin-stack/machine/internal/patched"
	"github.com/spin-stack/machine/machine"
)

func pins(t *testing.T) *versions.Versions {
	t.Helper()
	v, err := versions.Load(filepath.Join("..", "..", versions.File))
	if err != nil {
		t.Fatal(err)
	}
	return v
}

func put(t *testing.T, path, body string, mode os.FileMode) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(body), mode); err != nil {
		t.Fatal(err)
	}
}

// apkDB is an apk database holding every package of only, each built from the aport its name
// without -static or -dev names, at aports commit fakeCommit.
func apkDB(only string) string {
	var b strings.Builder
	for _, p := range strings.Split(only, ",") {
		b.WriteString("P:" + p + "\nV:1.0-r0\nA:x86_64\nL:MIT\no:" + origin(p) + "\nc:" + fakeCommit + "\n\n")
	}
	return b.String() + "P:make\nV:4.4-r0\nA:x86_64\n"
}

// tree is a repository and a built _output a release can be packed from.
func tree(t *testing.T) (root, out string) {
	t.Helper()
	root, out = t.TempDir(), t.TempDir()
	for _, f := range []string{"LICENSE", "NOTICE", "qemu/qboot/COPYING", "qemu/qboot/mtrr.patch", "qemu/qboot/pam.patch", "qemu/swtpm/s.patch", "qemu/patches/0001-a.patch",
		"image/openssh/a.patch", "image/systemd/Dockerfile"} {
		put(t, filepath.Join(root, f), f, 0o644)
	}
	for _, b := range append(slices.Clone(build.QEMUBinaries), append(build.E2fsprogsBinaries, build.SWTPMBinary, build.PasstBinary)...) {
		put(t, filepath.Join(out, "bin", b), b, 0o755)
	}
	for _, f := range []string{"go.mod", "go.sum"} {
		put(t, filepath.Join(root, f), string(mustRead(t, filepath.Join("..", "..", f))), 0o644)
	}
	put(t, filepath.Join(out, "bin", "spin-machine"), string(mustRead(t, spinMachine)), 0o755)
	for _, f := range build.Firmware {
		put(t, filepath.Join(out, "qemu", f), f, 0o644)
	}
	for _, f := range []string{"e2fsprogs/mke2fs.conf", "kernel/kernel-config", "kernel/sources", "qemu/sources",
		"kernel/patches/0001-k.patch", "image/rootfs.qcow2", "licenses.txt"} {
		put(t, filepath.Join(out, f), f, 0o644)
	}
	// A vmlinux as a release's is: entered through PVH, and moving itself (machine.PVH).
	put(t, filepath.Join(out, "kernel/vmlinux"), string(elftest.Kernel([]uint32{18, 19}, nil)), 0o644)
	// Docker's packages, as dpkg records them: an epoch and Docker's suffix around the pinned version.
	// First, so that the first line of the list is one of them.
	var list string
	for _, e := range pins(t).Entries {
		if file := filepath.Base(e.URL()); strings.HasSuffix(file, ".deb") {
			// The .deb's name is <package>_<version>_<arch>.deb, KasmVNC's with the distribution
			// before the version.
			f := strings.Split(strings.TrimSuffix(file, ".deb"), "_")
			list += f[0] + " 5:" + f[len(f)-2] + " " + f[len(f)-1] + "\n"
		}
	}
	put(t, filepath.Join(out, "packages.txt"), list+"bash 5.2-1 amd64\nlibc6 2.39-1 amd64\n", 0o644)
	put(t, filepath.Join(out, "sbom/qemu.apk"), apkDB("glib-static,pcre2-static,libffi-dev,pixman-static,zlib-static,libseccomp-static,libcap-ng-static,liburing-dev,libaio-dev,gettext-static,openssl-libs-static,jemalloc-static,musl-dev,gcc"), 0o644)
	put(t, filepath.Join(out, build.ShirudoBinary), "shirudo", 0o755)
	put(t, filepath.Join(out, build.ShirudoRuntime), "shirudo-runtime", 0o755)
	put(t, filepath.Join(out, build.ShirudoLicenses), "shirudo's licences", 0o644)
	put(t, filepath.Join(out, build.ShirudoObjects, "spin-seal.o"), string(elftest.Object()), 0o644)
	put(t, filepath.Join(out, build.ShirudoObjects, "af-alg-block.o"), string(elftest.Object()), 0o644)
	for _, u := range build.ShirudoRootUnits {
		put(t, filepath.Join(out, build.ShirudoUnits, u), "ExecStart=/run/shirudo/runtime/usr/bin/shirudo init\n", 0o644)
	}
	put(t, filepath.Join(out, build.ShirudoPackages), "libc6-dev 2.43-2ubuntu2.7 amd64\nlibelf-dev 0.194-4 amd64\n", 0o644)
	op := filepath.Join(out, build.ShirudoOperator)
	put(t, filepath.Join(op, "install"), "#!/bin/sh\n", 0o755)
	put(t, filepath.Join(op, build.ShirudoBuild), "shirudo-build", 0o755)
	put(t, filepath.Join(op, build.ShirudoClang), "clang", 0o755)
	sign := filepath.Join(out, build.ShirudoSigning)
	put(t, filepath.Join(sign, "shirudo-build"), "shirudo-build", 0o755)
	for _, f := range []string{"shirudo-gen-image", "shirudo-gen-runtime", "shirudo-gen-verity", "shirudo-runtime-elf"} {
		put(t, filepath.Join(sign, "gen-image", f), f, 0o755)
	}
	for _, f := range []string{"common.sh", "runtime-service.conf.in", "runtime-service-static.conf.in"} {
		put(t, filepath.Join(sign, "gen-image", f), f, 0o644)
	}
	put(t, filepath.Join(op, "libexec/shirudo/llvm/bin/llvm-objcopy"), "llvm-objcopy", 0o755)
	if err := os.Symlink("llvm-objcopy", filepath.Join(op, "libexec/shirudo/llvm/bin/llvm-strip")); err != nil {
		t.Fatal(err)
	}
	put(t, filepath.Join(op, "debs/dracut-core_110-11ubuntu0.1_amd64.deb"), "deb", 0o644)
	put(t, filepath.Join(out, build.ShirudoOperatorPackages), "dracut-core 110-11ubuntu0.1 amd64\n", 0o644)
	put(t, filepath.Join(out, "sbom/e2fsprogs.apk"), apkDB("libarchive-static,acl-static,zlib-static,xz-static,zstd-static,bzip2-static,lz4-static,expat-static,openssl-libs-static,musl-dev,gcc"), 0o644)
	return root, out
}

func options(t *testing.T, root, out string) Options {
	t.Helper()
	return Options{Root: root, Out: out, Version: "v20261119.07", Pins: pins(t), Commit: "abc", Epoch: time.Unix(1, 0),
		Now: time.Date(2026, 11, 19, 1, 2, 3, 0, time.UTC), Alpine: newFakeAlpine(t).sources(t)}
}

// listing is the tarball's entries, and their modes, past its top directory.
func listing(t *testing.T, path string) map[string]int64 {
	t.Helper()
	f, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = f.Close() }()
	z, err := gzip.NewReader(f)
	if err != nil {
		t.Fatal(err)
	}
	r := tar.NewReader(z)
	got := map[string]int64{}
	for {
		h, err := r.Next()
		if errors.Is(err, io.EOF) {
			return got
		}
		if err != nil {
			t.Fatal(err)
		}
		if h.Typeflag == tar.TypeReg {
			_, rest, _ := strings.Cut(h.Name, "/")
			got[rest] = h.Mode
		}
	}
}

func TestAReleaseShipsEveryPartAndSaysWhatItIs(t *testing.T) {
	root, out := tree(t)
	o := options(t, root, out)
	packed, err := Pack(context.Background(), o)
	if err != nil {
		t.Fatal(err)
	}
	name := Name(o.Version)
	if packed.Tarball != filepath.Join(out, "release", name+".tar.gz") {
		t.Errorf("tarball at %s", packed.Tarball)
	}
	share := "usr/share/spin-stack/"
	got := listing(t, packed.Tarball)
	want := map[string]int64{"LICENSE": 0o644, "NOTICE": 0o644, share + "image/rootfs.qcow2": 0o444, share + "bin/qemu-img": 0o755, share + "bin/swtpm": 0o755, share + "bin/passt": 0o755, share + "bin/spin-machine": 0o755, share + "go-licenses.txt": 0o644, share + "alpine-licenses.txt": 0o644,
		share + "guest/shirudo": 0o755, share + "guest/shirudo-runtime": 0o755, share + "shirudo-licenses.txt": 0o644,
		share + "shirudo/objects/spin-seal.o": 0o644, share + "shirudo/objects/af-alg-block.o": 0o644, share + "shirudo/objects.json": 0o644,
		share + "bin/debugfs": 0o755, share + "qemu/qboot.bin": 0o644, share + "qemu/qboot-mtrr.patch": 0o644, share + "qemu/qboot-pam.patch": 0o644,
		share + "qemu/swtpm-s.patch": 0o644,
		share + "qemu/qboot-COPYING": 0o644, share + "qemu/patches/0001-a.patch": 0o644, share + "kernel/patches/0001-k.patch": 0o644,
		share + "openssh/a.patch": 0o644, share + "kernel/vmlinux": 0o644, share + "kernel/sources": 0o644, share + "qemu/sources": 0o644, share + "machine.env": 0o644, share + "SOURCES": 0o644,
		share + "e2fsprogs/mke2fs.conf": 0o644, share + "packages.txt": 0o644}
	for f, mode := range want {
		if m, ok := got[f]; !ok || m != mode {
			t.Errorf("%s: in the tarball %v, mode %o; want %o", f, ok, m, mode)
		}
	}
	if len(got) != 55 {
		t.Errorf("the tarball holds %d files, want 55: %v", len(got), slices.Sorted(func(yield func(string) bool) {
			for k := range got {
				if !yield(k) {
					return
				}
			}
		}))
	}
	sum, _ := build.FileSHA256(packed.Tarball)
	if b, _ := os.ReadFile(packed.Tarball + ".sha256"); string(b) != sum+"  "+name+".tar.gz\n" {
		t.Errorf("the tarball's sha256 file says %q", b)
	}
	env, err := os.ReadFile(filepath.Join(out, "release", "machine.env"))
	if err != nil {
		t.Fatal(err)
	}
	m := ParseEnv(string(env))
	vm, _ := build.FileSHA256(filepath.Join(out, "kernel/vmlinux"))
	q, _ := o.Pins.Get("qemu")
	for k, v := range map[string]string{"version": o.Version, "source_commit": "abc", "built": "2026-11-19T01:02:03Z",
		"kernel_sha256": vm, "qemu_version": q.Version} {
		if m[k] != v {
			t.Errorf("machine.env %s=%q, want %q", k, m[k], v)
		}
	}
	if !slices.Equal(slices.Sorted(func(yield func(string) bool) {
		for k := range m {
			if !yield(k) {
				return
			}
		}
	}), slices.Sorted(slices.Values(ManifestKeys))) {
		t.Errorf("machine.env's keys are %v", m)
	}
	if !maps(packed.Manifest, m) {
		t.Errorf("Pack said the manifest is %v, and wrote %v", packed.Manifest, m)
	}
	b, err := sbom.Read(filepath.Join(out, "release", name+".cdx.json"))
	if err != nil || sbom.Check(b) != nil {
		t.Errorf("the tarball's SBOM: %v", err)
	}
	if b.Metadata.Component.Name != name+".tar.gz" || len(*b.Metadata.Component.Hashes) == 0 {
		t.Errorf("the tarball's SBOM describes %+v", b.Metadata.Component)
	}
	inner, err := sbom.Read(filepath.Join(out, "release", name, share, "sbom", "machine.cdx.json"))
	if err != nil || inner.Metadata.Component.Name != "spin-machine" {
		t.Fatalf("the machine's SBOM: %v", err)
	}
	raw, _ := io.ReadAll(mustOpen(t, filepath.Join(out, "release", name, share, "sbom", "machine.cdx.json")))
	// encoding/json writes a purl's & as \u0026.
	text := strings.ReplaceAll(string(raw), `\u0026`, "&")
	docker, _ := pins(t).Get("docker-ce")
	for _, c := range []string{"pkg:apk/alpine/glib-static@1.0-r0", "pkg:deb/ubuntu/bash@5.2-1", `"name": "qboot.bin"`, `"name": "rootfs.qcow2"`, "0001-k.patch", "mtrr.patch",
		"pkg:deb/docker/docker-ce@5:" + docker.Version + "-1~ubuntu.26.04~resolute?arch=amd64&repository_url=https://download.docker.com/linux/ubuntu", docker.Pin, docker.URL(),
		"pkg:deb/docker/containerd.io@", "pkg:deb/ubuntu/libelf-dev@0.194-4"} {
		if !strings.Contains(text, c) {
			t.Errorf("the machine's SBOM does not name %s", c)
		}
	}
	chromium, _ := pins(t).Get("chromium")
	for _, c := range []string{"pkg:deb/debian/chromium@5:" + chromium.Version + "?arch=amd64&distro=debian-13", chromium.URL(), "pkg:deb/debian/libjpeg62-turbo@", "pkg:deb/spin-stack/kasmvncserver@"} {
		if !strings.Contains(text, c) {
			t.Errorf("the machine's SBOM has no %s", c)
		}
	}
	for _, theirs := range []string{"docker-ce", "chromium", "libjpeg62-turbo", "kasmvncserver"} {
		if strings.Contains(text, "pkg:deb/ubuntu/"+theirs) {
			t.Errorf("the machine's SBOM names %s as Ubuntu's", theirs)
		}
	}
	// systemd's directory holds no patch, as since 262 (#791): the release ships none and the SBOM
	// gives its source no pedigree, while OpenSSH's patch is still in OpenSSH's.
	pedigree := map[string]bool{}
	var walk func([]cdx.Component)
	walk = func(cs []cdx.Component) {
		for _, c := range cs {
			pedigree[c.Name] = c.Pedigree != nil
			if c.Components != nil {
				walk(*c.Components)
			}
		}
	}
	walk(*inner.Components)
	if p, ok := pedigree["systemd-source"]; !ok || p {
		t.Errorf("the SBOM's systemd-source: listed %v, with a pedigree %v", ok, p)
	}
	if !pedigree["openssh-source"] {
		t.Error("the SBOM's openssh-source has no pedigree")
	}
}

// The release's record of what an installation may sign names each object the tarball ships, by
// its upatch name, its path under usr/share/spin-stack and the sha256 of the file shipped there,
// and a build without the objects is not packed.
func TestTheObjectsRecordNamesTheShippedObjects(t *testing.T) {
	root, out := tree(t)
	o := options(t, root, out)
	packed, err := Pack(context.Background(), o)
	if err != nil {
		t.Fatal(err)
	}
	share := Name(o.Version) + "/usr/share/spin-stack/"
	files := contents(t, packed.Tarball)
	var objects []Object
	if err := json.Unmarshal(files[share+ObjectsRecord], &objects); err != nil {
		t.Fatalf("%s: %v", ObjectsRecord, err)
	}
	var names []string
	for _, obj := range objects {
		names = append(names, obj.Name)
		body, ok := files[share+obj.Path]
		if sum := sha256.Sum256(body); !ok || obj.SHA256 != hex.EncodeToString(sum[:]) {
			t.Errorf("%s names %s at %s with sha256 %s, and the tarball has %v there", ObjectsRecord, obj.Name, obj.Path, obj.SHA256, ok)
		}
	}
	if !slices.Equal(names, []string{"af-alg-block", "spin-seal"}) {
		t.Errorf("%s names %v", ObjectsRecord, names)
	}
	if err := os.RemoveAll(filepath.Join(out, build.ShirudoObjects)); err != nil {
		t.Fatal(err)
	}
	if _, err := Pack(context.Background(), o); err == nil || !strings.Contains(err.Error(), "missing every shirudo object") {
		t.Errorf("a build without the objects packed: %v", err)
	}
}

// WriteObjects marks a confidential object as one and names the decoders its own manifests name,
// each at its source beside the object with its digest, so spin's control plane signs the object
// with exactly those. A decoder it cannot find packed, and one packed that no object names, are
// each refused (spin-stack/machine#1265).
func TestTheObjectsRecordMarksConfidentialOnesAndTheirDecoders(t *testing.T) {
	share := t.TempDir()
	objs := filepath.Join(share, build.ShirudoObjects)
	put(t, filepath.Join(objs, "spin-seal.o"), string(elftest.Object()), 0o644)
	put(t, filepath.Join(objs, "kernel-obs.o"), string(elftest.Object("decoders/net.lua", "decoders/exec.lua")), 0o644)
	put(t, filepath.Join(objs, "decoders", "net.lua"), "-- net\n", 0o644)
	put(t, filepath.Join(objs, "decoders", "exec.lua"), "-- exec\n", 0o644)
	if err := WriteObjects(share); err != nil {
		t.Fatal(err)
	}
	var objects []Object
	if err := json.Unmarshal(mustRead(t, filepath.Join(share, ObjectsRecord)), &objects); err != nil {
		t.Fatal(err)
	}
	by := map[string]Object{}
	for _, o := range objects {
		by[o.Name] = o
	}
	if o := by["spin-seal"]; o.Confidential || o.Decoders != nil {
		t.Errorf("spin-seal: confidential=%v decoders=%v, want neither", o.Confidential, o.Decoders)
	}
	ko := by["kernel-obs"]
	if !ko.Confidential {
		t.Errorf("kernel-obs is not marked confidential")
	}
	var got []string
	for _, d := range ko.Decoders {
		got = append(got, d.Source)
		body := mustRead(t, filepath.Join(share, d.Path))
		if sum := sha256.Sum256(body); d.Path != build.ShirudoObjects+"/"+d.Source || d.SHA256 != hex.EncodeToString(sum[:]) {
			t.Errorf("decoder %s at %s with sha256 %s", d.Source, d.Path, d.SHA256)
		}
	}
	if want := []string{"decoders/exec.lua", "decoders/net.lua"}; !slices.Equal(got, want) {
		t.Errorf("kernel-obs names the decoders %v, want %v", got, want)
	}
	t.Run("a decoder the build did not pack beside it", func(t *testing.T) {
		share := t.TempDir()
		put(t, filepath.Join(share, build.ShirudoObjects, "kernel-obs.o"), string(elftest.Object("decoders/exec.lua")), 0o644)
		if err := WriteObjects(share); err == nil || !strings.Contains(err.Error(), "did not pack beside it") {
			t.Errorf("WriteObjects = %v", err)
		}
	})
	t.Run("a decoder no object names", func(t *testing.T) {
		share := t.TempDir()
		put(t, filepath.Join(share, build.ShirudoObjects, "spin-seal.o"), string(elftest.Object()), 0o644)
		put(t, filepath.Join(share, build.ShirudoObjects, "decoders", "stray.lua"), "-- stray\n", 0o644)
		if err := WriteObjects(share); err == nil || !strings.Contains(err.Error(), "no object's manifests name it") {
			t.Errorf("WriteObjects = %v", err)
		}
	})
	t.Run("an object that is not an ELF", func(t *testing.T) {
		share := t.TempDir()
		put(t, filepath.Join(share, build.ShirudoObjects, "kernel-obs.o"), "not an elf", 0o644)
		if err := WriteObjects(share); err == nil || !strings.Contains(err.Error(), "as an ELF") {
			t.Errorf("WriteObjects = %v", err)
		}
	})
}

// The units a workspace's root runs are in the main tarball, so spin publishes them from the
// release and keeps no copies (#905); a build that rendered none is refused.
func TestTheRootUnitsAreInTheMainTarball(t *testing.T) {
	root, out := tree(t)
	o := options(t, root, out)
	packed, err := Pack(context.Background(), o)
	if err != nil {
		t.Fatal(err)
	}
	files := contents(t, packed.Tarball)
	for _, u := range build.ShirudoRootUnits {
		if body, ok := files[Name(o.Version)+"/usr/share/spin-stack/"+build.ShirudoUnits+"/"+u]; !ok || !strings.Contains(string(body), "ExecStart=/run/shirudo/runtime/usr/bin/shirudo") {
			t.Errorf("the main tarball's %s/%s: %q", build.ShirudoUnits, u, body)
		}
	}
	if err := os.RemoveAll(filepath.Join(out, build.ShirudoUnits)); err != nil {
		t.Fatal(err)
	}
	if _, err := Pack(context.Background(), o); err == nil || !strings.Contains(err.Error(), "missing every shirudo unit") {
		t.Errorf("a build without the units packed: %v", err)
	}
}

// contents is every regular file in the tarball at path, by its name.
func contents(t *testing.T, path string) map[string][]byte {
	t.Helper()
	z, err := gzip.NewReader(mustOpen(t, path))
	if err != nil {
		t.Fatal(err)
	}
	r := tar.NewReader(z)
	files := map[string][]byte{}
	for {
		h, err := r.Next()
		if errors.Is(err, io.EOF) {
			return files
		}
		if err != nil {
			t.Fatal(err)
		}
		if h.Typeflag == tar.TypeReg {
			if files[h.Name], err = io.ReadAll(r); err != nil {
				t.Fatal(err)
			}
		}
	}
}

// shirudo's operator half is a tarball of its own beside the main one, which never carries it: it
// unpacks over the main tree, with its links, its sha256 and its SBOM inside and beside it.
func TestTheOperatorHalfIsATarballOfItsOwn(t *testing.T) {
	root, out := tree(t)
	o := options(t, root, out)
	packed, err := Pack(context.Background(), o)
	if err != nil {
		t.Fatal(err)
	}
	// The main tarball carries none of the operator half but its signing subset, by name: shirudo-build
	// and gen-image's files, regular files at the layout shirudo-build looks for, and no clang.
	share := "usr/share/spin-stack/"
	subset := map[string]int64{share + "shirudo/libexec/shirudo-build": 0o755,
		share + "shirudo/libexec/gen-image/shirudo-gen-image": 0o755, share + "shirudo/libexec/gen-image/shirudo-gen-runtime": 0o755,
		share + "shirudo/libexec/gen-image/shirudo-gen-verity": 0o755, share + "shirudo/libexec/gen-image/common.sh": 0o644,
		share + "shirudo/libexec/gen-image/shirudo-runtime-elf":     0o755,
		share + "shirudo/libexec/gen-image/runtime-service.conf.in": 0o644, share + "shirudo/libexec/gen-image/runtime-service-static.conf.in": 0o644,
		share + "shirudo/units/shirudo.service": 0o644, share + "shirudo/units/shirudo-handover.service": 0o644}
	operator := map[string]bool{}
	_ = filepath.WalkDir(filepath.Join(out, build.ShirudoOperator), func(p string, d fs.DirEntry, err error) error {
		if err == nil && !d.IsDir() {
			operator[d.Name()] = true
		}
		return err
	})
	main := listing(t, packed.Tarball)
	for f, mode := range main {
		if _, ok := subset[f]; !ok && (strings.Contains(f, build.ShirudoOperator) || operator[filepath.Base(f)]) {
			t.Errorf("the main tarball carries the operator half's %s", f)
		} else if ok && mode != subset[f] {
			t.Errorf("the main tarball carries %s with mode %o, want %o", f, mode, subset[f])
		}
	}
	for f := range subset {
		if _, ok := main[f]; !ok {
			t.Errorf("the main tarball does not carry %s", f)
		}
	}
	name := Name(o.Version)
	tarball := filepath.Join(out, "release", OperatorTarball(o.Version))
	got := listing(t, tarball)
	for f, mode := range map[string]int64{share + "shirudo-operator/install": 0o755, share + "shirudo-operator/" + build.ShirudoBuild: 0o755,
		share + "shirudo-operator/" + build.ShirudoClang: 0o755, share + "shirudo-operator/debs/dracut-core_110-11ubuntu0.1_amd64.deb": 0o644,
		share + "sbom/shirudo-operator.cdx.json": 0o644} {
		if m, ok := got[f]; !ok || m != mode {
			t.Errorf("%s: in the operator tarball %v, mode %o; want %o", f, ok, m, mode)
		}
	}
	if len(got) != 6 {
		t.Errorf("the operator tarball holds %d files, want 6: %v", len(got), got)
	}
	if l := link(t, tarball, name+"/"+share+"shirudo-operator/libexec/shirudo/llvm/bin/llvm-strip"); l != "llvm-objcopy" {
		t.Errorf("llvm-strip in the operator tarball links to %q", l)
	}
	sum, _ := build.FileSHA256(tarball)
	if b, _ := os.ReadFile(tarball + ".sha256"); string(b) != sum+"  "+OperatorTarball(o.Version)+"\n" {
		t.Errorf("the operator tarball's sha256 file says %q", b)
	}
	b, err := sbom.Read(filepath.Join(out, "release", name+".shirudo-operator.cdx.json"))
	if err != nil || sbom.Check(b) != nil {
		t.Fatalf("the operator tarball's SBOM: %v", err)
	}
	if b.Metadata.Component.Name != OperatorTarball(o.Version) || len(*b.Metadata.Component.Hashes) == 0 {
		t.Errorf("the operator tarball's SBOM describes %+v", b.Metadata.Component)
	}
	raw, _ := io.ReadAll(mustOpen(t, filepath.Join(out, "release", name+".shirudo-operator.cdx.json")))
	llvm, _ := pins(t).Get("llvm")
	for _, c := range []string{"pkg:deb/ubuntu/dracut-core@110-11ubuntu0.1", "pkg:deb/ubuntu/libelf-dev@0.194-4",
		`"name": "shirudo-build"`, `"name": "clang"`, llvm.Pin} {
		if !strings.Contains(string(raw), c) {
			t.Errorf("the operator tarball's SBOM does not name %s", c)
		}
	}
	link := filepath.Join(out, build.ShirudoSigning, "gen-image", "link.sh")
	if err := os.Symlink("common.sh", link); err != nil {
		t.Fatal(err)
	}
	if _, err := Pack(context.Background(), o); err == nil || !strings.Contains(err.Error(), "link.sh is not a regular file") {
		t.Errorf("a gen-image with a link packed: %v", err)
	}
	if err := os.Remove(link); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(filepath.Join(out, build.ShirudoOperator, "install")); err != nil {
		t.Fatal(err)
	}
	if _, err := Pack(context.Background(), o); err == nil || !strings.Contains(err.Error(), "operator half") {
		t.Errorf("a build without the operator half packed: %v", err)
	}
	if err := os.RemoveAll(filepath.Join(out, build.ShirudoSigning)); err != nil {
		t.Fatal(err)
	}
	if _, err := Pack(context.Background(), o); err == nil || !strings.Contains(err.Error(), "missing shirudo's signing subset") {
		t.Errorf("a build without the signing subset packed: %v", err)
	}
}

// link is where the symlink at name in the tarball points, or "" when it has none.
func link(t *testing.T, path, name string) string {
	t.Helper()
	z, err := gzip.NewReader(mustOpen(t, path))
	if err != nil {
		t.Fatal(err)
	}
	r := tar.NewReader(z)
	for {
		h, err := r.Next()
		if err != nil {
			return ""
		}
		if h.Name == name && h.Typeflag == tar.TypeSymlink {
			return h.Linkname
		}
	}
}

func maps(a, b map[string]string) bool {
	if len(a) != len(b) {
		return false
	}
	for k, v := range a {
		if b[k] != v {
			return false
		}
	}
	return true
}

func mustOpen(t *testing.T, path string) io.Reader {
	t.Helper()
	f, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = f.Close() })
	return f
}

func TestAReleaseMissingAnythingIsRefused(t *testing.T) {
	for _, tc := range []struct {
		name, remove, want string
	}{
		{"the licence", "root:LICENSE", "the licence"},
		{"qemu-img", "out:bin/qemu-img", "the qemu-img binary"},
		{"swtpm", "out:bin/swtpm", "the swtpm binary"},
		{"passt", "out:bin/passt", "the passt binary"},
		{"shirudo", "out:guest/shirudo", "the shirudo binary"},
		{"shirudo's runtime entry", "out:guest/shirudo-runtime", "shirudo's runtime entry"},
		{"shirudo's licences", "out:shirudo-licenses.txt", "shirudo's licence texts"},
		{"what shirudo links", "out:sbom/shirudo.dpkg", "sbom/shirudo.dpkg"},
		{"an option ROM", "out:qemu/linuxboot_dma.bin", "firmware linuxboot_dma.bin"},
		{"the kernel the machine boots", "out:kernel/vmlinux", "the guest kernel"},
		{"the option ROM it enters the kernel with", "out:qemu/pvh.bin", "firmware pvh.bin"},
		{"qboot's patches", "root:qemu/qboot", "qboot's patch"},
		{"swtpm's patches", "root:qemu/swtpm", "swtpm's patch"},
		{"the kernel's patches", "out:kernel/patches", "kernel patch"},
		{"OpenSSH's patches", "root:image/openssh", "OpenSSH patch"},
		{"systemd's directory", "root:image/systemd", "systemd patch"},
		{"the base image", "out:image/rootfs.qcow2", "the base image"},
		{"an apk database", "out:sbom/qemu.apk", "qemu.apk"},
		{"the package list", "out:packages.txt", "package list"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root, out := tree(t)
			where, glob, _ := strings.Cut(tc.remove, ":")
			dir := root
			if where == "out" {
				dir = out
			}
			found, _ := filepath.Glob(filepath.Join(dir, glob))
			for _, f := range found {
				_ = os.RemoveAll(f)
			}
			_, err := Pack(context.Background(), options(t, root, out))
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Errorf("Pack = %v, want it to name %s", err, tc.want)
			}
		})
	}
	// A Docker package the image did not record, or recorded at a version versions.yaml does not
	// pin, is an image that did not install what the release would say it did.
	for name, edit := range map[string]func(string) string{
		"without docker-ce": func(list string) string {
			return regexp.MustCompile(`(?m)^docker-ce .*\n`).ReplaceAllString(list, "")
		},
		"another docker-ce": func(list string) string {
			return regexp.MustCompile(`(?m)^docker-ce .*`).ReplaceAllString(list, "docker-ce 5:1.0.0-1~ubuntu.26.04~resolute amd64")
		},
		"a docker-ce whose version only starts with the pin's": func(list string) string {
			return regexp.MustCompile(`(?m)^docker-ce 5:([^-]*)-`).ReplaceAllString(list, "docker-ce 5:${1}1-")
		},
	} {
		root, out := tree(t)
		put(t, filepath.Join(out, "packages.txt"), edit(read(t, filepath.Join(out, "packages.txt"))), 0o644)
		if _, err := Pack(context.Background(), options(t, root, out)); err == nil || !strings.Contains(err.Error(), "docker-ce") {
			t.Errorf("an image %s: Pack = %v", name, err)
		}
	}
	// A .deb pinned from a repository the SBOM has no vendor for would be named as Ubuntu's again.
	root, out := tree(t)
	o := options(t, root, out)
	for i, e := range o.Pins.Entries {
		if e.Name == "docker-ce" {
			o.Pins.Entries[i].Source = strings.Replace(e.Source, "download.docker.com", "example.org", 1)
		}
	}
	if _, err := Pack(context.Background(), o); err == nil || !strings.Contains(err.Error(), "example.org") {
		t.Errorf("a .deb from an unknown repository: Pack = %v", err)
	}
	root, out = tree(t)
	o = options(t, root, out)
	o.Pins = &versions.Versions{}
	if _, err := Pack(context.Background(), o); err == nil {
		t.Error("a release with no pins packed")
	}
}

func TestAManifestReadsBackAsWritten(t *testing.T) {
	m := map[string]string{}
	for i, k := range ManifestKeys {
		m[k] = strings.Repeat("x", i)
	}
	text := FormatEnv(m)
	if !strings.HasPrefix(text, "version=\nsource_commit=x\n") || strings.Count(text, "\n") != len(ManifestKeys) {
		t.Errorf("FormatEnv wrote %q", text)
	}
	if got := ParseEnv(text + "version=second\nno equals sign\n"); !maps(got, m) {
		t.Errorf("ParseEnv read back %v, want %v: the first of a key wins and a line without = is no key", got, m)
	}
}

func TestSourcesNameEachPartsSourceByItsPin(t *testing.T) {
	v := pins(t)
	text, err := Sources("v20261119.07", v)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(text, "spin-machine v20261119.07\n") {
		t.Errorf("SOURCES begins %q", text[:40])
	}
	for _, name := range []string{"qemu", "kernel", "e2fsprogs", "systemd-source", "openssh-source", "openssl", "curl", "tpm2-tss", "kasmvnc", "kasmvnc-source", "kasmvnc-novnc"} {
		e, _ := v.Get(name)
		if !strings.Contains(text, e.URL()) || !strings.Contains(text, e.Pin) || !strings.Contains(text, e.Version) {
			t.Errorf("SOURCES does not name %s's %s, %s and %s", name, e.Version, e.URL(), e.Pin)
		}
	}
	q, _ := v.Get("qboot")
	if !strings.Contains(text, "qboot "+q.Pin) || !strings.Contains(text, "writes for it is "+q.Archive) {
		t.Error("SOURCES does not name qboot's commit and archive")
	}
	if !strings.Contains(text, "\nspin-machine v20261119.07\n  binary:   usr/share/spin-stack/bin/spin-machine") {
		t.Error("SOURCES does not name spin-machine at the release's version")
	}
	if sh, _ := v.Get("shirudo"); !strings.Contains(text, sh.Source+", commit "+sh.Pin) {
		t.Errorf("SOURCES does not name shirudo's commit %s of %s", sh.Pin, sh.Source)
	}
	if !strings.Contains(text, "\nshirudo "+func() string { e, _ := v.Get("shirudo"); return e.Pin }()+"\n  binary:   usr/share/spin-stack/guest/shirudo") {
		t.Error("SOURCES does not name shirudo's binary at its commit")
	}
	for _, name := range []string{"ubuntu-snapshot", "llvm"} {
		e, _ := v.Get(name)
		if !strings.Contains(text, e.Version) {
			t.Errorf("SOURCES does not name the %s shirudo was built with, %s", name, e.Version)
		}
	}
	for _, dsc := range []string{
		"/archive/debian-security/20261225T000000Z/pool/updates/main/c/chromium/chromium_156.0.8078.159-1~deb13u1.dsc\n",
		"/pool/main/libj/libjpeg-turbo/libjpeg-turbo_2.1.5-4.dsc\n",
	} {
		if !strings.Contains(text, dsc) {
			t.Errorf("SOURCES does not name Debian's %s", dsc)
		}
	}
	if strings.Contains(text, "%!") {
		t.Error("SOURCES has a verb with no value")
	}
	for _, missing := range []string{"qemu", "kernel", "e2fsprogs", "qboot", "systemd-source", "openssh-source", "swtpm", "libtpms", "json-glib", "passt", "shirudo", "openssl", "curl", "tpm2-tss", "ubuntu-snapshot", "llvm", "kasmvnc", "kasmvnc-source", "kasmvnc-novnc", "chromium", "libjpeg62-turbo"} {
		w := *v
		w.Entries = slices.DeleteFunc(slices.Clone(v.Entries), func(e versions.Entry) bool { return e.Name == missing })
		if _, err := Sources("v", &w); err == nil {
			t.Errorf("SOURCES with no %s pin", missing)
		}
	}
}

func TestAVersionIsGivenOrTheNextOfToday(t *testing.T) {
	day := time.Date(2026, 11, 19, 23, 0, 0, 0, time.FixedZone("x", -5*3600))
	for _, tc := range []struct {
		given     string
		tags      []string
		want, why string
	}{
		{"", nil, "v20261120.01", "generated for today (0 already taken)"},
		{"", []string{"v20261120.01", "v20261119.01", "v20261120.02"}, "v20261120.03", "generated for today (2 already taken)"},
		{"v20261001.04", []string{"v20261120.01"}, "v20261001.04", "given by the caller"},
	} {
		got, why, err := Version(tc.given, tc.tags, day)
		if err != nil || got != tc.want || why != tc.why {
			t.Errorf("Version(%q, %v) = %q, %q, %v; want %q, %q", tc.given, tc.tags, got, why, err, tc.want, tc.why)
		}
	}
	for _, bad := range []string{"20261119.01", "v20261119.1", "v2026111.01", "v20261119.01; rm -rf /"} {
		if _, _, err := Version(bad, nil, day); err == nil {
			t.Errorf("%q was taken as a version", bad)
		}
	}
}

// The traceable kernel's names are what the lab of a later commit asks an earlier release for, and
// say lab-only to whoever reads the release's files: the vmlinux a release publishes from #697 on,
// and the bzImage the releases before it did.
func TestTheTraceableKernelIsPublishedUnderAName(t *testing.T) {
	if got, want := TraceableVmlinux("v20261123.08"), "spin-machine-v20261123.08-linux-x86_64.lab-only-traceable.vmlinux"; got != want {
		t.Errorf("TraceableVmlinux = %q, want %q", got, want)
	}
	if got, want := TraceableBzImage("v20261123.01"), "spin-machine-v20261123.01-linux-x86_64.lab-only-traceable.bzImage"; got != want {
		t.Errorf("TraceableBzImage = %q, want %q", got, want)
	}
}

// The operator half's SBOM refuses what it cannot name: a package list the build did not leave, a
// binary that is not there, and a pin it reads from versions.yaml that is not there.
func TestTheOperatorHalfsSBOMRefusesWhatItCannotName(t *testing.T) {
	without := func(t *testing.T, name string) *versions.Versions {
		t.Helper()
		v := pins(t)
		v.Entries = slices.DeleteFunc(v.Entries, func(e versions.Entry) bool { return e.Name == name })
		return v
	}
	for what, c := range map[string]struct {
		remove string
		pins   *versions.Versions
		want   string
	}{
		"no package list":  {remove: build.ShirudoOperatorPackages, want: "missing " + build.ShirudoOperatorPackages},
		"no linked list":   {remove: build.ShirudoPackages, want: "missing " + build.ShirudoPackages},
		"no shirudo-build": {remove: filepath.Join(build.ShirudoOperator, build.ShirudoBuild), want: "shirudo-build"},
		"no clang":         {remove: filepath.Join(build.ShirudoOperator, build.ShirudoClang), want: "clang"},
		"no shirudo pin":   {pins: without(t, "shirudo"), want: "shirudo"},
		"no llvm pin":      {pins: without(t, "llvm"), want: "llvm"},
	} {
		root, out := tree(t)
		o := options(t, root, out)
		if c.pins != nil {
			o.Pins = c.pins
		}
		if c.remove != "" {
			if err := os.Remove(filepath.Join(out, c.remove)); err != nil {
				t.Fatal(err)
			}
		}
		if _, err := OperatorBOM(o); err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: %v, want %q", what, err, c.want)
		}
	}
}

// A packed release is a machine as machine.OpenRelease reads one: the reader spin and the CLI open
// every release with is the description of the tree, and pack is its writer (#1012). Each part a
// consumer asks the Release for is where the tarball put it, and the manifest's sums are of the
// files the Release names.
func TestAPackedReleaseIsWhatOpenReleaseReads(t *testing.T) {
	root, out := tree(t)
	o := options(t, root, out)
	if _, err := Pack(context.Background(), o); err != nil {
		t.Fatal(err)
	}
	share := filepath.Join(out, "release", Name(o.Version), "usr/share/spin-stack")
	r, err := machine.OpenRelease(share)
	if err != nil {
		t.Fatalf("the packed tree does not open: %v", err)
	}
	if r.Version() != o.Version {
		t.Errorf("the packed tree says it is %q, not %q", r.Version(), o.Version)
	}
	kvm, err := r.Spec("")
	if err != nil {
		t.Fatal(err)
	}
	tcg, err := r.Spec("tcg")
	if err != nil {
		t.Fatalf("the packed tree has no TCG QEMU: %v", err)
	}
	rootfs, err := r.Rootfs()
	if err != nil {
		t.Fatal(err)
	}
	swtpm, err := r.SWTPM()
	if err != nil {
		t.Fatal(err)
	}
	passt, err := r.Passt()
	if err != nil {
		t.Fatal(err)
	}
	for got, want := range map[string]string{
		kvm.QEMU: "bin/qemu-system-x86_64", tcg.QEMU: "bin/qemu-system-x86_64-tcg", r.QEMUImg(): "bin/qemu-img",
		kvm.Kernel: "kernel/vmlinux", filepath.Join(kvm.Firmware, machine.DefaultBIOS): "qemu/qboot.bin",
		rootfs: "image/rootfs.qcow2", swtpm: "bin/swtpm", passt: "bin/passt",
	} {
		if src := filepath.Join(out, want); string(mustRead(t, got)) != string(mustRead(t, src)) {
			t.Errorf("the Release names %s, which is not the build's %s", got, want)
		}
	}
	m := ParseEnv(string(mustRead(t, filepath.Join(share, "machine.env"))))
	for k, f := range map[string]string{"qemu_sha256": kvm.QEMU, "kernel_sha256": kvm.Kernel,
		"bios_sha256": filepath.Join(kvm.Firmware, machine.DefaultBIOS), "image_sha256": rootfs} {
		if sum, _ := build.FileSHA256(f); m[k] != sum {
			t.Errorf("machine.env %s=%q, not the sum of %s", k, m[k], f)
		}
	}
}

// Each part built with this repository's patches (patched.Parts) carries them in its source's
// pedigree, so the SBOM does not say upstream's source is what was compiled: swtpm's among them,
// which qemu/Dockerfile applies before it builds the swtpm the release ships (#1059). The
// kernel's are the build's, from _output.
func TestEachPatchedSourceCarriesItsPatches(t *testing.T) {
	root, out := tree(t)
	o := options(t, root, out)
	if _, err := Pack(context.Background(), o); err != nil {
		t.Fatal(err)
	}
	inner, err := sbom.Read(filepath.Join(out, "release", Name(o.Version), "usr/share/spin-stack/sbom/machine.cdx.json"))
	if err != nil {
		t.Fatal(err)
	}
	patches := map[string][]string{}
	var walk func([]cdx.Component)
	walk = func(cs []cdx.Component) {
		for _, c := range cs {
			if c.Pedigree != nil && c.Pedigree.Patches != nil {
				for _, p := range *c.Pedigree.Patches {
					patches[c.Name] = append(patches[c.Name], p.Diff.URL)
				}
			}
			if c.Components != nil {
				walk(*c.Components)
			}
		}
	}
	walk(*inner.Components)
	for _, p := range patched.Parts {
		dir := root
		if p.Name == "kernel" {
			dir = out
		}
		found, _ := filepath.Glob(filepath.Join(dir, p.Patches))
		var want []string
		for _, f := range found {
			want = append(want, filepath.Base(f))
		}
		slices.Sort(want)
		if got := patches[p.Pin]; !slices.Equal(got, want) {
			t.Errorf("the SBOM's %s carries the patches %v, want %v", p.Pin, got, want)
		}
	}
}
