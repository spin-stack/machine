// SPDX-License-Identifier: Apache-2.0

package main

import (
	"archive/tar"
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/spin-stack/go-tools/versions"
)

func TestPatchedTreeIsMadeInTheOutput(t *testing.T) {
	files := t.TempDir()
	put(t, filepath.Join(files, "linux-7.3.5/lib/a.c"), "one\n", 0o644)
	if out, err := exec.Command("tar", "-C", files, "-cJf", filepath.Join(files, "linux-7.3.5.tar.xz"), "linux-7.3.5").CombinedOutput(); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	srv := httptest.NewTLSServer(http.FileServer(http.Dir(files)))
	t.Cleanup(srv.Close)
	was := http.DefaultTransport
	http.DefaultTransport = srv.Client().Transport
	t.Cleanup(func() { http.DefaultTransport = was })
	sum := sha256.Sum256([]byte(read(t, filepath.Join(files, "linux-7.3.5.tar.xz"))))

	root := checkout(t)
	put(t, filepath.Join(root, "versions.yaml"), "- name: kernel\n  kind: download\n  source: "+srv.URL+
		"/linux-{version}.tar.xz\n  version: 7.3.5\n  pin: "+hex.EncodeToString(sum[:])+"\n  track: releases https://k\n", 0o644)
	put(t, filepath.Join(root, "kernel/patches/1.patch"), "--- a/lib/a.c\n+++ b/lib/a.c\n@@ -1 +1 @@\n-one\n+ONE\n", 0o644)
	_, stderr, status := verb(t, "patched", "tree", "kernel")
	tree := filepath.Join(root, "_output", "patched", "kernel", "src")
	if status != 0 || !strings.Contains(stderr, "kernel: "+tree) {
		t.Fatalf("status %d: %s", status, stderr)
	}
	if got := read(t, filepath.Join(tree, "lib/a.c")); got != "ONE\n" {
		t.Errorf("a.c = %q", got)
	}

	put(t, filepath.Join(root, "kernel/patches/1.patch"), "--- a/lib/a.c\n+++ b/lib/a.c\n@@ -1 +1 @@\n-zwei\n+ONE\n", 0o644)
	if _, stderr, status := verb(t, "patched", "tree", "kernel"); status != 2 || !strings.Contains(stderr, "does not apply") {
		t.Errorf("a patch that does not apply: status %d: %s", status, stderr)
	}
}

func TestPatchedScopeExitsOneOnAResultOnAnAddedLine(t *testing.T) {
	root := checkout(t)
	dir := filepath.Join(root, "_output", "patched", "openssh")
	put(t, filepath.Join(dir, "touched"), "auth2.c\n", 0o644)
	put(t, filepath.Join(dir, "upstream/auth2.c"), "a\nb\n", 0o644)
	put(t, filepath.Join(dir, "src/auth2.c"), "a\nB\n", 0o644)
	sarif := func(line string, suppressions ...string) string {
		return `{"runs":[{"invocations":[{"toolExecutionNotifications":[{"descriptor":{"id":"cpp/diagnostics/successfully-extracted-files"},` +
			`"locations":[{"physicalLocation":{"artifactLocation":{"uri":"auth2.c"}}}]}]}],` +
			`"results":[{"ruleId":"cpp/x","message":{"text":"bad"},` + strings.Join(suppressions, "") + `"locations":[{"physicalLocation":` +
			`{"artifactLocation":{"uri":"auth2.c"},"region":{"startLine":` + line + `}}}]}]}]}`
	}
	put(t, filepath.Join(dir, "sarif/cpp.sarif"), sarif("2"), 0o644)
	stdout, stderr, status := verb(t, "patched", "scope", "openssh")
	if status != 1 || stdout != "auth2.c:2: cpp/x: bad\n" || !strings.Contains(stderr, "openssh: 1 results on lines the patches added") {
		t.Errorf("status %d, stdout %q, stderr %q", status, stdout, stderr)
	}
	put(t, filepath.Join(dir, "sarif/cpp.sarif"), sarif("1"), 0o644)
	if _, stderr, status := verb(t, "patched", "scope", "openssh"); status != 0 || !strings.Contains(stderr, "openssh: no unsuppressed result on a line the patches added") {
		t.Errorf("upstream's result: status %d, %s", status, stderr)
	}
	put(t, filepath.Join(dir, "src/auth2.c"), "/* codeql[cpp/x] it stays */\nB\n", 0o644)
	put(t, filepath.Join(dir, "sarif/cpp.sarif"), sarif("2", `"suppressions":[{"kind":"inSource"}],`), 0o644)
	stdout, stderr, status = verb(t, "patched", "scope", "openssh")
	if status != 0 || stdout != "auth2.c:2: cpp/x: bad (suppressed: /* codeql[cpp/x] it stays */)\n" {
		t.Errorf("a suppressed result: status %d, stdout %q, stderr %q", status, stdout, stderr)
	}
	put(t, filepath.Join(dir, "src/auth2.c"), "a\nB\n", 0o644)
	put(t, filepath.Join(dir, "sarif/cpp.sarif"), `{"runs":[{"results":[]}]}`, 0o644)
	if _, stderr, status := verb(t, "patched", "scope", "openssh"); status != 2 || !strings.Contains(stderr, "auth2.c (not extracted)") {
		t.Errorf("a SARIF that read nothing: status %d, %s", status, stderr)
	}
	if _, stderr, status := verb(t, "patched", "scope", "qemu"); status != 2 || !strings.Contains(stderr, "make the tree first") {
		t.Errorf("no tree: status %d, %s", status, stderr)
	}
}

