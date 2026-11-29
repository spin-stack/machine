// SPDX-License-Identifier: Apache-2.0

package boot_test

import (
	"cmp"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/spin-stack/machine/internal/rawroot"
)

func mustRun(t *testing.T, name string, args ...string) {
	t.Helper()
	if out, err := exec.Command(name, args...).CombinedOutput(); err != nil {
		t.Fatalf("%s %s: %v\n%s", name, strings.Join(args, " "), err, out)
	}
}

// newRawRoot is a raw copy of base, in a directory of the test's, for the test to edit.
func newRawRoot(t *testing.T, out, base string) *rawroot.Root {
	t.Helper()
	r, err := rawroot.New(out, base, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	return r
}

// must fails the test on err, from an edit of a guest's root.
func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

// releaseTree is _output, or SPIN_MACHINE_OUTPUT, without releaseDir's checks: a test that runs
// under TCG cannot ask for /dev/kvm.
func releaseTree(t *testing.T) string {
	t.Helper()
	out, err := filepath.Abs(cmp.Or(os.Getenv("SPIN_MACHINE_OUTPUT"), filepath.Join("..", "_output")))
	if err != nil {
		t.Fatalf("locating the release: %v", err)
	}
	return out
}

// releaseDir is the release tree the benchmarks boot: _output, or SPIN_MACHINE_OUTPUT - a tree
// laid out the same way, for measuring a kernel or an image built somewhere else without writing
// it over what `spin-machine-dev build` made.
func releaseDir(t *testing.T) string {
	t.Helper()
	out := releaseTree(t)
	for _, f := range []string{
		"bin/spin-machine", "bin/qemu-img", "kernel/vmlinux", "image/rootfs.qcow2",
	} {
		if _, err := os.Stat(filepath.Join(out, f)); err != nil {
			t.Skipf("no %s in %s — run: spin-machine-dev build", f, out)
		}
	}
	if _, err := os.Stat("/dev/kvm"); err != nil {
		t.Skip("no /dev/kvm: these numbers are only meaningful under KVM")
	}
	return out
}

func envInt(t *testing.T, name string, def int) int {
	t.Helper()
	v := os.Getenv(name)
	if v == "" {
		return def
	}
	var n int
	if _, err := fmt.Sscanf(v, "%d", &n); err != nil || n < 1 {
		t.Fatalf("%s=%q is not a positive number", name, v)
	}
	return n
}

func tail(b []byte, n int) string {
	if len(b) > n {
		b = b[len(b)-n:]
	}
	return string(b)
}
