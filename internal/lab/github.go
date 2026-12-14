// SPDX-License-Identifier: Apache-2.0

package lab

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
)

// GitHub is this repository on GitHub, through the gh command: its releases, its workflow runs
// and their artifacts, and lab.yml. What asks GitHub is held by TestTheLabTalksToGitHub, the lane
// that reaches it.
//
// Everything goes through the API. `gh run view --log` reaches a host this network does not
// resolve, and the answer to that is the API, never a client told to trust whatever answers.
type GitHub struct {
	Repo string
}

// mutate-lane: TestTheLabTalksToGitHub
func (g *GitHub) gh(args ...string) ([]byte, error) {
	cmd := exec.Command("gh", args...)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		return nil, fmt.Errorf("gh %s: %w: %s", strings.Join(args, " "), err, strings.TrimSpace(stderr.String()))
	}
	return out, nil
}

// LatestRelease is the newest published release's tag, withdrawn ones left out: what anything
// takes next, and what GitHub's latest is kept as (releases withdraw).
//
// mutate-lane: TestTheLabTalksToGitHub
func (g *GitHub) LatestRelease() (string, error) {
	out, err := g.gh("release", "list", "-R", g.Repo, "--exclude-drafts", "--exclude-pre-releases",
		"--limit", "1", "--json", "tagName", "-q", ".[0].tagName")
	if err != nil {
		return "", err
	}
	tag := strings.TrimSpace(string(out))
	if tag == "" {
		return "", fmt.Errorf("%s: %w", g.Repo, ErrNoRelease)
	}
	return tag, nil
}

// ErrNoRelease is a repository with no release published and not withdrawn.
var ErrNoRelease = errors.New("no published release")

// Published is a release on GitHub: its tag, and whether it was withdrawn (releases withdraw).
// GitHub shows a withdrawn release as a prerelease, and its "latest release", which go-tools'
// github-release track, ship-it and LatestRelease read, never is one: so nothing adopts it.
type Published struct {
	Tag       string `json:"tagName"`
	Withdrawn bool   `json:"isPrerelease"`
}

// Releases are the newest n published releases, newest first, the withdrawn among them.
//
// mutate-lane: TestTheLabTalksToGitHub
func (g *GitHub) Releases(n int) ([]Published, error) {
	out, err := g.gh("release", "list", "-R", g.Repo, "--exclude-drafts", "--limit", fmt.Sprint(n), "--json", "tagName,isPrerelease")
	if err != nil {
		return nil, err
	}
	var ps []Published
	if err := json.Unmarshal(out, &ps); err != nil {
		return nil, fmt.Errorf("reading %s's releases: %w", g.Repo, err)
	}
	return ps, nil
}

// Tags are ps's tags, in ps's order.
func Tags(ps []Published) []string {
	var tags []string
	for _, p := range ps {
		tags = append(tags, p.Tag)
	}
	return tags
}

// Adopted are the tags of ps that were not withdrawn, in ps's order, and keep's, withdrawn or
// not: a release is measured against the newest release before it that was not withdrawn, and
// a withdrawn one is measured when it is asked for by name.
func Adopted(ps []Published, keep string) []string {
	var tags []string
	for _, p := range ps {
		if !p.Withdrawn || p.Tag == keep {
			tags = append(tags, p.Tag)
		}
	}
	return tags
}

// DownloadRun puts the artifacts of run id whose names match pattern in dir.
//
// mutate-lane: TestTheLabTalksToGitHub
func (g *GitHub) DownloadRun(id, pattern, dir string) error {
	_, err := g.gh("run", "download", id, "-R", g.Repo, "-p", pattern, "-D", dir)
	return err
}

