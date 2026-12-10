// SPDX-License-Identifier: Apache-2.0

package boot_test

import (
	"os"
	"strings"
	"testing"
)

// TestSSHDTakesThePostQuantumHybrid is #908 on a real guest: the image booted on its own, without
// spin's handoff, so it makes its own host keys, and its own OpenSSH client logged into its sshd
// through /run/ssh-unix-local/socket.
//
//   - A client that asks for ssh-mldsa44-ed25519 is shown that host key, and one that asks for
//     Ed25519 alone, as spin's Go clients do, is shown Ed25519.
//   - Key agreement is mlkem768x25519-sha256, and a client with curve25519 alone is refused.
//   - A certificate signed by a hybrid, an Ed25519 or a P-256 CA logs in, the last two spin's;
//     one signed by an RSA CA does not.
//   - A hybrid key in authorized_keys logs in.
//
// OpenSSH 10.6p2's client prefers Ed25519 over the hybrid among host keys, so which one a default
// client is shown is the client's choice, not sshd's.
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

	w.sh(t, "test -s /etc/ssh/ssh_host_mldsa44_ed25519_key.pub && test -s /etc/ssh/ssh_host_ed25519_key.pub")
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
		try("-v -o HostKeyAlgorithms=ssh-ed25519 nobody@guest true"),
		"Server host key: ssh-ed25519 ")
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
		{"mldsa44-ed25519", "ecdsa", true},
		{"ed25519", "ecdsa", true},
		{"ecdsa", "ecdsa", true},
		{"ecdsa", "mldsa44-ed25519", true},
		{"rsa", "ecdsa", false},
	} {
		key := "user-" + c.ca + "-" + c.key
		w.sh(t, "cd "+dir+" && ssh-keygen -q -t "+c.key+" -N '' -C '' -f "+key+" && ssh-keygen -q -s ca-"+c.ca+" -I t -n root -V +5m "+key+".pub")
		out := try("-i " + key + " root@guest echo logged-in")
		if in := strings.Contains(out, "logged-in"); in != c.in {
			t.Errorf("a %s key certified by a %s CA: logged in %v, want %v:\n%s", c.key, c.ca, in, c.in, out)
		}
	}
	w.sh(t, "rm /etc/ssh/spin_user_ca.pub")

	w.sh(t, "cd "+dir+" && ssh-keygen -q -t mldsa44-ed25519 -N '' -C '' -f own && cat own.pub >> /root/.ssh/authorized_keys")
	expect("a hybrid key in authorized_keys", try("-i own root@guest echo logged-in"), "logged-in")
}