func TestPatchedNamesItsParts(t *testing.T) {
	checkout(t)
	for _, v := range []string{"tree", "scope"} {
		if _, stderr, status := verb(t, "patched", v, "seabios"); status != 2 || !strings.Contains(stderr, "kernel, qemu, qboot, systemd, openssh, swtpm") {
			t.Errorf("%s of an unknown part: status %d, %s", v, status, stderr)
		}
	}
	t.Chdir(t.TempDir())
	if _, _, status := verb(t, "patched", "tree", "kernel"); status != 2 {
		t.Errorf("outside a checkout: status %d", status)
	}
}

func TestPatchedSevereExitsOneOnAnUnsuppressedSevereResult(t *testing.T) {
	root := checkout(t)
	dir := filepath.Join(root, "sarif")
	sarif := func(suppressions string) string {
		return `{"runs":[{"tool":{"driver":{"name":"CodeQL"},"extensions":[{"rules":[{"id":"go/x","properties":{"security-severity":"7.5"}}]}]},` +
			`"results":[{"ruleId":"go/x","message":{"text":"bad"}` + suppressions + `,"locations":[{"physicalLocation":{"artifactLocation":{"uri":"a.go"},"region":{"startLine":3}}}]}]}]}`
	}
	put(t, filepath.Join(dir, "go.sarif"), sarif(""), 0o644)
	if stdout, stderr, status := verb(t, "patched", "severe", dir); status != 1 || stdout != "a.go:3: go/x: bad\n" {
		t.Errorf("status %d, stdout %q, stderr %q", status, stdout, stderr)
	}
	put(t, filepath.Join(dir, "go.sarif"), sarif(`,"suppressions":[{"kind":"inSource"}]`), 0o644)
	if _, stderr, status := verb(t, "patched", "severe", dir); status != 0 || !strings.Contains(stderr, "no result of medium") {
		t.Errorf("suppressed: status %d, %s", status, stderr)
	}
	if _, _, status := verb(t, "patched", "severe", filepath.Join(root, "none")); status != 2 {
		t.Errorf("no SARIF: status %d", status)
	}
}

func TestPatchedCompileRefusesAPartWithNothingToCompile(t *testing.T) {
	checkout(t)
	if _, stderr, status := verb(t, "patched", "compile", "qboot"); status != 2 || !strings.Contains(stderr, "without a build") {
		t.Errorf("status %d, %s", status, stderr)
	}
	if _, stderr, status := verb(t, "patched", "prepare", "qboot"); status != 2 || !strings.Contains(stderr, "nothing to prepare") {
		t.Errorf("prepare: status %d, %s", status, stderr)
	}
}

