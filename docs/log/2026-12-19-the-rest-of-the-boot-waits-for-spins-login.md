---
date: "2026-12-19"
order: 10
area: image
title: "the rest of the boot waits 0.4 s for spin's first login (#1234)"
issues: [1234]
runs: [50551173423, 50551467595, 50552399298, 50552401699, 50552404017]
---
*Why:* `Type=idle` starts the rest of the boot when systemd's first jobs are done, which was after the login while the lab stood in for spin's supervisor. The real one (#1153) registers and installs the run's user CA before it lets a login in, so the rest started at 578 ms p50 on the guest's clock, right after sshd accepted, and udev, shirudo's handover, tmpfiles and sysctl shared the one vCPU with the login (lab 50551173423, 10 boots). *Done:* `spin-machine-boot-rest.service` sleeps 0.4 s before it starts `multi-user.target`. *Measured* as a drop-in on v20261218.06's image, bench, spin's machine, 40 a side, interleaved (lab 50551467595): first login −160.6 [−168.9, −148.5], p50/p95 853/889 to 693/732; accept to login −131.8 [−149.1, −117.1]; second login −20.1 [−38.1, −8.9]. Held 3 s, −160.8 [−171.9, −150.3], so 0.4 s gets all of it. restore-first (lab 50552404017): the cold login −169.3 [−182.3, −152.5] again, the restored one within noise, evicted −8.6 [−13.6, +3.4] and cached −2.0 [−15.7, +6.1], the state −10.0 MiB, and the boot finished +279.1 [+248.7, +304.9], which is what a workspace's tasks wait for. `boot:workspace` and `boot:logind` pass on it (labs 50552399298, 50552401699). *Status:* in place. The sleep is a fixed time: a login that takes longer overlaps with the rest again, as before. What the supervisor spends before sshd answers, 140 ms, is spin's.
