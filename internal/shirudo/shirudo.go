// SPDX-License-Identifier: Apache-2.0

// Package shirudo makes what a shirudo machine boots from a release alone, as an operator deploys
// it: in a guest of the release, the release's operator half (shirudo-operator, its second
// tarball) makes a key, the signed config image, the dm-verity runtime image and a systemd initrd
// around the release's guest/shirudo, and upatches signed with the key (shirudo-operator.sh, the
// operator's policy). The keys, the images and the shipped objects' upatches are made as an
// installation's control plane makes them, by a normal user with the signing subset alone, where
// the release ships it (#886). boot:shirudo boots a machine from what it makes
// (boot/shirudo_test.go). It is a package rather than that test's steps because the lab's probes
// boot a shirudo machine by default (#809, #810).
package shirudo

import (
	"context"
	_ "embed"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	"github.com/spin-stack/machine/internal/build"
	"github.com/spin-stack/machine/internal/rawguest"
	"github.com/spin-stack/machine/internal/rawroot"
	"github.com/spin-stack/machine/machine"
	"github.com/spin-stack/machine/seal"
)

//go:embed shirudo-operator.sh
var operatorScript []byte

// upatchRegistry serves the upatch tree of a machine that is upgraded (MakeWithTree).
//
//go:embed upatch-registry.pl
var upatchRegistry []byte

// Work is what the operator's guest made, read back from its disk: shirudo-operator.sh's /work.
type Work struct {
	dir string
}

// CanMake says why Make cannot run on the release tree out, or nil when it can: a release from
// before shirudo ships no guest/shirudo, and one unpacked without its second tarball has no
// operator half.
func CanMake(out string) error {
	if _, err := os.Stat(filepath.Join(out, build.ShirudoBinary)); err != nil {
		return fmt.Errorf("the release ships no shirudo: %w", err)
	}
	if _, err := os.Stat(filepath.Join(out, build.ShirudoOperator, "install")); err != nil {
		return fmt.Errorf("the release ships no operator half for its shirudo (%s, its second tarball): %w", build.ShirudoOperator, err)
	}
	return nil
}

// Make runs the operator in a guest of the release tree out, bounded by ctx, and reads back what it
// made. dir holds the guest's disks as well as what it made. It returns what the guest's console
// said too.
// mutate-lane: ./boot.TestTheShippedShirudoRunsOnTheRelease
func Make(ctx context.Context, out, dir string) (Work, string, error) {
	return operate(ctx, out, dir, "", false)
}

// MakeWithTree is Make for a machine that follows a upatch tree, whose first publication adds
// af-alg-block.
// mutate-lane: ./boot.TestAShirudoMachineOfTheReleaseBeforeUpgrades
func MakeWithTree(ctx context.Context, out, dir string) (Work, string, error) {
	return operate(ctx, out, dir, "", true)
}

// Next is Make on a later tree with w's keys, as an installation signs what it upgrades its machines
// to. Where w has a upatch tree, the later release's shirudo appends the delete of af-alg-block to it.
// mutate-lane: ./boot.TestAShirudoMachineOfTheReleaseBeforeUpgrades
func (w Work) Next(ctx context.Context, out, dir string) (Work, string, error) {
	_, err := os.Stat(filepath.Join(w.dir, upatchTree))
	return operate(ctx, out, dir, w.dir, err == nil)
}

// upatchTree is the registry that holds a machine's upatch tree, in a Work and in its root.
const upatchTree = "upatch-tree.tar"

