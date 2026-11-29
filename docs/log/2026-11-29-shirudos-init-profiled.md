---
date: "2026-11-29"
order: 100
area: shirudo
title: shirudo's init in the initrd, profiled, and one OpenSSL context for TPM2-TSS (#809)
issues: [809]
runs: [46298750972, 46299644799, 46300837768, 46301603024, 46301602996, 46302189818, 46301602892]
---
*Why:* shirudo's init is 429 ms of the shirudo machine's 1023 ms first login, and ~240 ms of it had never been profiled (#809). *Built:* a profiling build of the pin, spin-stack/shirudo `exp/809-profile`: a mark at each step into the trace and the journal with the process's CPU and TPM time, BPF_LOG_STATS on every program, and a perf sampler of init with kernel callchains and scanned user stacks (labs 46298750972, 46299644799, 46300837768). docs/boot-time.md, "shirudo's init in the initrd", has the table. *Found:* CPU 262 ms of the 428, user 111 and system 151. The two BPF loads 106 ms, 65 of it the verifier; the 60 LSM attaches 64 ms, all ftrace; TPM2-TSS's OpenSSL backend 63 ms of user CPU, a new library context for every hash, HMAC, nonce and key operation; libbpf's CO-RE candidate search 24 ms; the TPM 76 ms over 49 commands. *Done:* spin-stack/shirudo#3 keeps the backend's context for the process. *Measured* (bench, spin's shape at 512 MiB, 20 a side against 8f770c0b): the first login −67.8 [−81.0, −56.8], p50/p95 1023/1060 to 955/978 (lab 46301603024); restored −0.4 [−3.8, +5.6] evicted, +2.6 [−7.8, +23.1] cached (lab 46301602996); init's CPU 263 to 201 ms and its window 429 to 372 in the ledger (lab 46302189818, 5 a side); `check:shirudo` passed (lab 46301602892). *Status:* carried, pinned with spin-stack/shirudo#4 on the fork's `809-init-cpu` until both are merged into spin.
