// SPDX-License-Identifier: Apache-2.0

package main

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha512"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/spf13/cobra"
	"github.com/spin-stack/go-tools/sigcheck"
	"github.com/spin-stack/go-tools/sign"
	"github.com/spin-stack/go-tools/versions"

	"github.com/spin-stack/machine/internal/build"
	"github.com/spin-stack/machine/internal/elftest"
	"github.com/spin-stack/machine/internal/release"
	"github.com/spin-stack/machine/machine"
)

// checkout makes a repository with this one's versions.yaml, works in it, and gives the workflow
// files a verb writes to; it returns the repository.
func checkout(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	raw, err := os.ReadFile(filepath.Join("..", "..", "versions.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	put(t, filepath.Join(dir, "versions.yaml"), string(raw), 0o644)
	t.Chdir(dir)
	t.Setenv("GITHUB_OUTPUT", filepath.Join(t.TempDir(), "output"))
	t.Setenv("GITHUB_STEP_SUMMARY", filepath.Join(t.TempDir(), "summary"))
	return dir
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

// fakes puts programs on the PATH, each a shell script that records its arguments in calls and
// runs its body; it returns the file the calls are in.
func fakes(t *testing.T, programs map[string]string) string {
	t.Helper()
	dir := t.TempDir()
	calls := filepath.Join(dir, "calls")
	for name, body := range programs {
		put(t, filepath.Join(dir, name), "#!/bin/sh\necho \""+name+" $*\" >> "+calls+"\n"+body+"\n", 0o755)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	return calls
}

// aMachine puts in dir what machine.OpenRelease asks of a release that dir lacks: a QEMU, qemu-img,
// the firmware and a kernel it enters through a bzImage.
func aMachine(t *testing.T, dir string) {
	t.Helper()
	kernel := make([]byte, 0x210)
	copy(kernel[0x202:], "HdrS")
	for f, body := range map[string]string{"bin/qemu-system-x86_64": "qemu", "bin/qemu-img": "img", "qemu/" + machine.DefaultBIOS: "qboot",
		"qemu/linuxboot_dma.bin": "rom", "kernel/bzImage": string(kernel)} {
		if !exists(filepath.Join(dir, f)) {
			put(t, filepath.Join(dir, f), body, 0o755)
		}
	}
}

func read(t *testing.T, path string) string {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		t.Fatal(err)
	}
	return string(b)
}

// verb runs the command with args, and says what it wrote and the status it exits with.
func verb(t *testing.T, args ...string) (stdout, stderr string, status int) {
	t.Helper()
	return execute(root(), args...)
}

// execute runs c with args as the command line, as verb runs root.
func execute(c *cobra.Command, args ...string) (stdout, stderr string, status int) {
	// Never nil: cobra reads os.Args when it is, which under the test runner are its own flags.
	c.SetArgs(append([]string{}, args...))
	var o, e bytes.Buffer
	c.SetOut(&o)
	c.SetErr(&e)
	c.SetIn(strings.NewReader(""))
	err := c.ExecuteContext(context.Background())
	return o.String(), e.String() + func() string {
		if err != nil {
			return err.Error()
		}
		return ""
	}(), exitCode(err)
}

func TestAWorkflowGetsACopyOfWhatAVerbSays(t *testing.T) {
	out, sum := filepath.Join(t.TempDir(), "o"), filepath.Join(t.TempDir(), "s")
	t.Setenv("GITHUB_OUTPUT", "")
	t.Setenv("GITHUB_STEP_SUMMARY", "")
	if output("k", "v") != nil || summary("x") != nil {
		t.Error("with no workflow, a copy failed")
	}
	t.Setenv("GITHUB_OUTPUT", out)
	t.Setenv("GITHUB_STEP_SUMMARY", sum)
	if err := output("one", "v"); err != nil {
		t.Fatal(err)
	}
	if err := output("notes", "a\nb\n"); err != nil {
		t.Fatal(err)
	}
	got := strings.Split(read(t, out), "\n")
	if got[0] != "one=v" || !strings.HasPrefix(got[1], "notes<<EOF_") || got[2] != "a" || got[3] != "b" || got[4] != strings.TrimPrefix(got[1], "notes<<") {
		t.Errorf("GITHUB_OUTPUT holds %q", got)
	}
	_ = summary("a\n")
	_ = summary("b\n")
	if read(t, sum) != "a\nb\n" {
		t.Errorf("the summary holds %q", read(t, sum))
	}
	t.Setenv("GITHUB_OUTPUT", t.TempDir())
	if output("k", "v") == nil {
		t.Error("an output that could not be written gave no error")
	}
}

func TestAProgramsExitStatusIsTheVerbs(t *testing.T) {
	if status(nil, "x") != nil {
		t.Error("success failed")
	}
	for code, want := range map[string]int{"1": 1, "3": 2, "128": 2} {
		err := status(exec.Command("sh", "-c", "exit "+code).Run(), "sh")
		if exitCode(err) != want || !strings.Contains(err.Error(), "sh:") {
			t.Errorf("exit %s became %d, %v; want %d", code, exitCode(err), err, want)
		}
	}
	if err := status(exec.Command("/no/such/program").Run(), "p"); exitCode(err) != 2 {
		t.Errorf("a program that could not start became %d", exitCode(err))
	}
}

func TestTheRepositoryIsFoundAboveTheWorkingDirectory(t *testing.T) {
	dir := checkout(t)
	put(t, filepath.Join(dir, "a/b/.keep"), "", 0o644)
	t.Chdir(filepath.Join(dir, "a", "b"))
	if got, err := repo(); err != nil || got != dir {
		t.Errorf("repo() = %q, %v; want %q", got, err, dir)
	}
	t.Chdir(t.TempDir())
	if _, err := repo(); exitCode(err) != 2 {
		t.Errorf("no repository gave %v", err)
	}
	if _, _, status := verb(t, "verify", "qemu"); status != 2 {
		t.Errorf("a verb outside a checkout exited %d", status)
	}
}

func TestOpenIsTheRepositoryItsOutputAndItsPins(t *testing.T) {
	dir := checkout(t)
	globals.out = "_output"
	t.Cleanup(func() { globals.out = "_output" })
	w, err := open()
	if err != nil || w.root != dir || w.out != filepath.Join(dir, "_output") || w.pins == nil {
		t.Errorf("open() = %+v, %v", w, err)
	}
	globals.out = "/elsewhere"
	if w, _ := open(); w.out != "/elsewhere" {
		t.Errorf("an absolute --out became %s", w.out)
	}
	put(t, filepath.Join(dir, "versions.yaml"), "not: [a list", 0o644)
	if _, err := open(); exitCode(err) != 2 {
		t.Errorf("an unreadable versions.yaml gave %v", err)
	}
}

func TestWhatAVerbIsAskedFor(t *testing.T) {
	if names, tools := parts(nil); names != nil || !tools {
		t.Errorf("nothing named: %v, %v", names, tools)
	}
	if names, tools := parts([]string{"qemu", "spin-machine", "image"}); strings.Join(names, " ") != "qemu image" || !tools {
		t.Errorf("parts and spin-machine: %v, %v", names, tools)
	}
	if names, tools := parts([]string{"kernel"}); strings.Join(names, " ") != "kernel" || tools {
		t.Errorf("a part: %v, %v", names, tools)
	}
	if rest, ok := without([]string{"qemu", "args", "kernel"}, "args"); !ok || strings.Join(rest, " ") != "qemu kernel" {
		t.Errorf("without = %v, %v", rest, ok)
	}
	if rest, ok := without([]string{"qemu"}, "args"); ok || len(rest) != 1 {
		t.Errorf("without, absent = %v, %v", rest, ok)
	}
}

// e2fsprogsDocker is a docker whose e2fsprogs build leaves the tools, answering version.
func e2fsprogsDocker(version string) string {
	return `dest=""; for a; do case "$a" in type=local,dest=*) dest=${a#type=local,dest=};; esac; done
[ -n "$dest" ] || exit 0
mkdir -p "$dest/bin" "$dest/e2fsprogs"; : > "$dest/e2fsprogs/mke2fs.conf"
for b in mkfs.ext4 e2fsck dumpe2fs debugfs; do printf '#!/bin/sh\necho mke2fs ` + version + `\n' > "$dest/bin/$b"; chmod +x "$dest/bin/$b"; done`
}

// kernelDocker is a docker whose kernel build writes a vmlinux carrying cert, which verifies in a
// tree with that certificate, and the config it was built with: the release's with lockdown forced
// to none, and extra.
func kernelDocker(cert []byte, extra string) string {
	return `dest=""; for a; do case "$a" in type=local,dest=*) dest=${a#type=local,dest=};; esac; done
[ -n "$dest" ] || exit 0
mkdir -p "$dest/kernel"
printf '` + printfEscaped(append(vmlinuxFixture(), cert...)) + `' > "$dest/kernel/vmlinux"
mkdir -p "$dest/kernel/modules/7.4.0" && printf fuse > "$dest/kernel/modules/7.4.0/fuse.ko"
printf '# CONFIG_LOCK_DOWN_KERNEL_FORCE_INTEGRITY is not set\nCONFIG_LOCK_DOWN_KERNEL_FORCE_NONE=y\nCONFIG_BPF_LSM=y\n` + extra + `' > "$dest/kernel/kernel-config"`
}

// printfEscaped is b as a printf format of octal escapes, which sh's printf writes back as b.
func printfEscaped(b []byte) string {
	var s strings.Builder
	for _, c := range b {
		fmt.Fprintf(&s, "\\%03o", c)
	}
	return s.String()
}

// The traceable kernel is the release kernel with lockdown forced to none and nothing else: it is
// put beside the release only then, and an option that moved with it is refused by name. The
// release kernel's config is the series' committed file, so the release kernel is not compiled.
func TestTheTraceableKernelIsTheReleaseKernelLessLockdown(t *testing.T) {
	dir := checkout(t)
	put(t, filepath.Join(dir, "kernel/Dockerfile"), "FROM x", 0o644)
	w, _ := open()
	series, err := build.KernelSeries(w.pins)
	if err != nil {
		t.Fatal(err)
	}
	put(t, filepath.Join(dir, "kernel", "config-"+series+"-"+build.Arch),
		"CONFIG_LOCK_DOWN_KERNEL_FORCE_INTEGRITY=y\n# CONFIG_LOCK_DOWN_KERNEL_FORCE_NONE is not set\nCONFIG_BPF_LSM=y\n", 0o644)
	published := filepath.Join(dir, "_output/release", release.TraceableVmlinux("v1"))
	_, cert := moduleKey(t, dir)
	calls := fakes(t, map[string]string{"docker": kernelDocker(cert, "")})
	if _, stderr, status := verb(t, "release", "traceable-kernel", "--version", "v1"); status != 0 {
		t.Fatalf("exit %d: %s", status, stderr)
	}
	got := read(t, calls)
	if strings.Contains(got, "KERNEL_LOCKDOWN=integrity") || !strings.Contains(got, "KERNEL_LOCKDOWN=none --output type=local,dest="+filepath.Join(dir, "_output/traceable")+" ") {
		t.Errorf("docker was not asked for the traceable kernel alone:\n%s", got)
	}
	if read(t, published) != read(t, filepath.Join(dir, "_output/traceable/kernel/vmlinux")) {
		t.Error("the traceable kernel was not put beside the release")
	}
	if _, err := os.Stat(filepath.Join(dir, "_output/kernel")); err == nil {
		t.Error("the release kernel was built")
	}
	_ = os.Remove(published)
	fakes(t, map[string]string{"docker": kernelDocker(cert, `CONFIG_KPROBES=y\n`)})
	if _, stderr, status := verb(t, "release", "traceable-kernel", "--version", "v1", "--rebuild"); status != 2 || !strings.Contains(stderr, "CONFIG_KPROBES is n in the release kernel and y in the traceable one") {
		t.Errorf("KPROBES beside lockdown: exit %d, %q", status, stderr)
	}
	if _, err := os.Stat(published); err == nil {
		t.Error("KPROBES beside lockdown: the kernel was put beside the release anyway")
	}
	if _, _, status := verb(t, "release", "traceable-kernel"); status != 2 {
		t.Errorf("no version exited %d", status)
	}
}

// Upload adds what _output/release holds to a release published already, and fails when gh does.
func TestUploadAddsEveryFileOfTheReleaseDirectory(t *testing.T) {
	dir := checkout(t)
	if _, stderr, status := verb(t, "release", "upload", "--version", "v1"); status != 2 || !strings.Contains(stderr, "nothing in") {
		t.Errorf("nothing to add: exit %d, %q", status, stderr)
	}
	rel := filepath.Join(dir, "_output/release")
	put(t, filepath.Join(rel, "k"), "k", 0o644)
	put(t, filepath.Join(rel, "k.sigstore.json"), "{}", 0o644)
	calls := fakes(t, map[string]string{"gh": ""})
	if _, stderr, status := verb(t, "release", "upload", "--version", "v1"); status != 0 {
		t.Fatalf("exit %d: %s", status, stderr)
	}
	if got, want := read(t, calls), "gh release upload v1 "+filepath.Join(rel, "k")+" "+filepath.Join(rel, "k.sigstore.json")+"\n"; got != want {
		t.Errorf("gh was asked %q, want %q", got, want)
	}
	fakes(t, map[string]string{"gh": "exit 1"})
	if _, _, status := verb(t, "release", "upload", "--version", "v1"); status != 1 {
		t.Errorf("an upload that failed exited %d", status)
	}
	if _, _, status := verb(t, "release", "upload"); status != 2 {
		t.Errorf("no version exited %d", status)
	}
}

func TestBuildMakesWhatIsStaleAndSaysWhatItMade(t *testing.T) {
	dir := checkout(t)
	put(t, filepath.Join(dir, "e2fsprogs/Dockerfile"), "FROM x", 0o644)
	w, _ := open()
	e, _ := w.pins.Get("e2fsprogs")
	calls := fakes(t, map[string]string{"docker": e2fsprogsDocker(e.Version), "go": goBuildsSpinMachine()})

	stdout, stderr, status := verb(t, "build", "e2fsprogs", "spin-machine", "--json", "--cache-registry", "--cache-export=false")
	if status != 0 {
		t.Fatalf("exit %d: %s", status, stderr)
	}
	var results []build.Result
	if err := json.Unmarshal([]byte(stdout), &results); err != nil || len(results) != 2 || !results[0].Built || results[1].Part != "spin-machine" {
		t.Errorf("--json said %q (%v)", stdout, err)
	}
	got := read(t, calls)
	if !strings.Contains(got, "docker buildx build --file e2fsprogs/Dockerfile --target extract --platform linux/amd64 --cache-from type=registry,ref="+build.CacheRegistry+":e2fsprogs --build-arg") ||
		strings.Contains(got, "--cache-to") {
		t.Errorf("docker ran %q", got)
	}
	if !strings.Contains(got, "go build -trimpath -buildvcs=false -ldflags -s -w -o "+filepath.Join(dir, "_output/bin/spin-machine")+" ./cmd/spin-machine") {
		t.Errorf("spin-machine was not built: %q", got)
	}
	if !strings.Contains(stderr, "✓ e2fsprogs") || !strings.Contains(stderr, "✓ spin-machine") {
		t.Errorf("what was built was not said: %q", stderr)
	}
	_, stderr, status = verb(t, "build", "e2fsprogs")
	if status != 0 || !strings.Contains(stderr, "e2fsprogs: current") || strings.Contains(stderr, "✓ e2fsprogs") {
		t.Errorf("a current part again: exit %d, %q", status, stderr)
	}
	if _, _, status := verb(t, "build", "nope"); status == 0 {
		t.Error("a part that is not one was built")
	}
	fakes(t, map[string]string{"docker": "exit 1"})
	if _, stderr, status := verb(t, "build", "e2fsprogs", "--rebuild"); status != 2 || !strings.Contains(stderr, "building e2fsprogs") {
		t.Errorf("a build that failed: exit %d, %q", status, stderr)
	}
	fakes(t, map[string]string{"go": "exit 1"})
	if _, stderr, status := verb(t, "build", "spin-machine"); status != 2 || !strings.Contains(stderr, "building spin-machine") {
		t.Errorf("a spin-machine that did not build: exit %d, %q", status, stderr)
	}
}

// recordedSchema is taken before any test moves to a checkout of its own.
var recordedSchema, _ = filepath.Abs(filepath.Join("..", "..", "internal", "qmpdef", "testdata", "qmp-schema.json"))

// qemuSource is a QEMU tree that verifies, the way build's tests make one. Its TCG binary answers
// on QMP too, at descriptor 3, with the schema recorded from the pinned QEMU, which every
// definition the module links agrees with (TestQEMUKnowsEveryCommand).
func qemuSource(t *testing.T) string {
	t.Helper()
	src := t.TempDir()
	monitor := `printf '{"QMP": {"version": {"qemu": {"micro": 90, "minor": 1, "major": 11}, "package": ""}, "capabilities": []}}\n' >&3
		while read -r line <&3; do
			id=$(printf '%s' "$line" | sed 's/.*"id":\([0-9]*\).*/\1/')
			case "$line" in
			*qmp_capabilities*) printf '{"return": {}, "id": %s}\n' "$id" >&3 ;;
			*query-qmp-schema*) { printf '{"return": '; tr -d '\n' <` + recordedSchema + `; printf ', "id": %s}\n' "$id"; } >&3 ;;
			esac
		done`
	answer := func(accels string) string {
		return `case "$1 $2" in "-machine none") ` + monitor + `;; esac
case "$1" in --version) echo QEMU;; -accel) printf '` + accels + `\n';; -machine) echo "` + machine.Type + ` q35";; -device) echo 'name "tpm-crb"';; -tpmdev) echo '  emulator   TPM emulator backend driver';; esac`
	}
	put(t, filepath.Join(src, "bin/qemu-system-x86_64"), "#!/bin/sh\n"+answer("kvm")+"\n", 0o755)
	put(t, filepath.Join(src, "bin/qemu-system-x86_64-tcg"), "#!/bin/sh\n"+answer("kvm\\ntcg")+"\n", 0o755)
	put(t, filepath.Join(src, "bin/qemu-img"), "#!/bin/sh\necho qemu-img\n", 0o755)
	put(t, filepath.Join(src, "bin/swtpm"), "#!/bin/sh\necho '{ \"features\": [ \"tpm-2.0\" ] }'\n", 0o755)
	put(t, filepath.Join(src, "bin/passt"), "#!/bin/sh\necho '  -F, --fd FD		Use FD as pre-opened connected socket'\n", 0o755)
	for _, f := range build.Firmware {
		size := 1
		if f == "qboot.bin" {
			size = 64 << 10
		}
		put(t, filepath.Join(src, "qemu", f), strings.Repeat("x", size), 0o644)
	}
	return src
}

func TestBuildingQEMUSaysItsVersionAndWhatItIs(t *testing.T) {
	dir := checkout(t)
	src := qemuSource(t)
	fakes(t, map[string]string{"docker": `dest=""; for a; do case "$a" in type=local,dest=*) dest=${a#type=local,dest=};; esac; done
[ -n "$dest" ] && cp -r ` + src + `/bin ` + src + `/qemu "$dest"/; exit 0`})
	put(t, filepath.Join(dir, "qemu/Dockerfile"), "FROM x", 0o644)
	if _, stderr, status := verb(t, "build", "qemu"); status != 0 {
		t.Fatalf("exit %d: %s", status, stderr)
	}
	w, _ := open()
	q, _ := w.pins.Get("qemu")
	if got := read(t, os.Getenv("GITHUB_OUTPUT")); got != "qemu_version="+q.Version+"\n" {
		t.Errorf("the step's outputs are %q", got)
	}
	if got := read(t, os.Getenv("GITHUB_STEP_SUMMARY")); !strings.HasPrefix(got, "qemu sha256: ") {
		t.Errorf("the run's summary is %q", got)
	}
}

func TestFetchIsThePublishedQEMU(t *testing.T) {
	checkout(t)
	src := qemuSource(t)
	calls := fakes(t, map[string]string{"docker": `case "$1" in create) echo cid;; cp) f=${2#cid:}; case "$f" in /usr/local/bin/*) cp ` + src + `/bin/${f##*/} "$3";; *) cp -r ` + src + `/qemu "$3";; esac;; esac`})
	if _, stderr, status := verb(t, "fetch", "qemu"); status != 0 || !strings.Contains(stderr, "✓ qemu, fetched") {
		t.Fatalf("exit %d: %s", status, stderr)
	}
	if !strings.Contains(read(t, calls), "docker pull --quiet --platform linux/amd64 "+build.PublishedQEMU+":") {
		t.Errorf("docker ran %q", read(t, calls))
	}
	if _, _, status := verb(t, "fetch", "kernel"); status == 0 {
		t.Error("fetch took what it cannot fetch")
	}
	fakes(t, map[string]string{"docker": "exit 1"})
	if _, _, status := verb(t, "fetch", "qemu"); status != 2 {
		t.Errorf("a fetch that failed exited %d", status)
	}
}

func TestPublishIsWhatFetchPulls(t *testing.T) {
	checkout(t)
	calls := fakes(t, map[string]string{"docker": ""})
	t.Setenv("GITHUB_REPOSITORY", "o/r")
	if _, stderr, status := verb(t, "publish", "qemu"); status != 0 {
		t.Fatalf("exit %d: %s", status, stderr)
	}
	got := strings.Split(strings.TrimSpace(read(t, calls)), "\n")
	if len(got) != 1 || !strings.Contains(got[0], "--tag "+build.PublishedQEMU+":") {
		t.Errorf("docker ran %q", got)
	}
	fakes(t, map[string]string{"docker": "exit 1"})
	if _, _, status := verb(t, "publish", "qemu"); status != 2 {
		t.Errorf("a push that failed exited %d", status)
	}
}

func TestVerifySaysWhatIsMissingAndAsksQEMUForTheArguments(t *testing.T) {
	dir := checkout(t)
	_, stderr, status := verb(t, "verify", "qemu", "kernel")
	if status != 1 || !strings.Contains(stderr, "qemu: missing") || !strings.Contains(stderr, "kernel: reading "+filepath.Join(dir, "_output/kernel/vmlinux")) {
		t.Errorf("verify of nothing built: exit %d, %q", status, stderr)
	}
	if _, stderr, status := verb(t, "verify"); status != 1 || !strings.Contains(stderr, "image: missing") {
		t.Errorf("verify of every part: exit %d, %q", status, stderr)
	}
	if _, stderr, status := verb(t, "verify", "args"); status != 2 || !strings.Contains(stderr, "fetch qemu") {
		t.Errorf("args with no QEMU: exit %d, %q", status, stderr)
	}
	put(t, filepath.Join(dir, "_output/bin/qemu-system-x86_64-tcg"), "", 0o755)
	calls := fakes(t, map[string]string{"go": `echo "SPIN_MACHINE_OUTPUT=$SPIN_MACHINE_OUTPUT" >> ` + filepath.Join(dir, "env")})
	t.Setenv("SPIN_MACHINE_OUTPUT", "before")
	if _, stderr, status := verb(t, "verify", "args"); status != 0 {
		t.Fatalf("args: exit %d, %q", status, stderr)
	}
	if got := read(t, calls); got != "go test ./machine -run TestQEMUAcceptsEveryArgument|TestAChainOverDescriptors|TestEachQEMUPatchDoesItsJob -count=1 -v\n" {
		t.Errorf("go ran %q", got)
	}
	if read(t, filepath.Join(dir, "env")) != "SPIN_MACHINE_OUTPUT="+filepath.Join(dir, "_output")+"\n" || os.Getenv("SPIN_MACHINE_OUTPUT") != "before" {
		t.Errorf("the test was not pointed at _output, or the setting outlived it: %q", read(t, filepath.Join(dir, "env")))
	}
	_ = os.Unsetenv("SPIN_MACHINE_OUTPUT")
	_, _, _ = verb(t, "verify", "args")
	if _, set := os.LookupEnv("SPIN_MACHINE_OUTPUT"); set {
		t.Error("a setting that was not there was left behind")
	}
	fakes(t, map[string]string{"go": "exit 1"})
	if _, _, status := verb(t, "verify", "args"); status != 1 {
		t.Errorf("a QEMU that refuses an argument exited %d", status)
	}
	if _, _, status := verb(t, "verify", "nope"); status == 0 {
		t.Error("verify took a part that is not one")
	}
}

func TestChangedSaysWhetherAPartBuilds(t *testing.T) {
	dir := checkout(t)
	// A part's own path and one the workflow adds.
	stdout, _, status := verb(t, "changed", "--part", "e2fsprogs", "go.mod")
	if status != 0 || stdout != "build=true\n" || read(t, os.Getenv("GITHUB_OUTPUT")) != "build=true\n" {
		t.Errorf("no base: exit %d, %q, %q", status, stdout, read(t, os.Getenv("GITHUB_OUTPUT")))
	}
	if _, stderr, status := verb(t, "changed", "e2fsprogs"); status != 2 || !strings.Contains(stderr, "--part") {
		t.Errorf("no part: exit %d, %q", status, stderr)
	}
	if _, stderr, status := verb(t, "changed", "--part", "nope"); status != 2 || !strings.Contains(stderr, "nope") {
		t.Errorf("a part that is not one: exit %d, %q", status, stderr)
	}
	if _, _, status := verb(t, "changed", "--pins", "e2fsprogs", "go.mod"); status == 0 {
		t.Error("--pins, which internal/build's parts replaced, was taken")
	}

	// A part's pins and paths are internal/build's, with those of the parts it is made with: a
	// bump of a package only the image installs, and a change to the e2fsprogs the image is made
	// with, each reach the image and not the kernel.
	gitRepo(t, dir)
	base := strings.TrimSpace(gitOut(t, dir, "rev-parse", "HEAD"))
	changes := map[string]func(){
		"docker-ce bumped": func() {
			raw := read(t, filepath.Join(dir, "versions.yaml"))
			before, entry, _ := strings.Cut(raw, "- name: docker-ce\n")
			pin, rest, _ := strings.Cut(entry, "  pin: ")
			entry = pin + "  pin: " + strings.Repeat("0", 64) + rest[64:]
			put(t, filepath.Join(dir, "versions.yaml"), before+"- name: docker-ce\n"+entry, 0o644)
		},
		"e2fsprogs changed": func() { put(t, filepath.Join(dir, "e2fsprogs", "Dockerfile"), "x\n", 0o644) },
	}
	for name, change := range changes {
		gitOut(t, dir, "reset", "-q", "--hard", base)
		change()
		gitOut(t, dir, "add", "-A")
		gitOut(t, dir, "-c", "user.name=t", "-c", "user.email=t@t", "commit", "-q", "-m", name)
		for part, want := range map[string]string{"image": "build=true\n", "kernel": "build=false\n"} {
			if stdout, stderr, status := verb(t, "changed", "--base", base, "--part", part); status != 0 || stdout != want {
				t.Errorf("%s, --part %s: exit %d, %q, %q", name, part, status, stdout, stderr)
			}
		}
	}
}

// gitOut runs git in dir and is its output.
func gitOut(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v: %s", args, err, out)
	}
	return string(out)
}

// gitRepo makes dir a repository with one commit, tagged with tags.
func gitRepo(t *testing.T, dir string, tags ...string) {
	t.Helper()
	run := func(args ...string) {
		cmd := exec.Command("git", args...)
		cmd.Dir = dir
		cmd.Env = append(os.Environ(), "GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@t", "GIT_COMMITTER_NAME=t", "GIT_COMMITTER_EMAIL=t@t",
			"GIT_COMMITTER_DATE=1763510400 +0000", "GIT_AUTHOR_DATE=1763510400 +0000")
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v: %s", args, err, out)
		}
	}
	run("init", "-q")
	run("add", "-A")
	run("commit", "-q", "-m", "c")
	for _, tag := range tags {
		run("tag", tag)
	}
}

func TestReleaseVersionIsGivenOrTheNextOfToday(t *testing.T) {
	dir := checkout(t)
	gitRepo(t, dir, "v20200101.01")
	stdout, stderr, status := verb(t, "release", "version", "--given", "v20261119.05")
	if status != 0 || stdout != "v20261119.05\n" || !strings.Contains(stderr, "given by the caller") {
		t.Errorf("given: exit %d, %q, %q", status, stdout, stderr)
	}
	if read(t, os.Getenv("GITHUB_OUTPUT")) != "version=v20261119.05\n" {
		t.Errorf("the step's outputs are %q", read(t, os.Getenv("GITHUB_OUTPUT")))
	}
	if stdout, _, status := verb(t, "release", "version"); status != 0 || !strings.HasSuffix(stdout, ".01\n") {
		t.Errorf("today's first: exit %d, %q", status, stdout)
	}
	if _, _, status := verb(t, "release", "version", "--given", "v1; rm"); status != 2 {
		t.Errorf("a version that is not one exited %d", status)
	}
}

// packed lays out a built _output, for release pack.
func packed(t *testing.T, dir string) string {
	t.Helper()
	out := filepath.Join(dir, "_output")
	for _, f := range []string{"LICENSE", "NOTICE", "qemu/qboot/COPYING", "qemu/qboot/a.patch", "qemu/swtpm/a.patch", "qemu/patches/0001-a.patch", "image/openssh/a.patch", "image/systemd/s.patch", "seal/bpf/seal.bpf.c"} {
		put(t, filepath.Join(dir, f), f, 0o644)
	}
	for _, b := range append(append([]string{build.SWTPMBinary, build.PasstBinary}, build.QEMUBinaries...), build.E2fsprogsBinaries...) {
		put(t, filepath.Join(out, "bin", b), b, 0o755)
	}
	b, err := os.ReadFile(spinMachine)
	if err != nil {
		t.Fatal(err)
	}
	put(t, filepath.Join(out, "bin", "spin-machine"), string(b), 0o755)
	goModule(t, dir)
	for _, f := range build.Firmware {
		put(t, filepath.Join(out, "qemu", f), f, 0o644)
	}
	for _, f := range []string{"e2fsprogs/mke2fs.conf", "kernel/kernel-config", "kernel/sources", "qemu/sources",
		"kernel/patches/0001-k.patch", "image/rootfs.qcow2", "licenses.txt"} {
		put(t, filepath.Join(out, f), f, 0o644)
	}
	put(t, filepath.Join(out, "kernel/vmlinux"), string(vmlinuxFixture()), 0o644)
	v, err := versions.Load(versions.File) // checkout's copy, in the working directory
	if err != nil {
		t.Fatal(err)
	}
	// shirudo as its build leaves it: a static binary naming its commit, its licences and packages.
	sh, err := v.Get("shirudo")
	if err != nil {
		t.Fatal(err)
	}
	put(t, filepath.Join(out, build.ShirudoBinary), string(staticELF())+"shirudo "+sh.Pin[:7], 0o755)
	put(t, filepath.Join(out, build.ShirudoRuntime), string(staticELF())+"shirudo "+sh.Pin[:7], 0o755)
	put(t, filepath.Join(out, build.ShirudoLicenses), "shirudo's licences", 0o644)
	put(t, filepath.Join(out, build.ShirudoPackages), "libc6-dev 2.43-2ubuntu2.7 amd64\n", 0o644)
	// And its operator half: shirudo-build as static as shirudo, the pinned clang, the install and
	// the packages it installs.
	llvm, err := v.Get("llvm")
	if err != nil {
		t.Fatal(err)
	}
	op := func(p string) string { return filepath.Join(out, build.ShirudoOperator, p) }
	put(t, op(build.ShirudoBuild), string(staticELF())+"shirudo-build "+sh.Pin[:7], 0o755)
	// A clang that names its version, as it is read and not run, and the objects the part compiles.
	put(t, op(build.ShirudoClang), "clang version "+llvm.Version+"\x00", 0o755)
	put(t, filepath.Join(out, build.ShirudoObjects, "af-alg-block.o"), string(elftest.Object()), 0o644)
	put(t, filepath.Join(out, build.ShirudoObjects, "spin-seal.o"), string(elftest.Object()), 0o644)
	put(t, op("libexec/shirudo/llvm/bin/llvm-objcopy"), "llvm-objcopy", 0o755)
	put(t, op("libexec/shirudo/gen-initrd/shirudo-gen-initrd"), "#!/bin/sh\n", 0o755)
	put(t, filepath.Join(out, build.ShirudoSigning, "shirudo-build"), string(staticELF())+"shirudo-build "+sh.Pin[:7], 0o755)
	for _, f := range []string{"shirudo-gen-image", "shirudo-gen-runtime", "shirudo-gen-verity", "common.sh", "shirudo-runtime-elf"} {
		put(t, filepath.Join(out, build.ShirudoSigning, "gen-image", f), f, 0o755)
	}
	put(t, op("share/shirudo/vmlinux.h"), "struct x;\n", 0o644)
	for _, u := range build.ShirudoRootUnits {
		put(t, filepath.Join(out, build.ShirudoUnits, u), "[Service]\nExecStart=/run/shirudo/runtime/usr/bin/shirudo init\n", 0o644)
	}
	put(t, op("install"), "#!/bin/sh\n", 0o755)
	put(t, op("licenses.txt"), "licences", 0o644)
	put(t, op("debs/Packages"), "Package: dracut-core\n", 0o644)
	put(t, op("debs/wanted"), "dracut-core\n", 0o644)
	put(t, filepath.Join(out, build.ShirudoOperatorPackages), "dracut-core 110-11ubuntu0.1 amd64\n", 0o644)
	// And Docker's packages as dpkg records those versions.yaml pins: release pack refuses an image without them.
	list := "bash 5.2-1 amd64\n"
	for _, e := range v.Entries {
		if file := filepath.Base(e.URL()); strings.HasSuffix(file, ".deb") {
			f := strings.Split(strings.TrimSuffix(file, ".deb"), "_")
			list += f[0] + " " + f[len(f)-2] + " " + f[len(f)-1] + "\n"
		}
	}
	put(t, filepath.Join(out, "packages.txt"), list, 0o644)
	apk := func(only string) string {
		var b strings.Builder
		for _, p := range strings.Split(only, ",") {
			b.WriteString("P:" + p + "\nV:1-r0\nA:x86_64\no:" + p + "\nc:c0ffee\n\n")
		}
		return b.String()
	}
	fakeAlpine(t, v)
	put(t, filepath.Join(out, "sbom/qemu.apk"), apk("glib-static,pcre2-static,libffi-dev,pixman-static,zlib-static,libseccomp-static,libcap-ng-static,liburing-dev,libaio-dev,gettext-static,openssl-libs-static,jemalloc-static,musl-dev,gcc"), 0o644)
	put(t, filepath.Join(out, "sbom/e2fsprogs.apk"), apk("libarchive-static,acl-static,zlib-static,xz-static,zstd-static,bzip2-static,lz4-static,expat-static,openssl-libs-static,musl-dev,gcc"), 0o644)
	return out
}

// fakeAlpine answers, in place of aports and Alpine's distfiles, every APKBUILD with one naming a
// tarball whose licence is a LICENSE, and every tarball with that one: release pack fetches the
// licence texts of the Alpine packages it ships, and a test reaches no network.
func fakeAlpine(t *testing.T, v *versions.Versions) {
	t.Helper()
	var buf bytes.Buffer
	z := gzip.NewWriter(&buf)
	w := tar.NewWriter(z)
	if err := w.WriteHeader(&tar.Header{Name: "p-1/LICENSE", Mode: 0o644, Size: 2}); err != nil {
		t.Fatal(err)
	}
	_, _ = w.Write([]byte("L\n"))
	if err := errors.Join(w.Close(), z.Close()); err != nil {
		t.Fatal(err)
	}
	tarball := buf.Bytes()
	sum := sha512.Sum512(tarball)
	recipe := "pkgver=1\npkgrel=0\nsource=\"p-1.tar.gz::https://example.org/p-1.tar.gz\"\nsha512sums=\"\n" + hex.EncodeToString(sum[:]) + "  p-1.tar.gz\n\"\n"
	series, err := v.Get("alpine")
	if err != nil {
		t.Fatal(err)
	}
	// Only Alpine's own hosts answer, and the upstream does not: what release pack reads is theirs.
	saved := http.DefaultTransport
	t.Cleanup(func() { http.DefaultTransport = saved })
	http.DefaultTransport = roundTrip(func(r *http.Request) (*http.Response, error) {
		var body []byte
		switch {
		case r.URL.Host == "git.alpinelinux.org" && strings.HasPrefix(r.URL.Path, "/aports/plain/main/") && strings.HasSuffix(r.URL.Path, "/APKBUILD"):
			body = []byte(recipe)
		case r.URL.Host == "distfiles.alpinelinux.org" && r.URL.Path == "/distfiles/v"+series.Version+"/p-1.tar.gz":
			body = tarball
		default:
			return &http.Response{StatusCode: http.StatusNotFound, Status: "404 Not Found", Body: http.NoBody, Request: r}, nil
		}
		return &http.Response{StatusCode: http.StatusOK, Status: "200 OK", Body: io.NopCloser(bytes.NewReader(body)), Request: r}, nil
	})
}

type roundTrip func(*http.Request) (*http.Response, error)

func (f roundTrip) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

// release alpine-licenses reads the databases it is named and no other: QEMU's lane has no
// e2fsprogs.apk, and the image lane's database is checked by its own run (#835).
func TestAlpineLicencesReadOnlyTheDatabasesNamed(t *testing.T) {
	dir := checkout(t)
	out := packed(t, dir)
	if err := os.Remove(filepath.Join(out, "sbom/e2fsprogs.apk")); err != nil {
		t.Fatal(err)
	}
	if _, stderr, status := verb(t, "release", "alpine-licenses", "qemu.apk"); status != 0 || !strings.Contains(stderr, "✓ alpine licences: qemu.apk") {
		t.Errorf("qemu.apk alone: exit %d, %q", status, stderr)
	}
	if _, stderr, status := verb(t, "release", "alpine-licenses", "e2fsprogs.apk"); status != 1 || !strings.Contains(stderr, "missing the apk database e2fsprogs.apk") {
		t.Errorf("a database the build did not write: exit %d, %q", status, stderr)
	}
	if _, stderr, status := verb(t, "release", "alpine-licenses"); status != 2 || !strings.Contains(stderr, "requires at least 1 arg") {
		t.Errorf("no database: exit %d, %q", status, stderr)
	}
}

func TestReleasePackPacksWhatOutputHolds(t *testing.T) {
	dir := checkout(t)
	out := packed(t, dir)
	gitRepo(t, dir)
	t.Setenv("SOURCE_DATE_EPOCH", "")
	stdout, stderr, status := verb(t, "release", "pack", "--version", "v20261119.09", "--json")
	if status != 0 {
		t.Fatalf("exit %d: %s", status, stderr)
	}
	var p struct {
		Tarball  string            `json:"tarball"`
		Manifest map[string]string `json:"manifest"`
	}
	if err := json.Unmarshal([]byte(stdout), &p); err != nil || p.Tarball != filepath.Join(out, "release", "spin-machine-v20261119.09-linux-x86_64.tar.gz") ||
		p.Manifest["qemu_sha256"] == "" || len(p.Manifest["source_commit"]) != 40 {
		t.Errorf("--json said %q (%v)", stdout, err)
	}
	// A version from git describe, when none is given: the commit's own name here, untagged.
	if stdout, stderr, status := verb(t, "release", "pack", "--json"); status != 0 || !strings.Contains(stdout, "spin-machine-") {
		t.Errorf("no version: exit %d, %s", status, stderr)
	}
	t.Setenv("SOURCE_DATE_EPOCH", "soon")
	if _, stderr, status := verb(t, "release", "pack", "--version", "v1"); status != 2 || !strings.Contains(stderr, "SOURCE_DATE_EPOCH") {
		t.Errorf("a clock that is not one: exit %d, %q", status, stderr)
	}
	t.Setenv("SOURCE_DATE_EPOCH", "1763510400")
	_ = os.Remove(filepath.Join(out, "image/rootfs.qcow2"))
	if _, stderr, status := verb(t, "release", "pack", "--version", "v1"); status != 2 || !strings.Contains(stderr, "the base image") {
		t.Errorf("a tree with the image missing: exit %d, %q", status, stderr)
	}
}

func TestOutsideARepositoryAPackIsDevAndItsClockTheEpoch(t *testing.T) {
	dir := checkout(t)
	packed(t, dir)
	t.Setenv("SOURCE_DATE_EPOCH", "")
	t.Setenv("GIT_DIR", filepath.Join(dir, "no-repository"))
	stdout, stderr, status := verb(t, "release", "pack", "--json")
	if status != 0 || !strings.Contains(stdout, "spin-machine-dev-linux-x86_64.tar.gz") || !strings.Contains(stdout, `"source_commit": "unknown"`) {
		t.Errorf("no git: exit %d, %q, %s", status, stdout, stderr)
	}
}

// A release builds the kernel first, whose modules it signs before the image installs them.
func TestReleaseBuildsThenPacks(t *testing.T) {
	dir := checkout(t)
	put(t, filepath.Join(dir, "kernel/Dockerfile"), "FROM x", 0o644)
	fakes(t, map[string]string{"docker": "exit 1"})
	if _, stderr, status := verb(t, "release", "--version", "v1"); status != 2 || !strings.Contains(stderr, "building kernel") {
		t.Errorf("a release whose build fails: exit %d, %q", status, stderr)
	}
}

// A release whose tree has no module certificate stops at the kernel: that kernel trusts no key,
// and the modules it would ship load nowhere.
func TestAReleaseWithoutTheModuleCertificateIsRefused(t *testing.T) {
	dir := checkout(t)
	put(t, filepath.Join(dir, "kernel/Dockerfile"), "FROM x", 0o644)
	fakes(t, map[string]string{"docker": kernelDocker(nil, "")})
	if _, stderr, status := verb(t, "release", "--version", "v1"); status != 2 || !strings.Contains(stderr, "reading the module certificate") {
		t.Errorf("no certificate: exit %d, %q", status, stderr)
	}
}

func TestReleaseNotesSayWhatChanged(t *testing.T) {
	dir := checkout(t)
	share := filepath.Join(dir, "_output/release/spin-machine-v2-linux-x86_64/usr/share/spin-stack")
	put(t, filepath.Join(share, "machine.env"), "version=v2\nqemu_sha256=q1\n", 0o644)
	put(t, filepath.Join(share, "bin/qemu-system-x86_64"), "#!/bin/sh\necho '"+machine.Type+" q35'\n", 0o755)
	aMachine(t, share)
	gitRepo(t, dir, "v1")
	// v1.1 was withdrawn: a prerelease, which no consumer has, so not what changed is said against
	// (and no tag here: notes against it would fail).
	fakes(t, map[string]string{"gh": `[ "$1 $2" = "release list" ] || exit 0
case "$*" in *--exclude-pre-releases*) printf 'v2\nv1\n';; *) printf 'v2\nv1.1\nv1\n';; esac`})
	stdout, stderr, status := verb(t, "release", "notes", "--version", "v2")
	if status != 0 {
		t.Fatalf("exit %d: %s", status, stderr)
	}
	for _, want := range []string{"The machine as it stood on this date.", "version=v2\nqemu_sha256=q1\n"} {
		if !strings.Contains(stdout, want) {
			t.Errorf("the notes lack %q:\n%s", want, stdout)
		}
	}
	if strings.Contains(stdout, "The first release") {
		t.Errorf("notes against v1 say there is none:\n%s", stdout)
	}
	if got := read(t, os.Getenv("GITHUB_OUTPUT")); !strings.HasPrefix(got, "notes<<EOF_") {
		t.Errorf("the notes are not on the step's outputs: %q", got)
	}
	fakes(t, map[string]string{"gh": "exit 1"})
	if _, _, status := verb(t, "release", "notes", "--version", "v2"); status != 2 {
		t.Errorf("a listing that failed exited %d: it would announce a first release", status)
	}
	if _, _, status := verb(t, "release", "notes"); status != 2 {
		t.Errorf("no version exited %d", status)
	}
	if _, _, status := verb(t, "release", "notes", "--version", "v9"); status != 2 {
		t.Errorf("a release not packed exited %d", status)
	}
}

func TestProvenanceIsRefusedOutsideAWorkflow(t *testing.T) {
	dir := checkout(t)
	for _, k := range []string{"GITHUB_ACTIONS", "GITHUB_REPOSITORY", "GITHUB_SHA", "GITHUB_SERVER_URL", "GITHUB_WORKFLOW_REF", "GITHUB_RUN_ID"} {
		t.Setenv(k, "")
	}
	if _, stderr, status := verb(t, "release", "provenance", "--version", "v1"); status != 2 || !strings.Contains(stderr, "not a GitHub Actions run") {
		t.Errorf("outside a workflow: exit %d, %q", status, stderr)
	}
	if _, err := os.Stat(filepath.Join(dir, "_output/provenance.json")); err == nil {
		t.Error("provenance was written anyway")
	}
}

// fakeSigstore stands in for Sigstore: each bundle it is asked for holds the SHA-384 of the file it
// is of and what was asked, so a check can say which file and which statement a bundle is.
type fakeSigstore struct {
	asked []string // "<step> <file>", in order
	fail  string   // the step that fails: blob, slsaprovenance1 or cyclonedx
}

func (f *fakeSigstore) File(_ context.Context, path string) (string, error) {
	return f.made("blob", path, path+".sigstore.json", nil)
}

func (f *fakeSigstore) AttestFile(_ context.Context, path string, p sign.Predicate, predicate []byte) (string, error) {
	kind := map[sign.Predicate]string{sign.Provenance: "provenance", sign.SBOM: "cdx"}[p]
	name := map[sign.Predicate]string{sign.Provenance: "slsaprovenance1", sign.SBOM: "cyclonedx"}[p]
	return f.made(name, path, path+"."+kind+".sigstore.json", predicate)
}

func (f *fakeSigstore) made(step, path, bundle string, predicate []byte) (string, error) {
	f.asked = append(f.asked, step+" "+filepath.Base(path))
	if step == f.fail {
		return "", errors.New("Fulcio refused")
	}
	body, err := os.ReadFile(path) //nolint:gosec // the test's own file
	if err != nil {
		return "", err
	}
	sum := sha512.Sum384(body)
	return bundle, os.WriteFile(bundle, []byte(hex.EncodeToString(sum[:])+" "+step+" "+string(predicate)), 0o600)
}

// fakeChecker passes a bundle that holds the sum it is checked over, as sigcheck passes one over
// the bytes signed, and records each.
type fakeChecker struct {
	identity string
	checked  []string
	refuse   bool
}

func (c *fakeChecker) Check(bundle []byte, sum [sha512.Size384]byte) error {
	c.checked = append(c.checked, string(bundle))
	if c.refuse || !strings.HasPrefix(string(bundle), hex.EncodeToString(sum[:])+" ") {
		return errors.New("not what the workflow signed")
	}
	return nil
}

// signing is release sign with s in place of Sigstore and c of the policy.
func signing(t *testing.T, s *fakeSigstore, c *fakeChecker) {
	t.Helper()
	was, wasBy := sigstore, signedBy
	t.Cleanup(func() { sigstore, signedBy = was, wasBy })
	sigstore = func() (signer, error) { return s, nil }
	signedBy = func(workflow, ref string) sigcheck.Checker {
		c.identity = workflow + "@" + ref
		return c
	}
}

const releaseIdentity = "https://github.com/spin-stack/machine/.github/workflows/release.yml@refs/heads/main"

func TestSignChecksEveryBundleAndThatNothingIsLeftUnattested(t *testing.T) {
	dir := checkout(t)
	rel := filepath.Join(dir, "_output/release")
	files := []string{"r.tar.gz", "r.tar.gz.sha256", "machine.env", "r.cdx.json", release.TraceableVmlinux("v1")}
	for _, f := range files {
		put(t, filepath.Join(rel, f), f, 0o644)
	}
	put(t, filepath.Join(dir, "_output/provenance.json"), `{"buildDefinition":{}}`, 0o644)
	s, c := &fakeSigstore{}, &fakeChecker{}
	signing(t, s, c)
	if _, stderr, status := verb(t, "release", "sign", "--identity", releaseIdentity); status != 0 {
		t.Fatalf("exit %d: %s", status, stderr)
	}
	if c.identity != releaseIdentity {
		t.Errorf("bundles checked against %q", c.identity)
	}
	for _, f := range files {
		for _, step := range []string{"blob", "slsaprovenance1"} {
			if !slices.Contains(s.asked, step+" "+f) {
				t.Errorf("%s was not asked of %s: %q", step, f, s.asked)
			}
		}
	}
	if !slices.Contains(s.asked, "cyclonedx r.tar.gz") || len(s.asked) != 2*len(files)+1 {
		t.Errorf("the tarball's SBOM, and nothing else, is attested besides: %q", s.asked)
	}
	if len(c.checked) != len(s.asked) {
		t.Errorf("%d bundles made and %d checked", len(s.asked), len(c.checked))
	}
	if got := read(t, filepath.Join(rel, "r.tar.gz.cdx.sigstore.json")); !strings.HasSuffix(got, " cyclonedx r.cdx.json") {
		t.Errorf("the SBOM attested is not the tarball's: %q", got)
	}
	if got := read(t, filepath.Join(rel, "machine.env.provenance.sigstore.json")); !strings.HasSuffix(got, ` slsaprovenance1 {"buildDefinition":{}}`) {
		t.Errorf("the provenance attested is not release provenance's: %q", got)
	}

	for _, step := range []string{"blob", "slsaprovenance1", "cyclonedx"} {
		signing(t, &fakeSigstore{fail: step}, &fakeChecker{})
		if _, stderr, status := verb(t, "release", "sign", "--identity", releaseIdentity); status != 1 || !strings.Contains(stderr, "Fulcio refused") {
			t.Errorf("a %s that failed: exit %d, %q", step, status, stderr)
		}
	}
	signing(t, &fakeSigstore{}, &fakeChecker{refuse: true})
	if _, stderr, status := verb(t, "release", "sign", "--identity", releaseIdentity); status != 1 || !strings.Contains(stderr, "sign blob: ") {
		t.Errorf("a bundle the identity does not pass: exit %d, %q", status, stderr)
	}
	for _, identity := range []string{"", "me", "@refs/heads/main", releaseIdentity[:strings.Index(releaseIdentity, "@")+1]} {
		if _, _, status := verb(t, "release", "sign", "--identity", identity); status != 2 {
			t.Errorf("identity %q exited %d", identity, status)
		}
	}
	_ = os.Remove(filepath.Join(dir, "_output/provenance.json"))
	if _, stderr, status := verb(t, "release", "sign", "--identity", releaseIdentity); status != 2 || !strings.Contains(stderr, "reading the provenance") {
		t.Errorf("no provenance: exit %d, %q", status, stderr)
	}
}

// Unstubbed, release sign is go-tools' sign as the job, held to sigcheck: outside a job with
// id-token: write it refuses before anything is signed, and a job whose token cannot be had signs
// nothing.
func TestSignIsTheJobsOnSigstoresPublicInstance(t *testing.T) {
	dir := checkout(t)
	put(t, filepath.Join(dir, "_output/release/machine.env"), "machine.env", 0o644)
	put(t, filepath.Join(dir, "_output/provenance.json"), "{}", 0o644)
	t.Setenv("ACTIONS_ID_TOKEN_REQUEST_URL", "")
	t.Setenv("ACTIONS_ID_TOKEN_REQUEST_TOKEN", "")
	if _, stderr, status := verb(t, "release", "sign", "--identity", releaseIdentity); status != 2 || !strings.Contains(stderr, "id-token: write") {
		t.Errorf("outside a job: exit %d, %q", status, stderr)
	}
	closed := httptest.NewServer(http.NotFoundHandler())
	closed.Close()
	t.Setenv("ACTIONS_ID_TOKEN_REQUEST_URL", closed.URL)
	t.Setenv("ACTIONS_ID_TOKEN_REQUEST_TOKEN", "bearer")
	if _, stderr, status := verb(t, "release", "sign", "--identity", releaseIdentity); status != 1 || !strings.Contains(stderr, "sign blob: ") || !strings.Contains(stderr, "identity token") {
		t.Errorf("no token to be had: exit %d, %q", status, stderr)
	}
	if bundles, _ := filepath.Glob(filepath.Join(dir, "_output/release/*.sigstore.json")); len(bundles) != 0 {
		t.Errorf("bundles written with no signature: %q", bundles)
	}
}

// A file that cannot be read, and a tarball with no SBOM beside it, are a release sign cannot finish.
func TestSignNeedsEveryFileAndTheTarballsSBOM(t *testing.T) {
	dir := checkout(t)
	rel := filepath.Join(dir, "_output/release")
	put(t, filepath.Join(dir, "_output/provenance.json"), "{}", 0o644)
	if err := os.MkdirAll(filepath.Join(rel, "machine.env"), 0o755); err != nil {
		t.Fatal(err)
	}
	signing(t, &fakeSigstore{}, &fakeChecker{})
	if _, stderr, status := verb(t, "release", "sign", "--identity", releaseIdentity); status != 2 || !strings.Contains(stderr, "machine.env") {
		t.Errorf("a file that cannot be read: exit %d, %q", status, stderr)
	}
	if err := os.Remove(filepath.Join(rel, "machine.env")); err != nil {
		t.Fatal(err)
	}
	put(t, filepath.Join(rel, "r.tar.gz"), "r.tar.gz", 0o644)
	if _, stderr, status := verb(t, "release", "sign", "--identity", releaseIdentity); status != 2 || !strings.Contains(stderr, "r.cdx.json") {
		t.Errorf("a tarball with no SBOM: exit %d, %q", status, stderr)
	}
}

// A release signed before P-384 is signed again from what it published: its files, the provenance
// its tarball's attestation carries, and its SBOM; every new bundle replaces the old one, and its
// files stay as they are.
func TestResignSignsWhatTheReleasePublishedAgain(t *testing.T) {
	dir := checkout(t)
	pub := t.TempDir()
	tarball := release.Name("v1") + ".tar.gz"
	files := []string{tarball, tarball + ".sha256", "machine.env", release.Name("v1") + ".cdx.json"}
	statement := base64.StdEncoding.EncodeToString([]byte(`{"_type":"https://in-toto.io/Statement/v1","predicate":{"buildDefinition":{"run":1}}}`))
	publish := func() {
		for _, f := range files {
			put(t, filepath.Join(pub, f), f, 0o644)
			put(t, filepath.Join(pub, f+".sigstore.json"), "a P-256 signature by release.yml", 0o644)
		}
		put(t, filepath.Join(pub, tarball+".provenance.sigstore.json"), `{"by":"release.yml","dsseEnvelope":{"payload":"`+statement+`"}}`, 0o644)
	}
	publish()
	programs := map[string]string{
		"gh": `case "$1 $2" in
"release view") ls ` + pub + `;;
"release download") d=""; while [ $# -gt 0 ]; do case "$1" in -D) d=$2;; -p) [ ! -f "` + pub + `/$2" ] || cp "` + pub + `/$2" "$d/";; esac; shift; done;;
"release upload") ;;
esac`,
		// cosign, which takes a bundle only of release.yml's.
		"go": `while [ "$1" != --bundle ]; do shift; done; grep -q release.yml "$2"`,
	}
	with := func(name, body string) map[string]string {
		p := maps.Clone(programs)
		p[name] = body + "\n" + p[name]
		return p
	}
	calls := fakes(t, programs)
	s := &fakeSigstore{}
	signing(t, s, &fakeChecker{})
	if _, stderr, status := verb(t, "release", "resign", "--version", "v1", "--identity", releaseIdentity); status != 0 {
		t.Fatalf("exit %d: %s", status, stderr)
	}
	got := read(t, calls)
	rel := filepath.Join(dir, "_output/release")
	if len(s.asked) != 2*len(files)+1 {
		t.Errorf("not every file was signed again: %q", s.asked)
	}
	for _, f := range files {
		if read(t, filepath.Join(rel, f)) != f {
			t.Errorf("%s is not the one published", f)
		}
	}
	if b := read(t, filepath.Join(rel, "machine.env.provenance.sigstore.json")); !strings.HasSuffix(b, ` slsaprovenance1 {"buildDefinition":{"run":1}}`) {
		t.Errorf("attested with another provenance than the release's: %q", b)
	}
	bundles, _ := filepath.Glob(filepath.Join(rel, "*.sigstore.json"))
	if len(bundles) != 2*len(files)+1 || !strings.Contains(got, "gh release upload v1 -R spin-stack/machine --clobber "+strings.Join(bundles, " ")+"\n") {
		t.Errorf("uploaded %q of\n%s", bundles, got)
	}

	// What GitHub serves today is not what was published: one file or one bundle that release.yml did
	// not sign, and nothing is signed or replaced.
	for what, c := range map[string]struct{ file, body, says string }{
		"a bundle somebody else signed":     {"machine.env.sigstore.json", "a signature of mine", "machine.env's signature is not"},
		"a provenance somebody else signed": {tarball + ".provenance.sigstore.json", `{"dsseEnvelope":{"payload":"` + statement + `"}}`, tarball + "'s provenance is not"},
		"a file added with no bundle":       {"mine.tar.gz", "mine", "mine.tar.gz's signature is not"},
	} {
		publish()
		put(t, filepath.Join(pub, c.file), c.body, 0o644)
		calls := fakes(t, programs)
		s := &fakeSigstore{}
		signing(t, s, &fakeChecker{})
		if _, stderr, status := verb(t, "release", "resign", "--version", "v1", "--identity", releaseIdentity); status != 2 || !strings.Contains(stderr, c.says) {
			t.Errorf("%s: exit %d, %q", what, status, stderr)
		}
		if got := read(t, calls); len(s.asked) != 0 || strings.Contains(got, "release upload") {
			t.Errorf("%s: signed %q, ran\n%s", what, s.asked, got)
		}
		_ = os.Remove(filepath.Join(pub, c.file))
	}
	publish()

	signing(t, &fakeSigstore{}, &fakeChecker{})
	fakes(t, with("gh", `[ "$2" != upload ] || exit 1`))
	if _, _, status := verb(t, "release", "resign", "--version", "v1", "--identity", releaseIdentity); status != 1 {
		t.Errorf("an upload that failed exited %d", status)
	}
	fakes(t, programs)
	put(t, filepath.Join(dir, "a-file"), "", 0o644)
	if _, _, status := verb(t, "--out", filepath.Join(dir, "a-file"), "release", "resign", "--version", "v1", "--identity", releaseIdentity); status != 2 {
		t.Errorf("an output with no room for the release exited %d", status)
	}
	signing(t, &fakeSigstore{fail: "blob"}, &fakeChecker{})
	if _, _, status := verb(t, "release", "resign", "--version", "v1", "--identity", releaseIdentity); status != 1 {
		t.Errorf("a signature that failed exited %d", status)
	}
	fakes(t, map[string]string{"gh": "exit 1"})
	if _, _, status := verb(t, "release", "resign", "--version", "v1", "--identity", releaseIdentity); status != 2 {
		t.Errorf("a release that cannot be listed exited %d", status)
	}
	for _, args := range [][]string{{"--identity", releaseIdentity}, {"--version", "v1"}} {
		if _, _, status := verb(t, append([]string{"release", "resign"}, args...)...); status != 2 {
			t.Errorf("resign %q exited %d", args, status)
		}
	}
}

func TestTagIsThroughTheAPI(t *testing.T) {
	dir := checkout(t)
	gitRepo(t, dir)
	calls := fakes(t, map[string]string{"gh": "echo refs/tags/v1", "git": ""})
	t.Setenv("GITHUB_REPOSITORY", "o/r")
	if _, stderr, status := verb(t, "release", "tag", "--version", "v1"); status != 0 {
		t.Fatalf("exit %d: %s", status, stderr)
	}
	got := read(t, calls)
	if !strings.Contains(got, "gh api repos/o/r/git/refs -f ref=refs/tags/v1 -f sha=") || !strings.Contains(got, "git fetch --quiet origin refs/tags/v1:refs/tags/v1") {
		t.Errorf("ran %q", got)
	}
	fakes(t, map[string]string{"gh": "exit 1"})
	if _, _, status := verb(t, "release", "tag", "--version", "v1"); status != 1 {
		t.Errorf("a tag that exists exited %d", status)
	}
	t.Setenv("GITHUB_REPOSITORY", "")
	if _, _, status := verb(t, "release", "tag", "--version", "v1"); status != 2 {
		t.Errorf("no repository exited %d", status)
	}
}

func TestOSVFindingsAreOneLineEach(t *testing.T) {
	report := `{"results":[{"packages":[{"package":{"name":"curl","version":"8.5"},"vulnerabilities":[{"id":"USN-1","summary":"s"},{"id":"CVE-2"}]},
		{"package":{"name":"curl","version":"8.5"},"vulnerabilities":[{"id":"USN-1","summary":"s"}]}]}]}`
	got, err := OSVFindings(strings.NewReader(report))
	if err != nil || strings.Join(got, "|") != "CVE-2\tcurl@8.5\t|USN-1\tcurl@8.5\ts" {
		t.Errorf("OSVFindings = %q, %v", got, err)
	}
	if _, err := OSVFindings(strings.NewReader("{")); err == nil {
		t.Error("a report that is not JSON was read")
	}
}

// ghRelease is a gh that knows one release and downloads what it is asked for.
const ghRelease = `case "$1 $2" in
"release list") echo v20261119.01;;
"release download") d=""; while [ $# -gt 0 ]; do case "$1" in -D) d=$2;; -p) mkdir -p "$d"; echo "$2" > "$d/$2";; esac; shift; done;;
"issue list") echo '[]';;
"issue create") echo https://x/issues/1;;
esac`

// cosignPasses begins a fake go: release.Signed's go run of cosign says the signature is the
// release's, and the rest of the body is what go does otherwise (osv-scanner).
const cosignPasses = `case "$2" in github.com/sigstore/cosign/*) exit 0;; esac; `

func TestOSVWritesTheFindingsOfTheNewestRelease(t *testing.T) {
	dir := checkout(t)
	report := `{"results":[{"packages":[{"package":{"name":"curl","version":"8.5"},"vulnerabilities":[{"id":"USN-1","summary":"s"}]}]}]}`
	calls := fakes(t, map[string]string{"gh": ghRelease, "go": cosignPasses + "echo '" + report + "'; exit 1"})
	_, stderr, status := verb(t, "osv")
	if status != 0 || !strings.Contains(stderr, "v20261119.01: 1 finding(s)") {
		t.Fatalf("exit %d: %s", status, stderr)
	}
	if got := read(t, filepath.Join(dir, "_output/osv.tsv")); got != "USN-1\tcurl@8.5\ts\n" {
		t.Errorf("osv.tsv holds %q", got)
	}
	if got := read(t, calls); !strings.Contains(got, "/cmd/cosign@") || !strings.Contains(got, "--certificate-identity-regexp "+release.Identity) ||
		!strings.Contains(got, "go run github.com/google/osv-scanner/v2/cmd/osv-scanner@") {
		t.Errorf("ran %q", got)
	}
	if _, stderr, status := verb(t, "osv", "--issues"); status != 0 || !strings.Contains(read(t, calls), "gh issue create") {
		t.Errorf("--issues: exit %d, %s", status, stderr)
	}
	fakes(t, map[string]string{"gh": ghRelease, "go": cosignPasses + "echo '{\"results\":[]}'"})
	if _, _, status := verb(t, "osv"); status != 0 || read(t, filepath.Join(dir, "_output/osv.tsv")) != "" {
		t.Errorf("no findings: exit %d, %q", status, read(t, filepath.Join(dir, "_output/osv.tsv")))
	}
	for name, p := range map[string]map[string]string{
		"gh":     {"gh": "exit 1", "go": cosignPasses + "echo '{}'"},
		"cosign": {"gh": ghRelease, "go": "exit 1"},
		// With a report: the status says it failed, and the report is not read as its findings.
		"osv-scanner": {"gh": ghRelease, "go": cosignPasses + `echo '{"results":[]}'; exit 2`},
		"osv JSON":    {"gh": ghRelease, "go": cosignPasses + "echo nope"},
	} {
		fakes(t, p)
		if _, _, status := verb(t, "osv"); status != 2 {
			t.Errorf("a %s that failed exited %d", name, status)
		}
	}
	fakes(t, map[string]string{"gh": strings.Replace(ghRelease, `"issue list") echo '[]';;`, `"issue list") exit 1;;`, 1), "go": cosignPasses + "echo '" + report + "'"})
	if _, _, status := verb(t, "osv", "--issues"); status != 1 {
		t.Errorf("issues that could not be listed exited %d", status)
	}
}

// cveRecord is one record, as the kernel CNA publishes it: a fix to a.c, in a series after any versions.yaml pins.
const cveRecord = `{"cveMetadata":{"cveId":"CVE-1"},"containers":{"cna":{"title":"t","affected":[{"defaultStatus":"affected","programFiles":["a.c"],"versions":[` +
	`{"version":"6.1","status":"affected"},{"version":"0","lessThan":"6.1","status":"unaffected","versionType":"semver"},` +
	`{"version":"99.0","lessThanOrEqual":"*","status":"unaffected","versionType":"original_commit_for_fix"}]}]}}}`

func TestCVEsJudgeAKernelByWhatItCompiled(t *testing.T) {
	dir := checkout(t)
	put(t, filepath.Join(dir, "_output/kernel/sources"), "a.c\n", 0o644)
	// git clone makes the records' repository; the rest is fetching it again.
	calls := fakes(t, map[string]string{"git": `[ "$1" = clone ] && mkdir -p "$7/.git" "$7/cve/published/2026" && echo '` + cveRecord + `' > "$7/cve/published/2026/CVE-1.json"; exit 0`})
	stdout, stderr, status := verb(t, "cves", "--local")
	if status != 0 || !strings.Contains(stdout, "| Apply") {
		t.Fatalf("exit %d: %q %s", status, stdout, stderr)
	}
	if !strings.Contains(read(t, filepath.Join(dir, "_output/cves/summary.md")), "CVE-1") || !strings.Contains(read(t, os.Getenv("GITHUB_STEP_SUMMARY")), "CVE-1") {
		t.Error("the summary was not kept")
	}
	if got := read(t, calls); !strings.Contains(got, "git clone -q --depth 1 --sparse https://git.kernel.org/pub/scm/linux/security/vulns.git") ||
		!strings.Contains(got, "sparse-checkout set cve/published") || !strings.Contains(got, "reset -q --hard FETCH_HEAD") {
		t.Errorf("git ran %q", got)
	}
	_, _, _ = verb(t, "cves", "--local")
	if strings.Count(read(t, calls), "git clone") != 1 {
		t.Error("records already there were cloned again")
	}
	_ = os.Remove(filepath.Join(dir, "_output/kernel/sources"))
	if _, _, status := verb(t, "cves", "--local"); status != 1 {
		t.Errorf("no sources list exited %d", status)
	}
	for _, step := range []string{"clone", "sparse-checkout", "fetch", "reset"} {
		_ = os.RemoveAll(filepath.Join(dir, "_output/cves"))
		fakes(t, map[string]string{"git": `for a; do [ "$a" = ` + step + ` ] && exit 1; done; [ "$1" = clone ] && mkdir -p "$7/.git"; exit 0`})
		if _, _, status := verb(t, "cves", "--local"); status == 0 {
			t.Errorf("a git %s that failed passed", step)
		}
	}
}

// qemuGit is git as qemu-cves runs it: a clone that makes the repository, and a log of upstream's
// branch with one fix naming a CVE in virtio-blk, which no version's tag contains.
const qemuGit = `case "$*" in
clone*) mkdir -p "$7/.git";;
*origin/master) printf '\000aaaa\001virtio-blk: fix (CVE-2026-1001)\n\001\n\nhw/block/virtio-blk.c\n';;
esac`

func TestQEMUCVEsJudgeAQEMUByWhatItLinked(t *testing.T) {
	dir := checkout(t)
	w, _ := open()
	pinned, _ := w.pins.Get("qemu")
	put(t, filepath.Join(dir, "_output/qemu/sources"), "hw/block/virtio-blk.c\n", 0o644)
	calls := fakes(t, map[string]string{"git": qemuGit})
	stdout, stderr, status := verb(t, "qemu-cves", "--local")
	if status != 0 || !strings.Contains(stdout, "| Apply: in code it links, fixed upstream after "+pinned.Version+" | 1 |") {
		t.Fatalf("exit %d: %q %s", status, stdout, stderr)
	}
	if !strings.Contains(read(t, filepath.Join(dir, "_output/qemu-cves/summary.md")), "CVE-2026-1001") || !strings.Contains(read(t, os.Getenv("GITHUB_STEP_SUMMARY")), "CVE-2026-1001") {
		t.Error("the summary was not kept")
	}
	got := read(t, calls)
	for _, want := range []string{
		"git clone -q --filter=blob:none --no-checkout --shallow-since=2023-01-01 https://gitlab.com/qemu-project/qemu.git",
		"log --no-merges --since=2023-01-01 -i -E --grep=CVE-[0-9]{4}-[0-9]{4,} --format=%x00%H%x01%B%x01 --name-only origin/master",
		"--format=%H v" + pinned.Version,
	} {
		if !strings.Contains(got, want) {
			t.Errorf("git ran %q, without %q", got, want)
		}
	}
	_, _, _ = verb(t, "qemu-cves", "--local")
	if got := read(t, calls); strings.Count(got, "git clone") != 1 || !strings.Contains(got, "fetch -q --tags origin") {
		t.Errorf("a history already there was not fetched again: %q", got)
	}
	_ = os.Remove(filepath.Join(dir, "_output/qemu/sources"))
	if _, _, status := verb(t, "qemu-cves", "--local"); status != 1 {
		t.Errorf("no sources list exited %d", status)
	}
	put(t, filepath.Join(dir, "_output/qemu/sources"), "hw/block/virtio-blk.c\n", 0o644)
	for _, step := range []string{"clone", "fetch", "origin/master", "v" + pinned.Version} {
		_ = os.RemoveAll(filepath.Join(dir, "_output/qemu-cves"))
		if step != "clone" {
			put(t, filepath.Join(dir, "_output/qemu-cves/qemu/.git/HEAD"), "", 0o644)
		}
		fakes(t, map[string]string{"git": `for a; do [ "$a" = ` + step + ` ] && exit 1; done; ` + qemuGit})
		if _, _, status := verb(t, "qemu-cves", "--local"); status != 2 {
			t.Errorf("a git %s that failed exited %d", step, status)
		}
	}
}

func TestQEMUCVEsOfAReleaseAreOfItsSignedTarball(t *testing.T) {
	checkout(t)
	tar := t.TempDir()
	share := filepath.Join(tar, "spin-machine-v20261119.01-linux-x86_64/usr/share/spin-stack")
	put(t, filepath.Join(share, "machine.env"), "qemu_version=11.1.0\n", 0o644)
	put(t, filepath.Join(share, "qemu/sources"), "hw/block/virtio-blk.c\n", 0o644)
	tarball := filepath.Join(t.TempDir(), "spin-machine-v20261119.01-linux-x86_64.tar.gz")
	if out, err := exec.Command("tar", "-czf", tarball, "-C", tar, "spin-machine-v20261119.01-linux-x86_64").CombinedOutput(); err != nil {
		t.Fatalf("%v: %s", err, out)
	}
	sum, _ := build.FileSHA256(tarball)
	gh := `case "$1 $2" in
"release list") echo v20261119.01;;
"release download") d=""; while [ $# -gt 0 ]; do [ "$1" = -D ] && d=$2; shift; done; mkdir -p "$d"
  cp ` + tarball + ` "$d"/; echo "SUM  spin-machine-v20261119.01-linux-x86_64.tar.gz" > "$d/spin-machine-v20261119.01-linux-x86_64.tar.gz.sha256";;
esac`
	calls := fakes(t, map[string]string{"gh": strings.Replace(gh, "SUM", sum, 1), "go": "", "git": qemuGit})
	stdout, stderr, status := verb(t, "qemu-cves")
	if status != 0 || !strings.Contains(stdout, "after 11.1.0 | 1 |") {
		t.Fatalf("exit %d: %q %s", status, stdout, stderr)
	}
	if !strings.Contains(read(t, calls), "--format=%H v11.1.0") {
		t.Error("the release's QEMU version was not the one judged")
	}
	fakes(t, map[string]string{"gh": "exit 1", "git": qemuGit})
	if _, _, status := verb(t, "qemu-cves"); status != 2 {
		t.Errorf("no release exited %d", status)
	}
}

func TestCVEsOfAReleaseAreOfItsSignedTarball(t *testing.T) {
	dir := checkout(t)
	tar := t.TempDir()
	share := filepath.Join(tar, "spin-machine-v20261119.01-linux-x86_64/usr/share/spin-stack")
	put(t, filepath.Join(share, "machine.env"), "kernel_version=7.3.3\n", 0o644)
	put(t, filepath.Join(share, "kernel/sources"), "a.c\n", 0o644)
	tarball := filepath.Join(t.TempDir(), "spin-machine-v20261119.01-linux-x86_64.tar.gz")
	if out, err := exec.Command("tar", "-czf", tarball, "-C", tar, "spin-machine-v20261119.01-linux-x86_64").CombinedOutput(); err != nil {
		t.Fatalf("%v: %s", err, out)
	}
	sum, _ := build.FileSHA256(tarball)
	gh := `case "$1 $2" in
"release list") echo v20261119.01;;
"release download") d=""; while [ $# -gt 0 ]; do [ "$1" = -D ] && d=$2; shift; done; mkdir -p "$d"
  cp ` + tarball + ` "$d"/; echo "SUM  spin-machine-v20261119.01-linux-x86_64.tar.gz" > "$d/spin-machine-v20261119.01-linux-x86_64.tar.gz.sha256";;
esac`
	records := `[ "$1" = clone ] && mkdir -p "$7/.git" "$7/cve/published/2026" && echo '` + cveRecord + `' > "$7/cve/published/2026/CVE-1.json"; exit 0`
	fakes(t, map[string]string{"gh": strings.Replace(gh, "SUM", sum, 1), "go": "", "git": records})
	stdout, stderr, status := verb(t, "cves")
	if status != 0 || !strings.Contains(stdout, "| Apply") {
		t.Fatalf("exit %d: %q %s", status, stdout, stderr)
	}
	if !strings.Contains(read(t, filepath.Join(dir, "_output/cves/summary.md")), "7.3.3") {
		t.Error("the release's kernel version was not the one judged")
	}
	fakes(t, map[string]string{"gh": strings.Replace(gh, "SUM", sum, 1), "go": "exit 1", "git": records})
	if _, stderr, status := verb(t, "cves"); status != 2 || !strings.Contains(stderr, "signature") {
		t.Errorf("a tarball not signed by the release: exit %d, %q", status, stderr)
	}
	fakes(t, map[string]string{"gh": "exit 1", "git": records})
	if _, _, status := verb(t, "cves"); status != 2 {
		t.Errorf("no release exited %d", status)
	}
	// A manifest from before kernel_version names no kernel to judge.
	put(t, filepath.Join(share, "machine.env"), "qemu_version=11.1.2\n", 0o644)
	if out, err := exec.Command("tar", "-czf", tarball, "-C", tar, "spin-machine-v20261119.01-linux-x86_64").CombinedOutput(); err != nil {
		t.Fatalf("%v: %s", err, out)
	}
	sum, _ = build.FileSHA256(tarball)
	fakes(t, map[string]string{"gh": strings.Replace(gh, "SUM", sum, 1), "go": "", "git": records})
	if _, stderr, status := verb(t, "cves"); status != 2 || !strings.Contains(stderr, "names no kernel_version") {
		t.Errorf("a release with no kernel version: exit %d, %q", status, stderr)
	}
	// A release from before kernel/Dockerfile wrote the sources list has none to judge by.
	_ = os.Remove(filepath.Join(share, "kernel/sources"))
	if out, err := exec.Command("tar", "-czf", tarball, "-C", tar, "spin-machine-v20261119.01-linux-x86_64").CombinedOutput(); err != nil {
		t.Fatalf("%v: %s", err, out)
	}
	sum, _ = build.FileSHA256(tarball)
	fakes(t, map[string]string{"gh": strings.Replace(gh, "SUM", sum, 1), "go": "", "git": records})
	if _, stderr, status := verb(t, "cves"); status != 2 || !strings.Contains(stderr, "carries no kernel/sources") {
		t.Errorf("a release with no sources list: exit %d, %q", status, stderr)
	}
}

func TestOutdatedAndBumpAreGoToolsVersions(t *testing.T) {
	checkout(t)
	calls := fakes(t, map[string]string{"versions": `[ "$1" = check ] && exit 1; exit 0`})
	if _, _, status := verb(t, "outdated"); status != 1 {
		t.Errorf("a pin behind exited %d", status)
	}
	if _, _, status := verb(t, "bump", "kernel", "7.3.9"); status != 0 {
		t.Errorf("a bump exited %d", status)
	}
	if got := read(t, calls); got != "versions check\nversions bump -by "+bumpedBy+" kernel 7.3.9\n" {
		t.Errorf("versions ran %q", got)
	}
	for _, args := range [][]string{{}, {"kernel", "7.3.9", "extra"}} {
		if _, _, status := verb(t, append([]string{"bump"}, args...)...); status == 0 {
			t.Errorf("a bump of %q ran", args)
		}
	}
	fakes(t, map[string]string{"versions": "exit 1"})
	if _, _, status := verb(t, "bump", "kernel"); status != 1 {
		t.Errorf("a bump that failed exited %d", status)
	}
	// Outside Task, where go-tools' commands are not on PATH, the verb names the task that has them.
	t.Setenv("PATH", t.TempDir())
	if _, stderr, status := verb(t, "bump", "kernel"); status != 2 || !strings.Contains(stderr, "run task dev -- bump") {
		t.Errorf("no versions on PATH: exit %d, %q", status, stderr)
	}
}

func TestAQEMUBumpSaysWhatNewerTypesChange(t *testing.T) {
	dir := checkout(t)
	w, _ := open()
	q, _ := w.pins.Get("qemu")
	src := t.TempDir()
	put(t, filepath.Join(src, "qemu-"+q.Version, "hw/core/machine.c"), "GlobalProperty hw_compat_99_0[] = {};\n", 0o644)
	put(t, filepath.Join(src, "qemu-"+q.Version, "hw/i386/pc.c"), "GlobalProperty pc_compat_99_0[] = {};\n", 0o644)
	tarball := filepath.Join(t.TempDir(), "q.tar.xz")
	if out, err := exec.Command("tar", "-cJf", tarball, "-C", src, "qemu-"+q.Version).CombinedOutput(); err != nil {
		t.Fatalf("%v: %s", err, out)
	}
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { http.ServeFile(w, r, tarball) }))
	t.Cleanup(srv.Close)
	// The server's certificate trusted, as QEMU's download server's is.
	saved := http.DefaultTransport
	http.DefaultTransport = srv.Client().Transport
	t.Cleanup(func() { http.DefaultTransport = saved })
	raw := strings.Replace(read(t, filepath.Join(dir, "versions.yaml")), q.Source, srv.URL+"/qemu-{version}.tar.xz", 1)
	put(t, filepath.Join(dir, "versions.yaml"), raw, 0o644)
	fakes(t, map[string]string{"versions": ""})
	// The pin is the real QEMU's, so this tarball does not have its sha256: refused.
	if _, stderr, status := verb(t, "bump", "qemu"); status != 2 || !strings.Contains(stderr, "is not what versions.yaml pins") {
		t.Errorf("a source not the pin's: exit %d, %q", status, stderr)
	}
	sum, _ := build.FileSHA256(tarball)
	put(t, filepath.Join(dir, "versions.yaml"), strings.Replace(raw, q.Pin, sum, 1), 0o644)
	if stdout, stderr, status := verb(t, "bump", "qemu"); status != 0 || !strings.Contains(stdout, "is the newest type in this QEMU") {
		t.Errorf("a QEMU with nothing newer: exit %d, %q %s", status, stdout, stderr)
	}
}

