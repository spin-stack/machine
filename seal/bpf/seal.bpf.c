// SPDX-License-Identifier: GPL-2.0 OR BSD-2-Clause
/*
 * spin's egress seal as a signed upatch, held against the guest's root (spin-stack/spin#1901).
 *
 * The host lets an IPv4 packet with DSCP 21 reach only what its egress proxy stands in for. On
 * the uplink, the virtio-net device (class 8), this program decides every IPv4 packet's DSCP
 * itself: 21 when the socket that built it belongs to an agent (uid 61000-61999) or when no
 * socket can say whose it is, and never 21 otherwise. It returns TCX_PASS, so tc's own filters
 * on the device never run after it, and the lsm programs below refuse every tc change, so no
 * qdisc, class, filter or action can act after it either. What nftables did to the packet
 * before it does not matter: the program writes the field last.
 *
 * A packet forwarded through the guest has lost its socket (ip_rcv orphans it), so it would
 * leave as the agent's. Containers' traffic is told apart where it enters: a veth's end, the
 * bridge or any other virtual device of the initial namespace (class 2) still carries the
 * sender's socket at tcx ingress, and the ingress program stamps skb->tc_index when that socket
 * is not an agent's. Only tc and BPF write tc_index; tc is refused, BPF is signed.
 *
 * What is left to get around it is refused too: a packet socket's qdisc bypass and AF_XDP, which
 * send without passing tcx; a socket's chown, which rewrites the uid the program reads; and the
 * sysfs files that make the uplink a new device, which runs no program until reconcile.
 *
 * An agent cannot have root's container daemons send for it either: a connect from an agent's
 * uid to dockerd's, containerd's or buildkitd's socket is refused (spin-stack/spin#1911). Those
 * daemons run what they are asked to as root, so a container an agent started through them would
 * leave as root's.
 *
 * The agent range and DSCP 21 are spin's agentname and netaddr.AgentDSCP. spin's agentname test
 * reads the three defines below out of this file (package seal's Source) and fails when they are
 * not spin's (spin-stack/spin#1913).
 */
#include "vmlinux.h"
#include <bpf/bpf_core_read.h>
#include <bpf/bpf_endian.h>
#include <bpf/bpf_helpers.h>
#include <bpf/bpf_tracing.h>

#define AGENT_UID_FIRST 61000
#define AGENT_UID_LAST 61999
#define AGENT_DSCP 21
#define ENTRY_STAMP 0x5ea1

#define ETH_HLEN 14
#define ETH_P_IP 0x0800
#define ETH_P_ARP 0x0806
#define EPERM 1
#define AF_XDP 44
#define SOL_PACKET 263
#define PACKET_QDISC_BYPASS 20
#define NETLINK_ROUTE 0
#define NLMSG_HDRLEN 16

char _license[] SEC("license") = "Dual BSD/GPL";

extern void *bpf_cast_to_kern_ctx(void *obj) __ksym;

enum seal_refusal {
	REFUSED_TC,
	REFUSED_QDISC_BYPASS,
	REFUSED_XDP_SOCKET,
	REFUSED_SOCKET_CHOWN,
	REFUSED_DEVICE_REBIND,
	REFUSED_DAEMON_CONNECT,
	REFUSED_MAX,
};

struct {
	__uint(type, BPF_MAP_TYPE_ARRAY);
	__uint(max_entries, REFUSED_MAX);
	__type(key, __u32);
	__type(value, __u64);
} seal_refused SEC(".maps");

static __always_inline int refuse(enum seal_refusal why)
{
	__u32 key = why;
	__u64 *n = bpf_map_lookup_elem(&seal_refused, &key);

	if (n)
		__sync_fetch_and_add(n, 1);
	return -EPERM;
}

enum owner {
	OWNER_OTHER,
	OWNER_AGENT,
	OWNER_UNKNOWN,
};

