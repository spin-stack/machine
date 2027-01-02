// SPDX-License-Identifier: Apache-2.0

// Package seal is the seal of a shirudo workspace, the source of the signed upatch spin-seal, held
// against the guest's root. It has two halves: the egress seal, which keeps an agent's packets
// marked (spin-stack/spin#1901), and spin's guard, which refuses an agent the kernel's escape hatches
// and everyone, root included, an attach to spin's supervisor (spin-stack/spin#1876). It is exported
// so that spin reads what it compiles in, the agent uid range and DSCP, the supervisor's path and
// the guard's hooks, and fails a test when they are not spin's own (spin-stack/spin#1913), and so
// that what an installation signs is the source that test read. machine's operator signs it for
// boot:shirudo (internal/shirudo). The source is in bpf/: Go refuses a C file in a package's own
// directory.
package seal

import _ "embed"

// Source is bpf/seal.bpf.c, as `shirudo build` takes it with Refusals beside it.
//
//go:embed bpf/seal.bpf.c
var Source []byte

// Refusals is bpf/refusals.h, which Source and AFALGBlock include from their own directory: the maps
// that keep what a upatch refused, by reason and caller.
//
//go:embed bpf/refusals.h
var Refusals []byte

// AFALGBlock is bpf/af-alg-block.bpf.c, the source of the upatches af-alg-block, which refuses every
// AF_ALG socket, and, compiled with -DOBSERVE, af-alg-block-observe, which only counts them.
//
//go:embed bpf/af-alg-block.bpf.c
var AFALGBlock []byte
