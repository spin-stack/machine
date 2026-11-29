// SPDX-License-Identifier: Apache-2.0

// Package rawroot is a private raw copy of a release's root filesystem, edited without mounts or
// NBD, and a disposable guest of the release booted on one until a unit says on the console that
// it passed or failed. boot/'s checks run on it, and internal/shirudo runs shirudo's operator in
// one, so that a lab probe can make a shirudo machine from a release alone (#810).
package rawroot

import (
	"bytes"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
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

// fsck is an error unless the release's e2fsck finds the root whole. debugfs exits 0 on an edit
// that leaves the root broken, and a guest that reads the broken entry fails for that rather than
// for what it checks (#808).
// mutate-lane: ./boot.TestTheShippedShirudoRunsOnTheRelease
func (r *Root) fsck() error {
	e2fsck := filepath.Join(filepath.Dir(r.debugfs), "e2fsck")
	if out, err := exec.Command(e2fsck, "-fn", r.Path).CombinedOutput(); err != nil {
		return fmt.Errorf("the guest's root is not whole after its edits: %w\n%s", err, out)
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
