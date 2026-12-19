// SPDX-License-Identifier: Apache-2.0

package lab

import (
	"bytes"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"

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

// spin's machine is made, booted, handed off and dialled in one network namespace whose vsock is
// its own, by the lab's user with no capability there, and nothing else of the lab's is in it: a
// guest's CID is then no other machine's of the host, and spin's runner dials no other. With a NIC
// its TAPs are there too, the lab's user's, as a spin host makes a workspace's: one spin's runner
// is asked for the NIC on, and one for each boot, up and at the uplink's MTU.
func TestSpinsMachineIsInANamespaceWhoseVsockIsItsOwn(t *testing.T) {
	net := inSpinNet(t)
	if net == nil {
		return
	}
	sudo, err := exec.LookPath("sudo")
	if err != nil {
		t.Fatal(err)
	}
	spin, tree := spinMakes(t), spinTree(t, "A", true)
	spin.Net = net
	// spinMakes's sudo runs nothing; the TAPs are made by the host's.
	fake, err := exec.LookPath("sudo")
	if err != nil {
		t.Fatal(err)
	}
	bin := t.TempDir()
	write(t, filepath.Join(bin, "sudo"), []byte("#!/bin/sh\n[ \"$1\" = ip ] && exec "+sudo+" -n \"$@\"\nexec "+fake+" \"$@\"\n"))
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	// Each program says where it ran, who as, and what it could do there.
	where := `echo "$(readlink /proc/self/ns/net) vsock $(cat /proc/sys/net/vsock/ns_mode) uid $(id -u) $(grep CapEff /proc/self/status | tr -s '\t' ' ')"`
	write(t, spin.Runner(), []byte("#!/bin/sh\n[ \"$1 $2\" = 'lab tpm' ] && exec echo \"$6/tpm\"\n"+
		where+" > \""+spin.Runner()+".$2\"\n[ \"$2\" = handoff ] && exit 0\n"+
		"printf '%s\\n' \"$@\" > "+spin.Runner()+".args\nexec cat \"$4/spin.json\"\n"))
	write(t, tree.SpinMachine(), []byte("#!/bin/sh\n[ \"$1\" = boot ] || exit 0\n"+where+" > "+tree.SpinMachine()+".boot\nprintf '%s\\n' \"$@\" > "+tree.SpinMachine()+".args\n"))
	o := spinShape()
	o["nic"] = "true"
	sm, err := tree.makeSpin(t.Context(), spin, t.TempDir(), o, io.Discard)
	if err != nil {
		t.Fatal(err)
	}
	if asked := strings.Split(strings.TrimSpace(read(t, spin.Runner()+".args")), "\n"); sm.tap == "" || !slices.Equal(asked[len(asked)-2:], []string{"--tap", sm.tap}) {
		t.Errorf("spin's runner made the machine with %q; want --tap %q", asked, sm.tap)
	}

	m := &Measurement{Tree: tree, Options: o, Dir: t.TempDir(), Key: &Key{net: net}, Spin: spin, spin: sm, log: io.Discard}
	defer func() {
		for _, f := range m.cleanup {
			f()
		}
	}()
	tap, err := net.tap()
	if err != nil {
		t.Fatal(err)
	}
	mc, handedOff, err := m.Boot(t.Context(), nil, Workspace{Overlay: "/o.qcow2", tpm: "/tpm1", tap: tap}, 11, "/q")
	if err != nil {
		t.Fatal(err)
	}
	<-mc.Done()
	if err := handedOff(); err != nil {
		t.Error(err)
	}
	booted := strings.Split(strings.TrimSpace(read(t, tree.SpinMachine()+".args")), "\n")
	if want := append(sm.bootArgs(tree, o, "/o.qcow2", "/tpm1", "/q", 11), "--tap", tap); !slices.Equal(booted, want) {
		t.Errorf("spin's machine was booted with %q, want %q", booted, want)
	}
	var here, there string
	if here, err = os.Readlink("/proc/thread-self/ns/net"); err != nil {
		t.Fatal(err)
	}
	net.do(func() { there, err = os.Readlink("/proc/thread-self/ns/net") })
	if err != nil || there == here {
		t.Fatalf("the namespace is %s, %v, and the lab's own is %s", there, err, here)
	}
	want := fmt.Sprintf("%s vsock local uid %d CapEff: 0000000000000000", there, os.Getuid())
	for what, file := range map[string]string{"made by spin's runner": spin.Runner() + ".machine",
		"handed off by spin's runner": spin.Runner() + ".handoff", "booted": tree.SpinMachine() + ".boot"} {
		if got := strings.TrimSpace(read(t, file)); got != want {
			t.Errorf("spin's machine was %s in %s, want %s", what, got, want)
		}
	}

	// A vsock port there is not the host's: one a guest or the lab binds leaves the host's free.
	var ln int
	net.do(func() { ln, err = unix.Socket(unix.AF_VSOCK, unix.SOCK_STREAM|unix.SOCK_CLOEXEC, 0) })
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = unix.Close(ln) }()
	if err := unix.Bind(ln, &unix.SockaddrVM{CID: unix.VMADDR_CID_ANY, Port: 2222}); err != nil {
		t.Fatal(err)
	}
	probe, err := unix.Socket(unix.AF_VSOCK, unix.SOCK_STREAM|unix.SOCK_CLOEXEC, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = unix.Close(probe) }()
	if err := unix.Bind(probe, &unix.SockaddrVM{CID: unix.VMADDR_CID_ANY, Port: 2222}); err != nil {
		t.Errorf("a vsock port bound in the namespace is taken in the lab's own: %v", err)
	}

	mtu, err := uplinkMTU("/")
	if err != nil {
		t.Fatal(err)
	}
	var link []byte
	net.do(func() { link, err = exec.Command("ip", "-d", "-o", "link", "show", tap).CombinedOutput() })
	for _, want := range []string{"mtu " + strconv.Itoa(mtu) + " ", ",UP", "tun type tap pi off vnet_hdr on persist on"} {
		if err != nil || !strings.Contains(string(link), want) {
			t.Errorf("the boot's TAP is %s, %v, without %q", link, err, want)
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