// operate is Make, signing with the keys in given, or with new ones where it is empty, and with a
// upatch tree, given's continued, where tree says so.
// mutate-lane: ./boot.TestTheShippedShirudoRunsOnTheRelease
func operate(ctx context.Context, out, dir, given string, tree bool) (Work, string, error) {
	if err := CanMake(out); err != nil {
		return Work{}, "", err
	}
	shirudo := filepath.Join(out, build.ShirudoBinary)
	operator := filepath.Join(out, build.ShirudoOperator)
	rel, err := machine.OpenRelease(out)
	if err != nil {
		return Work{}, "", err
	}
	base, err := rel.Rootfs()
	if err != nil {
		return Work{}, "", err
	}

	// The operator's disk: the release's shirudo, its operator half and shirudo/, the objects and the
	// signing subset, as they unpack, made by the release's own mkfs.ext4. The guest leaves what it
	// made in /work on it. Links are followed: a lab tree is a link a file into the release it
	// starts from, and a link to a host's path is nothing in the guest. A release from before #886
	// has no shirudo/, and its operator signs as root (shirudo-operator.sh).
	stage := filepath.Join(dir, "stage")
	if err := os.MkdirAll(filepath.Join(stage, "spin-stack", "guest"), 0o755); err != nil {
		return Work{}, "", fmt.Errorf("staging the operator's disk: %w", err)
	}
	copies := [][]string{
		{"cp", "-a", "-L", operator, filepath.Join(stage, "spin-stack", build.ShirudoOperator)},
		{"cp", "-L", shirudo, filepath.Join(stage, "spin-stack", build.ShirudoBinary)},
	}
	signing := filepath.Dir(build.ShirudoSigning)
	switch _, err := os.Stat(filepath.Join(out, signing)); {
	case err == nil:
		copies = append(copies, []string{"cp", "-a", "-L", filepath.Join(out, signing), filepath.Join(stage, "spin-stack", signing)})
	case !errors.Is(err, fs.ErrNotExist):
		return Work{}, "", fmt.Errorf("staging the operator's disk: %w", err)
	}
	// The runtime image's entry: a release from before shirudo's authenticated runtime entry ships
	// none, and its operator makes the runtime image around guest/shirudo alone (shirudo-operator.sh).
	switch _, err := os.Stat(filepath.Join(out, build.ShirudoRuntime)); {
	case err == nil:
		copies = append(copies, []string{"cp", "-L", filepath.Join(out, build.ShirudoRuntime), filepath.Join(stage, "spin-stack", build.ShirudoRuntime)})
	case !errors.Is(err, fs.ErrNotExist):
		return Work{}, "", fmt.Errorf("staging the operator's disk: %w", err)
	}
	if given != "" {
		for _, k := range []string{"keys", "seal-keys"} {
			to := filepath.Join(stage, "spin-stack", "given-"+k)
			// The guest signs as a user of its own, which these throwaway keys are opened to.
			copies = append(copies, []string{"cp", "-a", filepath.Join(given, k), to}, []string{"chmod", "-R", "a+rX", to})
		}
	}
	if tree {
		to := filepath.Join(stage, "spin-stack", "upatch-tree")
		if err := os.Mkdir(to, 0o755); err != nil {
			return Work{}, "", fmt.Errorf("staging the operator's disk: %w", err)
		}
		if err := os.WriteFile(filepath.Join(to, "upatch-registry.pl"), upatchRegistry, 0o644); err != nil {
			return Work{}, "", fmt.Errorf("staging the operator's disk: %w", err)
		}
		if given != "" {
			copies = append(copies,
				[]string{"cp", filepath.Join(given, upatchTree), to},
				[]string{"cp", "-r", filepath.Join(given, "upatch-tree-package"), filepath.Join(to, "package")})
		}
	}
	for _, c := range copies {
		if b, err := exec.Command(c[0], c[1:]...).CombinedOutput(); err != nil {
			return Work{}, "", fmt.Errorf("staging the operator's disk: %s: %w\n%s", strings.Join(c, " "), err, b)
		}
	}
	for f, source := range map[string][]byte{"seal.bpf.c": seal.Source, "af-alg-block.bpf.c": seal.AFALGBlock, "refusals.h": seal.Refusals} {
		if err := os.WriteFile(filepath.Join(stage, "spin-stack", f), source, 0o644); err != nil {
			return Work{}, "", fmt.Errorf("staging the operator's disk: %w", err)
		}
	}
	opDisk := filepath.Join(dir, "op.img")
	mkfs := exec.Command(filepath.Join(out, "bin/mkfs.ext4"), "-q", "-t", "ext4", "-d", stage, opDisk, "4G")
	mkfs.Env = append(os.Environ(), "MKE2FS_CONFIG="+filepath.Join(out, "e2fsprogs/mke2fs.conf"))
	if b, err := mkfs.CombinedOutput(); err != nil {
		return Work{}, "", fmt.Errorf("making the operator's disk: %w\n%s", err, b)
	}
	root, err := rawroot.New(out, base, dir)
	if err != nil {
		return Work{}, "", err
	}
	if err := root.OneshotAtBoot("shirudo-operator", operatorScript, ""); err != nil {
		return Work{}, "", err
	}
	said, err := rawguest.Check(ctx, rel, root, "SHIRUDO_OPERATOR_OK", "SHIRUDO_OPERATOR_FAILED", func(s *machine.Spec) {
		s.BootCPUs = 4
		s.Memory.BaseMB = 4096
	}, func(*machine.QEMU, string) {}, machine.DiskPath{Serial: "op", Path: opDisk, Format: "raw"})
	if err != nil {
		return Work{}, "", fmt.Errorf("the operator's guest: %w", err)
	}
	if b, err := exec.Command(filepath.Join(out, "bin/debugfs"), "-R", "rdump /work "+dir, opDisk).CombinedOutput(); err != nil {
		return Work{}, "", fmt.Errorf("reading what the operator made: %w\n%s", err, b)
	}
	w := Work{dir: filepath.Join(dir, "work")}
	if _, err := os.Stat(w.Initrd()); err != nil {
		return Work{}, "", fmt.Errorf("the operator's guest left no initrd: %w", err)
	}
	return w, said, nil
}

