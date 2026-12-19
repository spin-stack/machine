// SPDX-License-Identifier: Apache-2.0

package lab

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"math"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	xssh "golang.org/x/crypto/ssh"
)

// recorder is a probe that boots nothing: it records which measurement it was asked for, in which
// phase, and what the test tells it to.
type recorder struct {
	phases  int
	rows    []string
	calls   []string
	cleaned []string
	miss    string // tree/row/rep/phase whose measurement is lost
	fail    string // tree/row/rep/phase whose measurement stops the experiment
	refuse  string // tree/row/rep/phase whose measurement refuses its tree
	spins   []bool // each measurement's key, whether it logs in by spin's path
	// certified is each measurement's key, whether it logs in with the owner's certificate.
	certified []bool
	nets      []*SpinNet // where each measurement's key logs in
}

func (r *recorder) Name() string  { return "recorder" }
func (r *recorder) About() string { return "what it was asked" }
func (r *recorder) Options() []Option {
	return append(shape, Option{"n", "3", "a number"}, Option{"on", "false", "a switch"})
}
func (r *recorder) Metrics() []Metric { return []Metric{{"a", "ms", ""}, {"b", "count", ""}} }
func (r *recorder) Rows(o Options) []string {
	if o.Bool("on") {
		return append(slices.Clone(r.rows), "extra")
	}
	return r.rows
}
func (r *recorder) Phases() int          { return r.phases }
func (r *recorder) Needs(Options) []Need { return nil }

func (r *recorder) Measure(_ context.Context, m *Measurement) error {
	at := fmt.Sprintf("%s/%s/%d/%d", m.Tree.Name(), m.Row, m.Rep, m.Phase)
	r.calls = append(r.calls, at)
	r.spins = append(r.spins, m.Key != nil && m.Key.SpinsPath)
	if m.Key != nil {
		_, cert := m.Key.Signer.PublicKey().(*xssh.Certificate)
		r.certified = append(r.certified, cert)
		r.nets = append(r.nets, m.Key.net)
	}
	switch at {
	case r.miss:
		m.Detail("k", 1) // as exits records its sites before the Miss that loses them
		return Miss("never answered: %d", 7)
	case r.fail:
		return errors.New("broke")
	case r.refuse:
		return Refuse("QEMU will not make it: %s", "Host doesn't support requested features")
	}
	if fi, err := os.Stat(m.Dir); err != nil || !fi.IsDir() || len(m.Socks) > 40 || m.Key == nil {
		return fmt.Errorf("the measurement's own directory %s, sockets %s, key %v", m.Dir, m.Socks, m.Key)
	}
	if m.Phase == 0 {
		m.State = at
		m.Cleanup(func() { r.cleaned = append(r.cleaned, at+" first") })
		m.Cleanup(func() { r.cleaned = append(r.cleaned, at+" second") })
	} else if m.State != strings.TrimSuffix(at, "1")+"0" {
		return fmt.Errorf("phase 1 got state %v", m.State)
	}
	m.RecordMs("a", time.Duration(m.Rep+1)*time.Millisecond)
	m.Record("b", float64(m.Options.Int("n")))
	m.Detail("k", 1)
	m.Logf("measured %s", at)
	return nil
}

func trees(names ...string) []*Tree {
	var ts []*Tree
	for _, n := range names {
		ts = append(ts, &Tree{Dir: "/" + n, Manifest: Manifest{Name: n, Parts: map[string]Part{"kernel": {Source: "release v1"}}}})
	}
	return ts
}

