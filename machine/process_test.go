// SPDX-License-Identifier: Apache-2.0

package machine

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/spin-stack/machine/qmp"
)

// fakeMode is the variable that makes this test binary a QEMU, and says which: Start is held to
// what a process does - exits, refuses, ignores a button, stops answering - which only a process
// can do.
const fakeMode = "MACHINE_FAKE_QEMU"

func TestMain(m *testing.M) {
	if mode := os.Getenv(fakeMode); mode != "" {
		os.Exit(fakeQEMUMain(mode, os.Args[1:]))
	}
	os.Exit(m.Run())
}

// fakeQEMUMain is QEMU as Start runs it, in mode:
//
//   - obeys: the power button ends a running guest, quit ends QEMU, each with its SHUTDOWN.
//   - ignores-button: quit ends QEMU; the button is answered and does nothing.
//   - ignores-all: the button and quit are answered and do nothing.
//   - busy: the handshake is answered and nothing after it, as while a state loads.
//   - silent: no monitor is ever accepted.
//   - refuses: it says why on stderr and exits 1, as QEMU refusing its command line does.
//   - panics: the console says the kernel panicked, and QEMU exits as panic=1 has it.
//   - hands-over: quit ends QEMU, which leaves its streams to a process of its own (handOver).
func fakeQEMUMain(mode string, args []string) int {
	if strings.HasPrefix(mode, "swtpm") {
		return fakeSWTPMMain(mode, args)
	}
	if strings.HasPrefix(mode, "passt") {
		return fakePasstMain(mode, args)
	}
	if mode == "refuses" {
		fmt.Fprintln(os.Stderr, "qemu-system-x86_64: warning: something on the way")
		fmt.Fprintln(os.Stderr, "qemu-system-x86_64: -cpu Fancy: Host doesn't support requested features")
		return 1
	}
	if mode == "silent" {
		time.Sleep(time.Minute)
		return 0
	}
	status := os.Getenv("FAKE_STATUS")
	if status == "" {
		status = "running"
	}
	f := &fake{mode: mode, status: status, exit: make(chan int, 1)}
	for i, a := range args {
		if i == 0 {
			continue
		}
		switch args[i-1] {
		case "-chardev":
			// The TPM's control channel, and its data channel with it: what swtpm reads first is
			// QEMU's, and QEMU's exit closes it.
			if m := regexp.MustCompile(`^socket,id=tpm,fd=(\d+)$`).FindStringSubmatch(a); m != nil {
				n, _ := strconv.Atoi(m[1])
				f.mu.Lock()
				f.tpm = os.NewFile(uintptr(n), "tpm")
				f.tpmSays("TPM2_Startup")
				f.mu.Unlock()
			}
			// A QEMU that panics never serves its monitors: one served first would answer the
			// handshake before the console is written.
			if m := regexp.MustCompile(`^socket,id=\w+,fd=(\d+),server=on`).FindStringSubmatch(a); m != nil && mode != "panics" {
				n, _ := strconv.Atoi(m[1])
				l, err := net.FileListener(os.NewFile(uintptr(n), "monitor"))
				if err != nil {
					fmt.Fprintln(os.Stderr, "fake: a monitor descriptor that does not listen:", err)
					return 2
				}
				go f.accept(l)
			}
		case "-netdev":
			// A NIC's socket to passt: what passt reads is QEMU's frames, and QEMU's exit closes it.
			if m := regexp.MustCompile(`^stream,id=net\d+,server=off,addr.type=fd,addr.str=(\d+)$`).FindStringSubmatch(a); m != nil {
				n, _ := strconv.Atoi(m[1])
				_, _ = os.NewFile(uintptr(n), "passt").WriteString("a frame\n")
			}
		case "-add-fd":
			if m := regexp.MustCompile(`^fd=(\d+),set=\d+,opaque=console$`).FindStringSubmatch(a); m != nil {
				n, _ := strconv.Atoi(m[1])
				c := os.NewFile(uintptr(n), "console")
				f.mu.Lock()
				f.console = c
				f.mu.Unlock()
				if mode == "panics" {
					_, _ = c.WriteString("[    0.9] Run /sbin/init as init process\n[    1.0] Kernel pa")
					_, _ = c.WriteString("nic - not syncing: Attempted to kill init! exitcode=0x00000100\n")
					return 0
				}
			}
		}
	}
	return <-f.exit
}

// handOver leaves this process's streams, and every descriptor it was started with, to one of its
// own, which holds them open for a minute and writes nothing, as a QEMU taken over can. Its pid is
// written where FAKE_HOLDER says, for the test to end it (startHolding).
func handOver() {
	self, _ := os.Executable()
	c := exec.Command(self)
	c.Env = append(os.Environ(), fakeMode+"=silent")
	c.Stdin, c.Stdout, c.Stderr = os.Stdin, os.Stdout, os.Stderr
	if err := c.Start(); err != nil {
		return
	}
	_ = os.WriteFile(os.Getenv("FAKE_HOLDER"), []byte(strconv.Itoa(c.Process.Pid)), 0o600)
}

