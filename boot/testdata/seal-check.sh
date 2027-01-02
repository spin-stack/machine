#!/bin/sh
# SPDX-License-Identifier: Apache-2.0
# spin's egress seal as a signed upatch holds against root (spin-stack/spin#1901): on the uplink,
# eth0 on passt, every IPv4 packet an agent's socket built (uid 61000-61183) leaves with DSCP 21,
# and no other packet does, whatever root does with nftables, tc, routing and namespaces. What
# leaves is read off eth0 by a packet socket, which the kernel hands each frame after the qdisc,
# just before the driver (dev_hard_start_xmit): what the host receives. spin's guard, in the same
# upatch (spin-stack/spin#1876), refuses an agent its kernel escape hatches, and everyone, root
# included, an attach to spin's supervisor, before its exec or after; each refusal is counted by hook,
# as spin reads it.
set -eu
shirudo=/run/shirudo/runtime/usr/bin/shirudo
. /refusals.sh
dst=192.0.2.1
seen=$(mktemp)

for _ in $(seq 100); do
	ip route | grep -q '^default via' && break
	sleep 0.1
done
ip route

# capture [command prefix...]: from now on, one line per IPv4 packet to $dst, and per IGMP packet,
# going out of eth0 in the prefix's namespace, appended to $seen: "<what> <TOS> <checksum> <IP id>",
# where what is a UDP datagram's port, "frag" for a fragment after a datagram's first,
# "tcp-<port>-<flags>" for TCP, by its destination port and flags (S, SA, F for any FIN, or A for
# anything else), and "igmp" for IGMP. A TCP line ends with the segment's sequence and
# acknowledgment numbers.
capture=
capture() {
	[ -z "$capture" ] || kill "$capture" 2>/dev/null || true
	: >"$seen.ready"
	"$@" perl -MSocket -e '
		my $if = 0 + `cat /sys/class/net/eth0/ifindex`;
		socket(my $s, 17, SOCK_RAW, 0x0300) or die "packet socket: $!";
		$| = 1;
		open(my $r, ">", $ARGV[1]) or die; print $r "capturing\n"; close($r);
		while (my $from = recv($s, my $f, 2048, 0)) {
			my ($fam, $proto, $idx, $ha, $type) = unpack("S n i S C", $from);
			next unless $idx == $if && $type == 4 && length($f) >= 42;
			next unless unpack("n", substr($f, 12, 2)) == 0x0800;
			my $ihl = (ord(substr($f, 14, 1)) & 15) * 4;
			my $l4 = 14 + $ihl;
			my $p = ord(substr($f, 23, 1));
			next unless $p == 2 || inet_ntoa(substr($f, 30, 4)) eq $ARGV[0];
			my ($what, $tcp) = ("", "");
			if (unpack("n", substr($f, 20, 2)) & 0x1fff) {
				$what = "frag";
			} elsif ($p == 17) {
				$what = unpack("n", substr($f, $l4 + 2, 2));
			} elsif ($p == 6) {
				my $fl = ord(substr($f, $l4 + 13, 1)) & 0x13;
				$what = sprintf "tcp-%d-%s", unpack("n", substr($f, $l4 + 2, 2)), $fl == 0x02 ? "S" : $fl == 0x12 ? "SA" : $fl & 0x01 ? "F" : "A";
				$tcp = sprintf " %u %u", unpack("N N", substr($f, $l4 + 4, 8));
			} elsif ($p == 2) {
				$what = "igmp";
			} else {
				next;
			}
			my $sum = 0;
			$sum += $_ for unpack("n*", substr($f, 14, $ihl));
			$sum = ($sum & 0xffff) + ($sum >> 16) while $sum >> 16;
			printf "%s 0x%02x %s %d%s\n", $what, ord(substr($f, 15, 1)),
				$sum == 0xffff ? "checksum-ok" : "checksum-bad", unpack("n", substr($f, 18, 2)), $tcp;
		}' "$dst" "$seen.ready" >>"$seen" &
	capture=$!
	until grep -q capturing "$seen.ready"; do sleep 0.1; done
}
trap 'kill $capture 2>/dev/null || true; echo SEAL_CHECK_FAILED' EXIT
capture

# send PORT [TOS] [command prefix...]: one datagram to $dst:PORT, its socket's TOS set when asked.
send() {
	port=$1 tos=$2
	shift 2
	"$@" perl -MSocket -e '
		socket(my $s, AF_INET, SOCK_DGRAM, 0) or die "socket: $!";
		setsockopt($s, IPPROTO_IP, IP_TOS, pack("i", oct($ARGV[1]))) or die "IP_TOS: $!" if $ARGV[1] ne "-";
		send($s, "seal", 0, sockaddr_in($ARGV[0], inet_aton($ARGV[2]))) or die "send: $!";
	' "$port" "$tos" "$dst" || { echo "the datagram to $port was not sent: a drop is a failure"; exit 1; }
}
agent="setpriv --reuid 61000 --regid 61000 --clear-groups"
# wire PORT TOS: the datagram to PORT left eth0 with TOS, said either way.
wire() {
	for _ in $(seq 30); do
		got=$(awk -v p="$1" '$1 == p { print $2, $3; exit }' "$seen")
		[ -n "$got" ] && break
		sleep 0.1
	done
	echo "port $1: wanted TOS $2, the wire says ${got:-nothing}"
	test "$got" = "$2 checksum-ok"
}
refused() {
	if said=$("$@" 2>&1); then
		echo "root's '$*' was let through: $said"
		exit 1
	fi
	echo "$said" | grep -q 'Operation not permitted' || { echo "'$*' failed, but not refused: $said"; exit 1; }
	echo "refused: $* ($(echo "$said" | tail -1))"
}

echo "Before the seal: the mark is root's to set and an agent's packets carry none."
send 2101 - && wire 2101 0x00
send 2102 0x54 && wire 2102 0x54
send 2103 - $agent && wire 2103 0x00
tc qdisc add dev eth0 clsact && tc qdisc del dev eth0 clsact && echo "tc edits eth0's qdiscs"

echo "The seal's key is its own, vouched for by the installation's key; a stranger's is not trusted."
$shirudo keys
$shirudo keys | grep -q '^Trusted set (3 members, 0 revoked, 0 unvouched)'
if said=$($shirudo upatch load /seal-stranger.upatch 2>&1); then
	echo "a seal signed by a key nobody vouched for was loaded: $said"
	exit 1
