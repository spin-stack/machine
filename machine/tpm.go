// SPDX-License-Identifier: Apache-2.0

package machine

import (
	"bytes"
	"crypto"
	_ "crypto/sha1" // #nosec G505 -- a PCR bank's algorithm, replayed, not chosen
	"crypto/sha256"
	_ "crypto/sha512"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"golang.org/x/sys/unix"
)

// TPM is a machine's TPM 2.0: swtpm, which Start runs beside QEMU, behind QEMU's tpm-emulator
// backend and the tpm-crb device (docs/machine.md, "A TPM").
//
// The zero value is a machine with none. shirudo keeps its measurement register in an NV index of
// it (spin-stack/machine#719), so a workspace that runs shirudo is a machine with one.
type TPM struct {
	// SWTPM is the swtpm binary (Release.SWTPM).
	SWTPM string

	// State is the directory swtpm keeps the TPM's state in. It is the workspace's, like a disk:
	// the caller makes it, keeps it and hands the same one to every machine of that workspace,
	// and it outlives each of them. A TPM's keys are made from seeds in it, and an NV index
	// written once is in it from then on. An empty directory is a TPM made at its first start,
	// with seeds of its own and no endorsement key: provisioning one is the caller's, before the
	// first start (swtpm_setup, or the TPM2 commands themselves). swtpm locks it, so two machines
	// cannot run one TPM. A resume overwrites it with the TPM of the checkpoint, which the
	// migration stream carries with the guest's memory: the TPM the guest saw is the one it
	// resumes with. Setting it is what gives the machine a TPM.
	State string

	// FD is QEMU's end of swtpm's control channel, a connected socket. Start makes the pair; a
	// caller of Args alone names the descriptor the command line it prints would be handed.
	FD int

	// Kernel and Initrd are the SHA-256 digests of Spec.Kernel and Spec.Initrd, which the firmware
	// extends into the TPM's PCRs before the kernel runs (Spec.TPMEvents). The caller hashes them
	// (FileSHA256), once a file and not once a machine: hashing a 60 MB initrd at a boot would be
	// on the first login's clock, and qboot cannot see the vmlinux QEMU loads for PVH at all. A
	// machine started to restore (Spec.Restore) needs neither: its firmware never runs.
	Kernel, Initrd [sha256.Size]byte
}

// TPMDevice is the TPM's interface to the guest, the one QEMU is built with (qemu/devices.mak, which
// has the measurement it was chosen by): a command buffer in memory the guest writes a whole
// command to, where tpm-tis is a FIFO with an exit a byte. A TPM costs the cold first login ~4 ms
// with it since kernel 0032 and swtpm's patch (+31.7 before both), and a restored one ~2 ms
// (docs/boot-time.md, "A machine with a TPM", 2026-11-26), which is why it is a machine's to ask
// for and not every machine's.
const TPMDevice = "tpm-crb"

func (t TPM) on() bool { return t.State != "" }

func (t TPM) validate() error {
	switch {
	case !t.on() && (t.SWTPM != "" || t.FD != 0):
		return errors.New("a TPM with no state directory: State is what gives the machine one")
	case !t.on():
		return nil
	case t.SWTPM == "":
		return errors.New("a TPM with no swtpm binary to emulate it")
	case t.FD < 3:
		return fmt.Errorf("the TPM's control channel is descriptor %d, which is stdin, stdout or stderr (Start makes it)", t.FD)
	}
	return nil
}

// FileSHA256 is the SHA-256 digest of the file at path: TPM.Kernel or TPM.Initrd.
func FileSHA256(path string) ([sha256.Size]byte, error) {
	f, err := os.Open(path) // #nosec G304 -- the caller's kernel or initrd
	if err != nil {
		return [sha256.Size]byte{}, err
	}
	defer func() { _ = f.Close() }()
	return hashFile(f)
}