// Initrd is the systemd initrd around the release's guest/shirudo that a shirudo machine boots
// with (machine.Spec.Initrd).
// mutate-lane: ./boot.TestTheShippedShirudoRunsOnTheRelease
func (w Work) Initrd() string { return filepath.Join(w.dir, "initrd.img") }

// Upgrade replaces the runtime image, the units and the upatch tree's registry an earlier Work
// installed in root with w's, and leaves its state, its config image and its archived upatches as they are.
// mutate-lane: ./boot.TestAShirudoMachineOfTheReleaseBeforeUpgrades
func (w Work) Upgrade(root *rawroot.Root) error {
	for from, to := range map[string]string{
		"images/runtime.img":       "/var/lib/shirudo/images/runtime.img",
		"images/runtime.verity":    "/var/lib/shirudo/images/runtime.verity",
		"images/runtime.roothash":  "/var/lib/shirudo/images/runtime.roothash",
		"shirudo.service":          "/etc/systemd/system/shirudo.service",
		"shirudo-handover.service": "/etc/systemd/system/shirudo-handover.service",
		upatchTree:                 "/" + upatchTree,
	} {
		b, err := os.ReadFile(filepath.Join(w.dir, from))
		if err != nil {
			return fmt.Errorf("reading what the operator made: %w", err)
		}
		if err := errors.Join(root.Edit("rm "+to), root.Write(to, b), root.Edit("sif "+to+" mode 0100644")); err != nil {
			return err
		}
	}
	return nil
}