func TestPatchedCompileNamesThePartsItCompiles(t *testing.T) {
	checkout(t)
	if stdout, _, status := verb(t, "patched", "compile", "--help"); status != 0 || !strings.Contains(stdout, "Parts that have it: kernel, qemu.") {
		t.Errorf("status %d: %s", status, stdout)
	}
}

// reports fails on a report, naming the patch, opens an issue for one no issue is titled with,
// and refuses logs that record no sanitized process; a sanitizer that ran and said nothing passes.
func TestPatchedReportsFailsOnAReportAndOnNothingSanitized(t *testing.T) {
	root := checkout(t)
	dir := filepath.Join(root, "_output", "patched", "qemu")
	put(t, filepath.Join(root, "qemu/patches/0002-scsi.patch"), "--- a/hw/scsi/virtio-scsi.c\n+++ b/hw/scsi/virtio-scsi.c\n", 0o644)
	put(t, filepath.Join(dir, "upstream/hw/scsi/virtio-scsi.c"), "a\n", 0o644)
	put(t, filepath.Join(dir, "src/hw/scsi/virtio-scsi.c"), "a\nb\n", 0o644)
	if _, stderr, status := verb(t, "patched", "reports"); status != 2 || !strings.Contains(stderr, "nothing was checked") {
		t.Errorf("no logs: status %d, %s", status, stderr)
	}
	put(t, filepath.Join(dir, "sanitizer/sanitizer.7"), "==7==AddressSanitizer Init done\n", 0o644)
	if _, stderr, status := verb(t, "patched", "reports"); status != 0 || !strings.Contains(stderr, "1 sanitized QEMU processes, no report") {
		t.Errorf("a clean run: status %d, %s", status, stderr)
	}

	put(t, filepath.Join(dir, "sanitizer/sanitizer.8"), "==8==ERROR: AddressSanitizer: heap-use-after-free on address 0x1\n    #0 0x1 in get_config ../hw/scsi/virtio-scsi.c:2:3\n", 0o644)
	calls := fakes(t, map[string]string{"gh": `[ "$1 $2" = "issue list" ] && echo '[]'; [ "$1 $2" = "issue create" ] && echo https://x/issues/9; exit 0`})
	stdout, stderr, status := verb(t, "patched", "reports", "--file-issues", "https://x/runs/5")
	want := "AddressSanitizer: heap-use-after-free at hw/scsi/virtio-scsi.c:2: 0002-scsi.patch, hw/scsi/virtio-scsi.c:2 on a line it added (sanitizer.8)\n"
	if status != 1 || stdout != want || !strings.Contains(stderr, "1 sanitizer reports from 2 QEMU processes") {
		t.Errorf("a report: status %d, stdout %q, stderr %q", status, stdout, stderr)
	}
	if got := read(t, calls); !strings.Contains(got, "--title sanitize: AddressSanitizer: heap-use-after-free at hw/scsi/virtio-scsi.c:2 --body") ||
		!strings.Contains(got, "(https://x/runs/5, #653)") || !strings.Contains(got, "- stopped in: 0002-scsi.patch, hw/scsi/virtio-scsi.c:2 on a line it added") {
		t.Errorf("gh ran %q", got)
	}
	calls = fakes(t, map[string]string{"gh": `[ "$1 $2" = "issue list" ] && echo '[{"title":"sanitize: AddressSanitizer: heap-use-after-free at hw/scsi/virtio-scsi.c:2","url":"https://x/issues/9"}]'; exit 0`})
	if _, _, status := verb(t, "patched", "reports", "--file-issues", "https://x/runs/6"); status != 1 || strings.Contains(read(t, calls), "issue create") {
		t.Errorf("filed again: status %d, gh ran %q", status, read(t, calls))
	}
	fakes(t, map[string]string{"gh": "exit 1"})
	if _, stderr, status := verb(t, "patched", "reports", "--file-issues", "https://x/runs/7"); status != 2 || !strings.Contains(stderr, "among the issues") {
		t.Errorf("gh failing: status %d, %s", status, stderr)
	}
}