// Artifact is the artifact name of run id, unzipped into dir.
//
// mutate-lane: TestTheLabTalksToGitHub
func (g *GitHub) Artifact(id, name, dir string) error {
	out, err := g.gh("api", fmt.Sprintf("repos/%s/actions/runs/%s/artifacts", g.Repo, id),
		"--jq", fmt.Sprintf(`.artifacts[] | select(.name == %q) | .id`, name))
	if err != nil {
		return err
	}
	aid := strings.TrimSpace(string(out))
	if aid == "" {
		return fmt.Errorf("run %s has no artifact %s", id, name)
	}
	z, err := g.gh("api", fmt.Sprintf("repos/%s/actions/artifacts/%s/zip", g.Repo, aid))
	if err != nil {
		return err
	}
	r, err := zip.NewReader(bytes.NewReader(z), int64(len(z)))
	if err != nil {
		return fmt.Errorf("reading run %s's %s: %w", id, name, err)
	}
	for _, f := range r.File {
		if f.FileInfo().IsDir() || strings.Contains(f.Name, "..") {
			continue
		}
		if err := unzipOne(f, filepath.Join(dir, f.Name)); err != nil {
			return err
		}
	}
	return nil
}

// mutate-lane: TestTheLabTalksToGitHub
func unzipOne(f *zip.File, to string) error {
	if err := os.MkdirAll(filepath.Dir(to), 0o755); err != nil {
		return fmt.Errorf("making %s: %w", filepath.Dir(to), err)
	}
	in, err := f.Open()
	if err != nil {
		return fmt.Errorf("opening %s in the artifact: %w", f.Name, err)
	}
	defer func() { _ = in.Close() }()
	b, err := io.ReadAll(in)
	if err != nil {
		return fmt.Errorf("reading %s in the artifact: %w", f.Name, err)
	}
	if err := os.WriteFile(to, b, 0o644); err != nil {
		return fmt.Errorf("writing %s: %w", to, err)
	}
	return nil
}

// Run is a workflow run, as much of it as the lab asks about.
type Run struct {
	ID         int64  `json:"databaseId"`
	Status     string `json:"status"`
	Conclusion string `json:"conclusion"`
	URL        string `json:"url"`
}

// Dispatch starts lab.yml on ref with inputs and returns the run it started, as GitHub's answer
// to the dispatch names it. Runs go at once, each on its own bench instance, and the fleet queues
// past its cap: a comparison is interleaved inside one run, so another run beside it is another
// host and measures nothing of it.
//
// mutate-lane: TestTheLabTalksToGitHub, which holds what it asks GitHub; the request is
// dispatchArgs' and the answer dispatched's.
func (g *GitHub) Dispatch(ref string, inputs map[string]string) (Run, error) {
	out, err := g.gh(dispatchArgs(g.Repo, ref, inputs)...)
	if err != nil {
		return Run{}, err
	}
	return dispatched(out)
}

// dispatched is the run GitHub's answer to a dispatch names.
func dispatched(answer []byte) (Run, error) {
	var d struct {
		ID  int64  `json:"workflow_run_id"`
		URL string `json:"html_url"`
	}
	if err := json.Unmarshal(answer, &d); err != nil || d.ID == 0 {
		return Run{}, fmt.Errorf("lab.yml was dispatched and GitHub named no run: %s", answer)
	}
	return Run{ID: d.ID, Status: "queued", URL: d.URL}, nil
}

// dispatchArgs is gh's request for lab.yml on ref with inputs, in a stable order, asking GitHub
// for the run it starts.
func dispatchArgs(repo, ref string, inputs map[string]string) []string {
	args := []string{"api", "-X", "POST", "repos/" + repo + "/actions/workflows/lab.yml/dispatches",
		"-f", "ref=" + ref, "-F", "return_run_details=true"}
	for _, k := range slices.Sorted(maps.Keys(inputs)) {
		args = append(args, "-f", "inputs["+k+"]="+inputs[k])
	}
	return args
}

// Wait returns run id once it has completed.
//
// mutate-lane: TestTheLabTalksToGitHub
func (g *GitHub) Wait(ctx context.Context, id int64) (Run, error) {
	return waitFor(ctx, id, 30*time.Second, func() ([]byte, error) {
		return g.gh("run", "view", strconv.FormatInt(id, 10), "-R", g.Repo, "--json", "databaseId,status,conclusion,url")
	})
}