// carriedNote is what a kernel patch carried from shirudo says.
const carriedNote = "[ spin-stack/machine: from shirudo's testing/kernel/patches. ]\n"

func shirudoPatch(added, note string) string {
	return "From: A <a@example.com>\nSubject: [PATCH] tpm: a\n\nWhy.\n" + note +
		"---\ndiff --git a/f.c b/f.c\n--- a/f.c\n+++ b/f.c\n@@ -1,1 +1,2 @@\n c\n+" + added + "\n"
}

// shirudoUpstream is a shirudo whose one kernel patch adds x;, which dir carries adding carried. It
// answers its commit, and git fetches it where versions.yaml names shirudo's repository.
func shirudoUpstream(t *testing.T, dir, carried string) string {
	t.Helper()
	upstream := t.TempDir()
	git := func(args ...string) string {
		t.Helper()
		out, err := exec.Command("git", append([]string{"-C", upstream, "-c", "user.name=t", "-c", "user.email=t@t"}, args...)...).CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v: %s", args, err, out)
		}
		return strings.TrimSpace(string(out))
	}
	git("init", "-q")
	git("config", "uploadpack.allowAnySHA1InWant", "true")
	put(t, filepath.Join(upstream, "kernel/patches/0020-a.patch"), shirudoPatch("x;", ""), 0o644)
	git("add", "-A")
	git("commit", "-qm", "patches")
	w, _ := open()
	e, _ := w.pins.Get("shirudo")
	t.Setenv("GIT_CONFIG_COUNT", "1")
	t.Setenv("GIT_CONFIG_KEY_0", "url."+upstream+".insteadOf")
	t.Setenv("GIT_CONFIG_VALUE_0", e.Source)
	put(t, filepath.Join(dir, "kernel/patches/0027-a.patch"), shirudoPatch(carried, carriedNote), 0o644)
	return git("rev-parse", "HEAD")
}

