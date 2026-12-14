// SPDX-License-Identifier: Apache-2.0

// Package rawguest boots a disposable guest of a release on a rawroot.Root until a unit says on the
// console that it passed or failed. boot/'s checks run on it, and internal/shirudo runs shirudo's
// operator in one. It is apart from rawroot so that rawroot imports nothing of machine, whose own
// lane tests edit a root with it.
package rawguest

import (
	"context"
	"fmt"
	"os"
	"strings"

	"github.com/spin-stack/machine/internal/rawroot"
	"github.com/spin-stack/machine/machine"
)

// Check boots a disposable guest of rel on root, whose unit prints ok or failed on the serial
// console, and returns what the console said once ok came first. Failed first, QEMU's exit or
// ctx's end is an error with the console in it. The guest has 2 CPUs and 1 GiB, under TCG where
// there is no /dev/kvm: what a check reads is behaviour, not time. shape changes the machine
// before it starts, said is given the machine and the console so far each time the guest has
// written to it, and more are disks beside root, each at its serial.
// mutate-lane: ./boot.TestTheShippedShirudoRunsOnTheRelease
func Check(ctx context.Context, rel *machine.Release, root *rawroot.Root, ok, failed string, shape func(*machine.Spec), said func(m *machine.QEMU, console string), more ...machine.DiskPath) (string, error) {
	if err := root.Fsck(); err != nil {
		return "", err
	}
	accel := "kvm"
	if _, err := os.Stat("/dev/kvm"); err != nil {
		accel = "tcg"
	}
	spec, err := rel.Spec(accel)
	if err != nil {
		return "", err
	}
	spec.BootCPUs = 2
	spec.Memory.BaseMB = 1024
	spec.Places = []machine.Place{{Serial: "root"}}
	c := machine.DefaultCmdline()
	c.Root = "/dev/vda"
	c.Init = "/sbin/init"
	spec.Cmdline = c
	for _, m := range more {
		spec.Places = append(spec.Places, machine.Place{Serial: m.Serial})
	}
	shape(&spec)
	console := rawroot.NewScreen()
	p, err := machine.Start(ctx, spec, machine.StartOptions{Console: console})
	if err != nil {
		return "", fmt.Errorf("starting the guest: %w", err)
	}
	defer p.Kill()
	d, err := machine.OpenDisk(machine.DiskPath{Serial: "root", Path: root.Path, Format: "raw"})
	if err != nil {
		return "", err
	}
	defer func() { _ = d.Close() }()
	disks := []machine.Disk{d}
	for _, m := range more {
		x, err := machine.OpenDisk(m)
		if err != nil {
			return "", err
		}
		defer func() { _ = x.Close() }()
		disks = append(disks, x)
	}
	if err := p.Boot(ctx, disks...); err != nil {
		return "", fmt.Errorf("booting: %w", err)
	}
	for {
		select {
		case <-console.News():
		case <-p.Exited():
		case <-ctx.Done():
		}
		text := console.String()
		if strings.Contains(text, failed) {
			return "", fmt.Errorf("guest check failed: the guest said %s\n%s\nQEMU %s", failed, text, p.Kill())
		}
		if ctx.Err() != nil {
			return "", fmt.Errorf("guest check failed: %w\n%s\nQEMU %s", ctx.Err(), text, p.Kill())
		}
		// Before the end is seen, so what the guest printed with its last line is still answered
		// by a machine that runs.
		said(p.QEMU, text)
		if strings.Contains(text, ok) {
			return text, nil
		}
		select {
		case <-p.Exited():
			return "", fmt.Errorf("guest check failed: QEMU %s\n%s", p.Wait(), text)
		default:
		}
	}
}
