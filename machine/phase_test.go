// SPDX-License-Identifier: Apache-2.0

package machine

import (
	"context"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"
)

// phases collects what a checkpoint or a resume tells.
type phases struct {
	mu   sync.Mutex
	told []Phase
}

func (p *phases) tell(ph Phase) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.told = append(p.told, ph)
}

// names is each phase's type, a run of RAMWritten as one.
func (p *phases) names() []string {
	p.mu.Lock()
	defer p.mu.Unlock()
	var names []string
	for _, ph := range p.told {
		n := strings.TrimPrefix(fmt.Sprintf("%T", ph), "machine.")
		if n != "RAMWritten" || names[len(names)-1] != n {
			names = append(names, n)
		}
	}
	return names
}

// saving answers a checkpoint: the guest stops once the RAM has been asked after twice, and the
// save completes at migrate-continue. It is called on the fake's one goroutine.
func saving() func(c call) string {
	asked, done := 0, false
	return func(c call) string {
		if r, ok := recordAnswers(c); ok {
			return r
		}
		switch c.Command {
		case "query-hotpluggable-cpus", "qom-list":
			return ret(`[]`)
		case "add-fd":
			return ret(`{"fdset-id": 3}`)
		case "query-migrate-capabilities":
			return patchedCapabilities
		case "migrate":
			return migrationEvents("setup", "active") + ok
		case "query-migrate":
			if done {
				return ret(`{"status": "completed", "downtime": 12, "total-time": 345, "ram": {"transferred": 104857600}}`)
			}
			asked++
			stopped := ""
			if asked == 2 {
				stopped = migrationEvents("pre-switchover")
			}
			return stopped + ret(`{"status": "active", "ram": {"transferred": 1000, "total": 4000}}`)
		case "migrate-continue":
			done = true
			return migrationEvents("device", "completed") + ok
		}
		return ok
	}
}

// A checkpoint tells its phases in order, what its RAM came to while the guest ran, how long the
// seal took and what it cost, and the call that lets the guest go tells the last: Hold, or
// Continue. A Continue after a Hold tells nothing more.
func TestACheckpointTellsItsPhasesInOrder(t *testing.T) {
	for _, tc := range []struct {
		name  string
		after func(m *QEMU) []func(context.Context) error
		last  []string
	}{
		{"continued, twice", func(m *QEMU) []func(context.Context) error {
			return []func(context.Context) error{m.Continue, m.Continue}
		}, []string{"GuestRunning"}},
		{"held, then continued", func(m *QEMU) []func(context.Context) error {
			return []func(context.Context) error{m.Hold, m.Continue}
		}, []string{"GuestHeld"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m := (&fakeQEMU{answer: saving()}).attach(t)
			p := &phases{}
			_, cost, err := m.Checkpoint(ctx(t), image(t, "raw").File, SaveOptions{Phases: p.tell}, func(context.Context) error {
				time.Sleep(5 * time.Millisecond)
				return nil
			})
			if err != nil {
				t.Fatal(err)
			}
			for _, do := range tc.after(m) {
				if err := do(ctx(t)); err != nil {
					t.Fatal(err)
				}
			}
			want := append([]string{"SaveStarted", "RAMWritten", "GuestStopped", "Sealed", "SaveCompleted"}, tc.last...)
			if got := p.names(); !reflect.DeepEqual(got, want) {
				t.Fatalf("phases %v, want %v", got, want)
			}
			for i, ph := range p.told {
				if i > 0 && ph.When().Before(p.told[i-1].When()) {
					t.Errorf("%T at %v, before the phase told before it", ph, ph.When())
				}
				switch ph := ph.(type) {
				case RAMWritten:
					if ph.Bytes != 1000 || ph.Total != 4000 {
						t.Errorf("%+v, want what query-migrate said of the RAM", ph)
					}
				case Sealed:
					if ph.Took < 5*time.Millisecond {
						t.Errorf("%+v, want what the seal took", ph)
					}
				case SaveCompleted:
					if ph.Cost != cost {
						t.Errorf("%+v, want the Cost returned, %+v", ph, cost)
					}
				}
			}
		})
	}
}

// spin's runner continues a held guest from its hold's timer, beside whatever else asks the
// machine: two calls that end a checkpoint's phases at once tell its last phase once, and the race
// detector sees no write to what the checkpoint left for them.
func TestTwoCallsEndingACheckpointAtOnceTellItsLastPhaseOnce(t *testing.T) {
	m := (&fakeQEMU{answer: saving()}).attach(t)
	p := &phases{}
	if _, _, err := m.Checkpoint(ctx(t), image(t, "raw").File, SaveOptions{Phases: p.tell}, func(context.Context) error { return nil }); err != nil {
		t.Fatal(err)
	}
	var both sync.WaitGroup
	for _, end := range []func(context.Context) error{m.Hold, m.Continue} {
		both.Go(func() {
			if err := end(ctx(t)); err != nil {
				t.Error(err)
			}
		})
	}
	both.Wait()
	names := p.names()
	if last := names[len(names)-1]; len(names) != 6 || (last != "GuestHeld" && last != "GuestRunning") {
		t.Fatalf("phases %v, want the checkpoint's and one last", names)
	}
}

