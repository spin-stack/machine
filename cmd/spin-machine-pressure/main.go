// SPDX-License-Identifier: Apache-2.0

// spin-machine-pressure is the guest's half of the pressure probe: it arms PSI triggers on the
// guest's CPU, memory and IO, watches the guest's OOM kills, and writes a line to the host over
// vsock each time one fires (internal/pressure has the format, machine.PressureListener the host's
// half). It runs in every guest from spin-machine-pressure.service, after the first login's path,
// at the lowest priority the guest has (image/.../spin-machine-pressure.service).
//
// It wakes only when the kernel says something happened: no timer, no wake in an idle guest. While
// the host is not listening or ends each connection at once, or after a checkpoint's restore has
// reset the connection, it dials again with a backoff, and the hello it sends then carries the OOM
// kills it could not report.
package main

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"time"

	"golang.org/x/sys/unix"

	"github.com/spin-stack/machine/internal/pressure"
)

const (
	// firstRedial and lastRedial bound the wait between two dials of a host that is not there.
	firstRedial = time.Second
	lastRedial  = 30 * time.Second
	// writeWait bounds a write to a host that stopped reading: the triggers wait while it blocks.
	writeWait = time.Second
)

// mutate-lane: TestTheSenderReportsTheHostsOwnPressure
func main() {
	if err := run(&sender{fd: -1, connect: hostVsock}); err != nil {
		fmt.Fprintln(os.Stderr, "spin-machine-pressure:", err)
		os.Exit(1)
	}
}

// run arms the triggers and watches, and writes what they say through s until it fails.
// mutate-lane: TestTheSenderReportsTheHostsOwnPressure
func run(s *sender) error {
	var triggers []pressure.Trigger
	for _, r := range pressure.Resources() {
		t, err := pressure.Arm(filepath.Join("/proc/pressure", r.String()), r)
		if err != nil {
			return err
		}
		triggers = append(triggers, t)
	}
	events, err := memoryEvents("/sys/fs/cgroup")
	if err != nil {
		return err
	}
	kills, err := oomKills("/proc/vmstat")
	if err != nil {
		return err
	}
	fds := make([]unix.PollFd, 0, len(triggers)+len(events)+1)
	for {
		fds = fds[:0]
		for _, t := range triggers {
			fds = append(fds, unix.PollFd{Fd: int32(t.File.Fd()), Events: unix.POLLPRI})
		}
		for _, f := range events {
			fds = append(fds, unix.PollFd{Fd: int32(f.Fd()), Events: unix.POLLPRI})
		}
		timeout := -1
		if s.fd >= 0 {
			fds = append(fds, unix.PollFd{Fd: int32(s.fd), Events: unix.POLLIN})
		} else {
			timeout = pressure.PollMillis(time.Until(s.next))
		}
		if _, err := unix.Poll(fds, timeout); err != nil && !errors.Is(err, unix.EINTR) {
			return fmt.Errorf("waiting for the guest's pressure: %w", err)
		}
		if s.fd < 0 && !time.Now().Before(s.next) {
			s.dial(kills)
		}
		for i, t := range triggers {
			if fds[i].Revents&unix.POLLPRI == 0 {
				continue
			}
			if fds[i].Revents&unix.POLLERR != 0 {
				return fmt.Errorf("the %s trigger ended", t.Resource)
			}
			total, err := t.Total()
			if err != nil {
				return err
			}
			s.send(pressure.Stall{Resource: t.Resource, Threshold: pressure.Threshold, Window: pressure.Window, Total: total})
		}
		woke := false
		for i, f := range events {
			if fds[len(triggers)+i].Revents&unix.POLLPRI == 0 {
				continue
			}
			// A kernfs file polls as changed until it is read again: unread, every poll after
			// the first change returned at once, and the sender spun.
			if _, err := f.ReadAt(make([]byte, 512), 0); err != nil && !errors.Is(err, io.EOF) {
				return fmt.Errorf("reading %s: %w", f.Name(), err)
			}
			woke = true
		}
		if woke {
			n, err := oomKills("/proc/vmstat")
			if err != nil {
				return err
			}
			if n != kills {
				kills = n
				s.send(pressure.OOM{Kills: kills})
			}
		}
		// The host writes nothing: anything readable on the connection is its end.
		if s.fd >= 0 && len(fds) > len(triggers)+len(events) && fds[len(fds)-1].Revents != 0 {
			s.drop()
		}
	}
}

// sender is the connection to the host, or the time to dial it again.
type sender struct {
	fd     int
	next   time.Time
	redial time.Duration
	// dialled is when the connection was made.
	dialled time.Time
	// connect dials the host: hostVsock.
	connect func() (int, error)
}