// fakeSWTPMMain is swtpm as Start runs it: its state directory and its control channel, descriptor 3,
// from its command line, and its --flags. It writes into the directory the lines QEMU sent on the
// channel. At CMD_SHUTDOWN, QEMU's clean exit, it also writes the TPM2_Shutdown(STATE) that swtpm
// sends its TPM when the TPM's last command was not a TPM2_Shutdown, unless its --flags have
// disable-auto-shutdown (swtpm 0.10.2, #982). It exits once QEMU's end is closed: 0, or, as
// swtpm-fails, 1 having said why, and as swtpm-hands-over, having left its streams to another process
// as well. swtpm waits for CMD_SHUTDOWN instead, and after a QEMU killed it runs until beside.end
// kills it, besideWait later, which no test here waits for.
func fakeSWTPMMain(mode string, args []string) int {
	want := []string{"socket", "--tpm2", "--tpmstate", "", "--ctrl", "type=unixio,clientfd=3"}
	if len(args) < len(want) || !strings.HasPrefix(args[3], "dir=") || !strings.HasSuffix(args[3], ",mode=0600") {
		fmt.Fprintf(os.Stderr, "fake swtpm: a command line swtpm would not be given: %q\n", args)
		return 2
	}
	for i, w := range want {
		if w != "" && args[i] != w {
			fmt.Fprintf(os.Stderr, "fake swtpm: argument %d is %q, not %q\n", i, args[i], w)
			return 2
		}
	}
	var flags []string
	switch more := args[len(want):]; {
	case len(more) == 2 && more[0] == "--flags":
		flags = strings.Split(more[1], ",")
	case len(more) != 0:
		fmt.Fprintf(os.Stderr, "fake swtpm: a command line swtpm would not be given: %q\n", args)
		return 2
	}
	dir := strings.TrimSuffix(strings.TrimPrefix(args[3], "dir="), ",mode=0600")
	var said []byte
	last := ""
	in := bufio.NewScanner(os.NewFile(3, "control"))
	for in.Scan() {
		line := in.Text()
		if line == "CMD_SHUTDOWN" && !strings.HasPrefix(last, "TPM2_Shutdown") && !slices.Contains(flags, "disable-auto-shutdown") {
			said = append(said, "TPM2_Shutdown(STATE)\n"...)
		}
		said = append(said, line+"\n"...)
		last = line
	}
	if in.Err() != nil {
		return 2
	}
	// Slower than the QEMU it follows out, so that a Start that did not wait for swtpm returns
	// before it has written.
	time.Sleep(100 * time.Millisecond)
	if err := os.WriteFile(filepath.Join(dir, "said"), said, 0o600); err != nil {
		return 2
	}
	if mode == "swtpm-hands-over" {
		handOver()
	}
	if mode != "swtpm" {
		fmt.Fprintln(os.Stderr, "swtpm: Could not open lockfile: Resource temporarily unavailable")
		return 1
	}
	return 0
}

// fakePasstOut is the directory the fake passt writes what it read into: passt has no state
// directory of its own to say it in.
const fakePasstOut = "MACHINE_FAKE_PASST_OUT"

// fakePasstMain is passt as Start runs it: its socket, descriptor 3, and its addresses from its
// command line. It writes what QEMU sent on the socket to fakePasstOut, and exits once QEMU's end
// is closed, as passt does with --fd: 0, or, as passt-fails, 1 having said why.
func fakePasstMain(mode string, args []string) int {
	want := []string{"--foreground", "--fd", "3", "--ipv4-only", "--address", "10.0.2.15/24",
		"--gateway", "10.0.2.2", "--no-map-gw", "--dns-forward", "10.0.2.3"}
	if !slices.Equal(args, want) {
		fmt.Fprintf(os.Stderr, "fake passt: a command line passt would not be given: %q\n", args)
		return 2
	}
	said, err := io.ReadAll(os.NewFile(3, "socket"))
	if err != nil {
		return 2
	}
	if err := os.WriteFile(filepath.Join(os.Getenv(fakePasstOut), "said"), said, 0o600); err != nil {
		return 2
	}
	if mode == "passt-fails" {
		fmt.Fprintln(os.Stderr, "passt: Couldn't open user namespace /proc/self/ns/user: Permission denied")
		return 1
	}
	return 0
}

// spokenLines is how many lines a hands-over QEMU says on stderr as it ends: more than one read of
// its pipe, and less than the pipe holds.
const spokenLines = 1500

type fake struct {
	mode, status string
	exit         chan int
	mu           sync.Mutex
	clients      []*bufio.Writer
	// tpm is swtpm's channel, when the machine has a TPM, and console the pipe Start reads.
	tpm, console *os.File
}

// tpmSays sends swtpm a line, as QEMU does on the TPM's channels: a TPM command of the guest's or a
// control command of QEMU's. f.mu is held.
func (f *fake) tpmSays(line string) {
	if f.tpm != nil {
		_, _ = f.tpm.WriteString(line + "\n")
	}
}

func (f *fake) accept(l net.Listener) {
	for {
		c, err := l.Accept()
		if err != nil {
			return
		}
		go f.serve(c)
	}
}

// broadcast sends an event to every monitor, and ends QEMU with code, telling swtpm to end as QEMU
// does on its way out.
func (f *fake) end(event string, code int) {
	f.mu.Lock()
	for _, w := range f.clients {
		_, _ = w.WriteString(event + "\n")
		_ = w.Flush()
	}
	f.tpmSays("CMD_SHUTDOWN")
	f.mu.Unlock()
	f.exit <- code
}

func (f *fake) serve(c net.Conn) {
	w := bufio.NewWriter(c)
	f.mu.Lock()
	f.clients = append(f.clients, w)
	_, _ = w.WriteString(`{"QMP": {"version": {"qemu": {"major": 11, "minor": 2, "micro": 0}, "package": ""}, "capabilities": []}}` + "\n")
	_ = w.Flush()
	f.mu.Unlock()
	in := bufio.NewScanner(c)
	for in.Scan() {
		var req struct {
			Execute   string          `json:"execute"`
			Arguments map[string]any  `json:"arguments"`
			ID        json.RawMessage `json:"id"`
		}
		_ = json.Unmarshal(in.Bytes(), &req)
		reply := `{"return": {}}`
		switch {
		case req.Execute == "qmp_capabilities":
		case f.mode == "busy":
			continue
		case req.Execute == "query-status":
			reply = `{"return": {"status": "` + f.status + `"}}`
		default:
			if r, ok := recordAnswers(call{Command: req.Execute, Args: req.Arguments}); ok {
				reply = r
			}
		}
		f.mu.Lock()
		_, _ = w.WriteString(reply[:len(reply)-1] + `, "id": ` + string(req.ID) + "}\n")
		_ = w.Flush()
		f.mu.Unlock()
		switch {
		case req.Execute == "system_powerdown" && f.mode == "obeys":
			f.mu.Lock()
			f.tpmSays("TPM2_Shutdown(CLEAR)") // the guest's kernel, powering off
			f.mu.Unlock()
			f.end(`{"event": "SHUTDOWN", "data": {"guest": true, "reason": "guest-shutdown"}}`, 0)
		case req.Execute == "quit" && f.mode == "hands-over":
			for i := range spokenLines {
				fmt.Fprintf(os.Stderr, "qemu-system-x86_64: line %d\n", i)
			}
			handOver()
			_, _ = os.Stdout.WriteString("the last of stdout")
			f.mu.Lock()
			if f.console != nil {
				_, _ = f.console.WriteString("[    9.9] Kernel panic - the console's last\n")
			}
			f.mu.Unlock()
			f.end(`{"event": "SHUTDOWN", "data": {"guest": false, "reason": "host-qmp-quit"}}`, 0)
		case req.Execute == "quit" && (f.mode == "obeys" || f.mode == "ignores-button"):
			fmt.Fprintln(os.Stderr, "qemu-system-x86_64: terminating on signal from QMP")
			f.end(`{"event": "SHUTDOWN", "data": {"guest": false, "reason": "host-qmp-quit"}}`, 0)
		}
	}
}