// Install puts what the operator made in root as shirudo's boot integration guide leaves a
// target: the images, the certificate and the root file system's units, each with the runtime
// image's drop-in and enabled; the af-alg-block and tcx-dscp upatches at /af-alg-block.upatch
// and /tcx-dscp.upatch, for `shirudo upatch load`; and tcx-dscp's program unsigned at
// /tcx-dscp.o, for tc to load itself; answers-first, which refuses an agent's AF_VSOCK socket in the
// guard's place; af-alg-block-observe and the directive that unloads af-alg-block, where the release
// ships the first; and spin's egress seal at /seal.upatch, signed by the seal's
// key, at /seal-stranger.upatch, signed by a key nothing vouches for, and at /seal-import.upatch,
// signed by the import key, whose scope leaves the seal out. tcx-dscp and the seal are
// there only where the shirudo accepts tcx sections (spin-stack/shirudo#7 on): the
// operator makes them only then (shirudo-operator.sh).
//
// The root file system's units are shirudo.service, before sysinit.target, and, where the shirudo
// ships it (spin-stack/shirudo#1 on), shirudo-handover.service, wanted by multi-user.target.
// That shirudo's initrd marks a completed init, and shirudo.service is then skipped: without the
// second unit nothing would check the initrd's handover, and nothing would say so. The operator
// makes it whenever the shirudo ships its template (shirudo-operator.sh).
// mutate-lane: ./boot.TestTheShippedShirudoRunsOnTheRelease
func (w Work) Install(root *rawroot.Root) error {
	put := func(from, to string) error {
		b, err := os.ReadFile(filepath.Join(w.dir, from))
		if err != nil {
			return fmt.Errorf("reading what the operator made: %w", err)
		}
		if err := root.Write(to, b); err != nil {
			return err
		}
		return root.Edit("sif " + to + " mode 0100644")
	}
	for _, d := range []string{"/var/lib/shirudo/x", "/var/lib/shirudo/images/x", "/var/lib/shirudo/keys/x"} {
		root.MkdirParent(d)
	}
	if err := root.Edit("sif /var/lib/shirudo/images mode 040700"); err != nil {
		return err
	}
	for _, f := range []string{"runtime.img", "runtime.verity", "runtime.roothash", "initial.img", "initial.verity", "initial.roothash", "initial.p7s"} {
		if err := put("images/"+f, "/var/lib/shirudo/images/"+f); err != nil {
			return err
		}
	}
	if err := put("keys/cert.der", "/var/lib/shirudo/keys/cert.der"); err != nil {
		return err
	}
	// The drop-in repeats the ExecStart= of the units since shirudo-dev/shirudo#336. An earlier
	// release's units start the root file system's shirudo, which has no runtime authority without it.
	unit := func(name, wantedBy string) error {
		if err := put(name, "/etc/systemd/system/"+name); err != nil {
			return err
		}
		if err := put("runtime-service.conf", "/etc/systemd/system/"+name+".d/runtime.conf"); err != nil {
			return err
		}
		return root.Link("/etc/systemd/system/"+wantedBy+".wants/"+name, "/etc/systemd/system/"+name)
	}
	if err := unit("shirudo.service", "sysinit.target"); err != nil {
		return err
	}
	switch _, err := os.Stat(filepath.Join(w.dir, "shirudo-handover.service")); {
	case err == nil:
		if err := unit("shirudo-handover.service", "multi-user.target"); err != nil {
			return err
		}
	case !errors.Is(err, fs.ErrNotExist):
		return fmt.Errorf("reading what the operator made: %w", err)
	}
	if err := errors.Join(put("af-alg-block.upatch", "/af-alg-block.upatch"), put("answers-first.upatch", "/answers-first.upatch")); err != nil {
		return err
	}
	switch _, err := os.Stat(filepath.Join(w.dir, "af-alg-block-observe.upatch")); {
	case err == nil:
		for _, f := range []string{"af-alg-block-observe.upatch", "af-alg-block.unload.upatch"} {
			if err := put(f, "/"+f); err != nil {
				return err
			}
		}
	case !errors.Is(err, fs.ErrNotExist):
		return fmt.Errorf("reading what the operator made: %w", err)
	}
	switch _, err := os.Stat(filepath.Join(w.dir, upatchTree)); {
	case err == nil:
		if err := errors.Join(put(upatchTree, "/"+upatchTree), root.Write("/upatch-registry.pl", upatchRegistry)); err != nil {
			return err
		}
	case !errors.Is(err, fs.ErrNotExist):
		return fmt.Errorf("reading what the operator made: %w", err)
	}
	switch _, err := os.Stat(filepath.Join(w.dir, "tcx-dscp.upatch")); {
	case err == nil:
		for _, f := range []string{"tcx-dscp.upatch", "tcx-dscp.o", "seal.upatch", "seal-stranger.upatch", "seal-import.upatch"} {
			if err := put(f, "/"+f); err != nil {
				return err
			}
		}
	case !errors.Is(err, fs.ErrNotExist):
		return fmt.Errorf("reading what the operator made: %w", err)
	}
	return nil
}
