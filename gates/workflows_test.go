// SPDX-License-Identifier: Apache-2.0

package gates_test

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"go.yaml.in/yaml/v3"
)

// workflow is what these gates read of a workflow: its jobs, each with its condition, what it
// needs, its permissions and its steps.
type workflow struct {
	Jobs map[string]struct {
		If          string            `yaml:"if"`
		Needs       yaml.Node         `yaml:"needs"`
		Permissions map[string]string `yaml:"permissions"`
		Steps       []step            `yaml:"steps"`
	} `yaml:"jobs"`
}

type step struct {
	ID  string            `yaml:"id"`
	If  string            `yaml:"if"`
	Run string            `yaml:"run"`
	Env map[string]string `yaml:"env"`
}

func readWorkflow(t *testing.T, name string) workflow {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(root, ".github", "workflows", name))
	if err != nil {
		t.Fatal(err)
	}
	var w workflow
	if err := yaml.Unmarshal(b, &w); err != nil {
		t.Fatalf("%s: %v", name, err)
	}
	return w
}

// stepRunning is the first step of job in w whose command has run in it, and whether there is one.
func (w workflow) stepRunning(job, run string) (step, bool) {
	i := slices.IndexFunc(w.Jobs[job].Steps, func(s step) bool { return strings.Contains(s.Run, run) })
	if i < 0 {
		return step{}, false
	}
	return w.Jobs[job].Steps[i], true
}

// A functional check that fails in release.yml's pause job opens an issue (#595): each check has
// an id, so that it is in the steps context, and runs whatever the checks before it did, so that
// none hides another (#1064); a step run on failure hands that context to releases failed, with
// the permission to open the issue.
func TestAFailedReleaseCheckOpensAnIssue(t *testing.T) {
	w := readWorkflow(t, "release.yml")
	pause := w.Jobs["pause"]
	checks := 0
	var failed []string
	for _, s := range pause.Steps {
		if strings.Contains(s.Run, "spin-machine-dev lab check ") {
			checks++
			if s.ID == "" {
				t.Errorf("pause's check %q has no id: releases failed never sees it fail", s.Run)
			}
			// Run when every step before it passed, or the ones that failed are checks.
			want := "${{ !cancelled() && (success() || " + strings.Join(failed, " || ") + ") }}"
			if len(failed) == 0 {
				want = ""
			}
			if s.If != want {
				t.Errorf("pause's check %q runs when %q, not %q: a check failed before it skips it", s.Run, s.If, want)
			}
			failed = append(failed, "steps."+s.ID+".outcome == 'failure'")
		}
	}
	if checks == 0 {
		t.Error("pause runs no functional check")
	}
	s, ok := w.stepRunning("pause", "spin-machine-dev releases failed")
	if !ok || !strings.Contains(s.If, "failure()") || !strings.Contains(s.Env["STEPS"], "toJSON(steps)") {
		t.Errorf("pause opens no issue for a failed check: %+v, found %v", s, ok)
	}
	if pause.Permissions["issues"] != "write" {
		t.Errorf("pause cannot open an issue: issues is %q", pause.Permissions["issues"])
	}
}
