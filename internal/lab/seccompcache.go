// SPDX-License-Identifier: Apache-2.0

package lab

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
)

// seccompCacheName is the edit a tree carries to boot its shirudo machine with a systemd-executor
// that loads each unit's seccomp filters from a cache recorded once, in the operator's guest, instead
// of building them (#686, an experiment: image/systemd/experiments/seccomp-cache.patch). The initrd
// and the root both carry the executor and the cache.
const seccompCacheName = "seccomp-cache"

// seccompExecutor is where the tree at dir keeps the executor the edit built.
func seccompExecutor(dir string) string {
	return filepath.Join(dir, seccompCacheName, "systemd-executor")
}

// buildSeccompExecutor builds systemd with the experiment and keeps its systemd-executor in the tree
// at dir.
func buildSeccompExecutor(checkout, dir string) error {
	cmd := exec.Command("go", "run", "./cmd/spin-machine-dev", "build", "systemd", "--cache-export=false", "--rebuild", "--systemd-experiment", seccompCacheName)
	cmd.Dir, cmd.Stdout, cmd.Stderr = checkout, os.Stderr, os.Stderr
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("building systemd with %s: %w", seccompCacheName, err)
	}
	debs, err := filepath.Glob(filepath.Join(checkout, "_output", "systemd", "systemd_*.deb"))
	if err != nil || len(debs) != 1 {
		return fmt.Errorf("the systemd build left no single systemd package: %v %v", debs, err)
	}
	x, err := os.MkdirTemp(dir, "systemd")
	if err != nil {
		return err
	}
	defer func() { _ = os.RemoveAll(x) }()
	if err := run("sh", "-c", fmt.Sprintf("ar p %q data.tar.zst | zstd -dc | tar -x -C %q ./usr/lib/systemd/systemd-executor", debs[0], x)); err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(seccompExecutor(dir)), 0o755); err != nil {
		return err
	}
	return replace(filepath.Join(x, "usr/lib/systemd/systemd-executor"), seccompExecutor(dir), 0o755)
}
