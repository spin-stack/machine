---
date: "2026-11-29"
order: 80
area: shirudo
title: shirudo's initrd is its dracut module and what that depends on (#851)
issues: [851]
runs: [46286668841, 46288783448, 46288791493, 46288799007]
---
*Why:* the operator built shirudo's initrd with `--no-hostonly`, so dracut took every module whose check passed in its guest. Among them were dracut's own shell hooks: `dracut-cmdline` alone ran ~70 ms of forks before udevd could start (bootchart, lab 46286668841). The root's fsck, virtiofs, NVDIMM, resume, LUN-mask and terminfo modules came too, and none of them serves this machine. *Done:* the operator passes `--modules shirudo`, so the initrd is shirudo's dracut module and the modules it depends on: systemd and its initrd units, journald, tmpfiles, sysctl, udevd and the phase measurement. That is 92 files fewer and 3.8 MB less unpacked. Gone with them are dracut's `rd.*` options, its emergency shell and the root's fsck in the initrd, which the plain machine never ran either. *Measured* (bench, spin's shape at 512 MiB, 20 a side, against the initrd without tpm2-tools): the first login −75.7 [−92.6, −66.9], p50/p95 1157/1185 to 1081/1112 (lab 46288783448). The initrd's systemd outside shirudo's init went from 285.4 to 224.1 ms (ledger, lab 46288791493). The restored login, with this change and the one before it, read −3.1 [−11.8, +0.4] evicted, within noise (lab 46288799007). *Status:* carried.
