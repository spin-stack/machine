// SPDX-License-Identifier: Apache-2.0

package release

import (
	"crypto/sha512"
	"fmt"
	"io"
	"os"

	"github.com/spin-stack/go-tools/sigcheck"
)

// SignedBy holds a signature to workflow at ref, with an ECDSA P-384 key, under go-tools' pinned
// trust root (sigcheck). That root is embedded in go-tools: one that does not load refuses every
// signature, saying why.
func SignedBy(workflow, ref string) sigcheck.Checker {
	p, err := sigcheck.Workflows(ref, workflow)
	if err != nil {
		return refusal{err}
	}
	return p
}

type refusal struct{ err error }

func (r refusal) Check([]byte, [sha512.Size384]byte) error { return r.err }

// FileSHA384 is the SHA-384 of the file at path: the digest a P-384 signature is made over, and the
// one an attestation's subject names.
func FileSHA384(path string) ([sha512.Size384]byte, error) {
	f, err := os.Open(path) //nolint:gosec // a file of a release
	if err != nil {
		return [sha512.Size384]byte{}, fmt.Errorf("hashing %s: %w", path, err)
	}
	defer func() { _ = f.Close() }() // read only
	h := sha512.New384()
	if _, err := io.Copy(h, f); err != nil {
		return [sha512.Size384]byte{}, fmt.Errorf("hashing %s: %w", path, err)
	}
	return [sha512.Size384]byte(h.Sum(nil)), nil
}