// sanitized and fuzzer print the environment a workflow appends to GITHUB_ENV: where the build
// is, and the sanitizers' options, whose logs start empty.
func TestPatchedSanitizedAndFuzzerPrintTheirEnvironment(t *testing.T) {
	root := checkout(t)
	work := t.TempDir()
	put(t, filepath.Join(work, "a.c"), "int main(int argc, char **argv) { (void)argv; return 1 << argc; }\n", 0o644)
	binary := filepath.Join(work, "a.out")
	if out, err := exec.Command("cc", "-fsanitize=address,undefined", "-o", binary, filepath.Join(work, "a.c")).CombinedOutput(); err != nil {
		t.Skipf("no cc with both sanitizers here: %v\n%s", err, out)
	}
	fakes(t, map[string]string{"ninja": `cp ` + binary + ` "$2/$3"`})
	dir := filepath.Join(root, "_output", "patched", "qemu")
	put(t, filepath.Join(dir, "src/configure"), "#!/bin/sh\n", 0o755)
	put(t, filepath.Join(dir, "src/configs/devices/x86_64-softmmu/default.mak"), "", 0o644)
	put(t, filepath.Join(root, "qemu/Dockerfile"), "\nENV QEMU_FLAGS=\"--static\"\n", 0o644)
	put(t, filepath.Join(root, "qemu/devices.mak"), "", 0o644)
	put(t, filepath.Join(root, "_output/qemu/qboot.bin"), "q", 0o644)
	put(t, filepath.Join(root, "_output/bin/swtpm"), "s", 0o755)
	put(t, filepath.Join(dir, "sanitizer/sanitizer.1"), "an earlier run's\n", 0o644)

	logs := "log_path=" + filepath.Join(dir, "sanitizer", "sanitizer")
	stdout, stderr, status := verb(t, "patched", "sanitized")
	if want := "SPIN_SANITIZED=" + filepath.Join(dir, "sanitized") + "\nASAN_OPTIONS=" + logs + ":verbosity=1:detect_leaks=0\nUBSAN_OPTIONS=" + logs + ":print_stacktrace=1\n"; status != 0 || stdout != want {
		t.Errorf("sanitized: status %d, stdout %q, want %q\n%s", status, stdout, want, stderr)
	}
	if got := read(t, filepath.Join(dir, "sanitizer/sanitizer.1")); got != "" {
		t.Errorf("an earlier run's log is still there: %q", got)
	}
	symbolizer := ":external_symbolizer_path=" + filepath.Join(fakeLLVM(t, root, dir), "llvm-symbolizer")
	stdout, stderr, status = verb(t, "patched", "fuzzer")
	if want := "SPIN_FUZZER=" + filepath.Join(dir, "build-fuzz", "qemu-fuzz-x86_64") + "\nASAN_OPTIONS=" + logs + symbolizer + ":verbosity=1:detect_leaks=0\nUBSAN_OPTIONS=" + logs + symbolizer + ":print_stacktrace=1\n"; status != 0 || stdout != want {
		t.Errorf("fuzzer: status %d, stdout %q, want %q\n%s", status, stdout, want, stderr)
	}
}

