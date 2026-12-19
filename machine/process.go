// SPDX-License-Identifier: Apache-2.0

package machine

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/spin-stack/machine/qmp"
)

// StartOptions is what Start needs besides the Spec: the descriptors only the caller can open,
// where QEMU's output goes, and how the caller shapes the process.
type StartOptions struct {
	// Files are QEMU's descriptors 3, 4, … in this order: the ones the Spec names by number that
	// only the caller can open, such as a NIC's TapFD. Start opens the rest after them.
	Files []*os.File

	// Stdin, Stdout and Stderr are QEMU's. A Stderr that is an *os.File is QEMU's descriptor 2
	// itself, as exec.Cmd hands one: QEMU writes to it with no copy in the caller's process, so it
	// keeps writing there when its caller has gone, as spin's runner does on a restart (a FIFO the
	// next runner reads), and Exit.Stderr is empty. Any other Stderr is written through a pipe
	// that the caller's process copies, and its last 4 KiB go to Exit: a writer that stops taking
	// what QEMU writes then stops QEMU at its next write, and holds its exit.
	Stdin  io.Reader
	Stdout io.Writer
	Stderr io.Writer

	// Console, when set, is where the guest's serial console goes, through a pipe Start hands
	// QEMU in place of Spec.Console: Start then reads the console, and Exit says when it showed
	// a panic. Unset, the console is Spec.Console's, and Exit says nothing of a panic.
	Console io.Writer

	// Observer is the monitor's, as qmp.New takes it: events from the greeting on.
	Observer qmp.Observer

	// Pressure, when set, is this machine's watch on the listener of the guests' pressure
	// (PressureListener.Watch): the machine's probe reports to it what its guest says over vsock,
	// what the PSI triggers on QEMU's cgroup say, and every QMP command on Start's monitor that is
	// slow (docs/machine.md, "Pressure"). QEMU's cgroup is read as it starts, so Cmd puts QEMU in
	// its own (SysProcAttr.UseCgroupFD), not a move after Start. Start refuses the watch for a Spec
	// with no vsock, for a QEMU in its caller's own cgroup, where the host's pressure would be every
	// machine's at once, and where the host's triggers cannot be armed, as by a caller that is not
	// root. A cgroup that several machines share passes, and its Stalls are all of theirs.
	Pressure *PressureWatch

	// Cmd shapes the process before it starts: its credentials, root, namespaces and cgroup
	// (SysProcAttr), its environment, more arguments. It leaves Stdin, Stdout, Stderr and
	// ExtraFiles as Start set them. Start opens every descriptor before Cmd runs and starts the
	// process on the calling goroutine, so a privilege dropped here is dropped after the opens,
	// and a caller that entered a namespace on a locked thread starts QEMU inside it.
	Cmd func(*exec.Cmd)

	// TPMCmd shapes swtpm as Cmd shapes QEMU, for a Spec with a TPM: its credentials, root and
	// cgroup, which is QEMU's for a machine bounded by its Spec's Bound. It leaves Stderr and
	// ExtraFiles as Start set them.
	TPMCmd func(*exec.Cmd)
}

// Process is a QEMU that Start started: the machine, through the monitor Start connected, and the
// process under it, which Start's caller owns until it has exited.
type Process struct {
	*QEMU

	cmd *exec.Cmd
	// stderr is QEMU's stderr's tail, or nil when StartOptions.Stderr was a file QEMU writes to.
	stderr *tail
	// console watches the console Start reads, when it reads one.
	console *panicWatch
	// outputs are what Start reads of QEMU's: its stderr, its stdout and the console.
	outputs []*output
	// sockets are the monitors' sockets Start bound, removed once QEMU has exited.
	sockets []boundSocket
	// besides are the processes Start ran beside QEMU, swtpm for a TPM and passt for each NIC on
	// passt: reaped after QEMU.
	besides []*beside
	// cgroup is the cgroup QEMU runs in, when it is not its caller's: what Usage reads.
	cgroup string
	// watch and host are the machine's probe, when StartOptions.Pressure set one: removed and
	// closed once QEMU has exited.
	watch *PressureWatch
	host  *hostTriggers

	// attached is the monitor once the handshake is over, or nil when it failed: the exit
	// reads the last SHUTDOWN off it.
	attached chan *QEMU
	exited   chan struct{}
	exit     Exit
	// stopping is held through a Stop, so that a second one waits for the first's end.
	stopping sync.Mutex
}

