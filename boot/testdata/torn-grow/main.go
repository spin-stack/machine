// SPDX-License-Identifier: Apache-2.0

// torn-grow grows an ext4 online to its whole disk, as spin's supervisor does, and stops in the
// middle of a grow, which no command in the image can do: resize2fs opens the mounted disk for
// writing, which this kernel refuses, and cannot be timed.
//
//	torn-grow grow DISK DIRECTORY        grows the filesystem mounted on DIRECTORY
//	torn-grow tear DISK DIRECTORY        leaves on DISK what a machine stopped in a grow leaves: the
//	                                     journal alone has a size the grow passed through
//	torn-grow superblock DISK DIRECTORY  the same, with the superblock written home and the group
//	                                     descriptors still in the journal alone
package main

import (
	"encoding/binary"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strconv"
	"syscall"
	"unsafe"
)

const (
	blockSize = 4096
	// small is the base image's size in blocks, in 9 groups, and full those groups filled: the first
	// step of a grow, which adds none.
	small = 279808
	full  = 9 * 32768

	ioctlResize   = 0x40086610 // EXT4_IOC_RESIZE_FS
	ioctlShutdown = 0x8004587d // EXT4_IOC_SHUTDOWN
	logFlush      = 1          // EXT4_GOING_FLAGS_LOGFLUSH
)

var errEnded = errors.New("the grow ended before it was stopped")

func main() {
	if len(os.Args) != 4 {
		fmt.Fprintln(os.Stderr, "usage: torn-grow grow|tear|superblock DISK DIRECTORY")
		os.Exit(2)
	}
	var err error
	switch verb, disk, dir := os.Args[1], os.Args[2], os.Args[3]; verb {
	case "grow":
		err = grow(disk, dir, 1)
	case "tear", "superblock":
		// A grow that reached its end before the shutdown wrote itself home: another is stopped.
		for range 10 {
			if err = tear(disk, dir, verb == "superblock"); !errors.Is(err, errEnded) {
				break
			}
		}
	default:
		err = fmt.Errorf("no verb %q", verb)
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "torn-grow:", err)
		os.Exit(1)
	}
}

// grow grows the filesystem on dir to the part-th part of disk.
func grow(disk, dir string, part int64) error {
	d, err := os.Open(disk)
	if err != nil {
		return err
	}
	defer func() { _ = d.Close() }()
	size, err := d.Seek(0, 2)
	if err != nil {
		return err
	}
	mounted, err := os.Open(dir)
	if err != nil {
		return err
	}
	defer func() { _ = mounted.Close() }()
	to := uint64(size / part / blockSize)
	return ioctl(mounted, ioctlResize, unsafe.Pointer(&to))
}

// tear makes a small ext4 on disk and starts to grow it to half of disk, so that whatever size
// the grow is stopped at, disk has room for another. Once the grow has added groups, it
// commits the journal and shuts the filesystem down with nothing of that written home.
func tear(disk, dir string, superblockHome bool) error {
	if err := run("mkfs.ext4", "-q", "-F", "-b", strconv.Itoa(blockSize), "-J", "size=64", disk, strconv.Itoa(small)); err != nil {
		return err
	}
	if err := run("mount", "-t", "ext4", disk, dir); err != nil {
		return err
	}
	super, err := stopGrow(disk, dir)
	if err := errors.Join(err, run("umount", dir)); err != nil {
		return err
	}
	home, err := os.OpenFile(disk, os.O_RDWR|syscall.O_DIRECT, 0)
	if err != nil {
		return err
	}
	defer func() { _ = home.Close() }()
	at, err := readSuper(home)
	if err != nil {
		return err
	}
	fmt.Printf("torn-grow: %d blocks at home, %d in the journal\n", blocks(at), blocks(super))
	if blocks(at) != small {
		return errEnded
	}
	if superblockHome {
		_, err = home.WriteAt(super, 0)
	}
	return err
}

// stopGrow shuts dir's filesystem down in a grow and returns the block the superblock is in as the
// grow left it: ext4 reads and writes it through the disk's page cache.
func stopGrow(disk, dir string) ([]byte, error) {
	cached, err := os.Open(disk)
	if err != nil {
		return nil, err
	}
	defer func() { _ = cached.Close() }()
	mounted, err := os.Open(dir)
	if err != nil {
		return nil, err
	}
	defer func() { _ = mounted.Close() }()

	ended := make(chan error, 1)
	go func() { ended <- grow(disk, dir, 2) }()
	for n := uint64(small); n <= full; {
		super, err := readSuper(cached)
		if err != nil {
			return nil, err
		}
		n = blocks(super)
		select {
		case err := <-ended:
			return nil, errors.Join(errEnded, err)
		default:
		}
	}
	flag := uint32(logFlush)
	if err := ioctl(mounted, ioctlShutdown, unsafe.Pointer(&flag)); err != nil {
		return nil, fmt.Errorf("shutting %s down: %w", dir, err)
	}
	// The shutdown fails the grow.
	if err := <-ended; err == nil {
		return nil, errEnded
	}
	return readSuper(cached)
}

// readSuper is the disk's first block, at an address a direct read takes.
func readSuper(f *os.File) ([]byte, error) {
	b := make([]byte, 2*blockSize)
	off := (blockSize - int(uintptr(unsafe.Pointer(&b[0]))%blockSize)) % blockSize
	b = b[off : off+blockSize]
	_, err := f.ReadAt(b, 0)
	return b, err
}

// blocks is s_blocks_count_lo of the superblock, which is 1024 bytes into the disk.
func blocks(b []byte) uint64 { return uint64(binary.LittleEndian.Uint32(b[1024+4:])) }

func ioctl(f *os.File, request uintptr, arg unsafe.Pointer) error {
	if _, _, errno := syscall.Syscall(syscall.SYS_IOCTL, f.Fd(), request, uintptr(arg)); errno != 0 {
		return errno
	}
	return nil
}

func run(name string, args ...string) error {
	if out, err := exec.Command(name, args...).CombinedOutput(); err != nil {
		return fmt.Errorf("%s %v: %w: %s", name, args, err, out)
	}
	return nil
}
