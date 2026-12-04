---
date: "2026-12-03"
order: 10
area: qemu
title: a TPM command completes inside the start write within 1 ms (0013, #860)
issues: [851, 860]
runs: [47231867269, 47231873254, 47234042415, 47234045520, 47234050891]
---
*Why:* running every TPM command inside tpm-crb's START write took −30.4 ms off the first login and was rejected for holding the BQL for swtpm's whole time (#851, lever 3). *Done:* qemu/patches/0013 hands the command to the thread pool as before and waits up to 1 ms, BQL held, for the worker; a command answered within it completes before the write returns, a slower one on the main loop as before (#860). The build holds both halves under qtest: short TPM2_GetRandom commands are done when the write returns, and with swtpm stopped the write returns and the command completes once it runs. *Measured* (bench, spin's shape, the release's image, main's kernel and QEMU of parts run 47231873254 against the same with 0013, parts run 47231867269, shirudo 412dc8f3, 2026-12-03): the first login −13.3 [−19.9, −6.7], p50/p95 915/952 to 901/928 (lab 47234042415, 60 a side); restored within noise, +1.4 [−0.1, +4.3] evicted and −0.1 [−1.4, +2.8] cached (lab 47234045520, 20 a side). The ledger with the TPM kprobes (lab 47234050891, 5 a side): a boot's 326 commands slept in `tpm_transmit` 23 times instead of 326, and spent 87.5 ms there instead of 133.8. The ones that still slept were the boot's first, before the pool had a worker, and those longer than the bound, up to 2.2 ms. No command on this login's path took over 20 ms, so no RSA primary was among them. *Status:* carried.
