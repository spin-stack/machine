---
date: "2026-12-18"
order: 10
area: image
title: "PID 1's first program reads the first login's files ahead"
runs: [50232356318, 50232668607, 50233830179, 50234307001]
---
*Why:* #1188 said logind's readiness held the first login's PAM session. The ledger did not bear that out: logind was ready (149.6 ms on the kernel's clock) before sshd's auth ended (168.3) in 20 boots of 20, and the session waits for root's manager (189.5). What held the login was the disk: from systemd's exec to the login's end the one vCPU was idle ~25 ms, ~21.5 of them with a read in flight, ~300 serial 4 KiB reads of unit files, configuration, small libraries and ext4 metadata at ~70 µs each on the bench's nested virtio-blk (labs 50232356318, 50232668607). *Done:* `/sbin/init` is a static program with no C library that forks a child at nice 19, which asks for the ~290 files `/usr/lib/spin-machine/boot-reads` names with `posix_fadvise(WILLNEED)`, and execs systemd. The list is three boots' filemap tracepoints, SONAME links and globs in place of versions; the build fails on a line that names nothing. The lab's bootchart edit gives the sampler `Init=` whatever `/sbin/init` was. *Measured* (bench, spin's shape and login, against v20261218.01): first login −28.5 [−35.2, −21.0], 30 a side (lab 50234307001); the idle from systemd's exec to the login's end 22.2 → 4.0 ms (lab 50233830179). Reading the boot's inode tables and directory blocks ahead as well gained ~6 ms more for +6 MiB of RSS, on ranges each build moves: left out. *Status:* in place.
