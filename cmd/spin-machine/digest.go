// SPDX-License-Identifier: Apache-2.0

package main

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"github.com/spin-stack/machine/machine"
)

// digestDir is where boot keeps the digests of the files it measured, the kernels and initrds of
// --tpm and the /usr images of --usr-image, under the user's cache directory, or "" when there is
// none and every boot hashes.
func digestDir() string {
	dir, err := os.UserCacheDir()
	if err != nil {
		return ""
	}
	return filepath.Join(dir, "spin-machine")
}

// fileDigest is the digest m of path (machine.DigestFile), kept in dir's directory of m's name, none
// when dir is "", under the path as a machine.FileDigest, whose Of says whether it is still the
// file's. The CLI starts one machine and exits, and the lab starts it before every boot, so hashing
// the 42 MB vmlinux each time put +26 ms on the first login's clock (#776).
func fileDigest(path string, m machine.Measure, dir string, now time.Time) ([sha256.Size]byte, error) {
	if dir == "" {
		d, err := machine.DigestFile(path, m, now)
		return d.SHA256, err
	}
	name := sha256.Sum256([]byte(path))
	entry := filepath.Join(dir, m.String(), hex.EncodeToString(name[:]))
	var kept machine.FileDigest
	if line, err := os.ReadFile(entry); err == nil && kept.UnmarshalText(line) == nil && kept.Of(path) { // #nosec G304 -- this user's cache
		return kept.SHA256, nil
	}
	d, err := machine.DigestFile(path, m, now)
	if err != nil {
		return d.SHA256, err
	}
	// A digest of a file too new to keep has no line (FileDigest.Keep). One not kept is hashed
	// again at the next boot, so a cache that cannot be written costs time and never a wrong
	// PCR: the boot goes on.
	if line, err := d.MarshalText(); err == nil {
		_ = keep(entry, string(line)+"\n")
	}
	return d.SHA256, nil
}

// keep writes line to entry whole, through a rename, so a boot running beside this one reads the
// entry before or after and never half of it.
func keep(entry, line string) error {
	if err := os.MkdirAll(filepath.Dir(entry), 0o700); err != nil {
		return err
	}
	f, err := os.CreateTemp(filepath.Dir(entry), ".digest-*")
	if err != nil {
		return err
	}
	_, werr := f.WriteString(line)
	if err := errors.Join(werr, f.Close()); err != nil {
		_ = os.Remove(f.Name())
		return fmt.Errorf("writing %s: %w", f.Name(), err)
	}
	return os.Rename(f.Name(), entry)
}