// startFake is Start of a fake QEMU in mode, with a Spec that validates and opens no device.
func startFake(t *testing.T, ctx context.Context, mode string, s Spec, o StartOptions) (*Process, error) {
	t.Helper()
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	if s.Kernel == "" {
		s.Kernel = bzImageStub(t)
	}
	s.QEMU, s.Firmware, s.Accel = self, t.TempDir(), "tcg"
	s.BootCPUs, s.Memory.BaseMB = 1, 128
	shape := o.Cmd
	o.Cmd = func(c *exec.Cmd) {
		// Under -race a process sleeps a second on its way out (atexit_sleep_ms), which a QEMU does
		// not, and which Stop would wait out as a QEMU that did not quit.
		c.Env = append(os.Environ(), fakeMode+"="+mode, "GORACE=atexit_sleep_ms=0")
		if shape != nil {
			shape(c)
		}
	}
	p, err := Start(ctx, s, o)
	if err == nil {
		t.Cleanup(func() { p.Kill() })
	}
	return p, err
}

func signalOf(e Exit) syscall.Signal {
	ws := e.State.Sys().(syscall.WaitStatus)
	if !ws.Signaled() {
		return 0
	}
	return ws.Signal()
}

func TestStopEscalatesUntilQEMUEnds(t *testing.T) {
	for _, c := range []struct {
		mode, status string
		code         int
		signal       syscall.Signal
		end          ShutdownCause
		// asked is the commands Stop sent, in order.
		asked string
	}{
		{"obeys", "running", 0, 0, GuestShutdown, "query-status system_powerdown"},
		// A guest that is not running cannot answer its button: QEMU is asked to quit.
		{"obeys", "prelaunch", 0, 0, HostQuit, "query-status quit"},
		{"ignores-button", "running", 0, 0, HostQuit, "query-status system_powerdown quit"},
		{"ignores-all", "running", -1, syscall.SIGKILL, "", "query-status system_powerdown quit"},
		// A QEMU loading a state answers nothing, and is killed once the status goes unanswered.
		{"busy", "running", -1, syscall.SIGKILL, "", "query-status"},
	} {
		t.Run(c.mode+" "+c.status, func(t *testing.T) {
			t.Setenv("FAKE_STATUS", c.status)
			var asked []string
			var mu sync.Mutex
			p, err := startFake(t, ctx(t), c.mode, Spec{}, StartOptions{Observer: qmp.Observer{
				Command: func(ctx context.Context, name string) (context.Context, func(error)) {
					mu.Lock()
					asked = append(asked, name)
					mu.Unlock()
					return ctx, func(error) {}
				},
			}})
			if err != nil {
				t.Fatal(err)
			}
			mu.Lock()
			asked = nil // the handshake's
			mu.Unlock()
			start := time.Now()
			e := p.Stop(context.Background())
			took := time.Since(start)
			if e.State.ExitCode() != c.code || signalOf(e) != c.signal {
				t.Errorf("Stop ended QEMU with %s, want code %d, signal %v", e.State, c.code, c.signal)
			}
			switch {
			case c.end == "" && e.End != nil:
				t.Errorf("Exit.End %+v of a QEMU that sent no SHUTDOWN", *e.End)
			case c.end != "" && (e.End == nil || e.End.Reason != c.end):
				t.Errorf("Exit.End %+v, want %s", e.End, c.end)
			// A prefix: a test binary built for coverage warns on its stderr, which the Exit carries.
			case c.end != "" && !strings.HasPrefix(e.String(), fmt.Sprintf("exit status 0, the machine having ended (%s)", c.end)):
				t.Errorf("Exit says %q, want how QEMU ended and the SHUTDOWN it sent", e)
			}
			if p.Pid() <= 0 {
				t.Errorf("pid %d", p.Pid())
			}
			mu.Lock()
			if got := strings.Join(asked, " "); got != c.asked {
				t.Errorf("Stop asked %q, want %q", got, c.asked)
			}
			mu.Unlock()
			// Each step is bounded: a QEMU deaf to all of it is killed after the button's and
			// quit's waits, and one that answers nothing after the status's.
			if limit := p.StopBound(); took > limit {
				t.Errorf("Stop took %v, over its bound %v", took, limit)
			}
			// A guest deaf to its button is given its whole power-off before QEMU is asked to quit,
			// and a QEMU deaf to quit its whole quit before it is killed.
			least := map[string]time.Duration{"ignores-button": powerOffWait, "ignores-all": powerOffWait + quitWait}[c.mode]
			if took < least {
				t.Errorf("Stop took %v, less than the %v its steps give the guest and QEMU", took, least)
			}
			if again := p.Stop(context.Background()); again.State != e.State {
				t.Errorf("a second Stop said %s, the first %s", again.State, e.State)
			}
			select {
			case <-p.Exited():
			default:
				t.Error("Exited is open once Stop has returned")
			}
		})
	}
}

