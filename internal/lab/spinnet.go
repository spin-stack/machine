// SPDX-License-Identifier: Apache-2.0

package lab

import (
	"bufio"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"syscall"
	"time"
)

// spinNet is the network namespace spin's machine is made and booted in when it has a NIC
// (nic=true), as a spin host makes and starts a workspace's machine in the workspace's own: a
// namespace of the lab's, with a TAP of the lab's user for spin's runner to read the NIC from and
// one more for each boot (spin-stack/spin#3498). A spin host's runner opens only a TAP its caller
// owns, and none in the host's namespace.
//
// The namespace is a user and a network namespace held by a process that sleeps in them, so that
// the lab needs no root to make it, enter it, or have it gone: it goes when the holder does. A
// process is run in it as the lab's user (in), with no capability there. Each TAP is made by root,
// `ip tuntap` in the network namespace alone, as the lab's user's, at the MTU of the host's uplink,
// as spin's runner makes a workspace's (PathMTU): the lab's user has every capability in its own
// namespace, and a bench host's nsenter (util-linux 2.39) cannot keep one past its exec
// (--keep-caps, lab.yml 50222949853).
type spinNet struct {
	holder *exec.Cmd
	mtu    int
	taps   atomic.Int32
}

// newSpinNet makes a spinNet for a machine whose NICs are at mtu.
// mutate-lane: TestSpinsMachineHasANICInANamespaceOfTheLabs, which makes a namespace
func newSpinNet(mtu int) (_ *spinNet, err error) {
	holder := exec.Command("unshare", "--user", "--map-current-user", "--net", "--", "sleep", "infinity")
	holder.SysProcAttr = &syscall.SysProcAttr{Pdeathsig: syscall.SIGKILL} // a lab that dies leaves no namespace behind
	if err := holder.Start(); err != nil {
		return nil, fmt.Errorf("making the namespace spin's machine's NIC is in: %w", err)
	}
	n := &spinNet{holder: holder, mtu: mtu}
	defer func() {
		if err != nil {
			n.close()
		}
	}()
	// unshare leaves this process's namespaces and only then runs sleep: the namespace is the
	// holder's once its network namespace is no longer the lab's.
	own, err := os.Readlink("/proc/self/ns/net")
	if err != nil {
		return nil, err
	}
	for deadline := time.Now().Add(10 * time.Second); ; time.Sleep(5 * time.Millisecond) {
		ns, err := os.Readlink(fmt.Sprintf("/proc/%d/ns/net", holder.Process.Pid))
		if err == nil && ns != own {
			break
		}
		if time.Now().After(deadline) {
			return nil, fmt.Errorf("the namespace spin's machine's NIC is in was not made: %v", err)
		}
	}
	return n, nil
}

// tap makes a TAP in n of the lab's user, at n's MTU and up, as a spin host's runner makes a
// workspace's, and returns its name.
// mutate-lane: TestSpinsMachineHasANICInANamespaceOfTheLabs, which makes a namespace
func (n *spinNet) tap() (string, error) {
	name := "spin" + strconv.Itoa(int(n.taps.Add(1)))
	uid := strconv.Itoa(os.Getuid())
	for _, ip := range [][]string{{"tuntap", "add", "mode", "tap", "vnet_hdr", "user", uid, "name", name},
		{"link", "set", name, "mtu", strconv.Itoa(n.mtu), "up"}} {
		argv := append([]string{"sudo", "nsenter", "--target", strconv.Itoa(n.holder.Process.Pid), "--net", "--", "ip"}, ip...)
		if out, err := exec.Command(argv[0], argv[1:]...).CombinedOutput(); err != nil { //nolint:gosec // ip, in the lab's namespace
			return "", fmt.Errorf("making the TAP %s spin's machine's NIC is on: ip %s: %w: %s", name, strings.Join(ip, " "), err, strings.TrimSpace(string(out)))
		}
	}
	return name, nil
}

// in is argv run in n as the lab's user, with no capability there.
func (n *spinNet) in(argv ...string) []string {
	return append([]string{"nsenter", "--target", strconv.Itoa(n.holder.Process.Pid), "--user", "--net", "--preserve-credentials", "--"}, argv...)
}

// close ends n's holder, and with it the namespace and its TAPs.
func (n *spinNet) close() {
	_ = n.holder.Process.Kill()
	_ = n.holder.Wait()
}

// uplinkMTU is the MTU of the link this host's default route leaves by: the MTU spin's runner
// gives a workspace's TAP on its uplink (spin's network.PathMTU), read from /proc and /sys under
// root.
func uplinkMTU(root string) (int, error) {
	f, err := os.Open(filepath.Join(root, "proc", "net", "route"))
	if err != nil {
		return 0, err
	}
	defer func() { _ = f.Close() }()
	lines := bufio.NewScanner(f)
	for lines.Scan() {
		fields := strings.Fields(lines.Text())
		if len(fields) < 2 || fields[1] != "00000000" { // the default route's destination
			continue
		}
		b, err := os.ReadFile(filepath.Join(root, "sys", "class", "net", fields[0], "mtu"))
		if err != nil {
			return 0, err
		}
		return strconv.Atoi(strings.TrimSpace(string(b)))
	}
	return 0, errors.New("no default route: a spin host's runner gives a workspace's NIC its uplink's MTU, and this host has no uplink")
}