// A resume tells its phases: a full load its state loaded before the guest runs, one saved stopped
// the guest running once it is continued, and a fast one the guest running first, and its state
// loaded from Loaded.
func TestAResumeTellsItsPhases(t *testing.T) {
	from := fakeTarget(t)
	for _, tc := range []struct {
		name     string
		load     LoadOptions
		statuses []string
		after    string // the run state once loaded
		want     []string
		fast     bool
	}{
		{"in full", LoadOptions{}, []string{"active", "RESUME", "completed"}, "running", []string{"LoadStarted", "StateLoaded", "GuestRunning"}, false},
		{"in full, saved stopped", LoadOptions{}, []string{"active", "completed"}, "paused", []string{"LoadStarted", "StateLoaded", "GuestRunning"}, false},
		{"fast", LoadOptions{}, []string{"active", "postcopy-active", "RESUME"}, "running", []string{"LoadStarted", "GuestRunning", "StateLoaded"}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			loadingFast(t, tc.fast)
			f := &fakeQEMU{}
			places := machineAnswers("inmigrate", "root")
			f.answer = migrations(func(c call) string {
				if c.Command == "query-status" && strings.Contains(strings.Join(f.commands(), " "), "migrate-incoming") {
					return ret(`{"status": "` + tc.after + `"}`)
				}
				return places(c)
			}, tc.statuses...)
			m := f.attach(t)
			p := &phases{}
			tc.load.Phases = p.tell
			state := image(t, "raw").File
			if _, err := state.Write(make([]byte, 64<<10)); err != nil {
				t.Fatal(err)
			}
			if err := m.Resume(ctx(t), state, Saved{Format: FormatMappedRAM, From: from}, from, tc.load,
				Disk{Serial: "root", Images: []Image{image(t, "qcow2")}}); err != nil {
				t.Fatal(err)
			}
			if tc.fast {
				f.send(migrationEvents("completed"))
				for range 2 {
					if err := m.Loaded(ctx(t)); err != nil {
						t.Fatal(err)
					}
				}
			}
			if got := p.names(); !reflect.DeepEqual(got, tc.want) {
				t.Errorf("phases %v, want %v", got, tc.want)
			}
			fi, err := state.Stat()
			if err != nil {
				t.Fatal(err)
			}
			data := fi.Sys().(*syscall.Stat_t).Blocks * 512 // what du says the file holds
			for _, ph := range p.told {
				if l, ok := ph.(StateLoaded); ok && (l.Bytes != data || data < 64<<10) {
					t.Errorf("%+v, want the %d bytes of data the state holds", l, data)
				}
			}
		})
	}
}

// A fast resume returns, and tells the guest running, once QEMU says the guest runs (RESUME). QEMU
// says postcopy-active first and starts the guest after it, from a BH on its main loop, which a
// disk it cannot take keeps from ever running the guest (#459, #465).
func TestAFastResumeTellsTheGuestRunningWhenQEMURunsIt(t *testing.T) {
	from := fakeTarget(t)
	f := &fakeQEMU{answer: migrations(machineAnswers("inmigrate", "root"), "setup", "postcopy-active")}
	m := f.attach(t)
	p := &phases{}
	state, root := image(t, "raw").File, Disk{Serial: "root", Images: []Image{image(t, "qcow2")}}
	loadingFast(t, true)
	done := make(chan error, 1)
	go func() {
		done <- m.Resume(ctx(t), state, Saved{Format: FormatMappedRAM, From: from}, from, LoadOptions{Phases: p.tell}, root)
	}()
	for !slices.Contains(f.commands(), "migrate-incoming") {
		time.Sleep(time.Millisecond)
	}
	select {
	case err := <-done:
		t.Fatalf("Resume returned %v at postcopy-active, before QEMU ran the guest", err)
	case <-time.After(20 * time.Millisecond):
	}
	ran := time.Now()
	f.send(resumeLine)
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	for _, ph := range p.told {
		if r, ok := ph.(GuestRunning); ok && r.At.Before(ran) {
			t.Errorf("GuestRunning at %v, %v before QEMU ran the guest", r.At, ran.Sub(r.At))
		}
	}
	if got, want := p.names(), []string{"LoadStarted", "GuestRunning"}; !reflect.DeepEqual(got, want) {
		t.Errorf("phases %v, want %v", got, want)
	}
}
