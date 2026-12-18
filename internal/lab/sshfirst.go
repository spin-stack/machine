// SPDX-License-Identifier: Apache-2.0

package lab

import (
	"context"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	xssh "golang.org/x/crypto/ssh"
)

// sshFirst is the goal's first number: when a workspace can first be logged into, from the host,
// over SSH through vsock, from the moment before QEMU is exec'd - the thing a workspace waits for,
// where the serial console's prompt is something nothing a workspace does waits for.
//
// The machine gets a vsock device, and the image's systemd-ssh-generator binds sshd to AF_VSOCK
// port 22 when it finds one. The host tries to connect every 2 ms; the first connection accepted
// is sshd_accepts, and `true` run as spin over SSH on that same connection is first_login. What
// first_login holds beyond sshd_accepts is the first login's own chain: sshd's host keys, the key
// exchange, PAM, logind, the user's manager. The console's prompt is timed in the same boot, the
// getty an echo.
type sshFirst struct{}

func (sshFirst) Name() string { return "ssh-first" }
func (sshFirst) About() string {
	return "ms from the moment before QEMU is exec'd to sshd accepting on vsock, and to `true` run over SSH, as spin or, on spin's login, root"
}

// Options are spin's shape: the goal is measured on what spin boots (spin.go).
func (sshFirst) Options() []Option {
	return append(onSpinsMachine(),
		Option{"mode", "cold", "lab/t6-proto: cold, a launch with the handoff beside it; pool, the guest booted to vminitd's handoff wait and claimed after hold ms; pool-hot, pool with the root attached at the claim; snap, a checkpoint saved at the handoff wait, resumed at the claim into a QEMU held for it"},
		Option{"hold", "1500", "lab/t6-proto: ms a pool or snap machine is held before its claim"},
		Option{"settled", "false",
			"true: after the second login, the jobs left and each unit's CPU and span are logged, the boot's end is waited for (boot_done), the guest checked (guest_*), and the phased login (login_*) taken after; false: the phased login follows the second login"})
}
func (sshFirst) Rows(Options) []string { return []string{"boot"} }
func (sshFirst) Phases() int           { return 1 }

func (sshFirst) Needs(o Options) []Need { return bootsNeeds(o, Need{"boot", "console"}) }

// Metrics end with a third login's phases (clientPhases), where a login's time goes.
func (sshFirst) Metrics() []Metric {
	return append([]Metric{
		{"claim_login", "ms", "lab/t6-proto: first_login from the claim, the moment a workspace asks: from before QEMU's exec on cold"},
		{"claim_restore", "ms", "lab/t6-proto: on snap, the claim to the restore's return"},
		{"sshd_accepts", "ms", "the first vsock connection accepted"},
		{"first_login", "ms", "`true` run as spin over SSH, mlkem768x25519"},
		{"accept_to_login", "ms", "first_login less sshd_accepts: the first login's own chain"},
		{"second_login", "ms", "a second login right after the first, from its connect: on spin's machine it shares the vCPU with the boot's work after the first login, sysinit's and udev's among it"},
		{"console_prompt", "ms", "the serial console's prompt, the getty an echo"},
		{"curve25519_in", "count", "1 when a client offering only curve25519 got in, which the image refuses"},
		{"qemu_rss", "MiB", "QEMU's resident memory after the second login: a diagnostic, not a target"},
		{"qemu_rss_anon", "MiB", "of qemu_rss, anonymous memory: each machine's own"},
		{"qemu_rss_file", "MiB", "of qemu_rss, mapped files: shared between the machines that map them"},
		{"qemu_rss_shmem", "MiB", "of qemu_rss, shared memory, such as guest RAM in a memfd"},
		{"boot_done", "ms", "with settled=true, systemd saying the boot ended, from the moment before QEMU is exec'd"},
		{"guest_busy", "%", "with settled=true, the guest's CPU busy over a second it is left alone, after the boot ended"},
		{"guest_loop", "ms", "with settled=true, 100000 turns of a shell loop in the guest: its CPU"},
		{"guest_exec", "ms", "with settled=true, 200 execs of /bin/true in the guest: what an exec costs"},
	}, clientPhases...)
}