// Exit is how a QEMU ended.
type Exit struct {
	// State is the process's end as the kernel reported it: an exit status or a signal.
	State *os.ProcessState
	// End is the last SHUTDOWN QEMU sent on Start's monitor, or nil when it sent none, as a QEMU
	// killed sends none, or when the monitor was closed before it.
	End *End
	// Panic is the console's line saying the guest's kernel panicked (PanicLine), when Start
	// read the console (StartOptions.Console) and it said one. A panic otherwise ends as GuestReset.
	Panic string
	// Stderr is the last 4 KiB QEMU wrote on its stderr, or empty when StartOptions.Stderr was a
	// file, which holds all of it; then what swtpm or passt said, when one of them failed.
	Stderr string
}

// String is how QEMU ended and what it said last, as an error carries it.
func (e Exit) String() string {
	s := e.State.String()
	if e.End != nil {
		s += fmt.Sprintf(", the machine having ended (%s)", e.End.Reason)
	}
	if e.Panic != "" {
		s += ", the guest having panicked: " + e.Panic
	}
	if said := strings.TrimSpace(e.Stderr); said != "" {
		s += ": " + said
	}
	return s
}

const (
	// greetingWait bounds Start's handshake and Dial's, which are over when QEMU's main loop
	// answers qmp_capabilities: once the machine is made, or never, for a QEMU that refused it
	// and exited, which ends Start's at once.
	greetingWait = 30 * time.Second
	// answerWait bounds each command Stop sends. A QEMU loading a state answers none, and Stop
	// kills it after this long.
	answerWait = time.Second
	// powerOffWait is how long Stop leaves a running guest to power off once its button is
	// pressed. systemd took 0.64 s (QEMU.Shutdown).
	powerOffWait = 3 * time.Second
	// quitWait is how long Stop leaves QEMU to exit once it has asked it to.
	quitWait = time.Second
	// tailSize is how much of QEMU's stderr Exit keeps.
	tailSize = 4 << 10
)