// StopQEMU is Stop's steps over a QEMU Start did not start: the caller's exit and kill. It says
// which step ended QEMU, kills at once when there is no monitor to ask, and kills nothing that has
// exited.
func TestStopQEMUSaysWhichStepEndedIt(t *testing.T) {
	refused := errors.New("kill refused")
	for _, c := range []struct {
		name, mode string
		noMonitor  bool
		exited     bool
		killErr    error
		want       StopStep
		killed     bool
	}{
		{"a guest that powers off at its button", "obeys", false, false, nil, StopPoweredOff, false},
		{"a guest deaf to its button", "ignores-button", false, false, nil, StopQuit, false},
		{"a QEMU deaf to it all", "ignores-all", false, false, nil, StopKilled, true},
		{"a QEMU with no monitor to ask", "obeys", true, false, nil, StopKilled, true},
		{"a QEMU that had exited", "obeys", false, true, nil, StopExited, false},
		{"a kill that fails", "ignores-all", false, false, refused, StopKilled, true},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Setenv("FAKE_STATUS", "running")
			p, err := startFake(t, ctx(t), c.mode, Spec{}, StartOptions{})
			if err != nil {
				t.Fatal(err)
			}
			exited := p.Exited()
			if c.exited {
				done := make(chan struct{})
				close(done)
				exited = done
			}
			m := p.QEMU
			if c.noMonitor {
				m = nil
			}
			killed := false
			step, err := StopQEMU(ctx(t), m, exited, func() error {
				killed = true
				if c.killErr != nil {
					return c.killErr
				}
				return p.cmd.Process.Kill()
			})
			if step != c.want || killed != c.killed || !errors.Is(err, c.killErr) {
				t.Errorf("StopQEMU = %d, %v, killed %t; want %d, %v, killed %t", step, err, killed, c.want, c.killErr, c.killed)
			}
		})
	}
}

// The bound of a stop is StopWait, then each process beside QEMU's wait to follow it out, then the
// monitor's last lines.
func TestAStopsBoundCountsEachProcessBesideQEMU(t *testing.T) {
	plain, err := startFake(t, ctx(t), "obeys", Spec{}, StartOptions{})
	if err != nil {
		t.Fatal(err)
	}
	s, o, _ := tpmSpec(t, "swtpm")
	withTPM, err := startFake(t, ctx(t), "obeys", s, o)
	if err != nil {
		t.Fatal(err)
	}
	if got, want := plain.StopBound(), StopWait+answerWait; got != want {
		t.Errorf("a machine with nothing beside it is bounded by %v, want %v", got, want)
	}
	if got, want := withTPM.StopBound()-plain.StopBound(), besideWait; got != want {
		t.Errorf("a swtpm beside QEMU adds %v to the bound, want %v", got, want)
	}
}

func TestStopKillsOnceItsContextIsDone(t *testing.T) {
	p, err := startFake(t, ctx(t), "ignores-all", Spec{}, StartOptions{})
	if err != nil {
		t.Fatal(err)
	}
	c, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()
	start := time.Now()
	e := p.Stop(c)
	if signalOf(e) != syscall.SIGKILL {
		t.Errorf("Stop ended QEMU with %s, want SIGKILL", e.State)
	}
	if took := time.Since(start); took > time.Second {
		t.Errorf("Stop took %v with 100 ms to stop in", took)
	}
}

func TestAQEMUThatEndsBeforeItAnswersFailsTheStartAtOnce(t *testing.T) {
	var stderr bytes.Buffer
	start := time.Now()
	_, err := startFake(t, ctx(t), "refuses", Spec{}, StartOptions{Stderr: &stderr})
	if err == nil {
		t.Fatal("Start of a QEMU that exited succeeded")
	}
	for _, want := range []string{"QEMU ended before its monitor answered: exit status 1", "Host doesn't support requested features", "warning: something on the way"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("Start's error %q does not say %q", err, want)
		}
	}
	if !strings.Contains(stderr.String(), "Host doesn't support") {
		t.Errorf("the caller's stderr got %q", stderr.String())
	}
	if took := time.Since(start); took > 5*time.Second {
		t.Errorf("Start took %v to see QEMU had exited", took)
	}
}

func TestAMonitorThatNeverAnswersFailsTheStartAndQEMUGoes(t *testing.T) {
	c, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancel()
	_, err := startFake(t, c, "silent", Spec{}, StartOptions{})
	if err == nil || !strings.Contains(err.Error(), "did not answer") || !strings.Contains(err.Error(), "signal: killed") {
		t.Errorf("Start of a QEMU that never greets: %v, want its monitor not answering and QEMU killed", err)
	}
}

func TestExitSaysAPanicOnlyFromAConsoleStartReads(t *testing.T) {
	var console bytes.Buffer
	p, err := startFake(t, ctx(t), "panics", Spec{}, StartOptions{Console: &console})
	if err == nil {
		e := p.Wait()
		t.Fatalf("Start of a QEMU that panicked before its monitor answered succeeded: %s", e)
	}
	if !strings.Contains(err.Error(), "the guest having panicked: Kernel panic - not syncing: Attempted to kill init! exitcode=0x00000100") {
		t.Errorf("Start's error %q does not carry the panic's line", err)
	}
	if !strings.Contains(console.String(), "Run /sbin/init") {
		t.Errorf("the caller's console got %q", console.String())
	}
}

func TestStartBindsTheCallersMonitorsBeforeQEMURuns(t *testing.T) {
	dir, err := os.MkdirTemp("/tmp", "pt")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	sock := filepath.Join(dir, "q")
	// A socket a machine before left behind is replaced.
	if l, err := net.ListenUnix("unix", &net.UnixAddr{Name: sock, Net: "unix"}); err == nil {
		l.SetUnlinkOnClose(false)
		_ = l.Close()
	}
	p, err := startFake(t, ctx(t), "obeys", Spec{Monitors: []Monitor{{Socket: sock}}}, StartOptions{})
	if err != nil {
		t.Fatal(err)
	}
	conn, err := net.DialUnix("unix", nil, &net.UnixAddr{Name: sock, Net: "unix"})
	if err != nil {
		t.Fatal(err)
	}
	other, err := connect(conn)
	if err != nil {
		t.Fatalf("the caller's monitor: %v", err)
	}
	defer func() { _ = other.Close() }()
	// The machine's own monitor ends it, and the caller's sees it go.
	if err := p.Quit(ctx(t)); err != nil {
		t.Fatal(err)
	}
	if e := p.Wait(); e.State.ExitCode() != 0 || e.End == nil {
		t.Errorf("a quit QEMU ended %s", e)
	}
	select {
	case <-other.Done():
	case <-time.After(5 * time.Second):
		t.Error("the caller's monitor outlived QEMU")
	}
	if _, err := os.Lstat(sock); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("the monitor's socket is still there once QEMU has exited: %v", err)
	}
}

