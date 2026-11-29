---
date: "2026-11-29"
order: 110
area: kernel
title: a BPF trampoline attach no longer walks every ftrace record (0034, #809)
issues: [809]
runs: [46300837768, 46302514288, 46302514364, 46302514609]
---
*Why:* shirudo's init attaches 60 LSM programs from the initrd (#809), 64 ms of kernel CPU, and the sampler put 36 ms of it in `__ftrace_hash_update_ipmodify`, `ftrace_lookup_ip` its leaf (lab 46300837768). On x86 the trampolines share one direct ops, so every attach changes its hash, and the function walks all 43,197 records to find the few the new hash covers. A direct ops sets no flag; it only asks each newly covered record that already has IPMODIFY whether it may share it. *Done:* kernel 0034 looks those records up by the new hash's entries; the IPMODIFY path keeps its walk. The kernel build asserts it in the compiled source. *Measured* (bench, spin's shape at 512 MiB, shirudo 8f770c0b, 20 a side against main's kernel): the first login −38.0 [−50.7, −29.8], p50/p95 1025/1058 to 987/1015 (lab 46302514288); restored +1.7 [−1.4, +3.4] evicted, +1.1 [−2.8, +6.6] cached (lab 46302514364); `check:shirudo` passed (lab 46302514609). *Status:* carried. ftrace's other two walks of every record, `ftrace_replace_code` and `__ftrace_hash_rec_update`, are most of the ~28 ms left.
