// SPDX-License-Identifier: Apache-2.0

package lab

import (
	crand "crypto/rand"
	"encoding/pem"
	"errors"
	"fmt"
	"math/rand/v2"
	"net"
	"os"
	"strings"
	"time"

	xssh "golang.org/x/crypto/ssh"
	"golang.org/x/sys/unix"
)

// Key is what the probes log in with: the private half held here, the public half written into
// every overlay a login probe boots, and the host key spin's handoff places (handoff). Every key is
// the ssh-mldsa44-ed25519 composite, as spin's are (spin-stack/spin#2318).
type Key struct {
	Signer  xssh.Signer
	public  []byte
	hostKey string
	// SpinsPath is a login the way spin makes one (the login option's "spin", the default) rather
	// than the lane's: see spinsPath.
	SpinsPath bool

	// ca is the experiment's user CA, which spin's machine's sshd trusts in place of the
	// installation's, and owner the login key certified by it as spin certifies a workspace
	// owner's (Certified).
	ca    xssh.PublicKey
	owner xssh.Signer

	// net is where the machines k logs into are: spin's are in a namespace of their own.
	net *SpinNet
}

// NewKey makes the keys for one experiment.
func NewKey() (*Key, error) {
	login, errLogin := xssh.GenerateCompositeKey(xssh.KeyAlgoMLDSA44Ed25519)
	host, errHost := xssh.GenerateCompositeKey(xssh.KeyAlgoMLDSA44Ed25519)
	if err := errors.Join(errLogin, errHost); err != nil {
		return nil, fmt.Errorf("making the keys: %w", err)
	}
	signer, errLogin := xssh.NewSignerFromKey(login)
	block, errHost := xssh.MarshalPrivateKey(host, "")
	if err := errors.Join(errLogin, errHost); err != nil {
		return nil, fmt.Errorf("making the keys: %w", err)
	}
	ca, err := xssh.GenerateCompositeKey(xssh.KeyAlgoMLDSA44Ed25519)
	if err != nil {
		return nil, fmt.Errorf("making the keys: %w", err)
	}
	caSigner, err := xssh.NewSignerFromKey(ca)
	if err != nil {
		return nil, fmt.Errorf("making the keys: %w", err)
	}
	owner, err := ownerCert(caSigner, signer)
	if err != nil {
		return nil, err
	}
	return &Key{Signer: signer, public: xssh.MarshalAuthorizedKey(signer.PublicKey()), hostKey: string(pem.EncodeToMemory(block)),
		ca: caSigner.PublicKey(), owner: owner}, nil
}

// spinOwner is the principal spin's handoff lets in (spin's guestpath.OwnerPrincipal, written to
// the AuthorizedPrincipalsFile of its sshd policy at every launch): its sshd takes a certificate
// of the installation's CA for it, and no key without one (sshauth.SSHDPolicy).
const spinOwner = "spin-owner"

// ownerCert is signer certified by ca as spin's control plane certifies a workspace owner's key
// (spin's sshca): a user certificate for spinOwner, with the extensions spin gives it and a serial
// of its own, which sshd logs to tell one login's certificate from another's.
func ownerCert(ca, signer xssh.Signer) (xssh.Signer, error) {
	now := time.Now()
	cert := &xssh.Certificate{Key: signer.PublicKey(), Serial: rand.Uint64(), KeyId: "spin-machine-lab", CertType: xssh.UserCert,
		ValidPrincipals: []string{spinOwner}, ValidAfter: uint64(now.Add(-time.Minute).Unix()), ValidBefore: uint64(now.Add(24 * time.Hour).Unix()),
		Permissions: xssh.Permissions{Extensions: map[string]string{"permit-pty": "", "permit-agent-forwarding": "", "permit-port-forwarding": ""}}}
	if err := cert.SignCert(crand.Reader, ca); err != nil {
		return nil, fmt.Errorf("certifying the login key: %w", err)
	}
	return xssh.NewCertSigner(cert, signer)
}

