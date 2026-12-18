#!/bin/sh
# SPDX-License-Identifier: Apache-2.0
#
# Run at each boot of the machine shirudo_upgrade_test.go upgrades. The first boot, on the release
# before, loads the seal and the tcx upatch, which shirudo archives, and powers off. The second, on
# this tree's shirudo, finds both loaded again by its init and the machine ok.
set -eu

failed() {
	journalctl -b -t shirudo -u shirudo-initrd.service -u shirudo.service -u shirudo-handover.service -o cat --no-pager | tail -60
	echo SHIRUDO_UPGRADE_FAILED
}
trap failed EXIT

shirudo=/run/shirudo/runtime/usr/bin/shirudo
sh /shirudo-root.sh
$shirudo version
if [ ! -e /shirudo-upgrade-loaded ]; then
	$shirudo upatch load /seal.upatch
	$shirudo upatch load /tcx-dscp.upatch
	touch /shirudo-upgrade-loaded
	sync
	trap - EXIT
	echo SHIRUDO_UPGRADE_LOADED
	systemctl poweroff
	exit 0
fi
loaded=$($shirudo upatch list --json)
echo "$loaded"
for u in spin-seal tcx-dscp; do
	case $loaded in
	*"\"name\":\"$u\""*) ;;
	*) echo "$u did not come back"; exit 1 ;;
	esac
done
# status exits with its verdict; the line below is what is checked, and it is printed either way.
status=$($shirudo status --show-full) || :
echo "$status"
echo "$status" | grep -Eq '^Status:[[:space:]]+ok$'
trap - EXIT
echo SHIRUDO_UPGRADE_OK
