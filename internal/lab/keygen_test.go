// SPDX-License-Identifier: Apache-2.0

package lab

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	xssh "golang.org/x/crypto/ssh"
)

// setUp makes e in the directory root as EditOverlay makes it in a mounted overlay, without sudo:
// its files written, then its setup run with MNT set.
func setUp(t *testing.T, e Edit, root string) error {
	t.Helper()
	for path, body := range e.Files {
		write(t, filepath.Join(root, path), []byte(body))
	}
	cmd := exec.Command("sh", "-euc", e.Setup)
	cmd.Env = append(os.Environ(), "MNT="+root)
	if out, err := cmd.CombinedOutput(); err != nil {
		return fmt.Errorf("%w: %s", err, out)
	}
	return nil
}

// spin's handoff puts a host key where the drop-in tells sshd to read it, of the kind the image's
// sshd takes, and the image's keygen, as this checkout builds it, does not run when that key is
// there.
func TestSpinsHandoffKeyIsTheOneTheKeygenStepsAsideFor(t *testing.T) {
	k, err := NewKey()
	if err != nil {
		t.Fatal(err)
	}
	for name, want := range map[string]string{
		"an image from #947 on":     xssh.KeyAlgoMLDSA44Ed25519,
		"an image from before #947": xssh.KeyAlgoED25519,
	} {
		root := t.TempDir()
		if want == xssh.KeyAlgoMLDSA44Ed25519 {
			write(t, filepath.Join(root, "etc/ssh/sshd_config.d/10-spin-signatures.conf"), nil)
		}
		if err := setUp(t, k.handoff(), root); err != nil {
			t.Fatal(err)
		}
		dir := filepath.Join(root, "usr/local/lib/spin-lab")
		if left, err := os.ReadDir(dir); err != nil || len(left) != 1 {
			t.Errorf("%s: the handoff leaves %v in the overlay (%v), not its one key", name, left, err)
		}
		if fi, err := os.Stat(filepath.Join(dir, "host-key")); err != nil || fi.Mode().Perm() != 0o600 {
			t.Errorf("%s: the handed-over key's file: %v, %v", name, fi, err)
		}
		// The key as the init reads it: sourced, and printed by printf.
		b, err := exec.Command("sh", "-c", `. "$1"; printf '%s\n' "$key"`, "sh", filepath.Join(dir, "host-key")).Output()
		if err != nil {
			t.Fatal(err)
		}
		if signer, err := xssh.ParsePrivateKey(b); err != nil || signer.PublicKey().Type() != want {
			t.Errorf("%s: the handed-over key: %v, %v; want %s", name, signer, err, want)
		}
		if fi, err := os.Stat(filepath.Join(root, spinHandoffInit)); err != nil || fi.Mode().Perm()&0o100 == 0 {
			t.Errorf("the handoff's init is not executable: %v, %v", fi, err)
		}
	}
	const key = "/run/spin/ssh/ssh_host_ed25519_key"
	handoff := k.handoff()
	init := handoff.Files[spinHandoffInit]
	if dropIn := handoff.Files["/etc/ssh/sshd_config.d/00-spin-host-key.conf"]; dropIn != "HostKey "+key+"\n" ||
		!strings.Contains(init, "\nprintf '%s\\n' \"$key\" > "+key+"\n") ||
		!strings.HasSuffix(init, "exec /sbin/init\n") {
		t.Errorf("the handoff places its key somewhere sshd is not told to read: %q, %q", dropIn, init)
	}

	b, err := os.ReadFile(filepath.Join(checkoutRoot(t), "image/mkosi.extra/usr/local/lib/spin-base/rootfs/usr/lib/systemd/system/spin-machine-sshd-keygen.service"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(b), "\nConditionPathExists=!"+key+"\n") {
		t.Errorf("the image's keygen runs whether or not spin handed over its key:\n%s", b)
	}
}

// carry-keygen leaves the keys to ssh.service on a release from before #515, which wants the unit
// from ssh.service, and on one from after it, which does not.
func TestCarryKeygenLeavesTheKeysToSSHServiceWhicheverReleaseItEdits(t *testing.T) {
	const unit = "/usr/lib/systemd/system/spin-machine-sshd-keygen.service"
	for name, wanted := range map[string]bool{"before #515": true, "after #515": false} {
		root := t.TempDir()
		sysinit := filepath.Join(root, "etc/systemd/system/sysinit.target.wants/spin-machine-sshd-keygen.service")
		ssh := filepath.Join(root, "etc/systemd/system/ssh.service.wants/spin-machine-sshd-keygen.service")
		links := []string{sysinit}
		if wanted {
			links = append(links, ssh)
		}
		for _, l := range links {
			if err := os.MkdirAll(filepath.Dir(l), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(unit, l); err != nil {
				t.Fatal(err)
			}
		}
		if err := setUp(t, carryKeygenEdit, root); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if _, err := os.Lstat(sysinit); !os.IsNotExist(err) {
			t.Errorf("%s: sysinit.target still wants the keygen: %v", name, err)
		}
		if got, err := os.Readlink(ssh); err != nil || got != unit {
			t.Errorf("%s: ssh.service wants %q, %v", name, got, err)
		}
	}
}
