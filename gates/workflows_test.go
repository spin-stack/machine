// SPDX-License-Identifier: Apache-2.0

package gates_test

import (
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"go.yaml.in/yaml/v3"

	"github.com/spin-stack/machine/internal/release"
)

// workflow is what these gates read of a workflow: what starts it, its permissions, and its jobs,
// each with its condition, the workflow it calls, what it needs, its permissions and its steps.
type workflow struct {
	On          yaml.Node         `yaml:"on"`
	Permissions map[string]string `yaml:"permissions"`
	Jobs        map[string]struct {
		If          string            `yaml:"if"`
		Uses        string            `yaml:"uses"`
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

// needs is the jobs job waits for, whether written as one name or a list.
func (w workflow) needs(job string) []string {
	n := w.Jobs[job].Needs
	if n.Kind == yaml.ScalarNode {
		return []string{n.Value}
	}
	var names []string
	_ = n.Decode(&names)
	return names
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

// The lab's traceable kernel is built in parts.yml on every change that reaches the kernel, not
// first at a release (#558).
func TestTheTraceableKernelIsBuiltWithEveryKernelChange(t *testing.T) {
	w := readWorkflow(t, "parts.yml")
	for job, j := range w.Jobs {
		if s, ok := w.stepRunning(job, "spin-machine-dev release traceable-kernel"); ok {
			if j.If != w.Jobs["kernel"].If || s.If != "" {
				t.Errorf("parts.yml's %s builds the traceable kernel when %q, step %q; the kernel is built when %q", job, j.If, s.If, w.Jobs["kernel"].If)
			}
			return
		}
	}
	t.Error("parts.yml builds no traceable kernel")
}

// compat's shirudo job runs on a change that reaches QEMU, and boots that change's QEMU, built,
// not main's published one (#783).
func TestCompatsShirudoBootsTheChangesQEMU(t *testing.T) {
	w := readWorkflow(t, "compat.yml")
	changed := w.Jobs["changed"].Steps
	i := slices.IndexFunc(changed, func(s step) bool { return s.ID == "shirudo" })
	if i < 0 || !strings.Contains(changed[i].Run, "--part qemu") {
		t.Error("compat's shirudo job does not run on a change that reaches QEMU")
	}
	s, ok := w.stepRunning("shirudo", "spin-machine-dev build qemu")
	if !ok || s.If != "needs.changed.outputs.qemu == 'true'" {
		t.Errorf("compat's shirudo job does not build a change's QEMU when the change reaches it: %+v, found %v", s, ok)
	}
}

// Nothing of a release runs before the pinned shirudo is known to have passed the fork's long tests.
func TestAReleaseWaitsForShirudosLongTests(t *testing.T) {
	w := readWorkflow(t, "release.yml")
	if _, ok := w.stepRunning("shirudo-tested", "spin-machine-dev release shirudo-tested"); !ok {
		t.Error("release.yml does not ask whether the pinned shirudo passed its long tests")
	}
	if !slices.Contains(w.needs("compat"), "shirudo-tested") || !slices.Contains(w.needs("release"), "compat") {
		t.Errorf("a release does not wait for the answer: compat needs %v, release needs %v", w.needs("compat"), w.needs("release"))
	}
}

// compat's resume job, which boots the change's machine, runs boot:fastload with it (#814).
func TestCompatRunsFastload(t *testing.T) {
	w := readWorkflow(t, "compat.yml")
	// The command whole: boot:fastload-reads is another test.
	i := slices.IndexFunc(w.Jobs["resume"].Steps, func(s step) bool { return strings.TrimSpace(s.Run) == "task boot:fastload" })
	if i < 0 || w.Jobs["resume"].Steps[i].If != "" {
		t.Errorf("compat's resume does not run boot:fastload every time (step %d)", i)
	}
}

// A change to the base image boots shirudo on the image it built (#820): parts.yml's image-shirudo
// waits for the image and runs boot:shirudo-here whenever the image was built.
func TestAnImageChangeBootsShirudo(t *testing.T) {
	w := readWorkflow(t, "parts.yml")
	if !slices.Contains(w.needs("image-shirudo"), "image") || !strings.Contains(w.Jobs["image-shirudo"].If, "needs.image.result == 'success'") {
		t.Errorf("image-shirudo does not follow the image: needs %v, if %q", w.needs("image-shirudo"), w.Jobs["image-shirudo"].If)
	}
	if _, ok := w.stepRunning("image-shirudo", "task boot:shirudo-here"); !ok {
		t.Error("image-shirudo does not boot shirudo")
	}
}

// Each builder's apk database has its Alpine licence texts found in parts.yml, after the build
// that made it, so a builder whose sources yield none fails in its own pull request (#835).
func TestEachBuildersLicencesAreFoundInParts(t *testing.T) {
	w := readWorkflow(t, "parts.yml")
	for _, db := range release.AlpineDatabases() {
		found := false
		for job := range w.Jobs {
			if _, ok := w.stepRunning(job, "spin-machine-dev release alpine-licenses "+db); ok {
				found = true
			}
		}
		if !found {
			t.Errorf("parts.yml finds no licence text for %s", db)
		}
	}
}

// A run a pull request starts can write no package: release.yml builds from the cache parts.yml
// writes, and what a pull request builds is what nobody has read. A job's permissions take no
// expression, so the job that may write is another one, and main's alone.
func TestAPullRequestsTokenWritesNoPackage(t *testing.T) {
	files, err := filepath.Glob(filepath.Join(root, ".github", "workflows", "*.yml"))
	if err != nil || len(files) == 0 {
		t.Fatalf("no workflows: %v", err)
	}
	const onMain = "github.ref == 'refs/heads/main'"
	for _, f := range files {
		w := readWorkflow(t, filepath.Base(f))
		if !slices.ContainsFunc(append(w.On.Content, &w.On), func(n *yaml.Node) bool { return strings.HasPrefix(n.Value, "pull_request") }) {
			continue
		}
		if w.Permissions == nil {
			t.Errorf("%s names no permissions, so its token's are whatever the repository's setting says", filepath.Base(f))
		}
		for name, j := range w.Jobs {
			p := j.Permissions
			if p == nil {
				p = w.Permissions
			}
			if p["packages"] == "write" && j.If != onMain {
				t.Errorf("%s's %s can write packages when %q, want only when %q", filepath.Base(f), name, j.If, onMain)
			}
		}
	}

	// And every run builds the parts once, with one token or the other: a `parts` whose builds were
	// both skipped would pass.
	w := readWorkflow(t, "parts-run.yml")
	calls := map[string]string{}
	for _, name := range w.needs("parts") {
		if j := w.Jobs[name]; j.Uses == "./.github/workflows/parts.yml" {
			calls[j.If] = j.Permissions["packages"]
		}
	}
	if want := map[string]string{onMain: "write", "github.ref != 'refs/heads/main'": "read"}; !maps.Equal(calls, want) {
		t.Errorf("parts-run.yml builds the parts with packages: %v, want %v", calls, want)
	}
}
