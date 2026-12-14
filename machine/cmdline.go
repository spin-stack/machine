// SPDX-License-Identifier: Apache-2.0

package machine

import (
	"fmt"
	"slices"
	"strings"
)

// Cmdline is the kernel command line this machine boots with.
//
// It is part of the machine and not of whoever launches it: most of what is here
// is a statement about the hardware — that the PCI bus stops at 0, that the TSC
// can be trusted, that there is no timer to probe for — and getting one of them
// wrong shows up as boot time, not as an error.
//
// What is *not* here is the guest's init. It belongs to
// whatever software runs inside, which this repository does not build and should
// not have an opinion about; pass it in Init.
type Cmdline struct {
	// Console the kernel prints to. "ttyS0" is the ISA 16550 this machine has.
	// Empty means the kernel prints to nothing: the ring buffer still records
	// everything.
	Console string

	// Quiet and LogLevel set how much reaches the console. LogLevel is the
	// console threshold only — every message is recorded either way.
	Quiet    bool
	LogLevel int

	// Init is the program the kernel runs as PID 1. Empty leaves it out, and the
	// kernel picks its default.
	Init string

	// Root, when set, is passed as root= and tells the kernel to mount a block
	// device rather than stay on an initramfs. "/dev/vda" is the first disk in
	// Spec.Places. RootReadonly passes ro instead of rw.
	Root         string
	RootReadonly bool

	// Extra is appended verbatim, before init, so a caller can say something this
	// machine has no opinion about. Each element is one or more parameters as the
	// kernel reads them; a "--" among them is refused, because everything after one
	// is init's and not the kernel's. So is a parameter Lockdown decides.
	//
	// A root=, rootfstype=, console=, init= or rdinit= here is the caller's to give, and the
	// kernel keeps the last root= and init= it reads and adds a console for each console=:
	// the lab boots every tree with init= in --append, and Init, when set, comes after it.
	Extra []string

	// Lockdown is what the guest's kernel enforces of lockdown and of the keyrings a signed BPF
	// program or dm-verity root hash is checked against. The zero value runs at confidentiality
	// with both keyrings sealed.
	Lockdown Lockdown
}

// Lockdown is a guest's lockdown level and its keyrings, chosen together: a shirudo machine needs
// integrity and both keyrings left unsealed for its init to enroll its certificates in, and either
// half alone is a machine that cannot run it. Unsealed keyrings at confidentiality are worse than
// useless: no enforcer can load to seal them, root can add keys to them, and an unsealed .bpf
// keyring also has the verifier refuse a signed program its caller's own keyring
// (kernel/bpf/verifier.c, bpf_keyring_enforced).
//
// The kernel forces integrity from its first instruction and no command line goes below it:
// lockdown only ever rises (security/lockdown/lockdown.c, lock_kernel_down). Confidentiality is
// integrity and also no reading of the kernel's memory, and bpf_probe_read_kernel is such a read: a
// BPF program that calls it, as every BPF_CORE_READ does, fails to load
// (LOCKDOWN_BPF_READ_KERNEL). Each keyring is sealed empty at boot unless its parameter says not to
// (kernel/bpf/keys.c, drivers/md/dm-verity-verify-sig.c), and sealed it accepts no key ever.
//
// The choice is the booted guest's: a checkpoint resumes the guest it saved, with the lockdown and
// keyrings it booted with, whatever the command line of the machine it resumes into says, because
// the guest kernel read its command line once, at boot. So it is not part of the machine's record
// (Target): it cannot make a resume load wrongly, and only the guest can say what it runs.
type Lockdown int

const (
	// LockdownConfidentiality raises the guest to confidentiality and leaves both keyrings sealed:
	// every machine that runs no enforcer reading kernel memory.
	LockdownConfidentiality Lockdown = iota

	// LockdownShirudo runs the guest at integrity, the kernel's floor, with the .bpf and .dm-verity
	// keyrings left unsealed, which shirudo's init enrolls its certificates in and then seals (#741).
	// What the guest gives up is that root can read the kernel's memory through BPF and tracing, and
	// add keys to both keyrings, until the enforcer starts and seals them (kernel/README.md,
	// "Lockdown and the BPF LSM").
	LockdownShirudo

	// LockdownKernel adds nothing: the guest runs at the level its kernel forces, keyrings sealed.
	// That is integrity on a release's kernel, which no enforcer uses, and none on the lab's
	// traceable kernel, whose trace confidentiality would take away; that kernel is what it is for.
	LockdownKernel
)

