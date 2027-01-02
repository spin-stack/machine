// SPDX-License-Identifier: Apache-2.0

package boot_test

import (
	"context"
	"crypto"
	"crypto/rand"
	_ "embed"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	xssh "golang.org/x/crypto/ssh"

	"github.com/spin-stack/machine/internal/build"
	"github.com/spin-stack/machine/internal/lab"
	"github.com/spin-stack/machine/internal/rawguest"
	"github.com/spin-stack/machine/internal/shirudo"
	"github.com/spin-stack/machine/machine"
)

// The shirudo a release ships (guest/shirudo) runs on a machine of that release as an operator
// deploys it with nothing but the release: in a guest of it, a normal user with RLIMIT_MEMLOCK
// raised makes a key of this run's, the signed config image and the dm-verity runtime image around
// that binary, and signs the shipped seal and af-alg-block objects, with the main tarball's signing
// subset and no clang or ldd it can reach, as an installation's control plane does (#886,
// spin-stack/spin#2043), each key passed on a descriptor (spin-stack/spin#2047); and the release's
// operator half (shirudo-operator, its second tarball) makes the systemd initrd and the upatches
// only this check loads (internal/shirudo). Then the machine boots with --lockdown shirudo and a TPM
// from what it made. Its init runs to the end in the initrd and again in the root file system, in
// the one unit the initrd's mark names (testdata/shirudo-root.sh), status says ok with the keyrings
// sealed, and af-alg-block, signed by an import key
// the config image scopes (spin-stack/spin#2012), loads and blocks the path it is for (an AF_ALG
// socket) and leaves another (AF_UNIX) alone, keeping each caller it refused, and
// af-alg-block-observe only counts (testdata/shirudo-check.sh), while the seal that key
// signed is refused for its scope (testdata/seal-check.sh). What
// docs/shirudo.md says of such a machine holds: Docker runs containers, --privileged and a docker
// build's RUN step too, with no load refused, while a unit's DevicePolicy= does not hold; and a
// signed tcx/egress upatch drops a veth's DSCP 21 and nothing else, while tc's own load of the same
// program, unsigned, is refused.
// A shirudo machine of spin's shape is ok and sealed at its first login, and a checkpoint of it
// taken once its boot has finished resumes as the same guest, sealed, and a login reaches it:
// restore-first's path on the machine #809 makes the default. Before and after the checkpoint its
// evidence holds to the PCRs machine.Spec.PCRs computes for the boot, and not to one a bit off
// (attests, #1045).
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
	// What an installation's control plane signs with, and signs (#886): without it the operator
	// signs as root, as before the release shipped them, and this check would say nothing of it.
	for _, f := range []string{filepath.Join(build.ShirudoSigning, "shirudo-build"), filepath.Join(build.ShirudoObjects, "spin-seal.o"), filepath.Join(build.ShirudoObjects, "af-alg-block.o"), filepath.Join(build.ShirudoObjects, "af-alg-block-observe.o")} {
		if _, err := os.Stat(filepath.Join(out, f)); err != nil {
			t.Fatalf("the tree has no %s, which a shirudo machine's keys, images and upatches are made with as the control plane makes them: %v", f, err)
		}
	}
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
	// The seal's uplink is a VM adapter, class 8: eth0 on passt, as a workspace's NIC is virtio-net.
	passt, err := rel.Passt()
	if err != nil {
		t.Fatalf("the egress seal is checked on a NIC on passt, and the tree has none: %v", err)
	}
	requirePasstSandbox(t, passt, out)

	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Minute)
	defer cancel()
	work, said, err := shirudo.Make(ctx, out, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Log(said)
	if !strings.Contains(said, "signing with each key on descriptor 3") {
		t.Fatal("the release's shirudo-build takes no signing key on a descriptor (--key-fd), as the control plane passes each key (spin-stack/spin#2047)")
	}
	r := newRawRoot(t, out, base)
	must(t, work.Install(r))
	sum, err := build.FileSHA256(filepath.Join(out, build.ShirudoBinary))
	if err != nil {
		t.Fatal(err)
	}
	must(t, r.Write("/shirudo-root.sh", []byte(shirudoRoot)))
	must(t, r.Write("/seal-check.sh", []byte(sealCheck)))
	must(t, r.Write("/refusals.sh", []byte(refusals)))
	oneshotAtBoot(t, r, "shirudo-check", "Environment=SHIRUDO_SHA256="+sum)

	// The test's own bound, not checkGuest's two minutes: Docker's runs and the seal's checks on a
	// busy host took longer (2026-11-29).
	said, err = rawguest.Check(ctx, rel, r, "SHIRUDO_CHECK_OK", "SHIRUDO_CHECK_FAILED", func(s *machine.Spec) {
		s.NICs = []machine.NIC{{Passt: passt, MAC: "52:54:00:12:34:56"}}
		s.Cmdline.Lockdown = machine.LockdownShirudo
		s.Initrd = work.Initrd()
		// No init=: the initrd's systemd hands its state to the root's (shirudo-check.sh).
		s.Cmdline.Init = ""
		s.TPM = machine.TPM{SWTPM: swtpm, State: t.TempDir()}
		// The digests of what the firmware measures, as a caller makes them, once a file.
		for path, digest := range map[string]*[32]byte{s.Kernel: &s.TPM.Kernel, s.Initrd: &s.TPM.Initrd} {
			if *digest, err = machine.FileSHA256(path); err != nil {
				t.Fatal(err)
			}
		}
		// An initrd of ~62 MB unpacked into the guest's memory: at 1 GiB the boot is short of it.
		s.Memory.BaseMB = 4096
	}, func(*machine.QEMU, string) {})
	if err != nil {
		t.Fatal(err)
	}
	t.Log(said)
	// 0035 once printed one on every boot, its release flushing what the TPM had let go of (#1125).
	if strings.Contains(said, "A TPM error") {
		t.Fatal("the kernel printed a TPM error on the console")
	}

	t.Run("a checkpoint of it resumes sealed, and a login follows", func(t *testing.T) {
		resumesSealed(ctx, t, out, base, swtpm, work)
	})
}

