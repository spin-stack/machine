# Working in this repository

A virtual machine: QEMU, a guest kernel, a base image, and the definition of the machine they
make. Anything that gets a workspace to its first login sooner may live here.

## Changing a part

Every part of the machine may be changed: the kernel, systemd, QEMU, qboot and swtpm are ours to
patch. Carry a patch where that part's patches live (`internal/patched.Parts`; gates hold it). A
kernel patch follows the kernel's coding-style.rst, read against it and not only checkpatch. A
carried patch is not offered upstream until it has run in production: never ask whether to send one
or draft one for sending. Record its upstream relevance in its header or its issue. The image
explains itself in `docs/image.md`, not in files under `image/`.

## What must not break

1. **The base image is never written to.** Overlays share it read-only through a qcow2 backing
   chain; one write silently corrupts every overlay. A new image is written beside it and renamed.
2. **No identity in the base image**: no hostname, machine-id value, resolv.conf, SSH host keys or
   random seed.
3. **systemd runs the guest.** An init without it is only a bound on what systemd costs.

A checkpoint resumes only into a machine whose record matches (`machine.CanResume`). Changing the
machine is allowed when it serves the goal (`docs/measuring.md`): `task boot:compat` names the
first release whose checkpoints it refuses, `task boot:record` checks a machine resumes its own.

## Trying the machine

`spin-machine` (`spin-machine-dev build spin-machine`) runs the machine by hand; rebuild it after
changing `machine/`. After `detach`, the guest notices the ejection asynchronously.

## Before pushing

Run `task lint test mutate` after `git fetch origin`. A branch that grows an area of the tree
(`machine`, `qmp`, `seal`, `cmd`, `internal`, `boot`, `gates` or `other`, code and tests apart)
says by how much and why in a commit's trailer, `Grows: <area> <code|tests> <lines> <why>`, which
`growth` in `task lint` prints when one is missing. `/tmp` may be a tmpfs: put scratch under
`/var/tmp/<name>` and point `TMPDIR` there.