// lockdowns is each Lockdown's name, as spin-machine's --lockdown reads it, and the parameters it
// puts on the command line. validate refuses any of those parameters in Extra.
var lockdowns = map[Lockdown]struct {
	name   string
	params []string
}{
	LockdownConfidentiality: {"confidentiality", []string{"lockdown=confidentiality"}},
	LockdownShirudo:         {"shirudo", []string{"bpf.keyring_unsealed=1", "dm_verity.keyring_unsealed=1"}},
	LockdownKernel:          {"kernel", nil},
}

func (l Lockdown) String() string { return lockdowns[l].name }

// MarshalText and UnmarshalText make a Lockdown a flag's value by its name.
func (l Lockdown) MarshalText() ([]byte, error) { return []byte(l.String()), nil }

func (l *Lockdown) UnmarshalText(b []byte) error {
	var names []string
	for v, d := range lockdowns {
		if d.name == string(b) {
			*l = v
			return nil
		}
		names = append(names, d.name)
	}
	slices.Sort(names)
	return fmt.Errorf("lockdown %q is none of %s", b, strings.Join(names, ", "))
}

// lockdownParam reports whether a command line field is a parameter some Lockdown decides. The
// kernel reads a dash in a parameter's name as an underscore (kernel/params.c, parameqn).
func lockdownParam(field string) bool {
	name, _, _ := strings.Cut(field, "=")
	name = strings.ReplaceAll(name, "-", "_")
	for _, d := range lockdowns {
		for _, p := range d.params {
			if n, _, _ := strings.Cut(p, "="); n == name {
				return true
			}
		}
	}
	return false
}

// DefaultCmdline is a production boot: a console on ttyS0 that only errors reach
// (quiet, loglevel=3), plus what String always adds — the PCI scan stopped at
// bus 0, the timing shortcuts a KVM guest can take, and lockdown at confidentiality.
func DefaultCmdline() Cmdline {
	return Cmdline{
		Console:  "ttyS0",
		Quiet:    true,
		LogLevel: 3,
	}
}