// A socket bound at the monitor's path while QEMU was still to be reaped is the next machine's,
// and stays once QEMU has gone (#507).
func TestTheMonitorsSocketBoundAgainOutlivesTheQEMUBefore(t *testing.T) {
	for _, c := range []struct {
		name string
		// again makes the next machine's socket at path.
		again func(t *testing.T, path string)
	}{
		{"at a new inode", func(t *testing.T, path string) {
			// The next machine's Start replaces a socket left at its path, as listen does.
			if err := os.Remove(path); err != nil {
				t.Fatal(err)
			}
			next, err := net.ListenUnix("unix", &net.UnixAddr{Name: path, Net: "unix"})
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = next.Close() })
		}},
		{"at the freed inode, as ext4 hands one out again", func(t *testing.T, path string) {
			// A new socket at the old one's inode differs from it in when it was made.
			when := time.Now().Add(time.Hour)
			if err := os.Chtimes(path, when, when); err != nil {
				t.Fatal(err)
			}
		}},
	} {
		t.Run(c.name, func(t *testing.T) {
			dir, err := os.MkdirTemp("/tmp", "pt")
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = os.RemoveAll(dir) })
			sock := filepath.Join(dir, "q")
			p, err := startFake(t, ctx(t), "obeys", Spec{Monitors: []Monitor{{Socket: sock}}}, StartOptions{})
			if err != nil {
				t.Fatal(err)
			}
			c.again(t, sock)
			if e := p.Kill(); signalOf(e) != syscall.SIGKILL {
				t.Fatalf("a killed QEMU ended %s", e)
			}
			if _, err := os.Lstat(sock); err != nil {
				t.Errorf("the next machine's socket, once the QEMU before it was reaped: %v", err)
			}
		})
	}
}

// A file as Stderr is QEMU's own: what QEMU writes reaches it with nothing copied in the caller's
// process, so it still does once the caller has closed its copy, as a caller that restarted has.
func TestAFileStderrIsQEMUsOwn(t *testing.T) {
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = r.Close() }()
	p, err := startFake(t, ctx(t), "obeys", Spec{}, StartOptions{Stderr: w})
	_ = w.Close()
	if err != nil {
		t.Fatal(err)
	}
	if err := p.Quit(ctx(t)); err != nil {
		t.Fatal(err)
	}
	e := p.Wait()
	if e.State.ExitCode() != 0 {
		t.Errorf("a quit QEMU ended %s", e)
	}
	said, err := io.ReadAll(r)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(said), "terminating on signal from QMP") {
		t.Errorf("the caller's file got %q, want what QEMU wrote once the caller had closed its copy", said)
	}
	if e.Stderr != "" {
		t.Errorf("Exit kept %q of a stderr that went to the caller's file", e.Stderr)
	}
}

// The caller's descriptors come first, from 3, and Start's are numbered after them.
func TestStartsDescriptorsComeAfterTheCallers(t *testing.T) {
	tap, err := os.Open(os.DevNull)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tap.Close() }()
	p, err := startFake(t, ctx(t), "obeys", Spec{}, StartOptions{Files: []*os.File{tap, tap}})
	if err != nil {
		t.Fatalf("a machine handed two descriptors: %v", err)
	}
	p.Kill()
}

func TestClosingTheMonitorIsNotQEMUsExit(t *testing.T) {
	p, err := startFake(t, ctx(t), "obeys", Spec{}, StartOptions{})
	if err != nil {
		t.Fatal(err)
	}
	_ = p.Close()
	select {
	case <-p.Exited():
		t.Fatal("Exited closed with the monitor")
	case <-time.After(100 * time.Millisecond):
	}
	// With no monitor to ask, Stop kills.
	if e := p.Stop(ctx(t)); signalOf(e) != syscall.SIGKILL || e.End != nil {
		t.Errorf("Stop of a QEMU whose monitor was closed: %s", e)
	}
}

func TestStartLeavesTheCallersSpecAlone(t *testing.T) {
	s := Spec{Monitors: make([]Monitor, 0, 4), FDSets: make([]FDSet, 0, 4)}
	var out bytes.Buffer
	p, err := startFake(t, ctx(t), "obeys", s, StartOptions{Console: &out})
	if err != nil {
		t.Fatal(err)
	}
	p.Kill()
	if got := s.Monitors[:1]; got[0] != (Monitor{}) {
		t.Errorf("Start wrote its monitor into the caller's array: %+v", got)
	}
	if got := s.FDSets[:1]; got[0].ID != 0 {
		t.Errorf("Start wrote its descriptor set into the caller's array: %+v", got)
	}
}

