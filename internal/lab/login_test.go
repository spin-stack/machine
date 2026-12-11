// SPDX-License-Identifier: Apache-2.0

package lab

import (
	"bytes"
	"crypto"
	"errors"
	"net"
	"os"
	"testing"

	xssh "golang.org/x/crypto/ssh"
	"golang.org/x/sys/unix"
)

// A login offers the composite user key to an sshd that shows a composite host key, as one from #947
// on does, and the Ed25519 key to one that has only Ed25519, as one from before does, and so never
// spends a turn on a key the sshd refuses.
func TestALoginOffersTheUserKeyOfTheHostKeysKind(t *testing.T) {
	k, err := NewKey()
	if err != nil {
		t.Fatal(err)
	}
	for name, c := range map[string]struct {
		hostKeys []func() (crypto.PrivateKey, error)
		want     xssh.Signer
	}{
		"an image from spin-stack/spin#2318 on": {[]func() (crypto.PrivateKey, error){compositeKey}, k.composite},
		"an image from #947 on":                 {[]func() (crypto.PrivateKey, error){ed25519Key, compositeKey}, k.composite},
		"an image from before #947":             {[]func() (crypto.PrivateKey, error){ed25519Key}, k.classic},
	} {
		var offered []string
		conf := &xssh.ServerConfig{
			Config: xssh.Config{KeyExchanges: []string{xssh.KeyExchangeMLKEM768X25519}},
			PublicKeyCallback: func(_ xssh.ConnMetadata, key xssh.PublicKey) (*xssh.Permissions, error) {
				offered = append(offered, key.Type())
				if !bytes.Equal(key.Marshal(), c.want.PublicKey().Marshal()) {
					return nil, errors.New("not the key this sshd takes")
				}
				return nil, nil
			},
		}
		for _, gen := range c.hostKeys {
			host, err := newSigner(gen)
			if err != nil {
				t.Fatal(err)
			}
			conf.AddHostKey(host)
		}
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
			t.Errorf("%s: %v", name, err)
		}
		for _, o := range offered {
			if o != c.want.PublicKey().Type() {
				t.Errorf("%s: the login offered %v, want only %s", name, offered, c.want.PublicKey().Type())
				break
			}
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
