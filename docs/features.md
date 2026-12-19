# Features of the machine, and who uses each

This page lists what a caller of the `machine` and `qmp` packages can turn on, and the commands of
`spin-machine`. `gates/features_test.go` fails when a feature of the two packages is missing here, or
when a name here no longer exists. Its comment says which exported names are features.

A name without a package is `machine`'s. `qmp`'s names start with `qmp.`. A name such as
`Memory{BaseMB, CeilingMB}` stands for `Memory.BaseMB` and `Memory.CeilingMB`. Where the
"Explained" column says "go doc", run `go doc ./machine NAME` or `go doc ./qmp NAME`.

The "Used by" column says who turns the feature on, as of 2026-12-19:

- **spin**: spin's production code. This repository's tools may use it too.
- **spin's tests**: spin's tests, and not its production code.
- **spin-machine**, **spin-machine-dev**, **lab**, **probes**: this repository's tools. The lab is
  `spin-machine-dev lab`, and the probes are the tests in `boot/`.
- **Start**: `Start` sets it. A caller that uses `Start` leaves it zero.
- **machine**: for a `qmp` name, the `machine` package.
- **nobody yet**: only the two packages themselves and their own tests.

The uses were counted from Go type information. A field that is read only because its whole value
is printed or stored counts as "nobody yet".

## Open a release and describe a machine

