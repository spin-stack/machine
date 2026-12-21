// SPDX-License-Identifier: Apache-2.0

package boot_test

import (
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"github.com/spin-stack/machine/machine"
)

// A disk torn in the middle of an online grow mounts, grows to its whole size and holds what it
// says is free (kernel/patches/0040, #1237). spin meets one when it clones a snapshot of a
// workspace that was still growing, and after a machine that stopped in a grow. Without the patch
// the next grow of a torn disk hits a BUG in fs/ext4/resize.c, the same disk used without a grow
// holds no more than it did before it grew, and one whose superblock went home ahead of its group
// descriptors does not mount. A grow torn at its last commit leaves a disk the mount cannot tell
// from one torn earlier, with nothing left to grow: "used" is that disk. Each tear stops the grow
// on its way, as stopping it after its last commit races the flush that ends the ioctl. One guest
// each, since the BUG leaves a filesystem nothing can unmount.
func TestADiskTornInAGrowGrowsAgain(t *testing.T) {
	if os.Getenv("SPIN_TORN_GROW_TEST") != "1" {
		t.Skip("set SPIN_TORN_GROW_TEST=1 to grow a torn disk in a guest of a built release")
	}
	out := releaseTree(t)
	rel, err := machine.OpenRelease(out)
	if err != nil {
		t.Fatal(err)
	}
	base, err := rel.Rootfs()
	if err != nil {
		t.Fatal(err)
	}
	tool := filepath.Join(t.TempDir(), "torn-grow")
	build := exec.Command("go", "build", "-o", tool, "./testdata/torn-grow")
	build.Env = append(os.Environ(), "CGO_ENABLED=0", "GOOS=linux", "GOARCH=amd64")
	if b, err := build.CombinedOutput(); err != nil {
		t.Fatalf("building torn-grow: %v: %s", err, b)
	}
	torn, err := os.ReadFile(tool)
	if err != nil {
		t.Fatal(err)
	}
	for _, state := range []string{"middle", "used", "superblock"} {
		t.Run(state, func(t *testing.T) {
			disk := filepath.Join(t.TempDir(), "torn.raw")
			must(t, os.WriteFile(disk, nil, 0o600))
			// Sparse, and large enough that its grow takes longer than the commit that stops it.
			must(t, os.Truncate(disk, 32<<30))
			root := newRawRoot(t, out, base)
			must(t, root.Write("/torn-grow", torn))
			must(t, root.Edit("sif /torn-grow mode 0100755"))
			oneshotAtBoot(t, root, "torn-grow-check", "Environment=TORN="+state)
			t.Log(checkGuest(t, rel, root, "TORN_GROW_CHECK_OK", "TORN_GROW_CHECK_FAILED",
				func(*machine.Spec) {}, func(*machine.QEMU, string) {},
				machine.DiskPath{Serial: "torn", Path: disk, Format: "raw"}))
		})
	}
}
