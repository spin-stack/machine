// SPDX-License-Identifier: Apache-2.0

package patched

import (
	"archive/tar"
	"bufio"
	"context"
	"debug/elf"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/spin-stack/go-tools/versions"
	"github.com/spin-stack/go-tools/versions/upstream"
)

// The QEMU sanitize.yml runs under AddressSanitizer and UndefinedBehaviorSanitizer (#653): the
// release's configuration, from the release's own Dockerfile, built from QEMU's patched tree with
// both sanitizers, and its reports traced back to the patch whose lines they stop in. It is a
// lab build: nothing ships it, and it is dynamically linked against the runner's libraries,
// because neither sanitizer's runtime links into a static musl binary as the release's is.

// notSanitized is each flag of the release's configuration the sanitized build leaves out, and
// why.
var notSanitized = map[string]string{
	"--static":                           "the sanitizers' runtimes are shared libraries of glibc's toolchain; the release is static against musl, which neither supports",
	"--enable-lto":                       "a report needs the source line, not a smaller binary, and LTO is most of a build's link",
	"--enable-strip":                     "a report's frames are named from the debug info",
	"--disable-debug-info":               "a report's frames are named from the debug info",
	"--extra-cflags=-U_FORTIFY_SOURCE":   "fortify's checked copies stand between ASan's interceptors and the accesses it checks",
	"--extra-cflags=-D_FORTIFY_SOURCE=3": "fortify's checked copies stand between ASan's interceptors and the accesses it checks",
	"--enable-malloc=jemalloc":           "ASan replaces malloc with its own, which is how it finds a use after free",
}

// releaseFlags is the configure flags qemu/Dockerfile builds the release with: its ENV QEMU_FLAGS.
func releaseFlags(dockerfile []byte) ([]string, error) {
	_, rest, ok := strings.Cut(string(dockerfile), "\nENV QEMU_FLAGS=\"")
	if !ok {
		return nil, errors.New("qemu/Dockerfile sets no QEMU_FLAGS")
	}
	value, _, ok := strings.Cut(rest, "\"")
	if !ok {
		return nil, errors.New("qemu/Dockerfile's QEMU_FLAGS has no end")
	}
	flags := strings.Fields(strings.ReplaceAll(value, "\\\n", " "))
	if len(flags) == 0 {
		return nil, errors.New("qemu/Dockerfile's QEMU_FLAGS is empty")
	}
	return flags, nil
}

// sanitizedFlags is the release's flags without those notSanitized names, with both sanitizers,
// debug info and no TCG, as the release's KVM binary has none.
func sanitizedFlags(release []string) []string {
	var flags []string
	for _, f := range release {
		if _, out := notSanitized[f]; !out {
			flags = append(flags, f)
		}
	}
	return append(flags, "--disable-tcg", "--enable-asan", "--enable-ubsan", "--enable-debug-info")
}

