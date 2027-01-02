// SPDX-License-Identifier: GPL-2.0 OR BSD-2-Clause
/*
 * The seal of a shirudo workspace, one signed upatch held against the guest's root: spin's egress
 * seal (spin-stack/spin#1901), first below, and spin's guard (spin-stack/spin#1876). One object, so
 * that neither loads, upgrades or goes without the other, and shirudo unloads it only by a
 * directive signed for its payload.
 *
 * The host lets an IPv4 packet with DSCP 21 reach only what its egress proxy stands in for. On
 * the uplink, the virtio-net device (class 8), this program decides every IPv4 packet's DSCP
 * itself: 21 when the socket that built it belongs to an agent (uid 61000-61183) or when no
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
 * The guard is spin's own (internal/guest/guard), here because shirudo loads nothing unsigned.
 * It takes from an agent what reaches past the workspace's walls:
 *
 *   - an AF_VSOCK socket, which reaches the host's own channels to the machine, and an AF_PACKET
 *     one, which sends frames it wrote whole and reads an interface's;
 *   - TIOCSTI and TIOCLINUX, which put bytes in a terminal's input for whoever reads it to run;
 *   - perf_event_open, whose events watch other tasks and the kernel;
 *   - io_uring, whose operations no seccomp filter sees.
 *
 * And nobody, root included, attaches to spin's supervisor, which holds the workspace's
 * credentials: no ptrace, no /proc/<pid>/mem, no process_vm_readv. It is a process of root's whose
 * parent is init, run from SUPERVISOR_DIR/SUPERVISOR_NAME at the root of a read-only file system,
 * which is where spin's supervisor extension has it. Root's own build of that name, on a file
 * system it can write, is not it. Its threads are it, and so is what it forked, until that execs.
 * It is judged when someone attaches, from the target, so nothing marks it at exec. A tracer stays
 * attached through an exec, and no hook is asked about it again, so a traced process is refused the
 * exec that would make it the supervisor: a supervisor runs untraced or not at all. A process that
 * meets the rule without being spin's gains only those refusals.
 *
 * Each refusal is counted, the seal's by reason and the guard's by hook, and again for each kernel uid
 * refused, with its first and last time (refusals.h): spin reads the maps with `shirudo upatch get
 * spin-seal --json --show-full` and quarantines the workspace for the guard's.
 *
 * The agent range and DSCP 21 are spin's agentname and netaddr.AgentDSCP. spin's agentname test
 * reads the three defines below out of this file (package seal's Source) and fails when they are
 * not spin's (spin-stack/spin#1913); spin's guard test reads the supervisor's two and enum
 * guard_hook the same way.
 */
#include "vmlinux.h"
#include <bpf/bpf_core_read.h>
#include <bpf/bpf_endian.h>
#include <bpf/bpf_helpers.h>
#include <bpf/bpf_tracing.h>
#include "refusals.h"

#define AGENT_UID_FIRST 61000
#define AGENT_UID_LAST 61183
#define AGENT_DSCP 21
#define SUPERVISOR_DIR "bin"
#define SUPERVISOR_NAME "spin-supervisor"
#define ENTRY_STAMP 0x5ea1

#define ETH_HLEN 14
#define ETH_P_IP 0x0800
#define ETH_P_ARP 0x0806
#define EPERM 1
#define AF_PACKET 17
#define AF_VSOCK 40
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

struct seal_caller {
	enum seal_refusal reason;
	__u32 uid;
};

/* What found this full, or guard_refusals, is in the total above it and in no caller's count. */
REFUSALS(seal_refusals, struct seal_caller);

static __always_inline int refuse(enum seal_refusal why)
{
	struct seal_caller caller = { .reason = why, .uid = bpf_get_current_uid_gid() };

	count_one(&seal_refused, why);
	note_refusal(&seal_refusals, &caller);
	return -EPERM;
}

/*
 * The order is spin's guard.Hooks: the unsigned guardian's denial id minus one. An attach refused
 * at the supervisor's exec counts under GUARD_PTRACE_ACCESS_CHECK, as one refused after it does.
 */
enum guard_hook {
	GUARD_SOCKET_CREATE,
	GUARD_URING_ALLOWED,
	GUARD_PERF_EVENT_OPEN,
	GUARD_FILE_IOCTL,
	GUARD_PTRACE_ACCESS_CHECK,
	GUARD_HOOKS,
};

/* Keyed by enum guard_hook as a __u32: an array's key is a 32-bit integer to the kernel. */
struct {
	__uint(type, BPF_MAP_TYPE_ARRAY);
	__uint(max_entries, GUARD_HOOKS);
	__type(key, __u32);
	__type(value, __u64);
} guard_refused SEC(".maps");

struct guard_caller {
	enum guard_hook hook;
	__u32 uid;
};

REFUSALS(guard_refusals, struct guard_caller);