| Feature | Turn it on with | Explained | Used by |
|---|---|---|---|
| Open an unpacked release, and learn which file is missing | `OpenRelease`, `Release` | [The machine](machine.md) | spin |
| Start a `Spec` from the release's QEMU, kernel and firmware, under KVM or TCG | `Release.Spec`, `Spec{QEMU, Kernel, Firmware, Accel}` | go doc | spin |
| Find the base image, and read the release's version | `Release.Rootfs`, `Release.Version` | go doc | spin |
| Find the release's `qemu-img` | `Release.QEMUImg` | go doc | spin-machine, for its throwaway overlay |
| Boot with an initrd | `Spec.Initrd` | go doc | spin |
| Set the kernel command line | `Spec.Cmdline`, `DefaultCmdline`, `Cmdline{Console, Quiet, LogLevel, Init, Extra}` | [The kernel command line](machine.md#the-kernel-command-line) | spin |
| Have the kernel mount a disk as root | `Cmdline{Root, RootReadonly}` | go doc | `spin-machine boot --root`, `--disk-readonly` |
| Choose the guest's lockdown level and keyrings | `Cmdline.Lockdown`, `Lockdown`, `LockdownConfidentiality`, `LockdownShirudo` | [The kernel command line](machine.md#the-kernel-command-line) | spin |
| Leave lockdown at the level the kernel forces | `LockdownKernel` | [The kernel command line](machine.md#the-kernel-command-line) | lab, for its traceable kernel, and probes |
| Measure the kernel's initcalls | `Cmdline.Profiling` | go doc | spin |
| Send the serial console to a file or another chardev | `Spec.Console` | go doc | spin |
| Listen for QMP on a socket, one for each client | `Spec.Monitors`, `Monitor.Socket` | go doc | spin |
| Give the guest a vsock | `Spec.VsockCID` | go doc | spin |
| Boot another BIOS of the firmware directory | `Spec.BIOS`, `DefaultBIOS` | go doc | `spin-machine boot --bios` |
| Print QEMU's command line without a start | `Spec.Args` | go doc | `spin-machine args` |
| Check that a kernel boots through PVH at a random base | `PVH` | go doc | `spin-machine-dev verify`, lab |
| Name the versioned machine type | `Type` | [The record](machine.md#the-record) | `spin-machine-dev verify`, `spin-machine-dev bump` |
| Hand QEMU descriptors for what it would open by path | `Spec{KVMFDSet, ConsoleFDSet, FDSets, VsockFD}`, `FDSet{ID, FDs}`, `FD{Num, Opaque}`, `NIC{VhostFD, PasstFD}`, `TPM.FD`, `Monitor.FD` | [Starting and ending one](machine.md#starting-and-ending-one) | Start |

## Start a machine, stop it, and learn how it ended

| Feature | Turn it on with | Explained | Used by |
|---|---|---|---|
| Start QEMU, and wait until the machine is made | `Start`, `StartOptions`, `Process` | [Starting and ending one](machine.md#starting-and-ending-one) | spin |
| Hand QEMU the descriptors that only the caller can open | `StartOptions.Files` | [Starting and ending one](machine.md#starting-and-ending-one) | spin |
| Run QEMU as another user, or in its own root, namespace or cgroup | `StartOptions.Cmd` | [What a host gives a machine](machine.md#what-a-host-gives-a-machine) | spin |
| List the files that QEMU's root must hold | `Spec.Files` | [What a host gives a machine](machine.md#what-a-host-gives-a-machine) | spin |
| Compute the cgroup's memory.max and pids.max | `Spec.Bound`, `Bound.Max`, `Disk.Overhead` | [What a host gives a machine](machine.md#what-a-host-gives-a-machine) | spin |
| Collect QEMU's output | `StartOptions{Stdout, Stderr}` | [Starting and ending one](machine.md#starting-and-ending-one) | spin |
| Give QEMU a stdin | `StartOptions.Stdin` | go doc | `spin-machine boot`, for a console on stdio |
| Have `Start` read the guest's console, and pass it on | `StartOptions.Console` | [Starting and ending one](machine.md#starting-and-ending-one) | lab, probes |
| Read the console's panic line, or QEMU's last words, from the exit | `Exit{Panic, Stderr}` | [Starting and ending one](machine.md#starting-and-ending-one) | nobody yet |
| Find the panic in a console that the caller kept | `PanicLine` | [Driving a running machine](machine.md#driving-a-running-machine) | spin, which is adopting it |
| See every QMP command and event of the monitor | `StartOptions.Observer` | [Drive QEMU by hand](#drive-qemu-by-hand) | spin |
| Learn QEMU's process id, and when and how it exited | `Process.Pid`, `Process.Exited`, `Process.Wait`, `Exit` | [Starting and ending one](machine.md#starting-and-ending-one) | spin |
| Stop a machine, asking the guest first | `Process.Stop`, `Process.StopBound` | [Starting and ending one](machine.md#starting-and-ending-one) | spin |
| Kill a machine | `Process.Kill` | [Starting and ending one](machine.md#starting-and-ending-one) | spin |
| Connect to a QEMU that another process started, or through a second monitor | `Dial`, `QEMU`, `QEMU.Close` | [Starting and ending one](machine.md#starting-and-ending-one) | spin |
| Stop a QEMU that another process started | `StopQEMU`, `StopStep` | [Take over a machine](#take-over-a-machine) | spin |
| Bound that stop | `StopWait` | go doc | spin's tests |
| Drive a machine through a QMP client the caller already has | `Attach` | go doc | lab |
| Press the power button, or end QEMU without asking the guest | `QEMU.Shutdown`, `QEMU.Quit` | [Driving a running machine](machine.md#driving-a-running-machine) | spin |
| Learn that the monitor's connection ended, and why QEMU ended | `QEMU.Done`, `QEMU.End`, `End`, `ShutdownCause` | [Driving a running machine](machine.md#driving-a-running-machine) | spin |
| Keep the machine, with its disks open, after the guest powers off | `QEMU.SetPowerOff`, `PowerOff`, `StopAtPowerOff`, `EndAtPowerOff` | [Driving a running machine](machine.md#driving-a-running-machine) | spin |
| Tell a QEMU that does not answer from other errors | `ErrNoAnswer` | go doc | spin |
| Write code that takes any VMM | `VM` | go doc | `spin-machine boot` |

### Take over a machine

A caller that restarts finds its QEMUs still running. `exited` and `kill` come from the pidfd that
the caller holds:

```go
m, err := machine.Dial(ctx, "/run/vm/qmp.sock", qmp.Observer{}) // the socket its Start bound
defer m.Close()                                                 // the machine runs on
st, err := m.Status(ctx)                                        // machine.Running, machine.PoweredOff, ...
step, err := machine.StopQEMU(ctx, m, exited, kill)             // Process.Stop's steps, bounded by machine.StopWait
```

`PressureWatch.Adopt` watches the pressure of such a machine ([Pressure](machine.md#pressure)).

## Boot, pause and run

| Feature | Turn it on with | Explained | Used by |
|---|---|---|---|
| Bind the disks and boot the guest cold | `QEMU.Boot` | [Starting and ending one](machine.md#starting-and-ending-one) | spin |
| Stop the guest's vCPUs, and run them again | `QEMU.Pause`, `QEMU.Continue` | [Driving a running machine](machine.md#driving-a-running-machine) | spin |
| Read QEMU's run state | `QEMU.Status`, `Status` | [Driving a running machine](machine.md#driving-a-running-machine) | spin |

## Disks

| Feature | Turn it on with | Explained | Used by |
|---|---|---|---|
| Give the machine places that disks are bound to at `QEMU.Boot` or `QEMU.Resume` | `Spec.Places`, `Place{Serial, Readonly}` | go doc | spin |
| Open a disk and the images under it, each checked | `OpenDisk`, `DiskPath{Serial, Readonly, Path, Format, Under}`, `Disk.Close` | [Opening a disk](machine.md#opening-a-disk) | spin |
| Read the images that were opened, such as the size of the top one | `Disk.Images`, `Image.Size` | go doc | spin |
| Make a disk from descriptors the caller opened | `Disk{Serial, Images, Readonly}`, `Image{File, Format}` | go doc | spin's tests |
| Lock the top image, so that another process can tell it is in use | `Disk.Locking` | go doc | spin's tests |
| Attach and detach disks while the guest runs | `Spec.HotplugDisks`, `QEMU.AttachDisk`, `QEMU.DetachDisk` | [What is load-bearing](machine.md#what-is-load-bearing-and-invisible-from-outside) | spin |
| Limit a disk's bytes a second | `QEMU.SetDiskLimit`, `QEMU.DiskLimit`, `DiskLimit{ReadBytes, WriteBytes}` | [Actuators](machine.md#actuators) | spin |
| Limit a disk's write requests a second | `DiskLimit.Writes` | [Actuators](machine.md#actuators) | probes |
| Limit a disk's read requests a second | `DiskLimit.Reads` | [Actuators](machine.md#actuators) | nobody yet |
| Read what each disk read and wrote | `QEMU.DiskUsage`, `DiskUsage{Device, Read, Written}`, `QEMU.DiskDevice` | [Pressure](machine.md#pressure) | spin |
| Read each disk's requests and flushes | `DiskUsage{Reads, Writes, Flushes}` | go doc | nobody yet |

## Network

| Feature | Turn it on with | Explained | Used by |
|---|---|---|---|
| Put a NIC on a TAP the caller opened, with its MAC and the guest's largest MTU | `Spec.NICs`, `NIC{TapFD, MAC, MTU}` | go doc | spin |
| Give a guest a network without root | `NIC.Passt`, `Release.Passt` | [A network without root](machine.md#a-network-without-root) | `spin-machine boot --net`, probes |
| Let passt make its user namespace under AppArmor | `PasstAppArmor`, `PasstProfileName` | [A network without root](machine.md#a-network-without-root) | `spin-machine apparmor`, probes |
| Know the addresses of a guest on passt | `PasstGuestAddr`, `PasstGateway`, `PasstDNS` | [A network without root](machine.md#a-network-without-root) | nobody yet |

## vCPUs and memory while the guest runs

| Feature | Turn it on with | Explained | Used by |
|---|---|---|---|
| Set the vCPUs at boot, and the ceiling they may grow to | `Spec{BootCPUs, MaxCPUs}` | go doc | spin |
| Add and remove vCPUs | `QEMU.SetCPUs`, `QEMU.CPUs` | [Actuators](machine.md#actuators) | spin |
| Find the host thread of each vCPU | `QEMU.VCPUThreads` | go doc | spin's tests |
| Set the memory at boot, and the ceiling it may grow to | `Spec.Memory`, `Memory{BaseMB, CeilingMB}` | [How a guest's memory grows and shrinks](memory-and-disk.md#how-a-guests-memory-grows-and-shrinks) | spin |
| Grow and shrink the memory | `QEMU.SetMemory`, `QEMU.Memory`, `MemorySize` | [Actuators](machine.md#actuators) | spin |
| Read what the guest says of its own memory | `QEMU.GuestMemory`, `GuestMemory`, `ErrNoGuestStats` | [Driving a running machine](machine.md#driving-a-running-machine) | spin |

## TPM and measured boot

| Feature | Turn it on with | Explained | Used by |
|---|---|---|---|
| Give the machine a TPM 2.0 whose state the workspace keeps | `Spec.TPM`, `TPM{SWTPM, State}`, `Release.SWTPM` | [A TPM](machine.md#a-tpm) | spin |
| Run swtpm as another user, or in its own root or cgroup | `StartOptions.TPMCmd` | [A TPM](machine.md#a-tpm) | spin |
| Have the firmware measure the kernel and the initrd | `TPM{Kernel, Initrd}`, `FileSHA256` | [A TPM](machine.md#a-tpm) | spin |
| Hash a kernel or an initrd again only when it changed, in one process | `Kept`, `Kept.SHA256` | go doc | spin |
| Keep such a digest on disk | `DigestFile`, `FileDigest.Of` | go doc | `spin-machine boot --tpm` |
| Ask whether a digest is worth keeping | `FileDigest.Keep` | go doc | spin's tests |
| Compute the PCRs a machine boots to | `Spec.PCRs`, `PCRBank{Name, Hash}` | [A TPM](machine.md#a-tpm) | spin |
| List the PCR banks that swtpm makes active | `PCRBanks` | go doc | `spin-machine pcrs` |
| List what the firmware measures, as its event log records it | `Spec.TPMEvents`, `TPMEvent` | [A TPM](machine.md#a-tpm) | spin's tests, probes |
| Name the types of those events | `EvIPL`, `EvEventTag` | go doc | nobody yet |
| Name the TPM device that QEMU must have | `TPMDevice` | go doc | `spin-machine-dev verify` |

## Checkpoint and resume

| Feature | Turn it on with | Explained | Used by |
|---|---|---|---|
| Save a running machine, sealing its disks while the guest is stopped | `QEMU.Checkpoint`, `SaveOptions`, `Saved{Format, From, Added, Length}`, `Cost` | [Writing a checkpoint's state](memory-and-disk.md#writing-a-checkpoints-state) | spin |
| Give a checkpointed machine its disks back, and leave it stopped | `QEMU.Hold` | [Driving a running machine](machine.md#driving-a-running-machine) | spin |
| Start a machine held for a checkpoint, and load one into it | `Spec.Restore`, `QEMU.Resume`, `LoadOptions` | [Moving a VM](migration.md) | spin |
| Learn when the state file is no longer read | `QEMU.Loaded` | go doc | spin |
| Read the state of a save or a load, such as a fast load still reading | `QEMU.Migration`, `Migration.Status`, `MigrationStatus` | [Driving a running machine](machine.md#driving-a-running-machine) | spin |
| Read why a migration failed, its times and its bytes | `Migration{ErrorDesc, Downtime, TotalTime, RAM}` | go doc | nobody yet |
| Choose how many threads save or load the memory | `SaveOptions.Channels`, `LoadOptions.Channels`, `DefaultChannels` | [Writing a checkpoint's state](memory-and-disk.md#writing-a-checkpoints-state) | `spin-machine save --channels`, `restore --channels`, lab |
| Read the state into the page cache while QEMU starts | `ReadAhead` | go doc | `spin-machine restore` |
| Name the format of a state | `FormatMappedRAM` | [Moving a VM](migration.md) | spin |
| Name the format from before mapped-ram | `FormatStream` | [Moving a VM](migration.md) | spin's tests, lab |

### Phases

| Feature | Turn it on with | Explained | Used by |
|---|---|---|---|
| Be told each step of a checkpoint or a resume as it happens | `SaveOptions.Phases`, `LoadOptions.Phases`, `Phase`, `GuestStopped`, `Sealed`, `SaveCompleted`, `GuestRunning`, `StateLoaded` | [Phases](machine.md#phases) | spin |
| Follow how much RAM a save has written | `RAMWritten` | [Phases](machine.md#phases) | `spin-machine save`, spin's tests |
| See a save or a load begin, and the disks taken back | `SaveStarted`, `LoadStarted`, `GuestHeld` | [Phases](machine.md#phases) | spin's tests |
| Read the save's cost and the loaded bytes from the step | `SaveCompleted.Cost`, `StateLoaded.Bytes` | [Phases](machine.md#phases) | nobody yet |

## The record, and the CPU across hosts

| Feature | Turn it on with | Explained | Used by |
|---|---|---|---|
| Read a host's record once, from a machine started for it | `ReadTarget`, `Target{VMM, Formats, CPU, Hardware}`, `Hardware` | [The record](machine.md#the-record) | spin |
| Read the record of a running machine | `QEMU.Target` | [The record](machine.md#the-record) | spin |
| Decide whether a checkpoint resumes here, with every difference named | `CanResume`, `Refusal`, `Difference{Part, Checkpoint, Here}` | [What a failed resume says](machine.md#what-a-failed-resume-says) | spin |
| Tell a host that has an older QEMU from a machine that changed | `Difference.Rule`, `Rule` | go doc | nobody yet |
| Read the CPU that the guest is shown | `QEMU.CPU`, `CPU{Vendor, Model, Features, Properties}` | [The CPU decides](migration.md#the-cpu-decides-whether-a-vm-can-move-at-all) | `spin-machine cpu`. spin reads it from `Target.CPU` |
| Keep the host's CPU model and hide what some host of a pool lacks | `Unshared`, `Spec.CPUWithout` | [The CPU decides](migration.md#the-cpu-decides-whether-a-vm-can-move-at-all) | spin |
| Show a named CPU model in place of the host's | `Spec.CPU` | [The CPU decides](migration.md#the-cpu-decides-whether-a-vm-can-move-at-all) | `spin-machine boot --cpu`, lab |
| Choose the newest named model that every host runs | `QEMU.CPUModels`, `CPUModel{Name, Features}`, `Baseline` | [The CPU decides](migration.md#the-cpu-decides-whether-a-vm-can-move-at-all) | `spin-machine-dev lab tree --cpu baseline`. `spin-machine cpu` lists the models |

Each host of a pool reports `Target.CPU` from a machine started without `Spec.CPUWithout`:

```go
without, err := machine.Unshared(cpus) // an error when no list of features makes the hosts alike
spec.CPUWithout = without              // in the Spec of every machine of the pool
```

## Pressure and usage

| Feature | Turn it on with | Explained | Used by |
|---|---|---|---|
| Be told when a machine is short of CPU, memory or IO | `ListenPressure`, `PressureListener.Watch`, `PressureListener.Close`, `StartOptions.Pressure`, `Pressure` | [Pressure](machine.md#pressure) | spin |
| Watch a machine that another process started | `PressureWatch.Adopt`, `AdoptedWatch.Close` | [Pressure](machine.md#pressure) | spin |
| Tell what the machine waits for, which limit holds it, and what went wrong | `Stall`, `Resource`, `Vantage`, `Limited`, `Limit`, `OOMKill`, `SlowCommand`, `GuestLost`, `ErrGuestTooFast` | [Pressure](machine.md#pressure) | spin |
| Read what set a report off | `Stall{Threshold, Window}`, `Limited.Events`, `SlowCommand{Took, Baseline}` | [Pressure](machine.md#pressure) | nobody yet |
| Name the vsock port that the guests' senders dial | `PressurePort` | [Pressure](machine.md#pressure) | spin's tests |
| Read what a machine used of the host | `Process.Usage`, `Usage{CPU, Memory, IO}`, `CPUUsage{Used, Throttled, Stalled}`, `MemoryUsage{Current, Stalled}`, `IOUsage{Read, Written, Stalled}` | [Pressure](machine.md#pressure) | spin |
| Read the cgroup's other counters | `CPUUsage.Throttles`, `MemoryUsage{Anon, File, Dirty, Writeback, High, Max, OOMs, OOMKills}`, `IOUsage{Reads, Writes}` | [Pressure](machine.md#pressure) | nobody yet |

## Drive QEMU by hand

`package qmp` is the client under `QEMU`. A caller sends the commands that the package defines and
cannot define its own.

| Feature | Turn it on with | Explained | Used by |
|---|---|---|---|
| Connect to a monitor, over a transport the caller writes | `qmp.New`, `qmp.Client.Close`, `qmp.Conn`, `qmp.File` | go doc | spin |
| Connect over a monitor's Unix socket | `qmp.Unix` | go doc | lab, probes, machine |
| Send a command, and tell QEMU's refusal from a lost connection | `qmp.Do`, `qmp.Command`, `qmp.None`, `qmp.Error`, `qmp.ErrClosed` | go doc | spin |
| Time each command, and see each event | `qmp.Observer{Command, Event}`, `qmp.Event{Name, Data}` | go doc | spin |
| Count events by a name that QEMU cannot invent | `qmp.Event.Defined` | go doc | nobody yet |
| Read the name of a command or of an event type | `qmp.Command.Name`, `qmp.EventType.Name` | go doc | nobody yet |
| Wait for an event, or read the last one | `qmp.Expect`, `qmp.Expected.Wait`, `qmp.Expected.Stop`, `qmp.Last`, `qmp.EventType` | go doc | machine. No `qmp.EventType` is exported for a caller outside this repository to pass |
| Learn that the connection ended, and QEMU's version | `qmp.Client.Done`, `qmp.Client.Version`, `qmp.Version` | go doc | machine |
| Learn why the connection ended | `qmp.Client.Err`, `qmp.ErrLineTooLong` | go doc | nobody yet |
| Stop the vCPUs, and run them | `qmp.Stop`, `qmp.Cont` | go doc | spin |
| Hand QEMU descriptors, list them and take them back | `qmp.AddFD`, `qmp.AddFDArgs{File, Set, Opaque}`, `qmp.FDInfo.Path`, `qmp.QueryFDSets`, `qmp.FDSet`, `qmp.FDSetOf`, `qmp.RemoveFD`, `qmp.RemoveFDArgs{Set, FD}` | go doc | spin |
| Add a block node, change it and delete it | `qmp.BlockdevAdd`, `qmp.BlockNode`, `qmp.BlockdevReopen`, `qmp.BlockdevReopenArgs{Options}`, `qmp.BlockdevDel`, `qmp.BlockdevDelArgs{NodeName}` | go doc | spin |
| Open a file as a node | `qmp.FileNode{NodeName, Filename, AIO, Discard, ReadOnly, Locking}` | go doc | spin |
| Drop the file from the host's page cache after a migration | `qmp.FileNode.DropCache` | go doc | nobody yet |
| Read a qcow2 image over a node | `qmp.Qcow2Node{NodeName, File, ReadOnly, Discard, Backing}` | go doc | spin |
| Name the node under another, define it in place, or have none | `qmp.Ref`, `qmp.NodeRef`, `qmp.Inline`, `qmp.NoBacking` | go doc | spin |
| Read a raw image over a node, or put a throttle filter over one | `qmp.RawNode{NodeName, File, ReadOnly, Discard}`, `qmp.ThrottleNode{NodeName, File, ThrottleGroup, ReadOnly, Discard}` | go doc | machine |
| Put an overlay over a node | `qmp.BlockdevSnapshot`, `qmp.BlockdevSnapshotArgs{Node, Overlay}` | go doc | spin |
| Rewrite the backing file that an image's header names | `qmp.ChangeBackingFile`, `qmp.ChangeBackingFileArgs{Device, ImageNodeName, BackingFile}` | go doc | spin |
| List the devices and the nodes | `qmp.QueryBlock`, `qmp.BlockInfo`, `qmp.QueryNamedBlockNodes`, `qmp.QueryNamedBlockNodesArgs{Flat}`, `qmp.BlockNodeInfo`, `qmp.ImageInfo` | go doc | spin |
| Tell whether a node is this QEMU's to use | `qmp.BlockNodeInfo.Active` | go doc | nobody yet |

```go
conn, err := net.Dial("unix", "/run/vm/qmp2.sock") // a monitor of its own: each serves one client
c, err := qmp.New(ctx, qmp.Unix(conn.(*net.UnixConn)), qmp.Observer{})
defer c.Close()                                    // the machine runs on
nodes, err := qmp.Do(ctx, c, qmp.QueryNamedBlockNodes, qmp.QueryNamedBlockNodesArgs{Flat: true})
var refused *qmp.Error                             // errors.As: QEMU answered, and refused
```

## The spin-machine command

`spin-machine COMMAND -h` lists every flag. The commands after `pcrs` act on a running machine
through `--qmp SOCKET`, except `apparmor`.

| Command | What it does | Flags that matter | Used by |
|---|---|---|---|
| `boot` | Starts a machine, and waits for it to end | `--release DIR`. `--held` and `--restore` leave it for `start` and `restore`. `--net`, `--tpm DIR`, `--lockdown`, `--profile` and `--hotplug-disks` turn on the features above | lab, `spin-machine-dev shell` |
| `boot --spec FILE` | Boots a `Spec` that another program wrote as JSON | `--tap` names its NIC's TAP, and `--extension SERIAL=PATH` attaches a read-only disk before the boot | lab, for spin's machine |
| `args` | Prints QEMU's command line | `boot`'s flags | lab |
| `pcrs` | Prints the PCRs that a machine with a TPM boots to | `boot`'s flags | lab, and shirudo's operator ([A TPM](machine.md#a-tpm)) |
| `start` | Boots a machine that `boot --held` started | `--disk` | lab |
| `save` | Checkpoints a machine and ends it | `--to FILE`, `--channels` | lab |
| `restore` | Loads a checkpoint into a machine that `boot --restore` started | `--from FILE`, `--target FILE`, `--channels`. `--extension SERIAL=PATH` gives back a read-only disk that was attached when it was saved | lab |
| `attach`, `detach` | Give a running machine a disk, and take it back | `--disk`, `--disk-serial` | a person, no tool |
| `memory` | Grows or shrinks a machine, and waits for it | `--to MIB` | lab |
| `cpu` | Prints the CPU that the guest is shown, and the named models the host runs | | a person, no tool |
| `target` | Prints the machine's record as JSON, for `restore --target` | | lab |
| `apparmor` | Prints the AppArmor profile for the release's passt | `--release DIR` | probes ([A network without root](machine.md#a-network-without-root)) |
