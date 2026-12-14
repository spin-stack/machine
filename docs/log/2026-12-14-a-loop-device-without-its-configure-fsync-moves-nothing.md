---
date: "2026-12-14"
order: 41
area: kernel
title: a loop device without its configure fsync moves nothing (#983)
issues: [983, 1071]
runs: [49211803881, 49214065423]
---
*Why:* shirudo's three loop configures under dm-verity waited 8.9 ms in jbd2_log_wait_commit() under the vfs_fsync() loop_configure() makes of every backing file, since ext4 gives an inode read in the running transaction that transaction's tid (lab 49211803881). *Measured* (bench, spin's shape, a TPM and shirudo, main's kernel against the same with 0037, which writes back only for a device configured in direct I/O mode, 60 a side, interleaved, 2026-12-14): the first login −5.9 [−14.0, +0.7], within noise (lab 49214065423). *Done:* nothing carried; the patch is at tag archive/exp/983-kernel-0037-loop-fsync. *Status:* rejected, #1071.
