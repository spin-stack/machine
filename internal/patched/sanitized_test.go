// SPDX-License-Identifier: Apache-2.0

package patched

import (
	"archive/tar"
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/spin-stack/go-tools/versions"
)

// The sanitized QEMU is the release's configuration, read from qemu/Dockerfile, less only what the
// sanitizers cannot take, and every flag it leaves out is one the release still sets: a reason
// for a flag gone from the release is a reason nobody reads.
func TestTheSanitizedBuildIsTheReleasesConfigurationLessWhatTheSanitizersCannotTake(t *testing.T) {
	dockerfile, err := os.ReadFile(filepath.Join("..", "..", "qemu", "Dockerfile"))
	if err != nil {
		t.Fatal(err)
	}
	release, err := releaseFlags(dockerfile)
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range []string{"--with-devices-x86_64=spin", "--enable-kvm", "--without-default-devices"} {
		if !slices.Contains(release, f) {
			t.Errorf("the release's flags read from qemu/Dockerfile lack %s: %q", f, release)
		}
	}
	for f := range notSanitized {
		if !slices.Contains(release, f) {
			t.Errorf("notSanitized names %s, which the release no longer sets", f)
		}
	}
	got := sanitizedFlags(release)
	for _, f := range got {
		if _, out := notSanitized[f]; out {
			t.Errorf("the sanitized build keeps %s", f)
		}
	}
	for _, f := range []string{"--enable-asan", "--enable-ubsan", "--disable-tcg", "--enable-debug-info", "--with-devices-x86_64=spin"} {
		if !slices.Contains(got, f) {
			t.Errorf("the sanitized build lacks %s: %q", f, got)
		}
	}
	if one, err := releaseFlags([]byte("\nENV QEMU_FLAGS=\"--static\"\n")); err != nil || !slices.Equal(one, []string{"--static"}) {
		t.Errorf("one flag read as %q, %v", one, err)
	}
	for _, bad := range []string{"FROM x\n", "ENV QEMU_FLAGS=\"--static \\\n", "ENV QEMU_FLAGS=\" \\\n \"\n"} {
		if _, err := releaseFlags([]byte("\n" + bad)); err == nil {
			t.Errorf("read flags out of %q", bad)
		}
	}
}

// A binary without the sanitizers' runtimes is refused: this test's own, which Go links with
// neither.
func TestABinaryWithoutTheSanitizersIsRefused(t *testing.T) {
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	if err := sanitizedBinary(self); err == nil {
		t.Error("a Go binary passed as sanitized")
	}
	if err := sanitizedBinary(filepath.Join(t.TempDir(), "none")); err == nil {
		t.Error("a missing binary passed as sanitized")
	}
}

