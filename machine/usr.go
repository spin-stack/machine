// SPDX-License-Identifier: Apache-2.0

package machine

import (
	"bufio"
	"bytes"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math/bits"
	"os"

	"github.com/spin-stack/machine/qmp"
)

// UsrImage is the initrd's /usr as a disk: an EROFS image of it with its dm-verity tree after it,
// which the initrd's /init maps through dm-verity and mounts on /usr, so the kernel unpacks a small
// archive and the boot reads only the pages of /usr it touches (#1067).
//
// The image is the EROFS image, of 4096-byte blocks, and directly after its last block the
// dm-verity hash tree of it: format 1, SHA-256, data and hash blocks of 4096 bytes, an empty salt
// and no verity superblock, the tree's top level first, as `veritysetup format --no-superblock
// --salt=- --hash-offset=<the image's size>` writes it.
type UsrImage struct {
	// Path is the image, which QEMU reads for as long as the machine runs: a restore is given it
	// too.
	Path string
	// RootHash is the root of the image's dm-verity tree (UsrImageRootHash), which the initrd
	// carries for /init to map it by: the guest reads no block of the image that does not hash to
	// it. The machine's record names the image by it, and a TPM measures it into PCR 9 after the
	// initrd (Spec.TPMEvents). The caller keeps it once a file and not once a machine, as it keeps
	// the initrd's digest (Kept, VerityTree).
	RootHash [sha256.Size]byte
}

// verityBlock is the size of the image's blocks, EROFS's and the dm-verity tree's.
const verityBlock = 4096

// verityFanout is how many SHA-256 digests a block of the tree holds.
const verityFanout = verityBlock / sha256.Size

// UsrImageRootHash is the root hash of the dm-verity tree of the /usr image at path (UsrImage),
// computed from the image's data and never read from beside it. It refuses an image that is not an
// EROFS image of 4096-byte blocks followed by exactly its tree, and one whose tree is not of its
// data: a guest would read EIO from it.
func UsrImageRootHash(path string) ([sha256.Size]byte, error) {
	return VerityTree.of(path)
}

// verityRoot is UsrImageRootHash of the image f.
func verityRoot(f *os.File) ([sha256.Size]byte, error) {
	var root [sha256.Size]byte
	data, err := erofsBlocks(f)
	if err != nil {
		return root, fmt.Errorf("the /usr image %s: %w", f.Name(), err)
	}
	st, err := f.Stat()
	if err != nil {
		return root, err
	}
	levels := verityLevels(data)
	tree := int64(0)
	for _, n := range levels {
		tree += n
	}
	if want := (data + tree) * verityBlock; st.Size() != want {
		return root, fmt.Errorf("the /usr image %s is %d bytes, and an EROFS image of %d blocks with its dm-verity tree is %d",
			f.Name(), st.Size(), data, want)
	}
	digests, err := blockDigests(io.NewSectionReader(f, 0, data*verityBlock), data)
	if err != nil {
		return root, fmt.Errorf("hashing %s: %w", f.Name(), err)
	}
	// Each level is the blocks of the digests of the one below it, the data's first, and the tree
	// keeps them top first: the level of one block, whose digest is the root.
	built := make([][]byte, len(levels))
	for i := range levels {
		built[len(levels)-1-i] = hashBlocks(digests)
		digests, err = blockDigests(bytes.NewReader(built[len(levels)-1-i]), levels[i])
		if err != nil {
			return root, err
		}
	}
	stored := make([]byte, tree*verityBlock)
	if _, err := f.ReadAt(stored, data*verityBlock); err != nil {
		return root, fmt.Errorf("reading the dm-verity tree of %s: %w", f.Name(), err)
	}
	if !bytes.Equal(stored, bytes.Join(built, nil)) {
		return root, fmt.Errorf("the /usr image %s: its dm-verity tree is not of its data", f.Name())
	}
	return [sha256.Size]byte(digests), nil
}

