#!/bin/sh
# SPDX-License-Identifier: Apache-2.0
# What an operator makes for a shirudo machine (internal/shirudo), as shirudo's boot integration
# guide makes it, with nothing but the release: run as root in a guest of it, with the release's
# guest/shirudo and its operator half on the disk whose serial is op. This run's key, the signed
# config image, the dm-verity runtime image around the release's own guest/shirudo, two upatches
# signed with the key (shirudo's CVE-2026-31431 mitigation, which refuses every AF_ALG socket,
# from `shirudo build`, and its kernel-obs package from `shirudo bpm build`), and the systemd
# initrd, checked. What it makes is left in /work on that disk.
set -eu
# shirudo writes what it refuses to syslog alone while its standard error is this unit's journal
# stream, and journald forwards none of it to the console: a failure prints shirudo's log first.
trap 'journalctl --sync || :; journalctl -b -t shirudo -o cat --no-pager || :; echo SHIRUDO_OPERATOR_FAILED' EXIT
op=/run/op
mkdir -p "$op"
mount /dev/disk/by-id/virtio-op "$op"
release=$op/spin-stack
work=$op/work
# dracut's staging tree and every other scratch file go on the disk: the base image's root has
# about 100 MiB free, which the packages take half of.
export TMPDIR=$op/tmp
mkdir -p "$TMPDIR" "$work/keys" "$work/images" "$work/packages" "$work/config-root/etc/shirudo"
df -h / "$op"

"$release/shirudo-operator/install"
command -v shirudo shirudo-build shirudo-gen-image shirudo-gen-runtime shirudo-gen-initrd llvm-strip

keys=$work/keys
chmod 0700 "$keys"
shirudo genkey --keys-dir="$keys"
cert=$keys/cert.der
# spin's egress seal is signed by a key of its own, not by this key (spin-stack/spin#1876). This key
# vouches for it in the config image, which is what puts it in the .bpf keyring at init. A
# stranger's key, which nothing vouches for, signs the same seal for the check that it is refused.
seal_keys=$work/seal-keys
stranger_keys=$TMPDIR/stranger-keys
mkdir -m 0700 "$seal_keys" "$stranger_keys"
shirudo genkey --keys-dir="$seal_keys"
shirudo genkey --keys-dir="$stranger_keys"
mkdir -p "$work/config-root/keys/trusted"
cp "$seal_keys/cert.der" "$work/config-root/keys/trusted/spin-seal.der"
shirudo keys vouch "$seal_keys/cert.der" -o "$work/config-root/keys/trusted/spin-seal.vouch" --keys-dir="$keys"

echo 'eventlog.max_bytes = 0' >"$work/config-root/etc/shirudo/shirudo.conf"
cat >"$work/runtime.conf" <<'EOF'
config.image = /var/lib/shirudo/images/initial
config.verification_key = /run/shirudo/runtime/etc/shirudo/config-cert.der
config.pcr = 14
tpm.tcti = device:/dev/tpmrm0
EOF
cd "$work/images"
shirudo-gen-image --source "$work/config-root" --output initial --keys-dir "$keys" --kind config
shirudo image verify initial --cert "$cert"
shirudo-gen-runtime --binary "$release/guest/shirudo" --bootstrap-conf "$work/runtime.conf" \
	--cert "$cert" --config-cert "$cert" --output runtime --keys-dir "$keys" \
	--unit-output "$work/runtime-service.conf"
printf 'runtime.image = /var/lib/shirudo/images/runtime\nruntime.root_hash = %s\n' \
	"$(cat runtime.roothash)" >"$work/uki-bootstrap.conf"

# This guest runs at confidentiality, which withholds bpf_probe_read_kernel() from shirudo's
# programs (#734): the pre-flight names the lockdown level, and fails, before an init would.
# init reads the runtime image's settings from /etc/shirudo/shirudo.conf before its checks.
echo "lockdown: $(cat /sys/kernel/security/lockdown)"
install -D -m 0644 "$work/uki-bootstrap.conf" /etc/shirudo/shirudo.conf
preflight=$(shirudo init --check-only 2>&1) || true
rm /etc/shirudo/shirudo.conf
echo "$preflight"
# A shirudo from before shirudo-dev/shirudo#420 has no such check, and a later ladder makes an
# earlier release's machine with this script.
case $preflight in
*kernel_lockdown*) echo "$preflight" | grep -Eq '^[[:space:]]+FAIL[[:space:]]+kernel_lockdown: lockdown is at confidentiality' ;;
esac

share=/usr/local/share/shirudo
shirudo build "$share/upatches/kernel-cve/sources/cve-2026-31431-crypto-algif-aead-copy-fail/mitigation/cve-2026-31431-af-alg-block.bpf.c" \
	-o "$work/af-alg-block.upatch" --name af-alg-block --keys-dir "$keys"
