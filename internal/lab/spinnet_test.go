// SPDX-License-Identifier: Apache-2.0

package lab

import (
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
)

// spin's machine is made and booted in a namespace of the lab's with a TAP of the lab's user for
// its NIC, as a spin host makes and starts a workspace's: spin's runner is asked for the NIC on a
// TAP there, and each boot is given one of its own there, at the uplink's MTU. Skipped where the
// host lets the lab make no namespace with a TAP in it.
func TestSpinsMachineHasANICInANamespaceOfTheLabs(t *testing.T) {
	if net, err := newSpinNet(1500); err != nil {
		t.Skipf("no namespace of the lab's: %v", err)
	} else if _, err := net.tap(); err != nil {
		net.close()
		t.Skipf("no TAP in a namespace of the lab's: %v", err)
	} else {
		net.close()
	}
	sudo, err := exec.LookPath("sudo")
	if err != nil {
		t.Skipf("no sudo to make a TAP: %v", err)
	}
	spin, tree := spinMakes(t), spinTree(t, "A", true)
	// spinMakes's sudo runs nothing; the TAPs are made by the host's.
	fake, err := exec.LookPath("sudo")
	if err != nil {
		t.Fatal(err)
	}
	bin := t.TempDir()
	write(t, filepath.Join(bin, "sudo"), []byte("#!/bin/sh\n[ \"$1\" = nsenter ] && exec "+sudo+" -n \"$@\"\nexec "+fake+" \"$@\"\n"))
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	ns := func(who string) string { return `readlink /proc/self/ns/net > "` + who + `.ns"` }
	write(t, spin.Runner(), []byte("#!/bin/sh\n[ \"$1 $2\" = 'lab tpm' ] && exec echo \"$6/tpm\"\n"+ns(spin.Runner())+
		"\nprintf '%s\\n' \"$@\" > "+spin.Runner()+".args\nexec cat \"$4/spin.json\"\n"))
	write(t, tree.SpinMachine(), []byte("#!/bin/sh\n"+ns(tree.SpinMachine())+"\nprintf '%s\\n' \"$@\" > "+tree.SpinMachine()+".args\n"))
	o := spinShape()
	o["nic"] = "true"
	sm, err := tree.makeSpin(t.Context(), spin, t.TempDir(), o, io.Discard)
	if err != nil {
		t.Fatal(err)
	}
	defer sm.net.close()
	host, err := os.Readlink("/proc/self/ns/net")
	if err != nil {
		t.Fatal(err)
	}
	runnerNS := strings.TrimSpace(read(t, spin.Runner()+".ns"))
	asked := strings.Split(strings.TrimSpace(read(t, spin.Runner()+".args")), "\n")
	if runnerNS == host || !slices.Equal(asked[len(asked)-2:], []string{"--tap", sm.tap}) {
		t.Errorf("spin's runner made the machine in %s (the lab's is %s) with %q; want it in a namespace of its own with --tap %s", runnerNS, host, asked, sm.tap)
	}

	m := &Measurement{Tree: tree, Options: o, Dir: t.TempDir(), Key: &Key{}, Spin: spin, spin: sm, log: io.Discard}
	defer func() {
		for _, f := range m.cleanup {
			f()
		}
	}()
	tap, err := sm.net.tap()
	if err != nil {
		t.Fatal(err)
	}
	mc, _, err := m.Boot(t.Context(), nil, Workspace{Overlay: "/o.qcow2", tpm: "/tpm1", tap: tap}, 11, "/q")
	if err != nil {
		t.Fatal(err)
	}
	<-mc.Done()
	booted := strings.Split(strings.TrimSpace(read(t, tree.SpinMachine()+".args")), "\n")
	if want := append(sm.bootArgs(tree, o, "/o.qcow2", "/tpm1", "/q", 11), "--tap", tap); !slices.Equal(booted, want) {
		t.Errorf("spin's machine was booted with %q, want %q", booted, want)
	}
	if bootNS := strings.TrimSpace(read(t, tree.SpinMachine()+".ns")); bootNS != runnerNS {
		t.Errorf("spin's machine was booted in %s, and made in %s", bootNS, runnerNS)
	}

	mtu, err := uplinkMTU("/")
	if err != nil {
		t.Fatal(err)
	}
	in := func(argv ...string) string {
		t.Helper()
		argv = sm.net.in(argv...)
		out, err := exec.Command(argv[0], argv[1:]...).CombinedOutput()
		if err != nil {
			t.Fatalf("%v: %s", err, out)
		}
		return string(out)
	}
	link := in("ip", "-d", "-o", "link", "show", tap)
	for _, want := range []string{"mtu " + strconv.Itoa(mtu) + " ", ",UP", "tun type tap pi off vnet_hdr on persist on"} {
		if !strings.Contains(link, want) {
			t.Errorf("the boot's TAP is %s, without %q", link, want)
		}
	}
	if caps := in("grep", "CapEff", "/proc/self/status"); !strings.HasSuffix(strings.TrimSpace(caps), "0000000000000000") {
		t.Errorf("a program run in the lab's namespace has capabilities there: %s", caps)
	}
	sm.net.close()
	if _, err := os.Stat("/proc/" + strconv.Itoa(sm.net.holder.Process.Pid) + "/ns/net"); err == nil {
		t.Error("the lab's namespace is held after it was closed")
	}
}

// A spin host gives a workspace's NIC the MTU of the link its default route leaves by.
func TestASpinNICIsAtTheUplinksMTU(t *testing.T) {
	root := t.TempDir()
	write(t, filepath.Join(root, "proc", "net", "route"), []byte("Iface\tDestination\tGateway\n"+
		"lo\ndocker0\tAC110000\t00000000\nens5\t00000000\n"))
	write(t, filepath.Join(root, "sys", "class", "net", "ens5", "mtu"), []byte("9001\n"))
	if mtu, err := uplinkMTU(root); err != nil || mtu != 9001 {
		t.Errorf("uplinkMTU = %d, %v; want ens5's 9001", mtu, err)
	}
	write(t, filepath.Join(root, "proc", "net", "route"), []byte("Iface\tDestination\tGateway\ndocker0\tAC110000\t00000000\n"))
	if _, err := uplinkMTU(root); err == nil || !strings.Contains(err.Error(), "no default route") {
		t.Errorf("a host with no default route: %v", err)
	}
}

// A NIC is spin's machine's, and the result's shape says it was there; its boot needs a
// spin-machine that takes --tap.
func TestANICIsSpinsMachinesAndTheShapeSaysSo(t *testing.T) {
	o, err := settle(&spinProbe{}, Options{"nic": "true"})
	if err != nil || !strings.HasSuffix(shapeOf(o), ", a NIC on a TAP") {
		t.Errorf("settle = %v, %v; shape %q", o, err, shapeOf(o))
	}
	if needs := bootsNeeds(o); !slices.Contains(needs, Need{"boot", "tap"}) || !slices.Contains(needs, Need{"args", "tap"}) {
		t.Errorf("a boot with a NIC needs %v", needs)
	}
	if o, err := settle(&spinProbe{}, nil); err != nil || o.Bool("nic") || strings.Contains(shapeOf(o), "NIC") || slices.Contains(bootsNeeds(o), Need{"boot", "tap"}) {
		t.Errorf("spin's machine by default: %v, %v, %q", o, err, shapeOf(o))
	}
	if _, err := settle(&spinProbe{}, Options{"nic": "true", "machine": machinePlain, "login": "lane"}); err == nil || !strings.Contains(err.Error(), "spin's machine's") {
		t.Errorf("a NIC on the plain machine: %v", err)
	}
}
