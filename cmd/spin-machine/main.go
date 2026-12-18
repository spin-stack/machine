// SPDX-License-Identifier: Apache-2.0

// Command spin-machine starts a VM of the machine this repository defines, and
// prints what that machine is.
//
// It exists for two reasons. The first is that a definition nothing executes
// drifts: the package next door says which chipset, which slots and which kernel
// command line, and this is what proves those still boot. The second is that it
// gives this repository a way to run its own artefacts without borrowing a
// runtime from somewhere else — `boot` is what `spin-machine-dev shell` runs.
//
// It is also how a check of this machine is done by hand. Whatever a caller does
// to a running machine through the contract this repository promises — a disk given
// while it runs, a save to a file — is a command here, so trying it needs no
// script of its own.
//
// It is not a container runtime and does not want to become one. `boot` starts QEMU
// through machine.Start and stays beside it until it exits, and the commands that act on
// a running VM are each one machine.VM call, over its monitor.
package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"maps"
	"os"
	"slices"
	"strings"
	"time"

	"github.com/spin-stack/machine/machine"
)

// main is the only place the process ends. A command returns what happened and main decides
// what it means: help asked for is not a failure, and boot's exitCode is QEMU's.
func main() {
	code, said := exitStatus(run(os.Args[1:])) // mutate-exempt: main runs in no test; exitStatus is TestExitStatusIsTheCommands
	fmt.Fprint(os.Stderr, said)
	os.Exit(code)
}

// exitStatus is the process's exit status after a command returned err, and what it says on
// stderr on its way out.
func exitStatus(err error) (int, string) {
	var code exitCode
	switch {
	case errors.As(err, &code):
		return int(code), ""
	case err == nil || errors.Is(err, flag.ErrHelp):
		return 0, ""
	default:
		return 1, fmt.Sprintf("spin-machine: %v\n", err)
	}
}

const usage = `spin-machine - the machine this repository builds

Usage:
  spin-machine boot    [flags]   start a VM and wait for it; with --held or --restore, start it held
  spin-machine args    [flags]   print the QEMU command line boot would run
  spin-machine pcrs    [flags]   print the PCRs a machine with a TPM boots to, from its kernel, initrd and command line
  spin-machine start   [flags]   boot a VM started --held, with its disk
  spin-machine restore [flags]   load a saved state into a VM started --restore, if it is the machine the state was saved on
  spin-machine save    [flags]   stop a running VM and write its state, and the machine it was saved on, to files
  spin-machine attach  [flags]   give a running VM a disk while it runs
  spin-machine detach  [flags]   take it back, once the guest has let it go
  spin-machine memory  [flags]   grow or shrink a running VM between its memory and its ceiling
  spin-machine cpu     [flags]   print the CPU the guest is shown and the named models this host runs
  spin-machine target  [flags]   print the machine's record as JSON, which restore --target takes
  spin-machine apparmor [flags]  print the AppArmor profile that lets the release's passt make its user namespace

spin-machine <command> -h lists a command's flags.
`

