// SPDX-License-Identifier: Apache-2.0

package machine

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"
)

// A tenant who escapes the guest has QEMU, and with it every answer this package reads. The tests
// here are what such a QEMU may not do to the process that drives it: hold it past the caller's
// context, or have it work on an answer for longer than the answer's size accounts for.

// hostileBound is far over what reading the longest answer QEMU may send takes, under the race
// detector and on a busy runner, and far under what reading it in the square of its length does.
const hostileBound = 20 * time.Second

// inTime runs f and fails the test when f is still running after d.
func inTime(t *testing.T, d time.Duration, what string, f func()) {
	t.Helper()
	done := make(chan struct{})
	go func() {
		defer close(done)
		f()
	}()
	select {
	case <-done:
	case <-time.After(d):
		t.Fatalf("%s had not returned after %s", what, d)
	}
}

// A detach asks for a set's removal past its caller's end, since its node is gone and no later
// release can find it, but not for ever: a QEMU that never answers has the detach say so,
// ErrNoAnswer, as an attach's undo does.
func TestADetachEndsWhenQEMUDoesNotAnswerItsRemoveFD(t *testing.T) {
	silent := make(chan struct{})
	defer close(silent) // before the fake's cleanup, which waits for its answer
	c, cancel := context.WithCancel(context.Background())
	defer cancel()
	places := machineAnswers("running", "root")
	f := &fakeQEMU{}
	f.answer = func(cl call) string {
		switch cl.Command {
		case "qom-list":
			return ret(`[]`)
		case "query-named-block-nodes":
			return ret(`[{"node-name": "d-ext-0-f", "file": "/dev/fdset/3"}]`)
		case "remove-fd":
			cancel()
			<-silent
		}
		return places(cl)
	}
	m := f.attach(t)
	var err error
	inTime(t, 5*answerWait, "DetachDisk", func() { err = m.DetachDisk(c, "ext") })
	if !errors.Is(err, ErrNoAnswer) {
		t.Errorf("DetachDisk = %v, want ErrNoAnswer", err)
	}
}

// A detach finds the disk's nodes among as many as QEMU cares to list, in one reading of them.
func TestADetachReadsALongListOfNodesOnce(t *testing.T) {
	places := machineAnswers("running", "root")
	f := &fakeQEMU{}
	f.answer = func(c call) string {
		switch c.Command {
		case "qom-list":
			return ret(`[]`)
		case "query-named-block-nodes":
			return ret(`[` + strings.Repeat(`{},`, 300_000) + `{"node-name": "d-ext-1-f", "file": "/dev/fdset/3"}]`)
		}
		return places(c)
	}
	m := f.attach(t)
	var err error
	inTime(t, hostileBound, "DetachDisk", func() { err = m.DetachDisk(t.Context(), "ext") })
	if err != nil {
		t.Errorf("DetachDisk = %v", err)
	}
	if got := f.sent("remove-fd"); !reflect.DeepEqual(got, []map[string]any{{"fdset-id": 3.0}}) {
		t.Errorf("removed %v, want the set of the disk's one node", got)
	}
}

// A disk arrives at the first target free of those the controller addresses, whatever others QEMU
// says are taken: the search ends at the controller's last.
func TestTheSearchForATargetEndsAtTheControllersLast(t *testing.T) {
	var taken []string
	for i := range 2 * maxHotplugDisks {
		taken = append(taken, fmt.Sprintf(`{"name": "hd%d", "type": "child<scsi-hd>"}`, i))
	}
	f := &fakeQEMU{answer: func(c call) string {
		switch c.Command {
		case "qom-list":
			return ret(`[` + strings.Join(taken, ",") + `]`)
		case "qom-get":
			return ret(`"other"`)
		}
		return ok
	}}
	err := f.attach(t).AttachDisk(ctx(t), Disk{Serial: "ext", Images: []Image{image(t, "raw")}})
	if want := fmt.Sprintf("target %d,", maxHotplugDisks); err == nil || !strings.Contains(err.Error(), want) {
		t.Errorf("AttachDisk on a full controller = %v, want it to stop at %q", err, want)
	}
}

