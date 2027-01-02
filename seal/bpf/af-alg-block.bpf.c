// SPDX-License-Identifier: GPL-2.0 OR BSD-2-Clause
/*
 * Refuses every AF_ALG socket, which takes the kernel's crypto algorithms out of a program's reach,
 * and with them algif_aead's CVE-2026-31431. Built with -DOBSERVE it refuses none and counts the same
 * attempts: what an installation loads to see who would be refused before it refuses them. The two
 * are two upatches, signed apart, and not one with a switch: root may load whatever the installation
 * signed, and nothing it signed may turn a refusal off. With both loaded the socket is refused.
 */
#include "vmlinux.h"
#include <bpf/bpf_helpers.h>
#include <bpf/bpf_tracing.h>
#include "refusals.h"

#define AF_ALG 38
#define EPERM 1

char _license[] SEC("license") = "Dual BSD/GPL";

#ifdef OBSERVE
#include "observer.h"
UPATCH_ONLY_OBSERVES;
#define ANSWER 0
#else
#define ANSWER -EPERM
#endif

enum reason {
	AF_ALG_SOCKET,
};

struct reason_caller {
	enum reason reason;
	__u32 uid;
};

REFUSALS(refusals, struct reason_caller);

/* The attempts that found refusals full. */
struct {
	__uint(type, BPF_MAP_TYPE_ARRAY);
	__uint(max_entries, 1);
	__type(key, __u32);
	__type(value, __u64);
} refusals_lost SEC(".maps");

SEC("lsm/socket_create")
int BPF_PROG(af_alg_block, int family, int type, int protocol, int kern)
{
	struct reason_caller caller = { .reason = AF_ALG_SOCKET, .uid = bpf_get_current_uid_gid() };

	if (family != AF_ALG)
		return 0;
	if (!note_refusal(&refusals, &caller))
		count_one(&refusals_lost, 0);
	return ANSWER;
}