func TestHandoverOpensWhatTheSpecNeedsAndWasNotHanded(t *testing.T) {
	var opened []string
	open := func(path string) (*os.File, error) {
		opened = append(opened, path)
		return os.Open(os.DevNull)
	}
	h := &handover{first: 4}
	s := Spec{Accel: "kvm", VsockCID: 7, NICs: []NIC{{TapFD: 3}, {TapFD: 3, VhostFD: 9}, {TapFD: 3}},
		FDSets: []FDSet{{ID: 4}}}
	if err := h.devices(&s, open); err != nil {
		t.Fatal(err)
	}
	defer h.close()
	if got, want := strings.Join(opened, " "), "/dev/kvm /dev/vhost-vsock /dev/vhost-net /dev/vhost-net"; got != want {
		t.Errorf("opened %s, want %s", got, want)
	}
	if s.KVMFDSet != 5 || len(s.FDSets) != 2 || s.FDSets[1].FDs[0] != (FD{Num: 4, Opaque: "/dev/kvm"}) {
		t.Errorf("/dev/kvm is set %d of %+v, want set 5 holding descriptor 4", s.KVMFDSet, s.FDSets)
	}
	if s.VsockFD != 5 || s.NICs[0].VhostFD != 6 || s.NICs[1].VhostFD != 9 || s.NICs[2].VhostFD != 7 {
		t.Errorf("vsock at %d, NICs' vhost at %+v", s.VsockFD, s.NICs)
	}

	// What the caller handed, and TCG's, are opened by nobody.
	opened = nil
	h2 := &handover{first: 3}
	s = Spec{Accel: "tcg", VsockCID: 7, VsockFD: 8}
	if err := h2.devices(&s, open); err != nil || len(opened) != 0 {
		t.Errorf("opened %v (%v) for a machine handed everything", opened, err)
	}
	s = Spec{KVMFDSet: 1}
	if err := h2.devices(&s, open); err != nil || len(opened) != 0 {
		t.Errorf("opened %v (%v) for a machine handed /dev/kvm", opened, err)
	}

	// The caller's NICs are its own: the descriptors go to Start's copy.
	nics := []NIC{{TapFD: 3}}
	s = Spec{Accel: "tcg", NICs: nics}
	if err := h2.devices(&s, open); err != nil || nics[0].VhostFD != 0 || s.NICs[0].VhostFD == 0 {
		t.Errorf("the caller's NIC has vhost %d and Start's %d (%v)", nics[0].VhostFD, s.NICs[0].VhostFD, err)
	}
	h2.close()

	// A restore is handed /dev/userfaultfd by its fast load alone (Resume), never at its start.
	opened = nil
	s = Spec{Accel: "tcg", Restore: true}
	if err := h2.devices(&s, open); err != nil || len(opened) != 0 || len(s.FDSets) != 0 {
		t.Errorf("a restore's start opened %v into %+v (%v), want nothing", opened, s.FDSets, err)
	}

	refused := errors.New("no")
	if err := h2.devices(&Spec{VsockCID: 3, Accel: "tcg"}, func(string) (*os.File, error) { return nil, refused }); !errors.Is(err, refused) {
		t.Errorf("a device that would not open: %v", err)
	}
}

