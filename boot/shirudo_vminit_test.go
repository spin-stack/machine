// SPDX-License-Identifier: Apache-2.0

package boot_test

import (
	"context"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"testing"
	"time"

	"github.com/spin-stack/machine/internal/cpio"
	"github.com/spin-stack/machine/internal/shirudo"
	"github.com/spin-stack/machine/machine"
)

// shirudo's init from an initrd shaped as spin's (spin-stack/spin#1708): no systemd, the root
// mounted by init itself, the rootfs a tmpfs (no root= on the command line), at spin's base
// memory or SPIN_VMINIT_MB. The initrd is vminitshirudo, the release's guest/shirudo and the
// bootstrap settings and certificate the operator put in its own initrd, compressed as
// SPIN_VMINIT_COMPRESS says (lz4, spin's, by default).
//
//	SPIN_SHIRUDO_VMINIT_TEST=1   SPIN_SHIRUDO_WORK=<a kept Make> reuses one
func TestShirudoInitRunsFromAnInitrdShapedAsSpins(t *testing.T) {
	if os.Getenv("SPIN_SHIRUDO_VMINIT_TEST") != "1" {
		t.Skip("set SPIN_SHIRUDO_VMINIT_TEST=1")
	}
	out := releaseTree(t)
	rel, err := machine.OpenRelease(out)
	if err != nil {
		t.Fatal(err)
	}
	swtpm, err := rel.SWTPM()
	if err != nil {
		t.Fatal(err)
	}
	base, err := rel.Rootfs()
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Minute)
	defer cancel()
	workDir := os.Getenv("SPIN_SHIRUDO_WORK")
	var work shirudo.Work
	if workDir == "" {
		workDir = t.TempDir()
		var said string
		if work, said, err = shirudo.Make(ctx, out, workDir); err != nil {
			t.Fatal(err)
		}
		t.Log(said)
		if keep := os.Getenv("SPIN_SHIRUDO_KEEP"); keep != "" {
			mustRun(t, "cp", "-a", workDir+"/.", keep)
		}
	} else {
		work = shirudo.WorkAt(filepath.Join(workDir, "work"))
	}

	initrd := vminitInitrd(t, out, work.Initrd())
	r := newRawRoot(t, out, base)
	must(t, work.Install(r))
	must(t, r.Write("/shirudo-root.sh", []byte(shirudoRoot)))
	oneshotAtBoot(t, r, "shirudo-vminit-check", "")

	mb := 128
	if v := os.Getenv("SPIN_VMINIT_MB"); v != "" {
		if mb, err = strconv.Atoi(v); err != nil {
			t.Fatal(err)
		}
	}
	t.Log(checkGuest(t, rel, r, "SHIRUDO_CHECK_OK", "SHIRUDO_CHECK_FAILED", func(s *machine.Spec) {
		s.BootCPUs, s.MaxCPUs = 1, 16
		s.Memory = machine.Memory{BaseMB: mb, CeilingMB: 8192}
		s.Cmdline.Root, s.Cmdline.Init = "", ""
		s.Cmdline.Lockdown = machine.LockdownShirudo
		s.Initrd = initrd
		s.TPM = machine.TPM{SWTPM: swtpm, State: t.TempDir()}
		for path, digest := range map[string]*[32]byte{s.Kernel: &s.TPM.Kernel, s.Initrd: &s.TPM.Initrd} {
			if *digest, err = machine.FileSHA256(path); err != nil {
				t.Fatal(err)
			}
		}
	}, func(*machine.QEMU, string) {}))
}

// vminitInitrd is the initrd of vminitshirudo: the init, the release's shirudo, the operator's
// /etc/shirudo out of its systemd initrd at from, and /etc/initrd-release.
func vminitInitrd(t *testing.T, out, from string) string {
	t.Helper()
	dir := t.TempDir()
	bin := filepath.Join(dir, "init")
	build := exec.Command("go", "build", "-trimpath", "-ldflags=-s -w", "-o", bin, "./vminitshirudo")
	build.Env = append(os.Environ(), "CGO_ENABLED=0", "GOOS=linux", "GOARCH=amd64")
	if b, err := build.CombinedOutput(); err != nil {
		t.Fatalf("building vminitshirudo: %v\n%s", err, b)
	}
	x := filepath.Join(dir, "x")
	must(t, os.MkdirAll(x, 0o755))
	mustRun(t, "sh", "-c", "zstd -dc "+from+" | (cd "+x+" && cpio -id --quiet 'etc/shirudo/*' 'etc/shirudo')")
	read := func(p string) []byte {
		b, err := os.ReadFile(p)
		if err != nil {
			t.Fatal(err)
		}
		return b
	}
	entries := []cpio.Entry{}
	for _, d := range []string{"dev", "proc", "sys", "run", "sysroot", "etc", "usr", "usr/bin"} {
		entries = append(entries, cpio.Entry{Name: d, Mode: 0o040755})
	}
	entries = append(entries,
		cpio.Entry{Name: "dev/console", Mode: 0o020600, RdevMajor: 5, RdevMinor: 1},
		cpio.Entry{Name: "init", Mode: 0o100755, Data: read(bin)},
		cpio.Entry{Name: "usr/bin/shirudo", Mode: 0o100755, Data: read(filepath.Join(out, "guest", "shirudo"))},
		cpio.Entry{Name: "etc/initrd-release", Mode: 0o100644, Data: []byte("NAME=\"spin initrd (vminitd's shape)\"\n")},
	)
	must(t, filepath.WalkDir(filepath.Join(x, "etc", "shirudo"), func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(x, p)
		if d.IsDir() {
			entries = append(entries, cpio.Entry{Name: rel, Mode: 0o040755})
			return nil
		}
		entries = append(entries, cpio.Entry{Name: rel, Mode: 0o100600, Data: read(p)})
		return nil
	}))
	raw := filepath.Join(dir, "initrd.cpio")
	must(t, os.WriteFile(raw, cpio.Newc(entries), 0o644))
	img := filepath.Join(dir, "initrd.img")
	switch os.Getenv("SPIN_VMINIT_COMPRESS") {
	case "zstd":
		mustRun(t, "zstd", "-q", "-15", raw, "-o", img)
	case "none":
		mustRun(t, "cp", raw, img)
	default:
		mustRun(t, "lz4", "-q", "-l", "-9", raw, img)
	}
	if fi, err := os.Stat(img); err == nil {
		r, _ := os.Stat(raw)
		t.Logf("initrd: %d bytes unpacked, %d as booted", r.Size(), fi.Size())
	}
	return img
}
