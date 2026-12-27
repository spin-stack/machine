// SPDX-License-Identifier: Apache-2.0

// Package rawroot is a private raw copy of a release's root filesystem, edited without mounts or
// NBD, and the screen a guest booted on one writes its console to. boot/'s checks and machine's
// lane tests edit one, and internal/shirudo runs shirudo's operator in one (internal/rawguest), so
// that a lab probe can make a shirudo machine from a release alone (#810). It imports nothing of
// machine, so that machine's own tests can.
package rawroot

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"
)

// Root is edited by the release's own debugfs: the one the image was made and checked with, not
// the host's, because an older one refuses a filesystem with features it does not know rather
// than editing it. debugfs exits 0 whether or not an edit happened - a write or a symlink into a
// directory that is not there included - so every edit here is read back.
type Root struct {
	// Path is the raw image, for a -drive.
	Path    string
	debugfs string
	input   string
}

// New is a raw copy of base, the base image of the release tree out, made in dir.
// mutate-lane: ./boot.TestTheShippedShirudoRunsOnTheRelease
func New(out, base, dir string) (*Root, error) {
	r := &Root{Path: filepath.Join(dir, "rootfs.raw"), debugfs: filepath.Join(out, "bin/debugfs"),
		input: filepath.Join(dir, "input")}
	if err := run(filepath.Join(out, "bin/qemu-img"), "convert", "-f", "qcow2", "-O", "raw", base, r.Path); err != nil {
		return nil, err
	}
	return r, nil
}

// mutate-lane: ./boot.TestTheShippedShirudoRunsOnTheRelease
func run(name string, args ...string) error {
	if out, err := exec.Command(name, args...).CombinedOutput(); err != nil {
		return fmt.Errorf("%s %s: %w\n%s", name, strings.Join(args, " "), err, out)
	}
	return nil
}

// Edit is one debugfs request on the root, such as `sif PATH mode 0100755`.
// mutate-lane: ./boot.TestTheShippedShirudoRunsOnTheRelease
func (r *Root) Edit(request string) error {
	return run(r.debugfs, "-w", "-R", request, r.Path)
}

// MkdirParent makes p's parent. mkdir fails on a directory that is there, which is not a failure
// here; what is made in it is what is checked. It is not asked for /: debugfs's `mkdir /` exits 0
// and adds a directory with no name to /, which a guest then refuses to read (#808).
// mutate-lane: ./boot.TestTheShippedShirudoRunsOnTheRelease
func (r *Root) MkdirParent(p string) {
	if d := filepath.Dir(p); d != "/" {
		_ = exec.Command(r.debugfs, "-w", "-R", "mkdir "+d, r.Path).Run()
	}
}

// Fsck is an error unless the release's e2fsck finds the root whole. debugfs exits 0 on an edit
// that leaves the root broken, and a guest that reads the broken entry fails for that rather than
// for what it checks (#808).
// mutate-lane: ./boot.TestTheShippedShirudoRunsOnTheRelease
func (r *Root) Fsck() error {
	e2fsck := filepath.Join(filepath.Dir(r.debugfs), "e2fsck")
	if out, err := exec.Command(e2fsck, "-fn", r.Path).CombinedOutput(); err != nil {
		return fmt.Errorf("the guest's root is not whole after its edits: %w\n%s", err, out)
	}
	return nil
}

// Repair replays the journal a guest that booted on the root left and fixes what debugfs's rm leaves
// behind, the count of an extended attribute block two files share, so that Fsck finds it whole.
// mutate-lane: ./boot.TestAShirudoMachineOfTheReleaseBeforeUpgrades
func (r *Root) Repair() error {
	out, err := exec.Command(filepath.Join(filepath.Dir(r.debugfs), "e2fsck"), "-fy", r.Path).CombinedOutput()
	// Status 1 is errors corrected.
	if exit := (*exec.ExitError)(nil); errors.As(err, &exit) && exit.ExitCode() == 1 {
		return nil
	}
	if err != nil {
		return fmt.Errorf("repairing the guest's root: %w\n%s", err, out)
	}
	return nil
}

// mutate-lane: ./boot.TestTheShippedShirudoRunsOnTheRelease
func (r *Root) stat(p string) string {
	out, _ := exec.Command(r.debugfs, "-R", "stat "+p, r.Path).CombinedOutput()
	return string(out)
}

// Write puts content at p and reads it back.
// mutate-lane: ./boot.TestTheShippedShirudoRunsOnTheRelease
func (r *Root) Write(p string, content []byte) error {
	if err := os.WriteFile(r.input, content, 0o644); err != nil {
		return fmt.Errorf("staging %s for the guest's root: %w", p, err)
	}
	r.MkdirParent(p)
	if err := r.Edit("write " + r.input + " " + p); err != nil {
		return err
	}
	if b, err := exec.Command(r.debugfs, "-R", "cat "+p, r.Path).Output(); err != nil || !bytes.Equal(b, content) {
		return fmt.Errorf("%s is not in the guest's root as written (%v)", p, err)
	}
	return nil
}

// Replace puts content at p over the file there, if one is: debugfs writes no file over one that
// is there, so Write refuses it at the read-back. A lane that tests this checkout's copy of a file
// the image carries replaces it.
// mutate-lane: ./machine.TestThePressureProbeReportsEachPressure
func (r *Root) Replace(p string, content []byte) error {
	if strings.Contains(r.stat(p), "Inode:") {
		if err := r.Edit("rm " + p); err != nil {
			return err
		}
	}
	return r.Write(p, content)
}

