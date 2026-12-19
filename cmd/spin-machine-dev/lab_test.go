// SPDX-License-Identifier: Apache-2.0

package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/spin-stack/machine/internal/lab"
)

func TestATreeSpecIsANameAndLabTreesFlags(t *testing.T) {
	s, err := parseTreeSpec(` kaslr = --kernel run:44584704610 --append "quiet x=1" --edit lane --edit lane --spin-machine here --boot --cpu=Skylake-Server-v4 --opt memory=2048 --opt plugged=0`)
	if err != nil {
		t.Fatal(err)
	}
	if s.Name != "kaslr" || s.Kernel != "run:44584704610" || s.Append != "quiet x=1" || !slices.Equal(s.Edits, []string{"lane", "lane"}) ||
		s.SpinMachine != "here" || s.From != "release" || !slices.Equal(s.Boot, []string{"--cpu=Skylake-Server-v4"}) ||
		!slices.Equal(s.Options, []string{"memory=2048", "plugged=0"}) {
		t.Errorf("parsed %+v", s)
	}
	for bad, says := range map[string]string{
		"no-equals":              "a tree is NAME=FLAGS",
		"=--from release":        "a tree is NAME=FLAGS",
		"t=--nope":               "unknown flag",
		"t=--from release stray": `"stray" is not a flag`,
		`t=--append "open`:       "an unclosed",
	} {
		if _, err := parseTreeSpec(bad); err == nil || !strings.Contains(err.Error(), says) {
			t.Errorf("parseTreeSpec(%q) = %v, want an error saying %q", bad, err, says)
		}
	}
}

func TestWordsSplitAsAShellWould(t *testing.T) {
	for in, want := range map[string][]string{
		`a b  c`:           {"a", "b", "c"},
		`--append 'x y' z`: {"--append", "x y", "z"},
		`"a 'b' c" d`:      {"a 'b' c", "d"},
		`''`:               {""},
		"  \t\n":           nil,
		`x"y z"`:           {"xy z"},
	} {
		got, err := splitWords(in)
		if err != nil || !slices.Equal(got, want) {
			t.Errorf("splitWords(%q) = %q, %v; want %q", in, got, err, want)
		}
	}
	if _, err := splitWords(`"a`); err == nil {
		t.Error("an unclosed quote was taken")
	}
}

func TestAListValueCarriesSeveralSeparatedBySemicolons(t *testing.T) {
	if got := splitList([]string{"a=1; b=2;", " ;c=3", ""}); !slices.Equal(got, []string{"a=1", "b=2", "c=3"}) {
		t.Errorf("splitList = %q", got)
	}
	o, err := options([]string{"cpus = 1; flags=--max-cpus 16"})
	if err != nil || o["cpus"] != "1" || o["flags"] != "--max-cpus 16" || len(o) != 2 {
		t.Errorf("options = %v, %v", o, err)
	}
	if _, err := options([]string{"cpus"}); err == nil {
		t.Error("an option with no value was taken")
	}
}

// counter is a probe that boots nothing: one measurement, its repetition as its number, and the
// second tree's lost.
type counter struct{}

func (counter) Name() string  { return "counter" }
func (counter) About() string { return "counts" }
func (counter) Options() []lab.Option {
	return []lab.Option{{Name: "cpus", Default: "2"}, {Name: "memory", Default: "2048"}, {Name: "flags"}}
}
func (counter) Metrics() []lab.Metric        { return []lab.Metric{{Name: "n", Unit: "count"}} }
func (counter) Rows(lab.Options) []string    { return []string{"one"} }
func (counter) Phases() int                  { return 1 }
func (counter) Needs(lab.Options) []lab.Need { return nil }
func (counter) Measure(_ context.Context, m *lab.Measurement) error {
	if m.Tree.Name() == "lost" {
		return lab.Miss("gone")
	}
	m.Record("n", float64(m.Rep+1))
	return nil
}

// testProbes are the probes there are and counter.
func testProbes() map[string]lab.Probe {
	probes := maps.Clone(lab.Probes)
	probes["counter"] = counter{}
	return probes
}

