---
date: "2026-11-29"
order: 20
area: shirudo
title: shirudo opens the TPM once a process and swaps fewer contexts through the resource manager (#851)
issues: [851]
runs: [46215179933, 46261075649, 46261075682]
---
*Why:* 1.27 s of the shirudo machine's boot was inside `tpm_transmit`: 551 TPM commands, 445 of them the kernel's `/dev/tpmrm0` resource manager loading, saving and flushing shirudo's keys and sessions around each command, because every connection kept its salt key loaded and `shirudo init` made seven connections a boot, and it created its RSA-3072 NV writer twice (lab 46215179933, #851). *Done*, in spin-stack/shirudo#1: the salt key is loaded only while a session starts, the opens of a process share one connection, and the writer's saved context is loaded for the register's first extension. Key types, templates, policies and `shirudo.service`'s ordering are unchanged. *Measured* (bench, spin's shape at 512 MiB): the ledger with the TPM kprobes, each commit in turn, 551, 385, 300 and 306 commands a boot and 1207, 873, 739 and 777 ms in `tpm_transmit` (p50 of 5, lab 46261075649); the writer's commit saves the second creation's time less ~25 ms of context save and load, 22 to 283 ms a boot before it, which 5 boots a tree cannot resolve at the median. First login −512.3 [−649.3, −460.8], p50 2466 to 1954 and p95 2689 to 2026 (lab 46261075682, 20 a side). *Status:* carried. What is left: ~8 ms a command for the HMAC session's swap, the transport's round trip (#851, lever 1a), and the root's init on the login's path.