/*
 * The socket's kernel uid, never bpf_get_socket_uid(): that maps the uid into the socket's
 * network namespace's user namespace, where an agent's uid can read as 0, and answers
 * overflowuid, a sysctl root sets, for a socket it cannot read.
 */
static __always_inline enum owner owner_of(struct sock *sk)
{
	__u8 state;
	__u32 uid;

	if (!sk)
		return OWNER_UNKNOWN;
	state = BPF_CORE_READ(sk, __sk_common.skc_state);
	if (state == TCP_NEW_SYN_RECV) {
		sk = BPF_CORE_READ(sk, __sk_common.skc_listener);
		if (!sk)
			return OWNER_UNKNOWN;
	} else if (state == TCP_TIME_WAIT) {
		return OWNER_UNKNOWN;
	}
	uid = BPF_CORE_READ(sk, sk_uid.val);
	if (uid >= AGENT_UID_FIRST && uid <= AGENT_UID_LAST)
		return OWNER_AGENT;
	return OWNER_OTHER;
}

static __always_inline struct sock *sender(struct __sk_buff *ctx)
{
	struct sk_buff *skb = bpf_cast_to_kern_ctx(ctx);

	return BPF_CORE_READ(skb, sk);
}

SEC("tcx/egress/8")
int spin_seal_uplink(struct __sk_buff *ctx)
{
	struct sock *sk = sender(ctx);
	enum owner who = owner_of(sk);
	struct ethhdr *eth;
	struct iphdr *ip;
	__u8 tos, want;
	__u16 old, new;

	/*
	 * The ethertype is read off the frame, never skb->protocol, which a packet socket sets
	 * apart from the bytes it sends. The kernel's own ARP has no socket; an agent's packet
	 * socket carries nothing but what can be marked.
	 */
	if (ctx->vlan_present)
		return TCX_DROP;
	if (bpf_skb_pull_data(ctx, ETH_HLEN + sizeof(*ip)))
		return TCX_DROP;
	eth = (void *)(long)ctx->data;
	ip = (void *)(eth + 1);
	if ((void *)(ip + 1) > (void *)(long)ctx->data_end)
		return TCX_DROP;
	if (eth->h_proto == bpf_htons(ETH_P_ARP))
		return who == OWNER_AGENT ? TCX_DROP : TCX_PASS;
	if (eth->h_proto != bpf_htons(ETH_P_IP) || ip->version != 4)
		return TCX_DROP;

	if (!sk && ctx->tc_index == ENTRY_STAMP)
		who = OWNER_OTHER;
	tos = ip->tos;
	if (who != OWNER_OTHER)
		want = (tos & 0x03) | (AGENT_DSCP << 2);
	else if (tos >> 2 == AGENT_DSCP)
		want = tos & 0x03;
	else
		want = tos;
	if (want == tos)
		return TCX_PASS;

	/*
	 * The header's first 16-bit word is the version/IHL byte over the TOS. Built from the bytes,
	 * not loaded through a __u16 pointer: the compiler may take that load to be untouched by the
	 * byte store between, and it did, so the checksum went out unchanged.
	 */
	old = bpf_htons((__u16)(*(__u8 *)ip) << 8 | tos);
	new = bpf_htons((__u16)(*(__u8 *)ip) << 8 | want);
	ip->tos = want;
	if (bpf_l3_csum_replace(ctx, ETH_HLEN + offsetof(struct iphdr, check), old, new, 2))
		return TCX_DROP;
	return TCX_PASS;
}

SEC("tcx/ingress/2")
int spin_seal_entry(struct __sk_buff *ctx)
{
	struct sock *sk = sender(ctx);

	/*
	 * TCX_PASS copies tc_classid into tc_index. A packet with no socket keeps what it entered
	 * with: a bridge's own ingress sees a container's packet after its port did, orphaned.
	 */
	if (!sk)
		ctx->tc_classid = ctx->tc_index;
	else
		ctx->tc_classid = owner_of(sk) == OWNER_OTHER ? ENTRY_STAMP : 0;
	return TCX_PASS;
}

