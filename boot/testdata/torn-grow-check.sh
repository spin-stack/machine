#!/bin/sh
# SPDX-License-Identifier: Apache-2.0
set -eu
trap 'echo TORN_GROW_CHECK_FAILED' EXIT

disk=/dev/vdb
dir=/mnt/torn
mkdir -p "$dir"

# Nine tenths of what is free: a file this size takes blocks for its extents too.
holds_what_is_free() {
    df -k "$dir"
    free=$(df -k --output=avail "$dir" | tail -1)
    fallocate -l "$((free * 9 / 10))KiB" "$dir/fill" || { echo "the filesystem does not hold what it says is free"; exit 1; }
    rm "$dir/fill"
}

case "$TORN" in
middle | used) /torn-grow tear "$disk" "$dir" ;;
superblock) /torn-grow superblock "$disk" "$dir" ;;
*) echo "TORN is middle, used or superblock, not '$TORN'"; exit 1 ;;
esac

mount -t ext4 "$disk" "$dir"
# After a grow torn at its last commit nothing asks for another, and the space has to be there.
[ "$TORN" != used ] || holds_what_is_free
# The BUG kills the thread that grows and leaves the rest of the process.
timeout 30 /torn-grow grow "$disk" "$dir"
holds_what_is_free
[ "$free" -gt "$(($(blockdev --getsize64 "$disk") / 1024 * 9 / 10))" ] || { echo "the filesystem did not grow to its disk"; exit 1; }
umount "$dir"
e2fsck -fn "$disk"

trap - EXIT
echo TORN_GROW_CHECK_OK
