// SPDX-License-Identifier: Apache-2.0

package machine

import (
	"crypto/sha256"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"golang.org/x/sys/unix"
)

// settledAt is a now past every file a test writes, so its change time is not too new to keep.
var settledAt = time.Now().Add(time.Hour)

func measured(t *testing.T, content string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "vmlinux")
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func digestOf(t *testing.T, path string, now time.Time) FileDigest {
	t.Helper()
	d, err := DigestFile(path, WholeFile, now)
	if err != nil {
		t.Fatal(err)
	}
	return d
}

// A digest kept of a file is that file's until the file changes, whichever way it changes: each
// change moves a part of its identity. A rewrite of the same size whose times are set back is the
// one a cache keyed by the modification time missed (#1042).
func TestAKeptDigestIsTheFilesUntilTheFileChanges(t *testing.T) {
	for name, change := range map[string]func(t *testing.T, path string){
		"rewritten in place, the same size, its times set back": func(t *testing.T, path string) {
			st, err := os.Stat(path)
			if err != nil {
				t.Fatal(err)
			}
			time.Sleep(20 * time.Millisecond) // past the coarse clock's tick, so the change time moves
			f, err := os.OpenFile(path, os.O_WRONLY, 0)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := f.WriteString("kernel two"); err != nil {
				t.Fatal(err)
			}
			if err := f.Close(); err != nil {
				t.Fatal(err)
			}
			if err := os.Chtimes(path, st.ModTime(), st.ModTime()); err != nil {
				t.Fatal(err)
			}
		},
		"grown": func(t *testing.T, path string) {
			if err := os.WriteFile(path, []byte("kernel two, longer"), 0o600); err != nil {
				t.Fatal(err)
			}
		},
		"replaced by another file": func(t *testing.T, path string) {
			other := path + ".new"
			if err := os.WriteFile(other, []byte("kernel two"), 0o600); err != nil {
				t.Fatal(err)
			}
			if err := os.Rename(other, path); err != nil {
				t.Fatal(err)
			}
		},
		"removed": func(t *testing.T, path string) {
			if err := os.Remove(path); err != nil {
				t.Fatal(err)
			}
		},
	} {
		t.Run(name, func(t *testing.T) {
			path := measured(t, "kernel one")
			d := digestOf(t, path, settledAt)
			if d.SHA256 != sha256.Sum256([]byte("kernel one")) || !d.Keep() || !d.Of(path) {
				t.Fatalf("the digest of an unchanged file: %x, kept %t, the file's %t", d.SHA256, d.Keep(), d.Of(path))
			}
			change(t, path)
			if d.Of(path) {
				t.Fatal("the digest of the file before the change is still the file's")
			}
		})
	}
}

// A file whose change time is within a second of its hash is too new to keep: a write in the same
// tick of the kernel's clock would leave its identity as it was.
func TestADigestOfAFileTooNewIsNeverKept(t *testing.T) {
	path := measured(t, "kernel one")
	d := digestOf(t, path, time.Now())
	if d.SHA256 != sha256.Sum256([]byte("kernel one")) {
		t.Fatalf("the digest of a new file %x is not the file's", d.SHA256)
	}
	if d.Keep() || d.Of(path) {
		t.Fatalf("a digest of a file written just now is kept (%t) or the file's (%t)", d.Keep(), d.Of(path))
	}
	if _, err := d.MarshalText(); err == nil {
		t.Fatal("a digest of a file too new to keep was written to be kept")
	}
	var st syscall.Stat_t
	if err := syscall.Stat(path, &st); err != nil {
		t.Fatal(err)
	}
	changed := time.Unix(0, st.Ctim.Nano())
	if d := digestOf(t, path, changed.Add(time.Second)); d.Keep() {
		t.Fatal("a file a second old is old enough to keep")
	}
	if d := digestOf(t, path, changed.Add(time.Second+time.Nanosecond)); !d.Keep() {
		t.Fatal("a file over a second old is still too new to keep")
	}
}