// Certified is k logging in with its certificate, as spin's login to spin's machine does.
func (k *Key) Certified() *Key {
	c := *k
	c.Signer = k.owner
	return &c
}

// userCAPath is where spin's supervisor installs the installation's user CA, which the image's
// sshd_config names as TrustedUserCAKeys (spin's supervisor config, UserCAPath).
const userCAPath = "/etc/ssh/spin_user_ca.pub"

// caEdit is k's CA installed where spin's supervisor installs the installation's. Nothing reloads
// sshd for it, as the real daemon does not: sshd reads the file at each authentication.
func (k *Key) caEdit() Edit {
	return Edit{Files: map[string]string{userCAPath: string(xssh.MarshalAuthorizedKey(k.ca))}}
}

// User is who logs in: root on spin's path, whose certificates are issued for root (spin's
// cmd/cli/cmd/ssh.go; execserver's loginUser), and spin on the lane.
func (k *Key) User() string {
	if k.SpinsPath {
		return "root"
	}
	return "spin"
}

// spinsPath is the login as spin makes it, stood in for (spin-stack/spin at 1bd3414, 2026-11-20).
// spin turns systemd's vsock sshd off (systemd.ssh_auto=0, internal/runner/qemu/kernel_cmdline.go)
// and its supervisor forwards vsock to 127.0.0.1:22 (internal/guest/supervisor/forward), where the
// image's ssh.socket hands every connection to one long-running sshd, ssh.service. The supervisor
// lets SSH through once it has installed the user CA, and installing it runs
// `systemctl reload-or-restart ssh.service` (internal/guest/supervisor/handler/userca.go): sshd
// is running before the first connection reaches it, as it is here. socat stands for the
// forwarder, with TCP_NODELAY on the loopback side as Go's dialer sets it by default: without it,
// Nagle's algorithm against the delayed ACK held each login ~40 ms (laptop, 69 against 26 ms warm,
// 2026-11-20). The login is root's, through authorized_keys rather than spin's certificate.
//
// sshd_accepts on this path is the forwarder listening, which follows sshd's start; when spin's
// supervisor listens is its own and is not measured here.
//
// The forwarder is installed under spin's unit's name, with its default dependencies and its
// WantedBy=multi-user.target (deploy/guest/extension/supervisor/units/spin-supervisor.service),
// because the image starts spin's supervisor by that name: spin-machine-login.target wants
// spin-supervisor.service, and multi-user.target follows the login. A stand-in named otherwise
// started with multi-user.target, and the ladder read v20261123.03, the first release with that
// target, +50 ms worse cold than the release before it for that alone (#598).
// TestTheImageStartsLoginSpinsSupervisorWithTheLogin holds the image to the name.
var spinsPath = Edit{
	Mask: []string{"sshd-vsock.socket"},
	Files: map[string]string{
		"/etc/systemd/system/" + supervisorUnit: `[Unit]
Description=Stands for spin's supervisor forwarding vsock port 22 to 127.0.0.1:22
Wants=ssh.service
After=ssh.service
[Service]
ExecStart=/usr/bin/socat VSOCK-LISTEN:22,fork,reuseaddr TCP:127.0.0.1:22,nodelay
[Install]
WantedBy=multi-user.target
`,
	},
	Links: map[string]string{
		"/etc/systemd/system/multi-user.target.wants/" + supervisorUnit: "/etc/systemd/system/" + supervisorUnit,
	},
	Setup: `test -x "$MNT/usr/bin/socat" && test -e "$MNT/usr/lib/systemd/system/ssh.socket"
`,
}

// rootLogin is root's login on spin's path: the key Edit gives spin, given root as well.
var rootLogin = Edit{Setup: `install -d -m 700 "$MNT/root/.ssh"
cp "$MNT/home/spin/.ssh/authorized_keys" "$MNT/root/.ssh/authorized_keys"
chmod 600 "$MNT/root/.ssh/authorized_keys"
`}