// guestShirudo is the runtime image's own shirudo in a guest.
const guestShirudo = "/run/shirudo/runtime/usr/bin/shirudo"

// shirudoStatus is what shirudo says of itself in a guest.
const shirudoStatus = guestShirudo + " status --show-full"

// shirudoRoot checks, once a shirudo machine's boot has finished, that the unit the initrd's mark
// names ran init in the root file system to its end, and says when.
//
//go:embed testdata/shirudo-root.sh
var shirudoRoot string

// sealCheck is spin's seal, signed by the operator, held against root: its egress half on eth0
// (spin-stack/spin#1901), and its guard, which refuses an agent the kernel's escape hatches and
// everyone an attach to a stand-in for spin's supervisor (spin-stack/spin#1876).
//
//go:embed testdata/seal-check.sh
var sealCheck string

// refusals reads, for both checks, who a upatch refused what, and when.
//
//go:embed testdata/refusals.sh
var refusals string

var shirudoSealed = []*regexp.Regexp{
	regexp.MustCompile(`(?m)^Status:\s+ok$`),
	regexp.MustCompile(`(?m)^\s+KeyringSealed\s+OK\s`),
	regexp.MustCompile(`(?m)^\s+LsmAttached\s+OK\s`),
}

// resumesSealed is restore-first's path on a shirudo machine of spin's shape (#809): booted and
// logged into over SSH, where shirudo is ok and sealed, checkpointed once its boot has finished,
// and resumed into a fresh machine whose TPM state is an empty directory. The resumed guest is the one that was saved (its boot_id),
// a new login reaches it, and shirudo there is still ok with its keyring sealed and its LSM
// attached. The checkpoint carries the TPM's state (tpm_test.go), and a resume measures nothing.
func resumesSealed(ctx context.Context, t *testing.T, out, base, swtpm string, work shirudo.Work) {
	key, err := xssh.GenerateCompositeKey(xssh.KeyAlgoMLDSA44Ed25519)
	if err != nil {
		t.Fatal(err)
	}
	signer, err := xssh.NewSignerFromKey(key)
	if err != nil {
		t.Fatal(err)
	}
	root := newRawRoot(t, out, base)
	must(t, work.Install(root))
	must(t, root.Write("/root/.ssh/authorized_keys", xssh.MarshalAuthorizedKey(signer.PublicKey())))
	must(t, root.Edit("sif /root/.ssh/authorized_keys uid 0"))
	must(t, root.Edit("sif /root/.ssh/authorized_keys gid 0"))
	top := filepath.Join(t.TempDir(), "top.qcow2")
	mustRun(t, filepath.Join(out, "bin", "qemu-img"), "create", "-q", "-f", "qcow2", "-b", root.Path, "-F", "raw", top)

	r := newRecorder(t, 3900000)
	// booted is the machine the boot was of, whose firmware's measurements the evidence is held to.
	var booted machine.Spec
	machineOf := func(restore bool) *rollbackGuest {
		s := r.spec(t, "")
		s.Restore = restore
		s.Cmdline.Lockdown = machine.LockdownShirudo
		s.Initrd = work.Initrd()
		s.TPM = machine.TPM{SWTPM: swtpm, State: t.TempDir()}
		if !restore {
			for path, digest := range map[string]*[32]byte{s.Kernel: &s.TPM.Kernel, s.Initrd: &s.TPM.Initrd} {
				if *digest, err = machine.FileSHA256(path); err != nil {
					t.Fatal(err)
				}
			}
		}
		w := &rollbackGuest{cid: uint32(s.VsockCID), signer: signer}
		if restore {
			if w.here, err = machine.ReadTarget(ctx, s, machine.StartOptions{}); err != nil {
				t.Fatal(err)
			}
		}
		mac := s.NICs[0].MAC
		s.NICs = nil
		if !restore {
			booted = s
		}
		w.guest = startGuest(t, s, mac, nil)
		return w
	}
	// sealed is whether shirudo says ok with its keyring sealed and its LSM attached, and what it
	// said.
	sealed := func(w *rollbackGuest) (bool, string) {
		t.Helper()
		said := w.sh(t, shirudoStatus)
		for _, re := range shirudoSealed {
			if !re.MatchString(said) {
				return false, said
			}
		}
		return true, said
	}

	src := machineOf(false)
	srcDisk, err := machine.OpenDisk(machine.DiskPath{Serial: "root", Path: top, Format: "qcow2", Under: []string{root.Path}})
	if err != nil {
		t.Fatal(err)
	}
	if err := src.Boot(ctx, srcDisk); err != nil {
		t.Fatalf("booting: %v\n%s", err, src.said())
	}
	src.connect(t, 90*time.Second)
	// The guest's clock at the first login, which the units' monotonic timestamps are on in a guest
	// that has not slept, to /proc/uptime's 10 ms.
	var login float64
	if _, err := fmt.Sscan(src.sh(t, "cut -d' ' -f1 /proc/uptime"), &login); err != nil {
		t.Fatalf("reading the guest's clock: %v", err)
	}
	// Booted with no init=, its initrd's systemd handed the root's its state (docs/image.md, "Under
	// systemd's initrd"): a root's systemd started cold has no initrd timestamp.
	var initrd uint64
	if _, err := fmt.Sscan(src.sh(t, "systemctl show -P InitRDTimestampMonotonic"), &initrd); err != nil || initrd == 0 {
		t.Fatalf("the root's systemd was not handed the initrd's state, its initrd timestamp %d: %v", initrd, err)
	}
	// Asked once, at the first login, where spin or a health check may ask. A reader beside the
	// root's adoption of the initrd's eventlog record saw it twice or not at all, and said
	// tampered a moment before ok, until spin-stack/shirudo#1 (#848).
	if ok, said := sealed(src); !ok {
		t.Fatalf("shirudo is not ok and sealed at the first login:\n%s", said)
	}
	attests(t, src, booted)
	// A workspace is checkpointed once its boot has finished, never during it (#578), and so is
	// this one, as restore-first's is. On a shirudo whose initrd marked its init complete, that is
	// after shirudo-handover.service has checked the handover.
	src.sh(t, lab.FinishedCommand)
	var unit string
	var start, end float64
	if _, err := fmt.Sscan(src.sh(t, shirudoRoot), &unit, &start, &end); err != nil {
		t.Fatalf("reading which unit ran init in the root file system, and when: %v", err)
	}
	t.Logf("%s ran init in the root file system from %+.0f to %+.0f ms of the first login", unit, start/1e3-login*1e3, end/1e3-login*1e3)
	if ok, said := sealed(src); !ok {
		t.Fatalf("shirudo is not ok and sealed once its boot has finished:\n%s", said)
	}
	bootID := src.sh(t, "cat /proc/sys/kernel/random/boot_id")
	state, err := os.Create(filepath.Join(t.TempDir(), "state"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = state.Close() }()
	saved, _, err := src.Checkpoint(ctx, state, machine.SaveOptions{}, func(context.Context) error { return nil })
	if err != nil {
		t.Fatalf("checkpointing: %v\n%s", err, tail([]byte(src.said()), 2000))
	}
	_ = src.ssh.Close()
	src.ssh = nil
	src.Kill()
	// The disk's lock is on the description QEMU was handed, which this holds until closed.
	_ = srcDisk.Close()

	dst := machineOf(true)
	if err := dst.Resume(ctx, state, saved, dst.here, machine.LoadOptions{}, openRoot(t, top, []string{root.Path})); err != nil {
		t.Fatalf("resuming: %v\n%s", err, tail([]byte(dst.said()), 2000))
	}
	resumed := time.Now()
	dst.connect(t, 30*time.Second)
	t.Logf("the first login after the resume: %s", time.Since(resumed).Round(time.Millisecond))
	if got := dst.sh(t, "cat /proc/sys/kernel/random/boot_id"); got != bootID {
		t.Fatalf("the resumed guest booted again: boot_id %s, saved %s", got, bootID)
	}
	// Asked once: restore-first's login is of a machine whose shirudo already said ok.
	if ok, said := sealed(dst); !ok {
		t.Fatalf("shirudo in the resumed guest is not ok and sealed:\n%s", said)
	}
	attests(t, dst, booted)
	if strings.Contains(dst.said(), "Linux version") {
		t.Errorf("the resumed machine's console shows a kernel booting:\n%s", tail([]byte(dst.said()), 2000))
	}
}

// attests is the evidence of w's shirudo over a fresh nonce, held by the release's verifier to the
// PCRs the firmware of booted measures as machine.Spec.PCRs computes them without booting it (#1045):
// PCR 4, the kernel, in the quote, and PCR 9, the command line and the initrd, as it stood when
// shirudo's init bound its register in the initrd. Each pin is refused a bit off, so evidence that
// holds is held to both. The verifier is the runtime image's shirudo, run in the guest: verify locks
// its memory, which spin's control plane unit may (LimitMEMLOCK=infinity) and the lane's user may not.
func attests(t *testing.T, w *rollbackGuest, booted machine.Spec) {
	t.Helper()
	pcrs := booted.PCRs(machine.PCRBank{Name: "sha256", Hash: crypto.SHA256})
	if len(pcrs[4]) == 0 || len(pcrs[9]) == 0 {
		t.Fatalf("the machine computes no PCR 4 or 9 for the boot: %x", pcrs)
	}
	nonce := make([]byte, 32)
	_, _ = rand.Read(nonce) // crypto/rand's Read fails never, and panics where it would
	w.sh(t, fmt.Sprintf("%s attest --nonce=%x -o /run/evidence.json", guestShirudo, nonce))
	verify := func(pins ...string) (string, error) {
		return run(w.ssh, fmt.Sprintf("%s attest verify --evidence=/run/evidence.json --nonce=%x --allow-runtime-events --require-initrd --strict-anchor --json %s",
			guestShirudo, nonce, strings.Join(pins, " ")))
	}
	off := func(v []byte) []byte {
		v = slices.Clone(v)
		v[0] ^= 1
		return v
	}
	kernel := func(v []byte) string { return fmt.Sprintf("--expect-pcr=4=%x", v) }
	rest := func(v []byte) string { return fmt.Sprintf("--expect-bind-pcr=9=%x", v) }
	said, err := verify(kernel(pcrs[4]), rest(pcrs[9]))
	if err != nil {
		t.Fatalf("the evidence does not hold to the PCRs the machine computes for its boot: %v\n%s", err, said)
	}
	t.Logf("the evidence holds to PCR 4 %x and PCR 9 at binding %x: %s", pcrs[4], pcrs[9], said)
	for what, pins := range map[string][]string{
		"a kernel":                    {kernel(off(pcrs[4])), rest(pcrs[9])},
		"a command line or an initrd": {kernel(pcrs[4]), rest(off(pcrs[9]))},
	} {
		said, err := verify(pins...)
		if exit := (*xssh.ExitError)(nil); !errors.As(err, &exit) || exit.ExitStatus() != 1 {
			t.Errorf("the verifier did not refuse the evidence of %s other than the one booted (%v):\n%s", what, err, said)
		}
	}
}
