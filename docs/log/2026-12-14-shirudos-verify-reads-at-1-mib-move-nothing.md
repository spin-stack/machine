---
date: "2026-12-14"
order: 40
area: shirudo
title: shirudo's verify reads at 1 MiB move nothing (#983)
issues: [983, 1058]
runs: [49211803881, 49212545031, 49212545043]
---
*Why:* shirudo's init reads each dm-verity image whole with O_DIRECT in 64 KiB reads, and with a stack on every switch it waited 20.8 ms in 272 of them while the boot keys were enrolled and 16.7 ms in 256 while the runtime was mounted again (lab 49211803881). *Measured* (bench, spin's shape, a TPM and shirudo, main's kernel, shirudo 81f43513 against 55e86119, which reads 1 MiB at a time, 40 a side, interleaved, 2026-12-14): the first login −2.2 [−12.9, +12.7], within noise (lab 49212545031). In the ledger shirudo's init read 267-271 ms against 268-271 (lab 49212545043). The time is dm-verity's hashing and the loop device's copy of each block, which the request's size does not change. *Done:* nothing carried. *Status:* rejected, #1058.
