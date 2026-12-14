// SPDX-License-Identifier: Apache-2.0

package lab

import (
	"bytes"
	"errors"
	"net"
	"os"
	"testing"
	"time"

	xssh "golang.org/x/crypto/ssh"
	"golang.org/x/sys/unix"
)

// A login reaches an sshd whose host key is the composite with the composite user key, and offers
// no other.
func TestALoginIsTheCompositeAlone(t *testing.T) {
	k, err := NewKey()
	if err != nil {
		t.Fatal(err)
	}
	var offered []string
	conf := &xssh.ServerConfig{
		Config: xssh.Config{KeyExchanges: []string{xssh.KeyExchangeMLKEM768X25519}},
		PublicKeyCallback: func(_ xssh.ConnMetadata, key xssh.PublicKey) (*xssh.Permissions, error) {
			offered = append(offered, key.Type())
			if !bytes.Equal(key.Marshal(), k.Signer.PublicKey().Marshal()) {
				return nil, errors.New("not the key in authorized_keys")
			}
			return nil, nil
		},
	}
	host, err := xssh.GenerateCompositeKey(xssh.KeyAlgoMLDSA44Ed25519)
	if err != nil {
		t.Fatal(err)
	}
	hostSigner, err := xssh.NewSignerFromKey(host)
	if err != nil {
		t.Fatal(err)
	}
	conf.AddHostKey(hostSigner)
	client, server := socketPair(t)
	served := make(chan error, 1)
	go func() {
		conn, _, _, err := xssh.NewServerConn(server, conf)
		if err == nil {
			_ = conn.Close()
		}
		served <- err
	}()
	conn, _, _, err := xssh.NewClientConn(client, "vsock", k.config(xssh.KeyExchangeMLKEM768X25519))
	if err == nil {
		_ = conn.Close()
	}
	if err := errors.Join(err, <-served); err != nil {
		t.Fatal(err)
	}
	for _, o := range offered {
		if o != xssh.KeyAlgoMLDSA44Ed25519 {
			t.Errorf("the login offered %v, want only %s", offered, xssh.KeyAlgoMLDSA44Ed25519)
			break
		}
	}
}

// socketPair is two connected ends, buffered as net.Pipe is not: an SSH client and server each
// write their version line before either reads.
func socketPair(t *testing.T) (net.Conn, net.Conn) {
	t.Helper()
	fds, err := unix.Socketpair(unix.AF_UNIX, unix.SOCK_STREAM|unix.SOCK_CLOEXEC, 0)
	if err != nil {
		t.Fatal(err)
	}
	var ends [2]net.Conn
	for i, fd := range fds {
		f := os.NewFile(uintptr(fd), "socketpair")
		c, err := net.FileConn(f)
		_ = f.Close()
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = c.Close() })
		ends[i] = c
	}
	return ends[0], ends[1]
}

// A guest that accepts and then says nothing ends the login at its deadline, which LoggedIn then
// counts a Miss, and does not hold the probe (#1092).
func TestALoginToAGuestThatSaysNothingEndsAtItsDeadline(t *testing.T) {
	k, err := NewKey()
	if err != nil {
		t.Fatal(err)
	}
	client, _ := socketPair(t)
	ended := make(chan error, 1)
	go func() {
		_, err := k.session(client, 1, xssh.KeyExchangeMLKEM768X25519, "true", time.Now().Add(50*time.Millisecond))
		ended <- err
	}()
	select {
	case err := <-ended:
		if !errors.Is(err, os.ErrDeadlineExceeded) {
			t.Errorf("session = %v, want its deadline", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the login had not ended 5 s past its deadline")
	}
}
