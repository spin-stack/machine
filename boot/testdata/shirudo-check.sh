#!/bin/sh
# SPDX-License-Identifier: Apache-2.0
set -eu
trap 'echo SHIRUDO_CHECK_FAILED' EXIT

echo "kernel: $(uname -r)"
echo "lockdown: $(cat /sys/kernel/security/lockdown)"
echo "cmdline: $(cat /proc/cmdline)"
ls -l /dev/tpm0 /dev/tpmrm0

# Both halves of init, each to its end: the initrd's, which enrols the certificate and seals the
# keyrings, and the root file system's, which adopts it (shirudo-root.sh). init --check-only passes
# its pre-flight checks when init itself fails, so what decides is init's own word, never those.
journalctl -b -u shirudo-initrd.service --no-pager -o cat | grep -q '^init: complete' || {
	journalctl -b -u shirudo-initrd.service --no-pager -o short-monotonic
	echo "shirudo-initrd.service did not complete init"
	exit 1
}
# The initrd's systemd handed its state to the root's: it does so only for an init= that is the
# root's systemd itself, and /sbin/init is the image's first program, which execs it (docs/image.md,
# "PID 1's first program"). A root's systemd started cold has no initrd timestamp.
t=$(systemctl show -P InitRDTimestampMonotonic)
[ "${t:-0}" -gt 0 ] || {
	echo "the root's systemd was not handed the initrd's state: it started cold, as after an init= that is not systemd"
	exit 1
}
sh /shirudo-root.sh
journalctl -b -u shirudo-initrd.service -u shirudo.service -u shirudo-handover.service --no-pager -o short-monotonic

# The first NIC's coldplug starts the reconcile before the handover has adopted the initrd's
# eventlog record, often before the handover's job is queued, and the reconcile refuses while that
# record is pending: the unit failed in 20-50% of boots (#1005). The image's unit skips while it is
# pending, and the handover of a shirudo from spin-stack/shirudo 35919585 on starts it after. An
# image whose unit does not skip, a release before that fix, which compat boots, still fails so
# (#1123).
if grep -qx 'ConditionPathExists=!/run/shirudo/eventlog.pending' /etc/systemd/system/shirudo-xdp-reconcile.service 2>/dev/null &&
	journalctl -b -u shirudo-xdp-reconcile.service --no-pager -o cat | grep -q 'Failed with result'; then
	journalctl -b -u shirudo-xdp-reconcile.service -u shirudo-handover.service --no-pager -o short-monotonic
	echo "shirudo-xdp-reconcile.service failed in this boot"
	exit 1
fi

# PCR 11 holds systemd's boot phases, enter-initrd and leave-initrd at least, measured before
# shirudo's init in the initrd reads it: the machine asks a guest with a TPM for a measured OS on
# its command line, as it boots no UKI (#773). An image whose systemd measures only under a UKI
# (before 262) leaves PCR 11 empty and shirudo warns, which compat's shirudo job still boots: it
# runs on the newest release's image.
if grep -qx 'ConditionSecurity=measured-os' /usr/lib/systemd/system/systemd-pcrphase-initrd.service; then
	pcr11=$(cat /sys/class/tpm/tpm0/pcr-sha256/11)
	echo "PCR 11: $pcr11"
	case $pcr11 in *[!0]*) ;; *) echo "PCR 11 holds no measurement"; exit 1 ;; esac
	cat /run/log/systemd/tpm2-measure.log | tr '\036' '\n'
	for phase in enter-initrd leave-initrd; do
		grep -q "\"string\":\"$phase\"" /run/log/systemd/tpm2-measure.log ||
			{ echo "no $phase in PCR 11's log"; exit 1; }
	done
	if journalctl -b --no-pager -o cat | grep 'PCR 11 holds no phase measurement'; then
		echo "shirudo's init found PCR 11 empty"
		exit 1
	fi
fi

# The shirudo that runs is the one the release ships, from the dm-verity runtime image the
# initrd mounted: shirudo answers for its state only to that binary. SHIRUDO_SHA256 is the
# shipped file's (shirudo_test.go).
shirudo=/run/shirudo/runtime/usr/bin/shirudo
echo "$SHIRUDO_SHA256  $shirudo" | sha256sum -c -

# At integrity, the level a shirudo machine runs at, the pre-flight passes the lockdown level. A
# shirudo that names its checks only in --json says so there; an earlier one names them in its
# text, and one from before shirudo-dev/shirudo#420 has no such check.
preflight=$($shirudo init --check-only --json 2>/dev/null) || true
if lockdown=$(echo "$preflight" | jq -er '.checks[] | select(.name == "kernel_lockdown") | .result' 2>/dev/null); then
	echo "$preflight" | jq -c '.checks[]'
	test "$lockdown" = ok
else
	preflight=$($shirudo init --check-only 2>&1) || true
	echo "$preflight"
	case $preflight in
	*kernel_lockdown*) echo "$preflight" | grep -Eq '^[[:space:]]+OK[[:space:]]+kernel_lockdown$' ;;
	esac
fi

