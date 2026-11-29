// SPDX-License-Identifier: Apache-2.0

package cpio

import (
	"bytes"
	"os/exec"
	"strconv"
	"strings"
	"testing"
)

// read is the archive as init/initramfs.c reads it: each header where the one before left off,
// rounded up to four bytes, its thirteen hex fields, the name and the data, up to TRAILER!!!. A
// field of the header it reads is the entry's: nlink and the ino, besides what an Entry holds, and
// zero, the sum of the fields an archive of root's files made at no time leaves at 0: the owner,
// the time, the device the file came from, and the check, which newc has none of.
type read struct {
	Entry
	ino, nlink, zero uint64
}

func readNewc(t *testing.T, a []byte) []read {
	t.Helper()
	var got []read
	align := func(n int) int { return (n + 3) &^ 3 }
	for at := 0; ; {
		if len(a) < at+110 || string(a[at:at+6]) != "070701" {
			t.Fatalf("no newc header at byte %d of %d", at, len(a))
		}
		field := func(i int) uint64 {
			v, err := strconv.ParseUint(string(a[at+6+8*i:at+14+8*i]), 16, 32)
			if err != nil {
				t.Fatalf("field %d of the header at %d: %v", i, at, err)
			}
			return v
		}
		size, namesize := int(field(6)), int(field(11))
		name := string(a[at+110 : at+110+namesize-1])
		if a[at+110+namesize-1] != 0 {
			t.Fatalf("%s's name is not NUL-terminated", name)
		}
		data := align(at + 110 + namesize)
		r := read{Entry: Entry{Name: name, Mode: uint32(field(1)), RdevMajor: uint32(field(9)), RdevMinor: uint32(field(10)),
			Data: a[data : data+size]}, ino: field(0), nlink: field(4), zero: field(2) + field(3) + field(5) + field(7) + field(8) + field(12)}
		// The padding is zeros: after the trailer they are what the kernel skips to the next archive.
		for _, pad := range [][2]int{{at + 110 + namesize, data}, {data + size, align(data + size)}} {
			if nonzero := strings.Trim(string(a[pad[0]:pad[1]]), "\x00"); nonzero != "" {
				t.Errorf("%s is padded with %q", name, nonzero)
			}
		}
		at = align(data + size)
		if name == "TRAILER!!!" {
			if at != len(a) {
				t.Errorf("%d bytes after the trailer", len(a)-at)
			}
			return append(got, r)
		}
		got = append(got, r)
	}
}

// What Newc writes is what the kernel's reader finds: every entry, in order, with its mode, device,
// content and a link count of its own, owned by root, padded with zeros, and the trailer last.
func TestANewcArchiveHoldsEachEntryAsTheKernelReadsIt(t *testing.T) {
	entries := []Entry{
		{Name: "dev", Mode: 0o040755},
		{Name: "dev/console", Mode: 0o020600, RdevMajor: 5, RdevMinor: 1},
		{Name: "init", Mode: 0o120777, Data: []byte("usr/lib/systemd/systemd")},
		{Name: "etc/a.conf", Mode: 0o100644, Data: []byte("five\n")},
	}
	got := readNewc(t, Newc(entries))
	if len(got) != len(entries)+1 || got[len(got)-1].Name != "TRAILER!!!" {
		t.Fatalf("read %d entries, want %d and the trailer: %+v", len(got), len(entries), got)
	}
	if tr := got[len(got)-1]; tr.ino != 0 || tr.zero != 0 || tr.Mode != 0 || len(tr.Data) != 0 {
		t.Errorf("the trailer reads %+v, want every field 0", tr)
	}
	for i, e := range entries {
		g := got[i]
		nlink := uint64(1)
		if e.Name == "dev" {
			nlink = 2
		}
		if g.Name != e.Name || g.Mode != e.Mode || g.RdevMajor != e.RdevMajor || g.RdevMinor != e.RdevMinor ||
			!bytes.Equal(g.Data, e.Data) || g.nlink != nlink || g.zero != 0 || g.ino != uint64(i+1) {
			t.Errorf("entry %d reads %+v, want %+v with nlink %d and inode %d", i, g, e, nlink, i+1)
		}
	}
}

func TestANewcArchiveIsWhatCpioReads(t *testing.T) {
	if _, err := exec.LookPath("cpio"); err != nil {
		t.Skip("no cpio on this host to read the archive back")
	}
	a := Newc([]Entry{
		{Name: "dev", Mode: 0o040755},
		{Name: "init", Mode: 0o100755, Data: []byte("#!/bin/sh\n")},
	})
	list := exec.Command("cpio", "-itv", "--quiet")
	list.Stdin = bytes.NewReader(a)
	out, err := list.CombinedOutput()
	if err != nil {
		t.Fatalf("cpio refused the archive: %v\n%s", err, out)
	}
	for _, want := range []string{"drwxr-xr-x", "dev", "-rwxr-xr-x", "init"} {
		if !bytes.Contains(out, []byte(want)) {
			t.Errorf("cpio -itv does not list %q:\n%s", want, out)
		}
	}
}