// fakeLLVM is a release tarball of the checkout's llvm, whose clang says its version, where the
// fuzzer fetches one in dir, with the checkout's pin moved to it; it returns the bin directory the
// fuzzer unpacks it to.
func fakeLLVM(t *testing.T, root, dir string) string {
	t.Helper()
	raw := read(t, filepath.Join(root, "versions.yaml"))
	v, err := versions.Parse([]byte(raw))
	if err != nil {
		t.Fatal(err)
	}
	e, err := v.Get("llvm")
	if err != nil {
		t.Fatal(err)
	}
	var archive bytes.Buffer
	tw := tar.NewWriter(&archive)
	top := "LLVM-" + e.Version + "-Linux-X64/bin/"
	tool := "#!/bin/sh\necho " + e.Version + "\n"
	for _, h := range []*tar.Header{
		{Name: top + "clang-23", Typeflag: tar.TypeReg, Mode: 0o755, Size: int64(len(tool))},
		{Name: top + "clang", Typeflag: tar.TypeSymlink, Linkname: "clang-23"},
		{Name: top + "clang++", Typeflag: tar.TypeSymlink, Linkname: "clang"},
		{Name: top + "llvm-symbolizer", Typeflag: tar.TypeReg, Mode: 0o755, Size: int64(len(tool))},
	} {
		if err := tw.WriteHeader(h); err != nil {
			t.Fatal(err)
		}
		if _, err := tw.Write([]byte(tool[:h.Size])); err != nil {
			t.Fatal(err)
		}
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	tarball := filepath.Join(dir, "download", "LLVM-"+e.Version+"-Linux-X64.tar.zst")
	put(t, tarball, "", 0o644)
	zstd := exec.Command("zstd", "-q", "-f", "-o", tarball)
	zstd.Stdin = &archive
	if out, err := zstd.CombinedOutput(); err != nil {
		t.Skipf("no zstd here: %v\n%s", err, out)
	}
	sum := sha256.Sum256([]byte(read(t, tarball)))
	put(t, filepath.Join(root, "versions.yaml"), strings.Replace(raw, e.Pin, hex.EncodeToString(sum[:]), 1), 0o644)
	return filepath.Join(dir, "llvm-"+e.Version, "bin")
}

// sanitized and fuzzer need the tree that tree makes, and say so.
func TestPatchedSanitizedAndFuzzerNeedTheTree(t *testing.T) {
	root := checkout(t)
	put(t, filepath.Join(root, "qemu/Dockerfile"), "ENV QEMU_FLAGS=\"--static\"\n", 0o644)
	put(t, filepath.Join(root, "_output/qemu/qboot.bin"), "q", 0o644)
	for _, v := range []string{"sanitized", "fuzzer"} {
		if stdout, _, status := verb(t, "patched", v); status != 2 || stdout != "" {
			t.Errorf("%s without a tree: status %d, %q", v, status, stdout)
		}
	}
}

// fuzzer builds with versions.yaml's llvm, and a checkout that pins none says so before it builds.
func TestPatchedFuzzerNeedsTheLLVMPin(t *testing.T) {
	root := checkout(t)
	raw := read(t, filepath.Join(root, "versions.yaml"))
	put(t, filepath.Join(root, "versions.yaml"), strings.NewReplacer("- name: llvm\n", "- name: llvm-unpinned\n", "track: with llvm\n", "track: with llvm-unpinned\n").Replace(raw), 0o644)
	if stdout, stderr, status := verb(t, "patched", "fuzzer"); status != 2 || stdout != "" || !strings.Contains(stderr, "llvm") {
		t.Errorf("no llvm pin: status %d, stdout %q, stderr %q", status, stdout, stderr)
	}
}

// key moves with what the entry says the bytes are, and not with its note; a workflow reads it
// from the step's output.
func TestPatchedKeyMovesWithThePinAndNotTheNote(t *testing.T) {
	root := checkout(t)
	entry := func(pin, note string) {
		put(t, filepath.Join(root, "versions.yaml"), "- name: openssh-source\n  kind: download\n  source: https://h/{version}.dsc\n"+
			"  version: 1.0\n  pin: "+pin+"\n  track: releases https://h\n  note: "+note+"\n", 0o644)
	}
	key := func() string {
		t.Helper()
		stdout, stderr, status := verb(t, "patched", "key", "openssh")
		if status != 0 {
			t.Fatalf("status %d: %s", status, stderr)
		}
		return strings.TrimSpace(stdout)
	}
	a, b := strings.Repeat("a", 64), strings.Repeat("b", 64)
	entry(a, "one")
	first := key()
	if !strings.HasPrefix(first, "patched-download-openssh-") || len(first) != len("patched-download-openssh-")+16 {
		t.Errorf("key = %q", first)
	}
	if got := read(t, os.Getenv("GITHUB_OUTPUT")); got != "key="+first+"\n" {
		t.Errorf("GITHUB_OUTPUT = %q", got)
	}
	entry(a, "two")
	if got := key(); got != first {
		t.Errorf("a new note moved the key: %s, then %s", first, got)
	}
	entry(b, "two")
	if got := key(); got == first {
		t.Errorf("a new pin kept the key %s", got)
	}
	for _, part := range []string{"systemd", "nope"} {
		if _, _, status := verb(t, "patched", "key", part); status != 2 {
			t.Errorf("patched key %s, with no entry or no such part: status %d", part, status)
		}
	}
}
