// SPDX-License-Identifier: Apache-2.0

package boot_test

import (
	"context"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/spin-stack/machine/internal/lab"
	"github.com/spin-stack/machine/internal/qmpdef"
	"github.com/spin-stack/machine/machine"
	"github.com/spin-stack/machine/qmp"
)

// What the guest of spin's shape sees of each patch the machine carries in QEMU and qboot that
// only a guest can see, one boot for all of them. Each case names its patch: a patch dropped or
// rebased into doing nothing at a bump builds and boots, and fails here instead.
//
//	SPIN_PATCHES_TEST=1   it starts machines (task boot:patches)
func TestTheGuestSeesWhatEachPatchGivesIt(t *testing.T) {
	if os.Getenv("SPIN_PATCHES_TEST") == "" {
		t.Skip("set SPIN_PATCHES_TEST=1: this starts machines")
	}
	g := shell(t, newRecorder(t, 3800000), false)
	g.type_(t, "mount -t sysfs sysfs /sys")
	for _, c := range []struct {
		patch, check string
		// ask is typed on the console. It prints the answer between NAME- and -END, and the
		// shell's echo of the line itself does not match, since it shows the command.
		name, ask string
		want      func(answer string) bool
	}{
		{
			// The controller tells the guest the 16 targets the machine gives disks at (max_target
			// 15), and the guest's SCSI host refuses a scan of a target past them
			// (scsi_scan_host_selected). Without the patch's config it takes 255.
			"qemu/patches/0002 (virtio-scsi max_target)", "a scan of target 15 taken and of 16 refused",
			"SCAN", `h=$(ls -d /sys/class/scsi_host/host*); echo 0 15 0 > $h/scan && printf 15taken; { echo 0 16 0 > $h/scan; } 2>/dev/null || printf 16refused`,
			func(a string) bool { return a == "15taken16refused" },
		},
		{
			// Linux makes the MTRRs' state its own only when the firmware enabled them: stock qboot
			// leaves them off, and /proc/mtrr is then not there to read. With the patch the PCI hole
			// is uncachable in variable ranges.
			"qemu/qboot/mtrr.patch", "/proc/mtrr has an uncachable range",
			"MTRR", `grep -c uncachable /proc/mtrr`,
			func(a string) bool { n, err := strconv.Atoi(a); return err == nil && n > 0 },
		},
		{
			// glibc reads the L2 from leaf 2's descriptors and the kernel from leaf 4. Without the
			// patch's switch leaf 2 describes legacy_intel_cpuid2_cache_info: glibc said
			// 2097152/8 where the kernel said 4194304/16 (lab 45100482399, #586).
			"qemu/patches/0006 (x-legacy-cpuid2-cache)", "glibc's L2 (leaf 2) the kernel's (leaf 4), size/ways",
			"LEAF2", `c=/sys/devices/system/cpu/cpu0/cache/index2; echo $(getconf LEVEL2_CACHE_SIZE)/$(getconf LEVEL2_CACHE_ASSOC) $(($(sed 's/K$//' $c/size)*1024))/$(cat $c/ways_of_associativity)`,
			func(a string) bool {
				glibc, kernel, ok := strings.Cut(a, " ")
				return ok && glibc == kernel && glibc != "0/0"
			},
		},
	} {
		g.type_(t, "echo "+c.name+"-$({ "+c.ask+"; } 2>&1 | tr -d '\\n')-END")
		re := regexp.MustCompile(c.name + `-([^$\r\n]*)-END`)
		g.await(t, re, 30*time.Second)
		answer := re.FindStringSubmatch(g.said())[1]
		if !c.want(answer) {
			t.Errorf("%s: want %s, the guest said %q", c.patch, c.check, answer)
		} else {
			t.Logf("%s: %s (%s)", c.patch, c.check, answer)
		}
	}
}

