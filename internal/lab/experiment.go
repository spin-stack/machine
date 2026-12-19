// SPDX-License-Identifier: Apache-2.0

package lab

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"time"
)

// Experiment is a probe run over trees, repetitions of each, interleaved.
type Experiment struct {
	Probe   Probe
	Trees   []*Tree
	Reps    int
	Options Options
	// Scratch is where overlays and states go: a disk, never a tmpfs that holds them in RAM.
	Scratch string
	// Keep is where a probe keeps files a person reads beside the result, such as a chart of a
	// boot: the result's own directory.
	Keep string
	Log  io.Writer
	// Spin fetches the released spin that makes the spin machine, asked only when the options
	// boot it.
	Spin func(context.Context) (*Spin, error)
}

// Run measures every tree, interleaved - repetition after repetition, each tree and row in turn,
// the only comparison a host whose speed drifts from one minute to the next leaves honest - and
// returns what it recorded. A lost measurement is in the result as a miss; an error is an
// experiment that could not go on.
func (e Experiment) Run(ctx context.Context) (*Result, error) {
	if len(e.Trees) == 0 {
		return nil, errNoTrees
	}
	if e.Reps < 1 {
		return nil, fmt.Errorf("an experiment repeats each measurement at least once, not %d times", e.Reps)
	}
	opts, err := settle(e.Probe, e.Options)
	if err != nil {
		return nil, err
	}
	treeOpts := map[*Tree]Options{}
	for _, t := range e.Trees {
		o, err := optionsOf(e.Probe, e.Options, opts, t)
		if err != nil {
			return nil, err
		}
		if err := CanRun(e.Probe, o, t); err != nil {
			return nil, fmt.Errorf("tree %s cannot run %s: %w", t.Name(), e.Probe.Name(), err)
		}
		treeOpts[t] = o
	}
	// A tree's machine is made before anything is measured: its shirudo machine the first time an
	// experiment boots it, its manifest saying so in the result, and spin's by spin for each
	// experiment that boots it, its Spec checked to boot on the tree as spin made it.
	spins := map[*Tree]*spinMachine{}
	defer func() {
		for _, sm := range spins {
			if sm != nil {
				unmountSealed(sm.dir)
			}
		}
	}()
	var spin *Spin
	for i, t := range e.Trees {
		machine := madeMachine(e.Probe.Needs(treeOpts[t]), treeOpts[t])
		switch machine {
		case machineShirudo:
			err = t.makeShirudo(ctx, e.Scratch, e.Log)
		case machineSpin:
			if spin == nil {
				if e.Spin == nil {
					return nil, fmt.Errorf("tree %s boots spin's machine, and the experiment was given no spin release to make it", t.Name())
				}
				if spin, err = e.Spin(ctx); err != nil {
					return nil, fmt.Errorf("the spin release that makes spin's machine: %w", err)
				}
			}
			spins[t], err = t.makeSpin(ctx, spin, filepath.Join(e.Scratch, fmt.Sprintf("spin%d", i)), treeOpts[t], e.Log)
		}
		if err != nil {
			return nil, &unmadeError{treeMachine{t, machine}, err}
		}
	}
	key, err := NewKey()
	if err != nil {
		return nil, err
	}
	switch opts["login"] {
	case "", "lane":
	case "spin":
		key.SpinsPath = true
	default:
		return nil, fmt.Errorf("%s's option login is lane or spin, not %q", e.Probe.Name(), opts["login"])
	}
	r := &Result{Probe: e.Probe.Name(), About: e.Probe.About(), Options: opts, Reps: e.Reps,
		Rows: e.Probe.Rows(opts), Metrics: e.Probe.Metrics(), Host: ReadHost(e.Scratch), Started: time.Now().UTC()}
	for _, t := range e.Trees {
		r.Trees = append(r.Trees, t.Manifest)
	}

	// made is every measurement, cleaned up at the end; ms are the ones the phases measure.
	var made, ms []*Measurement
	defer func() {
		for _, m := range made {
			for i := len(m.cleanup) - 1; i >= 0; i-- {
				m.cleanup[i]()
			}
		}
	}()
	measurement := func(t *Tree, row string, rep int) (*Measurement, error) {
		dir, err := os.MkdirTemp(e.Scratch, "m")
		if err != nil {
			return nil, fmt.Errorf("making a measurement's directory under %s: %w", e.Scratch, err)
		}
		socks, err := shortDir()
		if err != nil {
			return nil, err
		}
		m := &Measurement{Tree: t, Row: row, Rep: rep, Options: treeOpts[t], Dir: dir, Socks: socks, Keep: e.Keep, Key: key, Spin: spin, spin: spins[t],
			values: map[string]float64{}, detail: map[string]float64{}, log: e.Log}
		m.Cleanup(removeAll(dir))
		m.Cleanup(removeAll(socks))
		made = append(made, m)
		return m, nil
	}
	for rep := range e.Reps {
		for _, t := range e.Trees {
			for _, row := range r.Rows {
				m, err := measurement(t, row, rep)
				if err != nil {
					return nil, err
				}
				ms = append(ms, m)
			}
		}
	}
	// Every measurement of a tree still to come is lost with a refusal of it, said once.
	refuse := func(m *Measurement, why string) {
		for _, o := range ms {
			if o.Tree == m.Tree && o.missed == "" {
				o.missed = "refused: " + why
			}
		}
		m.Logf("refused, and its measurements still to come with it: %s", why)
	}
	for _, t := range e.Trees {
		if !bootsShirudo(e.Probe.Needs(treeOpts[t]), treeOpts[t]) {
			continue
		}
		m, err := measurement(t, "before measuring", 0)
		if err != nil {
			return nil, err
		}
		if err := m.warmDigests(); err != nil {
			return nil, fmt.Errorf("tree %s: %w", t.Name(), err)
		}
	}
	// A probe that restores hands every restore its tree's record (Measurement.Target), read once
	// for each tree before anything is measured, as spin reads its host's when its runner starts. On
	// spin's machine each restore asks the machine it restores into, as spin's resume of a machine
	// with a TPM does.
	if slices.ContainsFunc(e.Probe.Needs(opts), func(n Need) bool { return n.Command == "restore" }) {
		for _, t := range e.Trees {
			if treeOpts[t]["machine"] == machineSpin {
				continue
			}
			m, err := measurement(t, "before measuring", 0)
			if err != nil {
				return nil, err
			}
			target, err := readTarget(m)
			var refused *RefusedError
			switch {
			case errors.As(err, &refused):
				refuse(m, refused.Why)
			case err != nil:
				return nil, fmt.Errorf("reading tree %s's record: %w", t.Name(), err)
			case target == "":
				m.Logf("its spin-machine cannot print the machine's record or take one: each restore asks the machine it restores into")
			default:
				m.Logf("the machine's record read, and handed to every restore")
			}
			for _, o := range ms {
				if o.Tree == t {
					o.Target = target
				}
			}
		}
	}
	for phase := range e.Probe.Phases() {
		for _, m := range ms {
			if m.missed != "" {
				continue
			}
			if err := ctx.Err(); err != nil {
				return nil, err
			}
			m.Phase = phase
			err := e.Probe.Measure(ctx, m)
			var miss *MissError
			var refused *RefusedError
			switch {
			case errors.As(err, &miss):
				m.missed = miss.Why
				m.Logf("lost: %s", miss.Why)
			case errors.As(err, &refused):
				refuse(m, refused.Why)
			case err != nil:
				return nil, fmt.Errorf("%s, %s, repetition %d: %w", m.Tree.Name(), m.Row, m.Rep+1, err)
			}
		}
	}
	for _, m := range ms {
		s := Sample{Tree: m.Tree.Name(), Row: m.Row, Rep: m.Rep + 1, Values: m.values, Detail: m.detail, Missed: m.missed}
		if s.Missed != "" {
			s.Detail = nil // a missed sample is in no table, Values' or a probe's Detail's (#1089)
		}
		r.Samples = append(r.Samples, s)
	}
	r.Finished = time.Now().UTC()
	return r, nil
}