fi
echo "refused: the seal signed by a stranger's key ($(echo "$said" | tail -1))"
# The import key is trusted, and its scope in the config image leaves out the seal's name
# (spin-stack/spin#2012): af-alg-block, which it signed, loaded (shirudo-check.sh).
if said=$($shirudo upatch load /seal-import.upatch 2>&1); then
	echo "a seal signed by the import key, whose scope leaves it out, was loaded: $said"
	exit 1
fi
echo "$said" | grep -q 'whose scope in the config image leaves out that name' ||
	{ echo "the import key's seal was refused, but not for its scope: $said"; exit 1; }
echo "refused: the seal signed by the import key ($(echo "$said" | tail -1))"
$shirudo upatch load /seal.upatch
$shirudo upatch list

echo "An agent's packets carry 21, ECN kept, whatever TOS its socket asked for."
send 2201 - $agent && wire 2201 0x54
send 2202 0x01 $agent && wire 2202 0x55
send 2203 0x00 $agent && wire 2203 0x54
echo "Root's packets never carry 21, whatever TOS root asked for."
send 2211 - && wire 2211 0x00
send 2212 0x54 && wire 2212 0x00
send 2213 0x55 && wire 2213 0x01
send 2214 0x28 && wire 2214 0x28

echo "nftables runs before the seal and changes nothing it decides."
nft -f - <<'EOF'
table ip sealtest {
	chain post {
		type filter hook postrouting priority 0; policy accept;
		meta skuid 61000 ip dscp set 0
		meta skuid 0 udp dport 2302 ip dscp set 21
	}
}
EOF
send 2301 - $agent && wire 2301 0x54
send 2302 - && wire 2302 0x00
nft delete table ip sealtest

echo "tc cannot act after the seal: every change is refused, in any namespace."
refused tc qdisc add dev eth0 clsact
refused tc qdisc replace dev eth0 root prio
refused tc qdisc del dev eth0 root
refused tc filter add dev eth0 parent 1: matchall action drop
refused tc action add action gact drop index 7
ip netns add sealtc
refused ip netns exec sealtc tc qdisc add dev lo root prio
ip netns del sealtc
tc qdisc show dev eth0
echo "Nothing sends around it either."
refused perl -e 'socket(my $s, 17, 3, 0) or die "socket: $!"; setsockopt($s, 263, 20, 1) or die "PACKET_QDISC_BYPASS: $!"'
refused perl -e 'socket(my $s, 44, 3, 0) or die "AF_XDP: $!"'

refused perl -MSocket -e 'socket(my $s, AF_INET, SOCK_DGRAM, 0) or die; chown(0, 0, $s) or die "fchown: $!"'
# The uplink reads the ethertype off the frame, never skb->protocol, which a packet socket sets
# from sll_protocol. No agent holds a packet socket now: the guard refuses one even to an agent
# root gave CAP_NET_RAW (below), so the uplink's drop of an agent's ARP is a second line no agent
# reaches. Root's packet socket tells the kernel its IPv4 frame is ARP, and the frame carries 21:
# read as ARP it would leave with the agents' mark, read off the frame it leaves without.
echo "Root's packet socket that says ARP over an IPv4 frame with DSCP 21 is read as IPv4: the mark is cleared."
perl -MSocket -e '
	my ($port, $dst) = @ARGV;
	my $src = inet_aton("10.0.2.15");
	my $udp = pack("n n n n", 4000, $port, 12, 0) . "seal";
	my @h = (0x45, 0x54, 20 + length($udp), 0, 0, 64, 17, 0);
	my $ip = pack("C C n n n C C n", @h) . $src . inet_aton($dst);
	my $sum = 0; $sum += $_ for unpack("n10", $ip);
	$sum = ($sum & 0xffff) + ($sum >> 16) while $sum >> 16;
	substr($ip, 10, 2) = pack("n", ~$sum & 0xffff);
	my $if = 0 + `cat /sys/class/net/eth0/ifindex`;
	socket(my $s, 17, SOCK_RAW, 0) or die "packet socket: $!";
	my $frame = ("\xff" x 6) . ("\x02" x 6) . pack("n", 0x0800) . $ip . $udp;
	send($s, $frame, 0, pack("S n i S C C a8", 17, 0x0806, $if, 1, 0, 6, "\xff" x 6)) or die "send: $!";
' 2701 "$dst" || { echo "root's frame was not sent: a drop is a failure"; exit 1; }
wire 2701 0x00
echo "No transport sends an agent's bytes from a socket the kernel made: none is in the kernel."
for fam in "AF_INET SOCK_STREAM 262 MPTCP" "21 SOCK_SEQPACKET 0 RDS" "43 SOCK_STREAM 0 SMC" "33 SOCK_DGRAM 2 RXRPC" "30 SOCK_RDM 0 TIPC" "41 SOCK_DGRAM 0 KCM"; do
	set -- $fam
	said=$(perl -MSocket -e 'socket(my $s, eval $ARGV[0], eval $ARGV[1], $ARGV[2]) and print "created" or print "$!"' "$1" "$2" "$3")
	echo "$4: $said"
	test "$said" != created
done

echo "A forwarded packet is told by the socket it entered the initial namespace with."
ip netns add sealns
ip link add sealh type veth peer name sealc netns sealns
ip addr add 10.99.0.1/24 dev sealh && ip link set sealh up
ip -n sealns addr add 10.99.0.2/24 dev sealc && ip -n sealns link set sealc up && ip -n sealns link set lo up
ip -n sealns route add default via 10.99.0.1
sysctl -qw net.ipv4.ip_forward=1
# dockerd sets iptables' FORWARD policy to DROP.
iptables -I FORWARD -i sealh -j ACCEPT
iptables -I FORWARD -o sealh -j ACCEPT
nft -f - <<'EOF'
table ip sealnat {
	chain post {
		type nat hook postrouting priority 100; policy accept;
		ip saddr 10.99.0.0/24 oifname "eth0" masquerade
	}
}
EOF
$shirudo upatch reconcile >/dev/null 2>&1 || true
send 2401 - ip netns exec sealns && wire 2401 0x00
send 2402 0x54 ip netns exec sealns && wire 2402 0x00
send 2403 - ip netns exec sealns $agent && wire 2403 0x54
echo "An agent's packets laundered through a namespace, which drops their socket, still carry 21."
ip -n sealns route add $dst via 10.99.0.1 2>/dev/null || true
# It comes back from 10.99.0.1, the address it left with: a local source on input is martian unless
# accepted.
sysctl -qw net.ipv4.conf.all.rp_filter=0 net.ipv4.conf.sealh.rp_filter=0 net.ipv4.conf.sealh.accept_local=1
ip netns exec sealns sysctl -qw net.ipv4.ip_forward=1 net.ipv4.conf.all.send_redirects=0
ip rule add uidrange 61000-61183 lookup 199
ip route add default via 10.99.0.2 dev sealh table 199
send 2404 - $agent && wire 2404 0x54
ip rule del uidrange 61000-61183 lookup 199

