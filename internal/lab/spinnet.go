// SPDX-License-Identifier: Apache-2.0

package lab

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync/atomic"
	"syscall"

	"golang.org/x/sys/unix"
)

// SpinNet is the network namespace spin's machine is made, booted, handed off and logged into in,
// as a spin host runs a workspace's in the workspace's own: one of the lab's whose vsock is its
// own, where a CID is no other machine's of the host. spin's runner dials a guest in no other
// (spin's cmd/runner/lab.go, labCID), and opens no TAP in the host's (spin-stack/spin#3498), so
// with nic=true the TAPs are made in it too (tap).
//
// A vsock socket, and a machine's /dev/vhost-vsock, belong to the namespace of the thread that
// opened them, whoever holds them after (measured on 7.3.7, 2026-12-19). One thread of the lab's
// is in the namespace for as long as the lab runs, and whatever shares a guest's CID is started or
// opened on it (do): spin-machine, which opens its own vhost-vsock, spin's runner, and the lab's
// own dials (dialVsock). A program that entered the namespace and then exec'd spin-machine would be
// inside what is measured.
//
// Root makes it. A namespace its user could make, beneath a user namespace, is one where the
// kernel refuses spin's runner the reserved port it dials from, whatever capability it has there.
// So a verb that boots spin's machine runs itself again as root (InSpinNet), and that process
// makes the namespace and is the lab's user again before it does anything else (TakeSpinNet).
//
// A nil SpinNet is the lab's own namespace, where every other machine is.
type SpinNet struct {
	calls chan func()
	taps  atomic.Int32
}

// caller is who ran the lab, and its environment, which sudo does not keep.
type caller struct {
	UID, GID int
	Groups   []int
	Env      []string
}

// InSpinNet runs this program again with args as root, for TakeSpinNet to make a SpinNet and be
// this process's user again, and returns once it has ended, or when sudo will not run it. The
// process is told that ctx ended by the end of its input: a user may signal no sudo.
// mutate-lane: TestSpinsMachineIsInANamespaceWhoseVsockIsItsOwn, as root, through sudo
func InSpinNet(ctx context.Context, stdout, stderr io.Writer, args ...string) error {
	self, err := os.Executable()
	if err != nil {
		return err
	}
	groups, err := os.Getgroups()
	if err != nil {
		return err
	}
	// Asked first, and its status not passed on: one returned is the program's, not that of a sudo
	// that did not run it.
	if err := run("sudo", "true"); err != nil {
		return fmt.Errorf("spin's machine is booted in a network namespace only root makes: %v", err)
	}
	cmd := exec.Command("sudo", append([]string{self}, args...)...) //nolint:gosec // this program again
	cmd.Stdout, cmd.Stderr = stdout, stderr
	in, err := cmd.StdinPipe()
	if err != nil {
		return err
	}
	if err := cmd.Start(); err != nil {
		return err
	}
	defer context.AfterFunc(ctx, func() { _ = in.Close() })()
	told := json.NewEncoder(in).Encode(caller{UID: os.Getuid(), GID: os.Getgid(), Groups: groups, Env: os.Environ()})
	return errors.Join(cmd.Wait(), told)
}

// TakeSpinNet makes a SpinNet in the process InSpinNet started, whose input is in, and makes the
// process InSpinNet's caller again, with its environment. The context returned ends with ctx, or
// with the caller.
// mutate-lane: TestSpinsMachineIsInANamespaceWhoseVsockIsItsOwn, as root, through sudo
func TakeSpinNet(ctx context.Context, in io.Reader) (*SpinNet, context.Context, error) {
	var by caller
	if err := json.NewDecoder(in).Decode(&by); err != nil {
		return nil, nil, fmt.Errorf("reading who ran the lab: %w", err)
	}
	n := &SpinNet{calls: make(chan func())}
	entered := make(chan error)
	go func() {
		runtime.LockOSThread() // and never unlocked: the thread is the namespace's, and ends with this
		err := enterLocalVsock("/proc/sys/net/vsock")
		entered <- err
		if err == nil {
			for f := range n.calls {
				f()
			}
		}
	}()
	if err := <-entered; err != nil {
		return nil, nil, err
	}
	// Every thread's, the namespace's among them, and no capability is left with any.
	if err := errors.Join(syscall.Setgroups(by.Groups), syscall.Setgid(by.GID), syscall.Setuid(by.UID)); err != nil {
		return nil, nil, fmt.Errorf("being the lab's user again: %w", err)
	}
	os.Clearenv()
	for _, kv := range by.Env {
		k, v, _ := strings.Cut(kv, "=")
		if err := os.Setenv(k, v); err != nil {
			return nil, nil, fmt.Errorf("setting the lab's environment: %w", err)
		}
	}
	ctx, cancel := context.WithCancel(ctx)
	go func() {
		_, _ = io.Copy(io.Discard, in) // the caller writes nothing more: its end is the caller's
		cancel()
	}()
	return n, ctx, nil
}

