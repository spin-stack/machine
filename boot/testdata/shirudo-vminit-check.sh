#!/bin/sh
# SPDX-License-Identifier: Apache-2.0
set -eu
trap 'echo SHIRUDO_CHECK_FAILED' EXIT
echo "cmdline: $(cat /proc/cmdline)"
echo "rootfs: $(head -1 /proc/mounts)"
grep -E '^(MemTotal|MemFree|MemAvailable|Shmem):' /proc/meminfo | tr -s ' ' | tr '\n' ' '; echo
sh /shirudo-root.sh
echo "PCR 11: $(cat /sys/class/tpm/tpm0/pcr-sha256/11)"
journalctl -b -u shirudo.service -u shirudo-handover.service --no-pager -o short-monotonic | tail -20
status=$(/run/shirudo/runtime/usr/bin/shirudo status --show-full) || { echo "$status"; exit 1; }
echo "$status"
echo "$status" | grep -Eq '^Status:[[:space:]]+ok$'
echo "$status" | grep -Eq '^[[:space:]]+KeyringSealed[[:space:]]+OK[[:space:]]'
echo "$status" | grep -Eq '^[[:space:]]+LsmAttached[[:space:]]+OK[[:space:]]'
trap - EXIT
echo SHIRUDO_CHECK_OK
