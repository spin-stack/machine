// SPDX-License-Identifier: Apache-2.0

package machine

import (
	"bytes"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"testing"
)

// erofsData is n blocks an EROFS superblock says are an image of n blocks, each other byte of a
// block its number modulo 251.
func erofsData(n int) []byte {
	data := make([]byte, 0, n*verityBlock)
	for i := range n {
		data = append(data, bytes.Repeat([]byte{byte(i % 251)}, verityBlock)...)
	}
	sb := data[1024:]
	binary.LittleEndian.PutUint32(sb, 0xe0f5e1e2)
	sb[12] = 12
	binary.LittleEndian.PutUint32(sb[36:], uint32(n)) // #nosec G115 -- a test's few blocks
	return data
}

// verityTree is the dm-verity tree of blocks as dm-verity lays it out (verity_ctr): each level the
// SHA-256 of each block of the one below, packed into blocks filled out with zeroes, the top level
// first, until a level is one block.
func verityTree(blocks []byte) []byte {
	if len(blocks) == verityBlock {
		return nil
	}
	var level []byte
	for b := range slices.Chunk(blocks, verityBlock) {
		sum := sha256.Sum256(b)
		level = append(level, sum[:]...)
	}
	level = append(level, make([]byte, (verityBlock-len(level)%verityBlock)%verityBlock)...)
	return append(verityTree(level), level...)
}

// usrImageOf writes image to a file and returns its path.
func usrImageOf(t *testing.T, image []byte) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "initrd.usr")
	if err := os.WriteFile(path, image, 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func hash(t *testing.T, s string) [sha256.Size]byte {
	t.Helper()
	b, err := hex.DecodeString(s)
	if err != nil || len(b) != sha256.Size {
		t.Fatalf("%q is not a SHA-256 digest", s)
	}
	return [sha256.Size]byte(b)
}

// The root hash of an image is its tree's, as veritysetup computes it (2.8.9, format 1, sha256,
// 4096-byte blocks, no salt), where the host has none to ask: one data block's own digest, for a
// tree of no levels; the top of one level, part of a block and a whole one; and the top of two.
func TestAUsrImagesRootHashIsVeritysetups(t *testing.T) {
	for n, root := range map[int]string{
		1:   "78aa25b30cc2a62b423a9d63170e4779f2c296fc482b9dfffd061217a11d1c05",
		2:   "a52db37c494c6d8f2e54553a605e614b157dfa3d71f4c1f5e6f33bc521b9cf74",
		128: "76c015faa60e57b103f72fd9b5bc0f1a9b9dd62d9b66c42fb9e8ed322512060a",
		129: "b05ab71005b537dd475a21712428e8ae8303483155a66d988ce016fecf205b8e",
		300: "7bbf288da6ae145c89cd2515f5b8a3dd1c8f00cf8978df250bc6da6de4b3596e",
	} {
		data := erofsData(n)
		if got, err := UsrImageRootHash(usrImageOf(t, append(data, verityTree(data)...))); err != nil || got != hash(t, root) {
			t.Errorf("%d blocks: root hash %x (%v), want %s", n, got, err, root)
		}
	}
}

// Against veritysetup itself, where the host has it: the image it formats is the one
// UsrImageRootHash reads, for trees of no level to three.
func TestAUsrImagesRootHashIsTheOneVeritysetupFormats(t *testing.T) {
	veritysetup, err := exec.LookPath("veritysetup")
	if err != nil {
		t.Skip("no veritysetup on this host")
	}
	for _, n := range []int{1, 2, 128, 129, 16385} {
		t.Run(fmt.Sprint(n), func(t *testing.T) {
			path := usrImageOf(t, erofsData(n))
			out, err := exec.Command(veritysetup, "format", "--format=1", "--hash=sha256", "--salt=-", "--no-superblock",
				"--data-block-size=4096", "--hash-block-size=4096", fmt.Sprintf("--data-blocks=%d", n),
				fmt.Sprintf("--hash-offset=%d", n*verityBlock), path, path).CombinedOutput() // #nosec G204 -- the test's image
			if err != nil {
				t.Fatalf("veritysetup format: %v\n%s", err, out)
			}
			root := regexp.MustCompile(`Root hash:\s+([0-9a-f]{64})`).FindSubmatch(out)
			if root == nil {
				t.Fatalf("veritysetup said no root hash:\n%s", out)
			}
			if got, err := UsrImageRootHash(path); err != nil || got != hash(t, string(root[1])) {
				t.Errorf("root hash %x (%v), veritysetup's %s", got, err, root[1])
			}
		})
	}
}

// An image the guest could not map, or would read EIO from, is refused, saying why.
func TestAUsrImageThatIsNotDataAndItsTreeIsRefused(t *testing.T) {
	data := erofsData(300)
	image := append(slices.Clone(data), verityTree(data)...)
	with := func(edit func(b []byte) []byte) []byte { return edit(slices.Clone(image)) }
	put := func(at int, v ...byte) func(b []byte) []byte {
		return func(b []byte) []byte { copy(b[at:], v); return b }
	}
	for _, tc := range []struct {
		name  string
		image []byte
		want  string
	}{
		{"not EROFS", with(put(1024, 0)), "not an EROFS image"},
		{"EROFS of 512-byte blocks", with(put(1024+12, 9)), "of 512-byte blocks"},
		{"EROFS of no blocks", with(put(1024+36, 0, 0, 0, 0)), "of no blocks"},
		// The superblock is hashed with the rest, so a count it says is a tree that is not the data's.
		{"EROFS of fewer blocks than the image", with(put(1024+36, 43, 1)), "is 1245184 bytes, and an EROFS image of 299 blocks with its dm-verity tree is 1241088"},
		{"a block short", image[:len(image)-verityBlock], "is 1241088 bytes"},
		{"a block over", append(slices.Clone(image), make([]byte, verityBlock)...), "is 1249280 bytes"},
		{"no tree", data, "is 1228800 bytes, and an EROFS image of 300 blocks with its dm-verity tree is 1245184"},
		{"a data block changed", with(put(299*verityBlock, 1)), "its dm-verity tree is not of its data"},
		{"the tree's top changed", with(put(300*verityBlock+sha256.Size, 1)), "its dm-verity tree is not of its data"},
		{"the tree's last level changed", with(put(len(image)-1, 1)), "its dm-verity tree is not of its data"},
		{"shorter than its first block", image[:verityBlock-1], "reading its EROFS superblock"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			path := usrImageOf(t, tc.image)
			if _, err := UsrImageRootHash(path); err == nil || !strings.Contains(err.Error(), tc.want) || !strings.Contains(err.Error(), path) {
				t.Errorf("UsrImageRootHash = %v, want an error naming %s: %q", err, path, tc.want)
			}
		})
	}
	missing := filepath.Join(t.TempDir(), "initrd.usr")
	if _, err := UsrImageRootHash(missing); err == nil || !strings.Contains(err.Error(), missing) {
		t.Errorf("a missing image: %v", err)
	}
}