// Sanitized builds QEMU's tree in dir, which Tree made, as the release does but under both
// sanitizers, and lays it out in dir/sanitized as a lab tree takes a QEMU (--qemu): its
// qemu-system-x86_64 in bin/ beside the swtpm and passt of the QEMU tree at qemu, and in qemu/
// that tree's firmware. qemu is the QEMU fetch or build put in _output, so that a machine's
// record is the one the release's QEMU gives, and the TPM the lab's default machine boots with is
// the one that QEMU was built beside (#862). root is the checkout. It returns dir/sanitized, and
// refuses a binary without either runtime and a QEMU tree with no firmware or no swtpm.
func Sanitized(ctx context.Context, root, dir, qemu string, out io.Writer) (string, error) {
	dockerfile, err := os.ReadFile(filepath.Join(root, "qemu", "Dockerfile"))
	if err != nil {
		return "", fmt.Errorf("reading the release's configuration: %w", err)
	}
	release, err := releaseFlags(dockerfile)
	if err != nil {
		return "", err
	}
	firmware := filepath.Join(qemu, "qemu")
	if _, err := os.Stat(filepath.Join(firmware, "qboot.bin")); err != nil {
		return "", fmt.Errorf("no release firmware at %s (spin-machine-dev fetch qemu puts it there): %w", firmware, err)
	}
	swtpm := filepath.Join(qemu, "bin", "swtpm")
	if _, err := os.Stat(swtpm); err != nil {
		return "", fmt.Errorf("no swtpm at %s, which the lab's default machine boots with (spin-machine-dev fetch qemu puts it there): %w", swtpm, err)
	}
	src := filepath.Join(dir, "src")
	devices, err := os.ReadFile(filepath.Join(root, "qemu", "devices.mak"))
	if err != nil {
		return "", fmt.Errorf("reading the release's devices: %w", err)
	}
	if err := os.WriteFile(filepath.Join(src, "configs", "devices", "x86_64-softmmu", "spin.mak"), devices, 0o644); err != nil {
		return "", fmt.Errorf("adding the release's devices to the tree: %w", err)
	}
	build := filepath.Join(dir, "build-sanitized")
	if err := os.MkdirAll(build, 0o755); err != nil {
		return "", err
	}
	if err := shown(ctx, out, build, filepath.Join(src, "configure"), sanitizedFlags(release)...); err != nil {
		return "", err
	}
	if err := shown(ctx, out, build, "ninja", "-C", build, "qemu-system-x86_64"); err != nil {
		return "", err
	}
	binary := filepath.Join(build, "qemu-system-x86_64")
	if err := sanitizedBinary(binary); err != nil {
		return "", err
	}
	laid := filepath.Join(dir, "sanitized")
	if err := os.RemoveAll(laid); err != nil {
		return "", err
	}
	if err := os.MkdirAll(filepath.Join(laid, "bin"), 0o755); err != nil {
		return "", err
	}
	if out, err := exec.CommandContext(ctx, "cp", binary, filepath.Join(laid, "bin")).CombinedOutput(); err != nil {
		return "", fmt.Errorf("placing %s: %w: %s", binary, err, out)
	}
	if out, err := exec.CommandContext(ctx, "cp", "-r", firmware, filepath.Join(laid, "qemu")).CombinedOutput(); err != nil {
		return "", fmt.Errorf("copying the firmware at %s: %w: %s", firmware, err, out)
	}
	beside := []string{swtpm}
	// passt is in a QEMU tree from #751 on; a tree without one boots no machine with a NIC.
	passt := filepath.Join(qemu, "bin", "passt")
	if _, err := os.Stat(passt); err == nil {
		beside = append(beside, passt)
	}
	for _, b := range beside {
		if out, err := exec.CommandContext(ctx, "cp", b, filepath.Join(laid, "bin")).CombinedOutput(); err != nil {
			return "", fmt.Errorf("placing %s: %w: %s", b, err, out)
		}
	}
	return laid, nil
}

// Fuzzer builds QEMU's libFuzzer binary, qemu-fuzz-x86_64, from the tree in dir under both
// sanitizers, with clang, as QEMU's docs/devel/testing/fuzzing.rst does: every device QEMU builds
// by default, and the qtest accelerator its fuzz targets drive them with. The clang is llvm's,
// versions.yaml's LLVM release, by its path, never whichever clang the host has. It returns the
// binary and that release's llvm-symbolizer, which names its reports' frames.
func Fuzzer(ctx context.Context, dir string, llvm versions.Entry, out io.Writer) (binary, symbolizer string, err error) {
	configure := filepath.Join(dir, "src", "configure")
	if _, err := os.Stat(configure); err != nil {
		return "", "", fmt.Errorf("no tree to build in %s (spin-machine-dev patched tree qemu makes it): %w", dir, err)
	}
	tools, err := llvmTools(ctx, llvm, dir)
	if err != nil {
		return "", "", err
	}
	build := filepath.Join(dir, "build-fuzz")
	if err := os.MkdirAll(build, 0o755); err != nil {
		return "", "", err
	}
	if err := shown(ctx, out, build, configure, "--cc="+filepath.Join(tools, "clang"), "--cxx="+filepath.Join(tools, "clang++"),
		"--enable-fuzzing", "--enable-asan", "--enable-ubsan", "--target-list=x86_64-softmmu", "--disable-docs", "--disable-werror"); err != nil {
		return "", "", err
	}
	if err := shown(ctx, out, build, "ninja", "-C", build, "qemu-fuzz-x86_64"); err != nil {
		return "", "", err
	}
	binary = filepath.Join(build, "qemu-fuzz-x86_64")
	return binary, filepath.Join(tools, "llvm-symbolizer"), sanitizedBinary(binary)
}