// unitTimes are the services and scopes that took 2 ms of CPU or more, by when they started, on the
// guest's monotonic clock in ms: start, end (0 while running), CPU, name. Where a login's session
// scope falls among them says what shared the vCPU with it.
const unitTimes = `systemctl show -p Id -p CPUUsageNSec -p InactiveExitTimestampMonotonic -p InactiveEnterTimestampMonotonic '*.service' '*.scope' |
awk -F= '$1=="Id"{id=$2} $1=="CPUUsageNSec"{c=$2} $1=="InactiveExitTimestampMonotonic"{s=$2} $1=="InactiveEnterTimestampMonotonic"{e=$2}
/^$/{if (c+0>=2000000) printf "%8.1f %8.1f %7.1f %s\n", s/1000, e/1000, c/1e6, id; id=c=s=e=""}
END{if (c+0>=2000000) printf "%8.1f %8.1f %7.1f %s\n", s/1000, e/1000, c/1e6, id}' | sort -n
`

// guestCheck is what tells a guest whose every step is slow apart, settled: something else on its
// vCPU (guest_busy), a slower vCPU (guest_loop), or a cost on each exec (guest_exec).
const guestCheck = `cpu() { read -r _ u n s i w q sq st _ < /proc/stat; echo $((u+n+s+q+sq+st)) $((u+n+s+i+w+q+sq+st)); }
set -- $(cpu); sleep 1; b1=$1; t1=$2; set -- $(cpu)
echo guest_busy $(( ($1-b1)*100/($2-t1) ))
t=$(date +%s%N); i=0; while [ $i -lt 100000 ]; do i=$((i+1)); done
echo guest_loop $(( ($(date +%s%N)-t)/1000000 ))
t=$(date +%s%N); i=0; while [ $i -lt 200 ]; do /bin/true; i=$((i+1)); done
echo guest_exec $(( ($(date +%s%N)-t)/1000000 ))
`

