// SPDX-License-Identifier: Apache-2.0

package lab

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
)

// erofsInitrdName is the edit a tree carries to boot its shirudo machine's initrd with its /usr as
// an uncompressed EROFS image on a read-only disk (#1067, an experiment): the kernel unpacks an
// archive of the rest and a static /init (usrinit), which mounts the disk on /usr and executes the
// initrd's systemd, and the boot reads /usr's pages as it touches them.
const erofsInitrdName = "erofs-initrd"

func erofsTree(t *Tree) bool {
	return slices.ContainsFunc(t.Manifest.Edits, func(e NamedEdit) bool { return e.Name == erofsInitrdName })
}

// usrInit is where the tree at dir keeps the initrd's /init the edit built.
func usrInit(dir string) string { return filepath.Join(dir, erofsInitrdName, "usrinit") }

// buildUsrInit builds usrinit from the checkout, static, into the tree at dir.
func buildUsrInit(checkout, dir string) error {
	cmd := exec.Command("go", "build", "-trimpath", "-ldflags=-s -w", "-o", usrInit(dir), "./internal/lab/usrinit")
	cmd.Dir = checkout
	cmd.Env = append(os.Environ(), "CGO_ENABLED=0")
	if out, err := cmd.CombinedOutput(); err != nil {
		return fmt.Errorf("building usrinit: %w: %s", err, out)
	}
	return nil
}

// erofsInitrd splits the zstd cpio at initrd into initrd.usr, an uncompressed EROFS image of its
// /usr, and initrd itself, an uncompressed archive of the rest with init as /init. Device nodes are
// left out (an unprivileged cpio cannot make them): the kernel's own archive has /dev/console, and
// init mounts devtmpfs.
func erofsInitrd(initrd, init, scratch string) error {
	tree, err := os.MkdirTemp(scratch, "erofs")
	if err != nil {
		return err
	}
	defer func() { _ = os.RemoveAll(tree) }()
	unpack := fmt.Sprintf("zstd -dc %q | (cd %q && cpio -idm --quiet 2>/dev/null || true)", initrd, tree)
	if err := run("sh", "-c", unpack); err != nil {
		return err
	}
	if t, err := os.Readlink(filepath.Join(tree, "init")); err != nil || t != "usr/lib/systemd/systemd" {
		return fmt.Errorf("the initrd's /init is not systemd: %q, %v", t, err)
	}
	if err := run("mkfs.erofs", "--quiet", "--all-root", "-T0", "-U00000000-0000-0000-0000-000000000000", initrd+".usr", filepath.Join(tree, "usr")); err != nil {
		return err
	}
	if err := os.RemoveAll(filepath.Join(tree, "usr")); err != nil {
		return err
	}
	if err := os.Mkdir(filepath.Join(tree, "usr"), 0o755); err != nil {
		return err
	}
	if err := os.Remove(filepath.Join(tree, "init")); err != nil {
		return err
	}
	if err := replace(init, filepath.Join(tree, "init"), 0o755); err != nil {
		return err
	}
	pack := fmt.Sprintf("cd %q && find . -mindepth 1 | LC_ALL=C sort | cpio -o -H newc -R 0:0 2>/dev/null > %q", tree, initrd+".cpio")
	if err := run("sh", "-c", pack); err != nil {
		return err
	}
	return os.Rename(initrd+".cpio", initrd)
}
