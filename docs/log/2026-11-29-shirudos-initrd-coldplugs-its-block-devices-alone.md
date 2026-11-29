---
date: "2026-11-29"
order: 90
area: shirudo
title: shirudo's initrd coldplugs its block devices alone (#851)
issues: [851]
runs: [46288783448, 46288791493, 46288799007]
---
*Why:* in the shirudo machine's initrd, udev replayed an add event for every device and subsystem, while `sysroot.mount` waited only for the root's block device unit. On spin's single vCPU the trigger's enumeration ran ahead of udevd's start, and udevd's workers then handled every device before the root mounted. *Done:* the operator puts a drop-in for `systemd-udev-trigger.service` in the initrd that replays the block devices alone. The initrd's udev database is cleaned at the switch, and the root's own coldplug, filtered since 2026-11-13, replays its subsystems after it. A device node in the root is now as the plain machine leaves it: `/dev/ptmx` keeps the group root. *Measured* (bench, spin's shape at 512 MiB, 20 a side, against the initrd from shirudo's dracut module alone): the first login −53.5 [−63.8, −37.8], p50/p95 1081/1112 to 1027/1053 (lab 46288783448). udevd to `sysroot.mount` went from 54.8 to 12.2 ms (ledger, lab 46288791493). The restored login read −1.4 [−5.3, +3.7] evicted, within noise (lab 46288799007). With the two changes before it, the first login is −167.3 [−181.2, −155.2] on the pin's initrd, and the initrd's systemd outside shirudo's init went from 287.2 to 152.5 ms. *Status:* carried.
