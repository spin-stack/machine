// SPDX-License-Identifier: Apache-2.0

package elftest

import (
	"bytes"
	"debug/elf"
	"testing"
)

// Kernel and Object are each a valid ELF that debug/elf opens, and an Object carries each decoder's
// source in a .rodata manifest, which build.ObjectDecoders reads back.
func TestKernelAndObjectAreValidELF(t *testing.T) {
	for name, b := range map[string][]byte{
		"kernel with a reloc": Kernel([]uint32{18, 19}, []byte{1, 2, 3, 4}),
		"kernel without one":  Kernel([]uint32{6}, nil),
		"object with sources": Object("decoders/exec.lua", "decoders/net.lua"),
		"object without any":  Object(),
		"object stale":        ObjectStaleManifest("decoders/ghost.lua"),
	} {
		f, err := elf.NewFile(bytes.NewReader(b))
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		_ = f.Close()
	}
	f, err := elf.NewFile(bytes.NewReader(Object("decoders/net.lua")))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = f.Close() }()
	s := f.Section(".rodata")
	if s == nil {
		t.Fatal("an object carries no .rodata")
	}
	d, err := s.Data()
	if err != nil || !bytes.Contains(d, []byte("decoders/net.lua")) {
		t.Errorf(".rodata = %q, %v", d, err)
	}
}