// Start starts QEMU from s, connects to it and returns once its monitor answers: the machine is
// made and held, for Boot or for Resume. ctx bounds the start, never the process, which runs until
// it exits, Stop or Kill.
//
// Start opens and hands QEMU every descriptor s implies and o.Files does not hold, so QEMU opens no
// path itself and can run with no access to the host: a listening socket at each monitor's Socket,
// /dev/kvm under KVM, /dev/vhost-vsock for a vsock, /dev/vhost-net for each NIC, and the console
// when Spec.Console is a file: or StartOptions.Console is set. It adds a monitor of its own, which
// it binds and connects to before QEMU exists: the connect waits in the socket's backlog, QEMU
// accepts it at its start, and the greeting is the readiness, with nothing polled. A QEMU that exits
// before it answers fails Start at once, with what it said on its way out.
func Start(ctx context.Context, s Spec, o StartOptions) (*Process, error) {
	h := &handover{first: 3 + len(o.Files)}
	defer h.close()
	own, err := h.monitors(&s)
	if err != nil {
		return nil, err
	}
	if err := h.devices(&s, openDevice); err != nil {
		_ = own.Close()
		h.removeSockets()
		return nil, err
	}
	console, err := h.console(&s, o.Console)
	if err != nil {
		_ = own.Close()
		h.removeSockets()
		return nil, err
	}
	var besides []*beside
	fail := func(err error) (*Process, error) {
		_ = own.Close()
		_ = console.Close() // a nil *os.File refuses the close, and there is nothing to close
		h.removeSockets()
		h.close() // QEMU's ends of the besides' sockets, which ends passt; swtpm is killed (beside.end)
		for _, b := range besides {
			_ = b.end()
		}
		return nil, err
	}
	if s.TPM.on() {
		b, channel, err := startSWTPM(s.TPM, o.TPMCmd)
		if err != nil {
			return fail(err)
		}
		besides = append(besides, b)
		s.TPM.FD = h.add(channel)
	}
	for i := range s.NICs {
		if s.NICs[i].Passt == "" {
			continue
		}
		b, channel, err := startPasst(s.NICs[i].Passt)
		if err != nil {
			return fail(err)
		}
		besides = append(besides, b)
		s.NICs[i].PasstFD = h.add(channel)
	}
	args, err := s.Args()
	if err != nil {
		return fail(err)
	}
	p := &Process{
		watch:    o.Pressure,
		sockets:  h.sockets,
		besides:  besides,
		attached: make(chan *QEMU, 1),
		exited:   make(chan struct{}),
	}
	// #nosec G204 -- the binary and the command line of the caller's Spec
	p.cmd = exec.Command(s.QEMU, args...)
	p.cmd.ExtraFiles = append(slices.Clip(o.Files), h.files...)
	p.cmd.Stdin, p.cmd.Stdout, p.cmd.Stderr = o.Stdin, o.Stdout, o.Stderr
	// exec copies only a Stdin that is not a file, and not on past QEMU's exit: whoever else has the
	// pipe may read none of it.
	p.cmd.WaitDelay = time.Nanosecond
	if _, file := o.Stderr.(*os.File); !file {
		p.stderr = &tail{w: o.Stderr}
		out, w, err := newOutput(p.stderr)
		if err != nil {
			return fail(err)
		}
		defer func() { _ = w.Close() }()
		p.cmd.Stderr, p.outputs = w, append(p.outputs, out)
	}
	if _, file := o.Stdout.(*os.File); !file && o.Stdout != nil {
		out, w, err := newOutput(o.Stdout)
		if err != nil {
			return fail(err)
		}
		defer func() { _ = w.Close() }()
		p.cmd.Stdout, p.outputs = w, append(p.outputs, out)
	}
	observer := o.Observer
	if o.Pressure != nil {
		if s.VsockCID == 0 {
			return fail(errors.New("watching a machine's pressure: its Spec has no vsock for its guest to report on"))
		}
		if err := o.Pressure.register(uint32(s.VsockCID)); err != nil {
			return fail(fmt.Errorf("watching a machine's pressure: %w", err))
		}
		observer = o.Pressure.observe(observer, s.Restore)
	}
	if o.Cmd != nil {
		o.Cmd(p.cmd)
	}
	if err := p.cmd.Start(); err != nil {
		if p.watch != nil {
			p.watch.unregister()
		}
		return fail(fmt.Errorf("starting %s: %w", s.QEMU, err))
	}
	h.close()
	// Before the reaper starts, which closes what is armed here once QEMU exits.
	cgroupErr := p.findCgroup()
	var armErr error
	if p.watch != nil {
		armErr = p.armHost(cgroupErr)
	}
	if console != nil {
		p.console = &panicWatch{w: o.Console}
		p.outputs = append(p.outputs, readOutput(console, p.console))
	}
	go p.wait()
	if armErr != nil {
		p.attached <- nil
		_ = own.Close()
		return nil, fmt.Errorf("watching the pressure of %s: %w; QEMU %s", s.QEMU, armErr, p.Kill())
	}

	hctx, cancel := context.WithTimeout(ctx, greetingWait)
	defer cancel()
	go func() {
		select {
		case <-p.exited:
			cancel()
		case <-hctx.Done():
		}
	}()
	c, err := qmp.New(hctx, qmp.Unix(own), observer)
	if err != nil {
		p.attached <- nil
		if hctx.Err() == nil {
			// The monitor ended under the handshake: QEMU is on its way out, and its exit says why.
			select {
			case <-p.exited:
			case <-time.After(answerWait):
			}
		}
		select {
		case <-p.exited:
			return nil, fmt.Errorf("starting %s: QEMU ended before its monitor answered: %s", s.QEMU, p.exit)
		default:
			return nil, fmt.Errorf("starting %s: its monitor did not answer: %w; QEMU %s", s.QEMU, err, p.Kill())
		}
	}
	p.QEMU = Attach(c)
	if p.host != nil {
		p.host.machine.Store(p.QEMU)
	}
	p.attached <- p.QEMU
	return p, nil
}