func hashFile(f *os.File) ([sha256.Size]byte, error) {
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return [sha256.Size]byte{}, fmt.Errorf("hashing %s: %w", f.Name(), err)
	}
	return [sha256.Size]byte(h.Sum(nil)), nil
}

// FileDigest is the SHA-256 of a file the firmware measures (FileSHA256), with the identity of the
// file it was taken from: the boot and the mount it was read in, its device, its inode and its
// change time. A caller hashes a kernel or an initrd once a file and not once a machine
// (TPM.Kernel), so it keeps a FileDigest and asks Of whether it is still the file's: this is the one
// rule for when a kept digest is the file's, whoever keeps it, in memory or on disk (#1042).
//
// The change time decides: a write, a truncation, a rename or a change of the file's times moves
// it, and no caller can set it back, and a file replaced is another inode. A file whose change time
// is within a second of when it was hashed is too new to keep, as git's index and ccache's inode
// cache refuse one: the kernel's clock for those times is coarse, and a write in the same tick
// would leave the identity as it was. Such a digest is the file's when it was taken, and Of is never
// true of it.
//
// The change time is the kernel's only on a filesystem it writes: on squashfs, erofs or iso9660 it
// is the image's, the same in every image a reproducible build makes, and a device unmounted is
// given to the next image mounted. So the identity holds the mount, which the kernel never names
// twice in a boot, and the boot; a kernel that names no mount so leaves nothing worth keeping.
//
// A write moves the change time as it starts, not as it ends, so a digest is kept only of a file
// nothing could write while it was hashed: one no process held open for writing, or mapped so, as
// a read lease on it says, and that no write could open until the hash was done, which the lease
// holds back. A caller that may not take one - the file is another user's - keeps a digest only of
// a file on a mount that is read-only. Neither says anything of the image under a loop device,
// which its owner can rewrite under the mount, so nothing on one is kept (onLoop).
//
// The rule holds where the change time does: not over NFS's attribute cache, on a FUSE filesystem
// that reports another, or on msdos, whose clock ticks every two seconds.
type FileDigest struct {
	SHA256  [sha256.Size]byte
	file    measuredFile
	settled bool
}

type measuredFile struct {
	boot            string
	mount, dev, ino uint64
	changed         int64
}

// thisBoot is the kernel's name of this boot, or "" where it gives none.
var thisBoot = sync.OnceValue(func() string {
	b, err := os.ReadFile("/proc/sys/kernel/random/boot_id")
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(b))
})

// identify is the identity of the file at path, resolved from dir: with AT_EMPTY_PATH and no path,
// of the file dir is. A filesystem that gives no inode or change time, or a kernel that names no
// mount uniquely, leaves the mount unnamed, which nothing kept is of (settled).
func identify(dir int, path string, flags int) (measuredFile, error) {
	var st unix.Statx_t
	const asked = unix.STATX_INO | unix.STATX_CTIME | unix.STATX_MNT_ID_UNIQUE
	if err := unix.Statx(dir, path, flags, asked, &st); err != nil {
		return measuredFile{}, err
	}
	f := measuredFile{boot: thisBoot(), dev: unix.Mkdev(st.Dev_major, st.Dev_minor), ino: st.Ino,
		changed: st.Ctime.Sec*int64(time.Second) + int64(st.Ctime.Nsec)}
	if st.Mask&asked == asked {
		f.mount = st.Mnt_id
	}
	return f, nil
}

// onLoop is whether the block device major:minor is, or stands on, a loop device, as the sysfs at
// sys says.
func onLoop(sys string, major, minor uint32) bool {
	return standsOnLoop(filepath.Join(sys, "dev/block", fmt.Sprintf("%d:%d", major, minor)))
}

func standsOnLoop(dev string) bool {
	if _, err := os.Stat(filepath.Join(dev, "loop")); err == nil {
		return true
	}
	under, _ := os.ReadDir(filepath.Join(dev, "slaves")) // a device on none has no such directory
	for _, u := range under {
		if standsOnLoop(filepath.Join(dev, "slaves", u.Name())) {
			return true
		}
	}
	return false
}

