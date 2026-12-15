// SPDX-License-Identifier: Apache-2.0

package machine

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"testing"
	"time"
)

// The record read off the pinned QEMU names a machine's /usr image by the node its root hash names:
// a checkpoint of a machine with one image resumes into a machine of the same image, and is refused
// by one of another image, by its drive alone, and by one with none, by the disk. QEMU reads no
// byte of the image while it is held, so any file stands in for one.
func TestTheRecordReadOffQEMUNamesTheUsrImage(t *testing.T) {
	qemu, firmware := qemuTCG(t)
	dir := t.TempDir()
	initrd, image := filepath.Join(dir, "initrd"), filepath.Join(dir, "initrd.usr")
	for _, f := range []string{initrd, image} {
		if err := os.WriteFile(f, make([]byte, verityBlock), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	kernel := bzImageStub(t)
	record := func(usr UsrImage) Target {
		t.Helper()
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		defer cancel()
		tg, err := ReadTarget(ctx, Spec{QEMU: qemu, Accel: "tcg", Kernel: kernel, Initrd: initrd, Firmware: firmware,
			BootCPUs: 1, Memory: Memory{BaseMB: 256}, Cmdline: DefaultCmdline(), UsrImage: usr}, StartOptions{})
		if err != nil {
			t.Fatal(err)
		}
		return tg
	}
	saved := Saved{Format: FormatMappedRAM, From: record(UsrImage{Path: image, RootHash: [32]byte{1}})}
	if err := CanResume(saved, record(UsrImage{Path: image, RootHash: [32]byte{1}})); err != nil {
		t.Errorf("a machine of the same /usr image refuses: %v", err)
	}
	for _, tc := range []struct {
		name string
		here UsrImage
		want Difference
	}{
		{"another image", UsrImage{Path: image, RootHash: [32]byte{2}},
			Difference{Part: "device 1b.0 drive", Checkpoint: "usr-010000000000000000000000000", Here: "usr-020000000000000000000000000", Rule: Same}},
		{"no image", UsrImage{}, Difference{Part: "device 1b.0", Checkpoint: "virtio-blk-pci", Rule: Same}},
	} {
		var r *Refusal
		if err := CanResume(saved, record(tc.here)); !errors.As(err, &r) || !reflect.DeepEqual(r.Differences, []Difference{tc.want}) {
			t.Errorf("%s: %v, want a refusal of %+v alone", tc.name, err, tc.want)
		}
	}
}
