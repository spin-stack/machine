#!/bin/sh
# SPDX-License-Identifier: Apache-2.0
# spin's egress seal as a signed upatch holds against root (spin-stack/spin#1901): on the uplink,
# eth0 on passt, every IPv4 packet an agent's socket built (uid 61000-61999) leaves with DSCP 21,
# and no other packet does, whatever root does with nftables, tc, routing and namespaces. What
# leaves is read off eth0 by a packet socket, which the kernel hands each frame after the qdisc,
# just before the driver (dev_hard_start_xmit): what the host receives.
set -eu
shirudo=/run/shirudo/runtime/usr/bin/shirudo
dst=192.0.2.1
seen=$(mktemp)

for _ in $(seq 100); do
	ip route | grep -q '^default via' && break
	sleep 0.1
done
ip route

# capture [command prefix...]: from now on, one line per IPv4 UDP datagram to $dst going out of
# eth0 in the prefix's namespace, "<port> <TOS>", appended to $seen.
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
			next unless ord(substr($f, 23, 1)) == 17 && inet_ntoa(substr($f, 30, 4)) eq $ARGV[0];
			my $sum = 0;
			$sum += $_ for unpack("n*", substr($f, 14, $ihl));
			$sum = ($sum & 0xffff) + ($sum >> 16) while $sum >> 16;
			printf "%d 0x%02x %s\n", unpack("n", substr($f, 14 + $ihl + 2, 2)), ord(substr($f, 15, 1)),
				$sum == 0xffff ? "checksum-ok" : "checksum-bad";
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
# An agent root gave CAP_NET_RAW sends an IPv4 frame from a packet socket that tells the kernel
# it is ARP (sll_protocol): the program reads the frame, and marks it.
echo "An agent's packet socket that says ARP over an IPv4 frame is marked as IPv4."
$agent --inh-caps +net_raw --ambient-caps +net_raw perl -MSocket -e '
	my ($port, $dst) = @ARGV;
	my $src = inet_aton("10.0.2.15");
	my $udp = pack("n n n n", 4000, $port, 12, 0) . "seal";
	my @h = (0x45, 0, 20 + length($udp), 0, 0, 64, 17, 0);
	my $ip = pack("C C n n n C C n", @h) . $src . inet_aton($dst);
	my $sum = 0; $sum += $_ for unpack("n10", $ip);
	$sum = ($sum & 0xffff) + ($sum >> 16) while $sum >> 16;
	substr($ip, 10, 2) = pack("n", ~$sum & 0xffff);
	my $if = 0 + `cat /sys/class/net/eth0/ifindex`;
	socket(my $s, 17, SOCK_RAW, 0) or die "packet socket: $!";
	my $frame = ("\xff" x 6) . ("\x02" x 6) . pack("n", 0x0800) . $ip . $udp;
	send($s, $frame, 0, pack("S n i S C C a8", 17, 0x0806, $if, 1, 0, 6, "\xff" x 6)) or die "send: $!";
' 2701 "$dst" || { echo "the agent's frame was not sent: a drop is a failure"; exit 1; }
wire 2701 0x54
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
ip rule add uidrange 61000-61999 lookup 199
ip route add default via 10.99.0.2 dev sealh table 199
send 2404 - $agent && wire 2404 0x54
ip rule del uidrange 61000-61999 lookup 199

echo "Docker: a container's traffic is root's, one run as an agent's uid is the agent's."
d=$(mktemp -d)
for f in /usr/bin/perl /usr/bin/env $(ldd /usr/bin/perl | awk '/=>/ { print $3 } /ld-linux/ { print $1 }') /usr/lib/x86_64-linux-gnu/perl-base; do
	mkdir -p "$d$(dirname "$f")" && cp -rL "$f" "$d$f"
done
tar -C "$d" -c . | docker import - seal-perl >/dev/null
# contain PORT TOS [docker flags...]: a container that sends one datagram at once, to PORT+50,
# and one to PORT with TOS once $sync/go exists, or after a minute.
sync=$(mktemp -d)
contain() {
	port=$1 tos=$2
	shift 2
	docker run -d --rm -v "$sync:/sync" "$@" seal-perl /usr/bin/perl -MSocket -e '
		socket(my $s, AF_INET, SOCK_DGRAM, 0) or die "socket: $!";
		send($s, "early", 0, sockaddr_in($ARGV[0] + 50, inet_aton($ARGV[2]))) or die "send: $!";
		for (1 .. 300) { last if -e "/sync/go"; select(undef, undef, undef, 0.2) }
		setsockopt($s, IPPROTO_IP, IP_TOS, pack("i", oct($ARGV[1]))) or die "IP_TOS: $!" if $ARGV[1] ne "-";
		send($s, "seal", 0, sockaddr_in($ARGV[0], inet_aton($ARGV[2]))) or die "send: $!";
	' "$port" "$tos" "$dst"
}
# The container's veth is a new device, which shirudo's reconcile, run by udev, attaches the entry
# program to. What it sends before that is stamped by nothing and leaves as the agent's.
c=$(contain 2511 -)
wire 2561 0x54
sleep 6
touch "$sync/go"
docker wait "$c" >/dev/null 2>&1 || true
# Without a reconcile it fails closed: both datagrams are the agent's (spin-stack/spin#1915).
wire 2511 0x54
rm "$sync/go"
cs="$(contain 2501 -) $(contain 2502 0x54) $(contain 2503 - --user 61000:61000)"
for p in 2551 2552 2553; do wire $p 0x54; done
ip -br link
$shirudo upatch reconcile
$shirudo upatch get spin-seal 2>&1 | grep -i location || true
touch "$sync/go"
for c in $cs; do docker wait "$c" >/dev/null 2>&1 || true; done
wire 2501 0x00
wire 2502 0x00
wire 2503 0x54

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
# qdisc bypass, AF_XDP, socket chown, device rebind), are the attempts this check made.
counts=$($shirudo upatch map spin-seal seal_refused | awk '/-> / { printf "%s ", $2 }')
echo "seal_refused: $counts"
test "$counts" = "6 1 1 1 4 "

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
