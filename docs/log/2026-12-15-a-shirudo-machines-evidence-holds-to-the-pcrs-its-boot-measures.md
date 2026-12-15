---
date: "2026-12-15"
order: 21
area: shirudo
title: a shirudo machine's evidence holds to the PCRs 4 and 9 its boot measures, and to none a bit off
runs: [49424489307, 49423902789, 49423225581]
---
*Why:* machine computes what the firmware of a TPM machine leaves in PCRs 4 and 9 (`Spec.PCRs`) as "what a verifier pins", and no verifier pinned it: spin's control plane holds a workspace's evidence to its seal and config root, and the kernel, command line and initrd it booted were the host's word (#1045). *Done:* `boot:shirudo` takes the evidence of its spin-shaped shirudo machine over a fresh nonce, at the first login and again after the checkpoint resumes, and has the runtime image's shirudo verify it with `--expect-pcr=4` and `--expect-bind-pcr=9` at what `Spec.PCRs` computes in the SHA-256 bank, beside spin's `--allow-runtime-events --require-initrd --strict-anchor`; a pin of either a bit off is refused, exit 1. *Measured* (bench, check:shirudo on v20261214.03): both held before and after the resume, "PCR 4 matches the expected value" and "binding: PCR 9 held the expected value": nothing in the initrd extends PCR 9 before shirudo's init binds (lab 49424489307, 49423902789). The first run, with the verifier on the host, failed before it read the evidence: `attest verify` locks its memory, and the lane's user may lock 8 MiB where spin's control plane unit has LimitMEMLOCK=infinity (lab 49423225581); it verifies in the guest now. *Status:* the machine half; spin pinning the same two values at attestation is its own issue.
