#!/bin/sh
# SPDX-License-Identifier: Apache-2.0
# What an operator makes for a shirudo machine (internal/shirudo), as shirudo's boot integration
# guide makes it, with nothing but the release: run as root in a guest of it, with the release's
# guest/shirudo, shirudo/ and its operator half on the disk whose serial is op. This run's key, the
# signed config image, the dm-verity runtime image around the release's own guest/shirudo, two
# upatches signed with the key (af-alg-block, which refuses every AF_ALG socket, and shirudo's
# kernel-obs package from `shirudo bpm build`), spin's seal (its egress seal and its
# guard) signed by a key of its own, and the systemd initrd, checked. What it makes is left in /work
# on that disk.
#
# A release with shirudo's signing subset (#886 on) has the keys, the images and the shipped
# objects' upatches made as an installation's control plane makes them (spin-stack/spin#2043): by a
# normal user with RLIMIT_MEMLOCK raised, as the control plane's unit runs (spin-stack/spin#2008,
# LimitMEMLOCK=infinity), with the subset's shirudo-build and gen tools and no clang or ldd it can
# reach. Called with one argument, the script is one of the signer's steps.
set -eu

# signs KEYS COMMAND...: COMMAND signs with the key genkey made in KEYS, given --keys-dir. A
# shirudo-build that takes --key-fd (spin-stack/shirudo#19) gets the key as the control plane passes
# it (spin-stack/spin#2047): on descriptor 3 from a pipe, and a key directory with cert.der alone.
signs() {
	from=$1
	shift
	if [ -z "$key_fd" ]; then
		"$@" --keys-dir "$from"
		return
	fi
	certs=$TMPDIR/certs/${from##*/}
	mkdir -p -m 0700 "$certs"
	cp "$from/cert.der" "$certs/cert.der"
	cat "$from/signing_key.pem" | "$@" --keys-dir "$certs" --key-fd 3 3<&0 </dev/null
}

# sign makes the keys, the images, and the af-alg-block and seal upatches from $af_alg and $seal in
# $work. spin's seal is signed by a key of its own, not by the operator's
# (spin-stack/spin#1876). The operator's key vouches for it in the config image, which is what puts
# it in the .bpf keyring at init. A stranger's key, which nothing vouches for, signs the same seal
# for the check that it is refused. The import key of spin-stack/spin#2049 is vouched for too, with
# the scope spin gives it beside its certificate (spin-stack/spin#2012, spin-stack/shirudo#17): any
# upatch but those the handoff loads. It signs af-alg-block, which its scope allows, and the seal,
# which it does not.
sign() {
	keys=$work/keys
	cert=$keys/cert.der
	import=$TMPDIR/import-keys
	trusted=$work/config-root/keys/trusted
	# A shirudo-build from before spin-stack/shirudo#19 takes no key on a descriptor, and a later
	# ladder makes an earlier release's machine with this script.
	key_fd=
	if shirudo-build --help 2>&1 | grep -q -- '--key-fd'; then
		key_fd=3
		echo "signing with each key on descriptor 3, from a pipe"
	fi
	mkdir -m 0700 "$keys" "$work/seal-keys" "$TMPDIR/stranger-keys" "$import"
	# An upgrade is signed with the keys the machine already trusts (shirudo.go, Next).
	if [ -d "$release/given-keys" ]; then
		cat "$release/given-keys/cert.der" >"$cert"
		cat "$release/given-keys/signing_key.pem" >"$keys/signing_key.pem"
		cat "$release/given-seal-keys/cert.der" >"$work/seal-keys/cert.der"
		cat "$release/given-seal-keys/signing_key.pem" >"$work/seal-keys/signing_key.pem"
		chmod 0600 "$keys/signing_key.pem" "$work/seal-keys/signing_key.pem"
	else
		shirudo genkey --keys-dir="$keys"
		shirudo genkey --keys-dir="$work/seal-keys"
	fi
	shirudo genkey --keys-dir="$TMPDIR/stranger-keys"
	shirudo genkey --keys-dir="$import"
	mkdir -p "$work/config-root/etc/shirudo" "$trusted" "$work/images"
	cp "$work/seal-keys/cert.der" "$trusted/spin-seal.der"
	signs "$keys" shirudo-build keys vouch "$work/seal-keys/cert.der" -o "$trusted/spin-seal.vouch"
	cp "$import/cert.der" "$trusted/import.der"
	signs "$keys" shirudo-build keys vouch "$import/cert.der" -o "$trusted/import.vouch"
	printf 'upatch *\nupatch !spin-seal\n' >"$trusted/import.scope"

	echo 'eventlog.max_bytes = 0' >"$work/config-root/etc/shirudo/shirudo.conf"
	if [ -e "$release/upatch-tree" ]; then
		mkdir "$work/config-root/etc/shirudo/bpm"
		printf 'endpoint = %s\nreference = stable\n' "$tree" >"$work/config-root/etc/shirudo/bpm/upatch-tree.conf"
	fi
	cat >"$work/runtime.conf" <<'EOF'
config.image = /var/lib/shirudo/images/initial
config.verification_key = /run/shirudo/runtime/etc/shirudo/config-cert.der
config.pcr = 14
tpm.tcti = device:/dev/tpmrm0
EOF
	cd "$work/images"
	signs "$keys" shirudo-gen-image --source "$work/config-root" --output initial --kind config
	shirudo-build image verify initial --cert "$cert"
	# The runtime image's entry is guest/shirudo-runtime, booted by guest/shirudo as its bootstrap
	# binary. Its image is sized as spin's control plane sizes it (spin-stack/spin#2725): the entry
	# in whole MiB and 2 MiB more. shirudo's init reads the whole image at every boot, and the
	# generator's default of 128 MiB cost the first login 205 ms (#951). A release from before
	# shirudo's authenticated runtime entry ships no guest/shirudo-runtime, and its
	# shirudo-gen-runtime takes guest/shirudo alone, in its default image of 15 MiB.
	if [ -e "$release/guest/shirudo-runtime" ]; then
		entry=$(stat -c %s "$release/guest/shirudo-runtime")
		set -- --binary "$release/guest/shirudo-runtime" --bootstrap-binary "$release/guest/shirudo" \
			--size $(((entry + 1048575) / 1048576 + 2))
	else
		set -- --binary "$release/guest/shirudo"
	fi
	signs "$keys" shirudo-gen-runtime "$@" --bootstrap-conf "$work/runtime.conf" \
		--cert "$cert" --config-cert "$cert" --output runtime --unit-output "$work/runtime-service.conf"
	printf 'runtime.image = /var/lib/shirudo/images/runtime\nruntime.root_hash = %s\n' \
		"$(cat runtime.roothash)" >"$work/uki-bootstrap.conf"

	signs "$import" shirudo-build "$af_alg" -o "$work/af-alg-block.upatch" --name af-alg-block
	# A release from before af-alg-block-observe has nothing to sign here. The directive unloads the
	# one that refuses, so that the check sees the other alone.
	if [ -e "$af_alg_observe" ]; then
		signs "$import" shirudo-build "$af_alg_observe" -o "$work/af-alg-block-observe.upatch" --name af-alg-block-observe
		signs "$import" shirudo-build --unload af-alg-block -o "$work/af-alg-block.unload.upatch" \
			--payload-sha256 "$(shirudo upatch info --json "$work/af-alg-block.upatch" | jq -r .payload_sha256)"
	fi
	# A shirudo from before spin-stack/shirudo#7 refuses the seal's tcx sections, and that refusal
	# alone leaves the machine without it (Install): a later ladder makes an earlier release's
	# machine with this script. Its standard error is a file here, so shirudo writes the refusal
	# there too.
	if signs "$work/seal-keys" shirudo-build "$seal" -o "$work/seal.upatch" --name spin-seal \
		2>"$TMPDIR/seal.err"; then
		signs "$TMPDIR/stranger-keys" shirudo-build "$seal" -o "$work/seal-stranger.upatch" --name spin-seal
		signs "$import" shirudo-build "$seal" -o "$work/seal-import.upatch" --name spin-seal
	elif grep -q "^unsupported section 'tcx/" "$TMPDIR/seal.err"; then
		echo "shirudo refuses tcx sections: no seal"
	else
		cat "$TMPDIR/seal.err"
		exit 1
	fi
}

# The upatch tree of an upgrade's machine, at the address upatch-registry.pl answers on in this guest
# and in the machine: an operation names the registry it was appended in.
tree=oci://127.0.0.1:5000/upatches

# tree publishes $work/upatch-tree.tar, that registry's files. The first release signs af-alg-block
# into a package and appends its add, and the release a machine is upgraded to (shirudo.go, Next)
# takes the same files and appends its delete: the tree one shirudo wrote, the next has to continue.
tree() {
	served=$TMPDIR/upatch-tree
	package=$work/upatch-tree-package
	mkdir -p "$served" "$package"
	op=add
	if [ -d "$release/upatch-tree/package" ]; then
		op=delete
		cp "$release/upatch-tree/package"/*.bee "$package/"
		tar -xf "$release/upatch-tree/upatch-tree.tar" -C "$served"
	else
		cp "$release/shirudo/objects/af-alg-block.o" "$package/"
		printf '[package]\nname = "af-alg-block"\n\n[[upatches]]\nsource = "af-alg-block.o"\n\n[upatches.tree]\nid = "af-alg-block"\n' \
			>"$package/Beefile"
		(cd "$package" && shirudo-build bpm build "$package" --version 1.0.0 --keys-dir "$work/keys")
	fi
	perl "$release/upatch-tree/upatch-registry.pl" "$served" 5000 &
	registry=$!
	curl -fsS --retry 20 --retry-connrefused --retry-delay 1 http://127.0.0.1:5000/v2/
	BPM_OCI_SCHEME=http shirudo-build bpm tree append "$package"/*.bee "$tree" --op "$op" \
		--reference stable --tree-id upgrade --keys-dir "$work/keys" --cert "$work/keys/cert.der"
	kill "$registry"
	tar -cf "$work/upatch-tree.tar" -C "$served" .
}

# fixtures are the upatches only this check needs, compiled with the operator half's clang and
# signed with the operator's key: a tc program on the egress of every virtual device (class 2, a
# veth's host end among them) that drops IPv4 with DSCP 21, the mark spin's egress seal sets,
# signed as tcx-dscp.upatch and unsigned for tc to load itself as tcx-dscp.o, which shirudo
# refuses; answers-first, which refuses an AF_VSOCK socket to uid 61000 and up in another word than
# the guard's, for the guard's count where a upatch loaded after it answers; and shirudo's kernel-obs
# package.
fixtures() {
	share=/usr/local/share/shirudo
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
	# As the seal's (sign), a refusal of the section leaves the machine without either file.
	if shirudo-build "$TMPDIR/tcx-dscp.bpf.c" -o "$work/tcx-dscp.upatch" --name tcx-dscp --keys-dir "$work/keys" \
		2>"$TMPDIR/tcx-dscp.err"; then
		sed 's|SEC("tcx/egress/2")|SEC("tc")|' "$TMPDIR/tcx-dscp.bpf.c" >"$TMPDIR/tcx-dscp-tc.bpf.c"
		/usr/local/libexec/shirudo/llvm/bin/clang -target bpf -mcpu=v4 -O2 -g -fno-jump-tables -Wno-missing-declarations \
			-I"$share" -I"$share/bpf/include" -c "$TMPDIR/tcx-dscp-tc.bpf.c" -o "$work/tcx-dscp.o"
	elif grep -q "^unsupported section 'tcx/egress/2'" "$TMPDIR/tcx-dscp.err"; then
		echo "shirudo refuses tcx sections: no tcx-dscp"
	else
		cat "$TMPDIR/tcx-dscp.err"
		exit 1
	fi
	cat >"$TMPDIR/answers-first.bpf.c" <<'EOF'
#include "vmlinux.h"
#include <bpf/bpf_helpers.h>
#include <bpf/bpf_tracing.h>

SEC("lsm/socket_create")
int BPF_PROG(answers_first, int family, int type, int protocol, int kern)
{
	return family == 40 && (__u32)bpf_get_current_uid_gid() >= 61000 ? -13 : 0;
}

char _license[] SEC("license") = "Dual BSD/GPL";
EOF
	shirudo-build "$TMPDIR/answers-first.bpf.c" -o "$work/answers-first.upatch" --name answers-first --keys-dir "$work/keys"
	cp -R "$share/upatches/kernel-obs" "$work/kernel-obs"
	mkdir -p "$work/packages"
	cd "$work/packages"
	shirudo-build bpm build "$work/kernel-obs" --version 1.0.0 --keys-dir "$work/keys"
	ls -l "$work/packages"
	if [ -e "$release/upatch-tree" ]; then
		tree
	fi
}

case ${1:-} in
control-plane)
	[ "$(id -u)" != 0 ] || { echo "the control plane's signing runs as root"; exit 1; }
	for tool in clang ldd; do
		! command -v "$tool" || { echo "the control plane's signing reaches $tool"; exit 1; }
	done
	[ ! -e /usr/local/libexec/shirudo/llvm/bin/clang ] || { echo "the control plane's signing reaches the operator's clang"; exit 1; }
	echo "signing as $(id -un) (uid $(id -u)), with $(command -v shirudo-build), no clang or ldd"
	grep '^Max locked memory' /proc/self/limits
	sign
	exit 0
	;;
fixtures)
	fixtures
	exit 0
	;;
esac

# shirudo writes what it refuses to syslog alone while its standard error is this unit's journal
# stream, and journald forwards none of it to the console: a failure prints shirudo's log first,
# and the journal's last lines, which hold what the signer's units said.
trap 'journalctl --sync || :; journalctl -b -t shirudo -o cat --no-pager || :; journalctl -b -n 40 -o short-monotonic --no-pager || :; echo SHIRUDO_OPERATOR_FAILED' EXIT
op=/run/op
mkdir -p "$op"
# The unit starts on a timer, which waits for no device, and udev may not have made the link yet.
udevadm wait --timeout=60 /dev/disk/by-id/virtio-op
mount /dev/disk/by-id/virtio-op "$op"
release=$op/spin-stack
work=$op/work
# dracut's staging tree and every other scratch file go on the disk: the base image's root has
# about 100 MiB free, which the packages take half of. /usr takes the packages' files on the disk
# too, LLVM's alone more than the root has.
export TMPDIR=$op/tmp
mkdir -p "$TMPDIR" "$work" "$op/usr-upper" "$op/usr-work"
# A getty that starts beside this script runs from the overlay when its exec comes after the mount,
# and holds the disk to the end. Nobody logs in here.
systemctl stop 'getty@*.service' 'serial-getty@*.service'
mount -t overlay overlay -o "lowerdir=/usr,upperdir=$op/usr-upper,workdir=$op/usr-work" /usr
overlaid=$(sh -c 'echo $$')
df -h / "$op"

"$release/shirudo-operator/install"
# dash's command -v looks for its first name alone.
for tool in shirudo shirudo-build shirudo-gen-image shirudo-gen-runtime shirudo-gen-initrd readelf llvm-strip; do
	command -v "$tool" || { echo "no $tool on PATH"; exit 1; }
done

if [ -x "$release/shirudo/libexec/shirudo-build" ]; then
	# genkey refuses a key directory below one another user owns or may write, which the disk's
	# root, made on the host, is.
	chown 0:0 "$op"
	chmod 0755 "$op"
	useradd --system --user-group --no-create-home signer
	install -d -o signer -g signer -m 0700 "$work/tmp"
	chown signer:signer "$work"
	# signer runs step $1 of this script as signer, with the rest as systemd-run's options.
	signer() {
		step=$1
		shift
		systemd-run --quiet --wait --pipe --collect --uid=signer --gid=signer \
			-p LimitMEMLOCK=infinity -p WorkingDirectory="$work" \
			-E TMPDIR="$work/tmp" -E work="$work" -E release="$release" "$@" /bin/sh /shirudo-operator.sh "$step"
	}
	sbin=$release/shirudo/libexec
	signer control-plane -p InaccessiblePaths="/usr/local $release/shirudo-operator -/usr/bin/ldd" \
		-E PATH="$sbin:$sbin/gen-image:$release/guest:/usr/sbin:/usr/bin:/sbin:/bin" \
		-E seal="$release/shirudo/objects/spin-seal.o" -E af_alg="$release/shirudo/objects/af-alg-block.o" \
		-E af_alg_observe="$release/shirudo/objects/af-alg-block-observe.o"
	signer fixtures -E PATH="/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin"
	# systemd-run --wait started the system bus, which the image starts on demand. dbus-broker's
	# mount namespace, a read-only /usr over its copy of the overlay, keeps the overlay from
	# unmounting until the bus stops.
	systemctl stop dbus.socket dbus-broker.service
else
	seal=$release/seal.bpf.c
	af_alg=$release/af-alg-block.bpf.c
	af_alg_observe=
	sign
	fixtures
fi
ls -ln "$work" "$work/images"

# This guest runs at confidentiality, which withholds bpf_probe_read_kernel() from shirudo's
# programs (#734): the pre-flight names the lockdown level, and fails, before an init would.
# init reads the runtime image's settings from /etc/shirudo/shirudo.conf before its checks.
echo "lockdown: $(cat /sys/kernel/security/lockdown)"
# A shirudo that names its checks only in --json says so there, under "result". An earlier one,
# whose --json says "ok" instead (v20261214.03's pin), names them in its text, and one from before
# shirudo-dev/shirudo#420 has no such check: a later ladder makes an earlier release's machine
# with this script.
install -D -m 0644 "$work/uki-bootstrap.conf" /etc/shirudo/shirudo.conf
preflight=$(shirudo init --check-only --json 2>/dev/null) || true
if lockdown=$(echo "$preflight" | jq -er '.checks[] | select(.name == "kernel_lockdown" and .result) | "\(.result): \(.detail)"' 2>/dev/null); then
	echo "$preflight" | jq -c '.checks[]'
	case $lockdown in "fail: lockdown is at confidentiality"*) ;; *) echo "kernel_lockdown: $lockdown"; exit 1 ;; esac
else
	preflight=$(shirudo init --check-only 2>&1) || true
	echo "$preflight"
	case $preflight in
	*kernel_lockdown*) echo "$preflight" | grep -Eq '^[[:space:]]+FAIL[[:space:]]+kernel_lockdown: lockdown is at confidentiality' ;;
	esac
fi
rm /etc/shirudo/shirudo.conf

# A shirudo that ships shirudo-handover.service skips shirudo.service once the initrd's init has
# completed, and checks the handover in it after the boot (internal/shirudo).
share=/usr/local/share/shirudo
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
# What those modules install that nothing in the initrd runs goes again: journalctl, the udev helpers
# of the device classes the coldplug above never replays, and the libraries systemd loads only to
# compress or seal a journal unless a file in the initrd links one (binutils' readelf is among the
# operator's packages), ~6.5 MB the kernel unpacks on the one vCPU before PID 1 (docs/shirudo.md,
# "The initrd"). dracut omits modules, not files, so a module of
# this script's runs after every other; shirudo-gen-initrd takes modules from the base its
# dracutbasedir names, this one beside the system's.
base=$work/dracut
mkdir -p "$base/modules.d/99spin-trim"
for entry in /usr/lib/dracut/*; do
	[ "${entry##*/}" = modules.d ] || ln -s "$entry" "$base/"
done
for entry in /usr/lib/dracut/modules.d/*; do
	ln -s "$entry" "$base/modules.d/"
done
cat >"$base/modules.d/99spin-trim/module-setup.sh" <<'EOF'
#!/bin/bash
check() { return 255; }
depends() { return 0; }
install() {
	local f lib needed
	for f in usr/bin/journalctl usr/lib/udev/ata_id usr/lib/udev/scsi_id usr/lib/udev/cdrom_id \
		usr/lib/udev/fido_id usr/lib/udev/dmi_memory_id usr/lib/udev/mtd_probe usr/lib/udev/v4l_id; do
		rm -f "$initdir/$f"
	done
	needed=$(find "$initdir" -type f -print0 | xargs -0 readelf -d 2>/dev/null |
		sed -n 's/.*(NEEDED).*\[\(.*\)\].*/\1/p' | sort -u)
	[ -n "$needed" ] || return 1
	for lib in libgcrypt.so.20 libgpg-error.so.0 liblzma.so.5 liblz4.so.1 libzstd.so.1 \
		libxxhash.so.0; do
		grep -qxF "$lib" <<<"$needed" || rm -f "$initdir"/usr/lib/x86_64-linux-gnu/"$lib"*
	done
}
EOF
chmod 0755 "$base/modules.d/99spin-trim/module-setup.sh"
dracutbasedir=$base shirudo-gen-initrd --kver "$(uname -r)" --no-kernel \
	--binary "$release/guest/shirudo" --binary-path /usr/bin/shirudo \
	--cert "$work/keys/cert.der" --bootstrap-conf "$work/uki-bootstrap.conf" \
	--unit "$work/shirudo-initrd.service" --output "$work/initrd.img" \
	-- --no-hostonly --no-hostonly-cmdline --zstd --modules shirudo --add spin-trim \
	--include "$include" /
