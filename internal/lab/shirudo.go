// SPDX-License-Identifier: Apache-2.0

package lab

import (
	"context"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"time"

	"github.com/spin-stack/machine/internal/build"
	"github.com/spin-stack/machine/internal/rawroot"
	"github.com/spin-stack/machine/internal/shirudo"
)

// The shirudo machine is the one every probe boots unless a run asks for another (#809): a TPM,
// shirudo's systemd initrd and lockdown, and a root with shirudo's images, certificate and units
// installed, as an operator deploys it (internal/shirudo, docs/shirudo.md). A release cannot ship
// one, since the images and the initrd are signed with the operator's key, so each tree makes its
// own from its release the first time an experiment boots it, and keeps it: every boot of the tree
// after reuses it. A tree that cannot make one is refused by name. The machine without it is asked
// for as machine=plain, and never fallen back to.
const (
	machineShirudo = "shirudo"
	machinePlain   = "plain"
)

// shirudoDir is where a tree's shirudo machine is, and not shirudo/: that is the release's, with the
// objects spin's machine is made from.
const shirudoDir = "shirudo-machine"

// ShirudoInitrd is the initrd the tree's shirudo machine boots.
func (t *Tree) ShirudoInitrd() string { return filepath.Join(t.Dir, shirudoDir, "initrd.img") }

// ShirudoRoot is the base image of the tree's shirudo machine, which every overlay of it is backed
// by: the tree's own with shirudo installed. It is never opened for writing.
func (t *Tree) ShirudoRoot() string { return filepath.Join(t.Dir, shirudoDir, "rootfs.qcow2") }

// bootsShirudo is whether a probe whose needs are needs, run with options o, boots the shirudo
// machine: o asks for it, and the probe boots something.
func bootsShirudo(needs []Need, o Options) bool {
	return o["machine"] == machineShirudo && slices.ContainsFunc(needs, func(n Need) bool { return n.Command == "boot" })
}

// shirudoNeeds are what a probe whose needs are needs runs on the shirudo machine beyond them: its
// boot's initrd, TPM, lockdown and root under the disk (shirudoFlags), the PCRs that hash its
// kernel and initrd before anything is measured (warmDigests), and the root under the disk of each
// other command among needs that opens one. A spin-machine with --tpm takes --lockdown shirudo,
// which arrived a day before it (#741).
func shirudoNeeds(needs []Need) []Need {
	more := []Need{{"boot", "initrd"}, {"boot", "tpm"}, {"boot", "lockdown"}, {"boot", "disk-under"}, {"pcrs", "tpm"}}
	for _, command := range []string{"restore", "start"} {
		if slices.ContainsFunc(needs, func(n Need) bool { return n.Command == command }) {
			more = append(more, Need{command, "disk-under"})
		}
	}
	return more
}

