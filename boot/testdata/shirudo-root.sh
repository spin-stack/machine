#!/bin/sh
# SPDX-License-Identifier: Apache-2.0
# shirudo's init in the root file system, run to its end by the one unit that should run it. A
# shirudo whose initrd init completed leaves /run/shirudo/initrd-complete, skips shirudo.service and
# checks the handover after the boot in shirudo-handover.service (spin-stack/shirudo 88f98882 on).
# Without the mark, shirudo.service runs it before sysinit.target. A root with the mark and no
# shirudo-handover.service would check no handover, and say nothing. init --check-only passes its
# pre-flight checks when init itself fails, so what decides is init's own word and its unit's
# result, never those. It prints the unit, and when its init started and ended in µs of the
# guest's monotonic clock.
set -eu
# Both units start with multi-user.target, which the image starts once the first login's units are
# up (docs/image.md, "The first login's target"), and which is ordered after every unit it pulls in
# with default dependencies: once it is active, the unit that runs init has finished.
i=0
until systemctl is-active -q multi-user.target; do
	i=$((i + 1))
	[ "$i" -le 600 ] || { echo "multi-user.target is not active 60 s on"; systemctl list-jobs --no-pager || :; exit 1; }
	sleep 0.1
done
if [ -e /run/shirudo/initrd-complete ]; then
	ran=shirudo-handover.service skipped=shirudo.service
else
	ran=shirudo.service skipped=shirudo-handover.service
fi
journalctl -b -u "$ran" --no-pager -o cat | grep -q '^init: complete' ||
	{ echo "$ran did not complete init"; systemctl status --no-pager "$ran" || :; exit 1; }
result=$(systemctl show -P Result "$ran")
[ "$result" = success ] || { echo "$ran: $result"; exit 1; }
[ "$(systemctl show -P ExecMainStartTimestampMonotonic "$skipped")" = 0 ] ||
	{ echo "$skipped ran init as well as $ran"; exit 1; }
echo "$ran $(systemctl show -P ExecMainStartTimestampMonotonic "$ran") $(systemctl show -P ExecMainExitTimestampMonotonic "$ran")"
