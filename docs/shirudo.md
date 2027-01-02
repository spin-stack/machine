# shirudo on a machine of the release

A release carries shirudo in two halves, both built from the commit the kernel's shirudo hooks come
from (versions.yaml, `shirudo`; kernel/README.md, "shirudo's hooks"):

- **The guest half**, `usr/share/spin-stack/guest/shirudo` in the main tarball. It is the static
  binary a shirudo machine runs, from its initrd and from its dm-verity runtime image.
- **The objects an installation signs**, `usr/share/spin-stack/shirudo/objects/` in the main
  tarball, unsigned: `spin-seal.o`, spin's seal (its egress seal and its guard) from
  `seal/bpf/seal.bpf.c`; `af-alg-block.o` and `af-alg-block-observe.o`, both from
  `seal/bpf/af-alg-block.bpf.c`; and `kernel-obs.o`, shirudo's. `shirudo/objects.json` beside
  them is the release's record of what an installation's control plane may sign: each object's
  upatch name, its path under `usr/share/spin-stack` and its sha256, written by `spin-machine-dev
  release` from the files it packs (spin-stack/spin#2043). See "The objects".
- **The signing subset**, `usr/share/spin-stack/shirudo/libexec/` in the main tarball:
  `shirudo-build`, and `gen-image/` beside it with `shirudo-gen-image`, `shirudo-gen-runtime`,
  `shirudo-gen-verity`, `common.sh` and the `runtime-service*.conf.in` they read, the operator
  half's own, copied to `shirudo/libexec` by the shirudo part. It is the layout `shirudo-build` looks for its gen tools in, regular files only
  because spin's install drops links, and no clang: an installation's control plane signs the
  objects and makes the config and runtime images with it, and compiles nothing. `readelf`,
  `llvm-strip`, `veritysetup` and `mkfs.ext4` come from the control plane's image (spin-stack/ami#257).
  See "Signing as the control plane does".
- **The root's units**, `usr/share/spin-stack/shirudo/units/` in the main tarball: `shirudo.service`
  and `shirudo-handover.service`, the pinned commit's `systemd/*.in`. spin's control plane publishes these
  in the `shirudo` extension and keeps no copies of its own (#905). The build refuses one that is
  missing, keeps a placeholder, or does not run `/run/shirudo/runtime/usr/bin/shirudo`, the runtime
  image's: started from the root file system, shirudo has no runtime authority.
- **The operator half**, `usr/share/spin-stack/shirudo-operator/` in the second tarball,
  `spin-machine-VERSION-linux-x86_64.shirudo-operator.tar.gz`. It makes what a shirudo machine boots
  with around the guest half: the operator's key, the signed config image, the dm-verity runtime
  image, signed upatches and the systemd initrd. With both halves, a shirudo machine needs nothing
  beyond the release: no Go, no Docker and no build of shirudo (#800).

## The operator half

| path under `shirudo-operator/` | |
|---|---|
| `install` | run as root in a guest of the release: installs `debs/` offline and links the paths below into `/usr/local` |
| `libexec/shirudo/shirudo-build` | static, linked as `guest/shirudo` is. It signs images and upatches, and compiles upatches |
| `libexec/shirudo/llvm/` | LLVM's own clang and `llvm-objcopy` (`llvm-strip`) of the release `guest/shirudo` is compiled with (versions.yaml, `llvm`), stripped, and clang's headers |
| `libexec/shirudo/gen-image/`, `libexec/shirudo/gen-initrd/` | shirudo's `shirudo-gen-image`, `-verity`, `-runtime` and `-initrd`, and its dracut module |
| `share/shirudo/` | the BPF headers, the `vmlinux.h` of the release's kernel, the systemd units (`*.in`) and shirudo's `upatches/`, `kernel-obs` among them |
| `debs/` | the Ubuntu packages the guest's image lacks for this, as a flat apt repository: dracut, cryptsetup's `veritysetup`, binutils' `readelf` and LLVM's `llvm-strip`, as the control plane's image has them (spin-stack/ami#259), `zstd`, `cpio`, and python3 for `kernel-obs`'s generator. Not tpm2-tools ("The initrd") |
| `licenses.txt` | the licences of what `shirudo-build` links, and LLVM's. Each package's own is inside its `.deb` |

The layout is shirudo's own `make install-operator` layout under `/usr/local`. That is where
`guest/shirudo` looks for `shirudo-build`, and where `shirudo-build` looks for its clang, headers and
`vmlinux.h`. `install` links those paths to the tree wherever it is unpacked.

`install` runs in a guest of the release, as root, because the guest's image is the one system
whose packages the operator half is built against. `install` installs the Ubuntu packages from `debs/`
alone, with no network. It refuses any package that would replace one the image has, so the
initrd is made of the image's own systemd (#777). The tree is 303 MB unpacked, clang alone 246 MB
(measured 2026-11-26), which is more than the base image's root has free (116 MB). It goes on a disk of its own,
and so does `/usr`'s share of the packages, as an overlay: LLVM's alone is about 220 MB installed.

## Signing as the control plane does

An installation's control plane makes the keys and the config and runtime images, and signs the
objects, with the main tarball alone (spin-stack/spin#2043). `internal/shirudo/shirudo-operator.sh`
does the same in the operator's guest, after `install`, where the release ships the signing subset:

- as a normal user, `signer`, in a unit with `LimitMEMLOCK=infinity`, as the control plane's unit
  runs (spin-stack/spin#2008). shirudo and `shirudo-build` lock their memory on every run, which the
  default memlock limit (8 MiB) refuses a normal user;
- with `shirudo/libexec`, `shirudo/libexec/gen-image` and `guest/` on its `PATH`, and `/usr/local`,
  the operator half and `ldd` inaccessible to it, so that it reaches no clang and `shirudo-gen-runtime`
  needs no `ldd` for the static `guest/shirudo` (spin-stack/shirudo#11);
- passing each key as the control plane passes it (spin-stack/spin#2047): on descriptor 3 from a
  pipe (`--key-fd 3`), with a key directory that holds `cert.der` alone, where the release's
  `shirudo-build` takes one (spin-stack/shirudo#19);
- signing `shirudo/objects/spin-seal.o` with the seal's key and `af-alg-block.o` with the import
  key of spin-stack/spin#2049. The operator's key vouches for the import key in the config image's
  `keys/trusted/`, and `import.scope` beside it gives it spin's scope (spin-stack/spin#2012,
  spin-stack/shirudo#17): every upatch but `spin-seal`. `boot:shirudo` loads its
  `af-alg-block` and has its `spin-seal` refused for that scope.

The images it makes hold its own files, owned by its uid, not root's. The same user then compiles
and signs the upatches only `boot:shirudo` loads with the operator half's clang, and root makes
the initrd. A release from before the subset is signed as root with the operator half's tools, from
the sources, so that a ladder still makes its machine.

## The objects

The shirudo part compiles each object in a stage of `shirudo/Dockerfile` without a network, with the
operator half's clang and the flags `shirudo-build` compiles an upatch with, against the release
kernel's `vmlinux.h`. That clang is the pinned LLVM's, from its own checked tarball, so nothing
shirudo's Makefile runs can replace it. Verification compiles each object again in the same stage, from
the headers in `_output`, and refuses an object that is not that build, a missing one, and any file in
`shirudo/objects/` it does not compile, the decoders a confidential object carries among them: the
release ships what the directory holds. Neither runs a
file of the operator half on the host: in `release.yml` that host holds the role that signs the
kernel's modules.

clang writes the forward declarations of an object's BTF in the order of their addresses in its heap
(`FixupDerivedTypes` in LLVM's `BTFDebug.cpp`, a map keyed by pointer), so the bytes of `spin-seal.o`
move with the libc and with the length of the paths clang is given. The stage fixes both. The same
command gave a laptop and Ubuntu 26.04 two objects with the same types in another order; in the stage
it gives the object v20261218.06 ships (2026-12-19). Fixing them is not enough for `kernel-obs`:
the kernel places the heap anew for each run, and 8 of 700 runs of one command had another order,
against none of 700 with fixed addresses, which an image build may not ask for (2026-12-25). So the
stage builds each object until three builds are the same bytes and keeps that one.

`spin-seal.o` is one object with both of spin's enforcements in a shirudo workspace, the egress
seal and spin's guard, so that neither loads, upgrades or is unloaded without the other. "What a
shirudo machine gives up" says what each refuses.

`af-alg-block.o` refuses every AF_ALG socket (CVE-2026-31431) and counts what it refused.
`af-alg-block-observe.o` is the same source built with `-DOBSERVE`: it counts the same attempts, refuses
none, and is signed as a upatch that only observes, which `shirudo upatch info` shows. An installation
loads it to see who a refusal would reach before it loads the one that refuses. They are two upatches and
not one with a mode, because guest root may load whatever the installation signed: a signed mode would
turn a refusal off, and a second upatch that only counts takes none away. With both loaded, in either
order, the socket is refused. The kernel asks the upatch loaded last first and stops at a refusal, so the
observer then counts only where it was loaded last.

**What a upatch refused** is in maps that `seal/bpf/refusals.h` lays out, which
`shirudo upatch get <name> --json --show-full` prints with no decoder and without taking anything from
them:

- `refusals`, a hash of 1024 entries: the reason, a C enumerator, and the caller's kernel uid, to how
  many times (`count`), and the first and the last (`first_ns`, `last_ns`) in nanoseconds since the boot,
  with what the guest slept (`bpf_ktime_get_boot_ns`);
- `refusals_lost`, one number: the attempts that found `refusals` full. They are refused all the same,
  and a caller already in it is still counted in its entry.

Every count starts at nothing when the upatch is loaded, so at each boot too.

`kernel-obs` is a confidential object (spin-stack/machine#1265, spin-stack/spin#4129): a workspace
whose policy names it loads it beside the seal to record what runs, connects and resolves. `shirudo`
shows its maps only sealed to the installation's records key, and root in the guest is refused their
ids and pins. The perf events that sample registers or the user stack are refused to root too; a
call chain can still carry eight bytes of shirudo's memory an entry (D9 in shirudo's threat model).
A workspace that names it pays about 9 MiB, whatever its tables hold. It is signed as an upatch that
only observes, so on a cold boot the initrd leaves it for the tree's next sync, after the root has
started, and the first login does not wait for it: 12 ms later in the median of 40 pairs of boots,
95 % CI -314 to 440, for 0.1 s more of the guest's CPU by then (1 vCPU, 2 GiB, 2026-12-25). Until
that sync it records nothing (R32 there). Loaded by hand instead of from the tree, the initrd
restores it and the login waits, 1.5 s in the median. A workspace that does not name it never loads
it. It carries decoders, the Lua the shirudo part copies from the object's own manifests into
`shirudo/objects/decoders/`. `shirudo/objects.json` records, per object, whether it is signed
confidential and the decoders it carries, each by the `source` its manifest names it by and with its
digest; `WriteObjects` writes this, and spin's control plane signs each object with exactly the mark
and decoders it names. The seal is never confidential: spin reads its maps in the clear. A decoder
packed that no object names is refused with the objects, and an older spin, whose objects.json
reader does not know the mark, refuses a release that carries one.

## Running it

Unpack both tarballs into one directory, the operator tarball second. Put
`usr/share/spin-stack/guest` and `usr/share/spin-stack/shirudo-operator` on a disk, for example
an ext4 made by the release's own `bin/mkfs.ext4 -d`. Boot a machine of the release with that disk
attached and mount it in the guest. Then, as root:

```sh
/mnt/spin-stack/shirudo-operator/install
shirudo genkey --keys-dir=keys
shirudo-gen-image ...; shirudo-gen-runtime --binary /mnt/spin-stack/guest/shirudo-runtime \
	--bootstrap-binary /mnt/spin-stack/guest/shirudo ...
shirudo build ...; shirudo bpm build ...
shirudo-gen-initrd --kver "$(uname -r)" --no-kernel --binary /mnt/spin-stack/guest/shirudo ...
```

`internal/shirudo/shirudo-operator.sh` is the whole flow, every argument included. It follows
shirudo's boot integration guide. `internal/shirudo` runs it in a guest of the release and puts
what it made in a machine's root, with no person involved (#810), and `boot/shirudo_test.go`
(`boot:shirudo`) boots the shirudo machine from that.

The root gets two of shirudo's units, which start the runtime image's shirudo. Each also gets the
`runtime-service.conf` that `shirudo-gen-runtime` writes: it repeats their `ExecStart=`, and the
units of a shirudo from before shirudo-dev/shirudo#336 was fixed have no runtime authority without
it. `shirudo.service`
runs `shirudo init` before `sysinit.target`. `shirudo-handover.service`, which shirudo ships from
spin-stack/shirudo#1 on, runs it after the boot instead once the initrd's init has completed and left
`/run/shirudo/initrd-complete`, and `shirudo.service` is then skipped (#851). A root without the
second unit would check no handover. `boot:shirudo` fails unless the unit the mark names ran init
to its end and the other did not run.

## The initrd

`shirudo-gen-initrd` builds it with dracut in the operator's guest, from the guest's own systemd
and udev, around `guest/shirudo`. qboot measures it into PCR 9, and `shirudo init` binds the
register from it, so what it holds and every unit it runs before `shirudo-initrd.service` completes
are in shirudo's trusted computing base (shirudo's threat model, "Trust boundaries"). It holds:

- shirudo's dracut module: the binary, 14.3 MB and static (OpenSSL, libcurl, tpm2-tss, LuaJIT,
  libbpf and its two BPF objects), the certificate, the bootstrap settings and
  `shirudo-initrd.service`.
- `systemd-pcrextend` and `systemd-pcrphase-initrd.service`, which extend PCR 11 with
  `enter-initrd` before init and `leave-initrd` after it, and what `systemd-pcrextend` loads with
  `dlopen()`: tpm2-tss's esys, mu, rc, sys and tcti-device, and libcrypto. shirudo's dracut module
  asks dracut for them (spin-stack/shirudo#2), and `shirudo-gen-initrd --check` refuses an
  initrd without them: the unit runs `systemd-pcrextend --graceful`, which without them measures
  nothing and exits 0. dracut's own `tpm2-tss` module would bring them only where tpm2-tools is
  installed, and with them tpm2-tools and libtss2-fapi, whose libcurl brings GnuTLS, Kerberos,
  LDAP and libssh2: 16.5 MB unpacked, 5.9 MB compressed, that nothing in the initrd runs. So the
  operator's guest has no tpm2-tools (#851). `tpm2.target` and the TPM generator go with that
  module, and so does its udev rule, which gave `/dev/tpm0` and `/dev/tpmrm0` to `tss`. The kernel
  binds the TPM before PID 1 runs, and the nodes stay root's in the root, as on a plain machine
  with a TPM, whose coldplug does not replay the tpm subsystem (docs/image.md, "udev").
- What shirudo's dracut module depends on, and no other of dracut's modules
  (`shirudo-gen-initrd -- --modules shirudo`): systemd and its initrd units, journald, tmpfiles,
  sysctl, udevd and its rules, and the phase measurement. `--no-hostonly` alone took every module
  whose check passes in the guest: dracut's shell hooks (`dracut-cmdline` and five more units,
  which udevd waited ~70 ms for), its root, fsck, virtiofs, NVDIMM, resume, LUN-mask and terminfo
  modules, a shell and coreutils. What goes with them: dracut's `rd.*` options and its emergency
  shell, which nobody reads on a VM's console, and the root's fsck in the initrd, which the plain
  machine, whose kernel mounts the root, never ran either.
- A coldplug of the block devices alone, a drop-in of the operator's for
  `systemd-udev-trigger.service`. `sysroot.mount` waits for the root's device unit, which only
  udev announces, and nothing else in the initrd waits for a device. The udev database the initrd
  leaves is cleaned at the switch, and the root's own coldplug replays its subsystems after it
  (docs/image.md, "udev"), so a device node in the root is as the plain machine leaves it:
  `/dev/ptmx` keeps the group root, mode 666 either way, where the initrd's coldplug gave it `tty`.
- Not what those modules install that nothing in the initrd runs: `journalctl`, the udev helpers of
  the device classes that coldplug never replays (`ata_id`, `scsi_id`, `cdrom_id`, `fido_id`,
  `dmi_memory_id`, `mtd_probe`, `v4l_id`), and the libraries systemd loads with `dlopen()` only to
  compress or seal a journal (gcrypt, gpg-error, lzma, lz4, zstd, xxhash) unless a file in the
  initrd links one; the initrd's journald, whose journal is in `/run`, writes it uncompressed. dracut omits modules, not files, so a module
  of the operator's runs after every other and removes them. The kernel unpacks the initrd on the
  one vCPU before PID 1, 81-83 ms of a kworker (lab 49199212616), so its size is on the first
  login's path: without them PID 1 starts ~8 ms sooner (lab 49201368383) and the first login reads
  −9.3 [−16.2, −2.8] (lab 49201364695, #983).

The composition by component, before and after, with every file's size, is in
[#851's comment of 2026-11-29](https://github.com/spin-stack/machine/issues/851#issuecomment-7260089313).

## What a shirudo machine gives up

**Docker runs, and systemd's BPF settings do not hold.** shirudo refuses every BPF program load from
userspace that is not a signed loader and counts it as `LoadNotLoader`. On cgroup v2, runc enforces a
container's device rules with a `BPF_PROG_TYPE_CGROUP_DEVICE` program it builds for each container,
which no operator can sign. spin's fork of shirudo admits such a program unsigned in the one form
runc's and systemd's filters take: loads of the device, the access and the type, arithmetic, forward
jumps and the verdict, with no call, no map and no stack (spin-stack/shirudo#6). So `docker run`, on
the default bridge, with `--network none` and with `--privileged`, and a `RUN` step of `docker build`
run, and `LoadNotLoader` does not move. Before that change every container start failed in runc with
`failed to call BPF_PROG_LOAD: bpf: permission denied` (measured 2026-11-29 on v20261127.03, Docker
29.10.1, runc 1.5.3; spin-stack/spin#1715).

systemd decides whether any of its BPF settings work from one `BPF_PROG_TYPE_CGROUP_SKB` probe, which
shirudo still refuses: such a program writes the packet's mark and priority, which netfilter and the
egress seal read. So a unit with `DevicePolicy=strict` still reads `/dev/zero`, and one with
`IPAddressDeny=any` still reaches 127.0.0.1, where the plain machine refuses both. shirudo's
interoperability page lists the other settings.

**tc programs are signed upatches.** A `tcx/egress/<mask>` or `tcx/ingress/<mask>` upatch attaches at
the head of the tcx chain of every device of its classes (spin-stack/shirudo#7). A tc program that
`tc` loads itself is refused and counted as `LoadNotLoader`, as any unsigned load is.
A shirudo from before spin-stack/shirudo#7 refuses the section, and the operator then makes no `tcx-dscp`: a ladder
makes an earlier release's shirudo machine with today's operator script.

**spin's egress seal holds against root** (spin-stack/spin#1901). `seal/bpf/seal.bpf.c` is one
upatch, exported as package `seal` so that spin holds its agent range and DSCP to its own and an
installation signs the source spin checked (spin-stack/spin#1913). The operator signs it with a key
of its own, not with shirudo's: its key vouches for the seal's in the config image's
`keys/trusted/`, which is what puts the seal's key in the `.bpf` keyring (spin-stack/spin#1876). A
seal signed by a key nothing vouches for is refused. On the VM adapter (class 8), its `tcx/egress` program writes every
IPv4 packet's DSCP after nftables: 21 when the socket that built it is an agent's (uid 61000-61183,
the kernel's uid), and when no socket says whose it is. It never writes 21 otherwise. It returns
`TCX_PASS`, so no tc filter runs after it. Its `tcx/ingress` program on the virtual devices stamps
`skb->tc_index` on what enters with a socket that is not an agent's, which is how a container's
forwarded traffic leaves as root's. Its LSM programs refuse every tc change in every namespace, a
packet socket's qdisc bypass, AF_XDP, a socket's chown, and the sysfs files that unbind, remove
or rescan a device. They also refuse an agent's connect to dockerd's, containerd's or buildkitd's
socket, judged by the address the listener bound, whatever the socket's mode
(spin-stack/spin#1911). A rebound uplink is a new device that runs no program until shirudo's reconcile
reaches it. Those are the ways left to act after the mark or send around it. An uplink moved to
another namespace keeps the program, since tcx is uninstalled only when a device unregisters. spin's network page has the rest.

**What the seal takes from root.** A packet of root's that reaches the uplink with no socket, and
no stamp, leaves with DSCP 21 and the host drops it. No agent gains by it; root restrains only
itself, and these cases are decided to stay so, since a fix would let a packet with no socket borrow
root's decision. None is needed by default but the last, whose drop costs root nothing.
`boot:shirudo` pins each, with the default:

- **A container's TCP over a veth with GRO on its host end and TSO off its container end**
  (#1157). veth's NAPI path orphans every skb that is not a UDP or ICMP socket's before the host
  end's tcx ingress (`skb_prepare_for_gro`), so the entry program stamps nothing. Only root turns
  that path on, with `ethtool -K` on both ends or an XDP program on the host end. Docker leaves GRO
  off and TSO on, and nothing attaches XDP to a veth, so a container's TCP leaves as root's. Its
  UDP leaves as root's either way: a UDP socket's skb keeps its socket on that path.
- **A SYN-ACK sent with a SYN cookie** (#1158). The kernel sends one only under a SYN flood or
  when root sets `net.ipv4.tcp_syncookies` to 2, and attaches no socket to it. That connection
  fails; at the default of 1 and no flood, a SYN-ACK carries its listener's socket.
- **An IGMP report** (#1158). The kernel builds reports with no socket. The image runs no
  systemd-resolved and joins no group on eth0 but all-hosts, which is never reported, so nothing
  sends one unless root joins a group.
- **An ACK from TIME_WAIT** (#1174). Once root has closed its socket and the peer has acknowledged
  root's FIN, the kernel puts a timewait sock in its place (`tcp_time_wait`), which keeps no uid.
  The ACK of the peer's FIN leaves from it, and so does the ACK of a FIN the peer sends again. When
  the peer's FIN comes with its acknowledgment of root's, the socket ACKs it first, and that ACK
  leaves as root's. Every connection root closes first ends in one. Root loses nothing: the peer
  had acknowledged all root sent, and root had all the peer sent. The peer sends its FIN again
  until it gives up.

A datagram larger than the MTU is not among them: the kernel gives each fragment its datagram's
socket again (`ip_do_fragment`), and a forwarded datagram's fragments keep its stamp
(`ip_copy_metadata`). Root's fragments, its own and a container's, leave as root's, and an agent's
leave as an agent's.

**spin's guard is in the same upatch** (spin-stack/spin#1876). shirudo refuses an unsigned load after
init, so spin's own guard (`internal/guest/guard`) cannot run in a shirudo workspace; the seal
carries its policy. An agent, by its kernel uid, which a user namespace does not change, cannot
open an AF_VSOCK socket (the host's channels to the machine) or an AF_PACKET one, put bytes in a
terminal's input with TIOCSTI or TIOCLINUX, call `perf_event_open`, or set up an io_uring. Nobody,
root included, attaches to spin's supervisor (ptrace, `/proc/<pid>/mem`, `process_vm_readv`): a
process of root's whose parent is init, run from `bin/spin-supervisor` at the root of a read-only
file system, as spin's supervisor extension has it. The rule is judged at the attach, from the
target, since nothing can write a upatch's map at run time to name the supervisor's file. Guest
root cannot unload or detach any of it: shirudo unloads a upatch only by a directive signed for its
payload.

Each refusal is counted twice, in maps `shirudo upatch get spin-seal --json --show-full` prints with no
decoder. `guard_refused` and `seal_refused` are arrays of totals, keyed by the place in `enum guard_hook`
and in `enum seal_refusal`. `guard_refusals` and `seal_refusals` are hashes of 1024 entries, keyed by the
hook or the reason and the caller's kernel uid, each with its count and its first and last time
("The objects"). A refusal that finds its hash full is in the total alone: what did not fit is the total
less the sum. The guard counts what it refuses in the lsm program that refuses it, which the kernel never
skips. A upatch loaded after the seal is asked first, and where it refuses, the guard is never
asked. At `socket_create` that refusal of an agent's AF_VSOCK or AF_PACKET socket is counted too (#1262), by an
fexit program on `bpf_lsm_socket_create`, which runs after every lsm program; at the other hooks it is
not counted. The guard marks the task it refuses a socket, in some 300 bytes the task keeps until it
exits, and the fexit takes the mark away in place of a second count. With no memory for the mark the
refusal is counted twice. The kernel skips the fexit while it runs on that CPU for another task: a skip
loses a refusal of the other upatch's, or leaves a mark that hides the next one of that task's;
`missed_runs` of that program says how many runs were skipped. The fexit takes one more of the places a
hook's trampoline has for programs, about 35 on x86-64.

The kernel asks no hook about a tracer from before the exec, so the guard refuses that exec: a traced
process of init's does not become the supervisor, whether a tracer seized it, followed init's forks
to it or it called `PTRACE_TRACEME`. The exec fails with EPERM and counts as `ptrace_access_check`'s.
While root traces PID 1 and what it forks (`strace -f -p 1`), the supervisor does not start; tracing
anything else does not stop it. A `/proc/<pid>/mem` opened before the exec reads the memory the exec
replaced. A child the supervisor forked has the supervisor's memory until it execs, the very same
when it is cloned as Go starts a command (`CLONE_VM`), so until then an attach to it is refused too.

The guard judges attaches, and is no promise that root cannot learn what the supervisor holds. It does
not hold against root reading the supervisor's credential files, killing it or restarting
it: a supervisor started again is protected only if init starts it from the extension again. Reads
at `PTRACE_MODE_READ` (`/proc/<pid>` files, perf samples of it) are not refused, since journald
reads `/proc/<pid>/exe` of every process it logs for. An agent that becomes uid 0 is no longer an
agent to the agent hooks. The rule is protection only: a process that meets it without being spin's
supervisor gains nothing but the refusal of an attach, before its exec or after.

`boot:shirudo` asserts each of these: the three container runs and the build, `LoadNotLoader` before
and after them, the unit's device policy, a signed `tcx/egress/2` upatch dropping DSCP 21 on a veth
while an unmarked ping passes, and `tc filter add ... bpf obj` refused with its count. It fails once
any of them changes. For the seal (`boot/testdata/seal-check.sh`), the machine has a NIC on passt,
and the check reads each datagram's TOS off eth0 with a packet socket, after the qdisc. It covers
an agent's and root's datagrams, nftables rewriting either, the tc refusals, root's packet socket
claiming ARP for an IPv4 frame with DSCP 21, a namespace that launders an agent's packets, and
containers run as root and
as an agent's uid, with the time from `docker run` to the seal on the container's veth, which the
image's udev rule puts there (docs/image.md, "shirudo's reconcile"). It covers the seal's key and
a stranger's, an agent's `docker ps` and connects to the daemons' sockets refused while root's work,
and an agent in a user namespace of its own, as rootless Docker's processes are, still marked. It also asks the kernel for each transport that would send an owner's bytes from
a socket the kernel made, and finds none. It pins what the seal takes from root: root's
4000-byte datagrams, its own and a container's, leave as three fragments without 21 and an agent's
with it; nothing sent a fragment or an IGMP report before, and eth0's only group is all-hosts; a join
leaves with 21; a SYN-ACK leaves without at `tcp_syncookies` 1 and with 21 at 2; Docker's veth has GRO
off and TSO on and no XDP; and a container's TCP leaves without 21 until root turns GRO on the host
end and TSO off the container's, and with it then, while its UDP still leaves without.

For the guard, the check tries each hatch as uid 61000 (refused with EPERM and counted once at its
hook) and as uid 61184, the first systemd gives a `DynamicUser=` service (not counted). As root it attaches to a stand-in for the supervisor, a copy
of perl at `bin/spin-supervisor` in an ext4 mounted read-only and started by `systemd-run` (the open
of its memory and `PTRACE_ATTACH` both refused), and to six stand-ins that each differ from it in
one thing: the check's own child, on a file system mounted read-write, run as uid 61184, named
otherwise, in `sbin`, in a `bin` below the root (each attached). It attaches to a child the stand-in
cloned as Go does that has not exec'd (refused), to one that has exec'd the same file and to a child
cloned so by the check's own (both attached). Processes of init's then exec the stand-in under a
tracer, one seized, one followed from PID 1 and one that called `PTRACE_TRACEME` (each refused and
counted once), while a traced exec of the copy on the read-write file system, and one by the check's
own child, go through. A upatch loaded after the seal refuses uid 61000 and 61184 an AF_VSOCK socket with
another errno than the guard's: the guard counts the first and not the second, and each of three
sockets one task is refused by the guard, by that upatch and by the guard again. Two agents on one CPU
are refused sockets some thousands of times, one waking in the middle of the other's: the total grows by
what they were refused, and the check fails if the kernel skipped no run of the fexit meanwhile. It
then asserts every total of the guard's and every caller's count, as `upatch get` prints them. For the
two af-alg-block upatches (`boot/testdata/shirudo-check.sh`), it asserts that root and uid 1000 are two
entries whose times are those of their own attempts, that the observer alone lets the socket through and
counts it, that both loaded refuse it in either order, and that of 1100 callers the ones past 1024 are
refused and counted as lost.
An agent can no longer hold a packet socket, so the uplink's drop of an agent's ARP is a second line
no agent reaches.

## Size

The operator tarball is 127 MB, measured 2026-11-26. It holds clang, `llvm-objcopy` and clang's
headers (93 MB), `debs/`, `shirudo-build` (4.8 MB) and `share/` (1.6 MB). LLVM's Ubuntu packages, for
shirudo-gen-runtime's `llvm-strip`, add 58.1 MB to it: `debs/` gzipped is 20.6 MB without them and
78.7 MB with them, measured 2026-11-30, nearly all of it `libllvm21` (30.7 MB) and `llvm-21` (20.0 MB). The objects add
about 285 KB to the main tarball, nearly all of it `spin-seal.o` (746 KB before compression, its BTF
and DWARF), and the signing subset about 4.8 MB, nearly all of it `shirudo-build` (12.4 MB before
compression): about 5.1 MB on v20261130.02's 367 MB, measured 2026-11-30.

## Checked

Every release runs `boot:shirudo` on both tarballs before it publishes (release.yml, `shirudo`).

`boot:shirudo-upgrade` installs a machine with the newest release, loads the seal and a tcx upatch on
it, syncs a upatch tree that release published, which adds af-alg-block, and boots the same root and
TPM on this tree's initrd, runtime image and units, signed with the same keys. This tree's
`shirudo-build` appends af-alg-block's delete to that tree. The check fails unless init loads the
three archived upatches again, a sync then unloads af-alg-block, and `status` says ok.

It makes the keys, images and upatches in a guest of the release, as above, then boots a machine with
`--lockdown shirudo` and a TPM from what that made. compat runs the same check on a change that
reaches shirudo, its pins, the kernel it hooks or the QEMU it boots on (compat.yml, `shirudo`). A
change that reaches the base image runs it on the image that change built (parts.yml, `image-shirudo`).