shirudo-gen-initrd --check "$work/initrd.img"

cd /
rm -rf "$TMPDIR" "$work/tmp"
# Every mount namespace made before the overlay has a copy of it (systemd-udevd's and
# systemd-logind's here), and a plain unmount of /usr is refused while one of them is: detached, the
# copies go once nothing uses them. The overlay holds the disk's file system through mounts of its
# own, which the disk's unmount does not count: the file system is gone from /proc/fs/ext4 only
# once nothing uses the overlay either, and the host reads the disk only then.
umount -l /usr
disk=$(basename "$(readlink -f /dev/disk/by-id/virtio-op)")
umount "$op" && [ ! -e "/proc/fs/ext4/$disk" ] || {
	echo "the operator's disk is still in use"
	for p in /proc/[0-9]*; do
		pid=${p#/proc/}
		for file in "$p"/exe "$p"/cwd "$p"/root "$p"/fd/*; do
			[ "$(stat -L -f -c %T "$file" 2>/dev/null)" = overlayfs ] || continue
			echo "holds the overlay: $pid $(cat "$p/comm" 2>/dev/null) by $(readlink "$file")"
			break
		done
		[ "$pid" -lt "$overlaid" ] || [ "$pid" = $$ ] || echo "started on the overlay: $pid $(cat "$p/comm" 2>/dev/null)"
		[ "$(readlink "$p/ns/mnt" 2>/dev/null)" != "$(readlink /proc/self/ns/mnt)" ] || continue
		grep -q ' - overlay ' "$p/mountinfo" 2>/dev/null || continue
		echo "the overlay in the mount namespace of: $pid $(cat "$p/comm" 2>/dev/null)"
		grep ' - overlay ' "$p/mountinfo"
	done
	exit 1
}
trap - EXIT
echo SHIRUDO_OPERATOR_OK
