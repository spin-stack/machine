// SPDX-License-Identifier: Apache-2.0

package boot_test

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/spin-stack/machine/internal/rawguest"
	"github.com/spin-stack/machine/internal/rawroot"
	"github.com/spin-stack/machine/machine"
)

// checkOnConsole boots a disposable 1 GiB guest of rel on root, whose unit prints ok or failed on
// the serial console, and fails the test unless ok comes first. It returns what the console said.
func checkOnConsole(t *testing.T, rel *machine.Release, root *rawroot.Root, ok, failed string) string {
	t.Helper()
	return checkGuest(t, rel, root, ok, failed, func(*machine.Spec) {}, func(*machine.QEMU, string) {})
}

// checkGuest is checkOnConsole for a check the host takes part in, in two minutes (rawguest.Check).
func checkGuest(t *testing.T, rel *machine.Release, root *rawroot.Root, ok, failed string, shape func(*machine.Spec), said func(m *machine.QEMU, console string), more ...machine.DiskPath) string {
	t.Helper()
	if _, err := os.Stat("/dev/kvm"); err != nil {
		t.Log("TCG: checking functionality only")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	text, err := rawguest.Check(ctx, rel, root, ok, failed, shape, said, more...)
	if err != nil {
		t.Fatal(err)
	}
	return text
}

// oneshotAtBoot has root run testdata/name.sh as a oneshot unit three seconds after boot
// (rawroot.Root.OneshotAtBoot).
func oneshotAtBoot(t *testing.T, root *rawroot.Root, name, env string) {
	t.Helper()
	script, err := os.ReadFile(filepath.Join("testdata", name+".sh"))
	if err != nil {
		t.Fatal(err)
	}
	must(t, root.OneshotAtBoot(name, script, env))
}
