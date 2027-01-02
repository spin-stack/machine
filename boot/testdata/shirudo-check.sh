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
. /refusals.sh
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
	family=$1
	shift
	"$@" perl -MSocket -e 'socket(my $s, $ARGV[0], SOCK_SEQPACKET, 0) or do { print "$!\n"; exit 0 }; print "created\n"' "$family"
}
before=$(sock 38)
echo "AF_ALG before the upatch: $before"
absent="Address family not supported by protocol"
test "$before" = "$absent"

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

# answers ANSWER: what root's AF_ALG socket and uid 1000's each got.
caller="setpriv --reuid 1000 --regid 1000 --clear-groups"
answers() {
	# shellcheck disable=SC2086 # the command prefix is words
	got="$(sock 38), $(sock 38 $caller)"
	echo "AF_ALG to root, and to uid 1000: $got"
	test "$got" = "$1, $1"
}
# Who was refused what, and when: a row for each caller, its count, and the times of its own first and
# last attempt. uid 1000's one attempt is between root's two.
echo "af-alg-block keeps each caller it refused, with its own count and times."
between=$(boottime)
# shellcheck disable=SC2086 # the command prefix is words
sock 38 $caller
after=$(boottime)
sock 38
callers af-alg-block refusals "AF_ALG_SOCKET 0 2, AF_ALG_SOCKET 1000 1"
# The clock is read cut to 10 ms, so what came after a reading is not before it.
refusals af-alg-block refusals | awk -v between="$between" -v after="$after" '
	{ print; first[$2] = $4; last[$2] = $5 }
	END { exit !(first[0] < first[1000] && first[1000] >= between && first[1000] == last[1000] &&
		last[1000] < after + 10000000 && last[0] >= after && last[1000] < last[0]) }' ||
	{ echo "those are not the times of the attempts: uid 1000's began at $between and root's second at $after"; exit 1; }

# The same source built to observe, loaded over the one that refuses, so that the kernel asks it first:
# it answers nothing in its place. Alone, it lets the socket through to a kernel that has no AF_ALG.
echo "af-alg-block-observe counts and refuses nothing, and takes no refusal away."
$shirudo upatch info /af-alg-block-observe.upatch | grep 'Observes only:'
$shirudo upatch info --json /af-alg-block-observe.upatch | jq -e '.observes_only == true' >/dev/null
$shirudo upatch info --json /af-alg-block.upatch | jq -e '.observes_only == false' >/dev/null
$shirudo upatch load /af-alg-block-observe.upatch
answers "Operation not permitted"
callers af-alg-block refusals "AF_ALG_SOCKET 0 3, AF_ALG_SOCKET 1000 2"
callers af-alg-block-observe refusals "AF_ALG_SOCKET 0 1, AF_ALG_SOCKET 1000 1"
echo "af-alg-block, as upatch get prints it:"
$shirudo upatch get af-alg-block --json --show-full
$shirudo upatch unload /af-alg-block.unload.upatch
answers "$absent"
callers af-alg-block-observe refusals "AF_ALG_SOCKET 0 2, AF_ALG_SOCKET 1000 2"
echo "af-alg-block-observe, as upatch get prints it:"
$shirudo upatch get af-alg-block-observe --json --show-full
# Loaded again, it is the one asked first, and counts from nothing.
$shirudo upatch load /af-alg-block.upatch
answers "Operation not permitted"
callers af-alg-block refusals "AF_ALG_SOCKET 0 1, AF_ALG_SOCKET 1000 1"

# refusals holds 1024 callers. One that finds it full is refused, and counted in refusals_lost; one it
# holds is still counted in its own row.
lost() { $shirudo upatch get "$1" --json --show-full | jq -r '.upatch.maps[] | select(.name == "refusals_lost") | .entries[].value'; }
test "$(lost af-alg-block)" = 0
# 1100 callers by the real uid, which is the one counted: the effective one stays root's.
perl -e 'for my $uid (100000 .. 101099) {
	syscall(117, $uid, -1, -1) == 0 or die "setresuid: $!\n";
	socket(my $s, 38, 5, 0) and die "uid $uid got an AF_ALG socket\n";
	$!{EPERM} or die "uid $uid: $!\n";
}'
held=$(refusals af-alg-block refusals | wc -l)
echo "after 1100 callers more, af-alg-block holds $held and lost $(lost af-alg-block)"
test "$held $(lost af-alg-block)" = "1024 78"
test "$(sock 38)" = "Operation not permitted"
test "$(refusals af-alg-block refusals | grep '^AF_ALG_SOCKET 0 ' | cut -d' ' -f3) $(lost af-alg-block)" = "2 78"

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
