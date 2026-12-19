// SPDX-License-Identifier: Apache-2.0

package lab

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync/atomic"
	"syscall"
	"time"

	"golang.org/x/sys/unix"
)

// SpinNet is a network namespace one of spin's machines is made, booted, served, handed off and
// logged into in, as a spin host runs a workspace's in the workspace's own: one of the lab's whose
// vsock is its own, where a CID is no other machine's of the host. spin's runner dials and serves a
// guest in no other (spin's cmd/runner/lab.go, labCID), and opens no TAP in the host's
// (spin-stack/spin#3498), so with a NIC the TAP is made in it too (tap). Each machine has one
// (another): spin's runner serves one guest on a namespace's host ports (Measurement.carry), and
// density runs many. TakeSpinNet's is the one the others are made from, and no machine is in it.
//
// A vsock socket, and a machine's /dev/vhost-vsock, belong to the namespace of the thread that
// opened them, whoever holds them after (measured on 7.3.7, 2026-12-19). One thread of the lab's
// enters these namespaces, for as long as the lab runs, and whatever shares a guest's CID is started
// or opened on it (do): spin-machine, which opens its own vhost-vsock, spin's runner, and the lab's
// own dials (dial). A program that entered the namespace and then exec'd spin-machine would be
// inside what is measured.
//
// Root makes them. A namespace its user could make, beneath a user namespace, is one where the
// kernel refuses spin's runner the reserved port it dials from, whatever capability it has there.
// So a verb that boots spin's machine runs itself again as root (InSpinNet), and that process is
// the lab's user again before it does anything else (TakeSpinNet). Its one thread keeps what it
// takes to enter and make a namespace, and to dial from a reserved port as spin's runner does; no
// other thread has either, nor any program started on that one.
//
// A nil SpinNet is the lab's own namespace, where every other machine is.
type SpinNet struct {
	calls chan func()
	ns    *os.File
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

// TakeSpinNet makes the SpinNet the others are made from in the process InSpinNet started, whose
// input is in, and makes the process InSpinNet's caller again, with its environment. The context returned ends with ctx, or
// with the caller.
// mutate-lane: TestSpinsMachineIsInANamespaceWhoseVsockIsItsOwn, as root, through sudo
func TakeSpinNet(ctx context.Context, in io.Reader) (*SpinNet, context.Context, error) {
	var by caller
	if err := json.NewDecoder(in).Decode(&by); err != nil {
		return nil, nil, fmt.Errorf("reading who ran the lab: %w", err)
	}
	n, entered := &SpinNet{calls: make(chan func())}, make(chan error)
	go func() {
		runtime.LockOSThread() // and never unlocked: the thread is the namespaces', and ends with this
		var err error
		n.ns, err = spinNetParent("/proc/sys/net/vsock")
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
	// Every thread's, and no capability is left with any but the namespaces' (spinNetParent).
	if err := errors.Join(syscall.Setgroups(by.Groups), syscall.Setgid(by.GID), syscall.Setuid(by.UID)); err != nil {
		return nil, nil, fmt.Errorf("being the lab's user again: %w", err)
	}
	n.calls <- func() { entered <- keepOnly(unix.CAP_SYS_ADMIN, unix.CAP_NET_BIND_SERVICE) }
	if err := <-entered; err != nil {
		return nil, nil, fmt.Errorf("keeping what enters a namespace: %w", err)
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

// spinNetParent puts the calling thread in a new network namespace, which every SpinNet is made
// from, and has the thread's capabilities outlive its root. vsock's mode is a namespace's from its
// making, what its parent's child_ns_mode says then, and that takes one value for good: it is said
// here, in a namespace made for it, and never in the host's. vsock is the kernel's directory of it
// under /proc/sys.
// mutate-lane: TestSpinsMachineIsInANamespaceWhoseVsockIsItsOwn, as root, through sudo
func spinNetParent(vsock string) (*os.File, error) {
	if err := unix.Unshare(unix.CLONE_NEWNET); err != nil {
		return nil, fmt.Errorf("making a network namespace: %w", err)
	}
	if err := os.WriteFile(filepath.Join(vsock, "child_ns_mode"), []byte("local"), 0); err != nil {
		return nil, fmt.Errorf("keeping vsock to a network namespace (a kernel from 7.0 on, its vsock loaded by task vsock): %w", err)
	}
	if err := unix.Prctl(unix.PR_SET_KEEPCAPS, 1, 0, 0, 0); err != nil {
		return nil, fmt.Errorf("keeping the thread's capabilities: %w", err)
	}
	return os.Open(threadNet)
}

// threadNet is the calling thread's network namespace.
const threadNet = "/proc/thread-self/ns/net"

// keepOnly leaves the calling thread caps and no other capability.
// mutate-lane: TestSpinsMachineIsInANamespaceWhoseVsockIsItsOwn, as root, through sudo
func keepOnly(caps ...int) error {
	var data [2]unix.CapUserData
	for _, c := range caps {
		data[c/32].Permitted |= 1 << (c % 32)
		data[c/32].Effective |= 1 << (c % 32)
	}
	return unix.Capset(&unix.CapUserHeader{Version: unix.LINUX_CAPABILITY_VERSION_3}, &data[0])
}

// another makes a SpinNet from n, TakeSpinNet's, which lasts until it is closed and nothing is in it.
// mutate-lane: TestSpinsMachineIsInANamespaceWhoseVsockIsItsOwn, as root, through sudo
func (n *SpinNet) another() (*SpinNet, error) {
	if n == nil {
		return nil, nil
	}
	a := &SpinNet{calls: n.calls}
	return a, n.do(func() error {
		if err := unix.Unshare(unix.CLONE_NEWNET); err != nil {
			return fmt.Errorf("making a network namespace: %w", err)
		}
		mode, err := os.ReadFile("/proc/sys/net/vsock/ns_mode")
		if err != nil {
			return err
		}
		if mode := strings.TrimSpace(string(mode)); mode != "local" {
			return fmt.Errorf("vsock in the lab's namespace is %s, not its own", mode)
		}
		a.ns, err = os.Open(threadNet)
		return err
	})
}

// close lets n's namespace go, with the TAP in it, once nothing else is there.
func (n *SpinNet) close() {
	if n != nil {
		_ = n.ns.Close()
	}
}

// do runs f on the thread that enters n, so that a process f starts, and a socket it opens, are in n.
func (n *SpinNet) do(f func() error) error {
	if n == nil {
		return f()
	}
	done := make(chan error, 1)
	n.calls <- func() {
		if err := unix.Setns(int(n.ns.Fd()), unix.CLONE_NEWNET); err != nil {
			done <- fmt.Errorf("entering spin's machine's namespace: %w", err)
			return
		}
		done <- f()
	}
	return <-done
}

// spinTap is the TAP in a SpinNet: one, as each is one machine's.
const spinTap = "spin0"

// tap makes spinTap in n, the lab's user's, at the MTU of the host's uplink and up, as a spin host's
// runner makes a workspace's (PathMTU).
// mutate-lane: TestSpinsMachineIsInANamespaceWhoseVsockIsItsOwn, as root, through sudo
func (n *SpinNet) tap() error {
	mtu, err := uplinkMTU("/")
	if err != nil {
		return err
	}
	for _, ip := range [][]string{{"tuntap", "add", "mode", "tap", "vnet_hdr", "user", strconv.Itoa(os.Getuid()), "name", spinTap},
		{"link", "set", spinTap, "mtu", strconv.Itoa(mtu), "up"}} {
		if err := n.do(func() error { return run("sudo", append([]string{"ip"}, ip...)...) }); err != nil {
			return fmt.Errorf("making the TAP spin's machine's NIC is on: %w", err)
		}
	}
	return nil
}

// spin's supervisor listens for spin's runner on supervisorPort, and a connection says which port
// of the guest it is for (spin's internal/vm/portfwd): forwardSSH asks for sshd's, and forwarded is
// the answer once sshd has the connection. The supervisor answers for sshd's port once this run's
// user CA is in place.
const (
	supervisorPort = 1029
	forwarded      = 0
)

var forwardSSH = []byte{1, 0, 22}

// dial connects to the sshd of the guest at cid, spin's machine's in n, as spin's runner does for a
// user: through its supervisor's forwarder, from a reserved port, answered by deadline.
// mutate-lane: TestEveryProbeMeasuresATree
func (n *SpinNet) dial(cid uint32, deadline time.Time) (net.Conn, error) {
	var fd int
	if err := n.do(func() (err error) { fd, err = reservedVsock(); return err }); err != nil {
		return nil, err
	}
	conn, err := connectVsock(fd, cid, supervisorPort)
	if err != nil {
		return nil, err
	}
	if err := askForSSH(conn, deadline); err != nil {
		_ = conn.Close()
		return nil, fmt.Errorf("spin's supervisor on vsock %d: %w", cid, err)
	}
	return conn, nil
}

// askForSSH has spin's supervisor, at conn's other end, join conn to the guest's sshd by deadline.
func askForSSH(conn net.Conn, deadline time.Time) error {
	_ = conn.SetDeadline(deadline)
	if _, err := conn.Write(forwardSSH); err != nil {
		return fmt.Errorf("asking for sshd: %w", err)
	}
	var answer [1]byte
	if _, err := io.ReadFull(conn, answer[:]); err != nil {
		return fmt.Errorf("waiting for sshd: %w", err)
	}
	if answer[0] != forwarded {
		return fmt.Errorf("it joins no connection to sshd: status %d", answer[0])
	}
	return conn.SetDeadline(time.Time{})
}

// reservedPorts is vsock's last reserved port, and reservedDials how many dials came before this
// one: each is from another port, since vsock keeps no TIME_WAIT and what the last connection of a
// port left would reach the next.
const reservedPorts = 1023

var reservedDials atomic.Uint32

// reservedVsock is a vsock socket of the calling thread's bound to a reserved port, the only ones
// spin's guest answers.
// mutate-lane: TestSpinsMachineIsInANamespaceWhoseVsockIsItsOwn, as root, through sudo
func reservedVsock() (int, error) {
	fd, err := unix.Socket(unix.AF_VSOCK, unix.SOCK_STREAM|unix.SOCK_CLOEXEC, 0)
	if err != nil {
		return 0, fmt.Errorf("opening a vsock socket: %w", err)
	}
	for range reservedPorts {
		port := reservedPorts - reservedDials.Add(1)%reservedPorts
		if err = unix.Bind(fd, &unix.SockaddrVM{CID: unix.VMADDR_CID_ANY, Port: port}); !errors.Is(err, unix.EADDRINUSE) {
			break
		}
	}
	if err != nil {
		_ = unix.Close(fd)
		return 0, fmt.Errorf("binding a reserved vsock port: %w", err)
	}
	return fd, nil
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
