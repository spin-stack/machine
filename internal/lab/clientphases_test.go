// SPDX-License-Identifier: Apache-2.0

package lab

import (
	"errors"
	"net"
	"testing"
	"time"

	xssh "golang.org/x/crypto/ssh"
)

// A login's handshake marks the server's version line, the key exchange and the key's acceptance in
// that order, and the phases they make add up to the login.
func TestALoginsPhasesEndInOrderAndAddUp(t *testing.T) {
	k, err := NewKey()
	if err != nil {
		t.Fatal(err)
	}
	host, err := xssh.GenerateCompositeKey(xssh.KeyAlgoMLDSA44Ed25519)
	if err != nil {
		t.Fatal(err)
	}
	hostSigner, err := xssh.NewSignerFromKey(host)
	if err != nil {
		t.Fatal(err)
	}
	conf := &xssh.ServerConfig{
		Config:            xssh.Config{KeyExchanges: []string{xssh.KeyExchangeMLKEM768X25519}},
		PublicKeyCallback: func(xssh.ConnMetadata, xssh.PublicKey) (*xssh.Permissions, error) { return nil, nil },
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

	var at clientMarks
	t0 := time.Now()
	at[0] = time.Now()
	config := k.config(xssh.KeyExchangeMLKEM768X25519)
	config.Auth = []xssh.AuthMethod{xssh.PublicKeys(markedSigner{k.Signer.(xssh.MultiAlgorithmSigner), &at[3]})}
	config.HostKeyCallback = func(string, net.Addr, xssh.PublicKey) error { at[2] = time.Now(); return nil }
	conn, _, _, err := xssh.NewClientConn(&firstRead{Conn: client, at: &at[1]}, "vsock", config)
	if err == nil {
		_ = conn.Close()
	}
	if err := errors.Join(err, <-served); err != nil {
		t.Fatal(err)
	}
	at[4], at[5], at[6] = time.Now(), time.Now(), time.Now()

	d, err := at.phases(t0)
	if err != nil {
		t.Fatal(err)
	}
	var sum time.Duration
	for _, p := range clientPhases {
		sum += d[p.Name]
	}
	if want := at[6].Sub(t0); sum != want {
		t.Errorf("the phases add up to %v, the login took %v", sum, want)
	}
}

// A login whose client skipped a step is refused, not measured as another login.
func TestALoginWithAPhaseMissingIsRefused(t *testing.T) {
	t0 := time.Now()
	var at clientMarks
	for i := range at {
		at[i] = t0.Add(time.Duration(i+1) * time.Millisecond)
	}
	at[3] = time.Time{}
	if _, err := at.phases(t0); err == nil {
		t.Error("a login with no key query measured")
	}
}