status=$($shirudo status --show-full) || { echo "$status"; exit 1; }
echo "$status"
echo "$status" | grep -Eq '^Status:[[:space:]]+ok$'
echo "$status" | grep -Eq '^[[:space:]]+KeyringSealed[[:space:]]+OK[[:space:]]'
echo "$status" | grep -Eq '^[[:space:]]+LsmAttached[[:space:]]+OK[[:space:]]'

# socket(2) in the kernel's own words: AF_ALG (38) is the path the upatch blocks, AF_UNIX one it
# leaves alone. This kernel has no AF_ALG (CONFIG_CRYPTO_USER_API is off), so it answers
# EAFNOSUPPORT; the LSM hook runs before the family is looked up, so the upatch answers EPERM.
sock() {
	perl -MSocket -e 'socket(my $s, $ARGV[0], SOCK_SEQPACKET, 0) or do { print "$!\n"; exit 0 }; print "created\n"' "$1"
}
before=$(sock 38)
echo "AF_ALG before the upatch: $before"
test "$before" = "Address family not supported by protocol"

# Signed by the import key, whose scope in the config image allows every name but the handoff's
# (shirudo-operator.sh): this load is what the scope allows, the seal's refusal in seal-check.sh
# what it does not.
$shirudo upatch load /af-alg-block.upatch
$shirudo upatch list
blocked=$(sock 38)
allowed=$(sock 1)
echo "AF_ALG with the upatch: $blocked"
echo "AF_UNIX with the upatch: $allowed"
test "$blocked" = "Operation not permitted"
test "$allowed" = created

# Docker on a shirudo machine (docs/shirudo.md). runc enforces a container's device rules with a
# cgroup device program it builds for each container, which shirudo admits unsigned in that form
# alone: containers start, --privileged and a docker build's RUN step too,
# while systemd's DevicePolicy= does not hold: systemd decides on all of its BPF settings from a
# cgroup_skb probe, which shirudo refuses.
loads() { n=$($shirudo status | awk '$1 == "LoadNotLoader" { print $2 }'); echo "${n:-0}"; }
echo "dockerd: $(docker info --format '{{.ServerVersion}}')"
d=$(mktemp -d) && cp /usr/local/bin/task "$d/" && tar -C "$d" -c . | docker import - shirudo-check >/dev/null
before=$(loads)
for run in "--network none" "" "--privileged --network none"; do
	# shellcheck disable=SC2086 # the flags are words
	ran=$(docker run --rm $run shirudo-check /task --version 2>&1) ||
		{ echo "docker run $run: $ran"; exit 1; }
	echo "docker run $run: $ran"
done
b=$(mktemp -d) && printf 'FROM shirudo-check\nRUN ["/task", "--version"]\n' >"$b/Dockerfile"
built=$(docker build --progress plain -t shirudo-check-built "$b" 2>&1) ||
	{ echo "$built"; exit 1; }
echo "$built" | tail -5
after=$(loads)
echo "LoadNotLoader: $before before the containers, $after after"
test "$after" = "$before" || { echo "shirudo refused a load the containers made"; exit 1; }
systemd-run --wait --pipe --quiet -p DevicePolicy=strict -p 'DeviceAllow=/dev/null rw' head -c1 /dev/zero >/dev/null ||
	{ echo "a unit's DevicePolicy=strict held, which docs/shirudo.md says it does not"; exit 1; }

# A signed tcx/egress upatch (tcx-dscp, class 2: virtual devices) drops what spin's egress seal
# marks, DSCP 21 (TOS 0x54), on the host end of a veth pair into a namespace, and lets the rest
# through; tc's own load of the same program, unsigned, is refused and counted as LoadNotLoader.
ip netns add tcx
ip link add tcxa type veth peer name tcxb netns tcx
ip addr add 198.18.21.1/30 dev tcxa && ip link set tcxa up
ip -n tcx addr add 198.18.21.2/30 dev tcxb && ip -n tcx link set tcxb up
ping -c1 -W2 -Q 0x54 198.18.21.2 >/dev/null || { echo "a marked ping failed before the upatch"; exit 1; }
$shirudo upatch load /tcx-dscp.upatch
$shirudo upatch list
ping -c1 -W2 198.18.21.2 >/dev/null || { echo "an unmarked ping failed with tcx-dscp"; exit 1; }
if ping -c1 -W2 -Q 0x54 198.18.21.2 >/dev/null; then
	echo "a ping with DSCP 21 passed tcx-dscp"
	exit 1
fi
echo "tcx-dscp: a plain ping passes, one with TOS 0x54 is dropped"
before=$(loads)
tc qdisc add dev tcxa clsact
if refused=$(tc filter add dev tcxa egress bpf da obj /tcx-dscp.o sec tc 2>&1); then
	echo "tc loaded an unsigned program: $refused"
	exit 1
fi
after=$(loads)
echo "tc filter ... bpf obj tcx-dscp.o: $(echo "$refused" | tail -1)"
echo "LoadNotLoader: $before before tc, $after after"
test "$after" -gt "$before" || { echo "shirudo counted no refused load"; exit 1; }
tc qdisc del dev tcxa clsact

sh /seal-check.sh

trap - EXIT
echo SHIRUDO_CHECK_OK