// A guest restored from a checkpoint keeps its TSC: qemu/patches/0005, #452 and #472. Without it,
// KVM takes the checkpoint's TSC for an attempt to keep the vCPUs in sync with the TSC the new
// machine's vCPU has counted since its creation, whenever the two are within a second, and the
// guest's TSC goes back. Its clock then stands still until the new count catches up, and so does
// every timer it armed before the save: a guest saved with a timer due was asleep for ~450 ms
// after its restore, and nothing failed.
//
// The guest runs a shell loop that prints its uptime every 10 ms, so a timer is always due. The
// checkpoint's machine is started ahead and let go when its vCPU is younger than the checkpoint's
// TSC by restoredLag, inside KVM's second, wherever the host's own timing put the save. Then no
// two of the restored guest's lines may be further apart than restoredGap.
//
//	SPIN_PATCHES_TEST=1   it starts machines (task boot:patches)
func TestARestoredGuestKeepsItsClock(t *testing.T) {
	if os.Getenv("SPIN_PATCHES_TEST") == "" {
		t.Skip("set SPIN_PATCHES_TEST=1: this starts machines")
	}
	// restoredLag is what KVM would take the restored guest's TSC back by: well inside its
	// second, and long enough that the stall reads far past restoredGap.
	const restoredLag = 650 * time.Millisecond
	// restoredGap is the most two of the restored guest's lines may be apart. The loop prints
	// every ~10 ms, and a nested host's vCPU misses a few of them.
	const restoredGap = 200 * time.Millisecond

	r := newRecorder(t, 3900000)
	dir := t.TempDir()
	overlay := r.overlay(t, dir)
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()

	s, mac := r.next(t, "/bin/sh")
	started := time.Now()
	src := startGuest(t, s, mac, nil)
	src.boot(t, overlay, r.base())
	src.type_(t, `mount -t proc proc /proc; i=0; while :; do i=$((i+1)); read u x < /proc/uptime; echo "TICK $i $u"; sleep 0.01; done`)
	src.await(t, tickLine, 60*time.Second)
	// A TSC well past what the machine resumed into will have counted when it is let go.
	time.Sleep(time.Until(started.Add(1500 * time.Millisecond)))

	state, err := os.Create(filepath.Join(dir, "state"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = state.Close() }()
	saving := &timeline{}
	saved, _, err := src.Checkpoint(ctx, state, machine.SaveOptions{Phases: saving.tell}, func(context.Context) error { return nil })
	if err != nil {
		t.Fatalf("checkpointing: %v\n%s", err, src.said())
	}
	src.Kill()
	stopped := saving.at(t, "GuestStopped")
	// The guest's TSC at the save, near enough: it counts from the vCPU's creation, a few ms
	// after QEMU's start, and goes on counting while the machine is held.
	tsc := stopped.Sub(started)

	s = r.spec(t, "/bin/sh")
	s.Restore = true
	here, err := machine.ReadTarget(ctx, s, machine.StartOptions{})
	if err != nil {
		t.Fatal(err)
	}
	mac = s.NICs[0].MAC
	s.NICs = nil
	made := time.Now()
	dst := startGuest(t, s, mac, nil)
	time.Sleep(time.Until(made.Add(tsc - restoredLag)))
	lag := tsc - time.Since(made)
	if lag < 300*time.Millisecond || lag > 900*time.Millisecond {
		t.Fatalf("the checkpoint's TSC is %v ahead of the vCPU it resumes into, outside the 300-900 ms this check reads a stall in (TSC %v)", lag, tsc)
	}
	loading := &timeline{}
	if err := dst.Resume(ctx, state, saved, here, machine.LoadOptions{Phases: loading.tell}, rootDisk(t, overlay, r.base())); err != nil {
		t.Fatalf("resuming: %v\n%s", err, dst.said())
	}
	running := loading.at(t, "GuestRunning")
	for tickCount(dst.screen) == 0 && time.Since(running) < 5*time.Second {
		time.Sleep(time.Millisecond)
	}
	first := time.Since(running)
	time.Sleep(time.Until(running.Add(1500 * time.Millisecond)))
	longest := max(first, largestTickGap(dst.screen, running, running.Add(1500*time.Millisecond)))
	t.Logf("TSC at the save %v, %v ahead of the vCPU it resumed into; the restored guest's first line %v after it ran, and the longest it went without one %v",
		tsc, lag, first.Round(time.Millisecond), longest)
	if longest > restoredGap {
		t.Errorf("the restored guest went %v without a line, want under %v: its TSC went back and its timers waited (qemu/patches/0005, #452)\n%s",
			longest, restoredGap, tail([]byte(dst.said()), 1000))
	}
}

// queryStats is QEMU's statistics, which KVM keeps for each vCPU and QEMU reads for any client,
// with no root and no debugfs (QEMU's StatsFilter, target vcpu).
var queryStats = qmpdef.Define[statsFilter, []statsResult]("query-stats")

type statsFilter struct {
	Target    string         `json:"target"`
	Providers []statsRequest `json:"providers"`
}

type statsRequest struct {
	Provider string   `json:"provider"`
	Names    []string `json:"names"`
}

// statsResult is one vCPU's. A Value is a counter for every name asked for here; QEMU's
// StatsValue is also a list, for a histogram, which none of them is.
type statsResult struct {
	Stats []struct {
		Name  string `json:"name"`
		Value uint64 `json:"value"`
	} `json:"stats"`
}

// exits is a machine's VM exits, summed over its vCPUs.
type exits struct{ io, mmio uint64 }

// readExits is what KVM counted for every vCPU of the machine whose monitor is at sock.
func readExits(ctx context.Context, sock string) (exits, error) {
	c, err := net.DialUnix("unix", nil, &net.UnixAddr{Name: sock, Net: "unix"})
	if err != nil {
		return exits{}, fmt.Errorf("dialing the monitor at %s: %w", sock, err)
	}
	q, err := qmp.New(ctx, qmp.Unix(c), qmp.Observer{})
	if err != nil {
		return exits{}, fmt.Errorf("talking to %s: %w", sock, err)
	}
	defer func() { _ = q.Close() }()
	res, err := qmp.Do(ctx, q, queryStats, statsFilter{Target: "vcpu",
		Providers: []statsRequest{{Provider: "kvm", Names: []string{"io_exits", "mmio_exits"}}}})
	if err != nil {
		return exits{}, fmt.Errorf("asking QEMU for KVM's vCPU exit counts: %w", err)
	}
	var e exits
	vcpus := 0
	for _, r := range res {
		for _, s := range r.Stats {
			switch s.Name {
			case "io_exits":
				e.io += s.Value
				vcpus++
			case "mmio_exits":
				e.mmio += s.Value
			}
		}
	}
	if vcpus == 0 {
		return exits{}, fmt.Errorf("QEMU reported no vCPU's io_exits (%d results): a machine not under KVM, or a KVM without binary statistics", len(res))
	}
	return e, nil
}

// A cold boot of spin's shape reaches userspace with no more port I/O exits than kernel/patches
// 0004 and 0010 leave it. Both cut port I/O that the guest cannot count and the vmlinux check
// (kernel/Dockerfile) cannot see working: 0004 sends PCI configuration through ECAM, one MMIO
// exit an access instead of type 1's two port exits (0xcf8, then 0xcfc), but only once the kernel
// has set raw_pci_ext_ops from the ACPI MCFG table; 0010 skips early_quirks()' type 1 scan of bus
// 0, but only when the guest sees KVM's CPUID leaf. A kernel bump that set MMCONFIG up after PCI
// enumeration, or a machine that lost MCFG, would leave both compiled in and earning nothing. KVM
// counts the exits for each vCPU, and QEMU's query-stats reads them.
//
// The guest is /bin/sh, given one line on the console, which is in the count: the serial port,
// the PIT, the ACPI PM timer and the i8042 probe make port I/O exits too. On the bench, 20 boots
// of each kernel at spin's shape (2026-11-22, v20261122.02's machine) read io_exits:
//
//	v20261122.02's kernel     955-974, median 958   (mmio_exits 2142)   lab 45017602084
//	without 0010             1075-1097, median 1094  (mmio_exits 2142)   lab 45018204750
//	without 0004             3477-3499, median 3496  (mmio_exits  881)   lab 45018204645
//
// Each kernel's boots spread over ~25 (the release read 974, 974 and 980 in three more, lab
// 45018410483), so 0010's +120 is clear of the noise as well as 0004's +2,520: 1,261 configuration
// accesses moving from MMIO to type 1, two port exits each, which mmio_exits confirms.
// maxPortExits sits about halfway between the release's highest boot and the lowest without 0010.
// Without either patch the check failed, at medians of 3,481 and 1,097 (labs 45018410313,
// 45018410890). A machine change that moves the
// baseline (a device added, a console line more) moves it by tens: read the boots this logs
// against the table above and set the budget again, here, with the new runs.
//
//	SPIN_PATCHES_TEST=1   it starts machines (task boot:patches)
//	REPS=N                boots counted (default 3); their median is held to the budget
func TestPCIConfigurationCostsNoPortExits(t *testing.T) {
	if os.Getenv("SPIN_PATCHES_TEST") == "" {
		t.Skip("set SPIN_PATCHES_TEST=1: this starts machines")
	}
	const maxPortExits = 1025
	// newRecorder skips without /dev/kvm: under TCG there is no KVM to count exits.
	r := newRecorder(t, 4000000)
	boots := envInt(t, "REPS", 3)
	var io []uint64
	for i := range boots {
		s, mac := r.next(t, "/bin/sh")
		sock := filepath.Join(r.dir, fmt.Sprintf("stats%d.sock", i))
		s.Monitors = []machine.Monitor{{Socket: sock}}
		g := startGuest(t, s, mac, nil)
		g.boot(t, r.overlay(t, t.TempDir()), r.base())
		g.type_(t, "echo UP-$((1+1))")
		g.await(t, regexp.MustCompile(`UP-2\b`), 60*time.Second)
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		e, err := readExits(ctx, sock)
		cancel()
		g.Kill()
		if err != nil {
			t.Fatal(err)
		}
		t.Logf("boot %d: io_exits %d, mmio_exits %d", i+1, e.io, e.mmio)
		io = append(io, e.io)
	}
	slices.Sort(io)
	median, _ := lab.Percentile(io, .5)
	t.Logf("io_exits over %d boots: min %d, median %d, max %d", boots, io[0], median, io[len(io)-1])
	if median > maxPortExits {
		t.Errorf("a cold boot to userspace made %d port I/O exits (median of %d), want at most %d: PCI configuration went through type 1 (kernel/patches/0004, about +2,500) or early_quirks() scanned bus 0 (0010, about +120)",
			median, boots, maxPortExits)
	}
}

// KVM is given the memory map of a machine of spin's shape once, built and reset, before QEMU
// answers: qemu/patches/0014. Without it, 8 of the 24 slot updates a start made were undone before
// the guest ran (the board's low RAM, the open high SMRAM alias, the SMRAM address space's first
// map), each a wait on the VM's SRCU, and the first reset's PAM split removed slots (#1148).
//
//	SPIN_PATCHES_TEST=1   it starts machines (task boot:patches)
func TestKVMIsGivenTheMemoryMapOnce(t *testing.T) {
	if os.Getenv("SPIN_PATCHES_TEST") == "" {
		t.Skip("set SPIN_PATCHES_TEST=1: this starts machines")
	}
	r := newRecorder(t, 4100000)
	s, mac := r.next(t, "/bin/sh")
	log := filepath.Join(t.TempDir(), "trace")
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	p, err := machine.Start(ctx, s, machine.StartOptions{Cmd: func(c *exec.Cmd) {
		spinsNIC(mac)(c)
		c.Args = append(c.Args, "-trace", "enable=kvm_set_user_memory", "-D", log)
	}})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { p.Kill() })
	if _, err := p.Status(ctx); err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(log) // #nosec G304 -- the trace this test asked for
	if err != nil {
		t.Fatal(err)
	}
	updates := strings.Count(string(b), "kvm_set_user_memory")
	removed := strings.Count(string(b), " size=0x0 ")
	t.Logf("%d memory slot updates before QEMU answered, %d of them removals", updates, removed)
	if updates == 0 || removed > 0 {
		t.Errorf("KVM's memory slots were updated %d times and %d removed before QEMU answered, want some and none removed: the machine's map reached KVM before it was built", updates, removed)
	}
}