func TestAFileConsoleIsOpenedForQEMU(t *testing.T) {
	path := filepath.Join(t.TempDir(), "console.log")
	if err := os.WriteFile(path, []byte("before\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	h := &handover{first: 3}
	s := Spec{Console: "file:" + path}
	r, err := h.console(&s, nil)
	if err != nil || r != nil {
		t.Fatalf("console: %v, %v", r, err)
	}
	if s.Console != "" || s.ConsoleFDSet != 1 || s.FDSets[0].FDs[0].Opaque != path {
		t.Errorf("the console is %q, set %d of %+v", s.Console, s.ConsoleFDSet, s.FDSets)
	}
	_, _ = h.files[0].WriteString("after\n")
	h.close()
	if b, _ := os.ReadFile(path); string(b) != "before\nafter\n" {
		t.Errorf("the console file holds %q: it is appended to", b)
	}
	s = Spec{Console: "mon:stdio"}
	if r, err := h.console(&s, nil); r != nil || err != nil || s.Console != "mon:stdio" || len(h.files) != 0 {
		t.Errorf("a stdio console was handed over: %q, %v", s.Console, err)
	}
	s = Spec{Console: "file:" + filepath.Join(path, "x")}
	if _, err := h.console(&s, nil); err == nil {
		t.Error("a console that cannot be opened")
	}
}

func TestTheStderrTailIsItsEnd(t *testing.T) {
	var all bytes.Buffer
	tl := &tail{w: &all}
	_, _ = tl.Write(bytes.Repeat([]byte("a"), tailSize))
	_, _ = tl.Write([]byte("the end"))
	if got := tl.String(); len(got) != tailSize || !strings.HasSuffix(got, "aathe end") {
		t.Errorf("the tail is %d bytes ending %q", len(got), got[len(got)-10:])
	}
	if all.Len() != tailSize+7 {
		t.Errorf("the caller got %d bytes", all.Len())
	}
	if n, err := (&tail{}).Write([]byte("x")); n != 1 || err != nil {
		t.Errorf("a tail with nowhere to pass it on: %d, %v", n, err)
	}
	f := &failing{}
	broken := &tail{w: f}
	for range 2 {
		if n, err := broken.Write([]byte("x")); n != 1 || err != nil {
			t.Errorf("a failing writer stopped the tail: %d, %v", n, err)
		}
	}
	if broken.String() != "xx" || f.n != 1 {
		t.Errorf("the tail is %q and the failing writer was written %d times, want once", broken.String(), f.n)
	}
}

// failing is a writer that fails, counting how often it was asked.
type failing struct{ n int }

func (f *failing) Write([]byte) (int, error) { f.n++; return 0, errors.New("full") }

// A console says a panic in the line the kernel's panic() starts, "Kernel panic - ", and closes
// it with "---[ end Kernel panic - ...]---". Read as lines or watched as Start's console, it says
// the same.
func TestAConsoleSaysTheLastPanicsLine(t *testing.T) {
	for _, tc := range []struct {
		name    string
		console []string
		want    string
	}{
		{"a panic and its end", []string{
			"[    0.870000] sysrq: Trigger a crash",
			"[    0.877595] Kernel panic - not syncing: sysrq triggered crash",
			"[    0.884000] ---[ end Kernel panic - not syncing: sysrq triggered crash ]---",
			"[    0.884249] Rebooting in 1 seconds..",
		}, "Kernel panic - not syncing: sysrq triggered crash"},
		{"only the end", []string{"[    0.884000] ---[ end Kernel panic - not syncing: X ]---"}, "Kernel panic - not syncing: X"},
		{"an older boot's panic before", []string{
			"[    1.000000] Kernel panic - not syncing: an older panic",
			"Kernel panic - not syncing: Attempted to kill init!",
		}, "Kernel panic - not syncing: Attempted to kill init!"},
		{"the mark without panic()'s dash", []string{"Kernel panic"}, ""},
		{"a reboot", []string{"[  10.0] reboot: Restarting system"}, ""},
		{"nothing", nil, ""},
	} {
		got, ok := PanicLine(tc.console)
		if got != tc.want || ok != (tc.want != "") {
			t.Errorf("%s: PanicLine = %q, %v; want %q", tc.name, got, ok, tc.want)
		}
		var out bytes.Buffer
		c := &panicWatch{w: &out}
		for _, line := range tc.console {
			_, _ = c.Write([]byte(line + "\n"))
		}
		if got := c.panicked(); got != tc.want {
			t.Errorf("%s: the watched console says %q, want %q", tc.name, got, tc.want)
		}
	}
}

func TestThePanicWatchReadsTheConsoleInPieces(t *testing.T) {
	var out bytes.Buffer
	c := &panicWatch{w: &out}
	for _, s := range []string{"boot\n" + strings.Repeat("x", 600) + "Kernel panic - hidden past the cut\n", "[1] Kernel panic - one", "\n[2] boot\n"} {
		if n, err := c.Write([]byte(s)); n != len(s) || err != nil {
			t.Errorf("Write(%d bytes) = %d, %v", len(s), n, err)
		}
	}
	if got := c.panicked(); got != "Kernel panic - one" {
		t.Errorf("the panic is %q", got)
	}
	if !strings.HasSuffix(out.String(), "boot\n") {
		t.Error("the console was not passed on whole")
	}
	// A line is kept to 512 bytes, which the mark has to end within, from the line's start.
	for _, tc := range []struct {
		pad  int
		want string
	}{{497, "Kernel panic -"}, {498, ""}} {
		c := &panicWatch{w: &out}
		_, _ = c.Write([]byte("a\n" + strings.Repeat("x", tc.pad) + "Kernel panic - \n"))
		if got := c.panicked(); got != tc.want {
			t.Errorf("a mark after %d bytes: %q, want %q", tc.pad, got, tc.want)
		}
	}
	// The console arrives in pieces: a line ends at a newline written alone, and is cut at 512
	// bytes across the writes that make it.
	for _, tc := range []struct {
		writes []string
		want   string
	}{
		{[]string{"[1] Kernel panic - one", "\n", "x\n"}, "Kernel panic - one"},
		{[]string{"a\n" + strings.Repeat("x", 300), strings.Repeat("x", 198) + "Kernel panic - \n"}, ""},
	} {
		c := &panicWatch{w: &out}
		for _, w := range tc.writes {
			_, _ = c.Write([]byte(w))
		}
		if got := c.panicked(); got != tc.want {
			t.Errorf("%q: %q, want %q", tc.writes, got, tc.want)
		}
	}
	f := &failing{}
	broken := &panicWatch{w: f}
	_, _ = broken.Write([]byte("boot\n"))
	if n, _ := broken.Write([]byte("Kernel panic - x\n")); n != 17 || broken.panicked() != "Kernel panic - x" || f.n != 1 {
		t.Errorf("a failing console stopped the watch: %d %q, or was written %d times, want once", n, broken.panicked(), f.n)
	}
}

// tpmSpec is a Spec with a TPM whose swtpm is this test binary, faking it in mode.
func tpmSpec(t *testing.T, mode string) (Spec, StartOptions, string) {
	t.Helper()
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(t.TempDir(), "tpm")
	return Spec{TPM: TPM{SWTPM: self, State: dir, Kernel: [32]byte{1}}}, StartOptions{TPMCmd: func(c *exec.Cmd) {
		c.Env = append(os.Environ(), fakeMode+"="+mode, "GORACE=atexit_sleep_ms=0")
	}}, dir
}

// A machine with a TPM runs swtpm on the caller's state directory, made for it, and on a control
// channel whose other end is QEMU's; swtpm has ended by the time Exited is closed, so the next
// machine of the workspace can take the directory, and what swtpm said on its way out is in Exit
// when it failed.
func TestStartRunsTheTPMBesideQEMUAndEndsItWithQEMU(t *testing.T) {
	for _, tc := range []struct {
		mode, said string
	}{{"swtpm", ""}, {"swtpm-fails", "swtpm exit status 1: swtpm: Could not open lockfile"}} {
		t.Run(tc.mode, func(t *testing.T) {
			s, o, dir := tpmSpec(t, tc.mode)
			p, err := startFake(t, ctx(t), "obeys", s, o)
			if err != nil {
				t.Fatal(err)
			}
			e := p.Stop(ctx(t))
			select {
			case <-p.Exited():
			default:
				t.Fatal("Stop returned before Exited closed")
			}
			if b, err := os.ReadFile(filepath.Join(dir, "said")); err != nil || string(b) != "TPM2_Startup\nTPM2_Shutdown(CLEAR)\nCMD_SHUTDOWN\n" {
				t.Errorf("swtpm read %q from its channel (%v), and QEMU wrote TPM2_Startup, the guest's TPM2_Shutdown and CMD_SHUTDOWN", b, err)
			}
			if got := e.Stderr; (tc.said == "") != !strings.Contains(got, "swtpm") || !strings.Contains(got, tc.said) {
				t.Errorf("Exit.Stderr is %q, want it to say %q", got, tc.said)
			}
		})
	}
}

// A guest deaf to its button, which Stop quits, leaves its TPM to boot next on a reset, as a guest
// that shut it down does, and not on the TPM restart swtpm's own TPM2_Shutdown(STATE) would make:
// shirudo's init refuses one (shirudo-dev/shirudo#525, #982).
func TestAGuestQuitBeforeItsTPMShutDownBootsNextOnAReset(t *testing.T) {
	t.Setenv("FAKE_STATUS", "running")
	s, o, dir := tpmSpec(t, "swtpm")
	p, err := startFake(t, ctx(t), "ignores-button", s, o)
	if err != nil {
		t.Fatal(err)
	}
	if e := p.Stop(ctx(t)); e.End == nil || e.End.Reason != HostQuit {
		t.Fatalf("Stop ended the machine with %s, want quit", e)
	}
	b, err := os.ReadFile(filepath.Join(dir, "said"))
	if err != nil {
		t.Fatal(err)
	}
	if want := "TPM2_Startup\nCMD_SHUTDOWN\n"; string(b) != want {
		t.Errorf("swtpm's TPM was told:\n%swant:\n%s(a TPM2_Shutdown(STATE) of swtpm's own leaves a state the next boot restarts from)", b, want)
	}
}

// A QEMU that never starts takes its swtpm with it: Start's failure leaves no emulator holding the
// workspace's TPM.
func TestAStartThatFailsEndsTheTPM(t *testing.T) {
	s, o, dir := tpmSpec(t, "swtpm")
	if _, err := startFake(t, ctx(t), "refuses", s, o); err == nil {
		t.Fatal("a QEMU that refused its command line started")
	}
	if _, err := os.Stat(filepath.Join(dir, "said")); err != nil {
		t.Errorf("swtpm had not ended when Start returned: %v", err)
	}
}

// A swtpm that is not there fails Start before QEMU runs, naming it.
func TestAMissingSWTPMFailsTheStart(t *testing.T) {
	s, o, _ := tpmSpec(t, "swtpm")
	s.TPM.SWTPM = filepath.Join(t.TempDir(), "swtpm")
	if _, err := startFake(t, ctx(t), "obeys", s, o); err == nil || !strings.Contains(err.Error(), s.TPM.SWTPM) {
		t.Fatalf("Start with no swtpm = %v, want an error naming it", err)
	}
}

// A state directory that cannot be made fails Start before QEMU runs, saying so.
func TestATPMStateThatCannotBeMadeFailsTheStart(t *testing.T) {
	s, o, _ := tpmSpec(t, "swtpm")
	file := filepath.Join(t.TempDir(), "file")
	if err := os.WriteFile(file, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	s.TPM.State = filepath.Join(file, "tpm")
	if _, err := startFake(t, ctx(t), "obeys", s, o); err == nil || !strings.Contains(err.Error(), "making the TPM's state directory") {
		t.Fatalf("Start on a state under a file = %v, want it to say the directory could not be made", err)
	}
}

// A QEMU that cannot be executed leaves no swtpm behind holding the workspace's TPM.
func TestAQEMUThatCannotRunEndsTheTPM(t *testing.T) {
	s, o, dir := tpmSpec(t, "swtpm")
	s.Kernel = bzImageStub(t)
	s.QEMU, s.Firmware, s.Accel = filepath.Join(t.TempDir(), "qemu"), t.TempDir(), "tcg"
	s.BootCPUs, s.Memory.BaseMB = 1, 128
	if _, err := Start(ctx(t), s, o); err == nil || !strings.Contains(err.Error(), s.QEMU) {
		t.Fatalf("Start with no QEMU = %v, want an error naming it", err)
	}
	if b, err := os.ReadFile(filepath.Join(dir, "said")); err != nil || len(b) != 0 {
		t.Errorf("swtpm had not ended when Start returned, or was written to: %q, %v", b, err)
	}
}

// passtSpec is a Spec with a NIC on passt whose passt is this test binary, faking it in mode, and
// the directory it says what it read in.
func passtSpec(t *testing.T, mode string) (Spec, string) {
	t.Helper()
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	t.Setenv(fakeMode, mode)
	t.Setenv(fakePasstOut, dir)
	t.Setenv("GORACE", "atexit_sleep_ms=0")
	return Spec{NICs: []NIC{{Passt: self, MAC: "52:54:00:12:34:56"}}}, dir
}

// A NIC on passt runs passt with the machine's fixed addresses on a socket whose other end is
// QEMU's netdev; passt has ended by the time Exited is closed, and what it said on its way out is
// in Exit when it failed. No /dev/vhost-net is opened for it.
func TestStartRunsPasstBesideQEMUAndEndsItWithQEMU(t *testing.T) {
	for _, tc := range []struct {
		mode, said string
	}{{"passt", ""}, {"passt-fails", "passt exit status 1: passt: Couldn't open user namespace"}} {
		t.Run(tc.mode, func(t *testing.T) {
			s, dir := passtSpec(t, tc.mode)
			p, err := startFake(t, ctx(t), "obeys", s, StartOptions{})
			if err != nil {
				t.Fatal(err)
			}
			for _, a := range p.cmd.Args {
				if strings.Contains(a, "vhost") {
					t.Errorf("QEMU was handed %q for a NIC on passt", a)
				}
			}
			e := p.Stop(ctx(t))
			select {
			case <-p.Exited():
			default:
				t.Fatal("Stop returned before Exited closed")
			}
			if b, err := os.ReadFile(filepath.Join(dir, "said")); err != nil || string(b) != "a frame\n" {
				t.Errorf("passt read %q from its socket (%v), and QEMU wrote a frame", b, err)
			}
			if got := e.Stderr; (tc.said == "") != !strings.Contains(got, "passt") || !strings.Contains(got, tc.said) {
				t.Errorf("Exit.Stderr is %q, want it to say %q", got, tc.said)
			}
		})
	}
}

// A passt that is not there fails Start before QEMU runs, naming it.
func TestAMissingPasstFailsTheStart(t *testing.T) {
	s, _ := passtSpec(t, "passt")
	s.NICs[0].Passt = filepath.Join(t.TempDir(), "passt")
	if _, err := startFake(t, ctx(t), "obeys", s, StartOptions{}); err == nil || !strings.Contains(err.Error(), s.NICs[0].Passt) {
		t.Fatalf("Start with no passt = %v, want an error naming it", err)
	}
}

// Start binds a monitor's socket before anything else reads the Spec, so too long a path is
// refused there, by name, and not as bind's "invalid argument".
func TestStartRefusesASocketPathSunPathCannotHold(t *testing.T) {
	long := "/" + strings.Repeat("a", 107)
	_, err := startFake(t, t.Context(), "", Spec{Monitors: []Monitor{{Socket: long}}}, StartOptions{})
	if err == nil || !strings.Contains(err.Error(), long) || strings.Contains(err.Error(), "invalid argument") {
		t.Fatalf("Start with a 108-byte socket path: %v", err)
	}
}