// wait reaps QEMU, and makes its Exit once all it said is in: its stderr, the console when Start
// reads it, and the last SHUTDOWN on its monitor.
func (p *Process) wait() {
	_ = p.cmd.Wait()
	if p.watch != nil {
		p.watch.unregister()
	}
	for _, out := range p.outputs {
		out.end()
	}
	p.exit = Exit{State: p.cmd.ProcessState}
	if p.stderr != nil {
		p.exit.Stderr = p.stderr.String()
	}
	if p.console != nil {
		p.exit.Panic = p.console.panicked()
	}
	// After QEMU, whose exit closed their sockets: each follows it out, and a TPM's state directory
	// is free for the next machine once Exited is closed.
	for _, b := range p.besides {
		if said := b.end(); said != "" {
			p.exit.Stderr += "\n" + said
		}
	}
	if m := <-p.attached; m != nil {
		// QEMU's end closed the monitor, but the client may not have read its last lines yet.
		select {
		case <-m.Done():
		case <-time.After(answerWait):
		}
		if end, ok := m.End(); ok {
			p.exit.End = &end
		}
	}
	removeSockets(p.sockets)
	if p.host != nil {
		p.host.close()
	}
	close(p.exited)
}

// findCgroup sets the cgroup QEMU runs in, when it is not its caller's own (ownCgroup).
// mutate-lane: TestThePressureProbeReportsEachPressure
func (p *Process) findCgroup() error {
	cgroup, err := ownCgroup(strconv.Itoa(p.cmd.Process.Pid))
	if err != nil {
		return err
	}
	p.cgroup = cgroup
	return nil
}

// armHost arms the triggers on QEMU's cgroup, found or not (cgroupErr).
// mutate-lane: TestThePressureProbeReportsEachPressure
func (p *Process) armHost(cgroupErr error) error {
	if cgroupErr != nil {
		return cgroupErr
	}
	h, err := armHost(p.cgroup, p.watch)
	if err != nil {
		return err
	}
	p.host = h
	return nil
}

// Pid is QEMU's process id.
func (p *Process) Pid() int { return p.cmd.Process.Pid }

// Exited is closed once QEMU has exited and Wait has its Exit. Done, unlike it, is closed by the
// monitor's Close as well.
func (p *Process) Exited() <-chan struct{} { return p.exited }

// Wait returns how QEMU ended, once it has.
func (p *Process) Wait() Exit {
	<-p.exited
	return p.exit
}

// Kill ends QEMU at once, whatever it is doing, and returns how it ended: SIGKILL, unless it had
// exited already.
func (p *Process) Kill() Exit {
	select {
	case <-p.exited:
	default:
		_ = p.cmd.Process.Kill()
	}
	return p.Wait()
}

// Stop ends QEMU in StopQEMU's steps and returns how it ended, once Wait has it, and again on a
// second call. StopBound bounds it, but for the kernel's reap of a QEMU it killed.
func (p *Process) Stop(ctx context.Context) Exit {
	p.stopping.Lock()
	defer p.stopping.Unlock()
	_, _ = StopQEMU(ctx, p.QEMU, p.exited, p.cmd.Process.Kill) // Wait says how it ended, a kill that failed included
	return p.Wait()
}

// StopBound is the longest Stop takes, but for the kernel's reap of a QEMU it killed: StopWait,
// then the wait for each process beside QEMU to follow it out and for the monitor's last lines.
func (p *Process) StopBound() time.Duration {
	return StopWait + time.Duration(len(p.besides))*besideWait + answerWait
}

// StopWait is the longest StopQEMU asks before it kills: the status, the power button and the
// guest's power-off, quit and QEMU's exit.
const StopWait = answerWait + (answerWait + powerOffWait) + (answerWait + quitWait)

// StopStep is the step of StopQEMU that QEMU ended at.
type StopStep int

const (
	// StopExited is a QEMU that had exited before it was asked anything.
	StopExited StopStep = iota
	// StopPoweredOff is a running guest that powered itself off at its power button.
	StopPoweredOff
	// StopQuit is a QEMU that quit when asked.
	StopQuit
	// StopKilled is a QEMU sent SIGKILL: StopQEMU returns once it is sent, not once QEMU is reaped.
	StopKilled
)

// StopQEMU ends the QEMU m is the monitor of, asking first: a running guest's power button, then
// QEMU's quit, then kill, each step given a bounded time to end it (powerOffWait, quitWait) and
// ctx bounding all but the last. A monitor that does not answer within answerWait is a QEMU busy,
// as one loading a state is, or a monitor closed: it is killed. exited is closed once QEMU has
// exited, or later, as Stop's is after the processes beside QEMU: the step is as exact as exited.
// It is Stop's steps, for a QEMU that Start did not start, as one a caller before this one
// started, which the caller kills; nil m is a machine with no monitor to ask, killed at once. The
// error is kill's.
func StopQEMU(ctx context.Context, m *QEMU, exited <-chan struct{}, kill func() error) (StopStep, error) {
	select {
	case <-exited:
		return StopExited, nil
	default:
	}
	if m != nil {
		actx, cancel := context.WithTimeout(ctx, answerWait)
		st, err := m.Status(actx)
		cancel()
		if err == nil && st == Running && ask(ctx, m.Shutdown, exited, powerOffWait) {
			return StopPoweredOff, nil
		}
		if err == nil && ask(ctx, m.Quit, exited, quitWait) {
			return StopQuit, nil
		}
	}
	return StopKilled, kill()
}