// The /usr image is a read-only raw disk of serial usr on its own slot, for a boot and a restore
// alike, over a node named by its root hash, and opened as a place's layers are: io_uring, its
// pages left in the host's cache at a restore. A machine without one has no such disk.
func TestAUsrImageIsADiskTheInitrdFindsByItsSerial(t *testing.T) {
	s := spec(t)
	if args, err := s.Args(); err != nil || strings.Contains(strings.Join(args, " "), "serial=usr") {
		t.Fatalf("a machine without a /usr image: %v, %v", args, err)
	}
	s.Initrd = "/initrd"
	s.UsrImage = UsrImage{Path: "/var/lib/spin/initrd,img.usr", RootHash: hash(t, "7bbf288da6ae145c89cd2515f5b8a3dd1c8f00cf8978df250bc6da6de4b3596e")}
	s.Places = []Place{{Serial: "root"}}
	for _, restore := range []bool{false, true} {
		s.Restore = restore
		args, err := s.Args()
		if err != nil {
			t.Fatal(err)
		}
		i := slices.Index(args, "virtio-blk-pci,id=usr,drive=usr-7bbf288da6ae145c89cd2515f5b,serial=usr,disable-legacy=on,addr=0x1b")
		if i < 2 || args[i-1] != "-device" || args[i-3] != "-blockdev" {
			t.Fatalf("restore %t: no /usr disk after its node: %q", restore, args)
		}
		var node map[string]any
		if err := json.Unmarshal([]byte(args[i-2]), &node); err != nil {
			t.Fatal(err)
		}
		want := map[string]any{"driver": "raw", "node-name": "usr-7bbf288da6ae145c89cd2515f5b", "read-only": true,
			"file": map[string]any{"driver": "file", "node-name": "usr-f", "filename": "/var/lib/spin/initrd,img.usr",
				"aio": "io_uring", "read-only": true, "drop-cache": false}}
		if !reflect.DeepEqual(node, want) {
			t.Errorf("restore %t: the /usr image's node is %v, want %v", restore, node, want)
		}
	}
}

// With a TPM, the firmware measures the /usr image's root hash into PCR 9 after the initrd, in an
// event of its own tag: what it measured without one is unchanged before it, and PCR 9 is
// extended with the root hash last.
func TestATPMMeasuresTheUsrImagesRootHashAfterTheInitrd(t *testing.T) {
	s := spec(t)
	s.Initrd = "/initrd"
	s.TPM = TPM{SWTPM: "/swtpm", State: "/tpm", FD: 3, Kernel: [32]byte{1}, Initrd: [32]byte{2}}
	without, nine := s.TPMEvents(), s.PCRs(PCRBanks[1])[9]
	s.UsrImage = UsrImage{Path: "/initrd.usr", RootHash: [32]byte{3}}
	events := s.TPMEvents()
	want := TPMEvent{PCR: 9, Type: EvEventTag, Digest: [32]byte{3},
		Data: []byte("\xa6\xc2\x0a\x27\x26\x00\x00\x00Linux initrd /usr dm-verity root hash\x00")}
	if len(events) != 4 || !reflect.DeepEqual(events[:3], without) || !reflect.DeepEqual(events[3], want) {
		t.Fatalf("events %+v, want %+v and then %+v", events, without, want)
	}
	root := [32]byte{3}
	if got, want := s.PCRs(PCRBanks[1])[9], sha256.Sum256(append(nine, root[:]...)); !bytes.Equal(got, want[:]) {
		t.Errorf("PCR 9 %x, want the initrd's %x extended with the root hash, %x", got, nine, want)
	}
	args, err := s.Args()
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasSuffix(argValue(args, "-fw_cfg"), fmt.Sprintf(" 09 00000006 %x %x", root, want.Data)) {
		t.Errorf("-fw_cfg %s does not hand qboot the /usr image's event last", argValue(args, "-fw_cfg"))
	}
	// A restore's firmware never runs.
	s.Restore = true
	if got := s.TPMEvents(); got != nil {
		t.Errorf("a restore measures %v", got)
	}
}
