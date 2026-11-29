---
date: "2026-11-29"
order: 105
area: shirudo
title: libbpf's CO-RE candidate search reads one name's types, not all of vmlinux (#809)
issues: [809]
runs: [46300837768, 46302148236, 46303644385, 46302774309, 46303644353, 46302189818, 46302774182, 46303644413]
---
*Why:* loading bpf2 and seal from the initrd, libbpf resolves their CO-RE relocations against the kernel's BTF, and for every local type it walks all 108,402 vmlinux types: 24 ms of init's user CPU in the sampler (lab 46300837768, #809). *Done:* spin-stack/shirudo#4 groups vmlinux's types by the hash of their essential name for the relocation pass, ids ascending, and searches one group with the same checks. Over every named local type of both objects the two searches returned the same candidates in the same order. *Measured* (bench, spin's shape at 512 MiB, 20 a side against 8f770c0b): the first login −23.1 [−30.7, −1.8] (lab 46302148236); stacked on spin-stack/shirudo#3, −88.2 [−99.0, −65.3] against #3's −67.8 alone (lab 46303644385); restored no worse, alone and stacked (labs 46302774309, 46303644353). The ledger saw init's CPU 263 to 249 ms and its window within noise at 5 a side (lab 46302189818). `check:shirudo` passed (labs 46302774182, 46303644413). *Status:* carried, pinned with #3 on the fork's `809-init-cpu` until both are merged into spin.
