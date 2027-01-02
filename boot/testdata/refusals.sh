# SPDX-License-Identifier: Apache-2.0
# shellcheck shell=sh disable=SC2154 # $shirudo is the script's that reads this
# What a upatch keeps of what it refused (seal/bpf/refusals.h), for shirudo-check.sh and seal-check.sh.

# refusals UPATCH MAP: a line for each caller MAP holds, sorted: REASON UID COUNT FIRST_NS LAST_NS.
refusals() {
	$shirudo upatch get "$1" --json --show-full | jq -r --arg m "$2" '
		.upatch.maps[] | select(.name == $m) | .entries[] |
		[(.key | capture("^[{] [a-z]+=(?<reason>[A-Z_]+), uid=(?<uid>[0-9]+) [}]$") | .reason, .uid),
		 (.value | capture("^[{] count=(?<n>[0-9]+), first_ns=(?<first>[0-9]+), last_ns=(?<last>[0-9]+) [}]$") | .n, .first, .last)] |
		join(" ")' | LC_ALL=C sort
}

# callers UPATCH MAP WANT: MAP holds these callers and no other, as "REASON UID COUNT, ...", sorted.
callers() {
	got=$(refusals "$1" "$2" | awk '{ printf "%s%s %s %s", sep, $1, $2, $3; sep = ", " }')
	echo "$1's $2: $got"
	test "$got" = "$3" || { echo "wanted $3"; exit 1; }
}

# boottime: bpf_ktime_get_boot_ns's clock, cut to the 10 ms /proc/uptime has.
boottime() { awk '{ printf "%.0f\n", $1 * 1000000000 }' /proc/uptime; }