// llvmTools is the bin directory of llvm unpacked in dir/llvm-<version>, from its release tarball
// fetched into dir/download by its pin: clang, clang++ and llvm-symbolizer, and clang's headers and
// runtimes, the sanitizers' and libFuzzer's among them. A clang that says another version than
// the pin's is refused.
func llvmTools(ctx context.Context, llvm versions.Entry, dir string) (string, error) {
	tarball, err := upstream.PinnedFile(ctx, llvm, filepath.Join(dir, "download"))
	if err != nil {
		return "", err
	}
	root := filepath.Join(dir, "llvm-"+llvm.Version)
	if err := os.RemoveAll(root); err != nil {
		return "", err
	}
	if err := unpackLLVM(ctx, tarball, root); err != nil {
		return "", fmt.Errorf("unpacking %s: %w", tarball, err)
	}
	bin := filepath.Join(root, "bin")
	said, err := run(ctx, filepath.Join(bin, "clang"), "-dumpversion")
	if err != nil {
		return "", fmt.Errorf("asking %s's clang its version: %w\n%s", tarball, err, said)
	}
	if v := strings.TrimSpace(string(said)); v != llvm.Version {
		return "", fmt.Errorf("%s's clang is %s, not versions.yaml's llvm %s", tarball, v, llvm.Version)
	}
	return bin, nil
}

// unpackLLVM writes into root, without the release's top directory, what the fuzzer's build runs of
// an LLVM release tarball: clang, its clang-<major> and clang++ links, llvm-symbolizer, and clang's
// headers and runtimes under lib/clang. The zstd command decompresses it, --long=31 because LLVM
// compresses with a 1 GiB window, which zstd refuses by default: Go's zstd decoded that window at
// under 10 MB/s, where the command takes 11 s for the whole release (measured 2026-11-30). The
// members are picked here and not by tar, which may be BusyBox's, with no zstd and no wildcards.
func unpackLLVM(ctx context.Context, tarball, root string) error {
	zstd := exec.CommandContext(ctx, "zstd", "-dc", "--long=31", tarball)
	var stderr strings.Builder
	zstd.Stderr = &stderr
	stream, err := zstd.StdoutPipe()
	if err != nil {
		return err
	}
	if err := zstd.Start(); err != nil {
		return err
	}
	err = untarTools(stream, root)
	// The rest, after the archive's end or a member refused, read so that zstd is not left blocked
	// on a pipe nobody reads and Wait returns.
	_, _ = io.Copy(io.Discard, stream)
	if werr := zstd.Wait(); werr != nil {
		return fmt.Errorf("zstd -d: %w: %s", werr, stderr.String())
	}
	return err
}

// untarTools writes the members of the archive r that fuzzerTool keeps into a new root, without
// the archive's top directory.
func untarTools(r io.Reader, root string) error {
	if err := os.Mkdir(root, 0o755); err != nil {
		return err
	}
	dir, err := os.OpenRoot(root)
	if err != nil {
		return err
	}
	defer func() { _ = dir.Close() }()

	tr := tar.NewReader(r)
	for {
		h, err := tr.Next()
		if errors.Is(err, io.EOF) {
			return nil
		}
		if err != nil {
			return err
		}
		_, name, _ := strings.Cut(h.Name, "/")
		if !fuzzerTool(name) {
			continue
		}
		if !filepath.IsLocal(name) {
			return fmt.Errorf("%s leaves the release's directory", h.Name)
		}
		to := filepath.Clean(name)
		if err := dir.MkdirAll(filepath.Dir(to), 0o755); err != nil {
			return err
		}
		switch h.Typeflag {
		case tar.TypeDir:
			err = dir.MkdirAll(to, 0o755)
		case tar.TypeSymlink:
			// Root.Symlink confines where the link is created. The tools later run outside
			// that API, so limit targets to a single local component, as in clang++ -> clang.
			if h.Linkname != filepath.Base(h.Linkname) || !filepath.IsLocal(h.Linkname) {
				return fmt.Errorf("%s links to %s, which is not a name beside it", h.Name, h.Linkname)
			}
			err = dir.Symlink(h.Linkname, to)
		case tar.TypeReg:
			err = writeFile(dir, to, tr, h.FileInfo().Mode().Perm())
		default:
			err = fmt.Errorf("%s is of tar type %q, which this does not unpack", h.Name, h.Typeflag)
		}
		if err != nil {
			return err
		}
	}
}

