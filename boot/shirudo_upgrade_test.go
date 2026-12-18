// SPDX-License-Identifier: Apache-2.0

package boot_test

import (
	"context"
	"os"
	"testing"
	"time"

	"github.com/spin-stack/machine/internal/rawguest"
	"github.com/spin-stack/machine/internal/shirudo"
	"github.com/spin-stack/machine/machine"
)

// A shirudo machine installed with the release before, its seal and a tcx upatch loaded and archived
// there, comes back on this tree's shirudo: the same root and TPM boot this tree's initrd, runtime
// image and units, signed with the same keys, and init loads both upatches again and says ok. A
// shirudo that had given tcx's attach kind another meaning refused the archived seal and did not
// finish its init, which a machine installed afresh does not show (spin-stack/shirudo#119).
//
// It also follows a upatch tree. The release before published it and the machine synced it there, and
// this tree's shirudo appends to it and the machine syncs that: one that had given a published tree
// another form could do neither (spin-stack/shirudo#123).
//
//	SPIN_SHIRUDO_BEFORE=<tree>   the release before, with its operator half (task boot:shirudo-upgrade)
func TestAShirudoMachineOfTheReleaseBeforeUpgrades(t *testing.T) {
	before := os.Getenv("SPIN_SHIRUDO_BEFORE")
	if before == "" {
		t.Skip("set SPIN_SHIRUDO_BEFORE to a release's tree to upgrade a shirudo machine of it")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 25*time.Minute)
	defer cancel()
	was, _, err := shirudo.MakeWithTree(ctx, before, t.TempDir())
	must(t, err)
	now, _, err := was.Next(ctx, releaseTree(t), t.TempDir())
	must(t, err)

	old, err := machine.OpenRelease(before)
	must(t, err)
	base, err := old.Rootfs()
	must(t, err)
	root := newRawRoot(t, before, base)
	must(t, was.Install(root))
	must(t, root.Write("/shirudo-root.sh", []byte(shirudoRoot)))
	oneshotAtBoot(t, root, "shirudo-upgrade", "")

	tpm := t.TempDir()
	boot := func(tree string, w shirudo.Work, ok string) {
		t.Helper()
		rel, err := machine.OpenRelease(tree)
		must(t, err)
		swtpm, err := rel.SWTPM()
		must(t, err)
		said, err := rawguest.Check(ctx, rel, root, ok, "SHIRUDO_UPGRADE_FAILED", func(s *machine.Spec) {
			s.Cmdline.Lockdown = machine.LockdownShirudo
			s.Initrd = w.Initrd()
			s.Cmdline.Init = ""
			s.TPM = machine.TPM{SWTPM: swtpm, State: tpm}
			for path, digest := range map[string]*[32]byte{s.Kernel: &s.TPM.Kernel, s.Initrd: &s.TPM.Initrd} {
				*digest, err = machine.FileSHA256(path)
				must(t, err)
			}
			s.Memory.BaseMB = 4096
		}, func(*machine.QEMU, string) {})
		must(t, err)
		t.Log(said)
	}
	boot(before, was, "reboot: Power down")
	must(t, root.Repair())
	must(t, now.Upgrade(root))
	must(t, root.Repair())
	boot(releaseTree(t), now, "SHIRUDO_UPGRADE_OK")
}
