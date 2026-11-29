---
date: "2026-11-29"
order: 10
area: machine
title: a shirudo machine's initrd mounts the root without waiting out PID 1's mount rate limit (#851)
issues: [851, 809]
runs: [46215179933, 46215684888, 46215190093, 46216177226]
---
*Why:* the shirudo machine, every probe's default since #809, read ~3.3 s to its first login on the bench against 0.35 s for the plain one, and 0.8 s of it had nothing in the journal between the root's fsck and `sysroot.mount` (#851). *Traced* (ledger, 5 boots, lab 46215179933): 827 ms from the fsck's end to the mount's start, 818 of them with the vCPU idle and PID 1 asleep until a timer. That timer is the end of systemd's rate limit on its watch of `/proc/self/mountinfo`, 5 changes a second (src/core/mount.c), while which it holds every mount job. Systemd at debug (lab 46215684888) logged the watch leaving the limit just before the mount: the credentials filesystems of journald, sysctl, three tmpfiles units and fsck had made about a dozen changes in the initrd's first second. *Done:* `SYSTEMD_DEFAULT_MOUNT_RATE_LIMIT_BURST=50`, systemd's own override, in init's environment on the kernel command line, where TERM=dumb is. At 1000 on a release's command line the first login read −801.3 [−847.3, −731.1] (lab 46215190093). At 50 from this checkout's spin-machine, against main's: −807.9 [−861.1, −740.4], p50 3286 to 2478 and p95 3450 to 2820, and the plain machine +3.9 [−5.6, +9.3], within noise (lab 46216177226; bench, spin's shape at 512 MiB, 20 a side). *Status:* carried. 50 is four times what that initrd makes and still a limit on a storm of mounts in the root. The rest of the 2.5 s is #851's.
