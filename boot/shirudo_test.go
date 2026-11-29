// SPDX-License-Identifier: Apache-2.0

package boot_test

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/spin-stack/machine/internal/build"
	"github.com/spin-stack/machine/internal/shirudo"
	"github.com/spin-stack/machine/machine"
)

// The shirudo a release ships (guest/shirudo) runs on a machine of that release as an operator
// deploys it with nothing but the release: in a guest of it, as root, the release's operator half
// (shirudo-operator, its second tarball) makes a key of this run's, the signed config image, the
// dm-verity runtime image and a systemd initrd around that binary, and two upatches signed with
// the key (internal/shirudo). Then the machine boots with --lockdown shirudo and a TPM from what
// it made. Its init runs to the end in the initrd and again in the root file system, status says
// ok with the keyrings sealed, and one of the upatches, shirudo's own CVE-2026-31431 mitigation,
// loads and blocks the path it is for (an AF_ALG socket) and leaves another (AF_UNIX) alone
// (testdata/shirudo-check.sh).
//
//	SPIN_SHIRUDO_TEST=1   it starts two machines (task boot:shirudo)
func TestTheShippedShirudoRunsOnTheRelease(t *testing.T) {
	if os.Getenv("SPIN_SHIRUDO_TEST") != "1" {
		t.Skip("set SPIN_SHIRUDO_TEST=1 to run the release's shirudo on a machine of the release")
	}
	if _, err := os.Stat("/dev/kvm"); err != nil {
		t.Fatal("a shirudo machine boots a 4 GiB guest through a systemd initrd: it needs /dev/kvm")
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
	work, said, err := shirudo.Make(ctx, out, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Log(said)
	r := newRawRoot(t, out, base)
	must(t, work.Install(r))
	sum, err := build.FileSHA256(filepath.Join(out, build.ShirudoBinary))
	if err != nil {
		t.Fatal(err)
	}
	oneshotAtBoot(t, r, "shirudo-check", "Environment=SHIRUDO_SHA256="+sum)

	t.Log(checkGuest(t, rel, r, "SHIRUDO_CHECK_OK", "SHIRUDO_CHECK_FAILED", func(s *machine.Spec) {
		s.Cmdline.Lockdown = machine.LockdownShirudo
		s.Initrd = work.Initrd()
		s.TPM = machine.TPM{SWTPM: swtpm, State: t.TempDir()}
		// The digests of what the firmware measures, as a caller makes them, once a file.
		for path, digest := range map[string]*[32]byte{s.Kernel: &s.TPM.Kernel, s.Initrd: &s.TPM.Initrd} {
			if *digest, err = machine.FileSHA256(path); err != nil {
				t.Fatal(err)
			}
		}
		// An initrd of ~62 MB unpacked into the guest's memory: at 1 GiB the boot is short of it.
		s.Memory.BaseMB = 4096
	}, func(*machine.QEMU, string) {}))
}