func TestAnExperimentInterleavesAndFinishesEachPhaseBeforeTheNext(t *testing.T) {
	p := &recorder{phases: 2, rows: []string{"x", "y"}}
	var log bytes.Buffer
	scratch := t.TempDir()
	r, err := Experiment{Probe: p, Trees: trees("A", "B"), Reps: 2, Options: Options{"n": "5"}, Scratch: scratch, Log: &log}.Run(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	var want []string
	for phase := range 2 {
		for rep := range 2 {
			for _, tree := range []string{"A", "B"} {
				for _, row := range []string{"x", "y"} {
					want = append(want, fmt.Sprintf("%s/%s/%d/%d", tree, row, rep, phase))
				}
			}
		}
	}
	if !slices.Equal(p.calls, want) {
		t.Errorf("measured in the order\n%v\nwant\n%v", p.calls, want)
	}
	if len(r.Samples) != 8 || r.Samples[0].Rep != 1 || r.Samples[7].Rep != 2 || r.Samples[7].Tree != "B" {
		t.Errorf("samples: %+v", r.Samples)
	}
	if r.Options["n"] != "5" || r.Options["cpus"] != "1" || r.Options["on"] != "false" || r.Reps != 2 || r.Probe != "recorder" ||
		!slices.Equal(r.Rows, []string{"x", "y"}) || len(r.Trees) != 2 || r.Finished.Before(r.Started) {
		t.Errorf("result: %+v", r)
	}
	if got := r.Values("B", "y", "b"); !slices.Equal(got, []float64{5, 5}) {
		t.Errorf("B y b = %v", got)
	}
	if !strings.Contains(log.String(), "A, x, repetition 1: measured A/x/0/0") {
		t.Errorf("log: %s", log.String())
	}
	if left, _ := os.ReadDir(scratch); len(left) != 0 {
		t.Errorf("the measurements' directories outlived the experiment: %v", left)
	}
	// Last registered, first run: a machine is stopped before the directory under it goes.
	if len(p.cleaned) != 16 || p.cleaned[0] != "A/x/0/0 second" || p.cleaned[1] != "A/x/0/0 first" {
		t.Errorf("cleaned up in the order %v", p.cleaned)
	}
}

// A tree QEMU refuses is refused once: its measurements still to come are lost with the reason and
// not measured, and the other trees go on.
func TestARefusedTreeLosesItsMeasurementsStillToComeAtOnce(t *testing.T) {
	p := &recorder{phases: 1, rows: []string{"x"}, refuse: "A/x/0/0"}
	r, err := Experiment{Probe: p, Trees: trees("A", "B"), Reps: 3, Scratch: t.TempDir(), Log: io.Discard}.Run(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{"A/x/0/0", "B/x/0/0", "B/x/1/0", "B/x/2/0"}; !slices.Equal(p.calls, want) {
		t.Errorf("measured %v, want %v: a refused tree is not measured again", p.calls, want)
	}
	for _, s := range r.Samples {
		refused := strings.HasPrefix(s.Missed, "refused: QEMU will not make it")
		if (s.Tree == "A") != refused {
			t.Errorf("sample %s rep %d missed %q", s.Tree, s.Rep, s.Missed)
		}
	}
}

func TestALostMeasurementIsCountedAndAFailureStops(t *testing.T) {
	p := &recorder{phases: 2, rows: []string{"x"}, miss: "A/x/0/0"}
	r, err := Experiment{Probe: p, Trees: trees("A"), Reps: 2, Scratch: t.TempDir(), Log: io.Discard}.Run(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if slices.Contains(p.calls, "A/x/0/1") {
		t.Error("a measurement lost in its first phase was measured in its second")
	}
	if r.Missed("A", "x") != 1 || r.Samples[0].Missed != "never answered: 7" || len(r.Values("A", "x", "a")) != 1 {
		t.Errorf("samples: %+v", r.Samples)
	}
	// A probe's Detail reads each sample's own, and a lost one is in no table (#1089).
	if r.Samples[0].Detail != nil {
		t.Errorf("the lost sample keeps its detail %v", r.Samples[0].Detail)
	}

	p = &recorder{phases: 1, rows: []string{"x"}, fail: "B/x/0/0"}
	_, err = Experiment{Probe: p, Trees: trees("A", "B", "C"), Reps: 1, Scratch: t.TempDir(), Log: io.Discard}.Run(t.Context())
	if err == nil || err.Error() != "B, x, repetition 1: broke" || slices.Contains(p.calls, "C/x/0/0") {
		t.Errorf("err %v after %v", err, p.calls)
	}
	for _, e := range []Experiment{
		{Probe: p, Reps: 1},
		{Probe: p, Trees: trees("A"), Reps: 0},
		{Probe: p, Trees: trees("A"), Reps: 1, Options: Options{"nope": "1"}},
		{Probe: p, Trees: trees("A"), Reps: 1, Options: Options{"login": "vsock"}, Scratch: t.TempDir()},
		{Probe: p, Trees: trees("A"), Reps: 1, Scratch: "/nonexistent/scratch"},
	} {
		if _, err := e.Run(t.Context()); err == nil {
			t.Errorf("%+v ran", e)
		}
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := (Experiment{Probe: p, Trees: trees("A"), Reps: 1, Scratch: t.TempDir(), Log: io.Discard}).Run(ctx); !errors.Is(err, context.Canceled) {
		t.Errorf("a cancelled experiment: %v", err)
	}
}

func TestAnOptionIsOneTheProbeTakesAndOfItsKind(t *testing.T) {
	p := &recorder{}
	for _, tc := range []struct {
		given Options
		want  string
	}{
		{Options{"nope": "1"}, `takes no option "nope"; it takes: cpus, flags, hotplug-disks, login, machine, max-cpus, max-memory, memory, n, on, plugged`},
		{Options{"n": "many"}, "is a number"},
		{Options{"n": "-1"}, "is a number"},
		{Options{"on": "maybe"}, "true or false"},
		// A number whose default is 1 is a number, not a boolean.
		{Options{"cpus": "true"}, "is a number"},
		// A machine misspelled is refused, not booted as one of the two.
		{Options{"machine": "plian"}, `recorder's option machine is spin, shirudo or plain, not "plian"`},
		{Options{"machine": ""}, `machine is spin, shirudo or plain, not ""`},
	} {
		if _, err := settle(p, tc.given); err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("settle(%v) = %v, want %q", tc.given, err, tc.want)
		}
	}
	if o, err := settle(p, Options{"n": "0"}); err != nil || o.Int("n") != 0 {
		t.Errorf("settle(n=0) = %v, %v", o, err)
	}
	o, err := settle(p, Options{"n": "4", "on": "true", "flags": "--a b"})
	if err != nil || o.Int("n") != 4 || !o.Bool("on") || !slices.Equal(o.Fields("flags"), []string{"--a", "b"}) || o["machine"] != "shirudo" {
		t.Errorf("settle = %v, %v", o, err)
	}
	if !slices.Equal(p.Rows(o), []string{"extra"}) {
		t.Errorf("rows %v", p.Rows(o))
	}
	// Both machines boot spin's 2048 MiB with nothing plugged, unless the run asks for another.
	for _, tc := range []struct {
		given        Options
		memory, plug string
	}{
		{nil, "2048", "0"},
		{Options{"machine": "plain"}, "2048", "0"},
		{Options{"memory": "128", "plugged": "2048"}, "128", "2048"},
	} {
		if o, err := settle(p, tc.given); err != nil || o["memory"] != tc.memory || o["plugged"] != tc.plug {
			t.Errorf("settle(%v) = memory %s plugged %s, %v; want %s and %s", tc.given, o["memory"], o["plugged"], err, tc.memory, tc.plug)
		}
	}
}

// A tree's own options replace the run's for its boots alone, so that two shapes are two
// trees of one interleaved run (#561). The rows and the login stay the run's.
func TestATreesShapeOptionsReplaceTheRunsForItsBoots(t *testing.T) {
	p := &shapes{recorder: recorder{phases: 1, rows: []string{"x"}}, seen: map[string]Options{}}
	ts := trees("start", "plug", "plain")
	ts[1].Manifest.Options = Options{"memory": "128", "plugged": "2048", "n": "7"}
	ts[2].Manifest.Options = Options{"machine": "plain"}
	r, err := Experiment{Probe: p, Trees: ts, Reps: 1, Options: Options{"cpus": "2"}, Scratch: t.TempDir(), Log: io.Discard}.Run(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if o := p.seen["start"]; o["memory"] != "2048" || o["plugged"] != "0" || o["cpus"] != "2" || o["machine"] != "shirudo" {
		t.Errorf("the tree without options booted %v", o)
	}
	if o := p.seen["plug"]; o["memory"] != "128" || o["plugged"] != "2048" || o["n"] != "7" || o["cpus"] != "2" {
		t.Errorf("the tree with memory=128 plugged=2048 booted %v", o)
	}
	if o := p.seen["plain"]; o["memory"] != "2048" || o["machine"] != "plain" || o["cpus"] != "2" {
		t.Errorf("the tree with machine=plain booted %v", o)
	}
	if r.Options["memory"] != "2048" || !strings.Contains(r.Table(), "plug: kernel release v1; qemu ; image ; spin-machine ; memory=128; n=7; plugged=2048;") {
		t.Errorf("the run's options %v, table:\n%s", r.Options, r.Table())
	}
	for o, says := range map[string]string{"login=lane": "login is the run's", "on=true": "a table compares the trees row by row", "memory=lane": "is a number", "nope=1": "takes no option", "machine=none": "machine is spin, shirudo or plain"} {
		name, value, _ := strings.Cut(o, "=")
		ts := trees("A")
		ts[0].Manifest.Options = Options{name: value}
		if _, err := (Experiment{Probe: p, Trees: ts, Reps: 1, Scratch: t.TempDir(), Log: io.Discard}).Run(t.Context()); err == nil || !strings.Contains(err.Error(), says) {
			t.Errorf("a tree setting %s: %v, want an error saying %q", o, err, says)
		}
	}
}

// shapes is a recorder that keeps the options each tree's measurement was handed.
type shapes struct {
	recorder
	seen map[string]Options
}

func (s *shapes) Measure(ctx context.Context, m *Measurement) error {
	s.seen[m.Tree.Name()] = m.Options
	return s.recorder.Measure(ctx, m)
}

// login=spin, the default, logs into every machine the experiment boots by spin's path, and lane
// by the image's own.
func TestTheLoginOptionIsHowEveryMachineIsLoggedInto(t *testing.T) {
	for login, spins := range map[string]bool{"": true, "spin": true, "lane": false} {
		p := &recorder{phases: 1, rows: []string{"x"}}
		o := Options{}
		if login != "" {
			o["login"] = login
		}
		if _, err := (Experiment{Probe: p, Trees: trees("A"), Reps: 2, Options: o, Scratch: t.TempDir(), Log: io.Discard}).Run(t.Context()); err != nil {
			t.Fatal(err)
		}
		if want := []bool{spins, spins}; !slices.Equal(p.spins, want) {
			t.Errorf("login=%q: by spin's path %v, want %v", login, p.spins, want)
		}
	}
}

// A probe boots the machine spin boots a workspace in unless the run asks for another: one vCPU
// of 16, 2048 MiB of 8 GiB with nothing plugged, sixteen hotplug disks (spin-stack/spin
// internal/runner/vmm/vmm.go), on the shirudo machine, with its initrd, a TPM of each boot's own,
// its lockdown and its root under the disk, after every other flag. The plain machine has none of
// them.
func TestBootArgsAreTheTreesInTheExperimentsShape(t *testing.T) {
	spins, err := settle(Probes["ssh-first"], Options{"machine": machineShirudo})
	if err != nil {
		t.Fatal(err)
	}
	m := &Measurement{Tree: trees("A")[0], Options: spins, Dir: "/m"}
	want := []string{"boot", "--release", "/A", "--disk", "/o.qcow2", "--memory", "2048", "--cpus", "1", "--max-memory", "8192",
		"--max-cpus", "16", "--hotplug-disks", "16", "--vsock-cid", "9",
		"--initrd", "/A/shirudo-machine/initrd.img", "--tpm", "/m/tpm1", "--lockdown", "shirudo", "--disk-under", "/A/shirudo-machine/rootfs.qcow2"}
	if got := m.BootArgs("/o.qcow2", "--vsock-cid", "9"); !slices.Equal(got, want) {
		t.Errorf("BootArgs = %v", got)
	}
	// The restore of that boot has a TPM of its own, and so would a second machine beside it.
	if got := m.BootArgs("/o.qcow2", "--restore"); !slices.Contains(got, "/m/tpm2") || slices.Contains(got, "/m/tpm1") {
		t.Errorf("a second boot of one measurement: %v", got)
	}
	if got := shapeOf(spins); got != "1 of 16 vCPUs, 2048 of 8192 MiB, 16 hotplug disks, spin's login, a TPM and shirudo" {
		t.Errorf("spin's shape is said %q", got)
	}
	if m.base() != "/A/shirudo-machine/rootfs.qcow2" {
		t.Errorf("the shirudo machine's overlays are over %s", m.base())
	}
	// The tree's flags come after the experiment's, and the shirudo machine's after them: a tree of a
	// traceable kernel asks for --lockdown=kernel, which the shirudo machine's lockdown replaces.
	traced := &Measurement{Tree: &Tree{Dir: "/T", Manifest: Manifest{Boot: []string{"--lockdown=kernel"}}}, Options: spins, Dir: "/m"}
	if got := traced.BootArgs("/o.qcow2"); slices.Index(got, "--lockdown") < slices.Index(got, "--lockdown=kernel") {
		t.Errorf("the shirudo machine's lockdown comes before a tree's: %v", got)
	}

	m.Options, err = settle(Probes["ssh-first"], Options{"machine": "plain"})
	if err != nil {
		t.Fatal(err)
	}
	want = []string{"boot", "--release", "/A", "--disk", "/o.qcow2", "--memory", "2048", "--cpus", "1", "--max-memory", "8192",
		"--max-cpus", "16", "--hotplug-disks", "16", "--vsock-cid", "9"}
	if got := m.BootArgs("/o.qcow2", "--vsock-cid", "9"); !slices.Equal(got, want) {
		t.Errorf("BootArgs of the plain machine = %v", got)
	}
	if got := shapeOf(m.Options); got != "1 of 16 vCPUs, 2048 of 8192 MiB, 16 hotplug disks, spin's login" {
		t.Errorf("the plain machine's shape is said %q", got)
	}
	if m.base() != "/A/image/rootfs.qcow2" || m.diskUnder() != nil {
		t.Errorf("the plain machine's overlays are over %s, opened with %v", m.base(), m.diskUnder())
	}
	m.Options, err = settle(Probes["ssh-first"], Options{"machine": "plain", "cpus": "2", "memory": "2048", "max-cpus": "0", "max-memory": "0",
		"hotplug-disks": "0", "plugged": "0", "login": "lane", "flags": "--cpu host"})
	if err != nil {
		t.Fatal(err)
	}
	want = []string{"boot", "--release", "/A", "--disk", "/o.qcow2", "--memory", "2048", "--cpus", "2", "--max-memory", "0",
		"--max-cpus", "0", "--hotplug-disks", "0", "--cpu", "host"}
	if got := m.BootArgs("/o.qcow2"); !slices.Equal(got, want) {
		t.Errorf("BootArgs in the shape asked for = %v", got)
	}
	if got := shapeOf(m.Options); got != shapeBefore+", --cpu host" {
		t.Errorf("the shape asked for is said %q", got)
	}
	// A ceiling of one is a ceiling, one hotplug disk is one, and a guest sized to one MiB is sized.
	if got := shapeOf(Options{"cpus": "1", "max-cpus": "1", "memory": "128", "max-memory": "1", "hotplug-disks": "1", "plugged": "1"}); got != "1 of 1 vCPUs, 128 of 1 MiB, 1 hotplug disks, sized to 1 MiB" {
		t.Errorf("ceilings of one are said %q", got)
	}
	// A tree's own boot flags come last, so a tree that names a CPU model is that model whatever
	// the experiment's flags say.
	named := &Measurement{Tree: &Tree{Dir: "/B", Manifest: Manifest{Boot: []string{"--cpu=Skylake-Server-v4"}}}, Options: m.Options}
	if got := named.BootArgs("/o.qcow2"); got[len(got)-1] != "--cpu=Skylake-Server-v4" {
		t.Errorf("BootArgs of a tree with boot flags = %v, want them last", got)
	}
	c := &checkpoint{cid: 42}
	m.Tree.Manifest.Append = "quiet"
	m.Key = &Key{}
	if got := c.bootFlags(m, "/s/q", "--held"); !slices.Equal(got, []string{"--vsock-cid", "42", "--qmp", "/s/q", "--console", "file:/s/q.console", "--append", "init=/sbin/init quiet", "--held"}) {
		t.Errorf("bootFlags = %v", got)
	}
	// On spin's path the handoff is PID 1, and a tree's own init= still comes after it.
	m.Key.SpinsPath = true
	if got := c.bootFlags(m, "/s/q"); got[len(got)-1] != "init="+spinHandoffInit+" quiet" {
		t.Errorf("bootFlags on spin's path = %v", got)
	}
}

// The table says the shape it booted, each tree's p50/p95 and lost, and each tree's Δ p50 against
// the first with its interval, within noise when that includes 0.
func TestTheTableIsEachTreesP50AndP95AndItsDistanceFromTheFirst(t *testing.T) {
	r := &Result{Probe: "p", About: "about", Reps: 3, Rows: []string{"x"}, Options: Options{"cpus": "2", "memory": "2048", "flags": "", "top": "5"},
		Metrics: []Metric{{"a", "ms", ""}, {"curve25519_in", "count", ""}},
		Trees:   []Manifest{{Name: "release", Parts: map[string]Part{"kernel": {Source: "release v1"}}, Edits: []NamedEdit{{Name: "lane"}}, Append: "q"}, {Name: "kaslr", Boot: []string{"--cpu=Cascadelake-Server-v5"}, Shirudo: &Part{Source: "made on d"}, Spin: &Part{Source: "made by spin v1"}}},
		Host:    Host{Name: "h", Instance: "c8id.4xlarge", CPU: "Xeon", CPUs: 16, Nested: true, ScratchDevice: "/dev/nvme1n1"}}
	for i, v := range []float64{100, 110, 300} {
		r.Samples = append(r.Samples, Sample{Tree: "release", Row: "x", Rep: i + 1, Values: map[string]float64{"a": v, "curve25519_in": 1}})
		r.Samples = append(r.Samples, Sample{Tree: "kaslr", Row: "x", Rep: i + 1, Values: map[string]float64{"a": v - 10.5}})
	}
	r.Samples[1].Values["curve25519_in"] = 0 // one boot of kaslr's: a Δ with no interval
	r.Samples = append(r.Samples, Sample{Tree: "kaslr", Row: "x", Rep: 4, Missed: "gone", Values: map[string]float64{"a": 1}})
	got := r.Table()
	for _, want := range []string{
		"p: about\n",
		"p50/p95 over 3 of each, interleaved, in 2 vCPUs, 2048 MiB, no hotplug disks; top=5; h on c8id.4xlarge (Xeon, 16 CPUs, nested true), scratch on /dev/nvme1n1",
		"  release          110/300                 1/1      0\n",
		"  kaslr           99.5/290                 0/0      1\n",
		"  Δ p50 against release [95% interval]: a change only when the interval excludes 0\n",
		"  kaslr      a ms                -10.5 [",
		"] within noise\n",
		"  kaslr      curve25519_in count -1.0, no interval from one boot\n",
		"    release: kernel release v1; qemu ; image ; spin-machine ; edit lane; append \"q\";\n",
		// A tree's own boot flag is said, even one alone: two trees of one release differ by it.
		"; boot \"--cpu=Cascadelake-Server-v5\"; shirudo made on d; machine made by spin v1;\n",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("the table has no %q:\n%s", want, got)
		}
	}
	// A second row the first tree booted and the second did not: no Δ.
	two := *r
	two.Rows = []string{"x", "y"}
	two.Samples = append(slices.Clone(r.Samples), Sample{Tree: "release", Row: "y", Rep: 1, Values: map[string]float64{"a": 5}})
	if got := two.Table(); !strings.Contains(got, "release, x") || !strings.Contains(got, "  kaslr, y   a ms                -\n") {
		t.Errorf("with two rows a line is not named by its row, or a row one tree has no boots of has a Δ:\n%s", got)
	}
	path := filepath.Join(t.TempDir(), "result.json")
	if err := r.Write(path); err != nil {
		t.Fatal(err)
	}
	back, err := ReadResult(path)
	if err != nil || len(back.Samples) != 7 || back.Host.Instance != "c8id.4xlarge" || back.Samples[6].Missed != "gone" {
		t.Errorf("read back: %+v, %v", back, err)
	}
	if _, err := ReadResult(filepath.Join(t.TempDir(), "none.json")); err == nil {
		t.Error("read a result that is not there")
	}
	write(t, path, []byte("{"))
	if _, err := ReadResult(path); err == nil {
		t.Error("read a result that is not JSON")
	}
	if err := r.Write(filepath.Join(t.TempDir(), "no/such/dir/result.json")); err == nil {
		t.Error("wrote into a directory that is not there")
	}
	for v, want := range map[float64]string{7: "7", 7.25: "7.2", 123.4: "123", 100.4: "100", 99.4: "99.4", 0.06: "0.1"} {
		if got := num(v); got != want {
			t.Errorf("num(%v) = %q, want %q", v, got, want)
		}
	}
}

const ringBufferSample = `[    0.000000] Linux version 7.3.5
[    0.010000] calling  acpi_init+0x0/0x420 @ 1
[    0.014000] initcall acpi_init+0x0/0x420 returned 0 after 4000 usecs
[    0.020000] initcall inet_init+0x0/0x2e0 returned 0 after 1500 usecs
[    0.060000] sched_clock: Marking stable (60000000, -1000000)->(73000000, -13000000)
[    0.080000] Freeing unused kernel image (initmem) memory: 2628K
[    0.090000] systemd-journald[62]: Collecting audit messages is disabled.
[    0.050000] a reprinted line going backwards
`

func TestTheRingBufferIsItsInitcallsItsGapsAndWhenTheKernelWasDone(t *testing.T) {
	p, err := parseRingBuffer(ringBufferSample)
	if err != nil {
		t.Fatal(err)
	}
	if p.total != 5500 || p.calls["acpi_init+0x0/0x420"] != 4000 || p.calls["inet_init+0x0/0x2e0"] != 1500 || math.Abs(p.freeing-0.093) > 1e-9 {
		t.Errorf("parsed %+v", p)
	}
	gaps := map[string]gap{}
	for _, g := range p.gaps {
		gaps[g.before] = g
	}
	journald := gaps["systemd-journald[]: Collecting audit messages is disabled."]
	if len(p.gaps) != 6 || journald.after != "Freeing unused kernel image (initmem) memory: 2628K" || journald.ms < 9.995 || journald.ms > 10.005 {
		t.Errorf("gaps %+v", p.gaps)
	}
	if _, err := parseRingBuffer("[    0.1] [    0.2] twice"); err == nil {
		t.Log("not a double stamp at six digits")
	}
	if _, err := parseRingBuffer("[    0.100000] sh[1]: [    0.000100] re-stamped"); err == nil || !strings.Contains(err.Error(), "two kernel stamps") {
		t.Errorf("a re-stamped dump: %v", err)
	}
	// printk's clock is 13 ms behind the kernel's from "Marking stable" on; without the line
	// nothing says by how much, and "Freeing" is refused rather than read short.
	if _, err := parseRingBuffer(strings.Replace(ringBufferSample, "Marking stable", "Marking", 1)); err == nil || !strings.Contains(err.Error(), "Marking stable") {
		t.Errorf("no Marking stable: %v", err)
	}
	if _, err := parseRingBuffer("[    0.100000] no initcalls here"); err == nil || !strings.Contains(err.Error(), "no initcall lines") {
		t.Errorf("no initcalls: %v", err)
	}
	if clip(strings.Repeat("x", 100)) != strings.Repeat("x", 88) || clip(strings.Repeat("x", 89)) != strings.Repeat("x", 88) ||
		clip("short") != "short" || tail("abcdef", 2) != "ef" || tail("ab", 5) != "ab" {
		t.Error("clip or tail")
	}
}

func TestInitcallsDetailRanksEachTreesInitcallsAndGaps(t *testing.T) {
	r := &Result{Options: Options{"top": "2"}, Trees: []Manifest{{Name: "A"}, {Name: "B"}}}
	for i, tr := range []string{"A", "B"} {
		r.Samples = append(r.Samples, Sample{Tree: tr, Detail: map[string]float64{
			"initcall\x00acpi_init+0x0/0x420": 4 + float64(i), "initcall\x00slow_init+0x0/0x10": 9, "initcall\x00fast_init+0x0/0x10": 1,
			"gap\x00before it\x00after it": 30, "gap\x00x\x00y": 2,
		}})
	}
	// B's own ranking: its acpi_init, 5, not A's 4 with it.
	r.Samples = append(r.Samples, Sample{Tree: "B", Detail: map[string]float64{"initcall\x00b_only+0x0/0x10": 50}})
	got := initcalls{}.Detail(r)
	if !strings.Contains(got, "  B\n   GAP P50      P95  BETWEEN (ms)\n     30.00    30.00  after:  before it") ||
		!strings.Contains(got, "     50.00    50.00  b_only+0x0/0x10\n      9.00     9.00  slow_init") {
		t.Errorf("B's own ranking is not its own:\n%s", got)
	}
	if strings.Count(got, "b_only") != 1 {
		t.Errorf("B's initcall was listed under A:\n%s", got)
	}
	// With no top, thirty initcalls a tree: of 31, the fastest is left out.
	many := map[string]float64{}
	for i := range 31 {
		many[fmt.Sprintf("initcall\x00f%02d_init+0x0/0x10", i)] = float64(100 - i)
	}
	all := (initcalls{}).Detail(&Result{Options: Options{}, Trees: []Manifest{{Name: "A"}}, Samples: []Sample{{Tree: "A", Detail: many}}})
	if !strings.Contains(all, "f29_init") || strings.Contains(all, "f30_init") {
		t.Errorf("with no top, not thirty initcalls:\n%s", all)
	}
	r.Options = Options{"top": "2"}
	for _, want := range []string{
		"  acpi_init                            4.00           5.00\n",
		"  inet_init                               -              -\n",
		"  A\n   GAP P50      P95  BETWEEN (ms)\n     30.00    30.00  after:  before it\n                     before: after it\n       P50      P95  INITCALL\n      9.00     9.00  slow_init+0x0/0x10\n      4.00     4.00  acpi_init+0x0/0x420\n",
		"     30.00    30.00  after:  before it\n                     before: after it\n",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("the detail has no %q:\n%s", want, got)
		}
	}
	if strings.Contains(got, "fast_init") || strings.Contains(got, "after:  x\n") {
		t.Errorf("top=2 listed more than two initcalls or one gap:\n%s", got)
	}
}

func TestReadUntilReturnsOnceTheMarkerIsThere(t *testing.T) {
	if got, err := readUntil(strings.NewReader("a b END c"), "END", time.Second); err != nil || got != "a b END c" {
		t.Errorf("readUntil = %q, %v", got, err)
	}
	if got, err := readUntil(strings.NewReader("no marker"), "END", time.Second); err == nil || !strings.Contains(err.Error(), "ended before") || got != "no marker" {
		t.Errorf("at EOF: %q, %v", got, err)
	}
	r, w := io.Pipe()
	defer func() { _ = w.Close() }()
	if _, err := readUntil(r, "END", 20*time.Millisecond); err == nil || !strings.Contains(err.Error(), "never saw") {
		t.Errorf("a console that says nothing: %v", err)
	}
	// A console that stops short of the marker: what it said is the tail a lost boot is read by.
	r, w = io.Pipe()
	defer func() { _ = w.Close() }()
	go func() { _, _ = w.Write([]byte("Freeing unused kernel image")) }()
	if got, err := readUntil(r, "END", 200*time.Millisecond); err == nil || got != "Freeing unused kernel image" {
		t.Errorf("a console that stopped short: %q, %v", got, err)
	}
}

func TestALoginKeyGoesIntoTheOverlayOwnedBySpin(t *testing.T) {
	k, err := NewKey()
	if err != nil {
		t.Fatal(err)
	}
	e := k.Edit()
	if !strings.Contains(e.Setup, "printf '%s' '"+string(k.public)+"'") || !strings.Contains(e.Setup, "chmod 600") ||
		!strings.Contains(e.Files["/etc/systemd/system/serial-getty@ttyS0.service.d/zz-bench.conf"], "SPIN-READY-login") ||
		!strings.Contains(e.Files["/etc/systemd/system/sshd@.service.d/keygen.conf"], "After=spin-machine-sshd-keygen.service") {
		t.Errorf("the key's edit: %+v", e)
	}
	for range 50 {
		if c := NewCID(); c < 100000 || c >= 100000+1<<20 {
			t.Fatalf("cid %d out of its range", c)
		}
	}
	d, err := shortDir()
	if err != nil || !strings.HasPrefix(d, "/tmp/lab") || len(d) > 30 {
		t.Errorf("shortDir = %q, %v", d, err)
	}
	_ = os.RemoveAll(d)
	var c vsockConn
	if c.LocalAddr().Network() != "vsock" || c.RemoteAddr().String() != "vsock" {
		t.Error("vsock addresses")
	}
	if (&MissError{Why: "w"}).Error() != "w" {
		t.Error("MissError")
	}
}

// The service login=spin installs for spin's supervisor is one the image's login target wants by
// name, as it wants spin's: a stand-in the target did not name started with multi-user.target,
// after the login's target, and measured that wiring rather than the machine (#598).
func TestTheImageStartsLoginSpinsSupervisorWithTheLogin(t *testing.T) {
	b, err := os.ReadFile("../../image/mkosi.extra/usr/local/lib/spin-base/rootfs/usr/lib/systemd/system/spin-machine-login.target")
	if err != nil {
		t.Fatal(err)
	}
	var wanted []string
	for _, line := range strings.Split(string(b), "\n") {
		if units, ok := strings.CutPrefix(line, "Wants="); ok {
			wanted = append(wanted, strings.Fields(units)...)
		}
	}
	var installed []string
	for path := range spinsPath.Files {
		if dir, unit := filepath.Split(path); dir == "/etc/systemd/system/" && strings.HasSuffix(unit, ".service") {
			installed = append(installed, unit)
		}
	}
	if len(installed) != 1 || !slices.Contains(wanted, installed[0]) {
		t.Errorf("login=spin installs %q; the login target wants %q", installed, wanted)
	}
}

// spin's login is root's, through a forwarder from vsock to ssh.service with Nagle off on its
// loopback side, systemd's own vsock sshd masked and spin's handoff as PID 1; the lane's is spin's,
// with no forwarder, booting systemd.
func TestSpinsLoginIsRootThroughAForwarderToSSHService(t *testing.T) {
	k, err := NewKey()
	if err != nil {
		t.Fatal(err)
	}
	if k.User() != "spin" || len(k.Edits()) != 1 || k.Init() != "/sbin/init" {
		t.Errorf("the lane's login: %s, %d edits, init %s", k.User(), len(k.Edits()), k.Init())
	}
	k.SpinsPath = true
	e := k.Edits()
	if k.User() != "root" || len(e) != 4 || k.Init() != spinHandoffInit || e[3].Files[spinHandoffInit] == "" {
		t.Fatalf("spin's login: %s, %d edits, init %s", k.User(), len(e), k.Init())
	}
	fwd := e[2].Files["/etc/systemd/system/spin-supervisor.service"]
	if !slices.Equal(e[2].Mask, []string{"sshd-vsock.socket"}) || !strings.Contains(fwd, "TCP:127.0.0.1:22,nodelay") ||
		!strings.Contains(fwd, "After=ssh.service") || !strings.Contains(e[1].Setup, "/root/.ssh/authorized_keys") ||
		e[2].Links["/etc/systemd/system/multi-user.target.wants/spin-supervisor.service"] == "" {
		t.Errorf("spin's path: %+v %+v", e[1], e[2])
	}
	o, err := settle(Probes["ssh-first"], Options{"plugged": "4096", "login": "spin", "machine": machineShirudo})
	if err != nil {
		t.Fatal(err)
	}
	if got := shapeOf(o); got != "1 of 16 vCPUs, 2048 of 8192 MiB, 16 hotplug disks, sized to 4096 MiB, spin's login, a TPM and shirudo" {
		t.Errorf("spin's shape sized, logged into as spin does, is said %q", got)
	}
	if n := plugNeeds(o); !slices.Contains(n, Need{"memory", "to"}) || plugNeeds(Options{"plugged": "0"}) != nil {
		t.Errorf("sizing needs %v", n)
	}
	if err := (&Measurement{Options: Options{"plugged": "0"}}).Plug("/nonexistent")(); err != nil {
		t.Errorf("a guest left at its memory: %v", err)
	}
}

// Every probe that boots spin's shape sizes the guest as the shape says: initcalls, which did not,
// lost 7 of 80 boots of a guest left at 128 MiB in the release reports of 2026-11-20, while its
// record said "sized to 2048 MiB". A probe's Needs naming memory --to is what says it plugs.
func TestEveryProbeInSpinsShapeSizesItsGuest(t *testing.T) {
	for _, name := range ProbeNames() {
		p := Probes[name]
		if !slices.ContainsFunc(p.Options(), func(o Option) bool { return o.Name == "plugged" }) {
			continue
		}
		if !slices.Contains(p.Needs(Options{"plugged": "2048"}), Need{"memory", "to"}) {
			t.Errorf("%s boots spin's shape and never sizes its guest", name)
		}
		if slices.Contains(p.Needs(Options{"plugged": "0"}), Need{"memory", "to"}) {
			t.Errorf("%s sizes a guest the options leave at its memory", name)
		}
	}
	if got := (&Measurement{Options: Options{"plugged": "2048"}}).qmpToPlug("/s/m.qmp"); !slices.Equal(got, []string{"--qmp", "/s/m.qmp"}) {
		t.Errorf("a sized boot's monitor: %v", got)
	}
	if got := (&Measurement{Options: Options{"plugged": "0"}}).qmpToPlug("/s/m.qmp"); got != nil {
		t.Errorf("a boot left at its memory opens a monitor: %v", got)
	}
}

// A state's data is read and its holes are not: a mapped-ram state is as long as the machine's
// RAM ceiling and mostly holes. Data that ends the file, and a file of no data, are read too.
func TestAStatesDataIsReadAndASocketWaitedFor(t *testing.T) {
	path := filepath.Join(t.TempDir(), "state")
	f, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	for _, at := range []int64{0, 64 << 20, 1 << 30} { // three extents of 1.5 MiB, holes between and after
		if _, err := f.WriteAt(bytes.Repeat([]byte("s"), 1<<20+1<<19), at); err != nil {
			t.Fatal(err)
		}
	}
	if err := f.Truncate(2 << 30); err != nil {
		t.Fatal(err)
	}
	_ = f.Close()
	if d, n, err := readData(path); err != nil || d <= 0 || n != 3*(1<<20+1<<19) {
		t.Errorf("readData = %v, %d bytes, %v", d, n, err)
	}
	tail := filepath.Join(t.TempDir(), "tail")
	write(t, tail, bytes.Repeat([]byte("s"), 3<<20))
	if _, n, err := readData(tail); err != nil || n != 3<<20 {
		t.Errorf("readData of data to the end = %d bytes, %v", n, err)
	}
	empty := filepath.Join(t.TempDir(), "empty")
	if err := os.WriteFile(empty, nil, 0o644); err != nil || os.Truncate(empty, 1<<30) != nil {
		t.Fatal(err)
	}
	if _, n, err := readData(empty); err != nil || n != 0 {
		t.Errorf("readData of holes alone = %d bytes, %v", n, err)
	}
	if _, _, err := readData(filepath.Join(t.TempDir(), "none")); err == nil {
		t.Error("read a state that is not there")
	}
	dir, err := shortDir()
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = os.RemoveAll(dir) }()
	sock := filepath.Join(dir, "q")
	if err := waitSocket(sock, time.Now().Add(10*time.Millisecond)); err == nil {
		t.Error("waited for a socket nothing listens on")
	}
	l, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = l.Close() }()
	go func() {
		for {
			c, err := l.Accept()
			if err != nil {
				return
			}
			_ = c.Close()
		}
	}()
	if err := waitSocket(sock, time.Now().Add(time.Second)); err != nil {
		t.Errorf("waitSocket: %v", err)
	}
}