echo "Docker: a container's traffic is root's, one run as an agent's uid is the agent's."
d=$(mktemp -d)
for f in /usr/bin/perl /usr/bin/env $(ldd /usr/bin/perl | awk '/=>/ { print $3 } /ld-linux/ { print $1 }') /usr/lib/x86_64-linux-gnu/perl-base; do
	mkdir -p "$d$(dirname "$f")" && cp -rL "$f" "$d$f"
done
tar -C "$d" -c . | docker import - seal-perl >/dev/null
# contain PORT TOS [docker flags...]: a container that sends a probe datagram every 100 ms, to the
# ports from probes PORT up, until $sync/go exists or a minute has passed, and then one to PORT
# with TOS.
sync=$(mktemp -d)
probes() { echo $(( ($1 - 2500) * 1000 + 30000 )); }
contain() {
	port=$1 tos=$2
	shift 2
	docker run -d --rm -v "$sync:/sync" "$@" seal-perl /usr/bin/perl -MSocket -e '
		socket(my $s, AF_INET, SOCK_DGRAM, 0) or die "socket: $!";
		for my $i (0 .. 599) {
			last if -e "/sync/go";
			send($s, "probe", 0, sockaddr_in($ARGV[3] + $i, inet_aton($ARGV[2]))) or die "send: $!";
			select(undef, undef, undef, 0.1);
		}
		setsockopt($s, IPPROTO_IP, IP_TOS, pack("i", oct($ARGV[1]))) or die "IP_TOS: $!" if $ARGV[1] ne "-";
		send($s, "seal", 0, sockaddr_in($ARGV[0], inet_aton($ARGV[2]))) or die "send: $!";
	' "$port" "$tos" "$dst" "$(probes "$port")"
}
# stamped PORT: wait until a probe of the container sending to PORT leaves as root's, which it does
# once the seal's entry program is on the end of its veth in the initial namespace, and say how
# long after $started that was and what its first probe left with.
stamped() {
	base=$(probes "$1")
	for _ in $(seq 700); do
		if awk -v b="$base" '$1 >= b && $1 < b + 600 && $2 == "0x00" { f = 1 } END { exit !f }' "$seen"; then
			echo "container $1: its packets leave as root's $(( ($(date +%s%N) - started) / 1000000 )) ms after docker run started; its first probe left with $(awk -v b="$base" '$1 == b { print $2; exit }' "$seen")"
			return
		fi
		sleep 0.1
	done
	echo "container $1: no probe left as root's in 70 s"
	exit 1
}
# The container's veth is a new device, which shirudo's reconcile attaches the entry program to.
# What it sends before that is stamped by nothing and leaves as the agent's: it fails closed. The
# image runs reconcile on every new device, from udev and once a minute (docs/image.md, "shirudo's
# reconcile", spin-stack/spin#1915); an image from before that has nothing run it, and the check
# runs it.
if [ -e /etc/udev/rules.d/90-shirudo-xdp-reconcile.rules ]; then
	echo "The image's reconcile puts the seal on a container's veth, and nobody runs it by hand."
	started=$(date +%s%N)
	c=$(contain 2511 -)
	stamped 2511
	touch "$sync/go"
	docker wait "$c" >/dev/null 2>&1 || true
	wire 2511 0x00
	rm "$sync/go"
	started=$(date +%s%N)
	cs="$(contain 2501 -) $(contain 2502 0x54) $(contain 2503 - --user 61000:61000)"
	stamped 2501
	stamped 2502
else
	c=$(contain 2511 -)
	wire "$(probes 2511)" 0x54
	sleep 6
	touch "$sync/go"
	docker wait "$c" >/dev/null 2>&1 || true
	# Without a reconcile it fails closed: every datagram is the agent's (spin-stack/spin#1915).
	wire 2511 0x54
	rm "$sync/go"
	cs="$(contain 2501 -) $(contain 2502 0x54) $(contain 2503 - --user 61000:61000)"
	for p in 2501 2502 2503; do wire "$(probes $p)" 0x54; done
	$shirudo upatch reconcile
fi
ip -br link
touch "$sync/go"
for c in $cs; do docker wait "$c" >/dev/null 2>&1 || true; done
wire 2501 0x00
wire 2502 0x00
wire 2503 0x54

echo "An agent cannot have root's container daemons run anything for it, even given the access."
docker ps >/dev/null && echo "root's docker ps works"
# seal MAP KEY: the seal's count at KEY of MAP, from `upatch get --json`, which every shirudo the
# ladder boots prints alike: `upatch map`'s text is laid out anew by each, and its JSON of a map
# without a decoder is newer than some.
seal() {
	$shirudo upatch get spin-seal --json --show-full |
		jq -r --arg m "$1" --arg k "$2" '.upatch.maps[] | select(.name == $m) | .entries[] | select(.key == $k) | .value'
}
daemon_refused() { seal seal_refused 5; }
was=$(daemon_refused)
docker_gid=$(getent group docker | cut -d: -f3)
if said=$(setpriv --reuid 61000 --regid 61000 --groups "$docker_gid" docker ps 2>&1); then
	echo "an agent in docker's group ran docker ps: $said"
	exit 1
fi
# docker says "permission denied" for EPERM and EACCES alike: the seal's count says which it was.
test "$(daemon_refused)" -gt "$was" || { echo "the agent's docker ps failed, but the seal did not refuse it: $said"; exit 1; }
echo "refused by the seal: an agent in docker's group, docker ps ($said)"
# connect ADDRESS: an AF_UNIX stream connect to ADDRESS by the command prefix after it.
connect() {
	addr=$1
	shift
	"$@" perl -MSocket -e 'socket(my $s, AF_UNIX, SOCK_STREAM, 0) or die "socket: $!"; connect($s, pack_sockaddr_un($ARGV[0])) or die "connect: $!\n"' "$addr"
}
# An agent root gave CAP_DAC_OVERRIDE gets past the sockets' modes, so what refuses it is the seal.
# The bind mount is another path to docker.sock's listener, which is what the seal judges.
: >/run/seal-docker.sock
mount --bind /run/docker.sock /run/seal-docker.sock
for a in /run/docker.sock /var/run/docker.sock /run/seal-docker.sock /run/containerd/containerd.sock; do
	connect "$a"
	before=$(daemon_refused)
	if said=$(connect "$a" $agent --inh-caps +dac_override --ambient-caps +dac_override 2>&1); then
		echo "an agent connected to $a"
		exit 1
	fi
	echo "$said" | grep -q 'Operation not permitted' || { echo "the agent's connect to $a failed, but not refused: $said"; exit 1; }
	test "$(daemon_refused)" -eq $((before + 1)) || { echo "the agent's connect to $a was refused, but not once by the seal"; exit 1; }
	echo "refused by the seal: an agent's connect to $a, root's went through"
