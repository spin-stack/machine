---
date: "2026-12-14"
order: 20
area: shirudo
title: the shirudo initrd's executor seccomp, as a bound, is 21.6 ms of the cold first login
runs: [49204314299, 49204323569, 49199324381]
---
*Why:* the raw_syscalls ledger of the shirudo machine put ~19 ms of CPU in the initrd udevd's executor before its exec, most of it libseccomp building ~27 filters in userspace, and ~7 ms in journald's, both on the one vCPU before shirudo's init (lab 49199324381, #983). *Measured* (bench, spin's shape, a TPM and shirudo, v20261214.01 with shirudo 6fcf3ff0 against 2ec3d6b1, which drops those units' seccomp and kernel-protection settings in the initrd, both with the initrd trim, 60 a side, interleaved, 2026-12-14): the first login −21.6 [−28.1, −16.1], p50/p95 919/942 to 898/925, sshd accepting −21.6 [−27.4, −17.7] (lab 49204314299). The ledger's initrd tasks before the login read 264-268 ms against 290-293, the udevd executor gone from them (lab 49204323569). *Done:* nothing carried: the arm turns sandboxing off only to measure what it costs. The number is on #686, the systemd patch that builds a unit's filters once and applies the same filters, which is the carry path. *Status:* a bound, recorded as rejected.
