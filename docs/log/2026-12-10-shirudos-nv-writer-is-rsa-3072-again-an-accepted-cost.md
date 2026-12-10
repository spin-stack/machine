---
date: "2026-12-10"
order: 20
area: shirudo
title: "shirudo's NV writer is RSA-3072 again, an accepted cost (#949, #951)"
issues: [951]
prs: [949]
runs: [48561251755, 48563047274, 48565232313, 46267750848]
---
*Why:* with the runtime image sized, v20261210.01's first login still read +110.8 [+76.5, +144.4] against v20261208.01 (lab 48561251755). *Measured* (bench, spin's shape, a TPM and shirudo, 20 a side, 2026-12-10). v20261208.01 took one of v20261210.01's parts at a time (lab 48563047274). The kernel 7.4-rc6 read −0.1 [−10.6, +10.5], QEMU 11.2.0-rc3 +6.6 [−4.6, +12.6] and the release's spin-machine +1.4 [−7.5, +9.4], all within noise. shirudo 5d046779 with a 16 MiB image read +82.7 [+67.3, +104.2]. The whole release with a 16 MiB image read +106.9 [+70.0, +134.1], which is within noise of shirudo's alone (+24.2 [−14.1, +54.6]). Within shirudo the cost is the NV writer. The fork dropped its ECDSA P-256 writer along with upstream's P-256 (#949), so init again creates the writer as an RSA-3072 primary at every boot, and the TPM searches for its primes each time. v20261210.01 at 16 MiB with the P-256 writer put back (spin-stack/shirudo `exp/951-p256-writer`) read −113.8 [−150.6, −61.2] against the same tree without it, and +6.7 [−43.5, +47.7] against v20261208.01, within noise (lab 48565232313). That matches what the P-256 writer took off when it came in, −144.6 [−167.0, −103.8] (lab 46267750848). The prime search also widens the spread: the first login's p95 rose from 988 to 1161 ms in the same run. *Status:* in place, and the cost is accepted. The writer's key type follows upstream's crypto, and keeping P-256 or moving to another curve would be a divergence from upstream that the fork does not make.