// String renders the command line.
func (c Cmdline) String() string {
	var parts []string

	if c.Console != "" {
		parts = append(parts, "console="+c.Console)
	}
	if c.Quiet {
		parts = append(parts, "quiet")
	}
	parts = append(parts, fmt.Sprintf("loglevel=%d", c.LogLevel))

	if c.Root != "" {
		mode := "rw"
		if c.RootReadonly {
			mode = "ro"
		}
		parts = append(parts, "root="+c.Root, mode)

		// The root is an ext4 (image/build.sh), and saying so is one mount instead of
		// three. Without rootfstype the kernel tries every block filesystem in the order
		// it registered them (init/do_mounts.c), and ext4's init registers ext3 and,
		// with EXT4_USE_FOR_EXT2, ext2 ahead of ext4 itself: the root mount reads the
		// superblock as an ext3, is refused for its features, reads it again as an
		// ext2, and only then mounts it, each attempt a superblock read over virtio
		// after a block size change. A disk handed in with --disk is an overlay of the
		// same image, so it is the same filesystem; a root that is not one says so with
		// its own rootfstype= in Extra, which comes later and is the one the kernel keeps.
		parts = append(parts, "rootfstype=ext4")
	}

	// Scan PCI bus 0 and stop.
	//
	// arch/x86/pci/mmconfig-shared.c takes the last bus of the ECAM window as
	// the last bus worth probing, and a q35 advertises the window for buses
	// 00-ff, so that is 255. pci_subsys_init then calls
	// pcibios_fixup_peer_bridges(), which walks all 256 buses reading the vendor
	// id at 32 device functions on each looking for a peer host bridge: 8192
	// configuration reads, every one a VM exit, to discover that there is
	// nothing behind a bus this machine never had.
	//
	// Setting it on the command line wins because the parser runs before
	// MMCONFIG init, so the "not set yet" test that picks 255 no longer fires.
	// Measured, full device set, kernel to init: 87.6 / 85.0 ms without,
	// 51.1 / 51.8 with, and pci_subsys_init from 30 ms to 1.
	// `pci=lastbus=255` behaves exactly like no flag at all, which is the check
	// that this is the mechanism and not a coincidence.
	//
	// It bounds only that search for peer host bridges. A bus behind a bridge on
	// bus 0 is still enumerated through the bridge; a second host bridge would
	// not be found.
	parts = append(parts, "pci=lastbus=0")

	// Panic rather than sit at a prompt nobody is watching. A VM is cattle and
	// the caller notices the process exiting; a guest waiting for a keystroke on
	// a console that is not connected is a VM that has stopped without saying so.
	parts = append(parts, "panic=1")

	// Interfaces named eth0 and not by their PCI path. The path is a function of
	// the slot map in spec.go, so predictable naming here would make a NIC's name a
	// consequence of how many disks the VM was given.
	parts = append(parts, "net.ifnames=0", "biosdevname=0")

	// cgroup v2 only. Both hierarchies mounted is two accounting trees for one
	// set of processes, and nothing this machine runs asks for v1.
	parts = append(parts, "systemd.unified_cgroup_hierarchy=1", "cgroup_no_v1=all")

	// Bring memory online as it arrives, because on this machine it does: a VM
	// with a ceiling is given a virtio-mem device it can grow through.
	//
	// Without this the growth silently stops at the boot size. Memory that is
	// added and never onlined is memory the guest cannot use but must still
	// describe, so the driver declines to take more — measured on this machine
	// with 1 GiB of boot memory: asked for 2048 MiB and then 3072 MiB, it plugged
	// 1024 MiB and stayed there, with no error on either side. With this, the
	// same requests plug 2048 and 3072.
	//
	// Unconditional, and not only when there is a ceiling: it costs one token on
	// a machine with no virtio-mem, and a command line that changes with the
	// memory configuration is a second thing that has to agree with the first.
	//
	// online and not auto-movable, which puts plugged memory in ZONE_MOVABLE so
	// it can always be unplugged: measured 2026-09-30 (512 MiB growing to 8 GiB,
	// filled, 200 000 files kept on the disk, then asked for everything back, 3
	// boots each), online left 14-20 MiB plugged, auto-movable 12, auto-movable
	// at the 1500% ratio this shape needs for all of it 10, nothing killed. Under
	// 10 MiB is not worth leaving the kernel's own allocations the boot memory
	// alone. `spin-machine memory` asks for a size and says where the guest
	// stopped.
	parts = append(parts, "memhp_default_state=online")

	// The tick stops when a CPU has nothing to do, which is what CONFIG_NO_HZ_IDLE
	// is compiled in for.
	//
	// Turning it off here is the tempting change, on the grounds that a short-lived
	// VM never amortises the tickless machinery's setup cost and that the timer
	// interrupt it saves is cheap on a guest. Both halves are wrong, measured
	// 2026-09-09. The interrupt is not cheap: a guest kernel at CONFIG_HZ=1000
	// with the tick forced on burns 1.7% of a core per vCPU doing nothing at all,
	// because every one of those thousand wakeups a second is a vmexit. And the
	// setup cost it would buy back does not show: with the tick left alone, a
	// machine's boot and a workspace's restore both measured what they did before
	// — 821-853 ms from boot to a saved state, 113-221 ms to a usable workspace,
	// against 843-846 ms and 124-216 ms with nohz=off.
	//
	// Not every VM is short-lived, either. A machine that is started before anyone
	// asks for it and waits is the case this decides: at 1.7% a vCPU, a hundred of
	// them cost two cores to sit still.
	//
	// A tickless *full* guest (nohz_full=) is a different trade and not this one:
	// it needs the housekeeping CPU set apart and pays for it in latency when the
	// guest does have work.

	// Timing shortcuts a KVM guest can take:
	//   no_timer_check           skip the boot-time timer IRQ delivery probe,
	//                            which exists for hardware that misroutes it.
	//   tsc=reliable             trust the TSC and skip the clocksource watchdog.
	//                            The watchdog exists for silicon whose TSC drifts
	//                            or stops; this machine's TSC is the host's, which
	//                            KVM advertises as invariant, and the guest is
	//                            told so through CPUID.
	//
	// rcupdate.rcu_expedited=1 and driver_async_probe= for rng, balloon and vsock were here
	// too and are not: taken out together, spin's shape (one vCPU, so nothing for an
	// asynchronous probe to run beside), the first login read -1.4 [-4.9, +3.1] ms cold
	// (lab 44818953987, 2026-11-21, 20 boots each).
	parts = append(parts, "no_timer_check", "tsc=reliable")

	// The single largest thing in this machine's boot, and it is not the kernel's.
	//
	// The kernel execs /sbin/init at 59 ms and systemd's first log line arrives at 852.
	// Nothing runs in between: no generator, no unit, no disk. systemd asks the console two
	// questions and waits 334 ms for each answer — measured 2026-09-10, `systemd.log_level=
	// debug systemd.log_target=kmsg`, the gap visible as a stall after the raw escape
	// sequence appears on the console:
	//
	//   0.172 -> 0.506  DCS + q 6E616D65 ST   XTGETTCAP, "Failed to query /dev/console
	//                                         for terminfo: Operation not supported"
	//   0.518 -> 0.852  CSI ! p, OSC 104      the defensive terminal reset
	//
	// The other end is a serial port with a file behind it. Nobody is ever going to answer,
	// and systemd cannot know that, so it spends its timeout twice. An unset TERM does not
	// help and neither does SYSTEMD_COLORS=0 or SYSTEMD_TINT_BACKGROUND=0 (0 ms of the 687,
	// each). TERM=vt220 removes the first question and not the second: 353 ms. Only
	// terminal_is_dumb() short-circuits both.
	//
	// It is an environment variable and not `systemd.setenv=`, which sets the environment
	// systemd gives to *services* and never reaches PID1's own getenv — that mistake is why
	// the two knobs above looked like they did nothing when they had not been set at all.
	// The kernel puts an unrecognised KEY=value into init's environment, which is the
	// channel that works.
	//
	// What it costs: PID1's own console output loses colour. It does not reach a human's
	// login shell — the getty declares its own TERM in the image, because agetty is invoked
	// as `- ${TERM}` and would otherwise inherit this one.
	//
	// 687 ms to 19 ms.
	parts = append(parts, "TERM=dumb")

	// An initrd's systemd mounts the root 0.8 s late without it. PID 1 rate-limits its watch on
	// /proc/self/mountinfo to 5 changes a second (src/core/mount.c) and holds every mount job
	// while the limit is in force, until the second is out. In shirudo's initrd the credentials
	// filesystems of journald, sysctl, tmpfiles and fsck make about a dozen changes in the
	// first second (lab 46215684888's debug journal), so sysroot.mount waited 827 ms with the
	// vCPU idle after the root's fsck (lab 46215179933, 5 boots). It is PID 1's environment,
	// read once at its start, so it goes where TERM does. 50 is four times what that initrd
	// makes and still a limit on a storm of mounts in the root. The shirudo machine's first
	// login read −807.9 [−861.1, −740.4] ms with it and the plain machine's +3.9 [−5.6, +9.3],
	// within noise (bench, 20 a side, lab 46216177226, #851).
	parts = append(parts, "SYSTEMD_DEFAULT_MOUNT_RATE_LIMIT_BURST=50")

	parts = append(parts, lockdowns[c.Lockdown].params...)

	parts = append(parts, c.Extra...)

	if c.Init != "" {
		parts = append(parts, "init="+c.Init)
	}

	return strings.Join(parts, " ")
}