// A digest kept on disk reads back as the one written, and is still the file's; a line that is not
// one is refused rather than read as a digest.
func TestAKeptDigestReadsBackAsWritten(t *testing.T) {
	path := measured(t, "kernel one")
	d := digestOf(t, path, settledAt)
	line, err := d.MarshalText()
	if err != nil {
		t.Fatal(err)
	}
	var back FileDigest
	if err := back.UnmarshalText(line); err != nil {
		t.Fatal(err)
	}
	if back != d || !back.Of(path) {
		t.Fatalf("%q reads back as %+v, want %+v", line, back, d)
	}
	fields := strings.Fields(string(line))
	if err := new(FileDigest).UnmarshalText(append(line, '\n')); err != nil {
		t.Fatalf("%q, as a file keeps it, is refused: %v", line, err)
	}
	for name, bad := range map[string]string{
		"empty":                "",
		"a field short":        strings.Join(fields[1:], " "),
		"a short digest":       strings.Join(append(fields[:5:5], "ffff"), " "),
		"a digest not hex":     strings.Join(append(fields[:5:5], strings.Repeat("zz", sha256.Size)), " "),
		"a field not a number": strings.Join(append([]string{fields[0], "x"}, fields[2:]...), " "),
		"something after it":   string(line) + " more",
		"a second line":        string(line) + "\n" + string(line),
		"a space too many":     strings.Replace(string(line), " ", "  ", 1),
		"a sign":               strings.Join(append([]string{fields[0], "+" + fields[1]}, fields[2:]...), " "),
	} {
		if err := new(FileDigest).UnmarshalText([]byte(bad)); err == nil {
			t.Errorf("%s: %q was read as a kept digest", name, bad)
		}
	}
}

func TestADigestOfAFileThatIsNotThereNamesIt(t *testing.T) {
	path := filepath.Join(t.TempDir(), "vmlinux")
	if _, err := DigestFile(path, WholeFile, settledAt); err == nil || !strings.Contains(err.Error(), path) {
		t.Fatalf("error %v does not name %s", err, path)
	}
}

// A process keeps the digest of a file it measures once the file is old enough to keep, answers
// with it while it is the file's, and hashes the file again once it has changed. Go's own VERSION
// file was installed before any test ran, so it is old enough.
func TestAProcessKeepsADigestWhileItIsTheFiles(t *testing.T) {
	path := measured(t, "kernel one")
	var k Kept
	if got, err := k.SHA256(path, WholeFile); err != nil || got != sha256.Sum256([]byte("kernel one")) {
		t.Fatalf("the digest of a new file is %x (%v)", got, err)
	}
	if _, kept := k.digests.Load(keptKey{path, WholeFile}); kept {
		t.Fatal("the digest of a file written just now was kept")
	}

	old := filepath.Join(runtime.GOROOT(), "VERSION")
	content, err := os.ReadFile(old)
	if err != nil {
		t.Fatal(err)
	}
	if got, err := k.SHA256(old, WholeFile); err != nil || got != sha256.Sum256(content) {
		t.Fatalf("the digest of a settled file is %x (%v)", got, err)
	}
	if _, kept := k.digests.Load(keptKey{old, WholeFile}); !kept {
		t.Fatal("the digest of a settled file was not kept")
	}

	// A digest kept of the file as it was, forged so that an answer from it shows.
	forged := digestOf(t, path, settledAt)
	forged.SHA256[0] ^= 0xff
	k.digests.Store(keptKey{path, WholeFile}, forged)
	if got, err := k.SHA256(path, WholeFile); err != nil || got != forged.SHA256 {
		t.Fatalf("the kept digest was not answered with: %x (%v)", got, err)
	}
	if err := os.WriteFile(path, []byte("kernel two, longer"), 0o600); err != nil {
		t.Fatal(err)
	}
	if got, err := k.SHA256(path, WholeFile); err != nil || got != sha256.Sum256([]byte("kernel two, longer")) {
		t.Fatalf("after a rewrite the digest is %x (%v), not the file's", got, err)
	}
	if _, err := k.SHA256(filepath.Join(t.TempDir(), "gone"), WholeFile); err == nil {
		t.Fatal("a file that is not there has a digest")
	}
}