// ask sends one of StopQEMU's commands and says whether QEMU exited within d of it.
func ask(ctx context.Context, command func(context.Context) error, exited <-chan struct{}, d time.Duration) bool {
	actx, cancel := context.WithTimeout(ctx, answerWait)
	err := command(actx)
	cancel()
	if err != nil {
		return false
	}
	wctx, cancel := context.WithTimeout(ctx, d)
	defer cancel()
	select {
	case <-exited:
		return true
	case <-wctx.Done():
		return false
	}
}

// handover is what Start hands QEMU besides the caller's Files: the descriptors it opens, numbered
// from first, and the descriptor sets among them.
type handover struct {
	first int
	files []*os.File
	// sockets are the monitors bound for the caller.
	sockets []boundSocket
}

// boundSocket is a monitor's socket as Start bound it: its path, and the file that bind made
// there, which another bind of the path replaces with a file of its own.
type boundSocket struct {
	path string
	file fs.FileInfo
}

// removeSockets removes each socket that is still the one Start bound. A path bound again since,
// by a Start of the next machine while this QEMU was reaped late (a QEMU in an I/O stall takes
// SIGKILL when it wakes, minutes on), is that machine's monitor, and stays: removed, nothing
// could reach the new QEMU by path (#507). The device and inode say which file is there, and the
// modification time tells a new socket from the old one whose freed inode a filesystem such as
// ext4 hands out again.
func removeSockets(sockets []boundSocket) {
	for _, s := range sockets {
		st, err := os.Lstat(s.path)
		if err != nil {
			continue // nothing left there to remove
		}
		if os.SameFile(st, s.file) && st.ModTime().Equal(s.file.ModTime()) {
			_ = os.Remove(s.path)
		}
	}
}

func (h *handover) add(f *os.File) int {
	h.files = append(h.files, f)
	return h.first + len(h.files) - 1
}

// set adds a descriptor set of f to s, and returns its id: one above every set s has.
func (h *handover) set(s *Spec, f *os.File, opaque string) int {
	id := 1
	for _, set := range s.FDSets {
		id = max(id, set.ID+1)
	}
	s.FDSets = append(slices.Clip(s.FDSets), FDSet{ID: id, FDs: []FD{{Num: h.add(f), Opaque: opaque}}})
	return id
}

// close closes Start's copies of what it hands QEMU: QEMU has its own once it has started.
func (h *handover) close() {
	for _, f := range h.files {
		_ = f.Close()
	}
	h.files = nil
}

func (h *handover) removeSockets() { removeSockets(h.sockets) }

// monitors binds each monitor s names by path, which QEMU is then handed as a descriptor, and adds
// one of Start's own, already connected to: the returned connection.
//
// Start's own is bound in a directory of its own, made and removed here: the connection and the
// listener outlive their name, and nothing else can reach a monitor that has none.
func (h *handover) monitors(s *Spec) (*net.UnixConn, error) {
	s.Monitors = slices.Clone(s.Monitors)
	for i := range s.Monitors {
		m := &s.Monitors[i]
		if m.Socket == "" {
			continue
		}
		// Here and not only in validate, which Start runs once the sockets are bound: Go's
		// refusal of too long a path is a bare "invalid argument".
		if err := socketFits(m.Socket); err != nil {
			h.removeSockets()
			return nil, err
		}
		f, err := listen(m.Socket)
		if err != nil {
			h.removeSockets()
			return nil, err
		}
		st, err := os.Lstat(m.Socket)
		if err != nil {
			_ = f.Close()
			_ = os.Remove(m.Socket)
			h.removeSockets()
			return nil, fmt.Errorf("reading the monitor's socket Start bound: %w", err)
		}
		h.sockets = append(h.sockets, boundSocket{path: m.Socket, file: st})
		m.FD, m.Socket = h.add(f), ""
	}
	// In /tmp and not under TMPDIR, which can be longer than the 108 bytes a socket's path has.
	dir, err := os.MkdirTemp("/tmp", "machine")
	if err != nil {
		h.removeSockets()
		return nil, fmt.Errorf("making a directory for the machine's monitor: %w", err)
	}
	defer func() { _ = os.RemoveAll(dir) }()
	path := filepath.Join(dir, "m")
	f, err := listen(path)
	if err != nil {
		h.removeSockets()
		return nil, err
	}
	s.Monitors = append(s.Monitors, Monitor{FD: h.add(f)})
	conn, err := net.DialUnix("unix", nil, &net.UnixAddr{Name: path, Net: "unix"})
	if err != nil {
		h.removeSockets()
		return nil, fmt.Errorf("connecting to the machine's monitor: %w", err)
	}
	return conn, nil
}

