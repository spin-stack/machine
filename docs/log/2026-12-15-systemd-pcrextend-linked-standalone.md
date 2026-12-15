---
date: "2026-12-15"
order: 30
area: image
title: systemd-pcrextend linked standalone, without libsystemd-shared-tpm2 in the shirudo initrd (#1066)
issues: [1066, 983]
runs: [49525674216, 49525710822]
---
*Why:* the shirudo initrd carried `libsystemd-shared-tpm2.so`, 5.75 MB, for one user, `systemd-pcrextend`, and the kernel unpacks the initrd on the one vCPU before PID 1 (#983). Merging the TPM2 build into the boot's libsystemd-shared cost the login +9.7 to +20.0 ms, so the second build stays. *Done:* the TPM2 build links `systemd-pcrextend` statically with `-Dstandalone-binaries=systemd-pcrextend` (0.75 MB with `--gc-sections`, needing libc and libm alone, its dlopen notes for tpm2-tss kept), and `systemd-tpm` carries it under its own name. The initrd reads 50.86 to 45.83 MB unpacked and 18.04 to 16.17 MB of zstd. *Measured* (bench, spin's shape, a TPM and shirudo, v20261214.03 with the arm's initrd made by the operator's dracut with this build's binary, 60 a side, interleaved, trees on /dev/md0's ext4 so that spin-machine kept each initrd's digest and no boot hashed one on its clock): the first login −10.6 [−15.7, −7.8], p50/p95 832/849 to 821/835, sshd accepting −12.4 [−15.6, −8.8], QEMU's RSS −5.7 MiB (lab 49525674216). The ledger, 3 a side: PID 1 −8.5 [−15.4, −2.4], before QEMU's exec 31.4 and 31.3 ms, and PCR 11 extended with `enter-initrd` and `leave-initrd` in every boot of both arms (lab 49525710822). *Status:* carried.