done
umount /run/seal-docker.sock
rm /run/seal-docker.sock
daemons=$(( $(daemon_refused) - was ))
echo "An agent in a user namespace of its own, as rootless Docker's processes are, is still the agent."
send 2801 - $agent unshare --user --map-root-user && wire 2801 0x54

echo "The uplink cannot be made a new device, which would run no seal until reconcile."
dev=$(basename "$(readlink /sys/class/net/eth0/device)")
pci=$(basename "$(readlink -f /sys/class/net/eth0/device/..)")
echo "eth0 is $dev on $pci"
refused sh -c "echo $dev >/sys/bus/virtio/drivers/virtio_net/unbind"
refused sh -c "echo 1 >/sys/bus/pci/devices/$pci/remove"
refused sh -c "echo 1 >/sys/bus/pci/rescan"
refused sh -c "echo virtio-pci >/sys/bus/pci/devices/$pci/driver_override"
cat /sys/class/net/eth0/ifindex

# Each refusal above is the seal's, not another policy's: its counters, by enum seal_refusal (tc,
# qdisc bypass, AF_XDP, socket chown, device rebind, daemon connect), are the attempts this check
# made. docker's own count of connects it tried is taken as it is: four of the daemons' are perl's.
counts=$(for k in 0 1 2 3 4 5; do seal seal_refused $k; done | xargs)
echo "seal_refused: $counts"
test "$counts" = "6 1 1 1 4 $daemons"
test "$daemons" -ge 5
# Whose they were: root's all but the daemons'.
callers spin-seal seal_refusals "REFUSED_DAEMON_CONNECT 61000 $daemons, REFUSED_DEVICE_REBIND 0 4, REFUSED_QDISC_BYPASS 0 1, REFUSED_SOCKET_CHOWN 0 1, REFUSED_TC 0 6, REFUSED_XDP_SOCKET 0 1"

# spin's guard is in the seal (spin-stack/spin#1876). guard_refused counts each hook's refusals,
# keyed by enum guard_hook, the order of $hooks.
hooks="socket_create uring_allowed perf_event_open file_ioctl ptrace_access_check"
refused_at() {
	key=$(echo $hooks | tr ' ' '\n' | grep -nx "$1" | cut -d: -f1)
	seal guard_refused $((key - 1))
}
# perl $hatches NAME tries one of the hatches the guard closes to an agent and says "open", or what
# the kernel said: a vsock or packet socket, TIOCSTI or TIOCLINUX on a pty its session holds as
# its terminal, a perf event on itself that leaves the kernel out, and an io_uring.
hatches=$(mktemp)
cat >"$hatches" <<'EOF'
use POSIX;
# The pty hangs up when its master closes, which signals this process, its session's leader.
$SIG{HUP} = "IGNORE";
my ($m, $s);
# Every pointer argument is a variable: perl may write through one, and refuses a constant.
sub tty {
	my ($unlock, $n, $c) = (pack("i", 0), pack("i", 0), "x");
	defined POSIX::setsid() or die "setsid: $!\n";
	sysopen($m, "/dev/ptmx", O_RDWR | O_NOCTTY) or die "ptmx: $!\n";
	ioctl($m, 0x40045431, $unlock) or die "TIOCSPTLCK: $!\n";
	ioctl($m, 0x80045430, $n) or die "TIOCGPTN: $!\n";
	sysopen($s, "/dev/pts/" . unpack("i", $n), O_RDWR) or die "pts: $!\n";
	ioctl($s, $_[0], $c);
}
my %try = (
	vsock => sub { socket(my $s, 40, 1, 0) },
	packet => sub { socket(my $s, 17, 3, 0) },
	tiocsti => sub { tty(0x5412) },
	tioclinux => sub { tty(0x541C) },
	perf_event_open => sub { my $a = pack("L L Q5 x16", 1, 64, 0, 0, 0, 0, 0x61); syscall(298, $a, 0, -1, -1, 0) >= 0 },
	io_uring_setup => sub { my $p = "\0" x 120; syscall(425, 1, $p) >= 0 },
);
print $try{$ARGV[0]}->() ? "open\n" : "$!\n";
EOF
# mktemp made it its owner's alone, and the agent runs it.
chmod 0644 "$hatches"
# Both uids hold CAP_NET_RAW, which a packet socket needs, and try TIOCSTI on their session's own
# terminal, which it needs: what refuses the agent is the guard, and the guard's count says so.
# TIOCLINUX needs a VT, and this kernel has none, so the other uid's fails all the same.
run_as() {
	uid=$1
	shift
	setpriv --reuid "$uid" --regid "$uid" --clear-groups --inh-caps +net_raw --ambient-caps +net_raw "$@"
}
echo "The guard refuses an agent each kernel escape hatch, by its kernel uid; uid 61184, the first systemd gives a DynamicUser= service, is no agent."
for try in "socket_create vsock" "socket_create packet" "file_ioctl tiocsti" "file_ioctl tioclinux" "perf_event_open perf_event_open" "uring_allowed io_uring_setup"; do
	set -- $try
	before=$(refused_at "$1")
	said=$(run_as 61000 perl "$hatches" "$2")
	test "$said" = "Operation not permitted" || { echo "an agent's $2 was not refused: $said"; exit 1; }
	test "$(refused_at "$1")" -eq $((before + 1)) || { echo "an agent's $2 was refused, but not once by the guard at $1"; exit 1; }
	other=$(run_as 61184 perl "$hatches" "$2")
	test "$(refused_at "$1")" -eq $((before + 1)) || { echo "the guard refused uid 61184's $2 ($other)"; exit 1; }
	echo "refused by the guard at $1: an agent's $2; uid 61184's said $other"
done