// listen is a listening socket at path, as a file to hand QEMU. A socket left at path by a
// machine before is replaced, and anything else there is an error.
func listen(path string) (*os.File, error) {
	if st, err := os.Lstat(path); err == nil && st.Mode().Type() == fs.ModeSocket {
		_ = os.Remove(path)
	}
	l, err := net.ListenUnix("unix", &net.UnixAddr{Name: path, Net: "unix"})
	if err != nil {
		return nil, fmt.Errorf("listening for the machine's monitor: %w", err)
	}
	l.SetUnlinkOnClose(false)
	defer func() { _ = l.Close() }()
	f, err := l.File()
	if err != nil {
		_ = os.Remove(path)
		return nil, fmt.Errorf("handing over the monitor at %s: %w", path, err)
	}
	return f, nil
}

// devices opens each device node s needs that it was not handed: /dev/kvm under KVM,
// /dev/vhost-vsock for a vsock, and /dev/vhost-net for each NIC. /dev/userfaultfd is not among
// them: a fast load hands it over itself, for as long as it needs it (Resume).
func (h *handover) devices(s *Spec, open func(string) (*os.File, error)) error {
	if s.accel() == "kvm" && s.KVMFDSet == 0 {
		f, err := open("/dev/kvm")
		if err != nil {
			return err
		}
		s.KVMFDSet = h.set(s, f, "/dev/kvm")
	}
	if s.VsockCID != 0 && s.VsockFD == 0 {
		f, err := open("/dev/vhost-vsock")
		if err != nil {
			return err
		}
		s.VsockFD = h.add(f)
	}
	s.NICs = slices.Clone(s.NICs)
	for i := range s.NICs {
		if s.NICs[i].VhostFD != 0 || s.NICs[i].hub || s.NICs[i].Passt != "" {
			continue
		}
		f, err := open("/dev/vhost-net")
		if err != nil {
			return err
		}
		s.NICs[i].VhostFD = h.add(f)
	}
	return nil
}

func openDevice(path string) (*os.File, error) {
	f, err := os.OpenFile(path, os.O_RDWR, 0) // mutate-exempt: the mode is read only with O_CREATE, which this has not
	if err != nil {
		return nil, fmt.Errorf("opening %s for the machine: %w", path, err)
	}
	return f, nil
}

// console hands QEMU the console as a descriptor set: a pipe whose other end it returns, for
// Start to read into w when w is set, or the file a file: console names, opened append-only.
// Any other console is QEMU's to open, and stays as s has it.
func (h *handover) console(s *Spec, w io.Writer) (*os.File, error) {
	if w != nil {
		r, pw, err := os.Pipe()
		if err != nil {
			return nil, fmt.Errorf("making the console's pipe: %w", err)
		}
		s.Console, s.ConsoleFDSet = "", h.set(s, pw, "console")
		return r, nil
	}
	path, ok := strings.CutPrefix(s.Console, "file:")
	if !ok {
		return nil, nil
	}
	// #nosec G304 -- the console the caller's Spec names
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_APPEND|os.O_CREATE, 0o600)
	if err != nil {
		return nil, fmt.Errorf("opening the console %s for the machine: %w", path, err)
	}
	s.Console, s.ConsoleFDSet = "", h.set(s, f, path)
	return nil, nil
}

// output is what a process writes on a pipe, read into a writer as it comes until the process has
// exited (end).
type output struct {
	r    *os.File
	read chan struct{}
}