static __always_inline bool tc_changes(__u16 type)
{
	switch (type) {
	case RTM_NEWQDISC:
	case RTM_DELQDISC:
	case RTM_NEWTCLASS:
	case RTM_DELTCLASS:
	case RTM_NEWTFILTER:
	case RTM_DELTFILTER:
	case RTM_NEWACTION:
	case RTM_DELACTION:
	case RTM_NEWCHAIN:
	case RTM_DELCHAIN:
		return true;
	}
	return false;
}

struct walk {
	unsigned char *data;
	__u32 len;
	__u32 off;
	bool tc;
};

/* netlink_rcv_skb's own walk: it stops at a header shorter than a header or longer than the rest. */
static long walk_one(__u64 i, void *arg)
{
	struct walk *w = arg;
	struct nlmsghdr h;

	if (w->off + NLMSG_HDRLEN > w->len)
		return 1;
	if (bpf_probe_read_kernel(&h, sizeof(h), w->data + w->off)) {
		w->tc = true;
		return 1;
	}
	if (h.nlmsg_len < NLMSG_HDRLEN || h.nlmsg_len > w->len - w->off)
		return 1;
	if (tc_changes(h.nlmsg_type)) {
		w->tc = true;
		return 1;
	}
	w->off += (h.nlmsg_len + 3) & ~3U;
	return 0;
}

SEC("lsm/netlink_send")
int BPF_PROG(spin_seal_netlink_send, struct sock *sk, struct sk_buff *skb, int ret)
{
	struct walk w = {};

	if (ret)
		return ret;
	if (BPF_CORE_READ(sk, sk_protocol) != NETLINK_ROUTE)
		return 0;
	w.data = BPF_CORE_READ(skb, data);
	w.len = BPF_CORE_READ(skb, len);
	/* One step per header that fits: the walk sees every message rtnetlink would act on. */
	if (bpf_loop(w.len / NLMSG_HDRLEN + 1, walk_one, &w, 0) < 0)
		return refuse(REFUSED_TC);
	return w.tc ? refuse(REFUSED_TC) : 0;
}

SEC("lsm/socket_setsockopt")
int BPF_PROG(spin_seal_setsockopt, struct socket *sock, int level, int optname, int ret)
{
	if (ret)
		return ret;
	if (level == SOL_PACKET && optname == PACKET_QDISC_BYPASS)
		return refuse(REFUSED_QDISC_BYPASS);
	return 0;
}

SEC("lsm/socket_create")
int BPF_PROG(spin_seal_socket_create, int family, int type, int protocol, int kern, int ret)
{
	if (ret)
		return ret;
	if (family == AF_XDP && !kern)
		return refuse(REFUSED_XDP_SOCKET);
	return 0;
}

#define SOCKFS_MAGIC 0x534F434B
#define ATTR_UID (1 << 1)

/* sockfs_setattr writes the new owner into sk->sk_uid, the uid the uplink judges by. */
SEC("lsm/inode_setattr")
int BPF_PROG(spin_seal_inode_setattr, const struct mnt_idmap *idmap, struct dentry *dentry,
	     struct iattr *attr, int ret)
{
	if (ret)
		return ret;
	if (!(BPF_CORE_READ(attr, ia_valid) & ATTR_UID))
		return 0;
	if (BPF_CORE_READ(dentry, d_sb, s_magic) != SOCKFS_MAGIC)
		return 0;
	return refuse(REFUSED_SOCKET_CHOWN);
}

#define SYSFS_MAGIC 0x62656572
#define FMODE_WRITE 0x2
#define SYSFS_NAME_MAX 16

/*
 * A device unbound from its driver and bound again, or removed and found again by a rescan, is
 * a new net_device with no tcx chain until shirudo's reconcile attaches the seal to it: an agent's
 * packets leave unmarked meanwhile. These are the sysfs files that do it.
 */
static const char rebinds[][SYSFS_NAME_MAX] = {
	"bind", "unbind", "remove", "rescan", "new_id", "remove_id",
	"driver_override", "drivers_probe", "eject", "power",
};