// makeShirudo makes the tree's shirudo machine unless its manifest names one: the operator's guest
// on the tree's own release (shirudo.Make, about a minute), and what it made installed in a raw
// copy of the tree's base, wrapped as a qcow2 as image/build.sh wraps the release's, so that the
// machine's overlays read the format the plain machine's do. A tree that carries the bootchart
// edit has the sampler added to its initrd (chartInitrd), and the manifest's digest is of the
// initrd with it, which every boot of the tree boots and its TPM measures. It is made beside the
// tree and renamed into place before the manifest names it: a make cut short leaves a tree that
// makes it again.
// mutate-lane: TestEveryProbeMeasuresATree
func (t *Tree) makeShirudo(ctx context.Context, scratch string, log io.Writer) error {
	if t.Manifest.Shirudo != nil {
		return nil
	}
	t0 := time.Now()
	dir, err := os.MkdirTemp(scratch, "shirudo")
	if err != nil {
		return fmt.Errorf("making a directory to make it in: %w", err)
	}
	defer func() { _ = os.RemoveAll(dir) }()
	operator := filepath.Join(dir, "operator")
	if err := os.Mkdir(operator, 0o755); err != nil {
		return fmt.Errorf("making a directory for the operator's guest: %w", err)
	}
	// boot:shirudo's bound for the same guest.
	ctx, cancel := context.WithTimeout(ctx, 15*time.Minute)
	defer cancel()
	work, _, err := shirudo.Make(ctx, t.Dir, operator)
	if err != nil {
		return err
	}
	// --shirudo replaced the release's operator half with one it built (Sources.placeShirudo).
	half := "its release's " + build.ShirudoOperator
	if p, ok := t.Manifest.Parts["shirudo"]; ok {
		half = build.ShirudoOperator + " " + p.Source
	}
	source := "made by " + half + " on " + time.Now().UTC().Format(time.DateOnly)
	if charted(t) {
		if err := chartInitrd(work.Initrd(), bootchartBinary(t.Dir)); err != nil {
			return err
		}
		source += ", with systemd-bootchart as its initrd's /init"
	}
	root, err := rawroot.New(t.Dir, t.Rootfs(), dir)
	if err != nil {
		return err
	}
	if err := work.Install(root); err != nil {
		return err
	}
	if err := root.Fsck(); err != nil {
		return err
	}
	made := filepath.Join(t.Dir, shirudoDir+".new")
	if err := os.RemoveAll(made); err != nil {
		return fmt.Errorf("clearing %s: %w", made, err)
	}
	if err := replace(work.Initrd(), filepath.Join(made, "initrd.img"), 0o444); err != nil {
		return err
	}
	rootfs := filepath.Join(made, "rootfs.qcow2")
	if err := run(t.QEMUImg(), "convert", "-f", "raw", "-O", "qcow2", root.Path, rootfs); err != nil {
		return err
	}
	if err := os.Chmod(rootfs, 0o444); err != nil {
		return fmt.Errorf("making %s read-only: %w", rootfs, err)
	}
	if err := os.RemoveAll(filepath.Dir(t.ShirudoRoot())); err != nil {
		return fmt.Errorf("clearing what a make cut short left: %w", err)
	}
	if err := os.Rename(made, filepath.Dir(t.ShirudoRoot())); err != nil {
		return fmt.Errorf("keeping it: %w", err)
	}
	sum, err := build.FileSHA256(t.ShirudoInitrd())
	if err != nil {
		return err
	}
	m := t.Manifest
	m.Shirudo = &Part{Source: source, SHA256: sum}
	if err := writeManifest(t.Dir, m); err != nil {
		return err
	}
	t.Manifest = m
	_, _ = fmt.Fprintf(log, "%s: its shirudo machine made in %v, for every boot of it\n", t.Name(), time.Since(t0).Round(time.Second))
	return nil
}

// shirudoFlags are the boot flags of the shirudo machine when m's options boot it: its initrd, a
// TPM of this boot's own, its lockdown, and its root under the disk. A restore's TPM is empty too:
// the checkpoint carries the TPM's state, and an empty one is what boot:shirudo resumes into (#849).
// Each boot has its own because a measurement can run several machines at once, density's crowd
// and restore-together's, and two swtpm on one state would be one TPM.
func (m *Measurement) shirudoFlags() []string {
	if m.Options["machine"] != machineShirudo {
		return nil
	}
	m.tpms++
	tpm := filepath.Join(m.Dir, fmt.Sprintf("tpm%d", m.tpms))
	return append([]string{"--initrd", m.Tree.ShirudoInitrd(), "--tpm", tpm, "--lockdown", machineShirudo}, m.diskUnder()...)
}

// cmdline is the kernel command line of m's boots that run init: the tree's, with no init= for
// /sbin/init on the shirudo machine. There the initrd's systemd switches to the root, and hands
// its state only to an init= that is the root's systemd itself; /sbin/init is the image's first
// program, which execs it (docs/image.md, "PID 1's first program"). With none named the initrd's
// systemd execs the root's. Another init, spin's handoff, it runs without its state, as before.
func (m *Measurement) cmdline(init string) string {
	if init == "/sbin/init" && m.Options["machine"] == machineShirudo {
		init = ""
	}
	return m.Tree.Cmdline(init)
}

// diskUnder is the flag that lets a command of the tree's spin-machine open a disk of the shirudo
// machine, whose root is not the release's base, when m's options boot it.
func (m *Measurement) diskUnder() []string {
	if m.Options["machine"] != machineShirudo {
		return nil
	}
	return []string{"--disk-under", m.Tree.ShirudoRoot()}
}

// base is the image m's overlays are backed by: the shirudo machine's root when m's options boot
// it, and the tree's base otherwise.
func (m *Measurement) base() string {
	if m.Options["machine"] == machineShirudo {
		return m.Tree.ShirudoRoot()
	}
	return m.Tree.Rootfs()
}

// warmDigests has the tree's spin-machine hash the kernel and initrd of a boot of m, as its pcrs
// does with the boot's flags, before anything is measured. spin-machine keeps a digest once it has
// hashed the file (#776), and otherwise the first boot of each tree would hash the ~27 MB initrd on
// its first login's clock.
func (m *Measurement) warmDigests() error {
	args := m.BootArgs("-")
	args[0] = "pcrs"
	if err := m.SpinMachine(args...); err != nil {
		return fmt.Errorf("hashing its shirudo machine's kernel and initrd: %w", err)
	}
	m.Logf("its shirudo machine's kernel and initrd hashed, so that no boot hashes them on its clock")
	return nil
}