// GettyEcho is the serial getty replaced by an echo, for a boot whose prompt is timed: agetty
// sleeps a second before it prints (util-linux's "let the line settle", strace'd 2026-09-10), which
// nothing configures away and which is larger than anything compared. An empty ExecStart= first:
// a drop-in appends otherwise, and the line would run two gettys.
const GettyEcho = "ExecStart=\nExecStart=-/bin/sh -c 'echo SPIN-READY-login: ; sleep infinity'\n"

// GettyDropin is body as a drop-in of the serial getty's instance, which beats the image's own
// drop-in on the template.
func GettyDropin(body string) map[string]string {
	return map[string]string{
		"/etc/systemd/system/serial-getty@ttyS0.service.d/zz-bench.conf": "[Service]\n" + body,
	}
}

// supervisorUnit is spin's supervisor's unit, which login=spin's forwarder stands for under the
// same name.
const supervisorUnit = "spin-supervisor.service"

// spinHandoffInit is the handoff's init, which a boot on spin's path runs as PID 1 (Key.Init).
const spinHandoffInit = "/usr/local/sbin/spin-lab-handoff"

// handoff stands for spin's vminitd handing the boot over to systemd with the host key spin
// pins (spin-stack/spin at 1bd3414, internal/guest/vminit/handoff, writeHostKey): the key at
// /run/spin/ssh/ssh_host_ed25519_key, on a /run mounted before systemd starts, and the drop-in
// that names it as sshd's only HostKey. With the key there the image's keygen does not run (#515),
// and without the handoff every probe on spin's path paid ~7 ms of it that spin's does not (#575).
// The key is the composite, as spin's is since spin-stack/spin#2864 at the same path. It is made on
// the host for each experiment (NewKey); spin's guest makes one for each launch, which the probes
// do not see, as their client checks no host key.
//
// The init is a shell that execs systemd, as vminitd does. It costs what vminitd does not do
// in the same way, so it is kept to three execs: the key is read from a file the shell sources and
// written by its printf, and whether /run is mounted is read from mountinfo, all builtins. The
// ledger gives it a window of its own (docs/measuring.md, "The ledger"). vminitd's own work on
// spin's path is not measured here.
//
// On the shirudo machine it runs after a systemd initrd, which has mounted /proc and /run and
// switched to the root with them, and neither is mounted again: a /run mounted over the initrd's
// hid what its units left there, and shirudo.service in the root never ran (laptop, 2026-11-28).
// The initrd's systemd hands its state only to a systemd it execs itself, so the root's starts as
// it would after vminitd, not knowing an initrd ran (systemd-analyze counts it as the kernel's).
func (k *Key) handoff() Edit {
	return Edit{
		Files: map[string]string{
			"/etc/ssh/sshd_config.d/00-spin-host-key.conf": "HostKey /run/spin/ssh/ssh_host_ed25519_key\n",
			spinHandoffInit: `#!/bin/sh
[ -e /proc/self ] || mount -t proc proc /proc
run=
while read -r _ _ _ _ at _; do [ "$at" = /run ] && run=1; done < /proc/self/mountinfo
[ -n "$run" ] || mount -t tmpfs -o mode=0755,nosuid,nodev,size=20%,nr_inodes=800k tmpfs /run
mkdir -p -m 0700 /run/spin/ssh
umask 077
. /usr/local/lib/spin-lab/host-key
printf '%s\n' "$key" > /run/spin/ssh/ssh_host_ed25519_key
exec /sbin/init
`,
			"/usr/local/lib/spin-lab/host-key": "key='" + k.hostKey + "'\n",
		},
		Setup: `chmod 0755 "$MNT` + spinHandoffInit + `"
chmod 0700 "$MNT/usr/local/lib/spin-lab"
chmod 0600 "$MNT/usr/local/lib/spin-lab/host-key"
`,
	}
}

// Edits are what a boot logged into with k needs in its overlay: Edit, and on spin's path
// spinsPath and spin's handoff after it.
func (k *Key) Edits() []Edit {
	if k.SpinsPath {
		return []Edit{k.Edit(), rootLogin, spinsPath, k.handoff()}
	}
	return []Edit{k.Edit()}
}

