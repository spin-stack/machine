// SPDX-License-Identifier: Apache-2.0

package lab

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
)

// pcrextendName is the edit a tree carries to boot its shirudo machine's initrd with a
// systemd-pcrextend linked statically against the TPM2 build's objects, without
// libsystemd-shared-tpm2 (#1066, an experiment). The binary comes from this checkout's systemd
// build (image/systemd/tpm2.mk), and the operator's dracut module puts it in place of the image's.
const pcrextendName = "pcrextend-standalone"

// pcrextendBinary is where the tree at dir keeps the binary the edit built.
func pcrextendBinary(dir string) string {
	return filepath.Join(dir, pcrextendName, "systemd-pcrextend")
}

// buildPcrextend builds systemd as this checkout does and keeps the systemd-tpm package's
// systemd-pcrextend in the tree at dir.
func buildPcrextend(checkout, dir string) error {
	cmd := exec.Command("go", "run", "./cmd/spin-machine-dev", "build", "systemd", "--cache-export=false", "--rebuild")
	cmd.Dir, cmd.Stdout, cmd.Stderr = checkout, os.Stderr, os.Stderr
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("building systemd: %w", err)
	}
	debs, err := filepath.Glob(filepath.Join(checkout, "_output", "systemd", "systemd-tpm_*.deb"))
	if err != nil || len(debs) != 1 {
		return fmt.Errorf("the systemd build left no single systemd-tpm package: %v %v", debs, err)
	}
	x, err := os.MkdirTemp(dir, "tpm")
	if err != nil {
		return err
	}
	defer func() { _ = os.RemoveAll(x) }()
	if err := run("sh", "-c", fmt.Sprintf("ar p %q data.tar.zst | zstd -dc | tar -x -C %q ./usr/lib/systemd/systemd-pcrextend", debs[0], x)); err != nil {
		return err
	}
	bin := filepath.Join(x, "usr/lib/systemd/systemd-pcrextend")
	if out, err := exec.Command("readelf", "-d", bin).CombinedOutput(); err != nil {
		return fmt.Errorf("reading %s: %w: %s", bin, err, out)
	} else if strings.Contains(string(out), "libsystemd-shared-") {
		return fmt.Errorf("the package's systemd-pcrextend still links libsystemd-shared-tpm2:\n%s", out)
	}
	if err := os.MkdirAll(filepath.Dir(pcrextendBinary(dir)), 0o755); err != nil {
		return err
	}
	return replace(bin, pcrextendBinary(dir), 0o755)
}
