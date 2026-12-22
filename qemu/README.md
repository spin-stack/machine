# QEMU

One build, **statically linked**, against musl on Alpine. `spin-machine-dev build qemu` builds it from
source (tens of minutes). `spin-machine-dev fetch qemu` unpacks the published build of the pinned
version (seconds). `devices.mak` is the device allowlist, and `patches/` holds the changes this
tree makes to QEMU's source, applied in name order with no fuzz (`source.sh`). They are made
as the kernel's are (`kernel/README.md`, "Changing it").

## The patches

Each patch has one test that fails when it is lost, or rebased into applying and doing nothing:
it still builds and starts every machine, so nothing else would. `verify args` asks the TCG
binary with no guest (`TestEachQEMUPatchDoesItsJob`, every push against the published QEMU in
ci.yml and every QEMU parts.yml builds). `boot:patches` asks a guest of spin's shape what only a
guest sees (`patches_test.go`, compat.yml on every change that reaches the machine, QEMU or the
kernel). None is in QEMU 11.2.0, the tree they apply to without fuzz, and none has been
posted upstream.

| Patch | What and why | Earns | Held by |
|---|---|---|---|
| 0001 | Device creation and the machine-done notifiers in one memory transaction: 283 of a start's 438 flat view rebuilds gone | restored +11.7 [+0.9, +19.3], cold within noise (lab 44993254745) | `verify args`: the flat views built from QEMU's start to its first answer, at spin's shape |
| 0002 | virtio-scsi `max_target`, which the machine sets to its hotplug disks less one, so the guest scans 16 targets and not 256; a disk beyond it is refused | cold −8.9 [−15.5, −0.9] (lab 44788216590) | the build (`-device virtio-scsi-pci,help`); `verify args`: a disk beyond max_target refused; `boot:patches`: the guest's SCSI host refuses a scan of target 16 |
| 0003 | The migration capability `x-defer-disk-flush`: from a checkpoint's stop until the guest runs, QEMU's own flushes stop at the page cache. The stop starts the deferral itself, after its drain, when its run state is `finish-migrate`; a CPR mode never defers (#488, #501) | the busy-disk stop −22.0 [−29.2, −15.8] (lab 44962720682, `docs/memory-and-disk.md`, "A busy host disk") | `verify qemu` (the capability in the schema); `verify args`: a save's stop submits a flush to the host's disk without the capability and none with it |
| 0004 | `query-blockstats` `x-flat`: a device's counters without its backing chain | DiskUsage's main-loop time 293 → 96 µs, −197 [−202, −181] (lab 44973302743) | `verify qemu` (the member); `verify args`: no `parent` or `backing` under x-flat, both without |
| 0005 | A machine made for an incoming migration writes its TSC only from the migration, so KVM takes the checkpoint's TSC as given (#452) | correctness: without it a guest saved with a timer due sleeps until its old TSC deadline, the restored p95 539-548 ms (lab 44987412171) | `boot:patches`: a guest restored 650 ms ahead of its new vCPU's TSC goes no more than 200 ms without a line (#472) |
| 0006 | x86 CPUs get `x-legacy-cpuid2-cache`. Off, a legacy cache model under `x-consistent-cache=off` (host's and max's) describes in leaf 2 the caches leaf 4 does, and not `legacy_intel_cpuid2_cache_info`. Default on, QEMU's behaviour (#586) | correctness: glibc read a 2 MiB 8-way L2 from leaf 2 where leaf 4 and the guest's kernel said 4 MiB 16-way (lab 45100482399) | the build (`-device max-x86_64-cpu,help`); `boot:patches`, once the machine sets it off: glibc's L2 is the kernel's |
| 0008 | A 64-bit ELF kernel with `XEN_ELFNOTE_PHYS32_RELOC`, which Linux emits under `CONFIG_PVH` since 6.12 (Jason Andryuk), is loaded at a random multiple of the note's alignment below the initrd and the ACPI data, its entry moved with it, from `qemu_guest_getrandom`: the physical base a bzImage's decompressor chose before (#645). Xen's toolstack honours the note. QEMU's tree and history name it nowhere (the qemu/qemu mirror's code and commit search, 2026-11-23); qemu-devel's archives could not be searched that day (lore and lists.gnu.org refused, patchew timed out) | with kernel 0014-0020, cold −16.8 [−20.9, −13.0] (lab 45219785493, `docs/boot-time.md`) | `boot:kaslr`: the physical "Kernel code" takes more than one value across ten boots |
| 0009 | A machine's first reset copies an ELF kernel's segments (the PVH vmlinux, 37.4 MB of data) into guest RAM in a thread beside the main loop, waited for before the vCPUs start, a migration's setup, the next reset and QEMU's exit. A machine made for an incoming migration copies nothing at reset, as before (#698) | cold −8.6 [−11.0, −4.0], restored −0.1 [−1.1, +0.7] (labs 45260098299, 45260694485) | the build: a held TCG machine with its threads named shows `rom-copy` while it copies a 256 MiB stub ELF |
| 0010 | `-userfaultfd PATH`: the device postcopy makes its userfaultfds from is opened through `qemu_open`, so `/dev/fdset/N` works, opened for each userfaultfd and closed once it is made. `machine.QEMU.Resume` hands a fast load the descriptor it opened with `add-fd` and takes it back with `remove-fd` before it returns, so QEMU holds the device only while that load starts, and a load in full is never handed it (#789). A QEMU run as a user of its own loads fast with `/dev/userfaultfd` root's 0600 and `vm.unprivileged_userfaultfd` 0, and no other process on the host is granted either (spin-stack/spin#1711). Upstream has no way to hand QEMU the device (qemu-devel's 2023 `/dev/userfaultfd` series opens it by path) | correctness: a fast load without granting userfaultfd to the host | the build: postcopy-ram on a held TCG restore handed /dev/null for the device is refused with ENOTTY, which neither the device by path nor the system call answers, and asked again once the set is removed finds none (ENOENT); `boot:fastload`: a QEMU run as nobody loads a 1.7 GiB state fast with the device open to root alone and the sysctl 0 |
| 0011 | A fast load's fault thread and eager thread place pages without allocating: each page is read with `qio_channel_pread`, where `qemu_get_buffer_at` allocated an iovec in `qio_channel_preadv_all_eof`, and a faulting page is placed without adding it to `page_requested`, a GTree, which is for pages asked of a source. musl's malloc has one lock for every thread. io_uring runs a read that missed the host's page cache again from task work on QEMU's main thread, the disks' submitter, at whatever instruction that thread had reached, malloc's included, and the read's copy into a guest page not placed yet waits for the fault thread. The fault thread waited for malloc's lock, the guest's vCPUs for pages nobody placed, and the monitors answered nothing (spin-stack/spin#1747). postcopy-blocktime no longer counts a fast load's faults, as its accounting allocates too | correctness: without it, each of three runs of `boot:fastload-reads` stopped at its first load (labs 46015140066, 46016828489, 46016833115) and spin's suspend and resume loop stopped at 8 of 608 fast loads (kvm.yml 46004238975, 46014308166, 46018501292); with it, 35 of 35 lane loads (labs 46015145265, 46016838150, 46019688290, compat 46019149732) and 299 of 299 loop loads (kvm.yml 46018501292) read to their end. restore-first within noise (lab 46014684857) | `boot:fastload-reads` (compat.yml, five loads): a guest reading its disk through fast loads made long and cold (QEMU's reads through io.max, the disk dropped from the host's cache every 100 ms, query-blockstats meanwhile) reads on, and its state is read to its end every time |
| 0012 | tpm-crb's command buffer is a page of its own at 0xFED41000, which KVM maps, named in the control area and in a second `_CRS` resource of the DSDT; its size stays 0xF80. At 0x80 in the registers' page it had no memory slot, and each 4-byte store of a command was a full exit, 14,002 a boot on the shirudo machine (#851). Its RAM block is renamed `tpm-crb-buffer`, so a migration across the two layouts is refused, and a machine with a TPM refuses a checkpoint from before (`ram tpm-crb-cmd`) | the shirudo machine's cold −350.8 [−377.0, −314.7], 1730 to 1379 ms (lab 46274812245), and −193.9 [−207.9, −181.9] with shirudo 88f9888 (lab 46276747177); its time in `tpm_transmit` 537 to 239 ms a boot (lab 46274837561), `memcpy_toio`'s exits 14,002 to 0 (lab 46274837821); restored within noise (labs 46274837838, 46276747157) | the build: a held TCG machine with the swtpm it built maps a page of RAM at 0xFED41000 and nothing of the buffer at 0x80, and its control area names 0xFED41000; `boot:record`: a machine with a TPM is refused by one without, by `ram tpm-crb-buffer` |
| 0013 | tpm-crb's START write hands the command to the thread pool as before, then waits up to 1 ms, BQL held, for the worker: a command swtpm answers within it completes before the write returns, so the guest's first status read finds it done and the guest does not sleep; a slower one, or a TPM that does not answer, completes on the main loop as before. The thread pool makes a missing worker from the main loop, so the first command after 10 s idle waits out the bound (#860) | the shirudo machine's cold −13.3 [−19.9, −6.7], p50 915 to 901 ms (lab 47234042415, 60 a side); restored within noise (lab 47234045520); a boot's 326 commands slept in `tpm_transmit` 23 times instead of 326, 133.8 to 87.5 ms there (ledger with the TPM kprobes, lab 47234050891) | the build: under qtest, with the swtpm it built, short TPM2_GetRandom commands are done when the write that started them returns, and with swtpm stopped the write returns and the command completes once it runs |
| 0014 | KVM's memory slot updates queue from board init until the machine is built and reset, then go to KVM at once; a range added and removed in between never reaches it. A start of spin's shape made 24 updates, 8 of them undone before the guest ran (the board's low RAM, the open high SMRAM alias, the SMRAM address space's first map, the first reset's PAM split), each a wait on the VM's SRCU, up to 2.8 ms apart from the others; now 16 slots are created back to back and none removed (#1148) | `qemu_start` −3.3 [−3.9, −1.0] (ledger, lab 50263273046, 20 a side); cold −7.1 [−11.5, −1.4] (lab 50263277869, 40 a side); restored evicted within noise, cached −3.7 [−4.8, −1.7] (lab 50264277198); `boot:record` passes (lab 50264285599) | `boot:patches`: the slots QEMU gives KVM before it answers are all created and none removed |
| 0015 | The zeroed vnet header `qemu_deliver_packet_iov` puts before a raw packet is as long as the longest a client can have, 24 bytes with the tunnel offloads, where it was 20 and the tap was given 4 bytes of QEMU's stack after it (#1258) | correctness: without it, AddressSanitizer stops QEMU when a machine with a NIC on a tap is restored (Sanitize run of #1254, 2026-12-22) | `sanitize.yml`: the first login's restores, on a machine with a NIC on a tap, end with no report |

`docs/boot-time.md`, "What the machine carries", says what each earns among everything else the
machine carries. The qemu entry of `versions.yaml` says what a bump runs.

## Under the sanitizers

`sanitize.yml` runs the patches under AddressSanitizer and UndefinedBehaviorSanitizer (#653). It
runs on a change to anything QEMU is built from (`qemu/` and its pins, `--part qemu`) or to what
builds and reads the sanitized QEMU, and weekly. `spin-machine-dev patched sanitized` builds the patched tree with the Dockerfile's own
`QEMU_FLAGS`, less what the sanitizers cannot take (`--static`, LTO, strip, fortify; each is
named with its reason in `internal/patched/sanitized.go`). It is linked dynamically against the
runner's libraries, since neither runtime links into a static musl binary. Nothing ships it.
The `boots` job, on the KVM fleet, makes it the QEMU of the newest release's tree, with the
release's firmware, and runs `boot:record`, `boot:patches`, `boot:checkpoint-pause` (three saves
each), `lab compat` and three boots and restores of `ssh-first` and `restore-first`. Between them
these reach every patch: 0002's scan past `max_target`, 0003's deferred flush, 0005's TSC on
every restore, and 0001 and 0006 on every start. The `fuzz` job runs QEMU's own
`generic-fuzz` (`docs/devel/testing/fuzzing.rst`) over a virtio-scsi controller with 0002's
`max_target=15` and a disk at target 3. It runs five minutes on a change and thirty on the
weekly run, built under both sanitizers with versions.yaml's clang (`llvm`), which `patched fuzzer`
fetches by its pin (`task qemu-fuzz`).

Every sanitized process logs its start and its reports under `_output/patched/qemu/sanitizer`.
`spin-machine-dev patched reports` fails on any report. It names the patches whose touched file
holds the report's innermost frame in one, and whether the line is one they added; a report with
no such frame is upstream's. It also fails on logs that record no process. The weekly run opens
an issue for each report, once a kind and place. No fuzzer reaches 0005. Its code runs only under
KVM, which libFuzzer's qtest accelerator does not use, and upstream has no migration-stream
fuzzer. That is #677.

## Static

A dynamically linked QEMU is not one artefact. It is an artefact plus the libraries it was
compiled against. Extracted onto a host with different ones it dies at start-up
(`liburing.so.2: cannot open shared object file`), so a release had to ship either a
container to run it in or the loader and the libraries beside it, and a consumer had to know
which. Static ends the question: the binary runs wherever the kernel does. musl rather than
glibc, because glibc links statically but badly: anything that resolves a user or host name
still wants to `dlopen` an NSS module, and a static binary cannot.

Measured before adopting it, same host and machine line: process start to a QMP `quit`,
**44 ms glibc against 43 ms musl** over five runs. Not measured: a long-running guest under
load, where musl's smaller default thread stack differs from glibc's.

musl's allocator is not QEMU's: QEMU is linked with jemalloc (`--enable-malloc=jemalloc`).
mallocng has one lock for every thread and gives memory back a page group at a time, and QEMU's
start spent ~2.3 of its main thread's 17 ms of CPU in it (#669). Against the same build with
musl's, on the bench in spin's shape (2026-11-27, #830): the first login **−8.6 ms [−11.0, −6.6]**
at 150 a side (lab 46040582036), a restore's login −3.4 [−6.9, −0.4] with its state evicted (lab
46040587126), and QEMU's RSS +6.8 MiB. mimalloc gained less for more memory and was rejected. A
static link takes whichever malloc it reaches first without a word, so the build asks each
binary for jemalloc's statistics.

The build makes two binaries: one for KVM alone, and a TCG one for runners with no `/dev/kvm`.
A host serving tenants must fail at start-up rather than run a tenant's VM ~17 times slower
(TCG's first login, 7.6 s against 455 ms, lab 44848049631, 2026-11-21). The build asserts both halves, since neither is visible in a file listing.

`--enable-tools` ships `qemu-img`, which is not a convenience: a container's writable layer
is a qcow2 overlay created by running it, so a release with the emulator and without it
cannot give a container anywhere to write. `qemu-nbd` comes out of the same flag and is
deliberately not shipped. It exports a disk over NBD, which nothing here does.

**A vmlinux through PVH, through qboot.** QEMU loads the ELF kernel's segments itself, at a
random physical base (0008), and qboot enters it through `pvh.bin`; the kernel moves its own
virtual base (`kernel/README.md`, "KASLR with no decompressor", #645). From 2026-11-19 to #645 the
machine booted a bzImage, through `linuxboot_dma.bin`, because its decompressor was the only thing
that randomized the kernel; it still boots one for a release from then. Before 2026-11-19 it
entered a vmlinux through PVH that could not move, at the same address every boot. There is no bootloader and no UEFI: the same guest under UEFI + Secure Boot was measured
at +356 ms and rejected, before this repository existed (the number came with it, 2afac47,
2026-09-07, and no run of it is kept). The BIOS is qboot, patched and built here as
[qboot/README.md](qboot/README.md) describes, with SeaBIOS shipped as the fallback.
