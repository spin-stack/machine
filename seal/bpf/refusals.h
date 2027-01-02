/* SPDX-License-Identifier: GPL-2.0 OR BSD-2-Clause */
/*
 * How a upatch of this repository keeps what it refused: one entry for each reason and caller, with
 * how many times and the first and the last, since the upatch was loaded. `shirudo upatch get <name>
 * --json --show-full` prints the maps without a decoder and takes nothing out of them.
 *
 * A key is a struct of an enum, whose enumerator is the reason's name, and the caller's kernel uid.
 */
#ifndef SPIN_REFUSALS_H
#define SPIN_REFUSALS_H

#include "vmlinux.h"
#include <bpf/bpf_helpers.h>

/* The times are bpf_ktime_get_boot_ns's: since the boot, with what the guest slept. */
struct refusal {
	__u64 count;
	__u64 first_ns;
	__u64 last_ns;
};

#define REFUSALS(name, caller)				\
	struct {					\
		__uint(type, BPF_MAP_TYPE_HASH);	\
		__uint(max_entries, 1024);		\
		__type(key, caller);			\
		__type(value, struct refusal);		\
	} name SEC(".maps")

static __always_inline void count_one(void *totals, __u32 key)
{
	__u64 *n = bpf_map_lookup_elem(totals, &key);

	if (n)
		__sync_fetch_and_add(n, 1);
}

/* Counts one refusal under caller, a key of refusals. False when refusals is full without it. */
static __always_inline bool note_refusal(void *refusals, const void *caller)
{
	__u64 now = bpf_ktime_get_boot_ns();
	struct refusal first = { .count = 1, .first_ns = now, .last_ns = now };
	struct refusal *r = bpf_map_lookup_elem(refusals, caller);

	if (!r) {
		if (!bpf_map_update_elem(refusals, caller, &first, BPF_NOEXIST))
			return true;
		/* Full, or another CPU put it there first. */
		r = bpf_map_lookup_elem(refusals, caller);
		if (!r)
			return false;
	}
	__sync_fetch_and_add(&r->count, 1);
	r->last_ns = now;
	return true;
}

#endif
