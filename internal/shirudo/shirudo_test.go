// SPDX-License-Identifier: Apache-2.0

package shirudo

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/spin-stack/machine/internal/build"
)

// A release makes a shirudo machine when it ships shirudo and its operator half; one without
// either says which it lacks.
func TestAReleaseMakesAShirudoMachineOnlyWithShirudoAndItsOperatorHalf(t *testing.T) {
	out := t.TempDir()
	put := func(p string) {
		t.Helper()
		if err := os.MkdirAll(filepath.Dir(filepath.Join(out, p)), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(out, p), nil, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := CanMake(out); err == nil || !strings.Contains(err.Error(), "the release ships no shirudo") {
		t.Errorf("a release with neither: %v", err)
	}
	put(build.ShirudoBinary)
	if err := CanMake(out); err == nil || !strings.Contains(err.Error(), "no operator half for its shirudo (shirudo-operator, its second tarball)") {
		t.Errorf("a release without its second tarball: %v", err)
	}
	put(filepath.Join(build.ShirudoOperator, "install"))
	if err := CanMake(out); err != nil {
		t.Errorf("a release with both: %v", err)
	}
}