// BootsSpin is whether a run of p with the options run, or a tree of it with the options of one of
// trees, boots spin's machine: what a process needs a SpinNet for.
func BootsSpin(p Probe, run Options, trees ...Options) bool {
	i := slices.IndexFunc(p.Options(), func(o Option) bool { return o.Name == "machine" })
	if i < 0 {
		return false
	}
	machine := cmp.Or(run["machine"], p.Options()[i].Default)
	return machine == machineSpin || slices.ContainsFunc(trees, func(o Options) bool { return o["machine"] == machineSpin })
}

// madeMachine is the machine a probe whose needs are needs, run with options o, makes of a tree
// before it measures it: the shirudo machine, spin's, or none, for the plain machine or a probe
// that boots nothing.
func madeMachine(needs []Need, o Options) string {
	if bootsShirudo(needs, o) {
		return machineShirudo
	}
	if o["machine"] == machineSpin {
		return machineSpin
	}
	return ""
}

// treeMachine is a tree's machine of one kind, which an experiment makes of it (madeMachine).
type treeMachine struct {
	tree    *Tree
	machine string
}

// unmadeError is a tree's machine an experiment could not make, which stops it before anything is
// measured, and why: a ladder's cell (RunLadder).
type unmadeError struct {
	treeMachine
	err error
}

