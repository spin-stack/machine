// SPDX-License-Identifier: Apache-2.0

// Package cpio writes the archive the kernel unpacks an initramfs from: cpio's "new ASCII" format
// (newc), the one format init/initramfs.c reads. The boot probes' diagnostic initrds are one, and
// so is what the lab's bootchart edit appends to a shirudo machine's initrd.
package cpio

import (
	"bytes"
	"fmt"
)

// Entry is one file of an archive: a directory, a regular file whose content is Data, a symlink
// whose target is Data, or a device node RdevMajor:RdevMinor. Mode holds the type bits with the
// permissions, as stat's st_mode does.
type Entry struct {
	Name                 string
	Mode                 uint32
	RdevMajor, RdevMinor uint32
	Data                 []byte
}

// Newc is entries in newc: a 110-byte hex header for each, its name and its data each padded to
// four bytes, and the TRAILER!!! entry that ends the archive. Every entry is owned by root.
func Newc(entries []Entry) []byte {
	var b bytes.Buffer
	pad := func() {
		for b.Len()%4 != 0 {
			b.WriteByte(0)
		}
	}
	write := func(ino int, e Entry) {
		nlink := 1
		if e.Mode&0o170000 == 0o040000 {
			nlink = 2
		}
		fmt.Fprintf(&b, "070701%08X%08X%08X%08X%08X%08X%08X%08X%08X%08X%08X%08X%08X",
			ino, e.Mode, 0, 0, nlink, 0, len(e.Data), 0, 0, e.RdevMajor, e.RdevMinor, len(e.Name)+1, 0)
		b.WriteString(e.Name)
		b.WriteByte(0)
		pad()
		b.Write(e.Data)
		pad()
	}
	for i, e := range entries {
		write(i+1, e)
	}
	write(0, Entry{Name: "TRAILER!!!"})
	return b.Bytes()
}