// erofsBlocks is the size of the EROFS image at the start of f in 4096-byte blocks, as its
// superblock in its first block says (fs/erofs/erofs_fs.h): 1024 bytes in, its magic, the block
// size as a shift at 12, and the count at 36. An image of 16 TiB or more, which counts the rest of
// its blocks elsewhere, is refused by its size.
func erofsBlocks(f *os.File) (int64, error) {
	first := make([]byte, verityBlock)
	if _, err := f.ReadAt(first, 0); err != nil {
		return 0, fmt.Errorf("reading its EROFS superblock: %w", err)
	}
	sb := first[1024:]
	blocks := int64(binary.LittleEndian.Uint32(sb[36:]))
	switch {
	case binary.LittleEndian.Uint32(sb) != 0xe0f5e1e2:
		return 0, errors.New("not an EROFS image")
	case sb[12] != 12:
		return 0, fmt.Errorf("an EROFS image of %d-byte blocks, and dm-verity checks the image in blocks of %d", uint64(1)<<sb[12], verityBlock)
	case blocks == 0:
		return 0, errors.New("an EROFS image of no blocks, whose superblock is in its first")
	}
	return blocks, nil
}

// verityLevels is the number of blocks of each level of the tree of n data blocks, the level over
// the data first and the top, of one block, last: none for one data block, whose digest is the
// root (dm-verity's verity_ctr). A level is at most half the one below it, so there are fewer
// levels than n has bits.
func verityLevels(n int64) []int64 {
	var levels []int64
	for range bits.Len64(uint64(n)) { // #nosec G115 -- a count of blocks, never negative
		if n <= 1 {
			break
		}
		n = (n + verityFanout - 1) / verityFanout
		levels = append(levels, n)
	}
	return levels
}

// blockDigests is the SHA-256 of each of the n blocks r reads.
func blockDigests(r io.Reader, n int64) ([]byte, error) {
	br := bufio.NewReaderSize(r, 1<<20) // mutate-exempt: how much is read at once is speed, not what is hashed
	block := make([]byte, verityBlock)
	digests := make([]byte, 0, n*sha256.Size)
	for range n {
		if _, err := io.ReadFull(br, block); err != nil {
			return nil, err
		}
		sum := sha256.Sum256(block)
		digests = append(digests, sum[:]...)
	}
	return digests, nil
}

// hashBlocks is digests packed into blocks of the tree, the last filled out with zeroes.
func hashBlocks(digests []byte) []byte {
	if r := len(digests) % verityBlock; r != 0 {
		digests = append(digests, make([]byte, verityBlock-r)...)
	}
	return digests
}

// slotUsr is the /usr image's disk, after every place and the hotplug controller.
const slotUsr = 0x1b

// usrSerial is the serial the initrd's /init finds the /usr image's disk by, and its device's id.
const usrSerial = "usr"

// usrNode is the node the /usr image's disk reads, named by as much of its root hash as a node
// name holds (31 bytes): the device's drive is the node, so the machine's record names the image
// by it (QEMU.Target) and a checkpoint is never resumed onto another /usr.
func usrNode(root [sha256.Size]byte) string { return ("usr-" + hex.EncodeToString(root[:]))[:31] }

// appendUsrImage is the /usr image's disk: the file, read-only and raw, the guest's for as long as
// it runs, so a restore has it as a boot does. drop-cache off, as a place's layers have it
// (addImages): QEMU would otherwise drop the image, which every machine on the host reads, from
// the host's page cache at every restore.
func (s Spec) appendUsrImage(args []string) ([]string, error) {
	if s.UsrImage.Path == "" {
		return args, nil
	}
	node := usrNode(s.UsrImage.RootHash)
	raw, err := json.Marshal(qmp.RawNode{NodeName: node, ReadOnly: true,
		File: qmp.Inline(qmp.FileNode{NodeName: usrSerial + "-f", Filename: s.UsrImage.Path, AIO: "io_uring", ReadOnly: true})})
	if err != nil {
		return nil, fmt.Errorf("encoding the /usr image's disk: %w", err)
	}
	return append(args, "-blockdev", string(raw), "-device",
		fmt.Sprintf("virtio-blk-pci,id=%s,drive=%s,serial=%s,%s,addr=0x%x", usrSerial, node, usrSerial, virtioModern, slotUsr)), nil
}