// maxCmdline is COMMAND_LINE_SIZE on x86 (arch/x86/include/asm/setup.h), counting
// the terminating NUL. The kernel copies the command line into a buffer of that size
// and truncates the rest without a word, and what is last here is init: a long line
// boots a guest whose PID 1 is not the one asked for.
const maxCmdline = 2048

// validate refuses a command line the kernel would read as something else.
//
// The kernel reads the line with next_arg (lib/cmdline.c), over bytes: a double quote groups what
// follows across spaces and is taken off where it opens a parameter or a value, so a quote is
// refused wherever the caller writes, and validate splits where the kernel does. Read otherwise,
// a quoted "--" or keyring parameter passed the checks below, and an open quote hid init= (#1002).
//
// The kernel copies the line as a C string (setup_arch, strscpy), so it ends at the first NUL, and
// what comes after one, the lockdown and keyring parameters among it, is never read. A NUL is
// refused in every field the caller writes rather than left to exec, which refuses one in argv
// today (#1040).
func (c Cmdline) validate() error {
	if _, ok := lockdowns[c.Lockdown]; !ok {
		return fmt.Errorf("lockdown %d is none of this machine's", int(c.Lockdown))
	}
	for _, v := range append([]string{c.Console, c.Init, c.Root}, c.Extra...) {
		if strings.ContainsRune(v, 0) {
			return fmt.Errorf("%q holds a NUL, where the kernel stops reading its command line", v)
		}
	}
	for _, f := range []struct{ name, value string }{
		{"console", c.Console}, {"init", c.Init}, {"root", c.Root},
	} {
		if f.value != "" && !slices.Equal(kernelFields(f.value), []string{f.value}) || strings.Contains(f.value, `"`) {
			return fmt.Errorf("%s %q: one kernel parameter cannot hold whitespace or a quote", f.name, f.value)
		}
	}
	for _, e := range c.Extra {
		if strings.Contains(e, `"`) {
			return fmt.Errorf("extra parameter %q holds a quote, which the kernel reads across spaces and takes off", e)
		}
		fields := kernelFields(e)
		if slices.Contains(fields, "--") {
			return fmt.Errorf("extra parameter %q holds --, which would hand the rest of the line to init", e)
		}
		if slices.ContainsFunc(fields, lockdownParam) {
			return fmt.Errorf("extra parameter %q sets what Lockdown decides, and a machine is one Lockdown or another", e)
		}
	}
	if n := len(c.String()); n >= maxCmdline {
		return fmt.Errorf("%d bytes, and the kernel keeps %d and drops the rest silently", n, maxCmdline-1)
	}
	return nil
}