// fuzzerTool is whether a path in an LLVM release is one unpackLLVM keeps.
func fuzzerTool(name string) bool {
	switch name {
	case "bin/clang", "bin/clang++", "bin/llvm-symbolizer":
		return true
	}
	major, ok := strings.CutPrefix(name, "bin/clang-")
	if _, err := strconv.Atoi(major); ok && err == nil {
		return true
	}
	return strings.HasPrefix(name, "lib/clang/")
}

func writeFile(dir *os.Root, name string, r io.Reader, mode os.FileMode) error {
	f, err := dir.OpenFile(name, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, mode)
	if err != nil {
		return err
	}
	_, err = io.Copy(f, r)
	return errors.Join(err, f.Close())
}

// sanitizedBinary refuses a binary that does not call into both runtimes: configure that
// quietly found no sanitizer builds a QEMU every run of which is clean.
func sanitizedBinary(path string) error {
	f, err := elf.Open(path)
	if err != nil {
		return fmt.Errorf("reading %s: %w", path, err)
	}
	defer func() { _ = f.Close() }()
	syms, err := f.DynamicSymbols()
	if err != nil {
		return fmt.Errorf("reading %s's symbols: %w", path, err)
	}
	for _, want := range []string{"__asan_init", "__ubsan_handle_"} {
		if !slices.ContainsFunc(syms, func(s elf.Symbol) bool { return strings.HasPrefix(s.Name, want) }) {
			return fmt.Errorf("%s calls no %s: it was built without its sanitizer", path, want)
		}
	}
	return nil
}

// SanitizerOptions is the environment a sanitized QEMU runs in, writing every report and every
// process's start to files under logs: each process opens logs/sanitizer.<pid> as it starts
// (verbosity=1), so a run whose logs hold no start ran no sanitized QEMU. Leaks are not
// reported: the harness kills most machines, and QEMU leaks at a quit upstream does not hunt.
// symbolizer, unless empty, is the llvm-symbolizer that names the frames: clang's runtimes look
// for one on PATH otherwise, and print a frame they find none for without its file and line.
func SanitizerOptions(logs, symbolizer string) []string {
	common := "log_path=" + filepath.Join(logs, "sanitizer")
	if symbolizer != "" {
		common += ":external_symbolizer_path=" + symbolizer
	}
	return []string{
		"ASAN_OPTIONS=" + common + ":verbosity=1:detect_leaks=0",
		"UBSAN_OPTIONS=" + common + ":print_stacktrace=1",
	}
}

// A Report is one error a sanitizer reported: what it was, the file it was written to, and where
// it stopped.
type Report struct {
	Kind, Log string
	// Frames are the report's stack, innermost first, each a file in the tree and its line.
	Frames []Frame
	// Patch names the patches whose touched file holds the innermost frame in one, and whether
	// the frame's line is one they added; empty, the report is in upstream's code alone.
	Patch string
}

// A Frame is a place in the tree: a file, as a path in it, and a line.
type Frame struct {
	File string
	Line int
}

// Title is the report's kind and innermost place in the tree: what tells two reports apart.
func (r Report) Title() string {
	top := "no frame in the tree"
	if len(r.Frames) > 0 {
		top = fmt.Sprintf("%s:%d", r.Frames[0].File, r.Frames[0].Line)
	}
	return r.Kind + " at " + top
}

func (r Report) String() string {
	where := "upstream"
	if r.Patch != "" {
		where = r.Patch
	}
	return fmt.Sprintf("%s: %s (%s)", r.Title(), where, filepath.Base(r.Log))
}

var (
	processLine = regexp.MustCompile(`^==\d+==`)
	asanError   = regexp.MustCompile(`^==\d+==ERROR: (\w+Sanitizer: \S+)`)
	ubsanError  = regexp.MustCompile(`^(\S+?):(\d+):\d+: runtime error: (.*)$`)
	frame       = regexp.MustCompile(`^\s*#\d+ 0x[0-9a-f]+ in \S+ (\S+?):(\d+)(?::\d+)?$`)
)

