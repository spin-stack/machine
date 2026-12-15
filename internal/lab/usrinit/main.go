// SPDX-License-Identifier: Apache-2.0

// usrinit is the shirudo initrd's /init when its /usr is an EROFS image on a read-only disk (#1067,
// an experiment): it mounts the disk of serial "usr" on /usr and executes the initrd's systemd. The
// root stays the kernel's initramfs, which shirudo's init asks of an initrd.
package main

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"time"
)

func main() {
	if err := mountUsr(); err != nil {
		fmt.Fprintln(os.Stderr, "usrinit:", err)
		os.Exit(1)
	}
	err := syscall.Exec("/usr/lib/systemd/systemd", os.Args, os.Environ())
	fmt.Fprintln(os.Stderr, "usrinit: exec systemd:", err)
	os.Exit(1)
}

func mountUsr() error {
	for _, m := range []struct {
		fs, at, data string
		flags        uintptr
	}{
		{"sysfs", "/sys", "", syscall.MS_NOSUID | syscall.MS_NODEV | syscall.MS_NOEXEC},
		{"devtmpfs", "/dev", "mode=0755", syscall.MS_NOSUID},
	} {
		if err := syscall.Mount(m.fs, m.at, m.fs, m.flags, m.data); err != nil && err != syscall.EBUSY {
			return fmt.Errorf("mounting %s: %w", m.at, err)
		}
	}
	deadline := time.Now().Add(5 * time.Second)
	for {
		dev, err := usrDisk()
		if err == nil {
			if err := syscall.Mount(dev, "/usr", "erofs", syscall.MS_RDONLY|syscall.MS_NODEV, ""); err != nil {
				return fmt.Errorf("mounting %s on /usr: %w", dev, err)
			}
			return nil
		}
		if time.Now().After(deadline) {
			return err
		}
		time.Sleep(time.Millisecond)
	}
}

func usrDisk() (string, error) {
	serials, _ := filepath.Glob("/sys/block/vd*/serial")
	for _, p := range serials {
		if b, err := os.ReadFile(p); err == nil && strings.TrimSpace(string(b)) == "usr" {
			return "/dev/" + filepath.Base(filepath.Dir(p)), nil
		}
	}
	return "", fmt.Errorf("no disk of serial usr among %v", serials)
}