// Init is what a boot logged into with k runs as PID 1: spin's handoff on spin's path, which execs
// /sbin/init, and /sbin/init on the lane.
func (k *Key) Init() string {
	if k.SpinsPath {
		return spinHandoffInit
	}
	return "/sbin/init"
}

// Edit is what a boot logged into with k needs in its overlay: k in spin's authorized_keys,
// owned by spin (sshd's StrictModes refuses one it cannot trust, which reads as a login that never
// comes), the echo getty, and sshd@ ordered after the image's host key generation - which the image
// carries since 2026-11-12, and is written here as well because the lab boots published releases,
// and one from before it cannot be logged into over vsock at all.
func (k *Key) Edit() Edit {
	files := GettyDropin(GettyEcho)
	files["/etc/systemd/system/sshd@.service.d/keygen.conf"] = "[Unit]\nWants=spin-machine-sshd-keygen.service\nAfter=spin-machine-sshd-keygen.service\n"
	return Edit{Files: files, Setup: `ids=$(awk -F: '$1=="spin"{print $3":"$4}' "$MNT/etc/passwd"); test -n "$ids"
install -d -m 700 -o "${ids%:*}" -g "${ids#*:}" "$MNT/home/spin/.ssh"
printf '%s' '` + string(k.public) + `' > "$MNT/home/spin/.ssh/authorized_keys"
chown "${ids%:*}:${ids#*:}" "$MNT/home/spin/.ssh/authorized_keys"
chmod 600 "$MNT/home/spin/.ssh/authorized_keys"
`}
}

// NewCID is a vsock context id for one machine. They are the host's: two machines with one fail
// to start, so this is drawn from a range nothing else here uses.
func NewCID() uint32 {
	return uint32(100000 + rand.IntN(1<<20)) // mutate-exempt: where the range starts; any start clear of the host's own context ids (0-2) and its other machines' holds
}

// DialVsock connects to cid's port 22. The connect timeout is short because a machine not yet
// started is the common answer, and the default is two seconds of not knowing.
// mutate-lane: TestEveryProbeMeasuresATree
func DialVsock(cid uint32) (net.Conn, error) { return dialVsock(nil, cid) }

// dialVsock is DialVsock of a machine in in.
// mutate-lane: TestEveryProbeMeasuresATree
func dialVsock(in *SpinNet, cid uint32) (net.Conn, error) {
	var fd int
	var err error
	in.do(func() { fd, err = unix.Socket(unix.AF_VSOCK, unix.SOCK_STREAM|unix.SOCK_CLOEXEC, 0) })
	if err != nil {
		return nil, fmt.Errorf("opening a vsock socket: %w", err)
	}
	tv := unix.NsecToTimeval((50 * time.Millisecond).Nanoseconds())
	_ = unix.SetsockoptTimeval(fd, unix.AF_VSOCK, unix.SO_VM_SOCKETS_CONNECT_TIMEOUT, &tv)
	if err := unix.Connect(fd, &unix.SockaddrVM{CID: cid, Port: 22}); err != nil {
		_ = unix.Close(fd)
		return nil, fmt.Errorf("connecting to vsock %d:22: %w", cid, err)
	}
	// Non-blocking, so that os.NewFile puts it on Go's poller: a blocking descriptor is closed
	// only once nothing reads it, and the SSH client's reader blocks on it until the guest sends
	// something, which it never does. Every login stayed open in the guest - its forwarder's
	// child, sshd-session and logind's session - and a checkpoint saved after a login carried
	// it, to be torn down on the guest's one vCPU beside the restored login (laptop, 2026-11-21).
	if err := unix.SetNonblock(fd, true); err != nil {
		_ = unix.Close(fd)
		return nil, fmt.Errorf("making the vsock socket non-blocking: %w", err)
	}
	return vsockConn{os.NewFile(uintptr(fd), "vsock")}, nil
}

