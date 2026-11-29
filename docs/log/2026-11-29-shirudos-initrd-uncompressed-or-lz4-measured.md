---
date: "2026-11-29"
order: 100
area: shirudo
title: "shirudo's initrd uncompressed or as lz4, measured and rejected (#851, #864)"
issues: [809, 851, 864]
runs: [46288783448, 46290436558, 46290445396, 46290453622]
---
*Why:* after #851's three changes, the shirudo machine's initrd is 56 MB of cpio in 19.6 MB of zstd -15, and the kernel still spends ~50 ms decompressing it before the initrd's PID 1. *Measured* (bench, spin's shape at 512 MiB, 20 a side): uncompressed, the first login read −57.0 [−73.1, −40.4] (lab 46288783448), and in a second run −49.5 [−66.1, −37.0]. In that run, lz4 (dracut `--lz4`, with `lz4` in the operator's packages) read −48.0 [−63.8, −36.7], and uncompressed against lz4 −1.5 [−13.2, +10.9] (lab 46290436558). The kernel's clock to the initrd's PID 1 is 181.1 ms with zstd, 129.2 with lz4 and 112.0 uncompressed (ledger, lab 46290445396). What the archive occupies stays in guest RAM until free page reporting hands it back. QEMU's anonymous RSS at the second login is +11.4 MiB for lz4 and +32.0 uncompressed, and a checkpoint at the boot's end is +9.3 MiB for lz4 (lab 46290453622). The restored login with lz4 is within noise. *Status:* uncompressed rejected, since it is no faster than lz4 and twice its memory. lz4 is a gain by the acceptance rule that costs scalability, which #809 ranks before speed: rejected by the owner, and zstd stays (#864).