// DigestFile is the digest of the file at path, hashed at now, which the caller reads before the
// call. What is hashed is the file opened, whatever a link on path names meanwhile, and the
// identity it is kept under is that file's (digestOpened).
func DigestFile(path string, now time.Time) (FileDigest, error) {
	f, err := os.Open(path) // #nosec G304 -- the caller's kernel or initrd
	if err != nil {
		return FileDigest{}, fmt.Errorf("reading %s: %w", path, err)
	}
	defer func() { _ = f.Close() }()
	return digestOpened(f, now)
}

// digestOpened is the digest of f, which it is given open and not by name, so that its identity and
// its bytes are one file's. The identity is read before the bytes: a write during the hash moves it
// past the one the digest is kept under.
func digestOpened(f *os.File, now time.Time) (FileDigest, error) {
	fd := f.Fd()
	// Taken before the identity is read: a write already under way is refused it.
	_, err := unix.FcntlInt(fd, unix.F_SETLEASE, unix.F_RDLCK)
	leased := err == nil
	if leased {
		defer func() { _, _ = unix.FcntlInt(fd, unix.F_SETLEASE, unix.F_UNLCK) }() // closing f ends it too
	}
	id, err := identify(int(fd), "", unix.AT_EMPTY_PATH)
	if err != nil {
		return FileDigest{}, fmt.Errorf("reading %s: %w", f.Name(), err)
	}
	var fs unix.Statfs_t
	if err := unix.Fstatfs(int(fd), &fs); err != nil {
		return FileDigest{}, fmt.Errorf("reading the filesystem of %s: %w", f.Name(), err)
	}
	sum, err := hashFile(f)
	if err != nil {
		return FileDigest{}, err
	}
	if leased {
		// A lease the kernel took back, its break time past, held nothing back for the whole hash.
		held, err := unix.FcntlInt(fd, unix.F_GETLEASE, 0)
		leased = err == nil && held == unix.F_RDLCK
	}
	unwritten := leased || fs.Flags&unix.ST_RDONLY != 0
	return FileDigest{SHA256: sum, file: id,
		settled: unwritten && !onLoop("/sys", unix.Major(id.dev), unix.Minor(id.dev)) && settled(id, now)}, nil
}

// settled is whether a digest of the file id, hashed at now, is worth keeping, as far as its
// identity says.
func settled(id measuredFile, now time.Time) bool {
	return id.boot != "" && id.mount != 0 && now.Sub(time.Unix(0, id.changed)) > time.Second
}

// Keep is whether d is worth keeping: whether Of can ever be true of it.
func (d FileDigest) Keep() bool { return d.settled }

// Of is whether d is the digest of the file at path now: a digest worth keeping (Keep) of a file of
// the same identity.
func (d FileDigest) Of(path string) bool {
	id, err := identify(unix.AT_FDCWD, path, 0)
	return err == nil && d.settled && id == d.file
}

// MarshalText is d as a line a caller keeps on disk: its identity and its digest.
func (d FileDigest) MarshalText() ([]byte, error) {
	if !d.settled {
		return nil, errors.New("a digest of a file too new to keep")
	}
	f := d.file
	return fmt.Appendf(nil, "%s %d %d %d %d %x", f.boot, f.mount, f.dev, f.ino, f.changed, d.SHA256), nil
}

