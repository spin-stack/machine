// SPDX-License-Identifier: Apache-2.0

// Package seal is spin's egress seal, the source of the signed shirudo upatch that keeps an agent's
// packets marked against the guest's root (spin-stack/spin#1901). It is exported so that spin reads
// the agent uid range and DSCP it compiles in, and fails a test when they are not spin's own
// (spin-stack/spin#1913), and so that what an installation signs is the source that test read.
// machine's operator signs it for boot:shirudo (internal/shirudo). The source is in bpf/: Go
// refuses a C file in a package's own directory.
package seal

import _ "embed"

// Source is bpf/seal.bpf.c, as `shirudo build` takes it.
//
//go:embed bpf/seal.bpf.c
var Source []byte