// A digest taken through a link is of the file the link named, and is not the link's once it names
// another, whichever way it is moved there.
func TestADigestTakenThroughALinkIsOfTheFileItNamed(t *testing.T) {
	a, b := measured(t, "kernel a"), measured(t, "kernel b")
	link := filepath.Join(t.TempDir(), "current")
	if err := os.Symlink(a, link); err != nil {
		t.Fatal(err)
	}
	d := digestOf(t, link, settledAt)
	if d.SHA256 != sha256.Sum256([]byte("kernel a")) || !d.Of(link) || !d.Of(a) {
		t.Fatalf("the digest through the link is %x, the link's %t, the file's %t", d.SHA256, d.Of(link), d.Of(a))
	}
	next := link + ".next"
	if err := os.Symlink(b, next); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(next, link); err != nil {
		t.Fatal(err)
	}
	if d.Of(link) {
		t.Fatal("the digest of the file a link named is the link's once it names another")
	}
}

// A kept digest is of a file read in a boot and a mount: one naming another is not the file's,
// whose device, inode and change time another image mounted on the device could hold.
func TestAKeptDigestIsOfTheBootAndTheMountItWasReadIn(t *testing.T) {
	path := measured(t, "kernel one")
	d := digestOf(t, path, settledAt)
	if !d.Keep() {
		t.Skip("this kernel names no mount uniquely, so nothing is kept")
	}
	line, err := d.MarshalText()
	if err != nil {
		t.Fatal(err)
	}
	fields := strings.Fields(string(line))
	mount, err := strconv.ParseUint(fields[1], 10, 64)
	if err != nil {
		t.Fatal(err)
	}
	for name, other := range map[string][]string{
		"another boot":  append([]string{strings.Repeat("0", len(fields[0]))}, fields[1:]...),
		"another mount": append([]string{fields[0], strconv.FormatUint(mount+1, 10)}, fields[2:]...),
	} {
		var kept FileDigest
		if kept.UnmarshalText([]byte(strings.Join(other, " "))) == nil && kept.Of(path) {
			t.Errorf("a digest kept in %s is the file's", name)
		}
	}
	if err := new(FileDigest).UnmarshalText([]byte(strings.Join(append([]string{fields[0], "0"}, fields[2:]...), " "))); err == nil {
		t.Error("a digest kept in no mount the kernel named is read as a kept digest")
	}
}

// A digest is worth keeping only of a file in a boot and a mount the kernel names, past a second.
func TestADigestIsSettledOnlyInANamedBootAndMount(t *testing.T) {
	now := time.Now()
	old := now.Add(-time.Hour).UnixNano()
	for name, tc := range map[string]struct {
		id   measuredFile
		want bool
	}{
		"named":       {measuredFile{boot: "b", mount: 1, changed: old}, true},
		"no boot":     {measuredFile{mount: 1, changed: old}, false},
		"no mount":    {measuredFile{boot: "b", changed: old}, false},
		"neither":     {measuredFile{changed: old}, false},
		"changed now": {measuredFile{boot: "b", mount: 1, changed: now.UnixNano()}, false},
	} {
		if got := settled(tc.id, now); got != tc.want {
			t.Errorf("%s: settled is %t", name, got)
		}
	}
}

// A file another process holds open for writing may be written while it is hashed, its change time
// moved before the write is done, so its digest is not kept.
func TestADigestOfAFileOpenForWritingIsNeverKept(t *testing.T) {
	path := measured(t, "kernel one")
	if !digestOf(t, path, settledAt).Keep() {
		t.Fatal("a digest of a file nothing writes is not kept")
	}
	w, err := os.OpenFile(path, os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = w.Close() }()
	if digestOf(t, path, settledAt).Keep() {
		t.Fatal("a digest of a file open for writing is kept")
	}
}

