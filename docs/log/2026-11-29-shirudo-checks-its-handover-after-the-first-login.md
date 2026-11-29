---
date: "2026-11-29"
order: 40
area: shirudo
title: shirudo signs with a P-256 writer and checks its initrd's handover after the first login (#851)
issues: [848, 851]
runs: [46267750848, 46268471287, 46272968838, 46272969323]
---
*Why:* after lever 1 the shirudo machine's first login was ~1.95 s on the bench. Two of its costs were shirudo's own: the RSA-3072 NV writer's creation, 22-283 ms a boot by its prime search, and the root file system's `shirudo init` before `sysinit.target`, 288 ms of span on the login's path, which checks a handover the initrd has already enforced (#851). *Done*, in spin-stack/shirudo#1 at 88f98882: the writer is an ECDSA P-256 key, and an initrd whose init completed leaves `/run/shirudo/initrd-complete`, which skips `shirudo.service` and runs the same init in `shirudo-handover.service`, wanted by `multi-user.target`. Its eventlog fix (0136c5af) keeps a reader beside the handover's adoption from seeing the initrd's record twice, which said `tampered` at the first login (#848). `internal/shirudo` installs the second unit where the shirudo ships it, and `boot:shirudo` fails unless the unit the mark names ran init to its end and the other did not run. *Measured* (bench, spin's shape at 512 MiB, 20 a side): the first login −412.7 [−440.2, −369.0], p50/p95 1965/2046 to 1552/1584 against 975afe0's shirudo (lab 46272969323); each change alone −144.6 [−167.0, −103.8] (lab 46267750848) and −249.4 [−281.2, −199.1] (lab 46268471287). The restored login +5.6 [−3.3, +13.1] evicted and +6.8 [−16.1, +14.3] cached, within noise; the state is +10.0 MiB, since the handover is the boot's last job and the checkpoint follows it (lab 46272968838). *Status:* carried. What is left: the initrd's own init, ~1 s of the 1.55.
