// SPDX-License-Identifier: Apache-2.0

package lab

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"slices"
	"strings"
)

// Goal is the first login a cold boot and a restore are measured against (docs/measuring.md, "The goal").
const Goal = 100.0

// Ladder is releases measured together: each goal probe over every release that can run it,
// interleaved on one host. It is how the machine's evolution is read - a release's numbers
// against another's taken the same hour on the same instance - where comparing two reports taken
// on different days said v20261119.02 accepted SSH 7.3% later than v20261119.01 and the bench,
// interleaved, said it did not (labs 44583379559, 44600043625).
type Ladder struct {
	// Releases are oldest first, as the table reads.
	Releases []string  `json:"releases"`
	Results  []*Result `json:"results"`
	// Cannot is, by probe, the releases whose spin-machine cannot run it and why: a release from
	// before a probe's commands is a cell that says so, never a row dropped.
	Cannot map[string]map[string]string `json:"cannot,omitempty"`
}

// ladderProbes are what a ladder runs, in order: the two goal numbers and the prestarted ones
// (prestart), and the kernel's time for the diagnostics.
var ladderProbes = []string{"ssh-first", "restore-first", "prestart", "initcalls"}

// RunLadder measures trees, oldest release first, with each ladder probe over those whose
// spin-machine can run it.
func RunLadder(ctx context.Context, trees []*Tree, reps int, scratch string, log io.Writer) (*Ladder, error) {
	l := &Ladder{Cannot: map[string]map[string]string{}}
	for _, t := range trees {
		l.Releases = append(l.Releases, t.Name())
	}
	// unmade is why a tree's shirudo machine could not be made, so that no later probe makes it
	// again: one cut short leaves a tree that would make it again, for up to a quarter of an hour.
	unmade := map[*Tree]string{}
	for _, name := range ladderProbes {
		p := Probes[name]
		opts, err := settle(p, nil)
		if err != nil {
			return nil, err
		}
		var can []*Tree
		for _, t := range trees {
			why := ""
			if err := CanRun(p, opts, t); err != nil {
				why = err.Error()
			} else if bootsShirudo(p.Needs(opts), opts) {
				why = l.makeShirudo(ctx, t, unmade, scratch, log)
			}
			if why != "" {
				if l.Cannot[name] == nil {
					l.Cannot[name] = map[string]string{}
				}
				l.Cannot[name][t.Name()] = why
				continue
			}
			can = append(can, t)
		}
		if len(can) == 0 {
			continue
		}
		_, _ = fmt.Fprintf(log, "ladder: %s over %d of %d releases\n", name, len(can), len(trees))
		r, err := Experiment{Probe: p, Trees: can, Reps: reps, Scratch: scratch, Log: log}.Run(ctx)
		if err != nil {
			return nil, fmt.Errorf("the ladder's %s: %w", name, err)
		}
		l.Results = append(l.Results, r)
	}
	return l, nil
}

// makeShirudo makes t's shirudo machine before an experiment boots it, and is why it could not, as
// a cell says it: the refusal's first line, with the whole of it, the guest's console, in log once.
// A release whose machine cannot be made is a cell, as one whose spin-machine lacks a flag is, and
// never a ladder lost with it (#882).
func (l *Ladder) makeShirudo(ctx context.Context, t *Tree, unmade map[*Tree]string, scratch string, log io.Writer) string {
	if why, ok := unmade[t]; ok {
		return why
	}
	err := t.makeShirudo(ctx, scratch, log)
	if err == nil {
		return ""
	}
	_, _ = fmt.Fprintf(log, "ladder: %s's shirudo machine could not be made: %v\n", t.Name(), err)
	first, _, _ := strings.Cut(err.Error(), "\n")
	unmade[t] = "its shirudo machine could not be made: " + first
	return unmade[t]
}

// FloorSuffix names the no-systemd floor's tree after the release it is made of: the release with no
// systemd before sshd (the floor edit, booted with FloorAppend). It is a bound and never a
// candidate (AGENTS.md, "What must not break"), measured with every release because a bound that
// is not re-measured stops being one (docs/measuring.md, rule 8).
const (
	FloorSuffix = "-floor"
	FloorAppend = "init=/usr/local/sbin/spin-floor"
	floorProbe  = "floor"
)

