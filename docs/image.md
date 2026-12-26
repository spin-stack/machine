# The base image: how it is made, and every way it differs from Ubuntu

The base image is an Ubuntu 26.04 (resolute) userland that a workspace boots with systemd as
PID 1. It is fast to its first login because of a long list of changes to what Ubuntu installs.
This document names every one of those changes, says why each is there, what measured it, and
what a workspace gives up for it.

Two readers use it. The person changing the image, who needs to know which change is load-bearing
before touching it. And the person asking whether the boot time is honest: whether a cost was
moved past the moment `task boot:ssh-first` stops its clock and hidden there. The rule for the
second reader is simple. Every change below has a category, and only the **deferred** ones move
work past the first login. Each deferred row says when that work happens and what a user notices.
Nothing else is deferred.

Explanations live here, not in the scripts and drop-ins under `image/`. A script carries at most a
one-line pointer to a section of this document.

## How the image is assembled

| Stage | Where | What it does |
|---|---|---|
| The toolchain | `image/Dockerfile` | Ubuntu 26.04 by digest, mkosi from its release tarball by SHA-256, both from `versions.yaml`. The digests of Task, git-lfs, gh, uv, mise, Go, Node, pnpm, BuildKit, Docker's packages and the desktop's are passed in as environment for the tree. mkosi cannot run under BuildKit (it unshares namespaces), so `spin-machine-dev build image` runs this container with `--cap-add SYS_ADMIN`. |
| Two rebuilt packages | `image/systemd`, `image/openssh` | Ubuntu's own systemd and OpenSSH source packages, rebuilt and versioned `+spin1`. systemd is built with Debian's `stage1` profile (no BPF framework in PID 1, no SELinux, audit, homed) with TPM2 back on, from systemd 262, which a TPM machine's measured boot needs (#791). OpenSSH carries `userauth-delay-failures.patch`. Their rows are under "Packages". |
| The tree | `image/mkosi.conf` | mkosi installs the `Packages=` list from the archive, with the two rebuilt packages offered from a local repository. `WithDocs=no` keeps documentation out (the per-package copyright files stay). `RemoveFiles=` removes identity and caches. `mkosi.extra` is staged under `/usr/local/lib/spin-base`, not at its final paths. |
| The scripts | `image/mkosi.postinst.chroot` | In the tree, in this order: `install-dev-tools.sh`, `install-desktop.sh`, `configure-system.sh`, the licence texts collected, the rebuilt packages held, `optimize-systemd.sh`, then `rootfs/` copied over `/`, then the staging directory deleted. |
| The filesystem | `image/build.sh` | Installs the pressure sender and the kernel's modules, empties `/etc/machine-id` and removes the rest of the identity, expands PID 1's list of files to read ahead, writes `licenses.txt` and `packages.txt` beside the image, checks the rebuilt packages are held, checks the inventory (below), makes a partitionless ext4 with this repository's own `mkfs.ext4`, checks it, opens it and asserts what follows, and wraps it in a read-only qcow2. |

**Why `rootfs/` is copied last.** A file already at the path of a conffile a package installs
during `install-dev-tools.sh` stops dpkg at a conffile prompt with no tty (`end of file on stdin at
conffile prompt`, 2026-09-07, when `rootfs/` replaced containerd.io's
`/etc/containerd/config.toml`, until #510). So nothing in `mkosi.extra` reaches its final path
until the packages are in. The enable link
`optimize-systemd.sh` makes for `containerd.socket` points at a file from `rootfs/` and dangles
until the copy.

**Why the licence texts are collected in the middle.** `optimize-systemd.sh` deletes
`/usr/share/doc`. The copyright notices must travel with a redistributed copy, so they are
collected into `/var/lib/spin-machine-licenses.txt` first, and `build.sh` moves that file out of
the image into the release's `licenses.txt`.

**Why the rebuilt packages are held.** An `apt upgrade` in a workspace would otherwise replace
them with the archive's build of the same source, bringing back what was built out, or replace half
of systemd (`libsystemd-shared` and `systemd` must come from one build or the boot fails).
`build.sh` fails an image whose systemd or `sshd-auth` is not the rebuilt one, or whose rebuilt
packages are not held. The cost: a package of the same source the image does not carry, such as
`systemd-container` or `systemd-resolved`, asks for the archive's systemd at its exact version,
and apt refuses to install it.

**What `build.sh` asserts on the finished filesystem.** It reads the ext4 it made with `debugfs`
and fails the build when any of these is untrue: the size, no reserved blocks, a clean 64 MiB
journal, no `orphan_file`, every inode table zeroed; `/sbin/init`, PID 1's first program and its
list, a shell, docker, Task, mise, the build tools, bwrap,
socat, rg, hwclock and the desktop's programs present; no snake-oil key; the identity files absent and `/etc/machine-id` empty; udev not
masked; `tmp.mount` and `systemd-tmpfiles-setup.service` not masked; each mask shadows a file the
image has; logind wanted by `multi-user.target` and not masked; root lingers and spin does not;
each drop-in below that carries a measured gain still says what it says; the timers masked and
fstrim hourly; no `pam_motd`. Each check names the row of this document it protects.

### The toolchain

- **Why mkosi and not a container image build.** What is wanted is one filesystem, not a stack of
  tar layers. The image is a read-only qcow2 base with a fresh qcow2 overlay per VM
  (`qemu-img create -f qcow2 -F qcow2 -b rootfs.qcow2 overlay.qcow2`), so copy-on-write happens in
  the block layer where QEMU does it, not in a union filesystem inside the guest. A build that
  produces the filesystem directly skips the round trip through layers.
- **Why mkosi does not run under BuildKit.** mkosi unshares a user and mount namespace and BuildKit
  forbids it (`mkosi was forbidden to unshare namespaces`, `PermissionError` on `unshare(2)`,
  2026-09-07). `RUN --security=insecure` needs a `buildkitd` started with an entitlement flag, so
  `spin-machine-dev build image` would fail on any machine whose builder was made the ordinary way.
  So `image/Dockerfile` pins the tools, `build.sh` is the build, and `spin-machine-dev build image`
  runs it in a container with `--cap-add SYS_ADMIN` and seccomp and AppArmor unconfined
  (`internal/build/build.go`), not `--privileged`.
- **Why an Ubuntu 26.04 container, not Debian.** The image is Ubuntu 26.04, and mkosi's keyring and
  apt come from the same distribution. Debian's mkosi can build Ubuntu with `ubuntu-keyring` added
  by hand; the same distribution removes the question.
- **What the container installs.** `apt` and `dpkg` to assemble the tree, `ubuntu-keyring` for the
  archive (gpgv arrives with apt), `curl` to fetch mkosi, `qemu-utils` to wrap the qcow2,
  `apt-utils` for `apt-ftparchive`, with which mkosi makes the rebuilt packages a local repository
  (`--package-directory`; without it mkosi stops at "apt-ftparchive not found"), `python3` (mkosi,
  and `deviations.py`), `xz-utils` and `zstd`.
- **No e2fsprogs in the container.** The filesystem is made and read by the static e2fsprogs this
  repository builds (`e2fsprogs/`), from the same `_output` the image is written into. What an ext4
  is made with (its features, block and inode sizes) is what mke2fs's version and `mke2fs.conf`
  default to, and a distribution's copy is whatever it shipped that day: 1.47.0 made `orphan_file`
  a default. Left installed, a build missing the pinned tools would quietly use the container's;
  `build.sh` stops instead.
- **qemu-img is the container's, not this repository's.** The image build would otherwise depend on
  the QEMU build, tens of minutes of compiling to write one qcow2 header. The format is not
  version-sensitive in the direction that matters: an image written by Ubuntu's qemu-img is read by
  ours.
- **mkosi from its release tarball, by SHA-256, not Ubuntu's `mkosi` package.** Which version
  assembles the tree decides what ends up in it, and the base image is hashed into `machine.env`,
  so "apt gave us a newer mkosi" would be a change to the release nobody wrote down (resolute
  carries 26-3). mkosi is pure Python and runs from its source tree (`bin/mkosi` puts the checkout on
  `PYTHONPATH`), so nothing goes into the system Python, and apt's 30-package closure (systemd-boot,
  tpm2-tools, pesign, cryptsetup, for outputs this build does not make) stays out. The checksum is
  checked on every build, not only after a download, because the cache mount outlives the build that
  filled it, and the build asks the installed binary its version. `mkosi.conf`'s `MinimumVersion=`
  is the same version, not a floor with room above it; `gates/pins_test.go` holds the two together.
- **What the scripts download, by content.** `install-dev-tools.sh` runs inside mkosi's tree,
  which sees only what `mkosi.conf`'s `Environment=` passes, so each pin is an `ENV` of the
  container. Task is pinned for every platform in `versions.yaml`; the guest's is linux/amd64's.
  GitHub sheds anonymous release downloads under load (a 504 failed the build on 2026-11-09 and
  passed when run again), so downloads retry; the SHA-256 still decides the bytes. `mkosi.postinst.chroot`
  sets `PATH` itself, because mkosi's omits `/usr/local/bin`, where the tools are installed and then
  run to check them (`task: command not found`, exit 127).
- **mkosi's settings.** `Incremental=yes` and a cache directory keep the package cache between
  builds (the install is ~1.5 GB and the archive is the slow part). `Format=directory` because mkosi
  has no "one filesystem, no partition table" output, and a bootable disk with an ESP and a GPT is
  what nothing here would read: there is no bootloader or UEFI, and QEMU hands the bzImage to the
  BIOS through fw_cfg. `CleanPackageMetadata=no` keeps dpkg's database (~25 MB), because a workload
  runs apt. `WithDocs=no` excludes `/usr/share/doc/*` and keeps `/usr/share/doc/*/copyright`.
- **How the image is reached is the consumer's business.** This repository's boots use
  `root=/dev/vda init=/sbin/init` with no initrd, which the kernel serves because virtio-blk and
  ext4 are built in and the filesystem is partitionless. A consumer that brings an initrd enters the
  image from there. Nothing here depends on an OCI runtime's bundle semantics.

### The rebuilt packages