func run(argv []string) error {
	if len(argv) == 0 {
		fmt.Fprint(os.Stderr, usage)
		return errors.New("no command given")
	}
	cmd, argv := argv[0], argv[1:]

	switch cmd {
	case "boot", "args", "pcrs":
		var o machineFlags
		if err := parse(cmd, argv, o.register); err != nil {
			return err
		}
		// What the firmware measures is the same with any TPM: pcrs needs none named.
		if cmd == "pcrs" && o.tpm == "" {
			o.tpm = "-"
		}
		spec, err := o.spec()
		if err != nil {
			return err
		}
		switch cmd {
		case "boot":
			return boot(spec, o)
		case "pcrs":
			printPCRs(os.Stdout, spec)
			return nil
		}
		// The machine's command line as the flags make it, which a caller with --qmp can run
		// as it is. boot hands QEMU the same machine with its TAP, monitors, devices and console
		// as descriptors, and a monitor of machine.Start's own: shown at the first descriptor
		// after the TAP's when the flags name no monitor, since a machine has to have one.
		next := 3
		if o.tap != "" {
			next++
		}
		if len(spec.Monitors) == 0 {
			spec.Monitors = []machine.Monitor{{FD: next}}
			next++
		}
		// The TPM's control channel is a socket pair Start makes, shown at the descriptor after
		// the monitor's.
		if spec.TPM.State != "" {
			spec.TPM.FD = next
			next++
		}
		// passt's socket, the same: the descriptor after those.
		for i := range spec.NICs {
			if spec.NICs[i].Passt != "" {
				spec.NICs[i].PasstFD = next
				next++
			}
		}
		args, err := spec.Args()
		if err != nil {
			return err
		}
		fmt.Println(strings.Join(append([]string{spec.QEMU}, args...), " \\\n  "))
		return nil
	case "start":
		var o startFlags
		if err := parse(cmd, argv, o.register); err != nil {
			return err
		}
		return start(o)
	case "cpu":
		var qmp string
		if err := parse(cmd, argv, func(fs *flag.FlagSet) {
			fs.StringVar(&qmp, "qmp", "", "a machine's QMP socket (required)")
		}); err != nil {
			return err
		}
		return cpuReport(qmp, os.Stdout)
	case "target":
		var qmp string
		if err := parse(cmd, argv, func(fs *flag.FlagSet) {
			fs.StringVar(&qmp, "qmp", "", "a machine's QMP socket (required)")
		}); err != nil {
			return err
		}
		return targetReport(qmp, os.Stdout)
	case "apparmor":
		var release string
		if err := parse(cmd, argv, func(fs *flag.FlagSet) {
			fs.StringVar(&release, "release", "_output", "an unpacked release tree, whose bin/passt the profile is for")
		}); err != nil {
			return err
		}
		return passtProfile(release, os.Stdout)
	case "attach":
		var o attachFlags
		if err := parse(cmd, argv, o.register); err != nil {
			return err
		}
		return attach(o)
	case "detach":
		var o detachFlags
		if err := parse(cmd, argv, o.register); err != nil {
			return err
		}
		return detach(o)
	case "memory":
		var o memoryFlags
		if err := parse(cmd, argv, o.register); err != nil {
			return err
		}
		return memory(o, os.Stdout)
	case "save":
		var o saveFlags
		if err := parse(cmd, argv, o.register); err != nil {
			return err
		}
		return save(o)
	case "restore":
		var o restoreFlags
		if err := parse(cmd, argv, o.register); err != nil {
			return err
		}
		return restore(o)
	case "-h", "--help", "help":
		fmt.Print(usage)
		return nil
	default:
		fmt.Fprint(os.Stderr, usage)
		return fmt.Errorf("unknown command %q", cmd)
	}
}

// parse gives each command its own flags, so `save -h` lists what save takes and not
// what a boot does.
//
// The flag package prints a parse error itself and then returns it, and main prints
// what it is returned: the same error twice, the second time under a usage listing
// nobody asked for. So the package prints nothing, help goes to stdout because it was
// asked for, and an error is returned once with the command it belongs to.
func parse(cmd string, argv []string, register func(*flag.FlagSet)) error {
	fs := flag.NewFlagSet(cmd, flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	register(fs)
	if err := fs.Parse(argv); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			fs.SetOutput(os.Stdout)
			fs.Usage()
			return err
		}
		return fmt.Errorf("%s: %w (spin-machine %s -h lists its flags)", cmd, err, cmd)
	}
	if fs.NArg() > 0 {
		return fmt.Errorf("%s: unexpected argument %q", cmd, fs.Arg(0))
	}
	return nil
}

// machineFlags is everything boot and args let a caller choose. It is
// deliberately thin: the machine's shape comes from the package, and what is left is
// which release to boot, how big, and what to put in it.
type machineFlags struct {
	release string

	qemu     string
	kernel   string
	initrd   string
	firmware string
	bios     string

	disks diskFlags

	memoryMB     int
	maxMemMB     int
	cpuModel     string
	accel        string
	cpus         int
	maxCPUs      int
	hotplugDisks int

	vsockCID int
	qmp      string
	console  string
	held     bool
	restore  bool
	tpm      string
	net      bool

	init     string
	root     string
	profile  bool
	extra    string
	lockdown machine.Lockdown

	// specFile is a machine another program composed, booted as it is (specOf).
	specFile string
	// tap is the persistent TAP its NIC is on, which boot opens and hands QEMU as the NIC's TapFD.
	tap        string
	extensions []machine.DiskPath
	// given are the flags the command line set, which a Spec booted as it is takes only some of,
	// filled in by visit once they are parsed.
	given map[string]bool
	visit func()
}

