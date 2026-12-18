#!/bin/sh
# SPDX-License-Identifier: Apache-2.0
#
# Run at each boot of the machine shirudo_upgrade_test.go upgrades. The first boot, on the release
# before, loads the seal and the tcx upatch, which shirudo archives, syncs its upatch tree, whose one
# operation adds af-alg-block, and powers off. The second, on this tree's shirudo, finds the three
# loaded again by its init, syncs the tree that this tree's shirudo appended af-alg-block's delete to,
# and finds it gone and the machine ok.
set -eu

failed() {
	journalctl -b -t shirudo -u shirudo-initrd.service -u shirudo.service -u shirudo-handover.service -o cat --no-pager | tail -60
	echo SHIRUDO_UPGRADE_FAILED
}
trap failed EXIT

shirudo=/run/shirudo/runtime/usr/bin/shirudo
sh /shirudo-root.sh
$shirudo version
mkdir /run/upatch-tree
tar -xf /upatch-tree.tar -C /run/upatch-tree
perl /upatch-registry.pl /run/upatch-tree 5000 &
curl -fsS --retry 20 --retry-connrefused --retry-delay 1 http://127.0.0.1:5000/v2/

# loaded NAME says whether the upatch NAME is.
loaded() {
	case $($shirudo upatch list --json) in
	*"\"name\":\"$1\""*) ;;
	*) return 1 ;;
	esac
}
if [ ! -e /shirudo-upgrade-loaded ]; then
	$shirudo upatch load /seal.upatch
	$shirudo upatch load /tcx-dscp.upatch
	BPM_OCI_SCHEME=http $shirudo bpm tree sync
	loaded af-alg-block || { echo "the tree's af-alg-block was not loaded"; exit 1; }
	touch /shirudo-upgrade-loaded
	sync
	trap - EXIT
	echo SHIRUDO_UPGRADE_LOADED
	systemctl poweroff
	exit 0
fi
$shirudo upatch list --json
for u in spin-seal tcx-dscp af-alg-block; do
	loaded "$u" || { echo "$u did not come back"; exit 1; }
done
BPM_OCI_SCHEME=http $shirudo bpm tree sync
! loaded af-alg-block || { echo "the tree deleted af-alg-block and it is still loaded"; exit 1; }
# status exits with its verdict; the line below is what is checked, and it is printed either way.
status=$($shirudo status --show-full) || :
echo "$status"
echo "$status" | grep -Eq '^Status:[[:space:]]+ok$'
trap - EXIT
echo SHIRUDO_UPGRADE_OK