// HandshakeWait bounds an SSH handshake over vsock that has no deadline of its own to keep: a guest
// that accepts and then says nothing holds the client's first read until the deadline.
const HandshakeWait = 10 * time.Second

// Handshake logs in over conn, a connection to cid's port 22, as config says, by deadline, and
// closes conn when it cannot. A guest that accepts and then stalls is an error at deadline, not a
// wait that never ends (#1092).
func Handshake(conn net.Conn, cid uint32, config *xssh.ClientConfig, deadline time.Time) (*xssh.Client, error) {
	_ = conn.SetDeadline(deadline)
	c, chans, reqs, err := xssh.NewClientConn(conn, "vsock", config)
	if err != nil {
		_ = conn.Close()
		return nil, fmt.Errorf("ssh to vsock %d:22: %w", cid, err)
	}
	_ = conn.SetDeadline(time.Time{})
	return xssh.NewClient(c, chans, reqs), nil
}

// Login runs `true` as k.User over SSH on cid's port 22, offering only the key exchange kex, and says
// how long it took from the connect. The client offers mlkem768x25519-sha256 because it is the one
// key exchange the image's sshd accepts; the runners' OpenSSH 9.6 has no ML-KEM and is refused.
// mutate-lane: TestEveryProbeMeasuresATree
func (k *Key) Login(cid uint32, kex string) (time.Duration, error) {
	d, _, err := k.Run(cid, kex, "true")
	return d, err
}

// Run runs command as k.User over SSH on cid's port 22 and returns how long it took from the
// connect and what it wrote.
// mutate-lane: TestEveryProbeMeasuresATree
func (k *Key) Run(cid uint32, kex, command string) (time.Duration, string, error) {
	return k.run(cid, kex, command, time.Now().Add(HandshakeWait), func(c net.Conn) net.Conn { return c })
}

// run is Run over the connection wrap makes of the vsock one, its handshake done by deadline.
// mutate-lane: TestEveryProbeMeasuresATree
func (k *Key) run(cid uint32, kex, command string, deadline time.Time, wrap func(net.Conn) net.Conn) (time.Duration, string, error) {
	t0 := time.Now()
	conn, err := dialVsock(k.net, cid)
	if err != nil {
		return 0, "", err
	}
	out, err := k.session(wrap(conn), cid, kex, command, deadline)
	if err != nil {
		return 0, "", err
	}
	return time.Since(t0), out, nil
}

// session runs command as k.User over SSH on conn, a connection to cid's port 22, its handshake
// done by deadline, and closes it.
// mutate-lane: TestEveryProbeMeasuresATree
func (k *Key) session(conn net.Conn, cid uint32, kex, command string, deadline time.Time) (string, error) {
	defer func() { _ = conn.Close() }()
	client, err := Handshake(conn, cid, k.config(kex), deadline)
	if err != nil {
		return "", err
	}
	defer func() { _ = client.Close() }()
	s, err := client.NewSession()
	if err != nil {
		return "", fmt.Errorf("opening a session on vsock %d:22: %w", cid, err)
	}
	defer func() { _ = s.Close() }()
	out, err := s.Output(command)
	if err != nil {
		return "", fmt.Errorf("running %q on vsock %d:22: %w: %s", command, cid, err, strings.TrimSpace(string(out)))
	}
	return string(out), nil
}

// config is the client's configuration for a login as k.User, offering only the key exchange kex
// and the composite host key.
func (k *Key) config(kex string) *xssh.ClientConfig {
	return &xssh.ClientConfig{
		User: k.User(),
		Auth: []xssh.AuthMethod{xssh.PublicKeys(k.Signer)},
		// codeql[go/insecure-hostkeycallback] vsock reaches only this host's own guest, whose keys its boot made: no key to check, no network to impersonate it on.
		HostKeyCallback:   xssh.InsecureIgnoreHostKey(),
		HostKeyAlgorithms: []string{xssh.KeyAlgoMLDSA44Ed25519},
		Config:            xssh.Config{KeyExchanges: []string{kex}},
	}
}