func TestTheProbesAreTheGoalsAndTheKernels(t *testing.T) {
	if got := ProbeNames(); !slices.Equal(got, []string{"bootchart", "density", "exits", "initcalls", "ledger", "prestart", "restore-first", "restore-together", "run-delay", "ssh-first", "transport", "usage"}) {
		t.Errorf("probes %v", got)
	}
	for _, name := range ProbeNames() {
		p := Probes[name]
		o, err := settle(p, nil)
		if err != nil || p.About() == "" || len(p.Metrics()) == 0 || len(p.Rows(o)) == 0 || p.Phases() < 1 {
			t.Errorf("%s: %v", name, err)
		}
		// A result names its probe by Name, and lab show finds its detail by that name.
		if p.Name() != name {
			t.Errorf("Probes[%q] is named %q", name, p.Name())
		}
	}
	rf := Probes["restore-first"]
	if !slices.Equal(rf.Rows(Options{}), []string{"evicted", "cached"}) || rf.Phases() != 2 {
		t.Error("restore-first's rows")
	}
	if Probes["prestart"].Phases() != 2 || Probes["ssh-first"].Phases() != 1 || Probes["initcalls"].Phases() != 1 || Probes["transport"].Phases() != 2 || Probes["usage"].Phases() != 1 || Probes["bootchart"].Phases() != 1 || Probes["ledger"].Phases() != 1 || Probes["exits"].Phases() != 1 {
		t.Error("phases")
	}
}