static __always_inline void guard_count(enum guard_hook hook)
{
	struct guard_caller caller = { .hook = hook, .uid = bpf_get_current_uid_gid() };

	count_one(&guard_refused, hook);
	note_refusal(&guard_refusals, &caller);
}

static __always_inline int guard_refuse(enum guard_hook hook)
{
	guard_count(hook);
	return -EPERM;
}

/*
 * The caller's kernel uid, which bpf_get_current_uid_gid maps into the initial namespace, so an
 * agent root in a user namespace of its own is still an agent; and the real one, so a setuid
 * program an agent runs is still the agent's.
 */
static __always_inline bool agent(void)
{
	__u32 uid = bpf_get_current_uid_gid();

	return uid >= AGENT_UID_FIRST && uid <= AGENT_UID_LAST;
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
	 * apart from the bytes it sends. The kernel's own ARP has no socket. An agent's ARP is
	 * dropped, though the guard refuses an agent the packet socket it would send one from.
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

/* The sockets the guard refuses an agent. AF_XDP is not one: the seal refuses it to everyone. */
static __always_inline bool guarded_socket(int family)
{
	return (family == AF_VSOCK || family == AF_PACKET) && agent();
}

/*
 * Whether the guard has counted the refusal a task is being given, for the fexit below, which takes it
 * back. Only a task the guard refused a socket has one. shirudo does not pin an obs_i_ map, so `upatch
 * get` leaves it out.
 */
struct {
	__uint(type, BPF_MAP_TYPE_TASK_STORAGE);
	__uint(map_flags, BPF_F_NO_PREALLOC);
	__type(key, int);
	__type(value, __u32);
} obs_i_counted SEC(".maps");

SEC("lsm/socket_create")
int BPF_PROG(spin_seal_socket_create, int family, int type, int protocol, int kern, int ret)
{
	__u32 *counted;

	if (ret)
		return ret;
	if (family == AF_XDP && !kern)
		return refuse(REFUSED_XDP_SOCKET);
	if (!guarded_socket(family))
		return 0;
	/* With no memory for it the fexit counts the refusal again: twice, never not at all. */
	counted = bpf_task_storage_get(&obs_i_counted, bpf_get_current_task_btf(), NULL,
				       BPF_LOCAL_STORAGE_GET_F_CREATE);
	if (counted)
		*counted = 1;
	return guard_refuse(GUARD_SOCKET_CREATE);
}

/*
 * The kernel runs the newest lsm program first and stops at the first refusal, so a upatch loaded after
 * the seal that refuses a guarded socket answers in the guard's place, and the program above is not
 * asked (spin-stack/machine#1262). An fexit runs after them all, and counts the refusals the guard did
 * not. It does not count the guard's own: the kernel skips a tracing program while it runs on that CPU,
 * which two tasks that take turns there bring about, and an lsm program it never skips. A skip loses
 * another upatch's refusal, or leaves the guard's mark, which hides that task's next one.
 */
SEC("fexit/bpf_lsm_socket_create")
int BPF_PROG(spin_seal_socket_created, int family, int type, int protocol, int kern, int ret)
{
	__u32 *counted;

	if (!ret || !guarded_socket(family))
		return 0;
	counted = bpf_task_storage_get(&obs_i_counted, bpf_get_current_task_btf(), NULL, 0);
	if (counted && *counted)
		*counted = 0;
	else
		guard_count(GUARD_SOCKET_CREATE);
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
 * and is none of these. SOCK_SEQPACKET's connect runs this hook too.
 */
SEC("lsm/unix_stream_connect")
int BPF_PROG(spin_seal_unix_stream_connect, struct sock *sock, struct sock *other,
	     struct sock *newsk, int ret)
{
	char addr[UNIX_PATH_MAX] = {};
	struct unix_address *bound;

	if (ret)
		return ret;
	if (!agent())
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

#define TIOCSTI 0x5412
#define TIOCLINUX 0x541C

SEC("lsm/file_ioctl")
int BPF_PROG(spin_seal_file_ioctl, struct file *file, unsigned int cmd, unsigned long arg, int ret)
{
	if (ret)
		return ret;
	if ((cmd == TIOCSTI || cmd == TIOCLINUX) && agent())
		return guard_refuse(GUARD_FILE_IOCTL);
	return 0;
}

SEC("lsm/perf_event_open")
int BPF_PROG(spin_seal_perf_event_open, int type, int ret)
{
	if (ret)
		return ret;
	return agent() ? guard_refuse(GUARD_PERF_EVENT_OPEN) : 0;
}

SEC("lsm/uring_allowed")
int BPF_PROG(spin_seal_uring_allowed, int ret)
{
	if (ret)
		return ret;
	return agent() ? guard_refuse(GUARD_URING_ALLOWED) : 0;
}

#define PTRACE_MODE_ATTACH 0x02
#define PF_FORKNOEXEC 0x00000040
#define SB_RDONLY 0x1
#define SUPERVISOR_NAME_MAX sizeof(SUPERVISOR_NAME)

/* Whether d's name is want: the length first, so that a longer name never matches its prefix. */
static __always_inline bool named(struct dentry *d, const char *want, __u32 len)
{
	char name[SUPERVISOR_NAME_MAX] = {};

	if (BPF_CORE_READ(d, d_name.len) != len)
		return false;
	if (bpf_probe_read_kernel(name, len, BPF_CORE_READ(d, d_name.name)))
		return false;
	for (__u32 i = 0; i < len; i++)
		if (name[i] != want[i])
			return false;
	return true;
}

/*
 * Whether t is the supervisor when file is its executable: t's real uid; its real parent's tgid, a
 * pid of the initial namespace, so 1 is init, which forks every unit's process; and where file is.
 * Read-only is the superblock's flag: a writable file system bind-mounted read-only keeps a
 * writable one.
 */
static __always_inline bool supervisor(struct task_struct *t, struct dentry *file)
{
	struct super_block *sb;
	struct dentry *dir;

	if (BPF_CORE_READ(t, real_cred, uid.val) != 0)
		return false;
	if (BPF_CORE_READ(t, real_parent, tgid) != 1)
		return false;
	if (!file)
		return false;
	sb = BPF_CORE_READ(file, d_sb);
	if (!(BPF_CORE_READ(sb, s_flags) & SB_RDONLY))
		return false;
	dir = BPF_CORE_READ(file, d_parent);
	if (BPF_CORE_READ(dir, d_parent) != BPF_CORE_READ(sb, s_root))
		return false;
	return named(file, SUPERVISOR_NAME, sizeof(SUPERVISOR_NAME) - 1) &&
	       named(dir, SUPERVISOR_DIR, sizeof(SUPERVISOR_DIR) - 1);
}

/* Whether the process t leads is the supervisor, by the file its memory has as its executable. */
static __always_inline bool is_supervisor(struct task_struct *t)
{
	return supervisor(t, BPF_CORE_READ(t, mm, exe_file, f_path.dentry));
}

/*
 * Only an attach reaches into the supervisor. The kernel asks this hook for reads too, readlink
 * of /proc/<pid>/exe and fields of /proc/<pid>/stat, and journald does the first for every stream
 * it is handed: refusing those would quarantine a machine that is only running. Any thread of
 * the supervisor is the supervisor: an attach to one reads and writes it all, so the rule reads
 * its group's leader. So is a child it forked that has not exec'd yet: it has the supervisor's
 * memory, the very same when it was cloned with CLONE_VM, as Go starts every command. Its parent is
 * asked about, one level up: Go clones each command from the supervisor itself.
 */
SEC("lsm/ptrace_access_check")
int BPF_PROG(spin_seal_ptrace_access_check, struct task_struct *child, unsigned int mode, int ret)
{
	struct task_struct *leader;

	if (ret)
		return ret;
	if (!(mode & PTRACE_MODE_ATTACH))
		return 0;
	leader = BPF_CORE_READ(child, group_leader);
	if (is_supervisor(leader))
		return guard_refuse(GUARD_PTRACE_ACCESS_CHECK);
	if (BPF_CORE_READ(leader, flags) & PF_FORKNOEXEC &&
	    is_supervisor(BPF_CORE_READ(leader, real_parent, group_leader)))
		return guard_refuse(GUARD_PTRACE_ACCESS_CHECK);
	return 0;
}

#define LSM_UNSAFE_PTRACE 2

/*
 * A process traced before its exec, seized, born to a tracer that follows init's forks or traced
 * by PTRACE_TRACEME, stays traced after it, and the hook above is not asked. bprm->unsafe says
 * whether it is, read with cred_guard_mutex held, which PTRACE_ATTACH and PTRACE_SEIZE take and the
 * exec keeps until the new executable is in place: an attach waits for it and is judged above.
 * What else reached the process before its exec reached the memory the exec replaces, a
 * /proc/<pid>/mem opened then included.
 *
 * This hook, not bprm_check_security, which runs for a script and again for its interpreter: it
 * runs once, for the file the new memory has as its executable, while the exec can still fail.
 */
SEC("lsm/bprm_creds_from_file")
int BPF_PROG(spin_seal_bprm_creds_from_file, struct linux_binprm *bprm, const struct file *from,
	     int ret)
{
	if (ret)
		return ret;
	if (!(BPF_CORE_READ(bprm, unsafe) & LSM_UNSAFE_PTRACE))
		return 0;
	if (supervisor(bpf_get_current_task_btf(), BPF_CORE_READ(bprm, file, f_path.dentry)))
		return guard_refuse(GUARD_PTRACE_ACCESS_CHECK);
	return 0;
}