// Each report is named by the innermost frame in a file a patch touches, on a line it added or
// not, or upstream when no frame is in one; every log a process started counts, reports or not.
func TestAReportIsNamedByThePatchItStopsIn(t *testing.T) {
	root, dir := t.TempDir(), t.TempDir()
	put(t, filepath.Join(root, "patches/0001-a.patch"), "--- a/hw/a.c\n+++ b/hw/a.c\n")
	put(t, filepath.Join(root, "patches/0002-b.patch"), "--- a/hw/b.c\n+++ b/hw/b.c\n--- a/hw/a.c\n+++ b/hw/a.c\n")
	put(t, filepath.Join(dir, "upstream/hw/a.c"), "1\n2\n3\n5\n")
	put(t, filepath.Join(dir, "src/hw/a.c"), "1\n2\n3\n4\n5\n")
	put(t, filepath.Join(dir, "upstream/hw/b.c"), "1\n2\n")
	put(t, filepath.Join(dir, "src/hw/b.c"), "1\n2\n")
	src := filepath.Join(dir, "src")
	logs := filepath.Join(dir, "sanitizer")
	put(t, filepath.Join(logs, "sanitizer.100"), `==100==AddressSanitizer Init done
==100==ERROR: AddressSanitizer: heap-buffer-overflow on address 0x602000000011 at pc 0x1 bp 0x2 sp 0x3
READ of size 1 at 0x602000000011 thread T0
    #0 0x7f0000000001 in __interceptor_memcpy (/lib/x86_64-linux-gnu/libasan.so.8+0x1)
    #1 0x5600000000a1 in copy ../hw/b.c:2:7
    #2 0x5600000000a2 in caller ../hw/a.c:4:3
    #3 0x5600000000a3 in main `+src+`/system/main.c:50
`)
	put(t, filepath.Join(logs, "sanitizer.200"), `==200==AddressSanitizer Init done
`+src+`/build/../util/c.c:10:5: runtime error: shift exponent 64 is too large for 64-bit type 'long unsigned int'
    #0 0x5600000000b1 in shift ../util/c.c:10:5
    #1 0x5600000000b2 in run /usr/src/glibc/start.c:3
`)
	put(t, filepath.Join(logs, "sanitizer.300"), "==300==AddressSanitizer Init done\n")
	put(t, filepath.Join(logs, "sanitizer.500"), src+"/build/../hw/a.c:3:1: runtime error: load of misaligned address\n")
	put(t, filepath.Join(logs, "sanitizer.400"), "==400==ERROR: AddressSanitizer: SEGV on unknown address\n    #0 0x1 in f ../hw/a.c:2:1\n")

	reports, ran, err := Reports(context.Background(), root, Part{Name: "qemu", Patches: "patches/*.patch"}, dir, logs)
	if err != nil {
		t.Fatal(err)
	}
	if ran != 5 {
		t.Errorf("%d processes ran, want 5", ran)
	}
	var got []string
	for _, r := range reports {
		got = append(got, r.String())
	}
	want := []string{
		"AddressSanitizer: heap-buffer-overflow at hw/b.c:2: 0002-b.patch, hw/b.c:2 in a file it touches (sanitizer.100)",
		"runtime error: shift exponent 64 is too large for 64-bit type 'long unsigned int' at util/c.c:10: upstream (sanitizer.200)",
		"AddressSanitizer: SEGV at hw/a.c:2: 0001-a.patch 0002-b.patch, hw/a.c:2 in a file it touches (sanitizer.400)",
		"runtime error: load of misaligned address at hw/a.c:3: 0001-a.patch 0002-b.patch, hw/a.c:3 in a file it touches (sanitizer.500)",
	}
	if !slices.Equal(got, want) {
		t.Errorf("reports:\n%s\nwant:\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
	if upstream := reports[1].Frames; !slices.Equal(upstream, []Frame{{"util/c.c", 10}}) {
		t.Errorf("the second report's frames are %v, want util/c.c:10 alone: glibc's is outside the tree", upstream)
	}
	if added := reports[0].Frames; len(added) != 3 || added[1] != (Frame{"hw/a.c", 4}) {
		t.Errorf("the first report's frames are %v, want hw/b.c:2, hw/a.c:4 and system/main.c:50", added)
	}
	if at := (attribution{by: map[string][]string{"hw/a.c": {"0001-a.patch"}}, added: map[string]map[int]bool{"hw/a.c": {4: true}}}).patch(reports[0].Frames[1:]); at != "0001-a.patch, hw/a.c:4 on a line it added" {
		t.Errorf("a frame on an added line is named %q", at)
	}
}

// built compiles a program of one shift, with flags, into a file of its own, or skips without a
// compiler that can: what fake ninja hands back as the binary it made.
func built(t *testing.T, flags ...string) string {
	t.Helper()
	dir := t.TempDir()
	put(t, filepath.Join(dir, "a.c"), "int main(int argc, char **argv) { (void)argv; return 1 << argc; }\n")
	out := filepath.Join(dir, "a.out")
	if b, err := exec.Command("cc", append(flags, "-o", out, filepath.Join(dir, "a.c"))...).CombinedOutput(); err != nil {
		t.Skipf("no cc that builds %v here: %v\n%s", flags, err, b)
	}
	return out
}

// fakeBuild is a tree whose configure records its arguments and a ninja that records its own
// and leaves binary as the target it is asked for, in the build directory -C names.
func fakeBuild(t *testing.T, binary string) (dir, calls string) {
	t.Helper()
	bin, dir := t.TempDir(), t.TempDir()
	calls = filepath.Join(bin, "calls")
	put(t, filepath.Join(bin, "ninja"), "#!/bin/sh\necho ninja \"$@\" >> "+calls+"\ncp "+binary+" \"$2/$3\"\n")
	put(t, filepath.Join(dir, "src/configure"), "#!/bin/sh\necho configure \"$@\" >> "+calls+"\n")
	for _, f := range []string{filepath.Join(bin, "ninja"), filepath.Join(dir, "src/configure")} {
		if err := os.Chmod(f, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	put(t, filepath.Join(dir, "src/configs/devices/x86_64-softmmu/default.mak"), "")
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	return dir, calls
}

// The sanitized QEMU is configured with the release's flags and its devices, laid out as a lab
// tree takes a QEMU, beside the release's firmware, swtpm and passt; and refused when what came
// out has no sanitizer, or when there is no firmware or swtpm to lay beside it (#862).
func TestTheSanitizedQEMUIsLaidOutBesideTheReleasesFirmware(t *testing.T) {
	root := t.TempDir()
	put(t, filepath.Join(root, "qemu/Dockerfile"), "FROM x\nENV QEMU_FLAGS=\"\\\n    --static \\\n    --with-devices-x86_64=spin\"\n")
	put(t, filepath.Join(root, "qemu/devices.mak"), "CONFIG_VIRTIO_SCSI=y\n")
	qemu := t.TempDir()
	put(t, filepath.Join(qemu, "qemu/qboot.bin"), "qboot")
	put(t, filepath.Join(qemu, "bin/swtpm"), "swtpm")
	put(t, filepath.Join(qemu, "bin/passt"), "passt")

	dir, calls := fakeBuild(t, built(t, "-fsanitize=address,undefined"))
	laid, err := Sanitized(context.Background(), root, dir, qemu, io.Discard)
	if err != nil {
		t.Fatal(err)
	}
	if got := read(t, calls); !strings.Contains(got, "configure --with-devices-x86_64=spin --disable-tcg --enable-asan --enable-ubsan --enable-debug-info\n") ||
		!strings.Contains(got, "ninja -C "+filepath.Join(dir, "build-sanitized")+" qemu-system-x86_64\n") {
		t.Errorf("calls:\n%s", got)
	}
	if got := read(t, filepath.Join(dir, "src/configs/devices/x86_64-softmmu/spin.mak")); got != "CONFIG_VIRTIO_SCSI=y\n" {
		t.Errorf("the tree's devices are %q, want the release's", got)
	}
	if err := sanitizedBinary(filepath.Join(laid, "bin/qemu-system-x86_64")); err != nil {
		t.Errorf("the laid out binary: %v", err)
	}
	if got := read(t, filepath.Join(laid, "qemu/qboot.bin")); got != "qboot" {
		t.Errorf("the firmware beside it is %q", got)
	}
	for _, name := range []string{"swtpm", "passt"} {
		if got := read(t, filepath.Join(laid, "bin", name)); got != name {
			t.Errorf("the %s beside it is %q", name, got)
		}
	}

	// A QEMU tree from before #751 has no passt, and the sanitized QEMU none either.
	if err := os.Remove(filepath.Join(qemu, "bin/passt")); err != nil {
		t.Fatal(err)
	}
	dir, _ = fakeBuild(t, built(t, "-fsanitize=address,undefined"))
	if laid, err := Sanitized(context.Background(), root, dir, qemu, io.Discard); err != nil {
		t.Errorf("a QEMU tree without passt: %v", err)
	} else if _, err := os.Stat(filepath.Join(laid, "bin/passt")); err == nil {
		t.Error("a passt beside the sanitized QEMU that its QEMU tree did not have")
	}

	dir, _ = fakeBuild(t, built(t))
	if _, err := Sanitized(context.Background(), root, dir, qemu, io.Discard); err == nil || !strings.Contains(err.Error(), "__asan_init") {
		t.Errorf("a QEMU built without the sanitizers: %v", err)
	}
	if _, err := Sanitized(context.Background(), root, dir, t.TempDir(), io.Discard); err == nil || !strings.Contains(err.Error(), "no release firmware") {
		t.Errorf("no firmware: %v", err)
	}
	noTPM := t.TempDir()
	put(t, filepath.Join(noTPM, "qemu/qboot.bin"), "qboot")
	if _, err := Sanitized(context.Background(), root, dir, noTPM, io.Discard); err == nil || !strings.Contains(err.Error(), "no swtpm") {
		t.Errorf("no swtpm: %v", err)
	}
}

// A member is a file of an LLVM release, its name under the release's top directory.
type member struct {
	tar.Header
	body string
}

// llvmLayout is a release laid out as LLVM's are, each tool saying it is says: clang a link to
// clang-23 and clang++ one to clang, llvm-symbolizer, clang's headers, and clang-format and lld,
// which the fuzzer does not use.
func llvmLayout(says string) []member {
	tool := "#!/bin/sh\necho " + says + "\n"
	return []member{
		{Header: tar.Header{Name: "bin/", Typeflag: tar.TypeDir, Mode: 0o755}},
		{Header: tar.Header{Name: "bin/clang-23", Typeflag: tar.TypeReg, Mode: 0o755}, body: tool},
		{Header: tar.Header{Name: "bin/clang", Typeflag: tar.TypeSymlink, Linkname: "clang-23"}},
		{Header: tar.Header{Name: "bin/clang++", Typeflag: tar.TypeSymlink, Linkname: "clang"}},
		{Header: tar.Header{Name: "bin/clang-format", Typeflag: tar.TypeReg, Mode: 0o755}, body: tool},
		{Header: tar.Header{Name: "bin/lld", Typeflag: tar.TypeReg, Mode: 0o755}, body: tool},
		{Header: tar.Header{Name: "bin/llvm-symbolizer", Typeflag: tar.TypeReg, Mode: 0o755}, body: tool},
		{Header: tar.Header{Name: "lib/clang/23/include/", Typeflag: tar.TypeDir, Mode: 0o755}},
		{Header: tar.Header{Name: "lib/clang/23/include/stddef.h", Typeflag: tar.TypeReg, Mode: 0o644}, body: "/* stddef */\n"},
	}
}

// llvmRelease is an LLVM release tarball of version in dir/download, where the fuzzer fetches
// one, holding members, and the entry that pins it.
func llvmRelease(t *testing.T, dir, version string, members []member) versions.Entry {
	t.Helper()
	var archive bytes.Buffer
	tw := tar.NewWriter(&archive)
	for _, m := range members {
		h := m.Header
		h.Name = "LLVM-" + version + "-Linux-X64/" + h.Name
		h.Size = int64(len(m.body))
		if err := tw.WriteHeader(&h); err != nil {
			t.Fatal(err)
		}
		if _, err := tw.Write([]byte(m.body)); err != nil {
			t.Fatal(err)
		}
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	tarball := filepath.Join(dir, "download", "LLVM-"+version+"-Linux-X64.tar.zst")
	if err := os.MkdirAll(filepath.Dir(tarball), 0o755); err != nil {
		t.Fatal(err)
	}
	zstd := exec.Command("zstd", "-q", "-f", "-o", tarball)
	zstd.Stdin = &archive
	if out, err := zstd.CombinedOutput(); err != nil {
		t.Skipf("no zstd here: %v\n%s", err, out)
	}
	return pinned(t, version, tarball)
}

// pinned is the llvm entry of version pinned to file.
func pinned(t *testing.T, version, file string) versions.Entry {
	t.Helper()
	return versions.Entry{Name: "llvm", Kind: versions.Download, Source: "https://llvm.invalid/LLVM-{version}-Linux-X64.tar.zst",
		Version: version, Pin: sum(t, file)}
}

// The fuzzer is QEMU's libFuzzer target, built under both sanitizers with the clang of the LLVM
// release versions.yaml pins, by its path, and named with that release's llvm-symbolizer. Only
// what that build runs is unpacked, over nothing an earlier unpacking left.
func TestTheFuzzerIsQEMUsLibFuzzerTargetUnderBothSanitizers(t *testing.T) {
	dir, calls := fakeBuild(t, built(t, "-fsanitize=address,undefined"))
	llvm := llvmRelease(t, dir, "23.1.6", llvmLayout("23.1.6"))
	tools := filepath.Join(dir, "llvm-23.1.6", "bin")
	put(t, filepath.Join(tools, "stale"), "an earlier unpacking's\n")
	bin, symbolizer, err := Fuzzer(context.Background(), dir, llvm, io.Discard)
	if err != nil {
		t.Fatal(err)
	}
	if want := filepath.Join(dir, "build-fuzz", "qemu-fuzz-x86_64"); bin != want {
		t.Errorf("the fuzzer is %s, want %s", bin, want)
	}
	if got := read(t, calls); !strings.Contains(got, "configure --cc="+tools+"/clang --cxx="+tools+"/clang++ --enable-fuzzing --enable-asan --enable-ubsan") {
		t.Errorf("calls:\n%s", got)
	}
	if want := filepath.Join(tools, "llvm-symbolizer"); symbolizer != want || read(t, symbolizer) == "" {
		t.Errorf("the symbolizer is %s, want %s, unpacked", symbolizer, want)
	}
	if got, err := os.Readlink(filepath.Join(tools, "clang++")); err != nil || got != "clang" {
		t.Errorf("clang++ is %q, %v, want the release's link to clang", got, err)
	}
	if got := read(t, filepath.Join(dir, "llvm-23.1.6", "lib/clang/23/include/stddef.h")); got != "/* stddef */\n" {
		t.Errorf("clang's headers hold %q", got)
	}
	for _, gone := range []string{"stale", "clang-format", "lld"} {
		if _, err := os.Lstat(filepath.Join(tools, gone)); err == nil {
			t.Errorf("%s is beside the tools the fuzzer runs", gone)
		}
	}
}

func TestTheLLVMExtractorRequiresANewDirectory(t *testing.T) {
	root := t.TempDir()
	if err := untarTools(strings.NewReader(""), root); !errors.Is(err, os.ErrExist) {
		t.Fatalf("extracting into an existing directory: %v, want %v", err, os.ErrExist)
	}
}

// A release whose clang says another version than the pin's builds no fuzzer.
func TestTheFuzzerRefusesAClangOfAnotherVersion(t *testing.T) {
	dir, calls := fakeBuild(t, built(t, "-fsanitize=address,undefined"))
	llvm := llvmRelease(t, dir, "23.1.6", llvmLayout("21.1.8"))
	if _, _, err := Fuzzer(context.Background(), dir, llvm, io.Discard); err == nil || !strings.Contains(err.Error(), "clang is 21.1.8, not versions.yaml's llvm 23.1.6") {
		t.Errorf("a clang 21.1.8: %v", err)
	}
	if _, err := os.Stat(calls); err == nil {
		t.Errorf("configured with it: %s", read(t, calls))
	}
}

// A release with a member the unpacking does not know, or one outside the release's directory,
// or one that is not zstd at all, is refused, and refused promptly however much follows.
func TestTheFuzzerRefusesAReleaseItCannotUnpack(t *testing.T) {
	big := member{Header: tar.Header{Name: "lib/clang/23/lib/big.a", Typeflag: tar.TypeReg, Mode: 0o644}, body: strings.Repeat("\x00", 1<<20)}
	for name, c := range map[string]struct {
		members []member
		want    string
	}{
		"a hard link": {append([]member{{Header: tar.Header{Name: "bin/clang", Typeflag: tar.TypeLink, Linkname: "bin/clang-23"}}, big}, llvmLayout("23.1.6")...), "of tar type"},
		"a way out":   {append([]member{{Header: tar.Header{Name: "lib/clang/../../../out", Typeflag: tar.TypeReg, Mode: 0o644}, body: "x"}}, llvmLayout("23.1.6")...), "leaves the release's directory"},
		"a link out": {append([]member{{Header: tar.Header{Name: "lib/clang/up", Typeflag: tar.TypeSymlink, Linkname: "../../.."}},
			{Header: tar.Header{Name: "lib/clang/up/out", Typeflag: tar.TypeReg, Mode: 0o644}, body: "x"}}, llvmLayout("23.1.6")...), "is not a name beside it"},
		"an absolute link":     {append([]member{{Header: tar.Header{Name: "bin/clang", Typeflag: tar.TypeSymlink, Linkname: "/usr/bin/clang"}}}, llvmLayout("23.1.6")...), "is not a name beside it"},
		"a link to its parent": {append([]member{{Header: tar.Header{Name: "lib/clang/up", Typeflag: tar.TypeSymlink, Linkname: ".."}}}, llvmLayout("23.1.6")...), "is not a name beside it"},
	} {
		dir, _ := fakeBuild(t, built(t, "-fsanitize=address,undefined"))
		llvm := llvmRelease(t, dir, "23.1.6", c.members)
		if _, _, err := Fuzzer(context.Background(), dir, llvm, io.Discard); err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: %v, want %q", name, err, c.want)
		}
		if _, err := os.Stat(filepath.Join(dir, "out")); err == nil {
			t.Errorf("%s: a file was written outside the release's directory", name)
		}
	}
	dir, _ := fakeBuild(t, built(t, "-fsanitize=address,undefined"))
	tarball := filepath.Join(dir, "download", "LLVM-23.1.6-Linux-X64.tar.zst")
	put(t, tarball, "not zstd\n")
	if _, err := exec.LookPath("zstd"); err != nil {
		t.Skip("no zstd here")
	}
	if _, _, err := Fuzzer(context.Background(), dir, pinned(t, "23.1.6", tarball), io.Discard); err == nil || !strings.Contains(err.Error(), "zstd: ") {
		t.Errorf("a tarball that is not zstd: %v, want zstd's own words", err)
	}
}

// With no tree to build there is nothing to fetch a clang for.
func TestTheFuzzerNeedsATreeBeforeAClang(t *testing.T) {
	llvm := versions.Entry{Name: "llvm", Kind: versions.Download, Source: "https://llvm.invalid/LLVM-{version}-Linux-X64.tar.zst", Version: "23.1.6", Pin: "0"}
	if _, _, err := Fuzzer(context.Background(), t.TempDir(), llvm, io.Discard); err == nil || !strings.Contains(err.Error(), "no tree to build") {
		t.Errorf("no tree: %v", err)
	}
}

// What a workflow exports for the sanitizers: each process's log under logs and, once the fuzzer
// names one, the llvm-symbolizer that gives a frame its file and line.
func TestTheSanitizersOptionsNameTheirLogsAndTheSymbolizer(t *testing.T) {
	logs := filepath.Join("/w", "logs")
	if got, want := SanitizerOptions(logs, ""), []string{
		"ASAN_OPTIONS=log_path=/w/logs/sanitizer:verbosity=1:detect_leaks=0",
		"UBSAN_OPTIONS=log_path=/w/logs/sanitizer:print_stacktrace=1",
	}; !slices.Equal(got, want) {
		t.Errorf("no symbolizer: %q, want %q", got, want)
	}
	if got, want := SanitizerOptions(logs, "/l/bin/llvm-symbolizer"), []string{
		"ASAN_OPTIONS=log_path=/w/logs/sanitizer:external_symbolizer_path=/l/bin/llvm-symbolizer:verbosity=1:detect_leaks=0",
		"UBSAN_OPTIONS=log_path=/w/logs/sanitizer:external_symbolizer_path=/l/bin/llvm-symbolizer:print_stacktrace=1",
	}; !slices.Equal(got, want) {
		t.Errorf("a symbolizer: %q, want %q", got, want)
	}
}

// A release whose clang does not run builds no fuzzer, and says it could not ask its version.
func TestTheFuzzerRefusesAClangThatDoesNotRun(t *testing.T) {
	dir, calls := fakeBuild(t, built(t, "-fsanitize=address,undefined"))
	members := llvmLayout("23.1.6")
	for i := range members {
		if members[i].Name == "bin/clang-23" {
			members[i].body = "#!/bin/sh\nexit 3\n"
		}
	}
	llvm := llvmRelease(t, dir, "23.1.6", members)
	if _, _, err := Fuzzer(context.Background(), dir, llvm, io.Discard); err == nil || !strings.Contains(err.Error(), "its version") {
		t.Errorf("a clang that exits 3: %v", err)
	}
	if _, err := os.Stat(calls); err == nil {
		t.Errorf("configured with it: %s", read(t, calls))
	}
}

// A tarball that is not the one versions.yaml pins is not unpacked: it is fetched again from the
// pin's source, which here answers nothing.
func TestTheFuzzerUnpacksOnlyThePinnedRelease(t *testing.T) {
	dir, calls := fakeBuild(t, built(t, "-fsanitize=address,undefined"))
	llvm := llvmRelease(t, dir, "23.1.6", llvmLayout("23.1.6"))
	llvm.Pin = strings.Repeat("0", 64)
	if _, _, err := Fuzzer(context.Background(), dir, llvm, io.Discard); err == nil {
		t.Error("a tarball that is not the pinned one built a fuzzer")
	}
	if _, err := os.Stat(filepath.Join(dir, "llvm-23.1.6")); err == nil {
		t.Error("it was unpacked")
	}
	if _, err := os.Stat(calls); err == nil {
		t.Errorf("configured with it: %s", read(t, calls))
	}
}

// A configure that fails builds nothing.
func TestTheFuzzerStopsWhereConfigureFails(t *testing.T) {
	dir, calls := fakeBuild(t, built(t, "-fsanitize=address,undefined"))
	configure := filepath.Join(dir, "src/configure")
	put(t, configure, "#!/bin/sh\necho configure >> "+calls+"\nexit 1\n")
	if err := os.Chmod(configure, 0o755); err != nil {
		t.Fatal(err)
	}
	llvm := llvmRelease(t, dir, "23.1.6", llvmLayout("23.1.6"))
	if _, _, err := Fuzzer(context.Background(), dir, llvm, io.Discard); err == nil {
		t.Error("a failed configure built a fuzzer")
	}
	if got := read(t, calls); strings.Contains(got, "ninja") {
		t.Errorf("ninja ran after configure failed:\n%s", got)
	}
}