// fakeRelease is a directory laid out as a release, every file a few bytes.
func fakeRelease(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	kernel := make([]byte, 0x210)
	copy(kernel[0x202:], "HdrS")
	for p, b := range map[string][]byte{
		"bin/qemu-system-x86_64": []byte("qemu"), "bin/qemu-img": []byte("img"), "bin/spin-machine": []byte("sm"),
		"qemu/qboot.bin": []byte("qboot"), "qemu/linuxboot_dma.bin": []byte("rom"), "image/rootfs.qcow2": []byte("base"),
		"kernel/bzImage": kernel,
	} {
		if err := os.MkdirAll(filepath.Dir(filepath.Join(dir, p)), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, p), b, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

func runLab(t *testing.T, args ...string) (string, string, error) {
	t.Helper()
	var out, errOut bytes.Buffer
	// A command of its own each time: a flag set in one run would still be set in the next.
	c := labCommand(testProbes())
	c.SetArgs(args)
	c.SetOut(&out)
	c.SetErr(&errOut)
	err := c.ExecuteContext(t.Context())
	return out.String(), errOut.String(), err
}

// outOfTheCheckout points --out at a directory of the test's own, never the checkout's _output.
// `task mutate` links an ignored directory into every copy it runs tests in, side by side, so
// the checkout's _output is one directory for all of them: two lab runs making labtest-a there
// failed each other, and the failure refused edits CI let survive (#413).
func outOfTheCheckout(t *testing.T) string {
	t.Helper()
	was := globals.out
	t.Cleanup(func() { globals.out = was })
	globals.out = t.TempDir()
	return globals.out
}

func TestLabRunMakesItsTreesMeasuresThemAndWritesTheResult(t *testing.T) {
	base := fakeRelease(t)
	t.Setenv("TMPDIR", "")
	// Off a runner: a runner's scratch may be its instance store, which a unit test leaves alone.
	t.Setenv("GITHUB_ACTIONS", "")
	t.Setenv("GITHUB_STEP_SUMMARY", filepath.Join(t.TempDir(), "summary"))
	if err := os.WriteFile(os.Getenv("GITHUB_STEP_SUMMARY"), nil, 0o644); err != nil {
		t.Fatal(err)
	}
	state := outOfTheCheckout(t)
	out := t.TempDir()

	stdout, _, err := runLab(t, "run", "counter", "--tree", "labtest-a=--from "+base, "--reps", "2", "--opt", "cpus=1", "--out", out)
	if err != nil {
		t.Fatal(err)
	}
	r, err := lab.ReadResult(filepath.Join(out, "result.json"))
	if err != nil || len(r.Samples) != 2 || r.Options["cpus"] != "1" || r.Trees[0].Parts["kernel"].Source != base {
		t.Fatalf("result %+v, %v", r, err)
	}
	if !strings.Contains(stdout, "labtest-a") || !strings.Contains(stdout, " 1/2 ") {
		t.Errorf("the table:\n%s", stdout)
	}
	if b, _ := os.ReadFile(os.Getenv("GITHUB_STEP_SUMMARY")); !strings.Contains(string(b), "```\ncounter: counts") {
		t.Errorf("the summary: %q", b)
	}

	// The tree made above, by name; a second tree whose measurement is lost: exit 1.
	_, _, err = runLab(t, "run", "counter", "labtest-a", "--tree", "lost=--from "+base, "--reps", "1", "--out", t.TempDir())
	var e exitError
	if !errors.As(err, &e) || e.code != 1 {
		t.Errorf("a lost measurement exits %v, want 1", err)
	}
	// show reads it back from the directory.
	if stdout, _, err := runLab(t, "show", out); err != nil || !strings.Contains(stdout, "labtest-a") {
		t.Errorf("show: %v\n%s", err, stdout)
	}

	// With no --out of its own, the result goes under the verbs' state in lab/results, named for
	// when and what; with no --reps, ten of each.
	if _, _, err := runLab(t, "run", "counter", "labtest-a"); err != nil {
		t.Fatal(err)
	}
	made, _ := filepath.Glob(filepath.Join(state, "lab", "results", "*-counter"))
	if len(made) != 1 {
		t.Fatalf("results named *-counter: %v, want one", made)
	}
	if r, err := lab.ReadResult(filepath.Join(made[0], "result.json")); err != nil || r.Reps != 10 || len(r.Samples) != 10 {
		t.Errorf("the default run's result: %v reps, %v", r, err)
	}
	if _, _, err := runLab(t, "run", "nope", "labtest-a"); err == nil || !strings.Contains(err.Error(), `no probe "nope"`) {
		t.Errorf("an unknown probe: %v", err)
	}

	for _, args := range [][]string{
		{"run", "nope", "labtest-a"},
		{"run", "counter", "no-such-tree"},
		{"run", "counter", "--tree", "bad"},
		{"run", "counter", "labtest-a", "--opt", "cpus"},
		{"show", filepath.Join(t.TempDir(), "empty")},
		{"tree", "x", "--from", filepath.Join(t.TempDir(), "nothing")},
		{"dispatch", "nope"},
		{"dispatch", "counter"},
		{"dispatch", "counter", "--tree", "bad"},
		{"dispatch", "counter", "--tree", "a=--from release", "--opt", "x"},
		{"dispatch", "check:rollback"},
		{"dispatch", "check:rollback", "--tree", "bad"},
	} {
		_, _, err := runLab(t, args...)
		if !errors.As(err, &e) || e.code != 2 {
			t.Errorf("lab %v exits %v, want 2", args, err)
		}
	}
}

// asRun runs args as this command's own line, which a verb that boots spin's machine runs again.
func asRun(t *testing.T, args ...string) (stderr string, status int) {
	t.Helper()
	was := os.Args
	defer func() { os.Args = was }()
	os.Args = append([]string{was[0]}, args...)
	_, stderr, status = verb(t, args...)
	return stderr, status
}

// A verb that boots spin's machine runs its own command line again through sudo, telling it who ran
// it and with what environment, and exits as that did; a sudo that runs nothing is a verb that
// could not run. A run that boots another machine asks for no sudo.
func TestAVerbThatBootsSpinsMachineRunsItselfAgainThroughSudo(t *testing.T) {
	outOfTheCheckout(t)
	fakes(t, map[string]string{"gh": `echo '[{"tagName":"v1"}]'`})
	bin := t.TempDir()
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("TMPDIR", "")
	t.Setenv("GITHUB_ACTIONS", "")
	t.Setenv("LAB_TEST", "a value=kept")
	sudo := func(answer string) {
		t.Helper()
		if err := errors.Join(os.RemoveAll(filepath.Join(bin, "args")), os.WriteFile(filepath.Join(bin, "sudo"), []byte("#!/bin/sh\n"+answer), 0o755)); err != nil {
			t.Fatal(err)
		}
	}
	const runs = "[ \"$1\" = true ] && exit 0\nd=$(dirname \"$0\")\nprintf '%s\\n' \"$@\" > \"$d/args\"\nhead -n 1 > \"$d/caller\"\nexit 7\n"
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{
		{"lab", "run", "ssh-first", "no-such-tree"},
		{"lab", "run", "usage", "no-such-tree", "--opt", "machine=spin"},
		{"lab", "run", "ssh-first", "--opt", "machine=shirudo", "--tree", "a=--from x; b=--from x --opt machine=spin"},
		{"lab", "ladder"},
		{"--out", t.TempDir(), "releases", "measure", "v1"},
	} {
		sudo(runs)
		if _, status := asRun(t, args...); status != 7 {
			t.Errorf("%q exits %d; want the 7 of the one run again", args, status)
		}
		if got, want := strings.Split(strings.TrimSpace(read(t, filepath.Join(bin, "args"))), "\n"), append([]string{self, "in-spin-net"}, args...); !slices.Equal(got, want) {
			t.Errorf("sudo was asked for %q, want %q", got, want)
		}
		var by struct {
			UID, GID int
			Groups   []int
			Env      []string
		}
		groups, _ := os.Getgroups()
		if err := json.Unmarshal([]byte(read(t, filepath.Join(bin, "caller"))), &by); err != nil || by.UID != os.Getuid() || by.GID != os.Getgid() ||
			!slices.Equal(by.Groups, groups) || !slices.Contains(by.Env, "LAB_TEST=a value=kept") {
			t.Errorf("the one run again is told its caller is %+v, %v", by, err)
		}
	}
	sudo(runs)
	if _, status := asRun(t, "lab", "run", "ssh-first", "no-such-tree", "--opt", "machine=plain", "--tree", "a=--from x --opt machine=shirudo"); status != 2 || read(t, filepath.Join(bin, "args")) != "" {
		t.Errorf("a run on the plain machine and shirudo's exits %d, asking sudo for %q", status, read(t, filepath.Join(bin, "args")))
	}
	sudo("echo 'a password is required' >&2; exit 1\n")
	if stderr, status := asRun(t, "lab", "ladder"); status != 2 || !strings.Contains(stderr, "a password is required") {
		t.Errorf("a sudo that runs nothing: %d, %q", status, stderr)
	}
}

// What runs again through sudo is the same command line as the same user, now with the namespace
// spin's machine is booted in: it goes on to do what it was asked, here to look for a tree there is
// not. Skipped where sudo asks, or the host makes no such namespace.
func TestAVerbThatBootsSpinsMachineRunsInItsNamespace(t *testing.T) {
	if !lab.CanSudo() {
		t.Skip("sudo asks")
	}
	outOfTheCheckout(t)
	stderr, status := asRun(t, "lab", "run", "ssh-first", "no-such-tree", "--out", t.TempDir())
	if strings.Contains(stderr, "keeping vsock to a network namespace") {
		t.Skip(stderr)
	}
	if status != 2 || !strings.Contains(stderr, "no-such-tree has no manifest") {
		t.Errorf("the verb run again exits %d saying %q", status, stderr)
	}
	// Run by hand, with no caller to be: it does nothing as root.
	if _, stderr, status := verb(t, "in-spin-net", "lab", "ladder"); status != 2 || !strings.Contains(stderr, "who ran the lab") {
		t.Errorf("run with nobody to be: %d, %q", status, stderr)
	}
}

func TestLabTreeMakesANamedTreeAndSaysWhere(t *testing.T) {
	base := fakeRelease(t)
	abs := filepath.Join(outOfTheCheckout(t), "trees", "labtest-tree")
	stdout, _, err := runLab(t, "tree", "labtest-tree", "--from", base, "--append", "quiet")
	if err != nil {
		t.Fatal(err)
	}
	if strings.TrimSpace(stdout) != abs {
		t.Errorf("tree printed %q, want %q", stdout, abs)
	}
	tr, err := lab.OpenTree(abs)
	if err != nil || tr.Manifest.Append != "quiet" {
		t.Errorf("the tree: %+v, %v", tr, err)
	}
}

func TestAResultIsFoundByDirectoryOrRun(t *testing.T) {
	if p, err := resultOf("some/dir"); err != nil || p != "some/dir/result.json" {
		t.Errorf("resultOf(dir) = %q, %v", p, err)
	}
	if _, err := resultOf("123"); err == nil {
		t.Error("a run's result was found outside a checkout")
	}
	if g := github(); g.Repo != "spin-stack/machine" {
		t.Errorf("repo %q", g.Repo)
	}
	t.Setenv("GITHUB_REPOSITORY", "o/r")
	if g := github(); g.Repo != "o/r" {
		t.Errorf("repo %q", g.Repo)
	}
}

func TestLabsHelpNamesEveryProbe(t *testing.T) {
	c := labCommand(lab.Probes)
	for _, p := range lab.ProbeNames() {
		if !strings.Contains(c.Long, p) {
			t.Errorf("lab --help does not name %s", p)
		}
	}
	var names []string
	for _, sub := range c.Commands() {
		names = append(names, sub.Name())
	}
	if !slices.Equal(names, []string{"check", "compat", "dispatch", "ladder", "run", "show", "tree"}) {
		t.Errorf("lab's verbs: %v", names)
	}
}

// TestLabDispatchMeasuresOnTheBench is the bench lane: a real lab.yml run of ssh-first over the
// newest release, 1 repetition, dispatched, waited for and its result read back
// (SPIN_LAB_DISPATCH=<ref>, gh logged in). It costs a bench run.
func TestLabDispatchMeasuresOnTheBench(t *testing.T) {
	ref := os.Getenv("SPIN_LAB_DISPATCH")
	if ref == "" {
		t.Skip("set SPIN_LAB_DISPATCH to a branch: dispatches a lab run on the bench fleet")
	}
	stdout, _, err := runLab(t, "dispatch", "ssh-first", "--tree", "release=--from release", "--reps", "1", "--ref", ref)
	if err != nil || !strings.Contains(stdout, "SSHD_ACCEPTS") {
		t.Errorf("dispatch: %v\n%s", err, stdout)
	}
}

// TestLabCheckRunsABootTarget is the VM lane's check: boot:lockdown on a tree made from a built
// release (SPIN_LAB_LANE, _output), which needs KVM or TCG and nothing else.
func TestLabCheckRunsABootTarget(t *testing.T) {
	from := os.Getenv("SPIN_LAB_LANE")
	if from == "" {
		t.Skip("set SPIN_LAB_LANE to a built release (_output): boots a VM")
	}
	dir := filepath.Join("..", "..", "_output", "trees", "labtest-check")
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	if _, _, err := runLab(t, "check", "lockdown", "--tree", "labtest-check=--from "+from); err != nil {
		t.Error(err)
	}
	var e exitError
	if _, _, err := runLab(t, "check", "no-such-target", "--tree", "labtest-check=--from "+from); !errors.As(err, &e) || e.code != 1 {
		t.Errorf("a target that is not there exits %v, want 1", err)
	}
}

// A ladder is written as JSON and Markdown, printed and put on the run's summary, and a lost
// measurement in it exits 1; lab show reads it back from its directory.
func TestALadderIsWrittenShownAndRefusedWhenEmpty(t *testing.T) {
	t.Setenv("GITHUB_STEP_SUMMARY", filepath.Join(t.TempDir(), "summary"))
	if err := os.WriteFile(os.Getenv("GITHUB_STEP_SUMMARY"), nil, 0o644); err != nil {
		t.Fatal(err)
	}
	l := &lab.Ladder{Releases: []string{"v1"}, Results: []*lab.Result{{Probe: "ssh-first", Reps: 1,
		Samples: []lab.Sample{{Tree: "v1", Row: "boot", Rep: 1, Values: map[string]float64{"first_login": 330}}}}}}
	out := filepath.Join(t.TempDir(), "ladder")
	var w bytes.Buffer
	if err := writeLadder(&w, l, out); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(w.String(), "| v1 | 330 / 330 |") {
		t.Errorf("printed:\n%s", w.String())
	}
	if b, _ := os.ReadFile(filepath.Join(out, "ladder.md")); string(b) != lab.Tables(l.Records()) {
		t.Errorf("ladder.md: %q", b)
	}
	if b, _ := os.ReadFile(os.Getenv("GITHUB_STEP_SUMMARY")); !strings.Contains(string(b), "## The goal, release by release") {
		t.Errorf("summary: %q", b)
	}
	if stdout, _, err := runLab(t, "show", out); err != nil || !strings.Contains(stdout, "| v1 | 330 / 330 |") {
		t.Errorf("show: %v\n%s", err, stdout)
	}
	l.Results[0].Samples[0].Missed = "never answered"
	var e exitError
	if err := writeLadder(io.Discard, l, out); !errors.As(err, &e) || e.code != 1 {
		t.Errorf("a lost measurement exits %v, want 1", err)
	}
	if err := writeLadder(io.Discard, l, filepath.Join(os.Getenv("GITHUB_STEP_SUMMARY"), "x")); !errors.As(err, &e) || e.code != 2 {
		t.Errorf("a ladder written nowhere exits %v, want 2", err)
	}
	broken := filepath.Join(t.TempDir(), "broken")
	if err := os.MkdirAll(broken, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(broken, "ladder.json"), []byte("{"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, _, err := runLab(t, "show", broken); !errors.As(err, &e) || e.code != 2 {
		t.Errorf("show of a broken ladder exits %v, want 2", err)
	}
	if _, _, err := runLab(t, "ladder", "--newest", "v0.0.0-none", "--releases", "1"); !errors.As(err, &e) || e.code != 2 {
		t.Errorf("a ladder up to a release that is not there exits %v, want 2", err)
	}
}

// TestLabCompatResumesEveryRelease is compat's lane: a checkpoint of each of the newest two
// releases resumed on a built release (SPIN_LAB_COMPAT=<_output>, with KVM, vhost-vsock, sudo and
// gh). It downloads releases, checks their signatures and boots them.
func TestLabCompatResumesEveryRelease(t *testing.T) {
	here := os.Getenv("SPIN_LAB_COMPAT")
	if here == "" {
		t.Skip("set SPIN_LAB_COMPAT to a built release (_output): fetches releases and boots them")
	}
	stdout, _, err := runLab(t, "compat", "--here", here, "--releases", "2")
	if err != nil || !strings.Contains(stdout, "| release | a checkpoint of it, resumed here |") {
		t.Errorf("compat: %v\n%s", err, stdout)
	}
}

// TestLabLadderMeasuresReleases is the ladder's bench lane: the two newest releases, each with the
// spin-machine of its own commit, one boot of each probe (SPIN_LAB_LADDER=1, on a host with KVM,
// vhost-vsock, sudo and gh). It downloads two releases and builds two spin-machines.
func TestLabLadderMeasuresReleases(t *testing.T) {
	if os.Getenv("SPIN_LAB_LADDER") == "" {
		t.Skip("set SPIN_LAB_LADDER=1: downloads releases and boots them")
	}
	out := t.TempDir()
	stdout, _, err := runLab(t, "ladder", "--releases", "2", "--reps", "1", "--out", out)
	if err != nil {
		t.Fatalf("ladder: %v\n%s", err, stdout)
	}
	l, err := lab.ReadLadder(filepath.Join(out, "ladder.json"))
	if err != nil || len(l.Releases) != 2 || len(l.Results) == 0 {
		t.Errorf("ladder %+v, %v", l, err)
	}
}

// A check on the bench prints its step's last lines whatever it concluded, and exits 1 unless the
// run succeeded.
func TestACheckOnTheBenchSaysHowItEnded(t *testing.T) {
	log := []byte("x ##[group]Run task lab:ci\nx --- PASS: TestY\nx ##[group]Run actions/upload-artifact@cf43\nx uploaded\n")
	var out bytes.Buffer
	if err := checkOutcome(&out, "check:y", lab.Run{ID: 7, Conclusion: "success"}, log); err != nil ||
		out.String() != "x ##[group]Run task lab:ci\nx --- PASS: TestY\ncheck:y on lab run 7: success\n" {
		t.Errorf("a success: %v\n%s", err, out.String())
	}
	out.Reset()
	var e exitError
	err := checkOutcome(&out, "check:y", lab.Run{ID: 7, Conclusion: "failure"}, log)
	if !errors.As(err, &e) || e.code != 1 || !strings.Contains(err.Error(), "check:y on lab run 7: failure") ||
		!strings.Contains(out.String(), "--- PASS: TestY") || strings.Contains(out.String(), "success") {
		t.Errorf("a failure: %v\n%s", err, out.String())
	}
	out.Reset()
	long := "x ##[group]Run task lab:ci\n" + strings.Repeat("x line\n", 100)
	if err := checkOutcome(&out, "check:y", lab.Run{ID: 7, Conclusion: "success"}, []byte(long)); err != nil ||
		strings.Count(out.String(), "x line\n") != 60 {
		t.Errorf("a long step printed %d of its lines, want its last 60: %v", strings.Count(out.String(), "x line\n"), err)
	}
}
