// SPDX-License-Identifier: Apache-2.0

package lab

import (
	"bytes"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"golang.org/x/sys/unix"
)

// inASpinNet is the argument of a test inSpinNet runs again, and spinNet the SpinNet it has, taken
// before the test starts (TestMain), which then has the environment of the one that ran it.
const inASpinNet = "in-a-spin-net"

var spinNet *SpinNet

// inSpinNet runs the test t is in again, in a process with a SpinNet, and is that SpinNet there and
// nil here, where the test has been run and is over. It skips t where the host makes none.
func inSpinNet(t *testing.T) *SpinNet {
	t.Helper()
	if spinNet != nil {
		return spinNet
	}
	if !CanSudo() {
		t.Skip("only root makes a SpinNet, and sudo asks")
	}
	var said bytes.Buffer
	err := InSpinNet(t.Context(), &said, &said, "-test.run=^"+t.Name()+"$", "-test.v", "-test.timeout=0", inASpinNet)
	if strings.Contains(said.String(), "no SpinNet:") {
		t.Skipf("this host makes none: %s", said.String())
	}
	if err != nil || !strings.Contains(said.String(), "--- PASS: "+t.Name()) {
		t.Errorf("in a SpinNet: %v\n%s", err, said.String())
	}
	return nil
}

// Each of spin's machines is served, booted, handed off and dialled in one network namespace whose
// vsock is its own, by the lab's user with no capability there, and nothing else of the lab's is in
// it, nor another of its machines: a guest's CID is then no other machine's of the host, and the
// ports spin's runner serves a guest on no other guest's. With a NIC its TAP is there too, the lab's
// user's, as a spin host makes a workspace's: one spin's runner is asked for the NIC on, and one for
// each boot, up and at the uplink's MTU. The lab dials a guest from a reserved port, which it may
// bind only there.
func TestSpinsMachineIsInANamespaceWhoseVsockIsItsOwn(t *testing.T) {
	net := inSpinNet(t)
	if net == nil {
		return
	}
	sudo, err := exec.LookPath("sudo")
	if err != nil {
		t.Fatal(err)
	}
	// Each program says where it ran, who as, and what it could do there.
	where := `echo "$(readlink /proc/self/ns/net) vsock $(cat /proc/sys/net/vsock/ns_mode) uid $(id -u) $(grep CapEff /proc/self/status | tr -s '\t' ' ')"`
	m, _ := onSpins(t, where+" > \"$0.boot\"", where+" > \"$0.$2\"")
	spin, tree := spinMakes(t), spinTree(t, "A", true)
	spin.Net, m.Spin.Net, m.Options["nic"] = net, net, "true"
	// spinMakes's sudo runs nothing; the TAPs are made by the host's.
	fake, err := exec.LookPath("sudo")
	if err != nil {
		t.Fatal(err)
	}
	bin := t.TempDir()
	write(t, filepath.Join(bin, "sudo"), []byte("#!/bin/sh\n[ \"$1\" = ip ] && exec "+sudo+" -n \"$@\"\nexec "+fake+" \"$@\"\n"))
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	write(t, spin.Runner(), []byte("#!/bin/sh\n[ \"$1 $2\" = 'lab tpm' ] && exec echo \"$6/tpm\"\n"+
		where+" > \"$0.machine\"\nprintf '%s\\n' \"$@\" > \"$0.args\"\nip link show dev spin0 > \"$0.tap\"\nexec cat \"$4/spin.json\"\n"))
	if _, err := tree.makeSpin(t.Context(), spin, t.TempDir(), m.Options, io.Discard); err != nil {
		t.Fatal(err)
	}
	if asked := strings.Split(strings.TrimSpace(read(t, spin.Runner()+".args")), "\n"); !slices.Equal(asked[len(asked)-2:], []string{"--tap", "spin0"}) || read(t, spin.Runner()+".tap") == "" {
		t.Errorf("spin's runner made the machine with %q; want it given a TAP that is there", asked)
	}

	here, err := os.Readlink("/proc/thread-self/ns/net")
	if err != nil {
		t.Fatal(err)
	}
	none := fmt.Sprintf("vsock local uid %d CapEff: 0000000000000000", os.Getuid())
	in := map[string]bool{here: true}
	for _, name := range []string{"one.qcow2", "two.qcow2"} {
		ws, err := m.Workspace(t.Context(), name)
		if err != nil {
			t.Fatal(err)
		}
		mc, handedOff, err := m.Boot(nil, ws, "/q")
		if err != nil {
			t.Fatal(err)
		}
		<-mc.Done()
		if err := handedOff(); err != nil {
			t.Error(err)
		}
		var there string
		if err := ws.net.do(func() (err error) { there, err = os.Readlink("/proc/thread-self/ns/net"); return err }); err != nil || in[there] {
			t.Fatalf("%s's namespace is %s, %v, which is the lab's own or another machine's: %v", name, there, err, in)
		}
		in[there] = true
		for what, file := range map[string]string{"served by spin's runner": m.Spin.Runner() + ".carry",
			"handed off by spin's runner": m.Spin.Runner() + ".handoff", "booted": m.Tree.SpinMachine() + ".boot"} {
			if got, want := strings.TrimSpace(read(t, file)), there+" "+none; got != want {
				t.Errorf("%s was %s in %s, want %s", name, what, got, want)
			}
		}
		mtu, err := uplinkMTU("/")
		if err != nil {
			t.Fatal(err)
		}
		var link []byte
		err = ws.net.do(func() (err error) {
			link, err = exec.Command("ip", "-d", "-o", "link", "show", "spin0").CombinedOutput()
			return err
		})
		for _, want := range []string{"mtu " + strconv.Itoa(mtu) + " ", ",UP", "tun type tap pi off vnet_hdr on persist on"} {
			if err != nil || !strings.Contains(string(link), want) {
				t.Errorf("%s's TAP is %s, %v, without %q", name, link, err, want)
			}
		}
		mc.Stop()
	}

	// The lab dials from a reserved port, another each time, which its user may bind nowhere else.
	a, err := net.another()
	if err != nil {
		t.Fatal(err)
	}
	ports := map[uint32]bool{}
	for range 2 {
		var fd int
		if err := a.do(func() (err error) { fd, err = reservedVsock(); return err }); err != nil {
			t.Fatal(err)
		}
		at, err := unix.Getsockname(fd)
		if err != nil || at.(*unix.SockaddrVM).Port > reservedPorts || ports[at.(*unix.SockaddrVM).Port] {
			t.Errorf("a dial is from %+v, %v, after %v; want another reserved port", at, err, ports)
		}
		ports[at.(*unix.SockaddrVM).Port] = true
		_ = unix.Close(fd)
	}
	if fd, err := reservedVsock(); err == nil {
		_ = unix.Close(fd)
		t.Error("the lab's user binds a reserved vsock port in the lab's own namespace")
	}
	a.close()
	if err := a.do(func() error { return nil }); err == nil {
		t.Error("a namespace let go is entered")
	}
}

