---
date: "2026-11-29"
order: 70
area: shirudo
title: shirudo's initrd without tpm2-tools and the libcurl it brought (#851)
issues: [851]
runs: [46286708452, 46288783448, 46288791493]
---
*Why:* the shirudo machine's initrd was 76.2 MB unpacked and 26.7 MB of zstd, and the kernel spent 113 ms of a kworker's CPU unpacking it before the initrd's PID 1 (ledger, lab 46286708452). 16.5 MB of it came with dracut's `tpm2-tss` module, which the operator's guest took because it installed tpm2-tools: tpm2-tools, libtss2-fapi, and the libcurl, GnuTLS, Kerberos and LDAP they link, none of which the initrd runs. Without tpm2-tools the module stays out, and with it the libraries `systemd-pcrextend` loads with `dlopen()` to measure `enter-initrd` and `leave-initrd`: it runs `--graceful` and measured nothing, with the unit still succeeding. *Done:* shirudo's dracut module asks dracut for those libraries itself, and `shirudo-gen-initrd --check` refuses an initrd without them (spin-stack/shirudo c1118d6f, pinned); the operator's guest no longer installs tpm2-tools. PCR 11 after the boot is the value an initrd with tpm2-tools leaves (laptop, one boot each). *Measured* (bench, spin's shape at 512 MiB, 20 a side, the change as a shirudo commit against the pin): the first login −38.2 [−50.3, −23.4], p50/p95 1195/1229 to 1157/1185 (lab 46288783448); the kernel's clock to the initrd's PID 1 193.6 to 168.7 ms (lab 46288791493, 5 a side). *Status:* carried.