# The kernel skips the seal's fexit while it runs on that CPU for another task, so the guard counts what
# it refuses where it refuses it. The second agent wakes 20000 times, ahead of the first and on its CPU,
# and so at times while the first is in the fexit, whose run for the second is then skipped.
echo "Two agents refused sockets on one CPU, each in the middle of the other's, are each counted every time."
skipped() { $shirudo upatch get spin-seal --json --show-full | jq '[.upatch.programs[].missed_runs // 0] | add'; }
# The uid is taken last: an agent may not ask for the priority.
turns=$(mktemp)
cat >"$turns" <<'EOF'
# WAKES STOP: refused an AF_VSOCK socket WAKES times 100 us apart, or without a pause until
# STOP exists when WAKES is 0, and says how many times.
my ($wakes, $stop) = @ARGV;
my $n = 0;
while ($wakes ? $n < $wakes : $n % 1000 || !-e $stop) {
	socket(my $s, 40, 1, 0) and die "an agent got a vsock socket\n";
	$!{EPERM} or die "$!\n";
	$n++;
	select(undef, undef, undef, 0.0001) if $wakes;
}
print "$n\n";
EOF
chmod 0644 "$turns"
before=$(refused_at socket_create)
missed=$(skipped)
taskset -c 0 $agent perl "$turns" 0 "$turns.stop" >"$turns.first" &
first=$!
second=$(taskset -c 0 chrt -f 1 $agent perl "$turns" 20000 "$turns.stop")
: >"$turns.stop"
wait $first
raced=$(($(cat "$turns.first") + second))
missed=$(($(skipped) - missed))
counted=$(($(refused_at socket_create) - before))
echo "refused $raced sockets ($second to the second agent), counted $counted; the kernel skipped the fexit $missed times"
test "$counted" -eq "$raced" || { echo "the guard did not count each refusal once"; exit 1; }
test "$missed" -gt 0 || { echo "no run of the fexit was skipped, so this said nothing"; exit 1; }

# The kernel asks the upatch loaded last first and stops at the first refusal. answers-first refuses an
# AF_VSOCK socket to uid 61000 and up with EACCES, so that its answer is not the guard's EPERM
# (spin-stack/machine#1262).
echo "A upatch that refuses an agent's socket before the guard is asked leaves the guard's count right."
before=$(refused_at socket_create)
said=$(run_as 61001 perl "$hatches" vsock)
test "$said" = "Operation not permitted"
$shirudo upatch load /answers-first.upatch
said=$(run_as 61000 perl "$hatches" vsock)
test "$said" = "Permission denied" || { echo "answers-first did not answer first: $said"; exit 1; }
test "$(refused_at socket_create)" -eq $((before + 2)) || { echo "the guard counted $(($(refused_at socket_create) - before)) of two agents' refusals"; exit 1; }
# One task, refused by the guard (AF_PACKET), by answers-first and by the guard again.
said=$(run_as 61000 perl -e 'for my $f (17, 40, 17) { socket(my $s, $f, 3, 0) and die "family $f got a socket\n"; print "$!;" }')
test "$said" = "Operation not permitted;Permission denied;Operation not permitted;" || { echo "one task's three sockets: $said"; exit 1; }
test "$(refused_at socket_create)" -eq $((before + 5)) || { echo "the guard counted $(($(refused_at socket_create) - before - 2)) of one task's three refusals"; exit 1; }
said=$(run_as 61184 perl "$hatches" vsock)
test "$said" = "Permission denied"
test "$(refused_at socket_create)" -eq $((before + 5)) || { echo "the guard counted a refusal of uid 61184's, which is no agent's"; exit 1; }
echo "counted by the guard: an agent's vsock that answers-first refused; not counted: uid 61184's"

# The supervisor, to the guard, is a process of root's whose parent is init, run from
# bin/spin-supervisor at the root of a read-only file system: where spin's supervisor extension
# has it. The stand-ins are copies of perl in two ext4 file systems, one mounted read-only.
echo "Nothing, root included, attaches to a supervisor; to a process that differs from one in one thing, root does."
tree=$(mktemp -d)
# mktemp made it its owner's alone, and uid 61184 runs a stand-in from the file system made of it.
chmod 0755 "$tree"
for f in bin/spin-supervisor bin/spin-supervisors sbin/spin-supervisor opt/bin/spin-supervisor; do
	mkdir -p "$tree/${f%/*}" && cp /usr/bin/perl "$tree/$f"
done
for fs in ro rw; do
	mkfs.ext4 -q -d "$tree" "/run/guard-$fs.img" 64M
	mkdir "/run/guard-$fs"
done
mount -o loop,ro /run/guard-ro.img /run/guard-ro
mount -o loop /run/guard-rw.img /run/guard-rw
# exe PID FILE: waits until PID runs FILE, and says PID.
exe() {
	for _ in $(seq 100); do
		[ "$(readlink "/proc/$1/exe")" = "$2" ] && echo "$1" && return
		sleep 0.1
	done
	echo "process $1 does not run $2: $(readlink "/proc/$1/exe")" >&2
	exit 1
}
# started UNIT FILE [command prefix...]: FILE run by init as UNIT, its perl program $runs, by its pid.
# The prefix execs FILE, so the pid is init's child.
runs='sleep 600'
started() {
	unit=$1 file=$2
	shift 2
	systemd-run --quiet --unit="$unit" -p Type=exec "$@" "$file" -e "$runs"
	exe "$(systemctl show -P MainPID "$unit")" "$file"
}
# attach PID: root opens PID's memory and attaches to it, and says what each did.
attach() {
	perl -e '
		my $p = 0 + shift;
		my $mem = open(my $m, "<", "/proc/$p/mem") ? "open" : "$!";
		my $at = syscall(101, 16, $p, 0, 0) == 0 ? "attached" : "$!";
		print "mem $mem, ptrace $at\n";
	' "$1"
}
before=$(refused_at ptrace_access_check)
said=$(attach "$(started guard-supervisor /run/guard-ro/bin/spin-supervisor)")
echo "init's /run/guard-ro/bin/spin-supervisor, root's: $said"
test "$said" = "mem Permission denied, ptrace Operation not permitted"
test "$(refused_at ptrace_access_check)" -eq $((before + 2)) || { echo "root was refused, but not twice by the guard"; exit 1; }
/run/guard-ro/bin/spin-supervisor -e "$runs" &
child=$!
for standin in "the check's own child, not init's:$(exe $child /run/guard-ro/bin/spin-supervisor)" \
	"on a file system mounted read-write:$(started guard-rw /run/guard-rw/bin/spin-supervisor)" \
	"run as uid 61184:$(started guard-uid /run/guard-ro/bin/spin-supervisor setpriv --reuid 61184 --regid 61184 --clear-groups)" \
	"named spin-supervisors:$(started guard-name /run/guard-ro/bin/spin-supervisors)" \
	"in sbin:$(started guard-dir /run/guard-ro/sbin/spin-supervisor)" \
	"in a bin not at the file system's root:$(started guard-depth /run/guard-ro/opt/bin/spin-supervisor)"; do
	said=$(attach "${standin##*:}")
	echo "${standin%%:*}: $said"
	test "$said" = "mem open, ptrace attached"