// A shirudo bump reads shirudo's patches at the pin it moved to and fails on a carried one whose
// change upstream does not have.
func TestAShirudoBumpComparesTheCarriedPatches(t *testing.T) {
	dir := checkout(t)
	raw := read(t, filepath.Join(dir, "versions.yaml"))
	w, _ := open()
	e, _ := w.pins.Get("shirudo")
	at := shirudoUpstream(t, dir, "x;")
	put(t, filepath.Join(dir, "versions.yaml"), strings.Replace(raw, e.Pin, at, 1), 0o644)
	fakes(t, map[string]string{"versions": ""})
	if stdout, stderr, status := verb(t, "bump", "shirudo"); status != 0 || !strings.Contains(stdout, "0027-a.patch: as shirudo's 0020-a.patch") {
		t.Errorf("the change upstream has: exit %d, %q %s", status, stdout, stderr)
	}
	put(t, filepath.Join(dir, "kernel/patches/0027-a.patch"), shirudoPatch("y;", carriedNote), 0o644)
	if _, stderr, status := verb(t, "bump", "shirudo"); status != 2 || !strings.Contains(stderr, "0027-a.patch: shirudo's 0020-a.patch changes it") {
		t.Errorf("a change upstream does not have: exit %d, %q", status, stderr)
	}
}