// Read is the file at p in the guest's root, which must be there: debugfs cats nothing, and exits
// 0, for a path that is not.
// mutate-lane: ./boot.TestOnlyModulesSpinStackSignedLoad
func (r *Root) Read(p string) ([]byte, error) {
	if !strings.Contains(r.stat(p), "Type: regular") {
		return nil, fmt.Errorf("%s is not a file in the guest's root", p)
	}
	b, err := exec.Command(r.debugfs, "-R", "cat "+p, r.Path).Output()
	if err != nil {
		return nil, fmt.Errorf("reading %s from the guest's root: %w", p, err)
	}
	return b, nil
}

// Names is what the directory p holds in the guest's root, less . and ..: debugfs's ls -p, one
// /inode/mode/uid/gid/name/size/ an entry.
// mutate-lane: ./boot.TestOnlyModulesSpinStackSignedLoad
func (r *Root) Names(p string) ([]string, error) {
	out, err := exec.Command(r.debugfs, "-R", "ls -p "+p, r.Path).Output()
	if err != nil {
		return nil, fmt.Errorf("listing %s in the guest's root: %w", p, err)
	}
	var names []string
	for line := range strings.Lines(string(out)) {
		f := strings.Split(line, "/")
		if len(f) > 5 && f[5] != "." && f[5] != ".." {
			names = append(names, f[5])
		}
	}
	return names, nil
}

// Remove is an error for a path that is not there, so that an experiment removing something the
// image no longer has fails rather than measuring the image as built under another name.
// mutate-lane: ./boot.TestLogindSessions, with SPIN_LOGIND_NO_SEATS=1.
func (r *Root) Remove(p string) error {
	if !strings.Contains(r.stat(p), "Inode:") {
		return fmt.Errorf("%s is not in the image, so removing it tests nothing", p)
	}
	if err := r.Edit("rm " + p); err != nil {
		return err
	}
	if strings.Contains(r.stat(p), "Inode:") {
		return fmt.Errorf("%s is still in the guest's root", p)
	}
	return nil
}

// Link makes l a symbolic link to target and reads it back.
// mutate-lane: ./boot.TestTheShippedShirudoRunsOnTheRelease
func (r *Root) Link(l, target string) error {
	r.MkdirParent(l)
	if err := r.Edit("symlink " + l + " " + target); err != nil {
		return err
	}
	if !strings.Contains(r.stat(l), "Type: symlink") {
		return fmt.Errorf("%s is not a symlink in the guest's root", l)
	}
	return nil
}

// OneshotAtBoot has the root run script, put at /name.sh, as the oneshot unit name three seconds
// after boot, its output on the console, which is its own from then on: the serial getty starts in the
// same seconds, and hangs the tty up with what a check just said still on its way out. env is a line of the unit's [Service], or empty.
// mutate-lane: ./boot.TestTheShippedShirudoRunsOnTheRelease
func (r *Root) OneshotAtBoot(name string, script []byte, env string) error {
	if err := r.Write("/"+name+".sh", script); err != nil {
		return err
	}
	if err := r.Write("/etc/systemd/system/"+name+".service", []byte(`[Unit]
Description=A check in a disposable guest
After=multi-user.target serial-getty@ttyS0.service
Conflicts=serial-getty@ttyS0.service
[Service]
Type=oneshot
`+env+`
ExecStart=/bin/sh /`+name+`.sh
StandardOutput=journal+console
StandardError=journal+console
`)); err != nil {
		return err
	}
	if err := r.Write("/etc/systemd/system/"+name+".timer", []byte(`[Timer]
OnBootSec=3s
AccuracySec=100ms
`)); err != nil {
		return err
	}
	return r.Link("/etc/systemd/system/timers.target.wants/"+name+".timer", "/etc/systemd/system/"+name+".timer")
}

// Screen is what a guest's serial console has said, written by QEMU's side and read by a check's,
// with when each write arrived.
type Screen struct {
	mu     sync.Mutex
	b      bytes.Buffer
	writes []arrival
	news   chan struct{}
}

// arrival is when a write to a Screen arrived, and the Screen's length after it.
type arrival struct {
	end int
	at  time.Time
}

// NewScreen is an empty Screen.
func NewScreen() *Screen { return &Screen{news: make(chan struct{}, 1)} }

// mutate-lane: ./boot.TestTheShippedShirudoRunsOnTheRelease
func (s *Screen) Write(p []byte) (int, error) {
	s.mu.Lock()
	s.b.Write(p)
	s.writes = append(s.writes, arrival{end: s.b.Len(), at: time.Now()})
	s.mu.Unlock()
	select {
	case s.news <- struct{}{}:
	default:
	}
	return len(p), nil
}

// mutate-lane: ./boot.TestTheShippedShirudoRunsOnTheRelease
func (s *Screen) String() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.String()
}

// News has a value once something was written since it was last taken.
func (s *Screen) News() <-chan struct{} { return s.news }

// Arrived is when the screen first held end bytes, and false when it has not yet.
// mutate-lane: ./boot.TestARollbackBringsBackTheSameMemoryAndDisk
func (s *Screen) Arrived(end int) (time.Time, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	i, _ := slices.BinarySearchFunc(s.writes, end, func(w arrival, end int) int { return w.end - end })
	if i == len(s.writes) {
		return time.Time{}, false
	}
	return s.writes[i].at, true
}
