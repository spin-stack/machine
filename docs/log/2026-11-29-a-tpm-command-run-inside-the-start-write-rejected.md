---
date: "2026-11-29"
order: 60
area: qemu
title: a TPM command run inside the guest's start write, measured and rejected (#851)
issues: [851, 860]
runs: [46273647612, 46273650836, 46274812245, 46274837561, 46274837821, 46274837838, 46275881507, 46276747177]
---
*Why:* QEMU's tpm-crb completes a command from the main loop after a thread-pool worker has run it, so the guest's first status read after the start write always finds it running and the guest sleeps; Cloud Hypervisor's CRB runs the command inside that write (#851, lever 3). *Tried* on branch `qemu/851-crb-sync` (parts run 46273647612): the command on the vCPU thread with the BQL held, completed before the write returns. *Measured* (bench, spin's shape at 512 MiB, 2026-11-29): against main at fb8cee8 the first login −107.6 [−155.0, −48.5] (lab 46274812245, 20 a side), restored within noise (lab 46274837838); no command sleeps in `tpm_transmit`, 708 a boot to 0 (lab 46274837561), and the start write's exit now lasts swtpm's time (lab 46274837821). On the release's kernel, without 0033, it read +8.4 [−44.1, +51.8] against itself with 0033, so 0033 has nothing left to do beside it. On main with shirudo 88f9888, alone −37.6 [−55.1, −30.3] (lab 46276747177, 20 a side), and on top of 0012 −30.4 [−37.3, −22.6] (lab 46275881507, 60 a side; the QEMU with both, parts run 46273650836). *Status:* rejected: the BQL held for swtpm's time stops QEMU's main loop, its monitors and every other vCPU on a slow command, and a swtpm that never answers hangs the machine. A bounded wait that keeps the gain without the hold is #860.