// notYetReadable is how many times waitFor takes GitHub's 404 for a run it has just dispatched as
// not readable yet rather than gone: a minute at Wait's pace. The first read of a run dispatched
// moments before answered 404 twice on 2026-11-22 (runs 45036503632 and 45037354657), and both
// runs went on to finish.
const notYetReadable = 2

// waitFor reads run id through view every pause until it has completed. Any answer but a 404
// fails at once, and so does a 404 past notYetReadable.
func waitFor(ctx context.Context, id int64, pause time.Duration, view func() ([]byte, error)) (Run, error) {
	missing := 0
	for {
		out, err := view()
		if err != nil && (!strings.Contains(err.Error(), "HTTP 404") || missing == notYetReadable) {
			return Run{}, err
		}
		if err != nil {
			missing++
		} else {
			var r Run
			if err := json.Unmarshal(out, &r); err != nil {
				return Run{}, fmt.Errorf("reading run %d: %w", id, err)
			}
			if r.Status == "completed" {
				return r, nil
			}
		}
		if err := sleep(ctx, pause); err != nil {
			return Run{}, err
		}
	}
}

// JobLog is the log of run id's first job, lab.yml's one, through the API.
//
// mutate-lane: TestTheLabTalksToGitHub
func (g *GitHub) JobLog(id int64) ([]byte, error) {
	out, err := g.gh("api", fmt.Sprintf("repos/%s/actions/runs/%d/jobs", g.Repo, id), "--jq", ".jobs[0].id // empty")
	if err != nil {
		return nil, err
	}
	job := strings.TrimSpace(string(out))
	if job == "" {
		return nil, fmt.Errorf("run %d has no job", id)
	}
	// gh refuses to write a response holding terminal escape sequences unless told to, and a job's
	// log holds the colours of every tool that ran in it (gh 2.106, #728). They are taken out here,
	// not passed on: the log is what a run printed, and it is printed again on this terminal.
	out, err = g.gh("api", "--allow-escape-sequences", fmt.Sprintf("repos/%s/actions/jobs/%s/logs", g.Repo, job))
	if err != nil {
		return nil, err
	}
	return printable(out), nil
}

// escape is a terminal escape sequence: CSI (colours, cursor moves), OSC (titles, links) ended by
// BEL or ST, or any other ESC and the byte after it.
var escape = regexp.MustCompile("\x1b(?:\\[[0-?]*[ -/]*[@-~]|\\][^\x07\x1b]*(?:\x07|\x1b\\\\)|.)")

// printable is log without its escape sequences and other control bytes, tabs and line ends kept.
func printable(log []byte) []byte {
	log = escape.ReplaceAll(log, nil)
	return bytes.Map(func(r rune) rune {
		if r == '\n' || r == '\t' || (r >= ' ' && r != 0x7f && (r < 0x80 || r > 0x9f)) {
			return r
		}
		return -1 // mutate-exempt: bytes.Map drops a rune mapped to any negative value
	}, log)
}

// StepTail is the last n lines of the step in a job's log whose run is step, up to the step after
// it, or of the whole log when no step runs it.
func StepTail(log []byte, step string, n int) string {
	lines := strings.Split(strings.TrimRight(string(log), "\n"), "\n")
	for i, l := range lines {
		if !strings.HasSuffix(l, "##[group]Run "+step) {
			continue
		}
		lines = lines[i:]
		for j, l := range lines[1:] {
			if strings.Contains(l, "##[group]Run ") {
				lines = lines[:j+1]
				break
			}
		}
		break
	}
	return strings.Join(lines[max(0, len(lines)-n):], "\n")
}

func sleep(ctx context.Context, d time.Duration) error {
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-time.After(d):
		return nil
	}
}