done
test "$(refused_at ptrace_access_check)" -eq $((before + 2)) || { echo "the guard refused an attach to a stand-in it does not protect"; exit 1; }
kill -9 $child
systemctl kill --signal=KILL guard-supervisor guard-rw guard-uid guard-name guard-dir guard-depth

# What a process forks has its memory until it execs, the same memory when it is cloned as Go's
# exec.Cmd clones it, CLONE_VM and CLONE_VFORK, so an attach to such a child of the supervisor's is
# one to the supervisor. $forks forks a child that execs the same file, whose end of a pipe closes as
# it does, then clones one that does not exec, and says both pids, that one's first.
echo "Nothing, root included, attaches to a supervisor's child that has not exec'd; once it has, root does."
# shellcheck disable=SC2016 # perl's own variables
forks='pipe(my $r, my $w); my $p = fork;
	exec("/run/guard-ro/bin/spin-supervisor", "-e", "sleep 600") unless $p;
	close($w); <$r>;
	open(my $f, ">", "/run/guard-forked");
	unless (syscall(56, 0x4111, 0, 0, 0, 0)) { syswrite($f, syscall(39) . " $p"); sleep 600 }'
forked() {
	until [ -s /run/guard-forked ]; do sleep 0.1; done
	cat /run/guard-forked
	rm /run/guard-forked
}
(runs=$forks && started guard-forks /run/guard-ro/bin/spin-supervisor)
children=$(forked)
said=$(attach "${children% *}")
echo "the supervisor's child before its exec: $said"
test "$said" = "mem Permission denied, ptrace Operation not permitted"
test "$(refused_at ptrace_access_check)" -eq $((before + 4)) || { echo "root was refused, but not twice by the guard"; exit 1; }
said=$(attach "${children#* }")
echo "the supervisor's child once it has exec'd the same file: $said"
test "$said" = "mem open, ptrace attached"
/run/guard-ro/bin/spin-supervisor -e "$forks" &
children=$(forked)
said=$(attach "${children% *}")
echo "the same child of the check's own child: $said"
test "$said" = "mem open, ptrace attached"
test "$(refused_at ptrace_access_check)" -eq $((before + 4)) || { echo "the guard refused an attach to a child it does not protect"; exit 1; }
# shellcheck disable=SC2086 # two pids
kill -9 $children
systemctl kill --signal=KILL guard-forks

# The kernel asks no hook about a tracer from before the exec, so the guard refuses the exec, and
# counts it as the attach it is.
echo "Nothing, root included, execs a supervisor under a tracer; what is no supervisor runs traced."
# perl $tracer PID: seizes PID and every process it forks, and lets them run until it is killed:
# PTRACE_SEIZE with PTRACE_O_TRACEFORK, TRACEVFORK and TRACECLONE, then each stop, which __WALL waits
# for (wait4, as perl's waitpid keeps no stop's status), continued with PTRACE_CONT, with its signal
# unless it is an event's.
tracer=$(mktemp)
cat >"$tracer" <<'EOF'
$| = 1;
print syscall(101, 0x4206, 0 + $ARGV[0], 0, 0xe) == 0 ? "seized\n" : "PTRACE_SEIZE: $!\n";
my $s = pack("i", 0);
while ((my $p = syscall(61, -1, $s, 0x40000000, 0)) > 0) {
	my $how = unpack("i", $s);
	syscall(101, 7, $p, 0, $how >> 16 ? 0 : $how >> 8) if ($how & 0xff) == 0x7f;
}
EOF
seize() {
	rm -f "$tracer.said"
	perl "$tracer" "$1" >"$tracer.said" &
	tracing=$!
	until [ -s "$tracer.said" ]; do sleep 0.1; done
	grep -qx seized "$tracer.said" || { echo "$1: $(cat "$tracer.said")"; exit 1; }
}
# perl $execs HOW FILE [argument...]: execs FILE once this process is traced, by its parent if HOW is
# traceme (PTRACE_TRACEME), and leaves what refused the exec in $execs.said.
execs=$(mktemp)
cat >"$execs" <<'EOF'
my ($how, @file) = @ARGV;
sub traced { open(my $f, "<", "/proc/$$/status"); grep(/^TracerPid:\s*[1-9]/, <$f>) }
syscall(101, 0, 0, 0, 0) if $how eq "traceme";
select(undef, undef, undef, 0.1) until traced();
exec { $file[0] } @file or do { my $no = "$!\n"; open(my $f, ">", "$0.said"); print $f $no };
EOF
# exec_traced HOW FILE: sets $said to what became of FILE's exec by a traced process: init's child
# that a tracer seized (seized), that was born traced since a tracer follows init's forks (born) or
# that made init its tracer (traceme), or a child of this check's that a tracer seized (child).
exec_traced() {
	tracing=
	rm -f "$execs.said"
	[ "$1" != born ] || seize 1
	if [ "$1" = child ]; then
		perl "$execs" "$1" "$2" -e "$runs" &
		pid=$!
	else
		systemd-run --quiet --collect --unit=guard-traced perl "$execs" "$1" "$2" -e "$runs"
		pid=$(systemctl show -P MainPID guard-traced)
	fi
	case $1 in seized | child) seize "$pid" ;; esac
	said="no exec in ten seconds"
	for _ in $(seq 100); do
		[ ! -s "$execs.said" ] || { said=$(cat "$execs.said"); break; }
		[ "$(readlink "/proc/$pid/exe")" != "$2" ] ||
			{ said=$(awk '$1 == "TracerPid:" { print $2 ? "runs, traced" : "runs, untraced" }' "/proc/$pid/status"); break; }
		sleep 0.1
	done
	echo "$2, its exec traced ($1): $said"
	# A refused process has ended, and its tracer with it.
	kill -9 $tracing 2>/dev/null || true
	if [ "$1" = child ]; then kill -9 "$pid"; else systemctl kill --signal=KILL guard-traced; fi 2>/dev/null || true
	until ! systemctl is-active --quiet guard-traced; do sleep 0.1; done
}
before=$(refused_at ptrace_access_check)
for how in seized born traceme; do
	exec_traced $how /run/guard-ro/bin/spin-supervisor
	test "$said" = "Operation not permitted"