// launchFlags are what a launch of a Spec booted as it is gives it (--spec): where its disks and
// state are, and its monitors, console and context id. Everything else is the Spec's, as the
// program that composed it set it.
var launchFlags = []string{"release", "disk", "disk-format", "disk-serial", "disk-under", "extension",
	"vsock-cid", "qmp", "held", "restore", "tpm", "console", "append", "tap"}

func (o *machineFlags) register(fs *flag.FlagSet) {
	fs.StringVar(&o.release, "release", "_output", "an unpacked release tree; every path below defaults out of it")
	fs.StringVar(&o.qemu, "qemu", "", "QEMU binary (default: <release>/bin/qemu-system-x86_64)")
	fs.StringVar(&o.kernel, "kernel", "", "kernel image, a vmlinux entered through PVH or a bzImage (default: the one the release boots, its vmlinux when it randomizes itself)")
	fs.StringVar(&o.initrd, "initrd", "", "initrd (default: none)")
	fs.StringVar(&o.firmware, "firmware", "", "firmware directory (default: <release>/qemu)")
	fs.StringVar(&o.bios, "bios", "", "the BIOS, a file in the firmware directory (default: "+machine.DefaultBIOS+"; bios-256k.bin is SeaBIOS)")

	o.disks.register(fs)

	fs.IntVar(&o.memoryMB, "memory", 2048, "guest memory in MiB")
	fs.IntVar(&o.maxMemMB, "max-memory", 0, "ceiling this VM may grow to and shrink back from, in MiB, through virtio-mem (0: fixed memory)")
	fs.StringVar(&o.cpuModel, "cpu", "", "CPU model shown to the guest (default: host; name one, e.g. Skylake-Server-v4, to let VMs move between machines)")
	fs.StringVar(&o.accel, "accel", "", "kvm (default) or tcg; tcg runs the release's TCG build unless --qemu names another")
	fs.IntVar(&o.cpus, "cpus", 2, "boot vCPUs")
	fs.IntVar(&o.maxCPUs, "max-cpus", 0, "vCPU hotplug ceiling (0: no hotplug)")
	fs.IntVar(&o.hotplugDisks, "hotplug-disks", 0, "disks attach can give the VM at once while it runs")

	fs.IntVar(&o.vsockCID, "vsock-cid", 0, "give the machine a vhost-vsock device with this context id")
	fs.StringVar(&o.qmp, "qmp", "", "listen for QMP on this Unix socket; attach, detach and save connect to it")
	fs.BoolVar(&o.held, "held", false, "start held, and boot only when start is run (needs --qmp)")
	fs.BoolVar(&o.restore, "restore", false, "start held for a checkpoint, which restore loads (needs --qmp)")
	fs.StringVar(&o.tpm, "tpm", "", "give the machine a TPM whose state is this directory, made if missing, and emulated by <release>/bin/swtpm, with its boot measured into it; the kernel and initrd are hashed once a file, kept under the user's cache directory (default: no TPM)")
	fs.BoolVar(&o.net, "net", false, "give the machine a NIC on <release>/bin/passt, configured by the kernel command line: the guest reaches what this user reaches, IPv4, with DNS through the host's resolver (default: no NIC)")
	fs.StringVar(&o.console, "console", "mon:stdio",
		"QEMU chardev for the serial console, e.g. file:/path or unix:/path,server=on,wait=off; empty for none")

	fs.StringVar(&o.init, "init", "", "what the kernel runs as PID 1 inside the guest (default: the kernel's, /sbin/init)")
	fs.StringVar(&o.root, "root", "/dev/vda", "block device the kernel mounts as root; empty to stay on the initrd")
	fs.BoolVar(&o.profile, "profile", false, "boot with initcall profiling: silent console, full ring buffer")
	fs.StringVar(&o.extra, "append", "", "extra kernel command line arguments")
	fs.TextVar(&o.lockdown, "lockdown", machine.LockdownConfidentiality,
		"the guest's lockdown and keyrings: confidentiality, sealed; shirudo, integrity with the .bpf and .dm-verity keyrings unsealed for shirudo's init to enroll in; kernel, the level the kernel forces, sealed")
	fs.StringVar(&o.specFile, "spec", "", "a machine.Spec as JSON, composed by another program (spin's runner): booted as it is, the flags giving only a launch's own - "+
		"--"+strings.Join(launchFlags, ", --")+" - and --append adding to its command line")
	fs.StringVar(&o.tap, "tap", "", "with --spec, the TAP its NIC is on: a persistent one this user may open, in this process's network namespace, handed to QEMU at the NIC's descriptor, 3")
	fs.Func("extension", "SERIAL=PATH: a read-only qcow2 attached to the hotplug controller before the boot, as a host attaches an extension; repeatable", func(v string) error {
		serial, path, ok := strings.Cut(v, "=")
		if !ok || serial == "" || path == "" {
			return fmt.Errorf("%q is not SERIAL=PATH", v)
		}
		o.extensions = append(o.extensions, machine.DiskPath{Serial: serial, Readonly: true, Path: path, Format: "qcow2"})
		return nil
	})
	o.given = map[string]bool{}
	o.visit = func() { fs.Visit(func(f *flag.Flag) { o.given[f.Name] = true }) }
}

