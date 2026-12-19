// SPDX-License-Identifier: Apache-2.0

package machine

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"syscall"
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

// startHolding starts a fake that leaves its streams to a process of its own, and has that process
// ended with the test: before startFake's Kill, which would wait for it as the code under test does.
// A test that ends with none has not shown what it says.
func startHolding(t *testing.T, mode string, s Spec, o StartOptions) *Process {
	t.Helper()
	named := filepath.Join(t.TempDir(), "holder")
	t.Setenv("FAKE_HOLDER", named)
	p, err := startFake(t, ctx(t), mode, s, o)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		b, _ := os.ReadFile(named)
		if pid, _ := strconv.Atoi(string(b)); pid <= 1 || syscall.Kill(pid, syscall.SIGKILL) != nil {
			t.Errorf("no process was left holding the streams (pid %q)", b)
		}
	})
	return p
}

// A machine has ended once its processes have, whoever still holds the pipes they wrote on, as a
// process a hostile QEMU handed them to does: Stop and Exited do not wait for it, and what QEMU,
// its guest and swtpm said last is still in the Exit and in the caller's writers.
func TestAnEndDoesNotWaitForWhoeverHoldsTheStreams(t *testing.T) {
	for _, tc := range []struct{ name, qemu, swtpm string }{
		{"QEMU's", "hands-over", ""},
		{"swtpm's", "obeys", "swtpm-hands-over"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("FAKE_STATUS", "prelaunch") // no guest to wait for: Stop asks QEMU to quit at once
			var s Spec
			var o StartOptions
			if tc.swtpm != "" {
				s, o, _ = tpmSpec(t, tc.swtpm)
			}
			var stdout, stderr, console bytes.Buffer
			// More than a pipe holds, which a QEMU that reads none of it leaves half written.
			o.Stdin, o.Stdout, o.Stderr, o.Console = strings.NewReader(strings.Repeat("x", 1<<20)), &stdout, &stderr, &console
			p := startHolding(t, tc.qemu, s, o)
			var e Exit
			inTime(t, p.StopBound(), "Stop", func() { e = p.Stop(t.Context()) })
			if tc.swtpm != "" {
				if want := "swtpm: Could not open lockfile"; !strings.Contains(e.Stderr, want) {
					t.Errorf("Exit.Stderr is %q, want swtpm's last line, %q", e.Stderr, want)
				}
				return
			}
			last := fmt.Sprintf("line %d\n", spokenLines-1)
			if !strings.Contains(e.Stderr, last) || !strings.Contains(stderr.String(), last) || !strings.Contains(stderr.String(), "line 0\n") {
				t.Errorf("Exit.Stderr is %q and the caller's stderr %d bytes, want QEMU's lines to the last", e.Stderr, stderr.Len())
			}
			if stdout.String() != "the last of stdout" {
				t.Errorf("the caller's stdout got %q", stdout.String())
			}
			if want := "Kernel panic - the console's last"; e.Panic != want || !strings.Contains(console.String(), want) {
				t.Errorf("Exit.Panic is %q and the caller's console got %q, want %q", e.Panic, console.String(), want)
			}
		})
	}
}

// gated is a writer that takes nothing until open is closed. Its buffer is not embedded: io.Copy
// would fill it by its ReadFrom, past Write.
type gated struct {
	open chan struct{}
	got  bytes.Buffer
}

func (g *gated) Write(p []byte) (int, error) {
	<-g.open
	return g.got.Write(p)
}

// A caller's writer slower than QEMU's end holds the Exit and loses nothing: what QEMU wrote is in
// its pipe when it exits, and is read whole.
func TestASlowWriterGetsAllQEMUSaid(t *testing.T) {
	t.Setenv("FAKE_STATUS", "prelaunch")
	var lines strings.Builder
	for i := range spokenLines {
		fmt.Fprintf(&lines, "qemu-system-x86_64: line %d\n", i)
	}
	for _, tc := range []struct {
		stream, said string
		is           func(*StartOptions, *gated)
	}{
		{"stderr", lines.String(), func(o *StartOptions, w *gated) { o.Stderr = w }},
		{"stdout", "the last of stdout", func(o *StartOptions, w *gated) { o.Stdout = w }},
		{"the console", "Kernel panic - the console's last\n", func(o *StartOptions, w *gated) { o.Console = w }},
	} {
		t.Run(tc.stream, func(t *testing.T) {
			slow := &gated{open: make(chan struct{})}
			o := StartOptions{Console: &bytes.Buffer{}}
			tc.is(&o, slow)
			p := startHolding(t, "hands-over", Spec{}, o)
			if err := p.Quit(ctx(t)); err != nil {
				t.Fatal(err)
			}
			for deadline := time.Now().Add(hostileBound); syscall.Kill(p.Pid(), 0) == nil; time.Sleep(time.Millisecond) {
				if time.Now().After(deadline) {
					t.Fatal("QEMU had not been reaped once it had quit")
				}
			}
			time.Sleep(answerWait / 10) // for the end to be looked at, while the writer still takes nothing
			select {
			case <-p.Exited():
				t.Error("Exited closed before the caller's writer had taken what QEMU said")
			default:
			}
			close(slow.open)
			inTime(t, p.StopBound(), "Wait", func() { p.Wait() })
			if !strings.Contains(slow.got.String(), tc.said) {
				t.Errorf("the caller's writer got %d bytes, without all of the %d QEMU wrote", slow.got.Len(), len(tc.said))
			}
		})
	}
}