// Reports reads every sanitizer log in logs, which a sanitized QEMU from dir's tree wrote, and
// returns each error, named by the patch it stopped in, and how many processes ran. An error
// with no process is a run that sanitized nothing.
func Reports(ctx context.Context, root string, p Part, dir, logs string) ([]Report, int, error) {
	files, err := filepath.Glob(filepath.Join(logs, "*"))
	if err != nil {
		return nil, 0, err
	}
	patches, err := filepath.Glob(filepath.Join(root, p.Patches))
	if err != nil {
		return nil, 0, err
	}
	at, err := newAttribution(ctx, dir, patches)
	if err != nil {
		return nil, 0, err
	}
	var reports []Report
	ran := 0
	for _, f := range files {
		rs, started, err := readLog(f, filepath.Join(dir, "src"))
		if err != nil {
			return nil, 0, err
		}
		if started {
			ran++
		}
		for _, r := range rs {
			r.Patch = at.patch(r.Frames)
			reports = append(reports, r)
		}
	}
	return reports, ran, nil
}

// readLog is the reports in one log, and whether it records a sanitized process's start. src is
// the tree the binary was built from, which a frame's path is made relative to.
func readLog(path, src string) ([]Report, bool, error) {
	f, err := os.Open(path) // #nosec G304 -- a log this run's sanitizer wrote
	if err != nil {
		return nil, false, err
	}
	defer func() { _ = f.Close() }()
	var reports []Report
	started := false
	s := bufio.NewScanner(f)
	s.Buffer(make([]byte, 64<<10), 1<<20) // mutate-exempt: the first buffer's size; it grows to the same bound
	for s.Scan() {
		line := s.Text()
		if processLine.MatchString(line) {
			started = true
		}
		if m := asanError.FindStringSubmatch(line); m != nil {
			reports = append(reports, Report{Kind: m[1], Log: path})
			continue
		}
		if m := ubsanError.FindStringSubmatch(line); m != nil {
			started = true
			r := Report{Kind: "runtime error: " + m[3], Log: path}
			if fr, ok := inTreeFrame(m[1], m[2], src); ok {
				r.Frames = append(r.Frames, fr)
			}
			reports = append(reports, r)
			continue
		}
		if m := frame.FindStringSubmatch(line); m != nil && len(reports) > 0 {
			if fr, ok := inTreeFrame(m[1], m[2], src); ok {
				last := &reports[len(reports)-1]
				if !slices.Contains(last.Frames, fr) {
					last.Frames = append(last.Frames, fr)
				}
			}
		}
	}
	return reports, started, s.Err()
}

// inTreeFrame is file:line as a place in src's tree, or false for a file outside it (a system
// library's). A relative path is the build directory's, which is beside src's files.
func inTreeFrame(file, line, src string) (Frame, bool) {
	n, err := strconv.Atoi(line)
	if err != nil {
		return Frame{}, false
	}
	if !filepath.IsAbs(file) {
		file = filepath.Join(src, "build", file)
	}
	rel, err := filepath.Rel(src, filepath.Clean(file))
	if err != nil || strings.HasPrefix(rel, "..") {
		return Frame{}, false
	}
	return Frame{File: filepath.ToSlash(rel), Line: n}, true
}

// attribution is which patches touch each file, and the lines all of them added there.
type attribution struct {
	by    map[string][]string
	added map[string]map[int]bool
}

func newAttribution(ctx context.Context, dir string, patches []string) (attribution, error) {
	at := attribution{by: map[string][]string{}, added: map[string]map[int]bool{}}
	for _, p := range patches {
		touched, err := Touched([]string{p})
		if err != nil {
			return at, fmt.Errorf("%s: %w", filepath.Base(p), err)
		}
		for _, f := range touched {
			at.by[f] = append(at.by[f], filepath.Base(p))
		}
	}
	for f := range at.by {
		lines, err := addedLines(ctx, filepath.Join(dir, "upstream", f), filepath.Join(dir, "src", f))
		if err != nil {
			return at, err
		}
		at.added[f] = lines
	}
	return at, nil
}

// patch names the patches touching the innermost frame in a file they touch, and whether its line
// is one they added: a report that stops in upstream's code under a patch's call is the patch's
// as much as one in its own line.
func (at attribution) patch(frames []Frame) string {
	for _, fr := range frames {
		ps, ok := at.by[fr.File]
		if !ok {
			continue
		}
		how := "in a file it touches"
		if at.added[fr.File][fr.Line] {
			how = "on a line it added"
		}
		return fmt.Sprintf("%s, %s:%d %s", strings.Join(ps, " "), fr.File, fr.Line, how)
	}
	return ""
}
