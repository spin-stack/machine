// SPDX-License-Identifier: Apache-2.0

// Package elftest writes the smallest ELF files tests of what reads one need: a kernel entered
// through PVH (its Xen notes and its .data.reloc), and a BPF upatch object (the decoder manifests
// in its .rodata).
package elftest

import (
	"bytes"
	"debug/elf"
	"encoding/binary"
)

// Kernel is a 64-bit ELF with a PT_NOTE segment holding a "Xen" note of each type in notes, and,
// unless reloc is nil, a .data.reloc section holding reloc.
func Kernel(notes []uint32, reloc []byte) []byte {
	var note bytes.Buffer
	for _, n := range notes {
		desc := make([]byte, 12) // PHYS32_RELOC's alignment, minimum and maximum; the others read 4
		_ = binary.Write(&note, binary.LittleEndian, [3]uint32{4, uint32(len(desc)), n})
		note.WriteString("Xen\x00")
		note.Write(desc)
	}
	const ehsize, phsize, shsize = 64, 56, 64
	noteOff := uint64(ehsize + phsize)
	relocOff := noteOff + uint64(note.Len())
	strtab := []byte("\x00.data.reloc\x00.shstrtab\x00")
	strOff := relocOff + uint64(len(reloc))
	shOff := strOff + uint64(len(strtab))

	sections := []elf.Section64{{}}
	if reloc != nil {
		sections = append(sections, elf.Section64{Name: 1, Type: uint32(elf.SHT_PROGBITS), Flags: uint64(elf.SHF_ALLOC | elf.SHF_WRITE), Off: relocOff, Size: uint64(len(reloc)), Addralign: 4}) // mutate-exempt: build.SelfRandomizing reads .data.reloc by offset and size, and a section's alignment changes neither
	}
	sections = append(sections, elf.Section64{Name: 13, Type: uint32(elf.SHT_STRTAB), Off: strOff, Size: uint64(len(strtab)), Addralign: 1}) // mutate-exempt: debug/elf finds the string table by Shstrndx, never by its own name or alignment

	var b bytes.Buffer
	h := elf.Header64{
		Type: uint16(elf.ET_EXEC), Machine: uint16(elf.EM_X86_64), Version: uint32(elf.EV_CURRENT),
		Phoff: ehsize, Shoff: shOff, Ehsize: ehsize, Phentsize: phsize, Phnum: 1,
		Shentsize: shsize, Shnum: uint16(len(sections)), Shstrndx: uint16(len(sections) - 1),
	}
	copy(h.Ident[:], elf.ELFMAG)
	h.Ident[elf.EI_CLASS], h.Ident[elf.EI_DATA], h.Ident[elf.EI_VERSION] = byte(elf.ELFCLASS64), byte(elf.ELFDATA2LSB), byte(elf.EV_CURRENT)
	_ = binary.Write(&b, binary.LittleEndian, h)
	_ = binary.Write(&b, binary.LittleEndian, elf.Prog64{Type: uint32(elf.PT_NOTE), Off: noteOff, Filesz: uint64(note.Len()), Align: 4}) // mutate-exempt: machine.hasXenNote pads names and descriptors to 4 bytes, as x86's vmlinux notes are, and reads no p_align
	b.Write(note.Bytes())
	b.Write(reloc)
	b.Write(strtab)
	for _, s := range sections {
		_ = binary.Write(&b, binary.LittleEndian, s)
	}
	return b.Bytes()
}

// Object is a 64-bit relocatable BPF ELF as shirudo-build compiles a upatch, carrying a .rodata
// section with one struct decoder_manifest per decoder in sources, each naming that decoder in its
// .source. With no sources the object carries no decoder, as spin-seal does. Only the manifest's
// magic, version and source are set: enough for build.ObjectDecoders, which reads no more.
func Object(sources ...string) []byte { return object(1, sources) }

// ObjectStaleManifest is an Object of a single manifest that carries the manifest magic but a
// version build.ObjectDecoders does not read, as a newer shirudo-build might write: the decoder it
// names must be skipped, not read back.
func ObjectStaleManifest(source string) []byte {
	return object(2, []string{source}) // mutate-exempt: any version but 1 is one ObjectDecoders does not read; the value is not read back
}

func object(version uint16, sources []string) []byte {
	const manifestSize, magic, sourceOff = 192, 0x44434544, 96
	const sourceLen = 64 // mutate-exempt: ObjectDecoders reads decoderSourceLen bytes from sourceOff; a wider copy bound here, past the short source, changes nothing it reads back
	var rodata bytes.Buffer
	for _, s := range sources {
		m := make([]byte, manifestSize)
		binary.LittleEndian.PutUint32(m[0:], magic)
		binary.LittleEndian.PutUint16(m[4:], version)
		copy(m[sourceOff:sourceOff+sourceLen], s)
		rodata.Write(m)
	}
	const ehsize, shsize = 64, 64
	strtab := []byte("\x00.rodata\x00.shstrtab\x00")
	rodataOff := uint64(ehsize)
	strOff := rodataOff + uint64(rodata.Len())
	shOff := strOff + uint64(len(strtab))
	sections := []elf.Section64{
		{},
		{
			Name: 1, Type: uint32(elf.SHT_PROGBITS), Flags: uint64(elf.SHF_ALLOC), Off: rodataOff, Size: uint64(rodata.Len()),
			Addralign: 1, // mutate-exempt: debug/elf reads a section's data by offset and size, never by its alignment
		},
		{Name: 9, Type: uint32(elf.SHT_STRTAB), Off: strOff, Size: uint64(len(strtab)), Addralign: 1}, // mutate-exempt: debug/elf finds the string table by Shstrndx and reads it by offset and size, never by its own name or alignment
	}
	var b bytes.Buffer
	h := elf.Header64{
		Type: uint16(elf.ET_REL), Machine: uint16(elf.EM_BPF), Version: uint32(elf.EV_CURRENT),
		Shoff: shOff, Ehsize: ehsize, Shentsize: shsize, Shnum: uint16(len(sections)), Shstrndx: uint16(len(sections) - 1),
	}
	copy(h.Ident[:], elf.ELFMAG)
	h.Ident[elf.EI_CLASS], h.Ident[elf.EI_DATA], h.Ident[elf.EI_VERSION] = byte(elf.ELFCLASS64), byte(elf.ELFDATA2LSB), byte(elf.EV_CURRENT)
	_ = binary.Write(&b, binary.LittleEndian, h)
	b.Write(rodata.Bytes())
	b.Write(strtab)
	for _, s := range sections {
		_ = binary.Write(&b, binary.LittleEndian, s)
	}
	return b.Bytes()
}