// What shares a guest's CID never runs outside its machine's namespace: where that cannot be
// entered, it is not run at all.
func TestNothingRunsWhereAMachinesNamespaceIsNotEntered(t *testing.T) {
	notOne, err := os.Open(os.DevNull)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = notOne.Close() }()
	n, ran := &SpinNet{calls: make(chan func()), ns: notOne}, false
	go func() { (<-n.calls)() }()
	if err := n.do(func() error { ran = true; return nil }); err == nil || ran {
		t.Errorf("run = %v, %v; want it not run, and an error", ran, err)
	}
}

// The lab asks spin's supervisor for sshd as spin's runner does, and a login waits for its answer,
// to the deadline: one that says no, or says nothing, is no connection.
func TestSpinsSupervisorJoinsALoginToSSHD(t *testing.T) {
	for name, tc := range map[string]struct {
		answers []byte
		why     string
	}{
		"joined":     {answers: []byte{0}},
		"refused":    {answers: []byte{2}, why: "it joins no connection to sshd: status 2"},
		"unanswered": {why: "waiting for sshd"},
	} {
		lab, guest := net.Pipe()
		asked := make(chan []byte, 1)
		go func() {
			b := make([]byte, 3)
			_, _ = io.ReadFull(guest, b)
			asked <- b
			_, _ = guest.Write(tc.answers)
		}()
		err := askForSSH(lab, time.Now().Add(200*time.Millisecond))
		if got := <-asked; !slices.Equal(got, []byte{1, 0, 22}) {
			t.Errorf("%s: the supervisor was asked %v", name, got)
		}
		if (err == nil) != (tc.why == "") || err != nil && !strings.Contains(err.Error(), tc.why) {
			t.Errorf("%s: %v, want %q", name, err, tc.why)
		}
		if err == nil { // the login after it has a deadline of its own
			time.Sleep(250 * time.Millisecond)
			go func() { _, _ = guest.Write([]byte("SSH")) }()
			if _, err := io.ReadFull(lab, make([]byte, 3)); err != nil {
				t.Errorf("the connection joined is held to the answer's deadline: %v", err)
			}
		}
		_ = guest.Close()
		if err := askForSSH(lab, time.Now().Add(time.Second)); err == nil || !strings.Contains(err.Error(), "asking for sshd") {
			t.Errorf("%s: asked of a supervisor that is gone: %v", name, err)
		}
	}
}

