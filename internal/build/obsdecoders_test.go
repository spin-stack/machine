// SPDX-License-Identifier: Apache-2.0

package build

import (
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/spin-stack/machine/internal/elftest"
)

// ObjectDecoders reads the decoder sources from an object's manifests, sorted and de-duplicated; an
// object with no manifest has none, and a file that is not an ELF is refused rather than read as
// having none (spin-stack/machine#1265).
func TestObjectDecoders(t *testing.T) {
	dir := t.TempDir()
	write := func(name string, body []byte) string {
		t.Helper()
		p := filepath.Join(dir, name)
		if err := os.WriteFile(p, body, 0o644); err != nil {
			t.Fatal(err)
		}
		return p
	}
	obj := write("kernel-obs.o", elftest.Object("decoders/net.lua", "decoders/exec.lua", "decoders/net.lua"))
	got, err := ObjectDecoders(obj)
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{"decoders/exec.lua", "decoders/net.lua"}; !slices.Equal(got, want) {
		t.Errorf("ObjectDecoders = %v, want %v", got, want)
	}
	// An object with an empty .rodata manifest names no decoder, as a decoderless object does not.
	if got, err := ObjectDecoders(write("empty.o", elftest.Object(""))); err != nil || got != nil {
		t.Errorf("ObjectDecoders of an empty-source manifest = %v, %v", got, err)
	}
	if got, err := ObjectDecoders(write("spin-seal.o", elftest.Object())); err != nil || got != nil {
		t.Errorf("ObjectDecoders of a decoderless object = %v, %v", got, err)
	}
	// A manifest that carries the magic but a version this reader does not know is skipped, not read
	// as a decoder: the magic and the version must both match, not either.
	if got, err := ObjectDecoders(write("stale.o", elftest.ObjectStaleManifest("decoders/ghost.lua"))); err != nil || got != nil {
		t.Errorf("ObjectDecoders of a stale-version manifest = %v, %v", got, err)
	}
	// An ELF with no .rodata at all (a kernel, here) names none.
	if got, err := ObjectDecoders(write("none.o", elftest.Kernel([]uint32{18}, nil))); err != nil || got != nil {
		t.Errorf("ObjectDecoders of an object without .rodata = %v, %v", got, err)
	}
	if _, err := ObjectDecoders(write("not.o", []byte("this is not an ELF"))); err == nil {
		t.Errorf("ObjectDecoders read a non-ELF as an object")
	}
}

// cString is the NUL-terminated string at the start of its bytes, and the whole of them when none
// terminates it, as a manifest's fixed field is read.
func TestCString(t *testing.T) {
	for in, want := range map[string]string{"exec\x00\x00\x00": "exec", "": "", "nonul": "nonul"} {
		if got := cString([]byte(in)); got != want {
			t.Errorf("cString(%q) = %q, want %q", in, got, want)
		}
	}
}
