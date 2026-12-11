// SPDX-License-Identifier: Apache-2.0

package boot_test

import (
	"os"
	"strings"
	"testing"
)

// TestSSHDTakesThePostQuantumHybrid is #908 and spin-stack/spin#2318 on a real guest: the image
// booted on its own, without spin's handoff, so it makes its own host key, and its own OpenSSH
// client logged into its sshd through /run/ssh-unix-local/socket.
//
//   - The image makes an ssh-mldsa44-ed25519 host key and no Ed25519 one. A client that asks for
//     ssh-mldsa44-ed25519 is shown it, and one that asks for Ed25519 alone is refused.
//   - Key agreement is mlkem768x25519-sha256, and a client with curve25519 alone is refused.
//   - A hybrid key certified by a hybrid CA logs in. One certified by an Ed25519, a P-256 or an
//     RSA CA does not, nor does an Ed25519 or a P-256 key certified by the hybrid CA.
//   - A hybrid key in authorized_keys logs in, and an Ed25519 one does not.
//
// A security key's Ed25519 (sk-ssh-ed25519), which sshd also takes, needs a token to make, so it is
// not tried here.
//
//	SPIN_SSHD_PQ_TEST=1  it starts a machine (task boot:sshd-pq)
func TestSSHDTakesThePostQuantumHybrid(t *testing.T) {
	if os.Getenv("SPIN_SSHD_PQ_TEST") == "" {
		t.Skip("set SPIN_SSHD_PQ_TEST=1: this starts a machine")
	}
	x := newRollback(t)
	w := x.r.workspace(t, x.signer, false)
	defer w.Kill()
	w.boot(x.ctx, t, x.overlay("top.qcow2", x.frozen, "qcow2"), []string{x.frozen, x.raw})

	w.sh(t, "test -s /etc/ssh/ssh_host_mldsa44_ed25519_key.pub && ! test -e /etc/ssh/ssh_host_ed25519_key")
	// The login over vsock can come before systemd-ssh-generator's unix socket listens.
	w.sh(t, "systemctl start sshd-unix-local.socket && test -S /run/ssh-unix-local/socket")
	dir := w.sh(t, "mktemp -d")
	ssh := "ssh -F /dev/null -o BatchMode=yes -o StrictHostKeyChecking=no -o UserKnownHostsFile=/dev/null " +
		"-o 'ProxyCommand=socat - UNIX-CONNECT:/run/ssh-unix-local/socket' "
	try := func(args string) string {
		t.Helper()
		out, _ := run(w.ssh, "cd "+dir+" && "+ssh+args+" 2>&1")
		return out
	}
	expect := func(what, out string, says ...string) {
		t.Helper()
		for _, s := range says {
			if !strings.Contains(out, s) {
				t.Errorf("%s: no %q in\n%s", what, s, out)
			}
		}
	}

	expect("a client that asks for the hybrid first",
		try("-v -o HostKeyAlgorithms=ssh-mldsa44-ed25519,ssh-ed25519 nobody@guest true"),
		"kex: algorithm: mlkem768x25519-sha256", "Server host key: ssh-mldsa44-ed25519 ")
	expect("a client with Ed25519 alone",
		try("-o HostKeyAlgorithms=ssh-ed25519 nobody@guest true"),
		"no matching host key type found")
	expect("a client with curve25519 alone",
		try("-o KexAlgorithms=curve25519-sha256 nobody@guest true"),
		"no matching key exchange method found")

	w.sh(t, "cd "+dir+" && for t in mldsa44-ed25519 ed25519 ecdsa rsa; do ssh-keygen -q -t $t -N '' -C '' -f ca-$t; done && "+
		"cat ca-*.pub > /etc/ssh/spin_user_ca.pub")
	for _, c := range []struct {
		ca, key string
		in      bool
	}{
		{"mldsa44-ed25519", "mldsa44-ed25519", true},
		{"mldsa44-ed25519", "ed25519", false},
		{"mldsa44-ed25519", "ecdsa", false},
		{"ed25519", "mldsa44-ed25519", false},
		{"ecdsa", "mldsa44-ed25519", false},
		{"rsa", "mldsa44-ed25519", false},
	} {
		key := "user-" + c.ca + "-" + c.key
		w.sh(t, "cd "+dir+" && ssh-keygen -q -t "+c.key+" -N '' -C '' -f "+key+" && ssh-keygen -q -s ca-"+c.ca+" -I t -n root -V +5m "+key+".pub")
		out := try("-i " + key + " root@guest echo logged-in")
		if in := strings.Contains(out, "logged-in"); in != c.in {
			t.Errorf("a %s key certified by a %s CA: logged in %v, want %v:\n%s", c.key, c.ca, in, c.in, out)
		}
	}
	w.sh(t, "rm /etc/ssh/spin_user_ca.pub")

	for _, c := range []struct {
		key string
		in  bool
	}{{"mldsa44-ed25519", true}, {"ed25519", false}} {
		w.sh(t, "cd "+dir+" && ssh-keygen -q -t "+c.key+" -N '' -C '' -f own-"+c.key+" && cat own-"+c.key+".pub >> /root/.ssh/authorized_keys")
		if in := strings.Contains(try("-i own-"+c.key+" root@guest echo logged-in"), "logged-in"); in != c.in {
			t.Errorf("a %s key in authorized_keys: logged in %v, want %v", c.key, in, c.in)
		}
	}
}