// hostVsock is a connection to the host's pressure port, whose writes give up after writeWait.
func hostVsock() (int, error) {
	fd, err := unix.Socket(unix.AF_VSOCK, unix.SOCK_STREAM|unix.SOCK_CLOEXEC, 0) // mutate-exempt: only a guest dials the host, in machine's TestThePressureProbeReportsEachPressure, which fails without the connection
	if err != nil {
		return -1, err // mutate-exempt: the descriptor beside an error is never read
	}
	err = unix.Connect(fd, &unix.SockaddrVM{CID: unix.VMADDR_CID_HOST, Port: pressure.Port})
	if err == nil { // mutate-exempt: only a guest reaches the host's port, in machine's TestThePressureProbeReportsEachPressure, which fails without the connection
		tv := unix.NsecToTimeval(writeWait.Nanoseconds())
		err = unix.SetsockoptTimeval(fd, unix.SOL_SOCKET, unix.SO_SNDTIMEO, &tv)
	}
	if err != nil { // mutate-exempt: only a guest reaches the host's port, in machine's TestThePressureProbeReportsEachPressure, which fails without the connection
		_ = unix.Close(fd)
		return -1, err // mutate-exempt: the descriptor beside an error is never read
	}
	return fd, nil
}

func (s *sender) dial(kills uint64) {
	fd, err := s.connect()
	if err != nil {
		s.later()
		return
	}
	s.fd, s.dialled = fd, time.Now()
	s.send(pressure.Hello{OOMKills: kills})
}

// later sets the next dial, each wait twice the one before, from firstRedial up to lastRedial.
func (s *sender) later() {
	s.redial = min(max(2*s.redial, firstRedial), lastRedial)
	s.next = time.Now().Add(s.redial)
}

// send writes l to the host, and drops the connection when the host does not take it.
func (s *sender) send(l pressure.Line) {
	if s.fd < 0 { // mutate-exempt: descriptor 0 is the service's stdin, never the connection
		return
	}
	// A part of a line would run into the next one, which the host refuses: a short write is a
	// failed one.
	b := l.Append(nil)
	if n, err := unix.Write(s.fd, b); err != nil || n != len(b) { // mutate-exempt: && differs only on a short write with no error, which no test can make the kernel do
		s.drop()
	}
}

// drop ends the connection. One the host held for lastRedial was a host that listens, and the
// next dial is firstRedial away, as after a restore's reset. One it ended sooner backs off as a
// host not there does: a host that watches no machine under this guest's CID takes each
// connection and ends it at once, and dialled each second it would wake the guest each second.
func (s *sender) drop() {
	_ = unix.Close(s.fd)
	s.fd = -1
	if time.Since(s.dialled) >= lastRedial {
		s.redial = 0 // mutate-exempt: any wait under half of firstRedial doubles to firstRedial in later
	}
	s.later()
}

// memoryEvents opens memory.events of every cgroup at the top of the hierarchy under root. Every
// OOM kill, the kernel's own as well as a cgroup's, counts in the victim's cgroup and each one
// above it, and notifies the file (memcg_memory_event_mm in mm/oom_kill.c); the root has no
// memory.events, so its children's stand for it. A cgroup made at the top after the sender started
// is not watched, and its kills are reported with the next one elsewhere.
func memoryEvents(root string) ([]*os.File, error) {
	paths, err := filepath.Glob(filepath.Join(root, "*", "memory.events"))
	if err != nil {
		return nil, fmt.Errorf("listing the guest's cgroups: %w", err)
	}
	if len(paths) == 0 {
		return nil, fmt.Errorf("no cgroup under %s has memory.events", root)
	}
	files := make([]*os.File, 0, len(paths))
	for _, p := range paths {
		// #nosec G304 -- a cgroup's memory.events
		f, err := os.Open(p)
		if err != nil {
			return nil, fmt.Errorf("opening %s: %w", p, err)
		}
		files = append(files, f)
	}
	return files, nil
}

// oomKills is the guest's oom_kill since its boot, from vmstat, which is /proc/vmstat.
func oomKills(vmstat string) (uint64, error) {
	b, err := os.ReadFile(vmstat) // #nosec G304 -- /proc/vmstat
	if err != nil {
		return 0, fmt.Errorf("reading the guest's OOM kills: %w", err)
	}
	for line := range bytes.Lines(b) {
		if v, ok := bytes.CutPrefix(line, []byte("oom_kill ")); ok {
			n, err := strconv.ParseUint(string(bytes.TrimSpace(v)), 10, 64)
			if err != nil {
				return 0, fmt.Errorf("reading the guest's OOM kills: %q is not a count", line)
			}
			return n, nil
		}
	}
	return 0, fmt.Errorf("reading the guest's OOM kills: %s has no oom_kill", vmstat)
}
