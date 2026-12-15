// SPDX-License-Identifier: Apache-2.0

package lab

import (
	"fmt"
	"os/exec"
	"regexp"
	"strings"

	"github.com/spin-stack/machine/internal/shirudo"
)

// Need is a command of a tree's spin-machine, and one of its flags, that a probe runs.
type Need struct{ Command, Flag string }

// bootNeeds are the boot flags every probe's boots pass (Measurement.BootArgs).
var bootNeeds = []Need{{"boot", "release"}, {"boot", "disk"}, {"boot", "memory"}, {"boot", "cpus"},
	{"boot", "max-memory"}, {"boot", "max-cpus"}, {"boot", "hotplug-disks"}}

// CanRun says why tree t's spin-machine cannot run probe p with options o, or nil when it can,
// before anything boots: a release older than what the probe asks of it is a row that says so,
// not an experiment that stops halfway. On the shirudo machine that is also a tree that cannot
// boot it, or has none and cannot make one, which is refused by name and not booted plain; off it,
// a tree whose shirudo was built (--shirudo), which would be its release under another name.
func CanRun(p Probe, o Options, t *Tree) error {
	needs := p.Needs(o)
	if err := lacks(t, needs); err != nil {
		return err
	}
	if o["machine"] == machineSpin { // spin's machine boots the release's shirudo, with spin's initrd
		return nil
	}
	if !bootsShirudo(needs, o) {
		if p, ok := t.Manifest.Parts["shirudo"]; ok {
			return fmt.Errorf("its shirudo is %s, and this run boots no shirudo machine to measure it on", p.Source)
		}
		return nil
	}
	if err := lacks(t, shirudoNeeds(needs)); err != nil {
		return fmt.Errorf("%w, which the shirudo machine needs (machine=plain boots the one without it)", err)
	}
	if t.Manifest.Shirudo != nil {
		return nil
	}
	if err := shirudo.CanMake(t.Dir); err != nil {
		return fmt.Errorf("it cannot make the shirudo machine (machine=plain boots the one without it): %w", err)
	}
	return nil
}

// lacks says which of needs tree t's spin-machine has not, or nil when it has them all.
func lacks(t *Tree, needs []Need) error {
	help := map[string]string{}
	for _, need := range needs {
		out, seen := help[need.Command]
		if !seen {
			// A command it has prints its usage on -h; one it has not prints the command's.
			b, _ := exec.Command(t.SpinMachine(), need.Command, "-h").CombinedOutput()
			out = string(b)
			help[need.Command] = out
		}
		if !strings.Contains(out, "Usage of "+need.Command+":") {
			return fmt.Errorf("its spin-machine has no %s command", need.Command)
		}
		if need.Flag != "" && !regexp.MustCompile(`(?m)^\s+-`+regexp.QuoteMeta(need.Flag)+`\b`).MatchString(out) {
			return fmt.Errorf("its spin-machine's %s has no --%s", need.Command, need.Flag)
		}
	}
	return nil
}