// newOutput is an output read into w, and the pipe's other end, for the process to write on.
func newOutput(w io.Writer) (*output, *os.File, error) {
	r, pw, err := os.Pipe()
	if err != nil {
		return nil, nil, fmt.Errorf("making a pipe to read a process's output from: %w", err)
	}
	return readOutput(r, w), pw, nil
}

// readOutput starts reading the pipe r into w.
func readOutput(r *os.File, w io.Writer) *output {
	o := &output{r: r, read: make(chan struct{})}
	go func() {
		defer close(o.read)
		if _, err := io.Copy(w, r); errors.Is(err, os.ErrDeadlineExceeded) {
			_, _ = io.Copy(w, bytes.NewReader(left(r)))
		}
		_ = r.Close()
	}()
	return o
}

// end returns once what the process wrote is in w. The process has exited, so the pipe has the last
// of it, and its end of file is not waited for: that comes when every holder has closed it, and a
// QEMU taken over can hand its stderr to a process that outlives it. exec.Cmd, copying, waits for
// that process, or for Cmd.WaitDelay, after which it loses what a slow w had not taken.
func (o *output) end() {
	_ = o.r.SetReadDeadline(time.Now())
	<-o.read
}

// left is what is in the pipe r now, read once end has cut its reader's wait for more.
func left(r *os.File) []byte {
	_ = r.SetReadDeadline(time.Time{})
	b := make([]byte, 64<<10) // mutate-exempt: as much as a pipe holds, and room for more reads the same
	n := 0
	if c, err := r.SyscallConn(); err == nil {
		_ = c.Read(func(fd uintptr) bool {
			n, _ = syscall.Read(int(fd), b) // #nosec G115 -- a descriptor; nothing left is EAGAIN, for os.Pipe's do not block
			return true
		})
	}
	return b[:max(n, 0)]
}

// tail is the last tailSize bytes written to it, passed on to w when w is set. A w that fails is
// left behind and the tail kept: QEMU's stderr is not stopped for it.
type tail struct {
	w      io.Writer
	mu     sync.Mutex
	b      []byte
	failed bool
}

func (t *tail) Write(p []byte) (int, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.b = append(t.b, p...)
	if len(t.b) > tailSize {
		t.b = t.b[len(t.b)-tailSize:]
	}
	if t.w != nil && !t.failed {
		_, err := t.w.Write(p)
		t.failed = err != nil
	}
	return len(p), nil
}

func (t *tail) String() string {
	t.mu.Lock()
	defer t.mu.Unlock()
	return string(t.b)
}

// PanicLine is the line of console saying the guest's kernel panicked, from the kernel's mark
// on, and whether a line says one. panic() prints "Kernel panic - not syncing: X" and then
// "---[ end Kernel panic - not syncing: X ]---", which both read as the first. Of several, it is
// the last: a console that holds several boots ends with the boot that ended QEMU.
func PanicLine(console []string) (string, bool) {
	const mark = "Kernel panic - "
	for _, line := range slices.Backward(console) {
		if at := strings.Index(line, mark); at >= 0 {
			return strings.TrimSpace(strings.TrimSuffix(strings.TrimSpace(line[at:]), "]---")), true
		}
	}
	return "", false
}

// panicWatch passes the console on to w and keeps its panic's line, as PanicLine reads it.
type panicWatch struct {
	w io.Writer
	// line is the console's line so far, up to a length a panic's line fits in.
	line   []byte
	mu     sync.Mutex
	said   string
	failed bool
}

func (c *panicWatch) Write(p []byte) (int, error) {
	n := len(p)
	if !c.failed {
		_, err := c.w.Write(p)
		c.failed = err != nil
	}
	for {
		line, rest, ended := bytes.Cut(p, []byte("\n"))
		c.keep(line)
		if !ended {
			return n, nil
		}
		if said, ok := PanicLine([]string{string(c.line)}); ok {
			c.mu.Lock()
			c.said = said
			c.mu.Unlock()
		}
		c.line, p = c.line[:0], rest
	}
}

// keep adds b to the line so far, which is cut at 512 bytes: a panic's line is shorter.
func (c *panicWatch) keep(b []byte) {
	c.line = append(c.line, b[:min(len(b), 512-len(c.line))]...)
}

func (c *panicWatch) panicked() string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.said
}
