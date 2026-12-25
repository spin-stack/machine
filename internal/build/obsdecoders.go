// SPDX-License-Identifier: Apache-2.0

package build

import (
	"bytes"
	"debug/elf"
	"encoding/binary"
	"fmt"
	"slices"
)

// ConfidentialObjects are the objects a release signs as confidential (shirudo build
// --confidential): a workspace's shirudo seals their maps to the installation's records key, so
// that only an installation's administrators read what they recorded (spin-stack/spin#4129,
// spin-stack/machine#1265). The mark is the release's, written into objects.json beside each
// object. spin-seal is never here: spin reads the seal's maps in the clear (upatch get), and a
// confidential seal would hide them from spin itself.
var ConfidentialObjects = map[string]bool{"kernel-obs": true}

// decoderManifest is shirudo's struct decoder_manifest, embedded in a BPF object's .rodata by a
// upatch that ships a decoder (shirudo's include/shirudo/upatch.h). shirudo-build reads it to find
// and embed the decoder source before signing, and the release records each decoder's source in
// objects.json so that spin's control plane signs the object with exactly those decoders.
const (
	decoderManifestMagic   = 0x44434544 // "DECD", little-endian
	decoderManifestVersion = 1
	decoderManifestSize    = 192
	// The offsets of the manifest's fixed strings, after the 16-byte header.
	decoderSourceOff = 96
	decoderSourceLen = 64
)

// ObjectDecoders are the decoder sources a BPF object declares, each the .source of a
// struct decoder_manifest in its .rodata, sorted and unique: the paths, relative to the object,
// of the Lua files shirudo-build embeds and the release packs beside it (ShirudoObjects/decoders).
// An object with no decoder has none. The scan anchors on the manifest magic at every 4-byte
// offset, as shirudo-build's own collect_decoder_manifests does.
func ObjectDecoders(path string) ([]string, error) {
	f, err := elf.Open(path)
	if err != nil {
		return nil, fmt.Errorf("reading %s as an ELF: %w", path, err)
	}
	defer func() { _ = f.Close() }()
	sec := f.Section(".rodata")
	if sec == nil {
		return nil, nil
	}
	data, err := sec.Data()
	if err != nil {
		return nil, fmt.Errorf("reading %s's .rodata: %w", path, err)
	}
	var sources []string
	for off := 0; off+decoderManifestSize <= len(data); off += 4 {
		if binary.LittleEndian.Uint32(data[off:]) != decoderManifestMagic ||
			binary.LittleEndian.Uint16(data[off+4:]) != decoderManifestVersion {
			continue
		}
		src := cString(data[off+decoderSourceOff : off+decoderSourceOff+decoderSourceLen])
		if src == "" {
			continue
		}
		if !slices.Contains(sources, src) {
			sources = append(sources, src)
		}
	}
	slices.Sort(sources)
	return sources, nil
}

// cString is the NUL-terminated string at the start of b.
func cString(b []byte) string {
	if i := bytes.IndexByte(b, 0); i >= 0 {
		return string(b[:i])
	}
	return string(b)
}