// The vCPU's flags are looked up in its properties, not searched for one after another: each is
// found on, however many QEMU lists.
func TestALongListOfCPUFlagsIsReadOnce(t *testing.T) {
	const n = 120_000
	var flags, props strings.Builder
	for i := range n {
		fmt.Fprintf(&flags, `,"f%06d":true`, i)
		fmt.Fprintf(&props, `,{"name":"f%06d","value":true}`, i)
	}
	f := &fakeQEMU{answer: func(c call) string {
		switch c.Command {
		case "query-cpu-model-expansion":
			return ret(`{"model": {"name": "base", "props": {"vendor": "x"` + flags.String() + `}}}`)
		case "qom-list-get":
			return ret(`[{"properties": [{"name": "type", "type": "string", "value": "host-x86_64-cpu"}` + props.String() + `]}]`)
		}
		return answering(c)
	}}
	m := f.attach(t)
	var cpu CPU
	var err error
	inTime(t, hostileBound, "CPU", func() { cpu, err = m.CPU(t.Context()) })
	if err != nil || len(cpu.Features) != n {
		t.Errorf("CPU = %d features, %v; want %d", len(cpu.Features), err, n)
	}
}

// A struct of /machine's is a fact for each of its fields, and no deeper: a struct within it is its
// field's one value. No option Args gives has one, and a name for each level of what QEMU nests
// would make a record the square of its answer's size.
func TestAMachinesStructIsReadOneLevelDeep(t *testing.T) {
	const levels, size = 9000, 3 << 20
	nested := strings.Repeat(`{"a":`, levels) + `"` + strings.Repeat("x", size) + `"` + strings.Repeat(`}`, levels)
	machine := strings.Replace(fakeMachine["/machine"], `"maxcpus": 16`, `"maxcpus": 16, "deep": `+nested, 1)
	f := &fakeQEMU{answer: func(c call) string {
		if r, ok := path("/machine", machine)(c); ok {
			return r
		}
		return answering(c)
	}}
	m := f.attach(t)
	var tg Target
	var err error
	inTime(t, hostileBound, "Target", func() { tg, err = m.Target(t.Context()) })
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]string{}
	for _, p := range tg.Hardware.exact {
		if strings.HasPrefix(p.Name, "machine smp.") {
			got[p.Name] = p.Value
		}
	}
	if want := map[string]string{"machine smp.cpus": "1", "machine smp.maxcpus": "16", "machine smp.deep": nested}; !reflect.DeepEqual(got, want) {
		t.Errorf("smp is %d facts, want cpus, maxcpus and what is nested as one", len(got))
	}
}

// A part under a part that differs is found in one reading of its name, however many spaces it has:
// the name is QEMU's, kept in a checkpoint's record, and CanResume is asked of it on other hosts.
func TestANameFullOfSpacesIsReadOnce(t *testing.T) {
	const others = 100
	spaces := strings.Repeat(" ", 2<<20)
	saved := target(t, func(_ *Target, f facts) {
		f.exact["x"+spaces], f.exact["y0"+spaces] = "1", "1"
		for i := range others {
			f.exact[fmt.Sprintf("y%d", i)] = "1"
		}
	})
	here := target(t, func(*Target, facts) {})
	var err error
	inTime(t, hostileBound, "CanResume", func() { err = CanResume(Saved{Format: FormatMappedRAM, From: saved}, here) })
	var r *Refusal
	if !errors.As(err, &r) || len(r.Differences) != others+1 {
		t.Errorf("CanResume refuses with other than the %d short names and the long one that is under none", others)
	}
}

// Which parts are under another that differs, for every set of three names over the characters that
// sort around a space: the rule is "a b" under "a", whatever sorts between the two.
func TestAPartIsUnderTheOneItsNameStartsWith(t *testing.T) {
	var names []string
	for _, a := range []string{"a", "ab", "a\x01", "a!"} {
		names = append(names, a, a+" ", a+" b", a+"  b", a+" b c")
	}
	for _, x := range names {
		for _, y := range names {
			for _, z := range names {
				three := slices.Compact(slices.Sorted(slices.Values([]string{x, y, z})))
				var saved Hardware
				var want, got []string
				for _, n := range three {
					saved.exact = append(saved.exact, part{Name: n})
					if !slices.ContainsFunc(three, func(o string) bool { return strings.HasPrefix(n, o+" ") }) {
						want = append(want, n)
					}
				}
				for _, d := range saved.differences(Hardware{}) {
					got = append(got, d.Part)
				}
				if !slices.Equal(got, want) {
					t.Fatalf("of %q, %q are under no other, want %q", three, got, want)
				}
			}
		}
	}
}