// enterLocalVsock puts the calling thread in a new network namespace whose vsock is its own.
// vsock's mode is a namespace's from its making, what its parent's child_ns_mode says then, and
// that takes one value for good. So it is said in a namespace made for it, which the second is
// made from, and never in the host's. vsock is the kernel's directory of it under /proc/sys.
// mutate-lane: TestSpinsMachineIsInANamespaceWhoseVsockIsItsOwn, as root, through sudo
func enterLocalVsock(vsock string) error {
	if err := unix.Unshare(unix.CLONE_NEWNET); err != nil {
		return fmt.Errorf("making a network namespace: %w", err)
	}
	if err := os.WriteFile(filepath.Join(vsock, "child_ns_mode"), []byte("local"), 0); err != nil {
		return fmt.Errorf("keeping vsock to a network namespace (a kernel from 7.0 on, its vsock loaded by task vsock): %w", err)
	}
	if err := unix.Unshare(unix.CLONE_NEWNET); err != nil {
		return fmt.Errorf("making a network namespace: %w", err)
	}
	b, err := os.ReadFile(filepath.Join(vsock, "ns_mode"))
	if err != nil {
		return err
	}
	if mode := strings.TrimSpace(string(b)); mode != "local" {
		return fmt.Errorf("vsock in the lab's namespace is %s, not its own", mode)
	}
	return nil
}

// do runs f on n's thread, so that a process f starts, and a socket it opens, are in n.
func (n *SpinNet) do(f func()) {
	if n == nil {
		f()
		return
	}
	done := make(chan struct{})
	n.calls <- func() {
		defer close(done)
		f()
	}
	<-done
}

// tap makes a TAP in n of the lab's user, at the MTU of the host's uplink and up, as a spin host's
// runner makes a workspace's (PathMTU), and returns its name.
// mutate-lane: TestSpinsMachineIsInANamespaceWhoseVsockIsItsOwn, as root, through sudo
func (n *SpinNet) tap() (string, error) {
	mtu, err := uplinkMTU("/")
	if err != nil {
		return "", err
	}
	name := "spin" + strconv.Itoa(int(n.taps.Add(1)))
	for _, ip := range [][]string{{"tuntap", "add", "mode", "tap", "vnet_hdr", "user", strconv.Itoa(os.Getuid()), "name", name},
		{"link", "set", name, "mtu", strconv.Itoa(mtu), "up"}} {
		n.do(func() { err = run("sudo", append([]string{"ip"}, ip...)...) })
		if err != nil {
			return "", fmt.Errorf("making the TAP %s spin's machine's NIC is on: %w", name, err)
		}
	}
	return name, nil
}

// uplinkMTU is the MTU of the link this host's default route leaves by: the MTU spin's runner
// gives a workspace's TAP on its uplink (spin's network.PathMTU), read from /proc and /sys under
// root, as the calling thread's: the process's may be a SpinNet's.
func uplinkMTU(root string) (int, error) {
	f, err := os.Open(filepath.Join(root, "proc", "thread-self", "net", "route"))
	if err != nil {
		return 0, err
	}
	defer func() { _ = f.Close() }()
	lines := bufio.NewScanner(f)
	for lines.Scan() {
		fields := strings.Fields(lines.Text())
		if len(fields) < 2 || fields[1] != "00000000" { // the default route's destination
			continue
		}
		b, err := os.ReadFile(filepath.Join(root, "sys", "class", "net", fields[0], "mtu"))
		if err != nil {
			return 0, err
		}
		return strconv.Atoi(strings.TrimSpace(string(b)))
	}
	return 0, errors.New("no default route: a spin host's runner gives a workspace's NIC its uplink's MTU, and this host has no uplink")
}