**systemd** (`image/systemd/Dockerfile`) is Ubuntu's source package of the version the image would
otherwise install, by its `.dsc` (`versions.yaml`'s `systemd-source`), so its patches and security
fixes are Ubuntu's. What changes is the build:

- `stage1`, Debian's reduced build profile, maintained in `debian/rules` and `debian/control`: no
  audit, cryptsetup, coredump, AppArmor, OpenSSL, TPM2, p11-kit, FIDO2, PCRE2, homed, userdb,
  importd, curl, sysupdate, boot loader or ukify, and no BPF framework. The BPF framework is where
  the time was: PID 1's setup before the generators went from 25.8 to 5.6 ms (boot:waits), with the
  verifier loading socket-bind at every boot and restrict-fs failing to load under lockdown (#261).
  So no unit can use `RestrictFileSystems=`, `SocketBind*=` or `RestrictNetworkInterfaces=`; none
  does, and spin's guard loads its own programs. None of the packages the image installs is left out
  by the profile.
- SELinux off as well: the guest kernel's LSMs are lockdown, capability and bpf.
- `pcre2` back on, which stage1 turns off: without it `journalctl --grep` says "compiled without
  pattern matching support". journalctl dlopens libpcre2 only when asked to grep, so a boot never
  loads it.
- TPM2, from a second build of the same source (#767), so that a guest builds a measured initrd
  itself. shirudo's `shirudo-gen-initrd` builds one with dracut, whose `systemd-pcrextend` module
  takes `systemd-pcrextend` and `systemd-pcrphase-initrd.service`, and `--check` refuses an initrd
  without the unit. stage1's package had neither, and spin-stack/shirudo-demo built its initrd in
  an Ubuntu container with the archive's systemd. systemd builds `systemd-pcrextend`,
  `systemd-tpm2-setup` and `systemd-tpm2-generator` only with OpenSSL and the boot loader as well
  (`src/pcrextend/meson.build`, `src/tpm2-setup/meson.build`), and links OpenSSL into
  libsystemd-shared, so every systemd process of the boot would load libcrypto. One build with all
  three cost the cold first login +20.0 [+15.5, +26.8], OpenSSL alone +9.7 [+1.6, +14.6], TPM2
  alone −1.0 [−7.2, +7.6] (bench, spin's shape, 30 a side, labs 45835078883, 45837372412).
  So `image/systemd/tpm2.mk`, included at the end of `debian/rules`, configures the source a
  second time with the build's own flags and `-Dtpm2=enabled -Dopenssl=enabled
  -Dbootloader=enabled -Dshared-lib-tag=tpm2`, and copies only what TPM2 adds into the
  package: the pcr and tpm2 tools, units, generator and data, `systemd-measure`, and
  `systemd-analyze` (for `has-tpm2`), with their own private libraries,
  `libsystemd-shared-tpm2.so` and `libsystemd-core-tpm2.so`. Everything the boot runs is the
  first build's and loads no libcrypto. Since 262 Debian packages the TPM2 pieces as
  `systemd-tpm`, which stage1 does not build: the Dockerfile takes the package out of stage1's
  exclusion, and the TPM2 build's files land in it. `60-tpm2-id.rules` is not copied: it calls
  udevd's `tpm2_id` builtin, and udevd is the first build's, without TPM2. tpm2-tss is dlopened, never linked
  ("The package list"). `-Dzlib=disabled` holds zlib off in both, as stage1 has it: libssl-dev
  brings zlib1g-dev, and meson would turn it on. What TPM2 would add to the boot is left out of
  the package or masked ("Units masked").
- `systemd-executor` (exec'd for every unit PID 1 starts), udevd and its helpers, systemctl and
  journalctl link libsystemd-shared in statically. PID 1, journald and logind have no such option.
- No patch today. Upstream's #42858 (v262), which derives a unit's drop-in candidate names once
  per name rather than once per lookup directory, was carried as a backport to 259 until the move
  to 262 (#791): first login −6.5 ms [−9.9, −1.3], 100 boots a side (labs 45090299768,
  45090326943, 2026-11-23). The Dockerfile applies whatever `image/systemd/*.patch` holds, none
  included, and fails when `unit_file_expand_dropin_names` is not in the source it built. After the
  build it compiles and runs systemd's own `test-engine` and `test-load-fragment`, the two that
  load units and their drop-ins, and `tests-passed.py` fails the build unless meson's log says
  both passed (#653). A release ships the directory's patches, none included, as
  `usr/share/spin-stack/systemd/`.

Measured on the bench fleet, 20 boots of each interleaved, the first SSH login: stage1 −47, −38
and −47 ms against the archive's systemd (labs 44531842773, 44537549305, 44538877783); static over
stage1 −10 and −1, within noise, accept-to-login −7 in both. A checkpoint restored to the first
login: unchanged, ~50 ms of guest time either way (44533227886). Not taken: `-Db_lto=true`
(Ubuntu's flags already have `-flto=auto`; the packages came out the same to a few hundred bytes).

The build fetches the source from the archive's deb-src for tenacious (Ubuntu 26.10), whose
release pocket has 262, and builds it on resolute with resolute's build-deps, all of which
resolve. apt checks the source against the signed Sources index, then the `.dsc` against the pin;
`dpkg-source` checks the tarballs against the checksums in the `.dsc`, so the pin holds the whole
source. The version is the release pocket's, 262.1, not tenacious-proposed's 262.2: a proposed
upload can be withdrawn before it migrates, as 262.1's own proposed copy was deleted once it did
(Launchpad, 2026-11-26). The archive keeps only the version tenacious publishes now, so the build
fails at the download the day Ubuntu moves systemd, which is when the pin moves with it
(`refresh.yml` proposes it). Launchpad keeps every upload but answered
502 to a whole build (2026-11-19). `acl` is installed because the journal's install step runs
`setfacl`. The extra meson options go last (`CONFFLAGS_UPSTREAM`, which `debian/rules` hands last
and never sets), and `meson-took.py` asks the configured build whether it took each, so a misspelt
option fails the build. A patch from `image/systemd/experiments` is applied only for a lab build
(`spin-machine-dev lab tree --systemd PATCH`), never the image's. The build then checks what came
out: every package at the new version, libsystemd-shared without SELinux, AppArmor, audit or
libcrypto, an executor that loads no libsystemd, a journalctl that greps, the files dracut takes for the
measured initrd in `systemd` and `systemd-tpm` (`systemd-pcrextend`, `systemd-pcrphase-initrd.service`
and its `initrd.target` want, the tpm2 generator and `tpm2.target`), no TPM2 unit wanted by
`sysinit.target` or `sockets.target`, and a `systemd-analyze has-tpm2` that finds its libraries. `meson-took.py` checks
each of the two builds took its options.

**OpenSSH** (`image/openssh/Dockerfile`) is Ubuntu's source package of the version the image would
otherwise install (`openssh-source`, without its epoch, as the `.dsc`'s name has it), built as
Ubuntu builds it, with the patches beside the Dockerfile applied after Ubuntu's, in name order and
with `--fuzz=0` (a hunk landing elsewhere in a moved `auth2.c` is a different change).
`userauth-delay-failures.patch` keeps OpenSSH's userauth minimum time (5 ms plus 0-4.2 ms a user)
for a request that fails, and skips it for one that authenticated or for a public key query it
answered with `PK_OK`, which had told the client its outcome already (#457). Bench, spin's shape,
30 a side against v20261122.01: restored login −13.6 [−14.9, −9.8], cold −9.4 [−15.8, −2.6] (labs
44983986606, 44983986575, 2026-11-22). No udebs and no `ssh-askpass-gnome` (it would pull GTK
into the build). The regression suite (`make t-exec`) runs after the build, as an unprivileged
user with passwordless `sudo`, the way it runs sshd as root, and with a random password set for
that user and written where `password.sh` reads it, so password logins succeed and an empty one
fails through the patched path. `regress-ran.sh` fails the build unless the tests that exercise
userauth ran and none of them was skipped: `connect`, `connect-privsep`, `cert-userkey`,
`multipubkey`, `keys-command`, `principals-command`, `authinfo`, `limit-keytype`,
`allow-deny-users`, `key-options`, `penalty` and `password` (#653). The other skips are the
suite's own (hostbased, SSHFP, PKCS#11, gdb) and touch nothing the patch changes. The source moves as systemd's does (`spin-machine-dev refresh openssh`). The build checks
that `sshd-auth`, the process that runs userauth, says it is this build in the version it sends
every client.

Both are versioned `+spin1`, so apt prefers them over the archive's, a reader of `packages.txt` can
tell them apart, and `mkosi.postinst.chroot` holds them. `build.sh` reads the held state from dpkg's
own status, not apt-mark's word. An image that took the archive's systemd boots and pays again for
everything built out; one that took the archive's sshd logs in and every login sleeps twice.

The `+spin1` changelog entry `dch` writes carries the date of the entry before it, Ubuntu's, and not
the build's: dpkg-buildpackage takes `SOURCE_DATE_EPOCH` from it, and systemd its time epoch, so a
wall-clock date made two builds of one commit two different systemd binaries and changelogs
(2026-11-25).

### The filesystem

`build.sh` turns the tree into a partitionless ext4 wrapped in a read-only qcow2.

- **ext4 and not something denser.** The guest kernel builds in `EXT4_FS` and `OVERLAY_FS`, and
  not `XFS_FS` or `BTRFS_FS` (`kernel/config-7.4-x86_64`). `SQUASHFS` and `EROFS_FS` are modules
  ("Kernel modules"), which a root filesystem cannot be. Another root filesystem starts with a
  kernel config change.
- **`SOURCE_DATE_EPOCH=0`** normalises timestamps, so the build's wall clock is not in every file,
  and the build's own logs and caches are removed ("Files removed"), so it is in none. Two builds
  of one commit against the same archive make the same image. The userland comes from a live
  archive, so two builds days apart can install other versions, and `packages.txt` says which;
  what a release contains is the checksum in `machine.env`.
- **A fixed directory hash seed** (`-E hash_seed=`): mkfs.ext4 draws one at random, and it orders
  every hashed directory's index, so two builds of one tree differed in their blocks. The seed is
  public, so a guest's user who knows it can make names collide in a directory that user writes,
  and slow that directory's lookups down: the guest's own disk, never another workspace's.
- **`licenses.txt` and `packages.txt` beside the image, at the root of the tree.** That is where a
  release carries them: one each for the whole machine. `packages.txt` is the only record of what
  the image is made of without booting it (the tree is thrown away, the qcow2 is opaque, dpkg's
  database is inside), and it is what a release's `SOURCES` points at for the userland: an Ubuntu
  source package is fetched by name and version. The licence texts go beside the image, not in it:
  the notices must accompany a copy, a release is what is copied, and a few hundred licence texts
  in every VM are bytes nobody reads.
- **Sized to what the tree needs, plus 128 MiB.** Free space in the base is free space in every
  overlay built on it: a disk larger than the image, with the filesystem grown to fill it, has the
  space it was given plus whatever the image carried (317 MiB, 2026-09-14). Two passes, because ext4's
  own overhead (inode tables, directories) scales with the filesystem's size: the first is generous
  and only measured, the second is made at what the first used plus the margin. `resize2fs -M` cannot
  shrink it instead: it estimates its minimum from the inode tables laid out for the larger size,
  which on this image was the size it already had. The margin is for a machine booted from the image
  with nothing grown (`spin-machine-dev shell`, the probes), whose boot writes land in the image's free
  space. The size is rounded up to a whole MiB, and given in KiB with its unit spelled: a bare number
  is KiB only until `-b` is on the command line, after which mke2fs reads it as blocks, and
  v20260914.01 shipped a 4.08 GiB filesystem instead of a 974 MiB one that way (the build now compares
  the size made with the size asked).
- **`-b 4096`**, stated: mke2fs picks a "small" profile under 512 MiB, and upstream's `mke2fs.conf`,
  which this build uses, gives it 1024-byte blocks where Debian's and Ubuntu's give 4096. A tree that
  shrank under 512 MiB would quietly get the other (measured on a 64 MiB filesystem, 2026-09-14).
- **`-m 0`**: no blocks reserved for root. The reservation is a proportion, so a filesystem grown
  from the image keeps 5% of the larger size: 0.55 GiB of an 11 GiB disk (2026-09-14) that a user who
  is not root cannot write to.
- **`mkfs.ext4 -d`** writes the tree in directly: no loop device and no mount, no privilege beyond
  what mkosi needed.
- **`-U clear`**: a null UUID, for a deterministic build. Nothing mounts by UUID; the guest finds
  disks by virtio-blk serial.
- **A 64 MiB journal.** The base file is never written, but the ext4 in it is, in every overlay,
  mounted read-write and grown. A copy of an overlay taken while the guest writes, or the overlay of
  a machine that died, is a filesystem interrupted mid-update, and without a journal nothing repairs
  its metadata: built without one, a copy taken seconds after a grow did not mount ("structure needs
  cleaning", 2026-09-14). Each overlay replays and writes its own journal, so the image stays clean,
  and the build asserts it is clean: a journal needing recovery could not be replayed from a
  read-only drive. 64 MiB is stated rather than derived, because mke2fs sizes a journal from the
  filesystem (16 MiB for this image, and a different number in each sizing pass); 64 MiB is what it
  gives the 3, 4 and 11 GiB disks a VM is grown to (16 GiB gets 128), and a grow does not resize a
  journal. It costs the image almost nothing because mke2fs does not zero it: an empty 974 MiB
  filesystem converts to 1540 KiB of qcow2 with it and 1220 without, and an overlay at most 64 MiB
  once the guest has cycled through it (2026-09-14).
- **No `orphan_file`**, which `mke2fs.conf` turns on since 1.47.0. Every mount, read-only included,
  loads the orphan file one block at a time (`ext4_init_orphan_info`, `fs/ext4/orphan.c` in 7.3):
  about 73 sequential single-block reads, each a virtio round trip, inside the root mount the boot
  waits for. The feature buys scale for unlinking many open files at once from many CPUs; a
  workspace is not that. Crash correctness is the same: an inode unlinked while open is in the
  classic orphan list and the journal.
- **`lazy_itable_init=0`**: the inode tables are zeroed here and every group is marked
  `ITABLE_ZEROED`. Without it (`mke2fs -d` left every group unmarked) the first read-write mount of
  each overlay ran ext4lazyinit to zero every inode table in the first second of the boot: 16.06 MiB
  of zero clusters in the overlay after one boot, none with the tables zeroed here (`--init /bin/sh`,
  laptop, 2026-11-19). Zeros cost the image nothing, since qemu-img allocates no cluster for them.
- **qcow2, uncompressed, mode 0444, written beside the target and renamed over it.** Every VM reads
  the base on every boot, and a compressed cluster is decompressed on each read. `qemu-img convert`
  straight to the target opens the existing base for writing; a running VM's image lock makes that
  fail (`Failed to get "write" lock`), which is the right refusal for the wrong reason: a base is
  never edited, because writing into it invalidates every overlay, silently. A rename replaces the
  directory entry and leaves the old inode, so a running VM keeps the image it booted from.

### Kernel modules

The kernel builds in what a workspace boots with and has a few modules for what it may load
later: wireguard, fuse, squashfs and erofs, and the crypto library wireguard brings
(#736). It loads a module only when spin-stack signed it: `MODULE_SIG_FORCE`, against the one
certificate it builds in (kernel/README.md, "Modules"). `build.sh` copies the kernel build's
`/lib/modules/<release>`, the modules and depmod's files, into `/usr/lib/modules`, and reads back
`modules.dep`, `modules.alias.bin`, `modules.devname` and `fuse.ko` from the finished filesystem.
A release signs the modules before the image is built (`spin-machine-dev release`), and a pull
request's or a laptop's image holds them unsigned, which no kernel loads.

Nothing loads at boot. A module loads when its feature is first asked for, through `kmod`, which
the image has from Ubuntu: a mount of squashfs or erofs, `ip link add type wireguard`, or an open
of `/dev/fuse`. That node is there before fuse is loaded because depmod's `modules.devname` names
it, and `spin-machine-static-nodes.service` creates what that file names, in `multi-user.target`,
which the boot's rest starts after the first login's units. Ubuntu's `kmod-static-nodes.service`
writes the same rule but holds `sysinit.target`, so the first login, and the two
`systemd-tmpfiles-setup-dev` services that would create it are masked ("Units masked").

### What build.sh checks, and why

The checks read the finished filesystem, not the build: a tree that failed to copy in makes a
perfectly valid empty ext4, and the failure would be a VM that boots and finds nothing to run.

- **debugfs's output is read, never its exit status.** `debugfs -R` exits 0 whether or not the
  request succeeded, printing "File not found by ext2_lookup" to stderr. A check written the obvious
  way passes for every path, which is how the script once reported a missing `/bin/sh` as fine and a
  deleted `/etc/hostname` as baked in (2026-09-07). A successful stat starts with "Inode:". Binaries
  are dumped to a file and not piped: `grep -q` stops at the match, and under `pipefail` debugfs's
  SIGPIPE failed a binary that matched.
- **The filesystem is made as asked.** mke2fs never says how it read a size, `-m` or `-J`; each is
  only visible on the filesystem. The two choices against `mke2fs.conf`'s defaults (`orphan_file`,
  zeroed inode tables) are read back, because an e2fsprogs bump that ignored one would build a
  filesystem that boots, only slower. The zeroed groups are counted against the header's group
  count, so output dumpe2fs did not print fails rather than passes.
- **`/sbin/init`, `/bin/sh` and the tools.** `/sbin/init` is what the image is: PID 1's first
  program, which execs systemd ("PID 1's first program"), and its list of files; `/bin/sh` is what
  `spin-machine boot --init /bin/sh` runs. `hwclock` comes from `util-linux-extra` (Ubuntu split it
  from util-linux, and `hwclock` as a package name fails with `E: Unable to locate package` after the
  whole install); it is asked of the image because the package that provides it has moved once.
- **The directories the guest mounts over** (`/etc /tmp /proc /sys /dev /run`) exist and are empty;
  a mount over a missing directory fails.
- **Identity.** Each identity file is asserted absent, and `/etc/machine-id` present and empty.
  openssh-server's postinst generates host keys at install time, so they are removed and asserted
  gone. mkosi writes a machine-id of its own after `RemoveFiles` runs, which is how a build that
  looked clean shipped one (2026-09-07), so `build.sh` empties it after mkosi.
- **udev is not masked.** It was masked for six months to save boot time it does not cost: 15 boots
  of each with `task boot:bench` on 2026-09-10, and with its four units masked fifteen of fifteen
  never reached a login, waiting out the ten-second `dev-ttyS0.device` timeout. What udev is on for,
  other than the getty, is an added CPU: without `40-spin-hotadd.rules` its event reaches no one.
- **Memory.** `lru-gen.conf` (nothing fails without it; the machine stops answering under memory
  pressure, weeks later) and `/tmp`'s cap, its other half.
- **The getty's TERM.** Both drop-ins, since they only work together.
- **Masks.** A masked unit comes back when a package upgrade replaces the link, so the masks with a
  measured reason are asserted. Every mask must shadow a file the image has: a mask of something no
  package installed is dead code that reads as a decision, and `optimize-systemd.sh` carried 16
  (avahi, cups, multipathd, the tpm2 units of a systemd without TPM2) until 2026-11-21. An instance's
  mask is checked against its template.
- **Never masked: `tmp.mount` and `systemd-tmpfiles-setup.service`.** `/tmp` is where services and
  users leave what one boot needs, and on the disk it outlives the boot in every copy of the disk.
  `tmp.mount` makes it a tmpfs; tmpfiles-setup removes and recreates what does not carry over.
- **logind's want is the package's**, in `/usr`; an override would be a `/dev/null` link at the
  `/etc` path, which is how logind was taken out of the boot before (2026-09-12).
- **The lane, the login and the services**, each row below that has a measured gain, read back:
  each piece alone gains little and leaves the login waiting on the next, so a missing one costs the
  login without failing anything. The lane's units without default dependencies must still stop at
  shutdown. The ML-KEM drop-in is read back because without it OpenSSH's own list, with three
  classical exchanges, still logs in. The keygen unit needs both its link and
  `DefaultDependencies=no`, or it waits for the `sysinit.target` that wants it, and its condition on
  spin's key, or spin's path pays for a key nothing loads.
- **Only spin's certificates log in** (#1190, spin-stack/spin#3507). With the CA file withdrawn, a
  session past the forwarder's hold must reach an sshd that refuses it, so no key may get in another
  way. sshd keeps the first value it reads, and spin's `00-spin-owner.conf` comes first, but a
  `Match` block applies after it. The check installs spin's drop-in in the tree for a moment
  (`image/spin-owner.conf`, a copy of what `sshauth.SSHDPolicy` writes at spin's
  `internal/sshauth/sshd.go`, 2026-12-18; spin's handoff names it, not the image, so the image may
  not carry one) and runs the image's own `sshd -T` in a chroot for root and for spin, each from
  the forwarder (`addr=127.0.0.1`): `authorizedkeysfile none`, `authorizedkeyscommand none`,
  `authenticationmethods publickey`, `passwordauthentication no`. OpenSSH 10.6 prints keywords
  in their own case and leaves `AuthorizedKeysFile` out when it is `none` (it clears the list), so
  the keyword is matched in any case and a missing `AuthorizedKeysFile` line reads as none. `-C` evaluates only the `Match`
  blocks that apply to those two, so no line after a `Match` in `sshd_config` or a drop-in may set
  `AuthorizedKeysFile` or `AuthorizedKeysCommand` either. It runs on the tree, not the filesystem,
  because it executes sshd, and before the inventory, which fails the drop-in if it is left behind.
- **Go, Node and pnpm for a user who can write nothing.** Each command answers with the version
  `versions.yaml` pins, in a chroot of the tree, as a uid no account has, with an empty home, no
  network and `/etc/environment`'s variables. Nothing of mise's is writable by anyone but root, or
  hidden from anyone: every agent of a workspace runs these files.
- **No snake-oil key.** Ubuntu's `ssl-cert` makes a private key as it is installed, which in an image
  is one key in every workspace. KasmVNC's package asks for it, and the desktop is installed without
  it ("The desktop"); another package that asks fails the build.
- **The timers** are asserted separately from the unit masks, because a package upgrade re-running
  a unit's `[Install]` brings them back, and what they cost is an apt lock under a workload's own
  install. fstrim must be enabled and hourly.
- **No `pam_motd`** in any stack the distribution enables it in, so whatever an upgrade restores into
  `/etc/update-motd.d` (`50-motd-news` reaches the network) never runs. Each file is first checked to
  be a PAM stack: debugfs prints nothing for a missing file, and nothing has no `pam_motd` line.

## The inventory

`image/deviations.txt` is every way the image differs from what its packages installed, one
`KIND PATH` a line. `image/deviations.py` derives it from the tree mkosi and the scripts produced,
and `build.sh` fails when the derived list is not the file. `gates/image_doc_test.go` fails when a
line of the file has no row here. So a change to the image that adds a mask, a drop-in, an edit of
a package's file or a deletion fails the image build until the line is added, and fails the gate
until this document says why.

The kinds, each read from what came out, not from the scripts:

| Kind | How it is found |
|---|---|
| `masked` | A link to `/dev/null` under `/etc` that no package owns: a unit, a generator or a tmpfiles rule turned off. |
| `added` | A file under `/etc`'s configuration directories, `/usr/lib/systemd`, `/usr/libexec` or `/usr/local` that no package owns and no maintainer script recorded. What mise installed is one line, its directory. |
| `modified` | A conffile whose MD5 is not the one dpkg recorded, a file a package makes from a template that is not the template (`/etc/ssh/sshd_config`; `deviations.py` compares `/etc/nsswitch.conf` too, which the image leaves as libc-bin makes it), the session class added to `/etc/pam.d/common-session`, or mise's variables added to `/etc/environment`. |
| `deleted` | A conffile, or a directory of a package's files, that the image does not have. |
| `unwanted` | An enable link `deb-systemd-helper` recorded for a package that the image removed. |
| `linger` | A user whose manager logind starts at boot. |

On 2026-11-22 the list had 120 lines, and 118 once `nsswitch.conf` and the manager's timeouts
went back to Ubuntu's ("Measured in this review"). A file a maintainer script makes on every
Ubuntu (the accounts, `ld.so.cache`, systemd's own three enables) is not a deviation and the
script says which it skips. A unit Ubuntu itself ships disabled or masked, such as `systemd-gpt-auto-generator`, is
not one either, and the inventory sees that mask as Ubuntu's because it is. Ubuntu's `debian/rules`
links `/etc/systemd/system-generators/systemd-gpt-auto-generator` to `/dev/null` with `dh_link`,
and the archive's `systemd_259.9-0ubuntu0.1_amd64.deb` carries the link in its data, which is why
dpkg lists it in `systemd.list` (`dpkg-deb -c`, read 2026-11-23). mkosi then deletes it: 27.1's
`mkosi/installer/apt.py` unlinks that path after every install, "to make sure it is enabled by
default in our images". An image built without the image's own link
had none, and the derived list gained `deleted /etc/systemd/system-generators/` (image build on
#517, 2026-11-22): the inventory saw the deletion, as the directory it was taken from. The image's
link puts back what Ubuntu ships, so it is no line of the list. A `.list` file is the package's
data member, so a path dpkg lists is a path the package shipped; telling the two apart by md5sums
or the `.deb`'s contents (#518) would find nothing more.
`optimize-systemd.sh` also re-made Ubuntu's own `sockets.target.wants/ssh.socket` and removed an
`ssh.service` enable nothing makes; those two changed nothing and were deleted (2026-11-22).

## Categories

| Category | Means | On the goal clock? |
|---|---|---|
| removed | The work never happens in a workspace, because this machine has nothing for it to do, or a workspace does not need it. | It is gone, not moved. |
| deferred | The work still happens, after the first login. The row says when and what a user notices. | Moved off the clock, on purpose, and said so. |
| reordered | The same work, started earlier or ordered differently. It still runs before or beside the first login. | On the clock. |
| configuration | A setting that changes behaviour, not boot work. | No boot work moves. |
| added | Something the machine needs that Ubuntu does not ship. | Whatever it costs is measured. |
| identity | Removed because every VM booted from the image would share it (AGENTS.md, "No identity in the base image"). | Correctness. |

Evidence uses `docs/boot-time.md`'s words: *measured* (its own arm in spin's shape), *group* (an
arm that took back its group), *lane* or *ladder* (another shape or login), *laptop*,
*mechanism* (what it removes is visible, no goal number timed it), *function* (a correctness or
security reason, not boot time), *unmeasured*. A Δ is the Δp50 of taking the change back, with its
95% interval; positive means the change earns that much.

## Identity

| Deviation | Category | Why | Evidence | A workspace gives up |
|---|---|---|---|---|
| `/etc/machine-id` present and empty | identity | systemd makes a machine ID at boot when the file is empty. A value baked in would be every VM's. | function; asserted by `build.sh` | Nothing. Every boot is a first boot. |
| no `/etc/hostname`, `/etc/resolv.conf`, `/var/lib/dbus/machine-id`, `/var/lib/systemd/random-seed`, SSH host keys | identity | The same reason. The guest bind-mounts a `resolv.conf` and refuses to mount over a file that is not there. | function; asserted by `build.sh` | Nothing; whoever runs the VM hands it these. |
| `systemd-firstboot.service` masked | identity | Every boot is a first boot (empty machine-id), so it would run every boot. Identity comes from whoever runs the VM. | function | No first-boot prompt for locale, time zone or root password. |
| `systemd-machine-id-commit.service` masked | identity | It writes the transient machine ID to disk, which would make a VM's ID survive into its overlay's next boot. | function | Nothing. |
| `systemd-random-seed.service` masked | identity, removed | A saved seed in the base would be shared. virtio-rng seeds the kernel's RNG, and a restored guest reseeds through vmgenid. | function; one of group C-masks | Nothing. |
| `spin-machine-sshd-keygen.service`, `sysinit.target.wants/spin-machine-sshd-keygen.service`, `sshd@.service.d/keygen.conf` | added, reordered | Host keys are identity, so the image ships none. Ubuntu's `sshd-keygen.service` carries `ConditionFirstBoot=yes`, which never holds in time here, so without this unit `ssh.service` fails. It makes the `ssh-mldsa44-ed25519` composite only, from the boot's first dispatch (`DefaultDependencies=no`), so the key is made beside the rest of the boot and not inside the first login. Every sshd, including the per-connection `sshd@` for vsock, waits for it. It does not run when spin's handoff has placed spin's key at `/run/spin/ssh/ssh_host_ed25519_key`, a composite under Ed25519's file name since spin-stack/spin#2864 (#515). | One key: measured, −5.0 [−8.3, −1.8] (lab 44979726719). From the first dispatch: lane 489 → 468 (lab 43483372488); in spin's shape, taken back: −0.8 [−10.5, +3.5], not a gain (lab 45034963004). Skipped on spin's path: −6.9 [−9.6, −2.4] (lab 45086250796, #515). | Nothing: the composite is the one host key spin uses. |

## Packages

The `Packages=` list in `image/mkosi.conf` is what a workspace finds. mkosi installs what is
listed and its dependencies, with no recommends and no Ubuntu metapackage. Against Ubuntu 26.04's
minimal cloud image (`ubuntu-26.04-minimal-cloudimg-amd64-root.manifest`, 2026-11-22), the image
has 635 packages against 293 (217 before #512, 224 before #767, 235 before #1240, 294 before #1264,
302 before uv and #1266's packages, 310 before #1281, 334 before #1286, 377 before the desktop).

| Deviation | Category | Why | Evidence | A workspace gives up |
|---|---|---|---|---|
| systemd rebuilt with `stage1`, its tools linked static | configuration | No BPF framework means no BPF verifier run in PID 1 at every boot, and no restrict-fs program that failed to load under lockdown. | ladder: first login −47, −38, −47 (labs 44531842773, 44537549305, 44538877783) | systemd's BPF features (`RestrictFileSystems=`, `SocketBind*=`, `IPAddress*=` filters by BPF), SELinux, audit, homed, cryptsetup. A same-source package such as `systemd-container` or `systemd-resolved` cannot be installed. |
| OpenSSH rebuilt with `userauth-delay-failures.patch` | configuration | OpenSSH waits a minimum time on every authentication, a success included. The patch keeps the wait for failures only. | measured: restored −13.6 [−14.9, −9.8], cold −9.4 [−15.8, −2.6] (labs 44983986606, 44983986575) | Nothing: a failure still waits, so a timing oracle on failures is unchanged. |
| GNU coreutils, not uutils | configuration | On 2026-10-19 OSV listed 21 findings against `rust-coreutils` 0.10.0 with no fix in the archive, none against GNU's. | function | Nothing. |
| `sudo`, not `sudo-rs` | configuration | Named in the list; `sudo-rs` is the minimal image's default. | unmeasured, no recorded reason | Nothing known. |
| `dbus-broker`, not `dbus-daemon` | configuration | The broker is what Ubuntu's systemd prefers; it is smaller and starts faster. | unmeasured | Nothing known: the bus and its activation are the same. |
| `bubblewrap`, `socat`, `ripgrep` | added | What Codex's and Claude Code's sandboxes need to run a command: bwrap, socat as the proxy, rg to find the files to protect (#221). | function | Nothing. |
| The docker-ce packages (`docker-ce`, `docker-ce-cli`, `docker-ce-rootless-extras`, `containerd.io`, `docker-buildx-plugin`, `docker-compose-plugin`), from Docker's pool for resolute | added | Docker and containerd in a workspace. Each `.deb` is pinned by version and SHA-256 in `versions.yaml` and checked before it is installed, so a build installs those bytes or fails. | function | Nothing; `apt upgrade` in a workspace moves them to what Docker's repository serves then. |
| `tzdata`, `e2fsprogs`, `fuse3` | added | Zones by name, formatting a hotplugged disk, FUSE for a user ("The package list"). | function | Nothing. |
| `python3`, `python3-pip`, `python3-venv`, and build-essential's packages without it (`gcc`, `g++`, `libc6-dev`, `libcrypt-dev`, `dpkg-dev`) | added | Python with a working pip, and a C and C++ toolchain: what a workspace reached for first and had to install ("The package list"). | ssh-first: first login +1.7 [−9.2, +10.9], within noise (lab 50692538892); no unit enabled | Nothing. |
| `fd-find`, `tree`, `fzf`, `zsh`, `tmux`, `bc` | added | zsh is a shell spin's settings offer, tmux is what Claude Code asks for to put agents in panes, and the rest are everyday tools ("The package list"). | ssh-first: first login +2.7 [−12.3, +11.7], within noise (lab 51333852618); no unit enabled | Nothing. |
| `rsync`, `vim-tiny`, `lsof`, `sqlite3`, `zip` | added | Tools a person or an agent reaches for in a workspace's first minute ("The package list"). | function; no unit enabled | Nothing. |
| `/usr/local/bin/fd` → `/usr/bin/fdfind` | added | Ubuntu names fd-find's binary `fdfind`. People and agents type `fd`. | function | Nothing. |
| Task, git-lfs, gh, BuildKit in `/usr/local/bin` (`/usr/local/bin/task`, `/usr/local/bin/git-lfs`, `/usr/local/bin/gh`, `/usr/local/bin/buildctl`, `/usr/local/bin/buildkitd`, `/usr/local/bin/buildkit-runc`, `/usr/local/bin/buildkit-cni-bridge`, `/usr/local/bin/buildkit-cni-firewall`, `/usr/local/bin/buildkit-cni-host-local`, `/usr/local/bin/buildkit-cni-loopback`) | added | Tools a workspace expects, at versions pinned by SHA-256 in `versions.yaml`. gh is GitHub's release and not the archive's, which is 2.46.0, from 2024. | function | Nothing; `apt` does not know them, so `apt upgrade` leaves them. |
| uv in `/usr/local/bin` (`/usr/local/bin/uv`, `/usr/local/bin/uvx`) | added | uv runs Python tools and scripts where Ubuntu's pip refuses to install (PEP 668). Upstream's release, pinned by SHA-256 in `versions.yaml` ("The package list"). | function | Nothing; `apt` does not know it, so `apt upgrade` leaves it. |
| Go, Node with npm and npx, and pnpm, in `/usr/local/share/mise/installs/`, and mise's shims to them (`/usr/local/share/mise/shims/go`, `/usr/local/share/mise/shims/gofmt`, `/usr/local/share/mise/shims/node`, `/usr/local/share/mise/shims/npm`, `/usr/local/share/mise/shims/npx`, `/usr/local/share/mise/shims/pnpm`, `/usr/local/share/mise/shims/pn`, `/usr/local/share/mise/shims/pnpx`, `/usr/local/share/mise/shims/pnx`) | added | A Go or Node project works in its first minute. Pinned by SHA-256 in `versions.yaml` ("Go, Node and mise"). | ssh-first: first login +3.1 [−2.9, +9.7], within noise (lab 51694206524); `boot:workspace`, `boot:logind` | Nothing; `apt` does not know them, so `apt upgrade` leaves them. |
| mise (`/usr/local/bin/mise`), its configuration (`/etc/mise/config.toml`) and the file that turns its self-update off (`/usr/local/lib/mise/mise-self-update-instructions.toml`) | added | The version a repository declares wins inside it, and `sudo mise install` brings one the image does not have ("Go, Node and mise"). | function; `boot:workspace` | `mise self-update`: mise moves with the image. |
| `/etc/environment`, `/etc/systemd/system.conf.d/10-mise.conf` | configuration | mise's shims first on `PATH`, and `MISE_DATA_DIR`, for logins, commands over ssh, users' managers and units ("Go, Node and mise"). | function; `boot:workspace`, `boot:logind` | Nothing. |
| `cmake`, `meson`, `ninja-build`, `pkgconf`, `libglib2.0-bin` | added | What a repository's native build asks for beside the compiler, and `gdbus` ("Go, Node and mise"). | function; no unit enabled | Nothing. |
| `poppler-utils`, and the GnuPG that comes with it | added | Claude Code turns a PDF's pages into images with its pdftoppm, and asks for the package by name ("The package list"). GnuPG's user sockets are masked ("Units masked"). | ssh-first: first login −1.5 [−3.7, +1.1], within noise (lab 51805459005); `boot:workspace` | Nothing. |
| The desktop: KasmVNC's X server, openbox, tint2, LXTerminal, PCManFM, jgmenu, Chromium, FFmpeg and fonts | added | What a person opens as their workspace's own machine on a screen, and an agent sees and drives ("The desktop"). KasmVNC and Chromium are not in Ubuntu's archive: each `.deb` is pinned by version and SHA-256 in `versions.yaml` and checked before it is installed. | function; no unit enabled; `boot:workspace` | Nothing. |
| `/usr/libexec/spin-machine-pressure` | added | The pressure probe's guest half (docs/machine.md, "Pressure"). | see `spin-machine-pressure.service` | Nothing. |
| Not installed, compared with the minimal cloud image | removed | A workspace boots in a VM spin provides: no cloud-init, netplan, snapd, apport, unattended-upgrades, ubuntu-pro-client, kbd and console-setup, microcode (the host's), lxd agents, or time daemon (chrony; time is the host's). | function | See the next table. |

What a workspace notices among the packages the minimal cloud image has and this one does not,
checked in a booted release by `task boot:workspace`:

| Not installed | What a workspace notices |
|---|---|
| `lsb-release` | No `lsb_release`, which some install scripts call; `/etc/os-release` is there. |
| `xxd`, `screen`, `fdisk`, `parted`, `usbutils` | The tools are absent. |
| `systemd-resolved` | Name resolution is `files dns` from a `resolv.conf` the guest is handed; no `resolvectl`, and it cannot be installed (see systemd above). |

Restoring any of these is a decision with no boot cost to measure (a package's files are not on
the boot path unless it enables a unit), left open in #512.

## Files removed

| Deviation | Category | Why | Evidence | A workspace gives up |
|---|---|---|---|---|
| `/usr/share/doc/` (copyright files kept until collected), `/usr/share/man/`, `/usr/share/info/` | removed | Size: every overlay and every host page cache reads the same base, and nobody reads documentation in a workspace. | mechanism (size) | `man` pages. `man-db` is not installed either. |
| `/var/lib/apt/lists/` | removed | The package lists are ~50 MB and stale the day after the build. | mechanism (size) | `apt install` fails with "Unable to locate package" until `apt update` has run once. |
| `/var/cache/apt/`, `/var/cache/apt/archives/` | removed | The build's downloaded `.deb`s. | mechanism (size) | Nothing. |
| `/var/log/apt/*`, `/var/log/dpkg.log`, `/var/log/alternatives.log`, `/var/cache/apt/*.bin`, `/var/cache/ldconfig/aux-cache` | removed | The build's own record of itself: logs stamped with the build's wall clock, and apt's and ldconfig's caches, which hold the files' times. Two builds of one commit differed in these and nothing else of the tree (v20261123.08 and v20261124.01, 2026-11-25). apt and ldconfig make their caches again on first use. | mechanism (reproducibility) | The image's install history in `dpkg.log` and apt's history; `packages.txt` beside the image lists what was installed. |
| Of `/usr/share/fonts/`, `NotoSerifCJK-*.ttc`; of `/usr/lib/chromium/`, `libVkLayer_khronos_validation.so` and `libVkICD_mock_icd.so` | removed | Size: 74 MiB ("The desktop"). | function | Chinese, Japanese and Korean in a serif face, until `apt-get install --reinstall fonts-noto-cjk`: the sans one draws it. Vulkan's developer checks in Chromium. |
| `/etc/update-motd.d/00-header`, `/etc/update-motd.d/10-help-text`, `/etc/update-motd.d/50-motd-news` | removed | See the MOTD row under "Login". | | |

## Units masked

Masked means linked to `/dev/null` in `/etc/systemd/system`: the unit never starts, whatever wants
it. A mask is not free. A masked unit is still loaded, as masked, when another names it, which is
why masking units that were never started measured nothing (docs/boot-time.md, "Measured and
rejected").

The sixteen masks of group C-masks were taken back together in spin's shape: cold first login
+57.5 [+49.0, +63.0] (lab 44818953987). That is the group's worth; which of the sixteen earns it
was not separated. Each is also something this machine has no use for, which the row says.

| Deviation | Category | Why | A workspace gives up |
|---|---|---|---|
| `systemd-journal-flush.service` | removed | The journal is volatile (see journald below), so there is nothing to flush to. | Nothing beyond the volatile journal. |
| `systemd-fsck-root.service` | removed | The root is a fresh qcow2 overlay over a base checked at build time. ext4's journal still replays at mount. | No `fsck` of the root at boot after an unclean shutdown; journal recovery still runs. |
| `systemd-modules-load.service`, `modprobe@configfs.service`, `modprobe@drm.service`, `modprobe@fuse.service`, `modprobe@efi_pstore.service` | removed | configfs is built in and the kernel has no drm or efi_pstore. fuse is a module that loads when `/dev/fuse` is first opened ("Kernel modules"), not at every boot. Nothing names a module to load at boot. | Nothing: FUSE loads when it is used. |
| `systemd-hibernate-clear.service` | removed | No hibernation in a VM. | Nothing. |
| `systemd-pstore.service` | removed | No pstore backend: no EFI, and `efi_pstore` is not built. | Nothing. |
| `systemd-random-seed.service` | identity | Under "Identity". | Nothing. |
| `systemd-pcrlogin@.service` | removed | New in systemd 262: on a measured OS logind starts it at each user's first login, before the user's runtime directory and service manager, which are ordered after it, and it measures the user record into the `login` NvPCR. A machine with a TPM is a measured OS (`systemd.tpm2_measured_os=1`, #791), so it put `systemd-pcrextend`, from the TPM2 build, libcrypto and tpm2-tss on the first login's path. Against main with `--tpm`, cold first login +24.1 [+19.8, +28.5] and QEMU RSS +8.0 MiB with it, +5.0 [+0.6, +8.8] and +2.1 MiB masked (bench, spin's shape, 100 a side, lab 45862592487). logind treats a masked unit as no measurement and logs it at debug. A machine without a TPM never starts it. | No `login` NvPCR measurement. 259 made none either. |
| `systemd-journalctl.socket`, `/etc/systemd/user/systemd-journalctl.socket` | removed | New in systemd 262 and wanted by `sockets.target` in both managers: a Varlink server, `io.systemd.JournalAccess`, that runs `journalctl --system` or `--user` for each connection. Root's manager starts in the boot and the first login waits for it, so its socket is on the login's chain. Against main's 262, both masked: accept to login −2.0 [−3.3, −1.0], console prompt −5.1 [−8.0, −2.8], cold first login −2.9 [−5.2, +0.2] within noise (bench, spin's shape, 100 a side, lab 45885609644, #794). `systemd-sysinstall.socket`, the other socket 262 adds, read −0.3 [−2.9, +2.7] in the same run and is left as shipped. | The `io.systemd.JournalAccess` Varlink API. `journalctl` reads the journal's files itself and is unchanged. 259 had no such socket. |
| `/etc/systemd/user/gpg-agent.socket`, `/etc/systemd/user/gpg-agent-ssh.socket`, `/etc/systemd/user/gpg-agent-browser.socket`, `/etc/systemd/user/gpg-agent-extra.socket`, `/etc/systemd/user/dirmngr.socket`, `/etc/systemd/user/keyboxd.socket` | removed | GnuPG comes with poppler-utils ("The package list"), and its packages enable these six in every user's manager. Root's starts in the boot and the first login waits for its `sockets.target`, so they are on the login's clock: once it listens, `gpg-agent.socket` runs `systemctl --user set-environment`, and `gpg-agent-ssh.socket` a shell, gpgconf and awk. Against main, cold first login with them +8.2 [+5.8, +11.0], console prompt +36.8 [+33.5, +40.3] and QEMU RSS +6.3 MiB; masked, first login −1.5 [−3.7, +1.1] and RSS +0.3 MiB, both within noise (bench, spin's machine, 200 a side, lab 51805459005, #1286). gpg starts its agent and dirmngr itself when no socket is there. | An agent that systemd starts and stops. The one gpg starts belongs to the session it ran in: it outlives the logout, and keeps the user's manager with it, until `gpgconf --kill all`. Using it as ssh's agent takes a `gpgconf --launch gpg-agent` first. |
| `sys-kernel-debug.mount`, `sys-kernel-tracing.mount` | removed | Not mounted at boot. | debugfs and tracefs are not mounted. debugfs mounts by hand (`mount -t debugfs nodev /sys/kernel/debug`). tracefs cannot be used: the kernel runs `lockdown=confidentiality`, which keeps every file out of it, so `/sys/kernel/tracing` has no `trace` whether or not the unit is masked or tracefs is mounted. `boot:workspace` checks both (lab 45036254377). |
| `systemd-tmpfiles-setup-dev.service`, `systemd-tmpfiles-setup-dev-early.service` | removed | They create static device nodes for modules not yet loaded, and every tmpfiles rule under `/dev`. The one module with a node, fuse, gets it from `spin-machine-static-nodes.service`, which creates only what depmod's `modules.devname` names, after the first login ("Kernel modules"). | Nothing. |
| `kmod-static-nodes.service` | deferred | It writes the modules' static nodes as a tmpfiles rule, and holds `sysinit.target`, so the first login: with the modules in the image, first login +5.8 ms [+1.4, +12.3] against main's kernel without them, where the kernel with `MODULES` alone read −2.3 [−6.0, +4.8] (bench, spin's shape and login, 30 a side, lab 45760766064). `spin-machine-static-nodes.service` does its work in `multi-user.target` ("Kernel modules"). | `/dev/fuse` appears when the boot's rest runs, after the first login's units, not before. |
| `dev-hugepages.mount` | removed | No huge pages are configured. | No `/dev/hugepages`; a program that wants it mounts hugetlbfs by hand. |
| `dev-mqueue.mount` | removed | The kernel has POSIX message queues and the syscalls work without the mount. | No `/dev/mqueue` to list queues in. |
| `systemd-timedated.service` | configuration | Time is the host's. timedated would let a session set a clock it does not own. It is bus-activated, never part of the boot, so the mask costs and saves no boot time. | function | `timedatectl` fails ("Unit dbus-org.freedesktop.timedate1.service is masked"). A restored guest's clock is stepped by spin (spin-stack/spin#1498). |

**TPM2's units are in the image but not wanted by the boot (#767).** The TPM2 build's package
links `systemd-pcrmachine`, `systemd-pcrphase`, `systemd-pcrphase-sysinit`, `systemd-pcrproduct`,
`systemd-pcrnvdone`, `systemd-tpm2-setup-early` and `systemd-tpm2-setup` into `sysinit.target.wants`,
and `systemd-pcrextend.socket` and `systemd-pcrlock.socket` into `sockets.target.wants`. Every one
was `ConditionSecurity=measured-uki` in 259, which only a boot through systemd-stub passes, and
this machine boots a kernel through qboot (spin-stack/machine#742); in 262 they are
`measured-os`, which a machine with a TPM passes, since it boots with `systemd.tpm2_measured_os=1`
(#791), and a machine without one never does. Loaded and skipped, they cost the cold first login +3.2 [−0.3, +7.1] (60 a side, lab
45843865731; +6.4 [+0.9, +10.3] at 30, lab 45839499964), and masked, which still loads them, +4.6
[+1.5, +10.2] (40 a side, lab 45841667450). So the package does not carry those links: the
Dockerfile drops their rows from `debian/systemd-tpm.install` and `tpm2.mk` does not copy them, and
nothing is masked. A machine with a TPM measures only what its initrd runs, `enter-initrd` and
`leave-initrd` into PCR 11 (#773). Without them, −0.1 [−3.3, +2.9] against main (lab 45843865731). The units
themselves are there, and so are `initrd.target.wants/systemd-pcrphase-initrd.service`, which
dracut takes into a measured initrd, and the factory-reset and storage-target-mode wants, which a
boot never reaches. A workspace gives up nothing: a machine that wants the root file system's phases
measured as well enables them with `systemctl add-wants`.

The units of `ConditionNeedsUpdate` (`ldconfig`, `systemd-sysusers`, `systemd-hwdb-update`,
`systemd-journal-catalog-update`, `systemd-update-done`) are not masked: they skip themselves on
the image's update stamps. See "The update stamps".

The distribution's background maintenance timers:

| Deviation | Category | Why | Evidence | A workspace gives up |
|---|---|---|---|---|
| `apt-daily.timer`, `apt-daily-upgrade.timer` | removed | They take the apt and dpkg locks, so a workload's own `apt install` fails with `Could not get lock /var/lib/dpkg/lock-frontend` at a moment its logs do not explain, and they reach the archive unasked. All five timers carry `Persistent=true`, so a VM resumed after a week catches up at the moment it is handed a workload. | function | No unattended package lists or upgrades. |
| `motd-news.timer` | removed | Its script was deleted with the MOTD, so it could only fail. | function | Nothing. |
| `dpkg-db-backup.timer` | removed | It copies the dpkg database daily. The release carries `packages.txt`. | function | No daily copy of `/var/lib/dpkg/status` in `/var/backups`. |
| `fstrim.timer.d/spin.conf` | configuration | fstrim hourly, not weekly, with up to 10 minutes' random delay. What a guest deletes stays allocated in its overlay and in the host's page cache until a trim reaches it: 657 MB to 21 MB on disk, 657 to 20 MB in the cache (run 36815822140). | measured (memory, not boot) | Nothing; a trim with nothing to give back is cheap. |

## Generators and tmpfiles rules turned off

Group C-generators, taken back together: cold first login +16.7 [+11.6, +23.3] (lab 44818953987).
The group counted 8 generators: the first 6 below, and `systemd-sysv-generator` and
`systemd-rc-local-generator`, which systemd 262 no longer has: upstream removed SysV init script
support in v260 (#791).

| Deviation | Category | Why | A workspace gives up |
|---|---|---|---|
| `systemd-fstab-generator` | removed | There is no `/etc/fstab`; the root comes from the kernel command line, other disks are attached and mounted by whoever attaches them. | An `/etc/fstab` written in a workspace is ignored at the next boot. Mount units in `/etc/systemd/system` still work. |
| `systemd-debug-generator` | removed | It implements `systemd.mask=`, `systemd.wants=` and the debug shell from the command line. | Those command-line switches do nothing. The lab masks with links for this reason. |
| `systemd-hibernate-resume-generator`, `systemd-system-update-generator`, `systemd-factory-reset-generator` | removed | No hibernation, no offline updates, no EFI. | Nothing. |
| `systemd-gpt-auto-generator` | removed | Ubuntu masks it too, and mkosi deletes Ubuntu's mask ("The inventory"), so the image makes the link again. The root is a partitionless filesystem named on the command line; there is no GPT and no EFI to discover partitions from. Not a line of `image/deviations.txt`. Group C-generators took the image's link away, which runs the generator Ubuntu does not, so the group's number includes a cost Ubuntu's image does not pay. | Nothing. |
| `systemd-tpm2-generator` | removed | It makes `tpm2.target` wait for a TPM that the firmware announces and no driver has bound yet, for a TPM driver that is a module. This kernel builds its TPM drivers in (`CONFIG_TCG_CRB=y`, `CONFIG_TCG_TIS=y`), so a TPM is bound before PID 1 runs, and under qboot `systemd-analyze has-tpm2` says `-firmware`: the generator does nothing, with or without a TPM. It is the one piece of the TPM2 build (#767) the boot runs, and it loads libsystemd-shared-tpm2 and libcrypto and dlopens tpm2-tss. Against main, cold first login with it +10.2 [+6.4, +13.1] and QEMU RSS +6.0 MiB, without it +6.4 [+0.9, +10.3] and +0.1 MiB (bench, spin's shape, no TPM, 30 a side, lab 45839499964). | Nothing: a TPM whose driver is a module would not be waited for, and this kernel has none. |
| `/etc/systemd/user-generators/systemd-xdg-autostart-generator` | removed | It turns the XDG autostart `.desktop` files of a graphical session into user units, in every user manager's start. Root's manager starts in the boot and the first login waits for it, so the generator was on the login's clock: 1.6 ms of CPU (lab 45062836688). Not in group C-generators: measured alone, first login −3.8 [−6.2, −0.7], accept to login −6.1 [−9.0, −0.3], 100 a side (bench, spin's shape and login, against v20261122.06, lab 45070150688, #527). | A `.desktop` file in `/etc/xdg/autostart` or `~/.config/autostart` starts nothing. A workspace has no graphical session to start one in. |
| `systemd-pstore.conf`, `systemd-network.conf` (tmpfiles) | removed | No pstore, no networkd. | Nothing. |
| `systemd-nologin.conf` (tmpfiles) | reordered | It writes `/run/nologin` at boot, and `systemd-user-sessions` removes it late in the boot. Until then `pam_nologin` refuses every user, and the first login arrives before that ("Access denied for user spin by PAM account configuration"). Shutting down still writes it. | lane: part of 478 → 402 (lab 43518915618) | Nothing: logins are refused at shutdown as before. |

## The first login's lane: units reordered

These change when units start, not what they do. All of it still runs before or beside the first
login, on the clock. `DefaultDependencies=no` takes a unit out of the wait for `sysinit.target`
and `basic.target`; each of these drop-ins keeps `Conflicts=shutdown.target` and
`Before=shutdown.target`, so the unit still stops at shutdown.

| Deviation | Category | Why | Evidence | A workspace gives up |
|---|---|---|---|---|
| `ssh.socket.d/10-lane.conf`, `ssh.service.d/10-lane.conf`, `sshd-keygen.service.d/10-lane.conf` | reordered | spin's login reaches `ssh.service` through 127.0.0.1:22. ssh.service is ordered after Ubuntu's `sshd-keygen.service`, whose job waits for its ordering before its condition fails, so all three leave the default dependencies. | measured with the two rows below: −59.4 [−65.9, −56.2] with the probe's forwarder early as well (lab 44805051310); in a second run, the image's half alone −17.4 [−25.0, −8.5] and with the forwarder early −68.5 [−78.0, −61.8] (lab 44807457606), each against its own run's release | Nothing. |
| `systemd-logind.service.d/30-privatetmp.conf`, `dbus-broker.service.d/30-privatetmp.conf` | reordered | `PrivateTmp=` orders a unit after `systemd-tmpfiles-setup.service`. | the same | logind and the bus share the machine's `/tmp` (read-only to logind under `ProtectSystem=strict`). |
| `systemd-udevd.service.d/20-startup.conf`, `systemd-udev-trigger.service.d/20-startup.conf` | reordered | udev and its coldplug at `StartupCPUWeight=1` while the boot runs, so the login started beside them gets the one vCPU first. | the same | The console prompt 51 ms later (the serial getty waits for `dev-ttyS0.device`, which the coldplug announces). |
| `systemd-udevd.service`, `systemd-udev-trigger.service` (copies without `Before=sysinit.target`) | reordered, deferred | A drop-in cannot remove an ordering, so the image carries the units without that line. udevd at the lowest weight then no longer holds `sysinit.target`, `basic.target` and spin's supervisor. udevd becomes ready after the first login (at ~342 ms on the guest's clock, against the login's ~290). | measured: cold −48.6 [−51.7, −42.6], restored −2.0 [−8.0, +4.7] (labs 44987412171, 44987412210) | Deferred: udev's coldplug finishes after the first login. A device that only udev's rules prepare (permissions, symlinks under `/dev/disk/by-*`) appears a few tens of ms after the first login, not before it. A checkpoint taken with udev still at work needs QEMU's patch 0005 (#452). |
| `systemd-udev-trigger.service.d/10-coldplug.conf` | removed | The coldplug replays only the subsystems something here uses: block, net, virtio, misc, input (logind's power button), rtc, ptp, cpu (a core attached before systemd starts), and ttyS0. | group C-coldplug: cold +14.9 [+8.2, +19.8] (lab 44818953987) | Devices of other subsystems present at boot get no udev add event: no rules run for them until a later event. A USB or PCI device passed through at boot is not set up by udev. |
| `systemd-logind.service.d/10-lane.conf`, `systemd-logind-varlink.socket.d/20-lane.conf`, `user-runtime-dir@.service.d/10-lane.conf`, `user@.service.d/10-lane.conf`, `dbus.socket` (a copy without `After=sysinit.target`) | reordered | A login waits for logind, its runtime directory and its manager; none of them need what `sysinit.target` and `basic.target` gather. | measured: +16.5 [+9.8, +20.4] cold, +11.0 [+6.2, +18.8] prestarted, restored in noise (lab 45034963004); lane, two vCPUs: 478 → 402 with the rows above (lab 43518915618) | Nothing known: logind, the bus and the managers run the same units, earlier. |
| `systemd-logind-varlink.socket.d/10-seats.conf` | configuration | Makes `/run/systemd/seats` before logind is reached. Without it, a login that arrives before logind has run gets no session, `XDG_RUNTIME_DIR` unset, and no error (2026-09-12). | function; `boot:logind` | Nothing. |
| `sshd-vsock.socket.d/10-lane.conf`, `sshd@.service.d/10-lane.conf` | reordered | The image's own vsock login, `login=lane` in the probes. spin's path does not use it. | lane | Nothing. |
| `ssh.service.d/20-no-config-test.conf` | removed | Ubuntu's ssh.service runs `sshd -t` before it starts. The check stays on reload. | measured: −3.2 [−7.2, −0.8], 60 a side (lab 44977044826) | A broken `sshd_config` fails at start rather than in a pre-check; the error is sshd's own. |
| `default.target` → `spin-machine-login.target`, `spin-machine-boot-rest.service` | reordered, deferred | The boot's default target holds only what the first login needs. `multi-user.target`, and with it `sysinit.target`, `basic.target`, udev, tmpfiles, sysctl, the sockets, the timers and the getty, starts 0.4 s after those units are up. See "The first login's target". | measured on v20261123.02, 40 a side: first login −21.5 [−26.4, −15.5] (lab 45098372930); restored +1.1 [−6.0, +5.2] evicted, +2.2 [−10.6, +12.9] cached (lab 45098372897). The 0.4 s, on spin's machine: first login −160.6 [−168.9, −148.5] (lab 50551467595) | Deferred: everything outside the target runs right after its units are up, not before them. A device udev prepares, `/run/utmp`, sysctls, docker's socket and the serial getty come tens of ms later (console prompt +15.5). |
| `/usr/libexec/spin-machine-init` as `/sbin/init`, `/usr/lib/spin-machine/boot-reads` | added | PID 1 runs a 9 KiB program before systemd that asks for the first login's ~290 files at once and execs systemd. The boot read them one 4 KiB page at a time, and the one vCPU sat idle for each. See "PID 1's first program". | measured on v20261218.01, spin's login: first login −28.5 [−35.2, −21.0], p50 730 → 702, 30 a side (lab 50234307001); QEMU's RSS in noise | Nothing. A file the list names that a workspace changed is read ahead as it is; one it deleted is skipped. `/sbin/init` is `systemd-sysv`'s link, so reinstalling that (held) package boots systemd directly, as before, without the reads ahead. |

## Login

| Deviation | Category | Why | Evidence | A workspace gives up |
|---|---|---|---|---|
| `/etc/pam.d/common-session` (sessions of class `user-early`) | reordered | logind answers a session of class `user` only after `systemd-user-sessions` ran, at the end of the boot. `user-early` waits for the user's manager and not for the boot, so the first login's own `systemctl --user` finds its manager (#467). | measured: first login +4.7 [−0.2, +12.2] at 40 a side, restored −10.8 [−15.9, −6.6]; the lane's login as spin +29.7 [+22.8, +42.1] (labs 45031644179, 45031644114, 45031687433) | Nothing. |
| `/var/lib/systemd/linger/root` | reordered | spin logs in as root, and root's manager starts in the boot, so the first login does not wait for a whole `systemd --user` start. spin (uid 1000) does not linger: its manager starts at its own first login. | the row above | spin's own first login waits for its manager (+29.7 ms on the lane, above). root's manager runs from boot and holds ~a few MiB. |
| `/etc/environment.d/10-user-sockets.conf`, `/etc/systemd/user/dbus.socket.d/10-env.conf`, `/etc/systemd/user/ssh-agent.socket.d/10-env.conf` | reordered | The manager reads its sockets' environment once, instead of each socket running `systemctl --user set-environment` while a login waits. | measured: first login +19.6 [+15.9, +25.6] without it (lab 45031644179) | Nothing: `DBUS_SESSION_BUS_ADDRESS` and `SSH_AUTH_SOCK` are set as before. |
| `/etc/pam.d/sshd`, `/etc/pam.d/login` (`pam_motd` commented out), `/etc/motd` (empty) | removed | The distribution's MOTD scripts check for updates, count reboots and advertise a subscription: network calls and package queries in every login. | ladder: −12 on the first login (#240) | No MOTD. |
| `/etc/ssh/sshd_config`, `/etc/ssh/sshd_config.d/10-spin-user-ca.conf` | configuration | Certificates are the only way in: `PasswordAuthentication no`, `TrustedUserCAKeys` naming the file spin's supervisor writes. `PermitRootLogin yes` because spin logs in as root, by certificate. | function (docs/machine.md) | No password logins. |
| `/etc/ssh/sshd_config.d/10-spin-kex.conf` | configuration | One key exchange, `mlkem768x25519-sha256`: post-quantum, and as cheap as curve25519 (40 against 39 ms a login), where sntrup761 took 104 (lab 43479854381). | measured (login cost) | A client older than OpenSSH 9.9 or golang.org/x/crypto/ssh v0.38.0 is refused (`image/README.md`). |
| `/etc/ssh/sshd_config.d/10-spin-signatures.conf` | configuration | Post-quantum signatures and no classical one beside them (#908, spin-stack/spin#2318), as spin's own SSH: the host key `ssh-mldsa44-ed25519`, user keys that and a security key's Ed25519 (`sk-ssh-ed25519`), each bare or certified, and CAs that sign with the composite. | function (spin-stack/spin#2318) | Nothing: these are the keys spin uses. |
| `/etc/sudoers.d/spin` | configuration | spin has no password, so sudo asks for none. The boundary is the VM. | function | Nothing. |
| `getty@.service.d/term.conf`, `serial-getty@.service.d/term.conf` | configuration | The kernel command line sets `TERM=dumb` so that systemd does not query the console. A login on the console would inherit it; these give the getty `linux` and `vt220`. | function | Nothing. |

## Services, sockets and configuration

| Deviation | Category | Why | Evidence | A workspace gives up |
|---|---|---|---|---|
| `containerd.socket`, `sockets.target.wants/containerd.socket`; `multi-user.target.wants/docker.service` and `multi-user.target.wants/containerd.service` removed | deferred | dockerd and containerd start at the first connection to their socket, not at boot: when a workspace first runs `docker` (or anything that dials `/run/docker.sock` or containerd's socket), never before, and never if it does not. A checkpoint taken before that holds neither daemon. | measured: +13.9 [+11.4, +18.2] cold, +55.7 [+12.0, +73.9] restored, +40.7 [+33.5, +59.0] restored into prestarted (lab 45034963004) | Deferred: the first `docker` command waits for dockerd and containerd to start, 0.47 s from the command to `docker info` answering on two vCPUs (`boot:workspace`, lab 45036254377; one vCPU not timed). Later commands do not wait. docker is started by Docker's own `docker.socket`, 0660 and group docker, which `spin` is in. The image's own unit (0666, group root, since the first commit with no recorded reason) let any local uid reach a daemon that is root on the guest, and was deleted (#509): first login +1.7 [−5.3, +10.0], restored +0.4 [−0.6, +1.3] evicted, within noise (bench, spin's shape and login, 20 a side, labs 45111147182, 45111147449). |
| `spin-machine-static-nodes.service`, `multi-user.target.wants/spin-machine-static-nodes.service`, and `/usr/lib/modules/<release>` | added | The kernel's modules and depmod's files, signed by a release, and the static nodes `modules.devname` names, created in the boot's rest: `/dev/fuse` is there before fuse loads, and opening it loads fuse ("Kernel modules", #736). | measured, against main's kernel without modules: first login −0.4 [−5.2, +7.0] (30 a side, lab 45761349799), restored login +0.4 [−0.5, +2.1] evicted, −0.1 [−1.3, +0.7] cached, the state +2.6 MiB (20 a side, lab 45761349927) | Nothing. A module spin-stack did not sign does not load, as no module did before. |
| `/etc/docker/daemon.json` | configuration | Container logs rotate at 10 MB, 3 files, so a long-running container does not fill the overlay; default address pools of /24s. | function | Nothing. |
| `/etc/apt/sources.list.d/docker.sources`, `/etc/apt/keyrings/docker.asc` | added | Docker's repository, so `apt upgrade` updates docker in a workspace. The key is a file in `rootfs/` (fingerprint `9DC858229FC7DD38854AE2D88D81803C0EBFCD88`, no expiry), not fetched at build: the build installs the pinned packages by their SHA-256 and never reads Docker's repository. | function | Nothing. |
| `/etc/apt/sources.list.d/chromium.sources`, `/etc/apt/keyrings/debian-security.asc`, `/etc/apt/preferences.d/chromium` | added | Debian's security archive for trixie, for `chromium` and `chromium-common` and nothing else, so `apt upgrade` updates the browser. The key (fingerprint `5E04A1E3223A19A20706E20F9904613D4CCE68C6`) is a file in `rootfs/`, as Docker's is. | function; `boot:workspace` | Nothing. `apt update` reads one more index, 0.3 MB. |
| `/etc/apt/apt.conf.d/90-lock-timeout` | configuration | An `apt-get` that finds another at work waits two minutes for it rather than failing. What updates the browser in the background may be that other one. | function | Nothing. |
| `/etc/apt/sources.list.d/resolute.sources` | added | mkosi writes the archive's sources: the release, `-updates` and `-security`, with `deb-src`. Ubuntu's installer writes `ubuntu.sources` with the same pockets. | function | Nothing. |
| `/etc/systemd/journald.conf.d/volatile.conf` | configuration | The journal lives in `/run` (RAM), capped at 8 MB, uncompressed, not forwarded to the console or syslog. `/run` is a tmpfs of 20% of the RAM at its mount, a fifth of spin's 2048 MiB base since spin-stack/spin#1660. The cap was set when spin booted 128 MiB and `/run` was 19 MiB. journald keeps 15% of `/run` free whatever the cap. 8 MB held a workspace's whole journal through 10 minutes of docker builds, 3.6 MB used; at 4 MB the boot's first 90 s were gone after 9 minutes (labs 45121159883, 45121159741, #514). | measured, with the flush's mask: +6.1 [+2.3, +15.8] cold, +6.5 [+3.1, +13.1] prestarted, restored in noise (lab 45034963004); 8 MB against 4 MB, first login −2.2 [−12.1, +6.4] (lab 45121159504) | The journal does not survive a reboot of the workspace. A busy workspace writes ~0.4 MB a minute of it (docker builds), so 8 MB holds about 15-20 minutes of such a workspace. |
| `default.target` | configuration | `multi-user.target`, set explicitly. | function | Nothing: there is no display manager. |
| `/etc/systemd/network/99-default.link.d/traditional-naming.conf` | configuration | Interfaces keep the kernel's names (`eth0`), which is what `net.ifnames=0` on the command line also asks for. | function | Nothing. |
| `/etc/locale.conf`, `/etc/default/locale` | configuration | `LANG=en_US.UTF-8`, and that locale generated at build time. | function; `boot:workspace` checks it sets without a warning | Other locales must be generated with `locale-gen`. |
| `tmp.mount.d/10-size.conf` | configuration | `/tmp` is a tmpfs capped at 25% of memory. It is in RAM, so a workspace that fills it takes memory, and a cap keeps one runaway from taking all of it. | function | `/tmp` larger than a quarter of memory. |
| `lru-gen.conf` | configuration | MGLRU's `min_ttl_ms=1000`, so the kernel's OOM killer acts before a guest thrashes. | measured, memory (`47aa681`; docs/log/2026-09-28-f7cd1ab-47aa681-337c08d.md) | Nothing. |
| `/etc/udev/rules.d/40-spin-hotadd.rules` | added | A hot-plugged CPU comes online. Without it, a core attached to a running workspace stays offline. | function; `boot:hotadd`, `boot:cpu-plug` | Nothing. |
| `/etc/udev/rules.d/90-shirudo-xdp-reconcile.rules`, `shirudo-xdp-reconcile.service`, `shirudo-xdp-reconcile.timer`, `timers.target.wants/shirudo-xdp-reconcile.timer` | added | On a shirudo machine, every new network device gets the XDP and tcx upatches its class takes, a container's veth the egress seal's entry program among them ("shirudo's reconcile", spin-stack/spin#1915). | function; `boot:shirudo` (`seal-check.sh`) | Nothing. On a machine without shirudo the unit's condition fails and it does not run. |
| `spin-machine-pressure.service`, `multi-user.target.wants/spin-machine-pressure.service` | added, deferred | The pressure probe's sender, started with `multi-user.target`, which the boot's rest starts after the first login's units (#581), at idle priority. | measured: neither number moved (labs 45120950183, 45120950314) | Deferred: the host gets no pressure reports for the boot's first ~0.3-0.4 s, which end before the first login. |

## Details of the deviations

The tables above say what each deviation is. These notes keep what the scripts and drop-ins used to
say about how each was found and measured. A script or drop-in points to the subsection that
explains it.

### The package list

- **libpam-systemd** is named, not left to arrive. It came in with docker's `dbus-user-session`,
  asking for a logind, when the scripts run apt in the chroot, where the rebuilt systemd's local
  repository is not, and the archive's `libpam-systemd` wants the archive's systemd exactly. Without
  it nothing registers a login with logind.
- **libpcre2-8-0** is named for the same reason: journalctl dlopens it for `--grep`.
- **systemd-tpm** is named: since systemd 262 Debian packages the TPM2 tools, units and generator
  apart from systemd, and stage1 builds no such package. The Dockerfile builds it from the second
  build (#791), and dracut's `systemd-pcrphase` module takes `systemd-pcrextend` and
  `systemd-pcrphase-initrd.service` from it. Its dependencies name tpm-udev and not
  libsystemd-shared, whose `libsystemd-shared-tpm2.so` dpkg-shlibdeps cannot read a version from.
- **libtss2-esys, libtss2-rc, libtss2-mu and libtss2-tcti-device** for the same reason: systemd
  dlopens them for TPM2 (`systemd-analyze has-tpm2` lists them under `libraries`), and its package
  does not ask for them (#767). They bring libtss2-sys, three more TCTIs and `tpm-udev`, 9 packages
  in all. `tpm-udev` makes the `tss` user at build time, gives `/dev/tpm*` to it with a udev rule
  and a tmpfiles rule, and enables `tpm-udev.path`, which is `ConditionVirtualization=container`
  and never starts in a VM. TPM2 alone, these packages and libsystemd-shared built with TPM2, moved
  the cold first login −1.0 [−7.2, +7.6] (lab 45837372412). tpm2-tools stays out, and a guest that builds
  shirudo's initrd no longer installs it: shirudo's dracut module asks for the libraries
  `systemd-pcrextend` loads (docs/shirudo.md, "The initrd").
- **GNU coreutils**: mkosi installs the essential set, uutils' included, before the list, so the
  list swaps them with apt's trailing `-` (remove). `rust-coreutils` is named too, since the
  essential set installed it as asked for and autoremove would leave it.
- **bubblewrap, socat, ripgrep**: Codex's Linux sandbox and Claude Code's sandbox-runtime are both
  bwrap plus seccomp, neither uses Landlock (#221, checked in their source 2026-11-12). Codex
  carries its own bwrap; sandbox-runtime refuses to start without bwrap and socat on `PATH`, socat
  being its network proxy. It finds the `.git/hooks` and editor configs below the working directory
  to mount read-only with rg: without rg the scan fails, logs at debug level, and the command runs
  without those denies.
- **file**, because scripts branch on what it says, and a `command not found` there reads as the
  archive being wrong. **patch** beside diffutils: only `diff` arrived with what brings it.
  **unzip**, because a release asset downloaded with curl is usually a `.zip`.
- **locales**, because the cache pre-warm calls `locale-gen` and `iconvconfig`.
- **tzdata, e2fsprogs and fuse3** (#512), three things a workspace cannot work around from inside:
  a zone loaded by name (Python's `zoneinfo`, Java, a database), a disk attached to a running
  workspace formatted and checked (`mkfs.ext4`, `fsck.ext4`), and FUSE, which the kernel has and
  `fusermount3` mounts for a user. `/etc/localtime` is tzdata's link to `Etc/UTC`, so the clock
  still reads UTC. e2fsprogs enables `e2scrub_reap.service` in `multi-user.target` and
  `e2scrub_all.timer`, as on Ubuntu; both find no LVM and do nothing. lsb-release and the
  smaller tools stay out: each is one `apt install` away. The three and their dependencies are 7
  packages and +5.1 MiB of tree, the qcow2 1013587968 → 1019158528 bytes (+5.3 MiB; image jobs on
  #616 and #625, 2026-11-23).
- **python3, python3-pip, python3-venv, and what build-essential depends on** (#1240): a development
  workspace is expected to have Python and a compiler, and #512's "one `apt install` away" was an
  install every workspace that needed them ran before its work. python3-venv comes with pip: Ubuntu
  26.04 marks its Python externally managed (PEP 668), so `pip install` outside a venv is refused
  and pip without venv does nothing. build-essential itself is not installed: in resolute it depends
  on `coreutils-from-uutils`, which would undo GNU coreutils above, so the list names what it
  depends on, `gcc`, `g++`, `libc6-dev`, `libcrypt-dev`, `dpkg-dev` and `make`, and nothing else
  changes. A workspace that asks apt for build-essential gets uutils with it. The toolchain is most
  of the cost. None of them ships a unit, a udev rule or a tmpfiles or sysusers file (resolute's
  Contents index), and the inventory gained only gh's line, so the boot does not read them:
  ssh-first, the release against the release with this image, 20 each interleaved, read the first
  login +1.7 [−9.2, +10.9] ms, within noise (lab 50692538892). With gh (one 40 MiB binary in
  `/usr/local/bin`) they are 59 packages and +364.2 MiB of tree, 900492 → 1273432 KiB, the qcow2
  924459008 → 1307385856 bytes (+365.2 MiB; image jobs of parts runs 50554320377 and 50691761468,
  2026-12-20).
- **fd-find, tree, fzf, zsh, tmux and bc** (#1264): zsh is one of the shells spin's settings
  offer. spin's supervisor sets only a shell that `/etc/shells` lists, so it refused `/bin/zsh`
  until the package was here, whose postinst writes that line. tmux is what Claude Code asks for by
  name to put agents in panes: its 2.1.357 binary says "tmux is not installed. Install tmux with:
  sudo apt install tmux". fd, tree, fzf and bc are everyday tools people and agents reach for.
  Ubuntu names fd's binary `fdfind`, so install-dev-tools.sh links `/usr/local/bin/fd` to it. None
  of the packages enables a unit. tmux
  ships one tmpfiles line, `x /tmp/tmux-*`, which keeps `systemd-tmpfiles-clean` away from its
  sockets. `systemd-tmpfiles-setup.service` reads it after the first login's target ("The first
  login's target"). ssh-first, the release against the release with this image, 20 each interleaved,
  read the first login +2.7 [−12.3, +11.7] ms, within noise (lab 51333852618). The interval bounds
  what it can see: a cost under about 12 ms would not show. They are 8 packages (zsh-common and
  libevent-core besides the six) and +29.4 MiB of tree, 1278112 → 1308192 KiB, the qcow2 1312292864 →
  1343553536 bytes (+29.8 MiB; image jobs of parts runs 51058702756 and 51332815752, 2026-12-23).
- **uv, rsync, vim-tiny, lsof, sqlite3 and zip** (#1266): what a person or a coding agent reaches
  for in a workspace's first minute. uv is there because Ubuntu 26.04's pip refuses to install
  outside a venv (PEP 668, above), and agents run Python scripts and tools with `uv run` and `uvx`
  constantly; its release tarball carries both. It is upstream's linux x86_64 release, pinned by
  version and SHA-256 in `versions.yaml` as gh is, in `/usr/local/bin`. uv has no telemetry and no update check, and `uv self update` refuses a
  binary its installer did not install (`RUST_LOG=debug`, 0.14.0, 2026-12-23). rsync copies trees
  into and out of a workspace, vim-tiny is the `vi` people and scripts expect (`editor` stays
  nano, by the alternatives' priorities), lsof says what holds a file or a port, sqlite3 opens the
  databases tools keep, and zip makes the archive unzip reads. rsync ships `rsync.service`, which
  the package leaves disabled; none of the others ships a unit.
- **What they cost.** uv and uvx are 37 MiB. The six are 8 packages (liblsof0, libpopt0 and
  vim-common besides the five) and the two binaries: +43.3 MiB of tree, 1308440 → 1352736 KiB,
  the qcow2 1343553536 → 1388838912 bytes (+43.2 MiB; local image builds of main and of this
  change, 2026-12-23).
- **poppler-utils** (#1286): Claude Code turns a PDF's pages into images with its `pdftoppm`. Without it, its
  2.1.358 binary says "pdftoppm is not installed. Install poppler-utils (e.g. `brew install poppler`
  or `apt-get install poppler-utils`) to enable PDF page rendering." The package also has pdfinfo
  and pdftotext. GnuPG comes with it: libpoppler links libgpgme, whose package asks for `gnupg | gpg`,
  and apt takes the first, which is gpg with its agent, gpgsm and dirmngr. Naming `gpg` would leave
  them out, 2.5 MB, and leave a gpg that cannot sign ("No agent running"). With them come cairo,
  X11's client libraries, nss, and the DejaVu fonts, which draw the text of a PDF that embeds no
  font. Of what the packages install, the boot would read only GnuPG's six user sockets, which are
  masked ("Units masked"). They ship no generator, and no environment.d, tmpfiles, sysusers, udev or
  profile.d file (each package's file list, 2026-12-25). They are 43 packages and +28.3 MiB of tree,
  2073420 → 2102416 KiB, the qcow2 2131886080 → 2161573888 bytes (+28.3 MiB; image jobs of parts runs
  51711238681 and 51804655751, 2026-12-25). ssh-first, main's image against this one, 200 each
  interleaved, read the first login's p50 701 and 700 ms, −1.5 [−3.7, +1.1], within noise (lab
  51805459005). The boot-to-boot spread sets the interval, which leaves room for a cost of about 1 ms
  at most. The same run saw what the masks are for: this image without them read +8.2 [+5.8, +11.0].
- **RemoveFiles** removes the identity files and the caches. `/etc/resolv.conf` is the sharpest: the
  guest bind-mounts one in and refuses to mount over a file that is not there, so a stale one baked
  in would be the one every container reads. `/etc/machine-id` is handled in `build.sh` instead,
  because it must exist and be empty.
- **Docker's packages** come from Docker's apt repository, added by `install-dev-tools.sh`;
  `buildkit-qemu-*` emulators are removed from BuildKit's tarball.

### Go, Node and mise

A Go or Node project works in a workspace from its first minute, at the image's version or at the
one its repository declares (#1281, #1255; decided 2026-12-24).

**What is there.** mise is `/usr/local/bin/mise`, its data `/usr/local/share/mise`
(`MISE_DATA_DIR`), its configuration `/etc/mise/config.toml`. It installed Go, Node with npm and
npx, and pnpm when the image was built, from the files `versions.yaml` pins: `install-dev-tools.sh`
writes the pins as mise's lockfile and runs `mise install --locked`, which downloads those URLs and
fails on other bytes. Every user reads and runs them and root alone writes them.

**Where `PATH` is set.** The shims come before `/usr/local/bin`, where the image's own Task, gh and
uv are, so that a repository's version of any tool wins. `/etc/environment` gives it to what PAM
starts, a login or a command over ssh, `su` and, through Ubuntu's
`/usr/lib/environment.d/99-environment.conf`, every user's manager. `10-mise.conf` gives it to
units. sudo's `secure_path` (`/etc/sudoers.d/spin`) names them too, for `sudo npm`.

**Which version runs.** The nearest declaration wins: the repository's `mise.toml`, `.go-version`,
`.node-version`, `.nvmrc` or `package.json` (`packageManager`), then the person's
`~/.config/mise`, then `/etc/mise`. One the image does not have is a download: root's first use of
it installs it, and `sudo mise install` in the repository does for every user. Another user's shim
fails and says which version it lacks. `engines` in `package.json` is not read: it is a range.

**`go.mod` is Go's.** mise can read `go.mod`, and takes its `go` line for the exact version, so in a
repository that names an older patch the shim asked for a download the image's newer Go does not
need, and an agent with no network had no Go at all. That file is left to Go
(`idiomatic_version_file_disable_files`), whose `GOTOOLCHAIN` is at its default: an older version
builds with the image's Go, and a newer one is downloaded by Go into the module cache. `go run`,
`go vet`, `go generate` and `go install` worked through the shim with a toolchain so downloaded, and
so did a user without network whose `GOMODCACHE` root had filled. `go.set_gobin` is off: on, `go
install` writes into the image's Go, which a user may not.

**Trust.** A `mise.toml` that only names versions works at once. One that does more waits for each
user's `mise trust`, mise's default: until then the shims refuse in its directory. Trusting
everything would let a file an agent writes run as root at root's next `go` or `node` beside it.
Root's shim refused each such file tried: a path in place of a version, in `mise.toml`, `.nvmrc` and
`.tool-versions`, a `postinstall`, a hook, a template, an `[env]`, a plugin and a mirror (2026-12-24).

**A shim, not a link.** A shim starts mise, which reads the configuration and execs the real
binary: gofmt took 7 ms through its shim and 1 ms without, the mean of 20 calls (lab 51694206519).
What it starts has the real directories first on its `PATH`, so an npm script pays for one shim and
not for one a command. Links in `/usr/local/bin` to the real binaries would save those 6 ms, and a
repository's version would not win.

**It asks the network for nothing by itself.** mise has no telemetry. `mise version` looks for a
newer mise unless `disable_update_warning` is set, and with it opens no socket (strace, 2026-12-24).
`mise self-update` reads `mise-self-update-instructions.toml` and refuses. npm and pnpm keep their
own defaults, which look for a newer npm or pnpm during an install.

**What was cut from the distributions**, and what is lost:

| Cut | MiB | Lost |
|---|---|---|
| Go's `testdata` directories | 33 | Go's own tests of its standard library. They also hold keys and certificates that a scan for credentials reports (spin-stack/spin#4404). |
| Go's `test` and `api` | 30 | The compiler's own tests, and the API's history. |
| Node's `include/node/openssl/archs`, but linux-x86_64 | 60 | Building an addon that uses Node's OpenSSL for another architecture. |
| The symbols of `node` and `mise` | 79 | Names of native frames in a profile or a core of either. JavaScript's are kept. |

With them cut, the standard library and `cmd` build, darwin/arm64's too; tests run with `-race`,
`-cover` and `-fuzz`; `go doc` and `go tool pprof` answer; and C++ against Node's, N-API's, OpenSSL's
and libuv's headers compiles.

**The build tools** are what a repository's native build asks for beside the compiler: cmake, meson
and ninja, pkg-config (resolute's `pkg-config` is an empty package that asks for `pkgconf`), and
glib's tools for `gdbus`. No LLVM.

**What it costs**, by part (local image builds of main and of this change, 2026-12-24):

| Part | Tree, MiB |
|---|---|
| Go | 221.3 |
| mise | 181.8 |
| Node, npm and npx | 140.5 |
| cmake (66), meson with its Python libraries (24), ninja, pkgconf and glib's tools: 24 packages | 93.3 |
| pnpm | 67.1 |
| All | 704.0 (1352940 → 2073800 KiB) |

The qcow2 went from 1388838912 to 2131886080 bytes (+708.6 MiB), and gzip makes 731 MB of it, as the
release's tarball does, against 490.

The boot reads none of it but `10-mise.conf`, which is on the list PID 1's first program reads
ahead, and `/etc/environment`, which was there. ssh-first, the release against the release with this
image, 40 each interleaved: the first login's p50 and p95 699 and 717 ms against 703 and 718, +3.1
[−2.9, +9.7], within noise (lab 51694206524). The interval bounds what it can see: a cost under
about 10 ms would not show.

### The desktop

The image has a desktop: an X server that streams its screen to a browser, a window manager, a panel, a
terminal, a file manager and Chromium. Nothing of it starts with the machine and no unit names it.
Whoever runs the VM starts the parts it wants, when they are first opened; until then they are files
on a disk.

**The X server** is `Xkasmvnc`, KasmVNC's Xvnc, which encodes H.264 with FFmpeg's libraries and serves
its web client from the same process. It is the build of
[spin-stack/KasmVNC](https://github.com/spin-stack/KasmVNC), upstream's package for resolute with that
one file changed. The package is installed without its launcher, a Perl script that starts X
sessions: with it go 46 packages, 34 MiB, and `ssl-cert`, whose install makes a private key that would
be in every workspace.

**The programs around it** are the archive's. openbox and tint2 draw windows and a panel, jgmenu the
applications installed, so one a person installs with apt is there the next time it opens. LXTerminal
and PCManFM need no session daemon. `at-spi2-core` lets a program read what is on the screen, as text.
FFmpeg records it. DejaVu, Liberation, Noto CJK and Noto Color Emoji draw what a page asks for.

**Chromium is Debian's**, from trixie's security archive. Ubuntu packages it only as a snap, which this
image does not run, and Google's Chrome may not be redistributed. trixie is Debian's stable release, whose
glibc is older than resolute's, so its build runs here on Ubuntu's libraries but for one:
`libjpeg62-turbo`, which Ubuntu builds with another ABI under another name. Three files keep Debian to
that. `chromium.sources` names its security archive alone, `preferences.d/chromium` pins everything
from Debian at -1 but the browser's two packages and that library, and `versions.yaml` pins the library itself.
A Chromium that came to need another library of Debian's would stay at its version until the next
image. The library's own fixes come through the same security archive. Debian's main archive is
left out because its index is 9.7 MB of every `apt update`, for that one library.

**What a page can do is the browser's sandbox's to bound**: Chromium runs as a user who is not root, and
makes its user namespace, which the guest's kernel allows. As root it refuses to start without
`--no-sandbox`; `unshare --user --map-user=1000 chromium` keeps the sandbox.

**How it is pinned.** Debian's archive keeps only its newest Chromium, so `versions.yaml` names
snapshot.debian.org's copy, which keeps every one: a build of an old commit still finds its file.
`install-desktop.sh` is handed each URL with its SHA-256 and writes neither.

**What it costs** (a local image build of this change against v20261225.02's, 2026-12-26):

| | v20261225.02 | With the desktop | |
|---|---|---|---|
| Packages | 377 | 635 | +258 |
| Tree, KiB | 2102416 | 3136196 | +1010 MiB |
| qcow2, bytes | 2161573888 | 3203989504 | +994 MiB |
| The qcow2 as gzip makes it, bytes | 743863556 | 1173039359 | +409 MiB |

Left out are KasmVNC's launcher with the 46 packages only it needs (34 MiB), Noto Serif CJK (51 MiB) and
two of Chromium's libraries for testing Vulkan (23 MiB).

What is large and stays: Chromium (382 MiB); LLVM with Mesa, 209 MiB, without which no program
draws OpenGL here, where there is no GPU (glxinfo, 2026-12-26: "couldn't find RGB GLX visual"); FFmpeg's
libraries, about 170 MiB with the codecs they link; Noto Sans CJK, 38 MiB, without which Chinese,
Japanese and Korean are empty boxes.

### Users and sessions

- **The workspace user.** `spin`, uid 1000, in `sudo` and `docker` (the docker group exists because
  `install-dev-tools.sh` ran first: a user who must sudo for every container runs everything as
  root). Both root and spin are locked: a password in a filesystem every VM boots read-only would be
  the same credential on every machine. The way in is a certificate placed by whoever provisions
  the VM. `spin-machine-dev shell` logs its console in as root with an `agetty.autologin`
  credential on its own kernel command line (`boot:shell`), and the image carries no autologin.
- **The user CA.** `TrustedUserCAKeys /etc/ssh/spin_user_ca.pub` names a file that arrives later:
  at build time there is no host to ask, and spin's supervisor writes it from the registration
  response. sshd re-reads it per authentication, so a workspace on a host with no CA has no file and
  accepts no certificates. At every launch spin's handoff writes a drop-in read before this one
  (`00-spin-owner.conf`): no `authorized_keys`, no password, and the principal a certificate may log
  in as asked of the supervisor, which answers only for a key the owner's signed word lists. Without
  this line nothing logs in at all. The script asserts `sshd_config` includes `sshd_config.d`,
  because the failure is silent: sshd starts, key logins work, and certificates are dead.
- **One key exchange.** sshd takes the first value it reads for a keyword, and spin's handoff writes
  drop-ins named `00-*` read before `10-spin-kex.conf`: none of them may set `KexAlgorithms`. A login
  with `mlkem768x25519-sha256` took 40 ms and with curve25519 39 on the bench fleet; sntrup761x25519,
  what OpenSSH 8.5-9.8 picks, took 104, its key generation alone ~39 ms of the client's (lab
  43479854381, 2026-11-13). docs/machine.md says which clients that leaves out.
- **Post-quantum signatures** (`10-spin-signatures.conf`, #908, spin-stack/spin#2318). OpenSSH
  10.6 takes the ML-DSA-44 + Ed25519 composite, `ssh-mldsa44-ed25519`, which holds while either
  half does, and the image takes no classical signature beside it, as spin's own SSH takes none.
  `HostKeyAlgorithms` is the composite alone, the key spin hands over (spin-stack/spin#2864).
  `PubkeyAcceptedAlgorithms` is the composite and a security key's Ed25519 (`sk-ssh-ed25519`), the
  one classical key kept, each bare or certified; `HostbasedAcceptedAlgorithms` is the composite,
  bare or certified, as a host has no security key. `CASignatureAlgorithms` is the composite, which
  spin's workspace and git-signing CAs sign with (spin-stack/spin#2860, #2870). spin's
  `00-spin-owner.conf` sets `PubkeyAcceptedAlgorithms` before this file, certificates alone, so
  this one's holds only where spin's handoff did not run. `task boot:sshd-pq` boots the image and
  logs into it with its own client.
- **root lingers, spin does not.** spin logs in as root, and a login waits for its manager, so
  root's starts in the boot. Started inside the login, the manager cost the first login +44.4
  [+37.7, +52.3] (lab 45030778365); started in the boot, with the sockets' environment read once,
  the first login moved +4.7 [−0.2, +12.2], sshd accepting +5.6 [+1.1, +10.1], and the restored login
  −10.8 [−15.9, −6.6] (bench, spin's shape and login, against v20261122.03, 40 and 20 a side, labs
  45031644179, 45031644114, 2026-11-22). spin lingered from 2026-11-12 to 2026-11-20, when sessions
  did not wait for a manager and its `user@1000` was a `systemd --user` in every boot for a user
  nobody logged in as (the first login 294 against 316 ms without it, 6 boots each). A login as spin,
  as the lane's is, waits for its own manager: +29.7 [+22.8, +42.1] (lab 45031687433).
- **Sessions of class user-early.** logind answers a session request once its scope, the runtime
  directory and, for a class that wants one, the user's manager are started, and orders the scope
  after `systemd-user-sessions.service` unless the class is early (systemd v259.9,
  `src/login/logind-session.c`: `session_job_pending`, `session_start_scope`). A login of class user
  waited for the end of the boot: 472 against 436 ms (lab 43518044150). From 2026-11-13 sessions were
  `user-early-light`, which wait for no manager, and the first login's own `systemctl --user` failed
  when it came before the manager (#467). From 2026-11-20 to 11-22 a drop-in
  (`user-runtime-dir@.service.d/20-manager.conf`) started every login's manager beside its session
  (#462); class user-early replaced it.
- **The sockets' environment.** dbus.socket and ssh-agent.socket each ran `systemctl --user
  set-environment` when they started, ~15 ms of a login's ~48 on the one vCPU while it waits for its
  manager. Their `10-env.conf` drop-ins empty those `ExecStartPost=`/`ExecStopPre=`, and
  `/etc/environment.d/10-user-sockets.conf` sets the same two variables once: −17.1 [−27.0, −10.7]
  against class user-early alone (lab 45030778365).
- **logind's seats directory** (`10-seats.conf`). pam_systemd decides whether to register a session
  by `access("/run/systemd/seats/")`, a test for "is this a system with logind", not "is logind up".
  On a false answer it logs "Skipping logind registration as logind is not running" and returns
  success: the login lands with no `XDG_RUNTIME_DIR`, no session and no user manager, and nothing
  reports an error. logind creates the directory itself, so the test is false exactly while logind
  has never run. Making it in the Varlink socket's `ExecStartPre=` makes the test true before
  logind runs, and the socket's `Service=systemd-logind.service` then starts logind for the login,
  on every login path (console getty and su too). `ExecStartPre` and not `RuntimeDirectory=`: a unit
  with no `Exec*` line never applies its execution context, so `RuntimeDirectory=` alone creates
  nothing, and then benchmarks better, measuring logins with no session. Found when logind was
  deferred to the first login (2026-09-12, `task boot:bench`, 25 boots each: 248/275 against 272/294
  with logind wanted by multi-user.target; the fork is 4 ms of it; masking logind would be 7 ms
  better again and leave every login without a session). logind is in the boot again, but a login
  can still arrive before it starts.
- **logind in the boot.** It stays in the boot transaction, as the package wants it, so the first
  login does not start it. Taking it out was worth 24 ms to a console prompt (2026-09-12) and moved
  logind, dbus-broker and the user manager into the first login: with logind in the boot the first
  SSH login over vsock came 60 ms sooner, 510/525 against 570/626 ms p50/p95, sshd accepting no later
  (321 against 324), 10 boots each on the bench fleet (lab 43308825692, 2026-11-12).
- **No /run/nologin at boot.** In the lane the first login's sshd ran first and was refused: "Access
  denied for user spin by PAM account configuration [preauth]". Shutting down still writes it,
  through `systemd-user-sessions.service`'s ExecStop.
- **sudo without a password**, because there is none. The boundary is the VM, but a workload that
  expects not to be root by default gets what it expects.
- **The MOTD.** The image's own replacement, a line saying how long the boot took, ran
  `systemd-analyze` inside every login; a boot time belongs to `task boot:ssh-first` and the
  release's report (removed 2026-11-12). `pam_motd` goes from every stack that has it, not only
  ssh's: with it enabled, whatever an upgrade restores into `/etc/update-motd.d` runs at the next
  login, and `build.sh` asserts the lines are off rather than that the directory is empty.
- **The getty's TERM.** agetty is invoked as `- ${TERM}` and the unit sets none, so it takes PID 1's
  `dumb` (set on the command line to stop systemd waiting 334 ms twice for a serial port to answer a
  terminfo query, `machine/cmdline.go`): no colours, no clear, no cursor addressing. Before
  `TERM=dumb`, the kernel exec'd `/sbin/init` at 59 ms and systemd's first log line came at 852,
  two 334 ms timeouts (a terminfo query and a terminal reset) to a serial port with a file behind it;
  with it, 855 ms became 163-207 for the whole boot (`b5f361f`). `linux` and
  `vt220` are what systemd picks for a virtual console and a serial line when nothing says otherwise.

### The first login's target

`spin-machine-login.target` is the boot's default target. It wants the units a workspace's first
login needs: `ssh.socket`, `ssh.service` and its keygen, the image's vsock socket, journald,
logind with its Varlink socket, the system bus, `/tmp`, and spin's supervisor by its name
(`spin-supervisor.service`, spin-stack/spin's `deploy/guest/extension/supervisor`). Each of those
starts without default dependencies, so the target pulls in neither `sysinit.target` nor
`basic.target`, and PID 1 loads only what the target reaches before the login.
`spin-machine-boot-rest.service`, wanted by the target, starts `multi-user.target` once the boot's
first jobs are done (`Type=idle`, at most 5 s later) and 0.4 s have passed: every unit still runs,
after the login's.

- **Why.** On one vCPU, every unit started before the first login is on its clock (#553, #564).
  A bound with the rest started 3 s later read −55.5 [−63.0, −51.6] (lab 45089584596, 20 a side),
  and PID 1's CPU before the login 55 → 38 ms (lab 45089584735). Prior art: Kata's
  `kata-containers.target`, Sony's critical target (LPC 2024), Axis's targets (ASG 2025), none
  timed against a login (#574).
- **Why after the boot's first jobs.** Three triggers were measured with spin's supervisor off
  `basic.target` (lab 45090246267, 20 a side): `Type=idle` −59.2 [−69.1, −47.4], a timer 2 s after
  the boot −66.5 [−75.2, −56.1], sshd's PAM stack starting it at the first session −52.0
  [−61.6, −37.4]. The timer starts the rest at an arbitrary time whatever the login, and docker's
  socket waits for it; the PAM trigger ran beside the login's last steps (accept to login +15.3).
- **Why 0.4 s more.** spin's supervisor registers and installs the run's user CA before it lets a
  login in, so the first jobs are done while the login runs, and the rest took the one vCPU from it.
  Held 0.4 s, the first login read −160.6 [−168.9, −148.5] and the second −20.1 [−38.1, −8.9]; held
  3 s, −160.8 [−171.9, −150.3], so 0.4 s gets all of it (lab 50551467595, spin's machine,
  v20261218.06, 40 a side). `multi-user.target`, which a workspace's tasks wait for, comes
  later: the boot finishes +279.1 [+248.7, +304.9], and a restored login is within noise (lab
  50552404017, 40 a side). On a host where the login takes longer the two overlap again, as before.
- **spin's supervisor.** spin's unit has default dependencies and `WantedBy=multi-user.target`. The
  target wants it by name, so spin's login does not wait for the rest; its default dependencies
  still pull `sysinit.target` and `basic.target` in before the login. Off them (the
  probe's forwarder with `forwarder-early`'s drop-in, which `--edit forwarder-early` makes on a
  release that has this target), the first login read −45.3 [−50.2, −39.4] against the release, but
  the second login +43.7 [+41.1, +46.1]: the first login then comes before the boot's first jobs
  are done, and the rest of the boot runs when the second login comes (lab 45098372930,
  v20261123.02, 40 a side; spin-stack/spin#1653).
- **logind's Varlink socket.** systemd refuses to start a socket whose service already runs, so it
  starts with logind or not at all. Without it in the target, `boot:logind` failed (lab 45090950033).
- **The restore.** A probe's checkpoint is taken once the boot has finished (#578), so the rest of
  the boot is done in every state it saves. The restored login read +1.1 [−6.0, +5.2] evicted and
  +2.2 [−10.6, +12.9] cached, both within noise (lab 45098372897, v20261123.02, 40 a side). The
  guest's boot finishes 35.2 ms later than the release's, since the rest of it runs after the login.
- **The console prompt.** The serial getty is part of `multi-user.target`, so its prompt comes
  +15.5 [+11.5, +19.0] ms later (lab 45098372930). Nothing a workspace does waits for the getty:
  spin reaches it over SSH, and the console is for a person debugging a guest.

### The host keys

`spin-machine-sshd-keygen.service` replaces Ubuntu's `sshd-keygen.service`, whose
`ConditionFirstBoot=yes` has not fired by the time ssh.service asks sshd to validate its
configuration, so sshd found no keys, exited 1, and systemd gave up after five tries ("Start request
repeated too quickly"). Every boot here is a first boot, so keys live exactly as long as the VM.

- **From the boot's first dispatch.** Wanted by `sysinit.target`, `DefaultDependencies=no`, and not
  ordered before sysinit (nothing there waits for host keys, and ordering it there would hold the
  vsock socket behind the generation). Started by the first sshd instead, the generation sat inside
  the first login: from the boot, accept to first login 177 → 155 ms and the first login 486 → 468,
  20 boots each on the bench fleet (lab 43463472762, 2026-11-13). The vsock socket listens from the
  first dispatch too, and a connection that arrives first waits for the keys.
- **Not pulled in by ssh.socket.** Hanging it off the socket put it inside `sockets.target`, and with
  default dependencies systemd broke the cycle by dropping an edge at random ("basic.target: Found
  ordering cycle: sockets.target/start after ssh.socket/start after
  spin-machine-sshd-keygen.service/start after basic.target/start").
- **sshd@ waits too** (`sshd@.service.d/keygen.conf`). systemd-ssh-generator listens on AF_VSOCK port
  22 when the machine has a vsock device, and on `/run/ssh-unix-local/socket` always, each starting
  `sshd@.service` per connection. With the keygen wanted by ssh.service alone, until something had
  connected over TCP there were no keys and the per-connection sshd dropped every connection: over
  vsock the image could not be logged into at all (2026-11-12). A drop-in on the template, because
  `Before=sshd@.service` in the keygen unit orders against no instance.
- **The composite alone**, `ssh-mldsa44-ed25519` at the path sshd loads by default (#908),
  skipped when it exists, so a VM whose provisioner placed its own key keeps it. The Ed25519 key
  made beside it until spin-stack/spin#2318 is gone: sshd no longer offers it. The composite's
  `ssh-keygen` took 5.8 ms against Ed25519's 5.1 in the median of 30 (laptop, 2026-12-09),
  the process's start most of either.
  Not `ssh-keygen -A`: it also makes RSA, which was the whole cost of the unit (309 ms of
  `systemd-analyze blame` in a guest, 2026-09-24; on the host RSA 141 ms against 6 for ECDSA and 5
  for Ed25519). sshd skips a default host key that is not there, and every client since OpenSSH 6.5
  (2014) takes Ed25519. ECDSA went too: −5.0 [−8.3, −1.8] ms, sshd accepting −4.4 [−6.9, −1.9] (60
  boots each, lab 44979726719, 2026-11-22).
- **Not when spin hands over its key** (`ConditionPathExists=!/run/spin/ssh/ssh_host_ed25519_key`,
  #515). spin makes the workspace's key itself and pins it: its vminitd makes a composite key (an
  Ed25519 one until spin-stack/spin#2864, whose file name it keeps), the launch claim carries the
  public half, and spin connects with that key fixed. Before it execs
  systemd, vminitd writes the key to that path, with `sshd_config.d/00-spin-host-key.conf` naming
  it as sshd's only `HostKey` (spin-stack/spin at 1bd3414, `internal/guest/vminit/handoff`). A key
  made here would never be loaded, and ssh.service would wait for it. The path is spin's contract
  with the image (spin-stack/spin#1650). The cold first login came −6.9 [−9.6, −2.4] ms, sshd
  accepting −6.8 [−10.4, −1.8], 120 boots a side on the bench, spin's shape and login, both arms with
  spin's handoff standing in (lab 45086250796, 2026-11-22). Restored, in noise (lab 45085877238).
  The lab's `login=spin` does not hand over a key unless asked (#575).
- **Wanted by sysinit.target alone.** `ssh.service.wants/spin-machine-sshd-keygen.service`, a
  symlink checked in with `2df3dbf`, wanted the unit a second time in the same transaction, and
  was removed (#515): taken away, the first login read −1.6 [−3.7, +4.3], 120 a side (lab
  45086250796).
- **Ubuntu's sshd-keygen without default dependencies** (`sshd-keygen.service.d/10-lane.conf`). Its
  condition never holds here, but a job waits for its ordering before its condition is checked: with
  its default dependencies it held ssh.service until basic.target (laptop, v20261120.03,
  2026-11-21).

### The lane

- **The image's vsock lane** (`sshd-vsock.socket.d/10-lane.conf`, `sshd@.service.d/10-lane.conf`,
  logind's, the runtime directory's and the manager's `10-lane.conf`, the dbus.socket copy). Without
  default dependencies none waits for `sysinit.target` (journald, udev) or `basic.target`. Together
  with no `/run/nologin` at boot and sessions of an early class, the first login over vsock came
  478 → 402 ms on the bench fleet (lab 43518915618, 2026-11-13). Each part alone gained little: the
  socket early accepted 60 ms sooner and the login then waited for logind and the manager. `dbus.socket`
  orders itself after `sysinit.target` in its own `[Unit]`, which a drop-in cannot take back, so the
  image has a copy without `Wants=sysinit.target` and `After=sysinit.target`.
- **logind's Varlink socket** kept `After=sysinit.target` while the service did not: logind was ready
  ~230 ms into the boot, behind udevd (lab 44557605832), and pam_systemd waited ~32 ms from PAM's
  session open to logind's new session against 1 ms for a second login (lab 44557162195). Without
  them, 20 boots each (labs 44558035927, 44558053261, 2026-11-19): that hop 24.5/41.8 → 15.8/22.7 ms,
  accept to login 131/137 → 120/128, the first login 332/355 → 328/337: logind starting sooner takes
  the CPU sshd was starting on. Ordering logind after `modprobe@drm` cost nothing either way.
- **spin's path** (`ssh.socket`, `ssh.service`, `sshd-keygen.service`, each `10-lane.conf`). spin's
  supervisor forwards vsock port 22 to 127.0.0.1:22. ssh.service's own `After=` names
  `network.target`, `nss-user-lookup.target` and `auditd.service`, which nothing in this boot starts.
  With logind and the bus without a private `/tmp` and udev at the lowest weight, the cold first
  login came −59.4 [−65.9, −56.2] ms, sshd accepting 56 ms sooner (lab 44805051310, 20 boots each,
  2026-11-21, the probe's forwarder ordered as early). The order alone was −10.8 [−16.3, −5.2]: the
  login then ran beside udev's coldplug on the one vCPU, which the weight lets it pass.
- **No private /tmp for logind and the bus.** `PrivateTmp=` orders a unit after
  `systemd-tmpfiles-setup.service`, which waits for `local-fs.target`, and `DefaultDependencies=no`
  does not take that back: without it logind started ~50 ms sooner (laptop, 2026-11-21). logind,
  under `ProtectSystem=strict`, sees the machine's `/tmp` read-only; the broker, root under
  `ProtectSystem=full`, can read and write it. Neither keeps anything in `/tmp`.
- **ssh.service without `sshd -t`.** `sshd -D` parses the same configuration and refuses to start on
  an error, and `Restart=on-failure` with `RestartPreventExitStatus=255` treats both the same. The
  check stays on reload (`ExecReload=`), which spin's supervisor runs when it installs the user CA: a
  bad configuration then leaves the running sshd alone rather than sending it a SIGHUP it would die
  on. An empty `ExecStartPre=` is what resets the list.

### udev

- **udev is on.** Masked from 2026-09 for six months, it saved nothing (826 against 829 ms) and cost
  a login: `serial-getty@ttyS0` carries `BindsTo=dev-ttyS0.device`, a `.device` unit exists only
  if udev announced it, and a drop-in clearing `BindsTo` did not bring the login back. A hot-plugged
  CPU never produced an add event either.
- **The coldplug filter** (`10-coldplug.conf`). The trigger replays an add for each of ~170 devices
  at boot (ACPI's 39, sixteen memory blocks, bdi, mem, pci, platform). Filtered, the lane's login came
  436 → 402 ms on two vCPUs (lab 43518915618, 2026-11-13). It keeps block and net; virtio; misc (vsock,
  fuse, tun); input (the power button's `power-switch` tag, which logind's shutdown on
  `system_powerdown` needs); the clock devices; the serial console; and cpu, because a core a consumer
  attached while its own init was PID 1 is onlined by this replay reaching `40-spin-hotadd.rules` and
  by nothing else (`task boot:hotadd`). Compared device by device with the full replay, what differs
  is the group of `/dev/ptmx` and `/dev/tty` (mode 666 either way), dialout on ttyS1-3 and kmem on
  `/dev/port`. A device that arrives later is udev's as ever: hotplug is a new event.
- **The lowest weight while the boot runs** (`20-startup.conf`). `StartupCPUWeight=` holds only until
  the boot's jobs are done; a device plugged later is handled at the normal weight. Alone it did
  nothing on spin's path, where the login waited for basic.target, which waited for udev (#329); with
  the login early it is most of the −59.4 ms. It costs the console prompt +51 ms and the second login
  +6.1 ms (udev's deferred work runs after the first login), same run (lab 44805051310).
- **Not before sysinit.target.** At the lowest weight udevd's start came after every early unit, and
  `sysinit.target`, `basic.target` and spin's supervisor waited for it. Without the order: cold first
  login −48.6 [−51.7, −42.6], restored −2.0 [−8.0, +4.7], p95 114 against 114 (30 a side, lab
  44987412171, 2026-11-22); basic.target 286 → 242 ms on the guest's clock, udevd ready after the
  login (lab 44977226981). A checkpoint saved with udev at work has the guest's tick running, and
  QEMU's patch 0005 keeps its restore from sleeping ~450 ms; without it the restored p95 is 539
  (#452).
- **The hot-add rule** (`40-spin-hotadd.rules`). Ubuntu's `40-vm-hotadd.rules` does nothing here: it
  checks the DMI vendor for Hyper-V or Xen and jumps past itself otherwise, and this machine reports
  QEMU. The rule is ungated, since a hypervisor test is the mistake being fixed: a CPU added and left
  offline is a core somebody paid for. Without it the host would have to reach into the guest to
  online each core, a second mechanism that stops being reachable when the guest's init hands over.
  Memory has no rule: the kernel onlines each block (`memhp_default_state=online`,
  `machine/cmdline.go`), and a rule would read the block offline, write after the kernel has, and log
  `EINVAL` for every block.

### Units, generators and the manager

- **The masks' measurement.** The generator group includes `systemd-factory-reset-generator`, which
  cannot do anything on a machine systemd logs as not booted in EFI mode: with a tpm2 generator that
  was there too, worth 1.0 ms of the 26 ms systemd spends loading units and building the initial
  transaction (2026-09-26, the unitload probe, `ad05544`, asking `systemd --test`; the same number from
  a debug-logged boot is 212 ms, the difference being the logging).
- **The manager's logging.** `LogLevel=err`, `LogTarget=journal`, `ShowStatus=no`,
  `StatusUnitFormat=name` and `kernel.printk = 3 3 3 3` were set and taken out together: +2.4 [−2.3,
  +7.8] at 20 boots and −1.8 [−7.7, +3.2] at 40 (labs 44818953987, 44822157367, 2026-11-21). The
  console stays quiet through the command line's `quiet loglevel=3`.
- **Masked, not merely disabled**, for the timers: a link to `/dev/null` survives a package upgrade
  putting the unit's `[Install]` link back.
- **The cache pre-warm.** `optimize-systemd.sh` runs `ldconfig`, `locale-gen en_US.UTF-8`,
  `update-locale`, `iconvconfig` and `fc-cache` at build time, then deletes documentation, man pages,
  apt's lists and any journal.
- **docker and containerd by socket.** The two services' enable links are removed. Docker's own
  `docker.socket` stays enabled as its package enables it, and the image's `containerd.socket` is
  enabled; its link dangles until `rootfs/` is copied.

### Memory

- **MGLRU's `min_ttl_ms=1000`** (`lru-gen.conf`). When the pages used in the last second cannot all
  be kept, the kernel calls the OOM killer instead of evicting and re-reading them. Without it a guest
  whose memory fills slowly evicts its programs' code and faults it back in, page cache still counts
  as reclaimable, and the OOM killer never comes: the VM is up and answers nothing. Measured
  2026-09-28 with the memory-policy probe (`337c08d`), 1 GiB, 2 vCPUs, memory taken at ~80 MB/s while a
  session re-read its libraries, 3 boots: the worst SSH login 611-1785 ms without and 105-106 ms with,
  the process killed after 11.2 s instead of 13.8. 1000 ms is the kernel documentation's suggestion;
  `kernel/Dockerfile` asserts `CONFIG_LRU_GEN`.
- **`/tmp` at a quarter of memory**, not systemd's half. A tmpfs belongs to no process, so the OOM
  killer cannot take it back and kills whatever it finds instead, which `min_ttl_ms` makes it do
  sooner: with tmpfs holding all but 16 MiB of a 1 GiB guest it killed the console's getty and the
  session that filled it (2026-09-28). `Options=` replaces the whole list, so it is the shipped unit's
  with the size changed; `%%` is a literal `%` in a unit file.

### The update stamps

`/etc/.updated` and `/var/.updated` are written by `image/build.sh` as the last change to the tree,
each with `/usr`'s mtime (the build's `SOURCE_DATE_EPOCH`) and `TIMESTAMP_NSEC=`, as
`systemd-update-done` writes them after an installed system's first boot. The five units of
`ConditionNeedsUpdate` then find `/usr` no newer than the stamps and skip themselves in every boot,
as on any installed Ubuntu. Before #513 the image had no stamps, so the units were masked: unmasked
without stamps they rebuilt `hwdb.bin`, the linker cache and the journal's catalog in every boot,
+260 ms to the first login and +90 MiB of QEMU's RSS (laptop, 2 boots, 2026-11-21). With the
stamps, a later change to `/usr` that moves its mtime is applied once at the next boot instead of
never. `build.sh` fails an image whose stamps' mtime is not `/usr`'s, and `boot:workspace` asserts
that each of the five units checked its condition and skipped.

- **What it costs.** Nothing either goal number shows: bench, spin's shape and login, 20 a side
  against v20261123.04 with the stamps and the unmasks in its overlay, first login −0.3 [−6.8,
  +4.5] (lab 45120950183), restored +0.2 [−2.1, +0.9] evicted and −1.3 [−4.5, −0.4] cached, the
  cold login +1.2 [−2.6, +7.3] (lab 45120950314). The units are in `sysinit.target`, which starts
  after the first login's units since #581.
- **Prior art.** OSTree forces every mtime to 0, so `/etc` was never newer than a stamp carried
  over, and ostreedev/ostree#1631 removes the stamp from each new deployment; on rpm-ostree the
  units do not run because `/usr`'s mtime does not move (RHBZ 2230187). This image is never
  upgraded in place by an image tool, and its stamps equal `/usr`'s mtime rather than exceed it.

### PID 1's first program

**Why.** From systemd's exec to the first login's end the one vCPU had ~25 ms idle, and ~21.5 of
them with a disk read in flight (lab 50232356318, 5 boots, block and filemap tracepoints). The
reads were small and serial: ~300 single 4 KiB reads at ~70 µs each on the bench's nested
virtio-blk, unit files, configuration, the small libraries and the ext4 metadata that finds them,
each read when systemd, logind, sshd or root's manager first opened the file. 4 KiB reads in flight
alone held 13.3 ms of the idle, metadata 5.7 (lab 50232668607). No unit waits on another here: the
login waited on the disk, one page at a time (spin-stack/machine#1188, whose premise, that logind
was late, the ledger did not bear out: logind was ready before sshd's auth ended in 20 boots of 20;
the PAM session waits for root's manager).

**What it does.** `/sbin/init` is `/usr/libexec/spin-machine-init`, a static program with no C
library (`image/init/spin-machine-init.c`), so that it reads nothing but itself. It forks; the child,
at nice 19, opens each file `/usr/lib/spin-machine/boot-reads` names (without blocking, and
skipping any that is not a regular file, so a FIFO a workspace put there does not hold it) and
asks for it with `posix_fadvise(POSIX_FADV_WILLNEED)`, which queues the whole file's reads and
returns, then exits.
The parent execs `/usr/lib/systemd/systemd` as PID 1, with the kernel's arguments and environment,
and says so on the console before it exits 127 if that exec fails.
The reads are then in flight together, and systemd and the login find the pages in the cache. The
idle from systemd's exec to the login's end fell from 22.2 to 4.0 ms (lab 50233830179).

**The list.** The files the boot read from systemd's exec to the first login's end, in the order it
first touched them, from three boots' filemap tracepoints on the lab's ledger (lab 50232668607,
branch `lab/1188-logind`), the lab's own files taken out, and spin's user CA, which the supervisor
writes after boot. A versioned library is named by its SONAME link, and systemd's private libraries
and depmod's files by a glob, so a package bump does not stale them. The systemd glob names the
version (`libsystemd-shared-[0-9]*.so`): the `-tpm2` copies beside it are 8.4 MiB that only the TPM
tools link. `build.sh` expands the globs in a chroot of the tree once the modules are in it, and
fails the build if a line names nothing the image has; mkosi's postinst ran before the modules
were there, and no build had depmod's files at that point. A file the boot reads that the list
lacks is read as before; a file it names that the boot no longer reads costs a read in the
background.

**Measured** on the bench, spin's shape and login, v20261218.01, against the release with the same
lab edits, ssh-first: first login −28.5 [−35.2, −21.0], 30 a side (lab 50234307001); sshd accepting
−21.0 [−27.5, −15.6], the console prompt −31.0, the second login +0.3 (noise), QEMU's RSS −6.0
[−9.5, +9.6] (noise). An arm that also read ahead the inode tables and directory blocks the boot
read (`/dev/vda` ranges) gained ~6 ms more (−33.1 [−41.5, −25.6], 40 a side, lab 50233833379) for
+6 MiB of RSS, and its ranges are the filesystem's layout, which each build changes: left out.
Without nice 19 the child ran first and systemd's exec came ~6 ms later; with it the first login
moved the same (−35.0 [−40.7, −27.0] against −34.0, lab 50234307001), so nice 19 stays for the
exec's sake. A restore does not run it: PID 1 is already running.

**Under systemd's initrd.** The shirudo machine boots systemd's initrd, whose systemd switches to
the root and hands its state (the initrd's timestamps and units) only to an `init=` that is the
root's systemd itself, by inode; any other init starts the root's systemd cold. `/sbin/init` is
now this program, so a boot with that initrd names no `init=`: the lab's shirudo machine
(`internal/lab`, `Measurement.cmdline`) and `boot:shirudo`'s guest leave it out, and
`shirudo-check.sh` fails a root whose systemd has no initrd timestamp. Those boots do not read
ahead. spin's path is unchanged: vminitd, or the lab's handoff, execs `/sbin/init`, and the read
ahead runs.

**Bootchart.** The lab's `--edit bootchart` gives the sampler `Init=` the program `/sbin/init`
was, so a chart of the plain machine still runs it.

### The pressure sender

The guest's half of the pressure probe: PSI triggers on CPU, memory and IO, and OOM kills, written
to the host over vsock as they happen (docs/machine.md, "Pressure"). At the lowest priority (`Nice=19`,
idle CPU and IO classes), since it reports on a guest whose CPU may be what is short. As root,
because a trigger with a window under 2 s is root's alone. Out of the OOM killer's way
(`OOMScoreAdjust=-900`), which otherwise took it in the OOM it was reporting (`task boot:pressure`,
2026-11-21); it holds a few MiB. Started with `multi-user.target`, which `spin-machine-boot-rest.service` starts
once the first login's units are up (#581): in a ledger of spin's shape it started at 0.39-0.40 s
on the kernel's clock, after the login (lab 45120692382, 5 boots). Moving it there from a timer 10 s
after the boot moved neither number: bench, spin's shape and login, 20 a side against v20261123.04,
first login −0.8 [−7.8, +4.8] (lab 45120950183), restored −0.8 [−2.9, +2.1] evicted and −0.4
[−3.6, +0.8] cached, the state +2.1 MiB since the sender is running when it is saved (lab
45120950314). Before #581 it was ordered after `multi-user.target` alone and started beside the
first login: 2.6-3.3 ms more between sshd accepting and the login in three runs (labs 44921602512,
44924252325, 44924755505), which is why it waited for a timer until #401. On a restore it is
already running with its triggers armed and dials the host again by itself.

### shirudo's reconcile

A tcx or XDP upatch attaches to the devices that exist when it loads. A device that appears later
runs none of it until `shirudo upatch reconcile` runs. A container's veth is such a device, and
spin's egress seal tells a container's traffic from an agent's by the stamp its entry program sets
on the veth, so until reconcile reaches it a container's packets leave as an agent's
(spin-stack/spin#1915). The rule, the unit and the timer are shirudo's own (`systemd/90-shirudo-xdp-reconcile.rules`,
`shirudo-xdp-reconcile.service.in` and `shirudo-xdp-reconcile.timer` in spin-stack/shirudo), taken
from shirudo's tree at the commit versions.yaml pins when the image is built (image/Dockerfile), with
`ExecStart` naming the runtime image's binary, which is where a shirudo machine's shirudo runs from
(`/run/shirudo/runtime`). There is no copy here: a fix to shirudo's units reaches the image with the
pin, which rebuilds it. The rule starts the unit through `SYSTEMD_WANTS` rather than `RUN+=`,
because a child of udevd inherits its seccomp filter and gets no task mark from shirudo. They are in
the image, not among the files an operator puts on a shirudo machine's root, so that every workspace
has them. The timer runs a pass a minute after the last one ended. udev alone misses two cases.
systemd merges a start that arrives while a pass runs into that pass, which read the devices
before the new one existed. And while both ends of a veth are still in the initial namespace, a
pass takes the end with the lower ifindex, which is the peer Docker then moves into the container.
In both cases the container's packets leave as an agent's until the next pass. That fails closed.
A reconcile refuses while the initrd's eventlog record is pending, and the first NIC's coldplug starts
one before the handover has adopted it, often before the handover's job is queued, since the
machine reaches `spin-machine-login.target` before `multi-user.target` pulls the handover in, so
`After=` orders nothing. The unit therefore skips while the record is pending, and the
handover starts a pass once it has adopted it (#1005, lab 49250497894).
`boot:shirudo` measures the time from `docker run` to the entry program on the veth.

### Timers

All five of the distribution's timers carry `Persistent=true`: a VM resumed from a checkpoint that
sat for a week catches up at the moment it is handed a workload. `motd-news.timer`'s `ExecStart` is
`/etc/update-motd.d/50-motd-news`, deleted with the MOTD, so it could only fail 203/EXEC twice a day
and stay in `systemctl --failed`. `fstrim.timer` is kept because the drives are opened
`discard=unmap`, so a guest's TRIM reaches the overlay and returns blocks to the host, and made hourly
because ext4 only trims block groups that freed something since their last trim, so a run with
nothing to give back is cheap.

## What a workspace keeps

`task boot:workspace` boots a release and checks what a workspace expects. On v20261122.03 (lab
45036254377, 2026-11-22, two vCPUs, 1 GiB) every one held: no unit failed and the system reached
`running`; the journal takes a line; `fstrim.timer` and `systemd-tmpfiles-clean.timer` wait; dpkg's
database is whole and `apt-get check` passes; `en_US.UTF-8` sets without a warning; localhost
resolves; spin has sudo; `/tmp` is a tmpfs; debugfs mounts by hand; docker answers on its socket and
runs a container. Since #509 it also checks that the socket is 0660, group docker, that `spin` runs
a container through that group, and that a uid outside it is refused. Since #512 it loads a zone
by name, formats, mounts and checks a disk the host attaches while the guest runs, and finds
`fusermount3` and `/dev/fuse`. Since #1240 `spin` makes a venv whose pip runs, builds a C program
with gcc and make, and `gh --version` answers (lab 50692890253, on the image of parts run
50691761468). `spin` also finds a file with fd, draws a directory with tree, filters with fzf,
calculates with bc, runs zsh as the login shell `/etc/shells` lists, and holds a detached tmux
session (lab 51333852597, on the image of parts run 51332815752). `spin` also makes a venv
with uv and the system's python, copies a tree with rsync, edits a file with vi, finds an open file
with lsof, queries sqlite3 and makes a zip that unzip reads. It builds a C program with cmake, ninja
and meson. A user who can write nothing of mise's runs go, node, npm, npx and pnpm from a login, a
zsh login and a unit, `spin` from its manager and under sudo, and a Go program builds. A second
version of each, declared by a repository or by a person, runs in place of the image's (lab
51694206519, on the image of parts run 51693304643). `spin` also draws a PDF's page with pdftoppm, and
signs and verifies with gpg, which starts its own agent; none of GnuPG's units is active in root's
manager (lab 51805458949, on the image of parts run 51804655751). Nothing of the desktop runs until it
is started; then Chromium, sandboxed, draws a page on it as `spin`, and FFmpeg reads the screen. `boot:logind` checks sessions, go and node in a
command over ssh, user services and logout. The release workflow runs both on the release's own
image (`release.yml`, the bench job), so a release that loses one fails there.

## What a workspace gives up

The same check asserts what the rows above say is given up, so a row that stops being true fails
it rather than going stale. On v20261122.03 (lab 45036254377):

| Given up | What a workspace sees | Row |
|---|---|---|
| A journal kept across a reboot | The journal is `/run/log/journal/…/system.journal`, in RAM, 8 MB. | `volatile.conf` |
| Unattended apt | No `apt-daily.timer` or `apt-daily-upgrade.timer`. | the timers |
| apt's package lists | `apt install` says "Unable to locate package" until `apt update` has run once. | `/var/lib/apt/lists/` |
| `timedatectl` | It fails: timedated is masked. | `systemd-timedated.service` |
| tracefs | `/sys/kernel/tracing` is empty: `lockdown=confidentiality` keeps tracefs's files out, mounted or not. | `sys-kernel-tracing.mount` |
| debugfs and `/dev/hugepages` at boot | Neither is mounted. debugfs mounts by hand; hugetlbfs is mounted by whoever wants it. | `sys-kernel-debug.mount`, `dev-hugepages.mount` |
| Some tools | No `lsb_release`, `man` or `xxd`. | the packages table (#512) |
| GnuPG's agent from systemd | `gpg-agent.socket` is masked. gpg starts the agent when it needs one, and that one outlives a logout until `gpgconf --kill all`. | the GnuPG sockets |
| A daemon ready at login | The first `docker` command waits 0.47 s for dockerd and containerd (two vCPUs). | `docker.socket` (deferred) |

Issues this review opened, each a decision still to make: the packages a workspace gets
(#512), the journal's persistence,
and the host keys from the first dispatch (#515).

## Measured in this review

Six deviations had no measurement of their own in spin's shape on spin's login. Each was taken
back to what Ubuntu ships by a `lab` edit, one arm each, interleaved against the release in one
`prestart` run: lab 45034963004, 2026-11-22, the bench fleet (c8id.4xlarge, nested), spin's shape
(1 of 16 vCPUs, 128 of 8192 MiB, 16 hotplug disks, sized to 2048 MiB, spin's login), 20 boots a
side, against v20261122.03 with `--edit lane`. A Δ is what taking the change back costs, so
positive means the change earns it. The rule is docs/measuring.md's: a gain only when the interval
excludes 0.

| Deviation | Edit | Cold first login | Restored | Decision |
|---|---|---|---|---|
| `nsswitch.conf` without the `db` entries | `carry-nsswitch` | +0.8 [−8.4, +5.2] | in noise | reverted: Ubuntu's file |
| The volatile journal, its flush masked | `carry-journal` | +6.1 [+2.3, +15.8] (prestarted +6.5 [+3.1, +13.1]) | in noise | kept |
| docker and containerd by socket | `carry-docker` | +13.9 [+11.4, +18.2] | +55.7 [+12.0, +73.9]; into prestarted +40.7 [+33.5, +59.0] | kept, deferred |
| The manager's timeouts and watchdogs (`fast-boot.conf`) | `carry-timeouts` | +0.3 [−5.2, +3.3] | in noise | reverted: systemd's defaults |
| logind, its socket, the user units and the bus without default dependencies | `carry-lane-logind` | +16.5 [+9.8, +20.4] (prestarted +11.0 [+6.2, +18.8]) | in noise | kept, now measured in spin's shape |
| Host keys from the boot's first dispatch | `carry-keygen` | −0.8 [−10.5, +3.5] | in noise | kept for the lane; on spin's path no key is made since #515 |

Reverted means gone from the image: what earns nothing is a difference to explain for nothing. A
workspace now gets Ubuntu's `nsswitch.conf` and systemd's 90 s start and stop timeouts, so a
service that takes longer than 15 s to start is no longer killed. docker's row is deferred: a
checkpoint taken before the first `docker` command holds neither daemon, which is the likely
reason the restore gains more than the cold boot (inferred: the run did not separate it). The edits for the four kept rows stay, so a release can measure
them again; the two reverted ones were deleted with what they took back.
