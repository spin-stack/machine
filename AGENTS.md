# Working in this repository

A virtual machine: QEMU, a guest kernel, a base image, and the definition of the machine they
make. Anything that gets a workspace to its first login sooner may live here.

## The goal

**A cold boot to the first SSH login in under 100 ms** (`task boot:ssh-first`), and a checkpoint
restored to the same login (`task boot:restore-first`). A change goes in when it moves one of the
two, interleaved against the release, without making the other worse, or when it is a functional
change (security, correctness). Every other number (a phase, an initcall, a unit's time) is a tool
for finding why one of the two moved, never a target. `docs/boot-time.md` says where both stand,
`docs/measuring.md` how a number is taken and read.

Every part of the machine may be changed: the kernel, systemd, QEMU, qboot and swtpm are ours to
patch. Carry a patch where that part's patches live (`kernel/patches`, `qemu/patches`,
`qemu/qboot`, `qemu/swtpm`, `image/systemd`, `image/openssh`; an experiment's systemd patch in
`image/systemd/experiments`). A kernel patch follows the kernel's coding-style.rst, read against it
and not only checkpatch. A carried patch is not offered upstream until it has run in production:
never ask whether to send one or draft one for sending. Record its upstream relevance in its header
or its issue.

## What must not break

1. **The base image is never written to.** Overlays share it read-only through a qcow2 backing
   chain; one write silently corrupts every overlay. A new image is written beside it and renamed.
2. **No identity in the base image**: no hostname, machine-id value, resolv.conf, SSH host keys or
   random seed.
3. **CPUs, memory and devices stay dynamic** (CPU hotplug, virtio-mem, balloon free page
   reporting, disk hot(un)plug). Never trade any of it for boot time; make it cheaper instead.
4. **systemd runs the guest.** An init without it is only a bound on what systemd costs.

A checkpoint resumes only into a machine whose record matches (`machine.CanResume`). Changing the
machine is allowed when it serves the goal: `task boot:compat` names the first release whose
checkpoints it refuses, `task boot:record` checks a machine resumes its own.

## Experiments

`docs/measuring.md` is the method. Before a run: read the "Measured and rejected" records
(`spin-machine-dev docs tables`) and `docs/log/rework.md`, since an idea already there needs a new
reason; search outside the repo for prior art (mailing lists, trackers, LPC, KVM Forum, Firecracker,
Kata, Clear Linux) and put it in the budget entry; write the budget entry first (phase, p50, ceiling,
deciding result). Measure spin's shape and name it on every table. Decide on the two goal numbers,
interleaved in one run against the release, one change per arm; a gain is a bootstrap 95% interval
of Δp50 that excludes 0. Never compare numbers from two runs. Check that an instrument sees the
phase it claims. When a change decides something, add its record to `docs/experiments` and its entry
to `docs/log` (`gates/docs_test.go` checks their shape); a record that moves changes its `decision`.

A decision, open question or follow-up is a GitHub issue (spin-stack/machine or spin-stack/spin).
A rejected proposal's issue carries the label `rejected`; a finding that does not apply here,
`not-affected`. The image explains itself in `docs/image.md`, not in files under `image/`.

## Trying the machine

`spin-machine` (`spin-machine-dev build spin-machine`) runs the machine by hand; rebuild it after
changing `machine/`. Without `--disk` it boots the base under a throwaway overlay; `--disk` opens
the file as given, so never point it at `rootfs.qcow2`. A script piped to `--init /bin/sh` over
`--console stdio` loses its first bytes: start it with ten or more blank lines. After `detach`, the
guest notices the ejection asynchronously. Ask the guest kernel for a feature (`/dev/vhost-vsock`),
never for its module: it has none.

## Before pushing

Run `task lint test mutate` after `git fetch origin`. `/tmp` may be a tmpfs: put scratch under
`/var/tmp/<name>` and point `TMPDIR` there.