// mounts are this host's mount points of each filesystem type, from /proc/mounts.
func mounts(t *testing.T) map[string][]string {
	t.Helper()
	b, err := os.ReadFile("/proc/mounts")
	if err != nil {
		t.Fatal(err)
	}
	out := map[string][]string{}
	for line := range strings.Lines(string(b)) {
		if f := strings.Fields(line); len(f) > 2 {
			out[f[2]] = append(out[f[2]], f[1])
		}
	}
	return out
}

func TestATmpfsIsKnownByItsFilesystem(t *testing.T) {
	m := mounts(t)
	if len(m["tmpfs"]) == 0 {
		t.Fatal("this host mounts no tmpfs to ask about")
	}
	if !isTmpfs(m["tmpfs"][0]) {
		t.Errorf("%s is a tmpfs and was not taken for one", m["tmpfs"][0])
	}
	if isTmpfs("/proc") || isTmpfs("/nonexistent") {
		t.Error("procfs, or nothing, taken for a tmpfs")
	}
}

func TestTheScratchIsTMPDIROnADiskOrTheLabsOwn(t *testing.T) {
	t.Setenv("GITHUB_ACTIONS", "")
	m := mounts(t)
	lab := filepath.Join(t.TempDir(), "lab") // before TMPDIR moves: TempDir is made under it
	// A TMPDIR on a tmpfs is not taken: overlays and states there are held in RAM.
	t.Setenv("TMPDIR", m["tmpfs"][0])
	if got, err := Scratch(lab); err != nil || got != filepath.Join(lab, "scratch") || !fileExists(got) {
		t.Errorf("Scratch with TMPDIR on a tmpfs = %s, %v", got, err)
	}
	t.Setenv("TMPDIR", "")
	if got, err := Scratch(lab); err != nil || got != filepath.Join(lab, "scratch") {
		t.Errorf("Scratch with no TMPDIR = %s, %v", got, err)
	}
	if _, err := Scratch("/proc/no/such/lab"); err == nil {
		t.Error("a scratch directory was made where none can be")
	}
	// A TMPDIR on a disk is taken: the root filesystem is one on every host this runs on.
	if isTmpfs("/") {
		t.Skip("/ is a tmpfs here")
	}
	t.Setenv("TMPDIR", "/")
	if got, err := Scratch(lab); err != nil || got != "/" {
		t.Errorf("Scratch with TMPDIR on a disk = %s, %v", got, err)
	}
}