// A digest is kept only of a file on tmpfs or on hardware: a disk, a partition of one, or a device
// mapped onto them. A loop device, a partition of one, a device mapped onto one, and a filesystem
// with no block device of its own are written to beneath the filesystem.
func TestOnlyAFileOnHardwareIsOnAFilesystemOnlyTheKernelWrites(t *testing.T) {
	sys := t.TempDir()
	devices := filepath.Join(sys, "devices")
	for _, dir := range []string{
		"pci/nvme0n1/device", "pci/nvme0n1/nvme0n1p2/partition",
		"virtual/loop0", "virtual/loop0/loop0p1/partition",
		"virtual/dm-0/slaves", "virtual/dm-1/slaves", "virtual/dm-2/slaves",
	} {
		if err := os.MkdirAll(filepath.Join(devices, dir), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	link := func(target, name string) {
		t.Helper()
		if err := os.MkdirAll(filepath.Dir(name), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(target, name); err != nil {
			t.Fatal(err)
		}
	}
	link(filepath.Join(devices, "pci/nvme0n1/nvme0n1p2"), filepath.Join(devices, "virtual/dm-0/slaves/nvme0n1p2"))
	link(filepath.Join(devices, "virtual/loop0"), filepath.Join(devices, "virtual/dm-1/slaves/loop0"))
	link(filepath.Join(devices, "pci/nvme0n1/nvme0n1p2"), filepath.Join(devices, "virtual/dm-2/slaves/nvme0n1p2"))
	link(filepath.Join(devices, "virtual/loop0"), filepath.Join(devices, "virtual/dm-2/slaves/loop0"))
	for dev, at := range map[string]string{
		"259:0": "pci/nvme0n1", "259:2": "pci/nvme0n1/nvme0n1p2", "7:0": "virtual/loop0",
		"259:9": "virtual/loop0/loop0p1", "253:0": "virtual/dm-0", "253:1": "virtual/dm-1", "253:2": "virtual/dm-2",
	} {
		link(filepath.Join(devices, at), filepath.Join(sys, "dev/block", dev))
	}
	disk := unix.Statfs_t{Type: unix.EXT4_SUPER_MAGIC}
	for name, tc := range map[string]struct {
		fs   unix.Statfs_t
		dev  uint64
		want bool
	}{
		"a disk":                       {disk, unix.Mkdev(259, 0), true},
		"a partition of one":           {disk, unix.Mkdev(259, 2), true},
		"a device mapped onto one":     {disk, unix.Mkdev(253, 0), true},
		"tmpfs":                        {unix.Statfs_t{Type: unix.TMPFS_MAGIC}, unix.Mkdev(0, 40), true},
		"a loop device":                {disk, unix.Mkdev(7, 0), false},
		"a partition of a loop device": {disk, unix.Mkdev(259, 9), false},
		"a device mapped onto a loop":  {disk, unix.Mkdev(253, 1), false},
		"a device mapped onto both":    {disk, unix.Mkdev(253, 2), false},
		"no block device of its own":   {unix.Statfs_t{Type: unix.OVERLAYFS_SUPER_MAGIC}, unix.Mkdev(0, 198), false},
		"FAT on a disk":                {unix.Statfs_t{Type: unix.MSDOS_SUPER_MAGIC}, unix.Mkdev(259, 2), false},
		"a daemon's on a disk":         {unix.Statfs_t{Type: unix.FUSE_SUPER_MAGIC}, unix.Mkdev(259, 2), false},
		"xfs on a disk":                {unix.Statfs_t{Type: unix.XFS_SUPER_MAGIC}, unix.Mkdev(259, 2), false},
		"squashfs over a mapped disk":  {unix.Statfs_t{Type: unix.SQUASHFS_MAGIC}, unix.Mkdev(253, 0), true},
	} {
		if got := onHardware(sys, tc.fs, tc.dev); got != tc.want {
			t.Errorf("%s: on hardware %t, want %t", name, got, tc.want)
		}
	}
}

// A file on a disk the kernel does not say is hardware is not kept: a digest is kept only of what
// the sysfs says the kernel alone writes. On tmpfs, which needs no device, it is.
func TestADigestIsKeptOnlyWhereTheSysfsSaysItIsHardware(t *testing.T) {
	path := measured(t, "kernel one")
	var fs unix.Statfs_t
	if err := unix.Statfs(path, &fs); err != nil {
		t.Fatal(err)
	}
	was := sysfs
	sysfs = t.TempDir()
	t.Cleanup(func() { sysfs = was })
	if kept := digestOf(t, path, settledAt).Keep(); kept != (fs.Type == unix.TMPFS_MAGIC) {
		t.Fatalf("a file on a filesystem of type %#x where the sysfs says nothing is kept: %t", fs.Type, kept)
	}
}
