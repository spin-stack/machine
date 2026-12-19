// SPDX-License-Identifier: Apache-2.0

package lab

import (
	"fmt"
	"io"
	"net"
	"sync"
	"time"

	xssh "golang.org/x/crypto/ssh"
)

// clientPhases are the parts of one login a client can see, in the order they end, each a metric:
// how long after the one before it the client saw its end. They add up to the login.
var clientPhases = []Metric{
	{"login_dial", "ms", "the vsock connect returning; on spin's machine, its supervisor's answer too, once it has dialled sshd"},
	{"login_ident", "ms", "the server's version line arriving: sshd starting a session for the connection"},
	{"login_kex", "ms", "the server's key exchange reply, verified: the key exchange"},
	{"login_query", "ms", "the server saying it would take the key: sshd checking the key, and on spin's login its certificate"},
	{"login_auth", "ms", "the server accepting the signature: the login authenticated"},
	{"login_channel", "ms", "the session channel opened"},
	{"login_exec", "ms", "`true` run and its exit status and close back: the session, PAM's and the shell's start"},
}

// clientMarks are when a login's phases ended (clientPhases), in their order.
type clientMarks [7]time.Time

// LoginPhases runs `true` as k.User over a new connection to cid's port 22, as Login does, and says
// how long each of its phases took (clientPhases).
// mutate-lane: TestEveryProbeMeasuresATree
func (k *Key) LoginPhases(cid uint32, kex string) (map[string]time.Duration, error) {
	var at clientMarks
	t0 := time.Now()
	conn, err := k.dial(cid, t0.Add(HandshakeWait))
	if err != nil {
		return nil, err
	}
	defer func() { _ = conn.Close() }()
	at[0] = time.Now()
	ms, ok := k.Signer.(xssh.MultiAlgorithmSigner)
	if !ok {
		return nil, fmt.Errorf("the login's key %T signs with no choice of algorithm", k.Signer)
	}
	config := k.config(kex)
	config.Auth = []xssh.AuthMethod{xssh.PublicKeys(markedSigner{ms, &at[3]})}
	// codeql[go/insecure-hostkeycallback] as config's own: vsock reaches only this host's guest, and no key is there to check.
	config.HostKeyCallback = func(string, net.Addr, xssh.PublicKey) error { at[2] = time.Now(); return nil }
	client, err := Handshake(&firstRead{Conn: conn, at: &at[1]}, cid, config, time.Now().Add(HandshakeWait))
	if err != nil {
		return nil, err
	}
	at[4] = time.Now()
	defer func() { _ = client.Close() }()
	s, err := client.NewSession()
	if err != nil {
		return nil, fmt.Errorf("opening a session on vsock %d:22: %w", cid, err)
	}
	at[5] = time.Now()
	defer func() { _ = s.Close() }()
	if out, err := s.Output("true"); err != nil {
		return nil, fmt.Errorf("running true on vsock %d:22: %w: %s", cid, err, out)
	}
	at[6] = time.Now()
	return at.phases(t0)
}

// phases are at's lengths from t0, each from the mark before it, refused if a mark is missing or
// out of order: a client that skipped a step measured another login than the one named.
func (at clientMarks) phases(t0 time.Time) (map[string]time.Duration, error) {
	d := make(map[string]time.Duration, len(at))
	prev := t0
	for i, t := range at {
		if t.Before(prev) {
			return nil, fmt.Errorf("the login's %s ended before the one before it", clientPhases[i].Name)
		}
		d[clientPhases[i].Name] = t.Sub(prev)
		prev = t
	}
	return d, nil
}

// markedSigner notes when it is first asked to sign: the server has said it would take the key.
type markedSigner struct {
	xssh.MultiAlgorithmSigner
	at *time.Time
}

func (s markedSigner) SignWithAlgorithm(rand io.Reader, data []byte, algorithm string) (*xssh.Signature, error) {
	if s.at.IsZero() {
		*s.at = time.Now()
	}
	return s.MultiAlgorithmSigner.SignWithAlgorithm(rand, data, algorithm)
}

// firstRead notes when its first read returns: the server's version line has arrived.
type firstRead struct {
	net.Conn
	once sync.Once
	at   *time.Time
}

func (c *firstRead) Read(b []byte) (int, error) {
	n, err := c.Conn.Read(b)
	c.once.Do(func() { *c.at = time.Now() })
	return n, err
}
