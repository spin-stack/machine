// SPDX-License-Identifier: Apache-2.0

package boot_test

import (
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"github.com/spin-stack/machine/internal/cpio"
)

// probeInitrd is SPIN_PROBE_INITRD when it names one, and otherwise the initrd of probeinit,
// built here, so the firmware probes run where nobody made a diagnostic initrd by hand, the lab
// runner included. The same one serves both sides of a comparison, so its own cost cancels out.
func probeInitrd(t *testing.T) string {
	t.Helper()
	if os.Getenv("SPIN_PROBE_INITRD") != "" {
		return envFile(t, "SPIN_PROBE_INITRD")
	}
	dir := t.TempDir()
	bin := filepath.Join(dir, "init")
	build := exec.Command("go", "build", "-trimpath", "-ldflags=-s -w", "-o", bin, "./probeinit")
	build.Env = append(os.Environ(), "CGO_ENABLED=0", "GOOS=linux", "GOARCH=amd64")
	if out, err := build.CombinedOutput(); err != nil {
		t.Fatalf("building probeinit: %v\n%s", err, out)
	}
	body, err := os.ReadFile(bin)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "probe.cpio")
	if err := os.WriteFile(path, cpio.Newc([]cpio.Entry{
		{Name: "dev", Mode: 0o040755},
		// Without it the kernel starts init with no console, and nothing it prints arrives.
		{Name: "dev/console", Mode: 0o020600, RdevMajor: 5, RdevMinor: 1},
		{Name: "proc", Mode: 0o040755},
		{Name: "init", Mode: 0o100755, Data: body},
	}), 0o644); err != nil {
		t.Fatal(err)
	}
	return path
}