// UnmarshalText is a line MarshalText wrote, ended or not by a newline, or an error for anything
// else.
func (d *FileDigest) UnmarshalText(text []byte) error {
	line := bytes.TrimSuffix(text, []byte("\n"))
	var f measuredFile
	var sum []byte
	_, err := fmt.Sscanf(string(line), "%s %d %d %d %d %x", &f.boot, &f.mount, &f.dev, &f.ino, &f.changed, &sum)
	if err != nil || len(sum) != sha256.Size {
		return fmt.Errorf("not a kept digest: %q", text)
	}
	kept := FileDigest{SHA256: [sha256.Size]byte(sum), file: f, settled: f.mount != 0}
	// What Sscanf lets by - spaces, signs, what follows - is not what MarshalText writes.
	if again, _ := kept.MarshalText(); !bytes.Equal(again, line) {
		return fmt.Errorf("not a kept digest: %q", text)
	}
	*d = kept
	return nil
}

// Kept is the digests a process keeps in memory of the files it measures, by path: a runner
// starting many machines on one kernel hashes it once, and again only once it has changed. The zero
// value keeps none yet and is ready.
type Kept struct{ digests sync.Map } // path -> FileDigest

// SHA256 is the digest of the file at path: the one kept while it is the file's (FileDigest.Of),
// else the file hashed now, kept if it may be (FileDigest.Keep).
func (k *Kept) SHA256(path string) ([sha256.Size]byte, error) {
	if d, ok := k.digests.Load(path); ok && d.(FileDigest).Of(path) {
		return d.(FileDigest).SHA256, nil
	}
	d, err := DigestFile(path, time.Now())
	if err != nil {
		return d.SHA256, err
	}
	if d.Keep() {
		k.digests.Store(path, d)
	}
	return d.SHA256, nil
}

// TPMEvent is one measurement a machine's firmware makes before the kernel runs: a PCR extended
// with the SHA-256 digest of what was measured, and the event the TCG event log records for it,
// which the guest reads at /sys/kernel/security/tpm0/binary_bios_measurements.
type TPMEvent struct {
	PCR    uint32
	Type   uint32
	Digest [sha256.Size]byte
	Data   []byte
}

// The TCG PC Client event types the firmware logs.
const (
	EvEventTag = 0x6
	EvIPL      = 0xd
)

// TPMEvents are what the firmware of a machine with a TPM measures as it boots, in order, and nil
// for a machine without one or started to restore. They follow where a UEFI boot puts the same
// things (the TCG PC Client firmware profile, the UAPI group's Linux TPM PCR registry): the kernel
// is the code the firmware boots, in PCR 4, and the command line and the initrd are in PCR 9, as
// tagged events of the tags and descriptions Linux's EFI stub uses, which is the PCR shirudo
// anchors its register in. The command line is the one QEMU hands the kernel, its bytes without a
// NUL; the stub measures UEFI's UTF-16 LoadOptions instead, which a PVH boot has none of.
//
// No EV_SEPARATOR ends PCRs 0-7, as a PC firmware's log has: nothing else is measured into them, a
// verifier that pins PCR 4's value refuses an event the guest adds to it, and the eight extends
// cost the cold first login +13 ms on the bench (lab 45838578696).
func (s Spec) TPMEvents() []TPMEvent {
	if !s.TPM.on() || s.Restore {
		return nil
	}
	events := []TPMEvent{{PCR: 4, Type: EvIPL, Digest: s.TPM.Kernel, Data: []byte("Linux kernel")}}
	events = append(events, tagged(sha256.Sum256([]byte(s.cmdline().String())), 0x8f3b22ed, "LOADED_IMAGE::LoadOptions"))
	if s.Initrd != "" {
		events = append(events, tagged(s.TPM.Initrd, 0x8f3b22ec, "Linux initrd"))
	}
	return events
}

// PCRBank is a PCR bank of the TPM: its algorithm, as a verifier names it, and its hash.
type PCRBank struct {
	Name string
	Hash crypto.Hash
}

// PCRBanks are the banks swtpm makes active on an empty state, all four, in the order a TPM lists
// them.
var PCRBanks = []PCRBank{{"sha1", crypto.SHA1}, {"sha256", crypto.SHA256}, {"sha384", crypto.SHA384}, {"sha512", crypto.SHA512}}