func TestRefreshProposesThroughVersionsOrTheBuilders(t *testing.T) {
	checkout(t)
	calls := fakes(t, map[string]string{"versions": ""})
	for _, what := range []string{"kernel", "systemd", "openssh"} {
		if _, _, status := verb(t, "refresh", what); status != 0 {
			t.Errorf("refresh %s exited %d", what, status)
		}
	}
	if got := read(t, calls); got != "versions refresh -propose -label kernel kernel\nversions refresh -propose -label systemd systemd-source\nversions refresh -propose -label openssh openssh-source\n" {
		t.Errorf("versions ran %q", got)
	}
	if _, _, status := verb(t, "refresh", "nope"); status == 0 {
		t.Error("refresh took what it does not refresh")
	}
}

// shirudo moves to its branch's commit in a pull request a person reads and merges, once a commit;
// one whose kernel patches moved says which, and fails.
func TestRefreshShirudoProposesABumpForAPersonToMerge(t *testing.T) {
	for _, tc := range []struct {
		name, carried, says string
		status              int
		moved               bool
	}{
		{"as carried", "x;", "https://x/pull/8", 0, false},
		{"a patch moved", "y;", "0027-a.patch: shirudo's 0020-a.patch changes it", 2, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := builderCheckout(t)
			to := shirudoUpstream(t, dir, tc.carried)
			for _, args := range [][]string{{"add", "-A"}, {"commit", "-qm", "carried"}} {
				if out, err := exec.Command("git", append([]string{"-C", dir}, args...)...).CombinedOutput(); err != nil {
					t.Fatalf("git %v: %v: %s", args, err, out)
				}
			}
			w, _ := open()
			e, _ := w.pins.Get("shirudo")
			calls := fakes(t, map[string]string{
				"versions": "sed -i s/" + e.Pin + "/" + to + "/ versions.yaml",
				"gh":       `case "$1 $2" in "pr create") echo https://x/pull/8;; "pr list") echo 7;; esac`,
			})
			_, stderr, status := verb(t, "refresh", "shirudo")
			if status != tc.status || !strings.Contains(stderr, tc.says) {
				t.Fatalf("exit %d: %s", status, stderr)
			}
			got := read(t, calls)
			for _, want := range []string{
				"versions bump -by spin-machine-dev bump shirudo",
				"gh pr create --base main --head refresh/shirudo-" + to[:12] + " --title versions: shirudo " + to[:9] + " --body ",
				"Read before merging, since no check does: ", "/compare/" + e.Pin + "..." + to,
				"gh pr close 7 --delete-branch --comment Superseded by https://x/pull/8.",
			} {
				if !strings.Contains(got, want) {
					t.Errorf("ran %q, without %q", got, want)
				}
			}
			if strings.Contains(got, "gh pr merge") {
				t.Errorf("merged what nobody read: %q", got)
			}
			if tc.moved != strings.Contains(got, "To carry or decline first:") {
				t.Errorf("the pull request says %q", got)
			}
			if out, err := exec.Command("git", "-C", dir, "checkout", "-q", "main").CombinedOutput(); err != nil {
				t.Fatalf("%v: %s", err, out)
			}
			if _, stderr, status := verb(t, "refresh", "shirudo"); status != 0 || !strings.Contains(stderr, "was proposed already") {
				t.Errorf("the same commit again: exit %d, %q", status, stderr)
			}
			if w, _ := open(); w.pins != nil {
				if left, _ := w.pins.Get("shirudo"); left.Pin != e.Pin {
					t.Errorf("the checkout was left at %s", left.Pin)
				}
			}
		})
	}
}