// LoggedIn logs in on mc's cid until a login is done, and returns how long after t0 that was. A
// machine never logged into is a Miss; one that exits first says why at once (Machine.Exited), not
// when the wait runs out.
//
// It does not ask whether something accepts first and close that connection. On spin's path that
// connection reaches the forwarder, which opens one to sshd, and sshd starts a session for it on
// the guest's one vCPU beside the login measured. spin makes no such connection: its runner opens
// the user's, once. Without it, the restored login read −3.6 ms [−7.3, −1.7] (bench, spin's shape,
// 30 a side, lab 44977850524).
// mutate-lane: TestEveryProbeMeasuresATree
func (k *Key) LoggedIn(mc *Machine, cid uint32, t0 time.Time) (time.Duration, error) {
	deadline := t0.Add(60 * time.Second)
	var last error
	for time.Now().Before(deadline) {
		if _, _, last = k.run(cid, xssh.KeyExchangeMLKEM768X25519, "true", deadline, func(c net.Conn) net.Conn { return c }); last == nil {
			return time.Since(t0), nil
		}
		if err := mc.Exited(); err != nil {
			return 0, err
		}
		time.Sleep(2 * time.Millisecond)
	}
	return 0, Miss("never logged into on vsock: %v", last)
}

// firstLogin waits until deadline for cid's sshd to accept on vsock, and runs command over the
// connection it accepted, then over new ones while that fails, as a login spin starts is. It
// answers when sshd accepted, from t0. The first login runs over the connection accepted: a login
// on a new one, after the accepted one closed, had sshd start a session for that one on the
// guest's one vCPU beside the login timed, which spin, opening the user's connection once, never
// makes it do (#450).
// mutate-lane: TestEveryProbeMeasuresATree
func (m *Measurement) firstLogin(mc *Machine, cid uint32, t0, deadline time.Time, command string) (time.Duration, error) {
	var accepts time.Duration
	var first net.Conn
	for first == nil && time.Now().Before(deadline) {
		c, err := dialVsock(m.Key.net, cid)
		if err == nil {
			accepts, first = time.Since(t0), c
			break
		}
		if err := mc.Exited(); err != nil {
			return 0, err
		}
		time.Sleep(2 * time.Millisecond)
	}
	if first == nil {
		return 0, Miss("sshd never accepted on vsock; spin-machine: %s", strings.TrimSpace(mc.Stderr.String()))
	}
	_, why := m.Key.session(first, cid, xssh.KeyExchangeMLKEM768X25519, command, deadline)
	if why != nil {
		m.Logf("the login on the connection accepted failed, logging in again: %v", why)
	}
	for why != nil && time.Now().Before(deadline) {
		if err := mc.Exited(); err != nil {
			return 0, err
		}
		time.Sleep(10 * time.Millisecond)
		_, _, why = m.Key.run(cid, xssh.KeyExchangeMLKEM768X25519, command, deadline, func(c net.Conn) net.Conn { return c })
	}
	if why != nil {
		return 0, Miss("sshd accepted and no login came: %v", why)
	}
	return accepts, nil
}

// vsockConn is a connected vsock socket as the net.Conn x/crypto/ssh takes: net.FileConn knows no
// AF_VSOCK address, and nothing here asks for one.
type vsockConn struct{ *os.File }

type vsockAddr struct{}

func (vsockAddr) Network() string { return "vsock" }
func (vsockAddr) String() string  { return "vsock" }

func (vsockConn) LocalAddr() net.Addr  { return vsockAddr{} }
func (vsockConn) RemoteAddr() net.Addr { return vsockAddr{} }

// shortDir is a directory for a machine's sockets: a Unix socket's path fits in 108 bytes, and a
// scratch directory on a runner's disk need not leave room for it (AGENTS.md).
func shortDir() (string, error) {
	d, err := os.MkdirTemp("/tmp", "lab")
	if err != nil {
		return "", fmt.Errorf("making a directory for sockets: %w", err)
	}
	return d, nil
}