static __always_inline bool same(const char *a, const char *b)
{
	for (int i = 0; i < SYSFS_NAME_MAX; i++) {
		if (a[i] != b[i])
			return false;
		if (!a[i])
			return true;
	}
	return true;
}

SEC("lsm/file_open")
int BPF_PROG(spin_seal_file_open, struct file *file, int ret)
{
	char name[SYSFS_NAME_MAX] = {};
	struct dentry *dentry;

	if (ret)
		return ret;
	if (!(BPF_CORE_READ(file, f_mode) & FMODE_WRITE))
		return 0;
	dentry = BPF_CORE_READ(file, f_path.dentry);
	if (BPF_CORE_READ(dentry, d_sb, s_magic) != SYSFS_MAGIC)
		return 0;
	if (bpf_probe_read_kernel_str(name, sizeof(name), BPF_CORE_READ(dentry, d_name.name)) < 0)
		return 0;
	for (int i = 0; i < sizeof(rebinds) / sizeof(rebinds[0]); i++)
		if (same(name, rebinds[i]))
			return refuse(REFUSED_DEVICE_REBIND);
	return 0;
}

#define UNIX_PATH_MAX 108
#define DAEMON_ADDR_MAX 24

/*
 * The addresses root's container daemons listen on: docker.socket's /run/docker.sock and the
 * image's containerd.socket's /run/containerd/containerd.sock, containerd's shims and dockerd's
 * own sockets under those directories, and buildkitd's. A daemon root starts with the /var/run
 * spelling binds that one, so both are here. An entry that ends in '/' is every address under it.
 *
 * Not every socket of root's: an agent still reaches the system bus, journald's stream socket and
 * systemd-resolved's, which glibc's nss-resolve asks for every name.
 */
static const char daemons[][DAEMON_ADDR_MAX] = {
	"/run/docker.sock", "/var/run/docker.sock",
	"/run/docker/", "/var/run/docker/",
	"/run/containerd/", "/var/run/containerd/",
	"/run/buildkit/", "/var/run/buildkit/",
};

static __always_inline bool listed(const char *addr, const char *entry)
{
	for (int i = 1; i < DAEMON_ADDR_MAX; i++) {
		if (!entry[i])
			return entry[i - 1] == '/' || !addr[i];
		if (addr[i] != entry[i])
			return false;
	}
	return false;
}

/*
 * Judged by the address the listener bound, never the path the agent opened: a hard link, a bind
 * mount or /proc/<pid>/fd/<n> reaches the same listener. An abstract address starts with a NUL
 * and is none of these. SOCK_SEQPACKET's connect runs this hook too. The uid is the kernel's
 * (bpf_get_current_uid_gid maps into the initial namespace), and the real one: a setuid program
 * an agent runs is still the agent's.
 */
SEC("lsm/unix_stream_connect")
int BPF_PROG(spin_seal_unix_stream_connect, struct sock *sock, struct sock *other,
	     struct sock *newsk, int ret)
{
	char addr[UNIX_PATH_MAX] = {};
	struct unix_address *bound;
	__u32 uid = bpf_get_current_uid_gid();

	if (ret)
		return ret;
	if (uid < AGENT_UID_FIRST || uid > AGENT_UID_LAST)
		return 0;
	bound = BPF_CORE_READ((struct unix_sock *)other, addr);
	if (!bound)
		return 0;
	if (bpf_probe_read_kernel_str(addr, sizeof(addr),
				      (const char *)bound->name + offsetof(struct sockaddr_un, sun_path)) < 0)
		return refuse(REFUSED_DAEMON_CONNECT);
	if (addr[0] != '/')
		return 0;
	for (int i = 0; i < sizeof(daemons) / sizeof(daemons[0]); i++)
		if (listed(addr, daemons[i]))
			return refuse(REFUSED_DAEMON_CONNECT);
	return 0;
}