func TestRefreshShirudoProposesNothingWhenCurrent(t *testing.T) {
	checkout(t)
	calls := fakes(t, map[string]string{"versions": "", "gh": ""})
	if _, stderr, status := verb(t, "refresh", "shirudo"); status != 0 || !strings.Contains(stderr, "shirudo is current") {
		t.Errorf("exit %d, %q", status, stderr)
	}
	if got := read(t, calls); strings.Contains(got, "gh ") {
		t.Errorf("ran %q", got)
	}
	fakes(t, map[string]string{"versions": "exit 1"})
	if _, _, status := verb(t, "refresh", "shirudo"); status != 1 {
		t.Errorf("a bump that failed exited %d", status)
	}
}

// fakeDocker is a docker whose every image holds musl at version, and whose pushed builders have
// the digests aaaa… and bbbb…; with noPinned, the pinned builders cannot be read.
func fakeDocker(version string, noPinned ...bool) string {
	pinned := ""
	if len(noPinned) > 0 {
		pinned = `case "$*" in *@sha256:*) exit 1;; esac; `
	}
	return `case "$1" in
run) ` + pinned + `printf 'P:musl\nV:` + version + `\n';;
inspect) case "$4" in
  *builder-qemu*) echo ghcr.io/spin-stack/spin-machine/builder-qemu@sha256:` + strings.Repeat("a", 64) + `;;
  *) echo ghcr.io/spin-stack/spin-machine/builder-e2fsprogs@sha256:` + strings.Repeat("b", 64) + `;;
  esac;;
esac`
}

