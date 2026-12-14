// SPDX-License-Identifier: Apache-2.0

package lab

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/spin-stack/machine/machine"
	"github.com/spin-stack/machine/qmp"
)

// hostBaseline is the newest named CPU model this host can run a machine of with the tree at dir:
// its QEMU, started held with no disk, asked which models it can run here with nothing missing
// (machine.QEMU.CPUModels), and machine.Baseline over this one host.
//
// On the host that measures, not where the experiment is written: the bench fleet is nested, and
// its L0 hides features the silicon has - la57, TSX, fsrm - so a model chosen by the CPU's name
// (GraniteRapids-v1 for a Xeon 6) is one QEMU refuses there, which cost a lab run 50 minutes of
// boots timing out (44657973748, 2026-11-20).
func hostBaseline(dir string) (string, error) {
	socks, err := shortDir()
	if err != nil {
		return "", err
	}
	defer func() { _ = os.RemoveAll(socks) }()
	qmp := filepath.Join(socks, "cpu.qmp")
	cmd := exec.Command(filepath.Join(dir, "bin", "spin-machine"), "boot", "--release", dir, "--held", "--qmp", qmp,
		"--disk", "-", "--memory", "256", "--console", "none")
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	if err := cmd.Start(); err != nil {
		return "", fmt.Errorf("starting a held machine to ask which CPU models this host runs: %w", err)
	}
	exited := make(chan struct{})
	go func() { _ = cmd.Wait(); close(exited) }()
	defer func() { _ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL); <-exited }()
	gone := func() error {
		select {
		case <-exited:
			return errors.New("it exited")
		default:
			return nil
		}
	}
	if err := awaitMonitor(qmp, gone); err != nil {
		return "", fmt.Errorf("the held machine asked which CPU models this host runs: %w: %s", err, strings.TrimSpace(stderr.String()))
	}
	return baselineOn(qmp)
}

// errNoMonitor is a machine still running and no monitor where it was asked for one.
var errNoMonitor = errors.New("it opened no monitor in 30s")

// awaitMonitor waits until the monitor at sock is there, for 30 s at most, or until gone says the
// machine is gone: a refusal is not waited out.
func awaitMonitor(sock string, gone func() error) error {
	for deadline := time.Now().Add(30 * time.Second); !fileExists(sock); time.Sleep(5 * time.Millisecond) {
		if err := gone(); err != nil {
			return err
		}
		if time.Now().After(deadline) {
			return errNoMonitor
		}
	}
	return nil
}

// targetOf is the record of the machine whose monitor is sock, as cli's `spin-machine target`
// prints it, also kept at path.
func targetOf(ctx context.Context, cli, sock, path string) ([]byte, error) {
	var stderr bytes.Buffer
	cmd := exec.CommandContext(ctx, cli, "target", "--qmp", sock)
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		return nil, fmt.Errorf("spin-machine target: %w: %s", err, strings.TrimSpace(stderr.String()))
	}
	if err := os.WriteFile(path, out, 0o600); err != nil {
		return nil, fmt.Errorf("keeping the record: %w", err)
	}
	return out, nil
}

// baselineOn asks the machine on the monitor at socket which named models it can run, and picks this
// one host's baseline among them.
func baselineOn(socket string) (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	m, err := machine.Dial(ctx, socket, qmp.Observer{})
	if err != nil {
		return "", fmt.Errorf("asking which CPU models this host runs: %w", err)
	}
	defer func() { _ = m.Close() }()
	models, err := m.CPUModels(ctx)
	if err != nil {
		return "", err
	}
	best, err := machine.Baseline([][]machine.CPUModel{models})
	if err != nil {
		return "", fmt.Errorf("choosing this host's CPU model: %w", err)
	}
	return best.Name, nil
}