// printPCRs prints the PCRs spec's firmware extends, as they stand when its kernel starts: a line
// for each bank and PCR, the bank's name, the PCR and its value in hex, what a verifier pins.
func printPCRs(w io.Writer, spec machine.Spec) {
	for _, bank := range machine.PCRBanks {
		pcrs := spec.PCRs(bank)
		for _, pcr := range slices.Sorted(maps.Keys(pcrs)) {
			_, _ = fmt.Fprintf(w, "%s %d %x\n", bank.Name, pcr, pcrs[pcr])
		}
	}
}

// netMAC is the MAC of the NIC --net gives, locally administered (52:54:00 is QEMU's prefix): one
// machine's NIC on its own passt, so no other host or machine is on its link to clash with.
const netMAC = "52:54:00:12:34:56"

// spec turns the flags into a machine, filling in every path from the release
// tree so that the common case is no flags at all.
//
// The tree is opened rather than assumed, so a release missing a part says so
// here, naming the file — and not three seconds later as a QEMU that exits for
// want of an option ROM.
func (o *machineFlags) spec() (machine.Spec, error) {
	if o.specFile != "" {
		return o.specOf()
	}
	if o.tap != "" {
		return machine.Spec{}, errors.New("--tap is the TAP of a --spec machine's NIC; --net gives this machine one")
	}
	rel, err := machine.OpenRelease(o.release)
	if err != nil {
		return machine.Spec{}, err
	}
	or := func(v, fallback string) string {
		if v != "" {
			return v
		}
		return fallback
	}

	s, err := rel.Spec(o.accel)
	if err != nil {
		return machine.Spec{}, err
	}
	s.QEMU = or(o.qemu, s.QEMU)
	s.Kernel = or(o.kernel, s.Kernel)
	s.Firmware = or(o.firmware, s.Firmware)
	s.BIOS = o.bios
	s.Initrd = o.initrd
	s.CPU = o.cpuModel
	s.BootCPUs = o.cpus
	s.MaxCPUs = o.maxCPUs
	s.Memory = machine.Memory{
		BaseMB:    o.memoryMB,
		CeilingMB: o.maxMemMB,
	}
	s.HotplugDisks = o.hotplugDisks
	s.VsockCID = o.vsockCID
	if o.qmp != "" {
		s.Monitors = []machine.Monitor{{Socket: o.qmp}}
	}
	s.Restore = o.restore
	s.Console = o.console
	if o.tpm != "" {
		swtpm, err := rel.SWTPM()
		if err != nil {
			return machine.Spec{}, err
		}
		s.TPM = machine.TPM{SWTPM: swtpm, State: o.tpm}
		// A restore measures nothing.
		if !s.Restore {
			dir, now := digestDir(), time.Now()
			if s.TPM.Kernel, err = fileDigest(s.Kernel, dir, now); err != nil {
				return machine.Spec{}, err
			}
			if s.Initrd != "" {
				if s.TPM.Initrd, err = fileDigest(s.Initrd, dir, now); err != nil {
					return machine.Spec{}, err
				}
			}
		}
	}
	if o.net {
		passt, err := rel.Passt()
		if err != nil {
			return machine.Spec{}, err
		}
		s.NICs = []machine.NIC{{Passt: passt, MAC: netMAC}}
	}

	hasDisk := o.disks.path != "-"
	if hasDisk {
		s.Places = []machine.Place{{Serial: o.disks.serial, Readonly: o.disks.readonly}}
	}

	c := machine.DefaultCmdline()
	c.Init = o.init
	c.Lockdown = o.lockdown
	if hasDisk {
		c.Root = o.root
		c.RootReadonly = o.disks.readonly
	}
	if o.profile {
		c = c.Profiling()
	}
	if o.extra != "" {
		c.Extra = append(c.Extra, strings.Fields(o.extra)...)
	}
	// No console for the caller to read is no console for the kernel to print to.
	if o.console == "" {
		c.Console = ""
	}
	s.Cmdline = c

	return s, nil
}