// builderCheckout is a checkout with both apk.lists, committed on main, with a bare origin.
func builderCheckout(t *testing.T) string {
	t.Helper()
	dir := checkout(t)
	put(t, filepath.Join(dir, "qemu/apk.list"), "musl\n", 0o644)
	put(t, filepath.Join(dir, "e2fsprogs/apk.list"), "musl\n", 0o644)
	gitRepo(t, dir)
	bare := t.TempDir()
	for _, args := range [][]string{{"init", "-q", "--bare", bare}, {"-C", dir, "branch", "-M", "main"}, {"-C", dir, "remote", "add", "origin", bare}} {
		if out, err := exec.Command("git", args...).CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v: %s", args, err, out)
		}
	}
	for _, k := range []string{"GIT_AUTHOR_NAME", "GIT_COMMITTER_NAME"} {
		t.Setenv(k, "t")
	}
	for _, k := range []string{"GIT_AUTHOR_EMAIL", "GIT_COMMITTER_EMAIL"} {
		t.Setenv(k, "t@t")
	}
	return dir
}

// On a branch, a builder made again is published and its pin committed there; made again with
// the same packages, it is the one pinned.
func TestRefreshBuildersPinsABranchsOwnBuilder(t *testing.T) {
	dir := builderCheckout(t)
	// No GITHUB_REF_NAME, as on a person's machine: the branch is the one checked out.
	t.Setenv("GITHUB_REF_NAME", "")
	if out, err := exec.Command("git", "-C", dir, "switch", "-q", "-c", "work").CombinedOutput(); err != nil {
		t.Fatalf("%v: %s", err, out)
	}
	calls := fakes(t, map[string]string{"docker": fakeDocker("1.2.5-r10")})
	if _, stderr, status := verb(t, "refresh", "builders"); status != 0 {
		t.Fatalf("exit %d: %s", status, stderr)
	}
	w, _ := open()
	q, _ := w.pins.Get("qemu-builder")
	e, _ := w.pins.Get("e2fsprogs-builder")
	if q.Pin != "sha256:"+strings.Repeat("a", 64) || e.Pin != "sha256:"+strings.Repeat("b", 64) || len(q.Version) != 12 {
		t.Errorf("pinned %s and %s", q.Ref(), e.Ref())
	}
	got := read(t, calls)
	for _, want := range []string{
		"docker buildx build --no-cache --load --platform linux/amd64 --file builder/Dockerfile",
		"--build-arg PART=qemu",
		"docker push --quiet ghcr.io/spin-stack/spin-machine/builder-qemu:" + q.Version,
	} {
		if !strings.Contains(got, want) {
			t.Errorf("docker ran %q, without %q", got, want)
		}
	}
	if out, err := exec.Command("git", "-C", dir, "ls-remote", "--exit-code", "--heads", "origin", "work").CombinedOutput(); err != nil {
		t.Errorf("nothing pushed to work: %v: %s", err, out)
	}
	// The pinned builder holds what the new one does: what moved is said, and it is nothing.
	if got := read(t, os.Getenv("GITHUB_STEP_SUMMARY")); !strings.Contains(got, "### qemu-builder "+q.Version+"\n\nno package moved") {
		t.Errorf("the run's summary is %q", got)
	}
	if _, stderr, status := verb(t, "refresh", "builders"); status != 0 || !strings.Contains(stderr, "the builders are current") {
		t.Errorf("the same builders again: exit %d, %q", status, stderr)
	}
}

