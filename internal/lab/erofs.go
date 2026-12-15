// SPDX-License-Identifier: Apache-2.0

package lab

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
)

// erofsInitrdName is the edit a tree carries to boot its shirudo machine's initrd as an EROFS
// image on a read-only disk (#1067, an experiment), with `--boot --initrd-disk`.
const erofsInitrdName = "erofs-initrd"

func erofsTree(t *Tree) bool {
	return slices.ContainsFunc(t.Manifest.Edits, func(e NamedEdit) bool { return e.Name == erofsInitrdName })
}

// erofsInitrd replaces the zstd cpio at initrd with an uncompressed EROFS image of the same
// files. The kernel mounts it as its root and runs init= from it, so the paths a lab boot names
// as init= are links to the initrd's systemd; the image's systemd reads the same root=, so a
// drop-in points sysroot.mount back at the workspace's disk. Device nodes are left out:
// devtmpfs is mounted over /dev.
func erofsInitrd(initrd, scratch string) error {
	dir, err := os.MkdirTemp(scratch, "erofs")
	if err != nil {
		return err
	}
	defer func() { _ = os.RemoveAll(dir) }()
	unpack := fmt.Sprintf("zstd -dc %q | (cd %q && cpio -idm --quiet --no-absolute-filenames 2>/dev/null || true)", initrd, dir)
	if err := run("sh", "-c", unpack); err != nil {
		return err
	}
	if _, err := os.Stat(filepath.Join(dir, "etc/initrd-release")); err != nil {
		return fmt.Errorf("the initrd unpacked to no etc/initrd-release: %w", err)
	}
	files := map[string]string{
		"etc/systemd/system/sysroot.mount.d/50-erofs-initrd.conf": "[Mount]\nWhat=/dev/vda\nType=ext4\n",
	}
	for p, body := range files {
		if err := os.MkdirAll(filepath.Join(dir, filepath.Dir(p)), 0o755); err != nil {
			return err
		}
		if err := os.WriteFile(filepath.Join(dir, p), []byte(body), 0o644); err != nil {
			return err
		}
	}
	for _, p := range []string{"usr/sbin/init", "usr/local/sbin/spin-lab-handoff"} {
		_ = os.Remove(filepath.Join(dir, p))
		if err := os.MkdirAll(filepath.Join(dir, filepath.Dir(p)), 0o755); err != nil {
			return err
		}
		if err := os.Symlink("/usr/lib/systemd/systemd", filepath.Join(dir, p)); err != nil {
			return err
		}
	}
	img := initrd + ".erofs"
	if err := run("mkfs.erofs", "--quiet", "--all-root", "-T0", img, dir); err != nil {
		return err
	}
	return os.Rename(img, initrd)
}
