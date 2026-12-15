---
date: "2026-12-15"
order: 31
area: image
title: a unit's seccomp filters built once and loaded as BPF (#686)
issues: [686, 983]
runs: [49530476759, 49530471524, 49531925957]
---
*Why:* every executor before the login built its unit's seccomp filters with libseccomp, ~19 ms of CPU for the initrd's udevd and ~7 for journald on the one vCPU, and a bound that dropped them in the initrd alone read −21.6 ms (#983). The filters are a function of the unit's settings, the kernel and libseccomp. *Done:* `image/systemd/seccomp-cache.patch`: an executor names an entry by the SHA-256 of every input of its seccomp steps and, where `/usr/lib/systemd/seccomp-cache/<name>` exists, loads its programs at the same two steps in the same order instead of building them; where `/run/systemd/seccomp-record` exists it records the entry it lacks. The shirudo operator's guest restarts journald, udevd and logind to record theirs, and the initrd and the root carry them. *Measured* (bench, spin's shape, a TPM and shirudo, v20261214.03 with the arm's executor built with the patch and its entries recorded by the operator's guest, 60 a side, interleaved, trees on /dev/md0's ext4 so that no boot hashed its initrd): the first login −25.1 [−29.8, −21.6], p50/p95 831/855 to 806/827, sshd accepting −24.2 [−29.3, −19.4], QEMU's RSS unchanged (lab 49530476759). The ledger's unattributed CPU, the executors', −17.0 [−21.5, −13.5], with no executor missing an entry (lab 49530471524), and each process's filter count equal on both arms (lab 49531925957). *Status:* carried.