// From main, the builders are proposed, the proposal they supersede closed, and a set proposed
// once is not proposed again.
func TestRefreshBuildersProposesFromMain(t *testing.T) {
	dir := builderCheckout(t)
	t.Setenv("GITHUB_REF_NAME", "main")
	calls := fakes(t, map[string]string{"docker": fakeDocker("1.2.6-r0", true), "gh": `case "$1 $2" in
"pr create") echo https://x/pull/8;;
"pr list") echo 7;;
esac`})
	if _, stderr, status := verb(t, "refresh", "builders"); status != 0 || !strings.Contains(stderr, "https://x/pull/8") {
		t.Fatalf("exit %d: %s", status, stderr)
	}
	got := read(t, calls)
	if !strings.Contains(read(t, os.Getenv("GITHUB_STEP_SUMMARY")), "no builder was pinned to compare with") {
		t.Error("a pinned builder that could not be read is not said")
	}
	if !strings.Contains(got, "gh pr create --base main --head refresh/builders-") || !strings.Contains(got, "gh pr close 7 --delete-branch --comment Superseded by https://x/pull/8.") {
		t.Errorf("gh ran %q", got)
	}
	if out, err := exec.Command("git", "-C", dir, "checkout", "-q", "-f", "main").CombinedOutput(); err != nil {
		t.Fatalf("%v: %s", err, out)
	}
	if _, stderr, status := verb(t, "refresh", "builders"); status != 0 || !strings.Contains(stderr, "was proposed already") {
		t.Errorf("the same builders again: exit %d, %q", status, stderr)
	}
	fakes(t, map[string]string{"docker": "exit 1"})
	if _, _, status := verb(t, "refresh", "builders"); status != 2 {
		t.Errorf("a builder that could not be made exited %d", status)
	}
}