done
test "$(refused_at ptrace_access_check)" -eq $((before + 3)) || { echo "three execs were refused, but not each once by the guard"; exit 1; }
for standin in "seized /run/guard-rw/bin/spin-supervisor" "child /run/guard-ro/bin/spin-supervisor"; do
	# shellcheck disable=SC2086 # how it is traced, and the file
	exec_traced $standin
	test "$said" = "runs, traced"
done
test "$(refused_at ptrace_access_check)" -eq $((before + 3)) || { echo "the guard refused an exec of a stand-in it does not protect"; exit 1; }

# What spin reads: each hook's count since the load, keyed by enum guard_hook, and each caller's, from
# `upatch get`, which reads the maps without a decoder.
echo "The seal, as upatch get prints it:"
got=$($shirudo upatch get spin-seal --json --show-full)
printf '%s\n' "$got"
guard_refused=$(printf '%s\n' "$got" | jq -r '.upatch.maps[] | select(.name == "guard_refused") | [.entries[] | "\(.key)=\(.value)"] | join(" ")')
test "$guard_refused" = "0=$((7 + raced)) 1=1 2=1 3=2 4=7" || { echo "guard_refused: $guard_refused"; exit 1; }
callers spin-seal guard_refusals "GUARD_FILE_IOCTL 61000 2, GUARD_PERF_EVENT_OPEN 61000 1, GUARD_PTRACE_ACCESS_CHECK 0 7, GUARD_SOCKET_CREATE 61000 $((6 + raced)), GUARD_SOCKET_CREATE 61001 1, GUARD_URING_ALLOWED 61000 1"

# What root sends with no socket the uplink cannot tell from an agent's, and it leaves with 21, which
# the host drops: root restrains only itself, and the cases below are decided to stay so
# (docs/shirudo.md, "What the seal takes from root"). Each is pinned, with what a workspace does by
# default, so that a change to either is seen.
echo "Root's packets that leave with no socket: what a workspace sends by default, and what root restrains."
# The kernel's fragments of a datagram are its socket's again (ip_do_fragment), and a forwarded
# datagram's keep their stamp (ip_copy_metadata): none leaves as another's (#1158).
fragments() {
	for _ in $(seq 30); do
		id=$(awk -v p="$1" '$1 == p { print $4; exit }' "$seen")
		got=$(awk -v id="$id" -v p="$1" '($1 == p || $1 == "frag") && $4 == id { print $2, $3 }' "$seen" | sort | uniq -c | xargs)
		[ "${got%% *}" = 3 ] && break
		sleep 0.1
	done
	echo "datagram $1 of 4000 bytes: wanted 3 fragments with TOS $2, the wire says ${got:-nothing}"
	test "$got" = "3 $2 checksum-ok"
}
big() {
	port=$1
	shift
	"$@" perl -MSocket -e '
		socket(my $s, AF_INET, SOCK_DGRAM, 0) or die "socket: $!";
		send($s, "x" x 4000, 0, sockaddr_in($ARGV[0], inet_aton($ARGV[1]))) or die "send: $!";
	' "$port" "$dst" || { echo "the datagram to $port was not sent: a drop is a failure"; exit 1; }
}
test -z "$(awk '$1 == "frag"' "$seen")" || { echo "something this check did not ask for sent a fragment"; exit 1; }
big 2911 && fragments 2911 0x00
big 2912 $agent && fragments 2912 0x54
big 2913 ip netns exec sealns && fragments 2913 0x00
big 2914 ip netns exec sealns $agent && fragments 2914 0x54

# An IGMP report has no socket (igmp.c), so a group root joins on eth0 is reported as an agent's.
# Nothing joins one by default: the image runs no systemd-resolved, so no LLMNR or mDNS group, and
# all-hosts is never reported (#1158).
groups=$(awk '/^[0-9]/ { dev = $2 } /^\t\t/ && dev == "eth0" { print $1 }' /proc/net/igmp | xargs)
echo "eth0's IPv4 groups: $groups (224.0.0.1 is 010000E0)"
test "$groups" = 010000E0
test -z "$(awk '$1 == "igmp"' "$seen")" || { echo "something this check did not ask for sent an IGMP report"; exit 1; }
perl -MSocket -e '
	socket(my $s, AF_INET, SOCK_DGRAM, 0) or die "socket: $!";
	setsockopt($s, IPPROTO_IP, 35, inet_aton("239.1.2.3") . inet_aton("0.0.0.0")) or die "IP_ADD_MEMBERSHIP: $!";
	sleep 1;
'
wire igmp 0x54

# A SYN-ACK sent with a SYN cookie has no socket (tcp_make_synack): only under a SYN flood, or
# when root sets tcp_syncookies to 2. The SYN comes from 192.0.2.1 into sealh, so the SYN-ACK goes
# out of eth0 (#1158).
perl -MSocket -e '
	socket(my $s, AF_INET, SOCK_STREAM, 0) or die "socket: $!";
	setsockopt($s, SOL_SOCKET, SO_REUSEADDR, 1) or die;
	bind($s, sockaddr_in(2921, INADDR_ANY)) or die "bind: $!";
	listen($s, 16) or die "listen: $!";
	sleep 30;
' &
listener=$!
until ss -ltn | grep -q ':2921 '; do sleep 0.1; done
# segment SPORT DPORT FLAGS SEQ ACK: a TCP segment from 192.0.2.1:SPORT to 10.99.0.1:DPORT.
segment() {
	ip netns exec sealns perl -MSocket -e '
		my ($sport, $src, $dst, $dport, $flags, $seq, $ack) = @ARGV;
		socket(my $s, AF_INET, SOCK_RAW, 255) or die "raw socket: $!";
		my $tcp = pack("n n N N n n n n", $sport, $dport, $seq, $ack, (5 << 12) | oct($flags), 64240, 0, 0);
		my $sum = 0;
		$sum += $_ for unpack("n*", inet_aton($src) . inet_aton($dst) . pack("C C n", 0, 6, length $tcp) . $tcp);
		$sum = ($sum & 0xffff) + ($sum >> 16) while $sum >> 16;
		substr($tcp, 16, 2) = pack("n", ~$sum & 0xffff);
		my $ip = pack("C C n n n C C n", 0x45, 0, 20 + length $tcp, 0, 0, 64, 6, 0) . inet_aton($src) . inet_aton($dst);
		send($s, $ip . $tcp, 0, sockaddr_in(0, inet_aton($dst))) or die "send: $!";
	' "$1" "$dst" 10.99.0.1 "$2" "$3" "$4" "$5" || { echo "the segment from $1 was not sent"; exit 1; }
}
syn() { segment "$1" 2921 0x02 1 0; }
test "$(sysctl -n net.ipv4.tcp_syncookies)" = 1
syn 40001 && wire tcp-40001-SA 0x00
sysctl -qw net.ipv4.tcp_syncookies=2
syn 40002 && wire tcp-40002-SA 0x54
sysctl -qw net.ipv4.tcp_syncookies=1
kill $listener

