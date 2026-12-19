// SPDX-License-Identifier: Apache-2.0

package lab

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"testing"
	"time"
)

// standIns are the names a test runs this binary under, to stand in for QEMU or spin-machine: a
// process the host names as the lab looks for them, by its comm.
var standIns = []string{"qemu-system-x86_64", "spin-machine"}

// TestMain runs this binary as a stand-in when it was exec'd under one's name: it sleeps as long
// as its argument says, in seconds. A copy of the host's sleep stood in before, and the uutils
// coreutils that Ubuntu 26.04 ships is one binary that refuses a name it does not know and exits at
// once, so the stand-in was seen only when a poll landed in the moment before it did (#996). A
// test inSpinNet runs again has its SpinNet from here.
func TestMain(m *testing.M) {
	name := filepath.Base(os.Args[0])
	for _, s := range standIns {
		if name == s {
			d, err := time.ParseDuration(os.Args[len(os.Args)-1] + "s")
			if err != nil {
				os.Exit(2)
			}
			time.Sleep(d)
			os.Exit(0)
		}
	}
	if slices.Contains(os.Args, inASpinNet) {
		var err error
		if spinNet, _, err = TakeSpinNet(context.Background(), os.Stdin); err != nil {
			fmt.Println("no SpinNet:", err)
			os.Exit(3)
		}
	}
	os.Exit(m.Run())
}

// standIn is a path that runs this binary under name: a link, so nothing is written that a fork
// elsewhere in the binary could hold open as it is exec'd (ETXTBSY, golang/go#22315).
func standIn(t *testing.T, name string) string {
	t.Helper()
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), name)
	if err := os.Symlink(self, path); err != nil {
		t.Fatal(err)
	}
	return path
}

// startAs runs a stand-in under name, a child of this process, as spin-machine boot starts QEMU,
// and returns it running.
func startAs(t *testing.T, name string) *exec.Cmd {
	t.Helper()
	cmd := exec.Command(standIn(t, name), "30")
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = cmd.Process.Kill(); _ = cmd.Wait() })
	return cmd
}

// The machine's pid is QEMU's whether spin-machine boot exec'd QEMU or started it as its child,
// and a child that is not QEMU, as the old boot's helper is to the QEMU it exec'd, is passed over.
func TestThePIDIsQEMUs(t *testing.T) {
	helper := startAs(t, "spin-machine")
	qemu := startAs(t, "qemu-system-x86_64")
	if got := qemuPID(os.Getpid()); got != qemu.Process.Pid {
		t.Errorf("the QEMU under this process is %d, want %d", got, qemu.Process.Pid)
	}
	if got := qemuPID(qemu.Process.Pid); got != qemu.Process.Pid {
		t.Errorf("an exec'd QEMU is %d, want itself, %d", got, qemu.Process.Pid)
	}
	if got := qemuPID(helper.Process.Pid); got != helper.Process.Pid {
		t.Errorf("a process with no QEMU is %d, want itself, %d", got, helper.Process.Pid)
	}
}

// QEMU's exec is bracketed between the last look that did not see it and the first that did, after
// what spin-machine did before it.
func TestQEMUsExecIsBracketed(t *testing.T) {
	qemu := standIn(t, "qemu-system-x86_64")
	t0 := time.Now()
	cmd := exec.Command("sh", "-c", `sleep 0.05; exec "$0" 30`, qemu)
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	mc := &Machine{cmd: cmd, done: make(chan struct{})}
	t.Cleanup(func() { _ = cmd.Process.Kill(); <-mc.done })
	go func() { _ = cmd.Wait(); close(mc.done) }()
	got := mc.qemuExec(t0, t0.Add(10*time.Second))
	// No sooner than its parent's 50 ms, and between two polls: a loaded host spaces them out,
	// and one starved of a CPU read a bracket 25 ms wide, so the width says only that lo moved.
	if !got.seen || got.hi < 50 || got.lo >= got.hi || got.hi-got.lo > 40 {
		t.Errorf("QEMU's exec, 50 ms after its parent's start, bracketed %+v", got)
	}
	// The stand-in runs on as QEMU would: one that exits at once is seen only when a poll lands
	// in the moment before it does (#996).
	select {
	case <-mc.done:
		t.Fatal("the stand-in QEMU exited as it started")
	case <-time.After(100 * time.Millisecond):
	}
	_ = cmd.Process.Kill()
	<-mc.done
	if got := mc.qemuExec(time.Now(), time.Now().Add(time.Second)); got.seen {
		t.Errorf("a spin-machine that exited is seen to exec QEMU: %+v", got)
	}
}