func TestDispatchAsksForItsOwnRun(t *testing.T) {
	got := dispatchArgs("o/r", "main", map[string]string{"trees": "a=b; c=d", "probe": "ssh-first"})
	want := []string{"api", "-X", "POST", "repos/o/r/actions/workflows/lab.yml/dispatches", "-f", "ref=main",
		"-F", "return_run_details=true", "-f", "inputs[probe]=ssh-first", "-f", "inputs[trees]=a=b; c=d"}
	if !slices.Equal(got, want) {
		t.Errorf("dispatchArgs = %v", got)
	}
	r, err := dispatched([]byte(`{"workflow_run_id":44932104455,"run_url":"https://api.github.com/repos/o/r/actions/runs/44932104455","html_url":"https://github.com/o/r/actions/runs/44932104455"}`))
	if err != nil || r.ID != 44932104455 || r.URL != "https://github.com/o/r/actions/runs/44932104455" {
		t.Errorf("dispatched = %+v, %v", r, err)
	}
	for _, answer := range []string{"", "{}"} {
		if _, err := dispatched([]byte(answer)); err == nil {
			t.Errorf("%q was taken for a run", answer)
		}
	}
}

// A check's outcome is in its step's lines, which the steps after it would push out of the job
// log's tail.
func TestAStepsTailIsItsOwnLines(t *testing.T) {
	log := []byte(strings.Join([]string{
		"T1 ##[group]Run actions/checkout@3d3c",
		"T2 checked out",
		"T3 ##[group]Run task lab:ci",
		"T4 === RUN   TestX",
		"T5 --- PASS: TestX",
		"T6 ok",
		"T7 ##[group]Run actions/upload-artifact@cf43",
		"T8 uploaded",
	}, "\n") + "\n")
	for _, tc := range []struct {
		step string
		n    int
		want string
	}{
		{"task lab:ci", 2, "T5 --- PASS: TestX\nT6 ok"},
		{"task lab:ci", 10, "T3 ##[group]Run task lab:ci\nT4 === RUN   TestX\nT5 --- PASS: TestX\nT6 ok"},
		{"task lab", 1, "T8 uploaded"},
	} {
		if got := StepTail(log, tc.step, tc.n); got != tc.want {
			t.Errorf("StepTail(%q, %d) = %q, want %q", tc.step, tc.n, got, tc.want)
		}
	}
}
