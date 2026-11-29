// SPDX-License-Identifier: Apache-2.0

// vminitshirudo is PID 1 of an initrd shaped as spin's (vminitd's: no systemd, no udev, no
// dracut, the root mounted by init itself), which runs shirudo's init before it hands the machine
// to the root's systemd (spin-stack/spin#1708). shirudo_vminit_test.go builds it.
//
// It does what spin's initrd has to do for shirudo: /etc/initrd-release in the initrd, the root
// at /sysroot and writable, `shirudo init` with no memlock limit and the kernel's own keyring
// session, and /run carried across the switch with what init left in it. Then it empties the
// initramfs, whose pages a switch by hand otherwise keeps for the machine's life, and switches.
package main

import (
	"bufio"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"time"
)

const sysroot = "/sysroot"

func main() {
	if err := run(); err != nil {
		say("failed: %v", err)
	}
	// PID 1 returning panics the kernel; a test reads the console and kills the machine.
	select {}
}

func run() error {
	for _, m := range []struct{ src, dir, fs, data string }{
		{"proc", "/proc", "proc", ""},
		{"sysfs", "/sys", "sysfs", ""},
		{"devtmpfs", "/dev", "devtmpfs", ""},
		{"tmpfs", "/run", "tmpfs", "mode=0755,size=20%,nr_inodes=800k"},
		{"securityfs", "/sys/kernel/security", "securityfs", ""},
	} {
		_ = os.MkdirAll(m.dir, 0o755)
		if err := syscall.Mount(m.src, m.dir, m.fs, syscall.MS_NOSUID, m.data); err != nil {
			return fmt.Errorf("mounting %s: %w", m.dir, err)
		}
	}
	if c, err := os.OpenFile("/dev/console", os.O_RDWR, 0); err == nil {
		for fd := 0; fd < 3; fd++ {
			_ = syscall.Dup2(int(c.Fd()), fd)
		}
	}
	say("start %s", meminfo())

	dev, err := waitFor("/dev/vda", 10*time.Second)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(sysroot, 0o755); err != nil {
		return err
	}
	if err := syscall.Mount(dev, sysroot, "ext4", 0, ""); err != nil {
		return fmt.Errorf("mounting %s at %s: %w", dev, sysroot, err)
	}

	inf := syscall.Rlimit{Cur: ^uint64(0), Max: ^uint64(0)}
	if err := syscall.Setrlimit(8 /* RLIMIT_MEMLOCK */, &inf); err != nil {
		return fmt.Errorf("memlock: %w", err)
	}
	start := uptime()
	init := exec.Command("/usr/bin/shirudo", "init")
	init.Stdout, init.Stderr = os.Stdout, os.Stderr
	err = init.Run()
	say("shirudo-init exit=%v started=%s ended=%s %s", exitOf(err), start, uptime(), meminfo())
	if err != nil {
		return fmt.Errorf("shirudo init: %w", err)
	}

	if ents, err := os.ReadDir("/run/shirudo"); err == nil {
		var names []string
		for _, e := range ents {
			names = append(names, e.Name())
		}
		say("/run/shirudo holds %v", names)
	}

	freed, err := emptyInitramfs()
	if err != nil {
		return err
	}
	say("initramfs emptied of %d bytes %s", freed, meminfo())

	for _, m := range []string{"/run", "/dev", "/proc", "/sys"} {
		if err := syscall.Mount(m, sysroot+m, "", syscall.MS_MOVE, ""); err != nil {
			return fmt.Errorf("moving %s: %w", m, err)
		}
	}
	if err := syscall.Chdir(sysroot); err != nil {
		return err
	}
	if err := syscall.Mount(".", "/", "", syscall.MS_MOVE, ""); err != nil {
		return fmt.Errorf("moving the root over /: %w", err)
	}
	if err := syscall.Chroot("."); err != nil {
		return err
	}
	if err := syscall.Chdir("/"); err != nil {
		return err
	}
	say("handoff at %s", uptime())
	return syscall.Exec("/sbin/init", []string{"/sbin/init"}, os.Environ())
}

// emptyInitramfs removes what the initramfs holds but the mount points on it, as switch_root
// does: what stays under the moved root stays in memory, unreachable.
func emptyInitramfs() (int64, error) {
	var root syscall.Stat_t
	if err := syscall.Lstat("/", &root); err != nil {
		return 0, err
	}
	var freed int64
	var dirs []string
	err := filepath.WalkDir("/", func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		var st syscall.Stat_t
		if syscall.Lstat(p, &st) != nil {
			return nil
		}
		if st.Dev != root.Dev {
			return fs.SkipDir
		}
		if p == "/" {
			return nil
		}
		if d.IsDir() {
			dirs = append(dirs, p)
			return nil
		}
		if d.Type().IsRegular() {
			freed += st.Size
		}
		return os.Remove(p)
	})
	for i := len(dirs) - 1; i >= 0; i-- {
		_ = syscall.Rmdir(dirs[i]) // a mount point or a directory above one stays
	}
	return freed, err
}

func waitFor(path string, d time.Duration) (string, error) {
	end := time.Now().Add(d)
	for {
		if _, err := os.Stat(path); err == nil {
			return path, nil
		}
		if time.Now().After(end) {
			return "", fmt.Errorf("no %s after %s", path, d)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

func exitOf(err error) string {
	var ee *exec.ExitError
	if errors.As(err, &ee) {
		return fmt.Sprint(ee.ExitCode())
	}
	if err != nil {
		return err.Error()
	}
	return "0"
}

func uptime() string {
	b, _ := os.ReadFile("/proc/uptime")
	return strings.Fields(string(b) + " ?")[0]
}

func meminfo() string {
	f, err := os.Open("/proc/meminfo")
	if err != nil {
		return ""
	}
	defer f.Close()
	var out []string
	s := bufio.NewScanner(f)
	for s.Scan() {
		k, v, _ := strings.Cut(s.Text(), ":")
		switch k {
		case "MemTotal", "MemFree", "MemAvailable", "Shmem":
			out = append(out, k+"="+strings.Fields(v)[0]+"k")
		}
	}
	return strings.Join(out, " ")
}

func say(format string, a ...any) {
	fmt.Printf("VMINIT "+format+"\n", a...)
}
