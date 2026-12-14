---
date: "2026-12-14"
order: 43
area: shirudo
title: shirudo removes the boot keys' mappings while the guards load
issues: [983]
runs: [49210895065, 49211803881, 49213146682, 49215501268, 49214079459, 49213146591, 49214079488, 49214520515, 49217163014, 49221057915]
---
*Why:* before shirudo's init sealed its state and loaded the guards, it removed the two dm-verity mappings it had enrolled the boot keys from. Each DM_DEV_REMOVE waits in rcu_barrier() as the device's slab caches are destroyed, and in synchronize_srcu(): 20.3 ms, 12-14 of them with the one vCPU idle (raw_syscalls ledger and off-CPU stacks, labs 49210895065, 49211803881, #983). *Measured* (bench, spin's shape, a TPM and shirudo, main's kernel, shirudo 81f43513 against the same with the removal in a thread that init waits for after the guards' bpf_object__load() and before the identity and any guard attach, 40 a side, interleaved, 2026-12-14): the first login −15.2 [−18.9, −10.1] (lab 49213146682), and the commit after review −8.6 [−13.5, −2.3] (lab 49215501268); the restored login within noise (lab 49214079459). The ledger: init's disk wait 75-82 ms to 57-61 (lab 49213146591). `check:shirudo` passed (labs 49214079488, 49214520515, 49217163014, and 49221057915 on the pinned tree). *Done:* spin-stack/shirudo#64 on patch/boot, and #66 for its Coccinelle check, merged into spinbox by #65, pinned at 623baaa4. An independent adversarial reviewer found no weakening. It found two correctness issues, both fixed before the merge: a path out of the guards' load that did not wait, and a fallback that could release twice. *Status:* carried from the next release.