// specOf is the machine --spec holds, as the program that composed it made it, with the launch's
// own from the flags: its context id, monitor, console and TPM's state, and --append after its
// command line. A flag that would change the machine itself is refused, so nothing boots that the
// Spec's author did not make; so is a Spec this spin-machine has no field for.
func (o *machineFlags) specOf() (machine.Spec, error) {
	if o.visit != nil {
		o.visit()
	}
	for name := range o.given {
		if name != "spec" && !slices.Contains(launchFlags, name) {
			return machine.Spec{}, fmt.Errorf("--%s changes the machine, which --spec %s makes: with --spec, a flag gives only a launch's own", name, o.specFile)
		}
	}
	b, err := os.ReadFile(o.specFile)
	if err != nil {
		return machine.Spec{}, err
	}
	d := json.NewDecoder(bytes.NewReader(b))
	d.DisallowUnknownFields()
	var s machine.Spec
	if err := d.Decode(&s); err != nil {
		return machine.Spec{}, fmt.Errorf("reading the machine in %s: %w", o.specFile, err)
	}
	if err := tapsNIC(s.NICs, o.tap); err != nil {
		return machine.Spec{}, fmt.Errorf("the machine in %s: %w", o.specFile, err)
	}
	s.VsockCID, s.Restore, s.Console = o.vsockCID, o.restore, o.console
	s.Monitors = nil
	if o.qmp != "" {
		s.Monitors = []machine.Monitor{{Socket: o.qmp}}
	}
	s.TPM.State = o.tpm
	if o.tpm != "" && s.TPM.SWTPM == "" {
		return machine.Spec{}, fmt.Errorf("the machine in %s has no TPM for --tpm to keep the state of", o.specFile)
	}
	s.Cmdline.Extra = append(s.Cmdline.Extra, strings.Fields(o.extra)...)
	if o.console == "" {
		s.Cmdline.Console = ""
	}
	return s, nil
}

// tapsNIC is an error unless tap is the TAP of the NICs a Spec has: none and no TAP, or one NIC on
// a TAP at descriptor 3, the first a launch hands QEMU (machine.StartOptions.Files), and tap named.
func tapsNIC(nics []machine.NIC, tap string) error {
	switch {
	case len(nics) == 0 && tap != "":
		return fmt.Errorf("it has no NIC for --tap %s", tap)
	case len(nics) == 0:
		return nil
	case len(nics) > 1 || nics[0].TapFD != 3 || nics[0].Passt != "" || nics[0].VhostFD != 0:
		return fmt.Errorf("boot hands one NIC its TAP, at descriptor 3, and it has %+v", nics)
	case tap == "":
		return errors.New("it has a NIC, and no --tap names its TAP")
	}
	return nil
}

// passtProfile prints the AppArmor profile of the release's passt, for a host whose AppArmor
// refuses passt the user namespace boot --net needs (docs/machine.md, "A network without root").
// It prints and does not install: installing takes root, once, and the reader runs it.
func passtProfile(release string, w io.Writer) error {
	rel, err := machine.OpenRelease(release)
	if err != nil {
		return err
	}
	passt, err := rel.Passt()
	if err != nil {
		return err
	}
	profile, err := machine.PasstAppArmor(passt)
	if err != nil {
		return err
	}
	_, err = io.WriteString(w, profile)
	return err
}