// A spin host gives a workspace's NIC the MTU of the link its default route leaves by.
func TestASpinNICIsAtTheUplinksMTU(t *testing.T) {
	root := t.TempDir()
	route := filepath.Join(root, "proc", "thread-self", "net", "route")
	write(t, route, []byte("Iface\tDestination\tGateway\n"+
		"lo\ndocker0\tAC110000\t00000000\nens5\t00000000\n"))
	write(t, filepath.Join(root, "sys", "class", "net", "ens5", "mtu"), []byte("9001\n"))
	if mtu, err := uplinkMTU(root); err != nil || mtu != 9001 {
		t.Errorf("uplinkMTU = %d, %v; want ens5's 9001", mtu, err)
	}
	write(t, route, []byte("Iface\tDestination\tGateway\ndocker0\tAC110000\t00000000\n"))
	if _, err := uplinkMTU(root); err == nil || !strings.Contains(err.Error(), "no default route") {
		t.Errorf("a host with no default route: %v", err)
	}
}

// A NIC is spin's machine's, and the result's shape says it was there; its boot needs a
// spin-machine that takes --tap.
func TestANICIsSpinsMachinesAndTheShapeSaysSo(t *testing.T) {
	o, err := settle(&spinProbe{}, nil)
	if err != nil || !strings.HasSuffix(shapeOf(o), ", a NIC on a TAP") {
		t.Errorf("settle = %v, %v; shape %q", o, err, shapeOf(o))
	}
	if needs := bootsNeeds(o); !slices.Contains(needs, Need{"boot", "tap"}) || !slices.Contains(needs, Need{"args", "tap"}) {
		t.Errorf("a boot with a NIC needs %v", needs)
	}
	for _, none := range []Options{{"nic": "false"}, {"machine": machinePlain, "login": "lane"}} {
		if o, err := settle(&spinProbe{}, none); err != nil || o.Bool("nic") || strings.Contains(shapeOf(o), "NIC") || slices.Contains(bootsNeeds(o), Need{"boot", "tap"}) {
			t.Errorf("%v has a NIC: %v, %v, %q", none, o, err, shapeOf(o))
		}
	}
	if _, err := settle(&spinProbe{}, Options{"nic": "true", "machine": machinePlain, "login": "lane"}); err == nil || !strings.Contains(err.Error(), "spin's machine's") {
		t.Errorf("a NIC on the plain machine: %v", err)
	}
}