# A tc program on the egress of every virtual device (class 2, a veth's host end among them) that
# drops IPv4 with DSCP 21, the mark spin's egress seal sets: signed, as tcx-dscp.upatch, and the
# same program unsigned for tc to load itself, as tcx-dscp.o, which shirudo refuses.
cat >"$TMPDIR/tcx-dscp.bpf.c" <<'EOF'
#include "vmlinux.h"
#include <bpf/bpf_endian.h>
#include <bpf/bpf_helpers.h>

SEC("tcx/egress/2")
int tcx_drop_dscp(struct __sk_buff *skb)
{
	void *data_end = (void *)(long)skb->data_end;
	void *data = (void *)(long)skb->data;
	struct ethhdr *eth = data;
	struct iphdr *ip = data + sizeof(*eth);

	if ((void *)(ip + 1) > data_end || eth->h_proto != bpf_htons(0x0800))
		return TCX_NEXT;
	return ip->tos >> 2 == 21 ? TCX_DROP : TCX_NEXT;
}

char _license[] SEC("license") = "Dual BSD/GPL";
EOF
# A shirudo from before spin-stack/shirudo#7 refuses the section, and that refusal alone leaves the
# machine without either file (Install): a later ladder makes an earlier release's machine with this
# script. Its standard error is a file here, so shirudo writes the refusal there too.
if shirudo build "$TMPDIR/tcx-dscp.bpf.c" -o "$work/tcx-dscp.upatch" --name tcx-dscp --keys-dir "$keys" \
	2>"$TMPDIR/tcx-dscp.err"; then
	sed 's|SEC("tcx/egress/2")|SEC("tc")|' "$TMPDIR/tcx-dscp.bpf.c" >"$TMPDIR/tcx-dscp-tc.bpf.c"
	/usr/local/libexec/shirudo/llvm/bin/clang -target bpf -mcpu=v4 -O2 -g -fno-jump-tables -Wno-missing-declarations \
		-I"$share" -I"$share/bpf/include" -c "$TMPDIR/tcx-dscp-tc.bpf.c" -o "$work/tcx-dscp.o"
	# spin's egress seal (spin-stack/spin#1901), tcx sections too, signed by its own key.
	shirudo build "$release/seal.bpf.c" -o "$work/seal.upatch" --name spin-seal --keys-dir "$seal_keys"
	shirudo build "$release/seal.bpf.c" -o "$work/seal-stranger.upatch" --name spin-seal --keys-dir "$stranger_keys"
elif grep -q "^unsupported section 'tcx/egress/2'" "$TMPDIR/tcx-dscp.err"; then
	echo "shirudo refuses tcx sections: no tcx-dscp and no seal"
else
	cat "$TMPDIR/tcx-dscp.err"
	exit 1
fi
cp -R "$share/upatches/kernel-obs" "$work/kernel-obs"
cd "$work/packages"
shirudo bpm build "$work/kernel-obs" --version 1.0.0 --keys-dir "$keys"
ls -l "$work/packages"

# A shirudo that ships shirudo-handover.service skips shirudo.service once the initrd's init has
# completed, and checks the handover in it after the boot (internal/shirudo).
units="shirudo.service shirudo-initrd.service"
if [ -e "$share/systemd/shirudo-handover.service.in" ]; then
	units="$units shirudo-handover.service"
fi
for unit in $units; do
	sed 's|@bindir@|/usr/bin|g' "$share/systemd/$unit.in" >"$work/$unit"
done
# The initrd's coldplug replays the block devices alone. sysroot.mount waits for the root's device
# unit, which only udev announces, and nothing else in the initrd waits for a device; the root's own
# coldplug replays its subsystems after the switch (docs/shirudo.md, "The initrd").
include=$work/initrd-include
dropin=$include/usr/lib/systemd/system/systemd-udev-trigger.service.d
mkdir -p "$dropin"
cat >"$dropin/10-coldplug.conf" <<'EOF'
[Service]
ExecStart=
ExecStart=-udevadm trigger --type=devices --action=add --subsystem-match=block
EOF
# The initrd is shirudo's dracut module and the modules it depends on, nothing else: systemd, its
# initrd units, udev, journald and the phase measurement. --no-hostonly alone takes every module
# whose check passes in this guest, dracut's shell hooks, fsck and the virtiofs, NVDIMM and resume
# ones among them, and udevd waited ~70 ms for dracut-cmdline's (docs/shirudo.md, "The initrd").
shirudo-gen-initrd --kver "$(uname -r)" --no-kernel \
	--binary "$release/guest/shirudo" --binary-path /usr/bin/shirudo \
	--cert "$cert" --bootstrap-conf "$work/uki-bootstrap.conf" \
	--unit "$work/shirudo-initrd.service" --output "$work/initrd.img" \
	-- --no-hostonly --no-hostonly-cmdline --zstd --modules shirudo --include "$include" /
shirudo-gen-initrd --check "$work/initrd.img"

cd /
rm -rf "$TMPDIR"
umount "$op"
trap - EXIT
echo SHIRUDO_OPERATOR_OK