func (e *unmadeError) Error() string {
	return fmt.Sprintf("making tree %s's %s machine: %v", e.tree.Name(), e.machine, e.err)
}

// optionsOf is the options tree t boots with: those the run was given, with the tree's own in their
// place, settled again, so that a tree's typo fails as the run's does; run is the run's settled.
// The rows and the login stay the run's, one for every tree, since a table compares the trees row
// by row and one key logs into every machine: a tree's option that would change either is refused.
func optionsOf(p Probe, given, run Options, t *Tree) (Options, error) {
	if len(t.Manifest.Options) == 0 {
		return run, nil
	}
	if _, ok := t.Manifest.Options["login"]; ok {
		return nil, fmt.Errorf("tree %s: login is the run's, since one key logs into every machine of it", t.Name())
	}
	o := Options{}
	maps.Copy(o, given)
	maps.Copy(o, t.Manifest.Options)
	o, err := settle(p, o)
	if err != nil {
		return nil, fmt.Errorf("tree %s: %w", t.Name(), err)
	}
	if !slices.Equal(p.Rows(o), p.Rows(run)) {
		return nil, fmt.Errorf("tree %s: its options make the rows %v, and the run's are %v: a table compares the trees row by row", t.Name(), p.Rows(o), p.Rows(run))
	}
	return o, nil
}

// Scratch is where an experiment's overlays and states go, and the device that is: TMPDIR when it
// is on a disk, else the host's instance store on a bench runner, else dir.
func Scratch(dir string) (string, error) {
	if t := os.Getenv("TMPDIR"); t != "" && !isTmpfs(t) {
		return t, nil
	}
	if os.Getenv("GITHUB_ACTIONS") == "true" { // mutate-exempt: off a runner with an instance store, runnerScratch is this same directory
		return runnerScratch(dir)
	}
	return labScratch(dir)
}

// runnerScratch is a bench runner's instance store, or the lab's own directory where it has none.
//
// mutate-lane: TestTheScratchOnABenchRunnerIsItsInstanceStore
func runnerScratch(dir string) (string, error) {
	if d, err := instanceStore(); err != nil || d != "" {
		return d, err
	}
	return labScratch(dir)
}

// labScratch is dir's scratch directory, made.
func labScratch(dir string) (string, error) {
	d := filepath.Join(dir, "scratch")
	if err := os.MkdirAll(d, 0o755); err != nil {
		return "", fmt.Errorf("making %s: %w", d, err)
	}
	return d, nil
}
