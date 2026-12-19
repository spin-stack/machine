// SPDX-License-Identifier: Apache-2.0

package machine

import (
	"context"
	"errors"
	"fmt"
	"reflect"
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