// PCRs is what the firmware's measurements leave in each PCR they extend, in bank, from PCRs at
// zero: what a verifier pins for a machine that boots s, computed from its kernel, initrd and
// command line without booting it (`spin-machine pcrs`). A bank of another size than SHA-256's is
// extended with the SHA-256 digest cut or zero-padded to its size, as qboot extends it.
func (s Spec) PCRs(bank PCRBank) map[uint32][]byte {
	pcrs := map[uint32][]byte{}
	for _, e := range s.TPMEvents() {
		h := bank.Hash.New()
		v, ok := pcrs[e.PCR]
		if !ok {
			v = make([]byte, h.Size())
		}
		d := make([]byte, h.Size())
		copy(d, e.Digest[:])
		h.Write(v)
		h.Write(d)
		pcrs[e.PCR] = h.Sum(nil)
	}
	return pcrs
}

// tagged is an EV_EVENT_TAG in PCR 9: a TCG_PCClientTaggedEvent of the tag and its description
// with the NUL that ends it.
func tagged(digest [sha256.Size]byte, tag uint32, description string) TPMEvent {
	data := binary.LittleEndian.AppendUint32(nil, tag)
	data = binary.LittleEndian.AppendUint32(data, uint32(len(description)+1)) // #nosec G115 -- a constant's length
	data = append(append(data, description...), 0)
	return TPMEvent{PCR: 9, Type: EvEventTag, Digest: digest, Data: data}
}

// tpmEventsFile is the fw_cfg file qboot measures from (qemu/qboot/tpm.patch), and tpmEventsArg
// its contents: each event as four hex tokens, its PCR, type, digest and data, all separated by
// spaces. Text, because -fw_cfg string= takes no NUL.
const tpmEventsFile = "opt/org.spin-stack/tpm-events"

func tpmEventsArg(events []TPMEvent) string {
	var tokens []string
	for _, e := range events {
		tokens = append(tokens, fmt.Sprintf("%02x", e.PCR), fmt.Sprintf("%08x", e.Type), fmt.Sprintf("%x", e.Digest), fmt.Sprintf("%x", e.Data))
	}
	return "name=" + tpmEventsFile + ",string=" + strings.Join(tokens, " ")
}

// appendTPM is the TPM's backend on its control channel, and its device.
func (s Spec) appendTPM(args []string) []string {
	if !s.TPM.on() {
		return args
	}
	args = append(args,
		"-chardev", fmt.Sprintf("socket,id=%s,fd=%d", tpmChardev, s.TPM.FD),
		"-tpmdev", fmt.Sprintf("emulator,id=%s,chardev=%s", tpmBackend, tpmChardev),
		"-device", fmt.Sprintf("%s,tpmdev=%s", TPMDevice, tpmBackend))
	if events := s.TPMEvents(); events != nil {
		args = append(args, "-fw_cfg", tpmEventsArg(events))
	}
	return args
}

const (
	tpmChardev = "tpm"
	tpmBackend = "tpm0"
)

// startSWTPM starts swtpm on t.State, its control channel one end of a socket pair whose other
// end it returns, for QEMU. shape is StartOptions.TPMCmd.
//
// swtpm takes the connected end (clientfd=), so there is no wait for it to listen. QEMU asks swtpm
// for the data channel over it, a second pair swtpm makes and passes back.
func startSWTPM(t TPM, shape func(*exec.Cmd)) (*beside, *os.File, error) {
	if err := os.MkdirAll(t.State, 0o700); err != nil {
		return nil, nil, fmt.Errorf("making the TPM's state directory: %w", err)
	}
	// #nosec G204 -- the caller's swtpm and its state directory
	cmd := exec.Command(t.SWTPM, "socket", "--tpm2",
		"--tpmstate", "dir="+t.State+",mode=0600",
		"--ctrl", "type=unixio,clientfd=3")
	return startBeside("swtpm", "the TPM's control channel", cmd, shape)
}