// MeasureFloor measures the no-systemd floor beside release, interleaved: ssh-first over release
// and floor, both logging in by the lane, which the floor's sshd serves. The result is the
// ladder's "floor", so that it is never read as the ladder's ssh-first, which logs in by spin's
// path. A release whose spin-machine cannot run it is in Cannot, as a ladder probe is.
func (l *Ladder) MeasureFloor(ctx context.Context, release, floor *Tree, reps int, scratch string, log io.Writer) error {
	p := Probes["ssh-first"]
	opts, err := settle(p, Options{"login": "lane"})
	if err != nil {
		return err
	}
	for _, t := range []*Tree{release, floor} {
		if err := CanRun(p, opts, t); err != nil {
			if l.Cannot[floorProbe] == nil {
				l.Cannot[floorProbe] = map[string]string{}
			}
			l.Cannot[floorProbe][release.Name()] = err.Error()
			return nil
		}
	}
	_, _ = fmt.Fprintf(log, "ladder: the no-systemd floor beside %s\n", release.Name())
	r, err := Experiment{Probe: p, Trees: []*Tree{release, floor}, Reps: reps, Options: opts, Scratch: scratch, Log: log}.Run(ctx)
	if err != nil {
		return fmt.Errorf("the ladder's floor: %w", err)
	}
	r.Probe = floorProbe
	l.Results = append(l.Results, r)
	return nil
}

// LadderReleases are the n newest of tags (newest first, as gh lists them) up to and including
// newest - all of them when newest is empty - oldest first.
func LadderReleases(tags []string, newest string, n int) ([]string, error) {
	if newest != "" {
		i := slices.Index(tags, newest)
		if i < 0 {
			return nil, fmt.Errorf("no published release %s among the newest %d", newest, len(tags))
		}
		tags = tags[i:]
	}
	tags = slices.Clone(tags[:min(n, len(tags))])
	slices.Reverse(tags)
	return tags, nil
}

// cell is what the ladder says of one release and one number: what a probe recorded, or why the
// release could not run the probe. suffix names a tree measured beside the release, when the
// number is that tree's: the floor's.
type cell struct {
	probe, row, metric, suffix string
}

func (l *Ladder) result(probe string) *Result {
	for _, r := range l.Results {
		if r.Probe == probe {
			return r
		}
	}
	return nil
}

// notMeasured is why a number is not there when nothing was asked to measure it.
const notMeasured = "not measured"

// value is the p50 and p95 of c for release, or why there is none.
func (l *Ladder) value(release string, c cell) (p50, p95 float64, why string) {
	if reason, ok := l.Cannot[c.probe][release]; ok {
		why = reason
		return
	}
	r := l.result(c.probe)
	if r == nil {
		why = notMeasured
		return
	}
	vs := r.Values(release+c.suffix, c.row, c.metric)
	p50, ok := Percentile(vs, .5)
	if !ok {
		why = notMeasured
		if n := r.Missed(release+c.suffix, c.row); n > 0 {
			why = fmt.Sprintf("lost all %d", n)
		}
		return
	}
	p95, _ = Percentile(vs, .95)
	return
}

// host is where the ladder ran, as the first result says.
func (l *Ladder) host() string {
	if len(l.Results) == 0 {
		return "no host"
	}
	h := l.Results[0].Host
	name := cmp.Or(h.Instance, h.Name)
	if h.Nested {
		return name + ", nested"
	}
	return name
}

func (l *Ladder) reps() int {
	if len(l.Results) == 0 {
		return 0
	}
	return l.Results[0].Reps
}

// Write writes the ladder as JSON at path.
func (l *Ladder) Write(path string) error {
	b, err := json.MarshalIndent(l, "", "  ")
	if err != nil {
		return fmt.Errorf("writing %s: %w", path, err)
	}
	if err := os.WriteFile(path, append(b, '\n'), 0o644); err != nil {
		return fmt.Errorf("writing %s: %w", path, err)
	}
	return nil
}

// ReadLadder reads a ladder.json.
func ReadLadder(path string) (*Ladder, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("reading %s: %w", path, err)
	}
	var l Ladder
	if err := json.Unmarshal(b, &l); err != nil {
		return nil, fmt.Errorf("reading %s: %w", path, err)
	}
	return &l, nil
}