// kernelFields is s split at least where the kernel splits a line with no quote in it: at its
// isspace (lib/ctype.c), which is ASCII's six spaces and the byte 0xa0, Latin-1's non-breaking
// space. UTF-8 puts 0xa0 inside other characters (U+00A0 is 0xc2 0xa0), and the kernel splits
// there all the same. strings.Fields also splits at Unicode spaces the kernel reads as part of a
// parameter, which only refuses more.
func kernelFields(s string) []string {
	return strings.Fields(strings.ReplaceAll(s, "\xa0", " "))
}

// Profiling turns a command line into one that measures the boot it performs.
//
// The console goes silent rather than verbose, which is the part that is not
// obvious: a console registers during the device_initcall phase, and registering
// it replays the whole printk ring into it synchronously, inside that initcall.
// A verbose boot therefore reports a large cost in whichever console driver
// registered — the measurement writing itself out. With nothing reaching the
// console, the ring buffer still records everything, which is all a profile
// needs, and something inside the guest reads it afterwards.
//
// log_buf_len is not about the console: the default 256 KiB ring overflows under
// initcall_debug and silently drops the earliest entries, which are exactly the
// early core and subsystem initcalls a profile exists to see.
func (c Cmdline) Profiling() Cmdline {
	c.Quiet = false
	c.LogLevel = 0
	// Clipped, so the append copies: c is a copy but c.Extra is not, and appending
	// into spare capacity would write into the caller's array.
	c.Extra = append(slices.Clip(c.Extra),
		"initcall_debug", "printk.time=1", "log_buf_len=4M",
		// The initcall tracepoints are the only source for where a level
		// *boundary* falls: initcall_debug times each call and says nothing
		// about the time between them, and that time is the larger half of boot.
		"trace_event=initcall:*", "trace_buf_size=4M",
	)
	return c
}
