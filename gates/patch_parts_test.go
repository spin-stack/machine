// SPDX-License-Identifier: Apache-2.0

package gates_test

import (
	"io/fs"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/spin-stack/machine/internal/patched"
)

// Every patch is in the directory of the part it patches (patched.Parts), or among systemd's
// experiments: a patch anywhere else is applied, analysed and shipped by nothing, and nothing says so.
func TestEveryPatchIsWhereItsPartIsBuilt(t *testing.T) {
	dirs := []string{"image/systemd/experiments"}
	for _, p := range patched.Parts {
		dirs = append(dirs, filepath.Dir(p.Patches))
	}
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(root, path)
		if d.IsDir() && rel != "." && (strings.HasPrefix(d.Name(), ".") || strings.HasPrefix(d.Name(), "_")) {
			return filepath.SkipDir
		}
		if !d.IsDir() && strings.HasSuffix(path, ".patch") && !slices.Contains(dirs, filepath.Dir(rel)) {
			t.Errorf("%s: not in any part's patch directory, %v", rel, dirs)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}