func TestShellBootsTheBaseAndChecksItAfter(t *testing.T) {
	dir := checkout(t)
	out := filepath.Join(dir, "_output")
	if _, stderr, status := verb(t, "shell"); status != 2 || !strings.Contains(stderr, "missing") {
		t.Errorf("nothing built: exit %d, %q", status, stderr)
	}
	put(t, filepath.Join(out, "image/rootfs.qcow2"), "x", 0o644)
	aMachine(t, out)
	log := filepath.Join(dir, "boot")
	put(t, filepath.Join(out, "bin/spin-machine"), "#!/bin/sh\necho \"$*\" > "+log+"\n", 0o755)
	if _, stderr, status := verb(t, "shell", "--init", "/bin/sh", "--memory", "512", "--cpus", "1"); status != 0 || !strings.Contains(stderr, "rootfs.qcow2 unchanged") {
		t.Fatalf("exit %d: %s", status, stderr)
	}
	if got := read(t, log); got != "boot --release "+out+" --memory 512 --cpus 1 --init /bin/sh --append systemd.set_credential=agetty.autologin:root\n" {
		t.Errorf("spin-machine ran %q", got)
	}
	put(t, filepath.Join(out, "bin/spin-machine"), "#!/bin/sh\necho written >> "+filepath.Join(out, "image/rootfs.qcow2")+"\n", 0o755)
	if _, stderr, status := verb(t, "shell"); status != 1 || !strings.Contains(stderr, "the base image changed") {
		t.Errorf("a session that wrote the base: exit %d, %q", status, stderr)
	}
	put(t, filepath.Join(out, "bin/spin-machine"), "#!/bin/sh\nrm "+filepath.Join(out, "image/rootfs.qcow2")+"\n", 0o755)
	if _, _, status := verb(t, "shell"); status != 2 {
		t.Errorf("a session that removed the base exited %d", status)
	}
}

func TestMenuconfigEditsTheConfigInPlace(t *testing.T) {
	dir := checkout(t)
	calls := fakes(t, map[string]string{"docker": ""})
	t.Setenv("TERM", "")
	if _, stderr, status := verb(t, "menuconfig"); status != 0 {
		t.Fatalf("exit %d: %s", status, stderr)
	}
	w, _ := open()
	series, err := build.KernelSeries(w.pins)
	if err != nil {
		t.Fatal(err)
	}
	got := read(t, calls)
	for _, want := range []string{"docker buildx build --file kernel/Dockerfile --target kernel-build-base --platform linux/amd64 --cache-from type=local,src=" + filepath.Join(dir, ".cache/buildkit/kernel"),
		"--build-arg KERNEL_SERIES=" + series, "--build-arg KERNEL_LOCKDOWN=integrity", "--output type=docker,name=spin-machine-menuconfig .",
		"docker run --rm -it -v " + filepath.Join(dir, "kernel") + ":/config -w /usr/src/linux -e KCONFIG_CONFIG=/config/config-" + series + "-x86_64 -e TERM=xterm-256color spin-machine-menuconfig make ARCH=x86_64 menuconfig"} {
		if !strings.Contains(got, want) {
			t.Errorf("docker was not asked %q:\n%s", want, got)
		}
	}
	fakes(t, map[string]string{"docker": "exit 1"})
	if _, _, status := verb(t, "menuconfig"); status != 1 {
		t.Errorf("a build that failed exited %d", status)
	}
}

func TestCleanRemovesTheOutputAndTheCachesWhenAsked(t *testing.T) {
	dir := checkout(t)
	for _, f := range []string{"_output/x", ".cache/buildkit/qemu/x", ".cache/mkosi/x", ".cache/other/x"} {
		put(t, filepath.Join(dir, f), "", 0o644)
	}
	if _, _, status := verb(t, "clean"); status != 0 {
		t.Fatal(status)
	}
	if _, err := os.Stat(filepath.Join(dir, "_output")); err == nil {
		t.Error("_output survived")
	}
	if _, err := os.Stat(filepath.Join(dir, ".cache/mkosi")); err != nil {
		t.Error("a cache went without --cache")
	}
	if _, _, status := verb(t, "clean", "--cache"); status != 0 {
		t.Fatal(status)
	}
	for f, gone := range map[string]bool{".cache/buildkit": true, ".cache/mkosi": true, ".cache/other": false} {
		if _, err := os.Stat(filepath.Join(dir, f)); (err == nil) == gone {
			t.Errorf("%s: gone %v, want %v", f, err != nil, gone)
		}
	}
	if os.Getuid() != 0 {
		put(t, filepath.Join(dir, "_output/d/f"), "", 0o644)
		_ = os.Chmod(filepath.Join(dir, "_output/d"), 0o500)
		t.Cleanup(func() { _ = os.Chmod(filepath.Join(dir, "_output/d"), 0o755) })
		if _, _, status := verb(t, "clean"); status != 2 {
			t.Errorf("what could not be removed exited %d", status)
		}
	}
}

func TestEmitWritesJSONOnlyWhenAsked(t *testing.T) {
	var b bytes.Buffer
	globals.json = false
	if emit(&b, map[string]int{"a": 1}) != nil || b.Len() != 0 {
		t.Error("JSON without --json")
	}
	globals.json = true
	t.Cleanup(func() { globals.json = false })
	if emit(&b, map[string]int{"a": 1}) != nil || b.String() != "{\n  \"a\": 1\n}\n" {
		t.Errorf("--json wrote %q", b.String())
	}
}

// A workflow's summary passes on jobs that passed or were skipped, and on nothing else - not on a
// failure, a cancellation, or a NEEDS it cannot read.
func TestNeedsPassesOnlyWhatPassedOrWasSkipped(t *testing.T) {
	checkout(t)
	for needs, want := range map[string]int{
		`{"changed":{"result":"success"},"qemu":{"result":"skipped"},"kernel":{"result":"success"}}`: 0,
		`{"changed":{"result":"success"},"qemu":{"result":"failure"}}`:                               1,
		`{"changed":{"result":"success"},"image":{"result":"cancelled"}}`:                            1,
		`{"changed":{"result":"failure"},"qemu":{"result":"skipped"}}`:                               1,
		`{}`:       2,
		``:         2,
		`not json`: 2,
	} {
		t.Setenv("NEEDS", needs)
		if _, stderr, status := verb(t, "needs"); status != want {
			t.Errorf("NEEDS=%s: exit %d, want %d: %s", needs, status, want, stderr)
		}
	}
	t.Setenv("NEEDS", `{"qemu":{"result":"failure"},"kernel":{"result":"success"}}`)
	if _, stderr, _ := verb(t, "needs"); !strings.Contains(stderr, "kernel: success") || !strings.Contains(stderr, "not every job passed: qemu failure") {
		t.Errorf("said %q", stderr)
	}
}

// qemu and shirudo are checked by this bump past what versions does: their entries name it, so
// go-tools' common bump refuses them.
func TestTheEntriesABumpChecksNameIt(t *testing.T) {
	checkout(t)
	v, err := versions.Load(versions.File)
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"qemu", "shirudo"} {
		e, err := v.Get(name)
		if err != nil {
			t.Fatal(err)
		}
		if e.Bump != bumpedBy {
			t.Errorf("%s's bump: is %q, not %q: task bump NAME=%s moves it unchecked", name, e.Bump, bumpedBy, name)
		}
	}
}

// A release ships the shirudo pinned only once the fork's long tests passed on that commit.
func TestReleaseRefusesAShirudoItsLongTestsHaveNotPassed(t *testing.T) {
	checkout(t)
	w, err := open()
	if err != nil {
		t.Fatal(err)
	}
	pin, err := w.pins.Get("shirudo")
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		name, gh string
		status   int
		says     string
	}{
		{"passed", "echo success", 0, "passed"},
		{"passed once, and run again since", "echo in_progress; echo success", 0, "passed"},
		{"failed", "echo failure", 1, "(failure)"},
		{"still running", "echo in_progress", 1, "(in_progress)"},
		{"never run", "", 1, "(never-run)"},
		{"a GitHub that did not answer", "exit 1", 2, "gh api"},
	} {
		calls := fakes(t, map[string]string{"gh": c.gh})
		_, stderr, status := verb(t, "release", "shirudo-tested")
		if status != c.status || !strings.Contains(stderr, c.says) || c.status < 2 && !strings.Contains(stderr, pin.Pin) {
			t.Errorf("%s: exit %d, %s", c.name, status, stderr)
		}
		if said := read(t, calls); !strings.Contains(said, "commits/"+pin.Pin+"/check-runs") || !strings.Contains(said, "check_name=spinbox tested") {
			t.Errorf("%s: asked %s", c.name, said)
		}
	}
}
