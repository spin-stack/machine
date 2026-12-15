---
date: "2026-12-15"
order: 22
area: machine
title: 'one bound for a machine and its swtpm: `Spec.Bound` and `Bound.Max`'
---
*Why:* a machine's cgroup bound was composed in spin from machine's parts: spin computed the guest's ceiling again beside `Spec.Overhead`, added each `Disk.Overhead` and rounded the sum up to a page, a rounding machine's doc left out (#1027). The machine's own swtpm ran in the runner's control group with no bound at all, so a swtpm the guest took over could fork until the runner started no thread, or fill memory until the OOM killer chose the runner (spin-stack/spin#3319). *Done:* `Spec.Bound` says once what a cgroup that holds the machine is bounded by: the guest's RAM at its ceiling, QEMU's overhead and, for a TPM, swtpm's 16 MiB and one thread. `Bound.Max` adds each disk's `Disk.Overhead` and gives memory.max in whole pages and pids.max. `Spec.Overhead` and its type are gone, so no caller composes the bound again. A caller places swtpm in QEMU's cgroup through `StartOptions.TPMCmd`. *Measured* (laptop, swtpm 0.10.2 of v20261214.03, in a cgroup of its own): 2.8 MiB idle, 3.5 MiB at most and one task while it made 30 primary keys of RSA-2048 and RSA-3072 and answered 600 GetRandom. *Status:* in place. spin moves onto it once a release carries it.