// mutate-lane: TestEveryProbeMeasuresATree
func (sshFirst) Measure(ctx context.Context, m *Measurement) error {
	ws, err := m.Workspace("overlay.qcow2")
	if err != nil {
		return err
	}
	cid := NewCID()
	console, w := io.Pipe()
	qmp := filepath.Join(m.Socks, "m.qmp")
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	// t0 before the exec, so QEMU's start and the firmware are inside what is measured.
	t0 := time.Now()
	var mc *Machine
	var handedOff func() error
	launched := t0
	switch mode := m.Options["mode"]; mode {
	case "cold", "":
		mc, handedOff, err = m.Boot(ctx, w, ws, cid, qmp, "--console", "file:/dev/stdout")
	case "pool", "pool-hot":
		mc, err = m.launchSpin(w, ws, cid, qmp, false, "--console", "file:/dev/stdout")
		if err == nil {
			time.Sleep(time.Duration(m.Options.Int("hold")) * time.Millisecond)
			if err = mc.Exited(); err == nil {
				t0 = time.Now()
				if mode == "pool-hot" {
					if aerr := m.SpinMachine("attach", "--qmp", qmp, "--release", m.Tree.Dir, "--disk", ws.Overlay, "--disk-serial", m.spin.Root); aerr != nil {
						err = Miss("attaching the root at the claim: %v", aerr)
					}
				}
				if err == nil {
					handedOff = m.handoff(ctx, cid)
				}
			}
		}
	case "snap":
		mc, handedOff, err = m.snap(ctx, w, ws, cid, qmp, &t0)
	default:
		err = fmt.Errorf("mode %q is none of cold, pool, pool-hot, snap", mode)
	}
	if err != nil {
		_ = console.Close()
		if mc != nil {
			mc.Stop()
		}
		_ = w.Close()
		return err
	}
	_ = launched
	plugged := m.Plug(qmp)
	defer func() { _ = console.Close(); mc.Stop(); _ = w.Close() }()

	var mu sync.Mutex
	var prompt time.Duration
	go func() {
		run, _ := Watch(console, t0, time.Now, Usable)
		mu.Lock()
		prompt = run.At[Usable]
		mu.Unlock()
		_, _ = io.Copy(io.Discard, console)
	}()

	deadline := t0.Add(60 * time.Second)
	accepts, err := m.firstLogin(mc, cid, t0, deadline, "true")
	if err != nil {
		return err
	}
	login := time.Since(t0)
	if err := plugged(); err != nil {
		return err
	}
	if err := handedOff(); err != nil {
		return err
	}
	m.RecordMs("claim_login", login)
	m.RecordMs("sshd_accepts", accepts)
	m.RecordMs("first_login", login)
	m.RecordMs("accept_to_login", login-accepts)
	if d, err := m.Key.Login(cid, xssh.KeyExchangeMLKEM768X25519); err == nil {
		m.RecordMs("second_login", d)
	}
	if settled, _ := strconv.ParseBool(m.Options["settled"]); settled {
		// degraded is an answer too: the boot ended with a unit failed, which a stand-in may be.
		if _, out, err := m.Key.Run(cid, xssh.KeyExchangeMLKEM768X25519, "systemctl list-jobs --no-legend --no-pager; systemctl is-system-running --wait || true; "+unitTimes); err == nil {
			m.RecordMs("boot_done", time.Since(t0))
			m.Logf("the jobs left after the second login, and how the boot ended:\n%s", strings.TrimSpace(out))
		}
		if _, out, err := m.Key.Run(cid, xssh.KeyExchangeMLKEM768X25519, guestCheck); err == nil {
			for line := range strings.Lines(out) {
				if f := strings.Fields(line); len(f) == 2 && slices.Contains([]string{"guest_busy", "guest_loop", "guest_exec"}, f[0]) {
					if v, err := strconv.ParseFloat(f[1], 64); err == nil {
						m.Record(f[0], v)
					}
				}
			}
		}
	}
	if phases, err := m.Key.LoginPhases(cid, xssh.KeyExchangeMLKEM768X25519); err == nil {
		for _, p := range clientPhases {
			m.RecordMs(p.Name, phases[p.Name])
		}
	}
	// spin-machine boot execs QEMU in its own process, so the machine's pid is QEMU's.
	if b, err := os.ReadFile(fmt.Sprintf("/proc/%d/status", mc.PID())); err == nil {
		for metric, field := range map[string]string{"qemu_rss": "VmRSS", "qemu_rss_anon": "RssAnon",
			"qemu_rss_file": "RssFile", "qemu_rss_shmem": "RssShmem"} {
			if mib, ok := statusMiB(string(b), field); ok {
				m.Record(metric, mib)
			}
		}
	}
	// Whether sshd turns away a client with no ML-KEM, as the image's drop-in has it do. A release
	// from before it lets one in, so this is counted rather than failed.
	_, err = m.Key.Login(cid, xssh.KeyExchangeCurve25519)
	m.Record("curve25519_in", map[bool]float64{true: 1, false: 0}[err == nil])
	// The prompt is usually there by now; it is waited for so the column is not empty.
	for time.Now().Before(deadline) {
		mu.Lock()
		p := prompt
		mu.Unlock()
		if p != 0 {
			m.RecordMs("console_prompt", p)
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	m.Logf("sshd accepts %v, first login %v", accepts.Round(time.Millisecond), login.Round(time.Millisecond))
	return nil
}

// snap is mode=snap's machine (lab/t6-proto): spin's machine booted with no handoff, held at
// vminitd's handoff wait for hold ms, saved there - the identity-free checkpoint every start would
// resume - and ended; then a QEMU started held for a checkpoint, as spin's pool holds one, and
// once it answers, the claim: *t0 is set, the checkpoint restored with the root and extensions,
// and the guest handed off.
func (m *Measurement) snap(ctx context.Context, w io.Writer, ws Workspace, cid uint32, qmp string, t0 *time.Time) (*Machine, func() error, error) {
	prep, err := m.launchSpin(io.Discard, ws, cid, qmp, false)
	if err != nil {
		return nil, nil, err
	}
	time.Sleep(time.Duration(m.Options.Int("hold")) * time.Millisecond)
	state := filepath.Join(m.Dir, "snap.state")
	if err := m.SpinMachine("save", "--qmp", qmp, "--to", state); err != nil {
		prep.Stop()
		return nil, nil, Miss("saving at the handoff wait: %v", err)
	}
	select {
	case <-prep.done:
	case <-time.After(30 * time.Second):
		prep.Stop()
		return nil, nil, Miss("QEMU was still running 30s after its state was saved")
	}
	_ = os.Remove(qmp)
	mc, err := m.launchSpin(w, ws, cid, qmp, true, "--console", "file:/dev/stdout")
	if err != nil {
		return nil, nil, err
	}
	if err := waitSocket(qmp, time.Now().Add(30*time.Second)); err != nil {
		return mc, nil, err
	}
	time.Sleep(200 * time.Millisecond) // held, as a pool's machine is before its claim
	*t0 = time.Now()
	args := append([]string{"restore", "--release", m.Tree.Dir, "--qmp", qmp, "--from", state,
		"--disk", ws.Overlay, "--disk-serial", m.spin.Root}, m.extensionArgs()...)
	if err := m.SpinMachine(args...); err != nil {
		return mc, nil, Miss("restoring at the claim: %v", err)
	}
	m.RecordMs("claim_restore", time.Since(*t0))
	return mc, m.handoff(ctx, cid), nil
}
