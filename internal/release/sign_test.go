// SPDX-License-Identifier: Apache-2.0

package release

import (
	"crypto/sha512"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// A file's SHA-384 is its bytes', and a file that is not there, or cannot be read, has none.
func TestAFilesSumIsItsBytesAndOneThatCannotBeReadHasNone(t *testing.T) {
	path := filepath.Join(t.TempDir(), "f")
	if err := os.WriteFile(path, []byte("the release"), 0o600); err != nil {
		t.Fatal(err)
	}
	if sum, err := FileSHA384(path); err != nil || sum != sha512.Sum384([]byte("the release")) {
		t.Errorf("FileSHA384 = %x, %v", sum, err)
	}
	for _, path := range []string{filepath.Join(t.TempDir(), "absent"), t.TempDir()} {
		if _, err := FileSHA384(path); err == nil || !strings.Contains(err.Error(), "hashing "+path) {
			t.Errorf("FileSHA384(%s): %v", path, err)
		}
	}
}

// What a workflow signed is held to the root go-tools pins, and a bundle that is not one is refused
// by the policy itself, not by a root that failed to load.
func TestASignatureIsHeldToTheWorkflowUnderThePinnedRoot(t *testing.T) {
	err := SignedBy("https://github.com/spin-stack/machine/.github/workflows/release.yml", "refs/heads/main").Check([]byte("{}"), [sha512.Size384]byte{})
	if err == nil || !strings.Contains(err.Error(), "not a bundle") {
		t.Errorf("Check: %v", err)
	}
}