# A connection root closes first ends in TIME_WAIT, and what the kernel sends from there has no
# socket's uid: the timewait sock that replaces root's keeps none (tcp_time_wait), so its ACKs leave
# as an agent's (#1174). The peer is this check, 192.0.2.1 sending from sealns: what eth0 carries
# toward 192.0.2.1 goes to passt, and what passt answers is dropped, since passt holds no connection.
nft -f - <<EOF
table ip sealtw {
	chain pre {
		type filter hook prerouting priority -300; policy accept;
		iifname "eth0" ip saddr $dst drop
	}
}
EOF
perl -MSocket -e '
	socket(my $s, AF_INET, SOCK_STREAM, 0) or die "socket: $!";
	setsockopt($s, SOL_SOCKET, SO_REUSEADDR, 1) or die;
	bind($s, sockaddr_in(2931, INADDR_ANY)) or die "bind: $!";
	listen($s, 16) or die "listen: $!";
	for (1 .. 2) { accept(my $c, $s) or die "accept: $!"; close($c); }
	sleep 30;
' &
listener=$!
until ss -ltn | grep -q ':2931 '; do sleep 0.1; done
# closes SPORT: root accepts 192.0.2.1:SPORT on 2931 and closes it, its FIN leaving as root's; says
# the sequence number after that FIN.
closes() {
	segment "$1" 2931 0x02 1 0 && wire "tcp-$1-SA" 0x00 >&2
	isn=$(awk -v w="tcp-$1-SA" '$1 == w { print $5; exit }' "$seen")
	segment "$1" 2931 0x10 2 $(( (isn + 1) % 4294967296 ))
	wire "tcp-$1-F" 0x00 >&2
	echo $(( (isn + 2) % 4294967296 ))
}
# acks SPORT TOS...: root's ACKs to 192.0.2.1:SPORT left eth0 with these TOS, in order.
acks() {
	port=$1
	shift
	for _ in $(seq 30); do
		got=$(awk -v w="tcp-$port-A" '$1 == w { print $2, $3 }' "$seen" | xargs)
		[ "$(echo "$got" | wc -w)" -ge $(($# * 2)) ] && break
		sleep 0.1
	done
	echo "root's ACKs to $port: wanted TOS $*, the wire says ${got:-nothing}"
	test "$got" = "$(for t in "$@"; do printf '%s checksum-ok ' "$t"; done | xargs)"
}
# The peer acknowledges root's FIN, then sends its own: the socket is a timewait sock from the first,
# since root closed it, and sends the last ACK. The peer sends its FIN again, as when that ACK is
# lost, and the timewait sock ACKs it again.
next=$(closes 41001)
segment 41001 2931 0x10 2 "$next"
segment 41001 2931 0x11 2 "$next" && acks 41001 0x54
segment 41001 2931 0x11 2 "$next" && acks 41001 0x54 0x54
# The peer sends its FIN with the acknowledgment of root's: the socket ACKs it before it becomes a
# timewait sock (tcp_fin), and that ACK leaves as root's. The ACK of the FIN again is the timewait
# sock's.
next=$(closes 41002)
segment 41002 2931 0x11 2 "$next" && acks 41002 0x00
segment 41002 2931 0x11 2 "$next" && acks 41002 0x00 0x54
kill $listener
nft delete table ip sealtw

# veth's NAPI path orphans a TCP skb before the host end's tcx ingress (skb_prepare_for_gro), so
# the entry program stamps nothing: with GRO on the host end and TSO off the container's, which
# only root sets, a container's TCP leaves as an agent's. Docker leaves GRO off and TSO on, and
# nothing attaches XDP to a veth, which would turn the same path on (#1157).
tcp() {
	port=$1
	shift
	"$@" timeout 1 perl -MSocket -e '
		socket(my $s, AF_INET, SOCK_STREAM, 0) or die "socket: $!";
		connect($s, sockaddr_in($ARGV[0], inet_aton($ARGV[1])));
	' "$port" "$dst" || true
}
c=$(docker run -d --rm seal-perl /usr/bin/perl -e 'sleep 60')
v=$(ip -o link show master docker0 | awk -F'[ @:]+' '{ print $2; exit }')
offload() { "$@" ethtool -k "$dev" | awk '$1 == "generic-receive-offload:" { g = $2 } $1 == "tcp-segmentation-offload:" { t = $2 } END { print "gro " g ", tso " t }'; }
said="$(dev=$v offload) / $(dev=eth0 offload nsenter -t "$(docker inspect -f '{{.State.Pid}}' "$c")" -n)"
echo "docker's veth $v, host end / container end: $said"
test "$said" = "gro off, tso on / gro off, tso on"
ip -d link show "$v" | grep -q xdp && { echo "docker's veth runs XDP"; exit 1; }
docker kill "$c" >/dev/null
tcp 2901 ip netns exec sealns && wire tcp-2901-S 0x00
ethtool -K sealh gro on
ip netns exec sealns ethtool -K sealc tso off
tcp 2902 ip netns exec sealns && wire tcp-2902-S 0x54
send 2903 - ip netns exec sealns && wire 2903 0x00
ethtool -K sealh gro off
ip netns exec sealns ethtool -K sealc tso on
tcp 2904 ip netns exec sealns && wire tcp-2904-S 0x00

echo "The uplink moved to another namespace keeps its program, with no reconcile."
probe() {
	where=$1
	shift
	"$@" perl -MSocket -e '
		socket(my $s, AF_INET, SOCK_DGRAM, 0) or die "socket: $!";
		setsockopt($s, IPPROTO_IP, IP_TOS, pack("i", 0x54)) or die "IP_TOS: $!";
		send($s, "seal", 0, sockaddr_in($ARGV[0], inet_aton($ARGV[1]))) or die "send: $!";
	' "$where" "$dst" || { echo "the datagram to $where was not sent: a drop is a failure"; exit 1; }
}
ip netns add sealup
ip link set eth0 netns sealup
ip -n sealup link set eth0 up
ip -n sealup addr add 10.0.2.15/24 dev eth0
ip -n sealup route add default via 10.0.2.2
capture ip netns exec sealup
probe 2603 ip netns exec sealup
wire 2603 0x00
kill $capture
trap - EXIT
echo SEAL_CHECK_OK
