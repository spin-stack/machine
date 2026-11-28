// SPDX-License-Identifier: Apache-2.0

package scan

import (
	"fmt"
	"io"
	"maps"
	"regexp"
	"slices"
	"strings"
)

// QEMULogFormat is the git log format QEMUCVEs reads, with --name-only after it: a NUL, the
// commit, the message between two \x01, then the files it changed. The message is fenced because a
// message can carry a line that looks like a path, and --name-only puts the files after it.
const QEMULogFormat = "%x00%H%x01%B%x01"

// QEMUCVEs is what the CVEs QEMU's own commits name mean for the QEMU at version, whose build
// linked the files the list at sources names: for each CVE, whether its fix changed only code this
// QEMU does not contain, whether version has the fix, or whether it applies and where its fix is.
//
// QEMU has no CNA, so there is no record that names a CVE's files the way the kernel's does, and
// NVD stopped tying QEMU's CVEs to the product in 2025 (none from 2025 or 2026 under the qemu CPE,
// 2026-11-28). What names them is the fix: QEMU's convention is a commit whose message names the
// CVE. log is git log --no-merges with QEMULogFormat and --name-only over upstream's branch since
// since, and inVersion the commits of those that version's tag contains, one a line. A CVE no
// commit names is not counted, which the summary says.
//
// "Not built" comes first because it is what this QEMU is, whatever its version: a fix in code it
// does not contain is a report nobody here needs to read, before or after a bump.
func QEMUCVEs(log, inVersion, version, since, sources string) (string, error) {
	built, err := readSources(sources, "QEMU")
	if err != nil {
		return "", err
	}
	fixes, err := parseQEMULog(log)
	if err != nil {
		return "", err
	}
	have := map[string]bool{}
	for c := range strings.FieldsSeq(inVersion) {
		have[c] = true
	}
	var b strings.Builder
	writeQEMUSummary(&b, version, since, classifyQEMU(fixes, have, built))
	return b.String(), nil
}

// qemuFix is one upstream commit and the CVEs its message names.
type qemuFix struct {
	commit, subject string
	cves, files     []string
}

var cveID = regexp.MustCompile(`(?i)\bCVE-\d{4}-\d{4,}\b`)

// parseQEMULog reads git log's output in QEMULogFormat. A log with no commit naming a CVE is an
// error rather than a QEMU with nothing against it: it is a log that did not read the branch.
func parseQEMULog(log string) ([]qemuFix, error) {
	var out []qemuFix
	for rec := range strings.SplitSeq(log, "\x00") {
		if strings.TrimSpace(rec) == "" {
			continue
		}
		parts := strings.Split(rec, "\x01")
		if len(parts) != 3 {
			return nil, fmt.Errorf("a commit in QEMU's log is not in its format: %.60q", rec)
		}
		f := qemuFix{commit: strings.TrimSpace(parts[0]), files: strings.Fields(parts[2])}
		f.subject, _, _ = strings.Cut(strings.TrimSpace(parts[1]), "\n")
		for _, id := range cveID.FindAllString(parts[1], -1) { // mutate-exempt: every negative n is every match
			f.cves = append(f.cves, strings.ToUpper(id))
		}
		slices.Sort(f.cves)
		f.cves = slices.Compact(f.cves)
		if len(f.cves) > 0 {
			out = append(out, f)
		}
	}
	if len(out) == 0 {
		return nil, fmt.Errorf("no commit in QEMU's log names a CVE")
	}
	return out, nil
}

type qemuVerdict int

const (
	// qemuNotBuilt: every source its fix changed is one this QEMU did not link. From 1, so that a
	// CVE classifyQEMU forgot to judge is none of them.
	qemuNotBuilt qemuVerdict = iota + 1
	// qemuFixed: its fix changed a file this QEMU linked, and version has every commit of it.
	qemuFixed
	// qemuApplies: its fix changed a file this QEMU linked, and version lacks a commit of it.
	qemuApplies
	// qemuNoSource: its fix changed no C source or header outside tests/: a build file, a
	// document, a script.
	qemuNoSource
)

type qemuCVE struct {
	id      string
	verdict qemuVerdict
	// fixes are the commits that name it, the ones version lacks when it applies.
	fixes   []qemuFix
	missing []string
}

// isSource is a file of QEMU's own C: a fix that changed only tests/ fixed nothing in a binary.
func isSource(p string) bool {
	return !strings.HasPrefix(p, "tests/") &&
		(strings.HasSuffix(p, ".c") || strings.HasSuffix(p, ".h") || strings.HasSuffix(p, ".inc"))
}

func classifyQEMU(fixes []qemuFix, have, built map[string]bool) []qemuCVE {
	byID := map[string]*qemuCVE{}
	for _, f := range fixes {
		for _, id := range f.cves {
			c := byID[id]
			if c == nil {
				c = &qemuCVE{id: id}
				byID[id] = c
			}
			c.fixes = append(c.fixes, f)
		}
	}
	var out []qemuCVE
	for _, id := range slices.Sorted(maps.Keys(byID)) {
		c := byID[id]
		var linked, source bool
		for _, f := range c.fixes {
			for _, p := range f.files {
				linked = linked || built[p]
				source = source || isSource(p)
			}
			if !have[f.commit] {
				c.missing = append(c.missing, f.commit)
			}
		}
		switch {
		case linked && len(c.missing) > 0:
			c.verdict = qemuApplies
		case linked:
			c.verdict = qemuFixed
		case source:
			c.verdict = qemuNotBuilt
		default:
			c.verdict = qemuNoSource
		}
		out = append(out, *c)
	}
	return out
}

func writeQEMUSummary(w io.Writer, version, since string, cves []qemuCVE) {
	by := map[qemuVerdict][]qemuCVE{}
	for _, c := range cves {
		by[c.verdict] = append(by[c.verdict], c)
	}
	n := len(cves)
	pct := func(v qemuVerdict) string {
		return fmt.Sprintf("| %d | %.1f%% |", len(by[v]), 100*float64(len(by[v]))/float64(n))
	}
	fmt.Fprintf(w, "## QEMU %s against the %d CVEs QEMU's commits have named since %s\n\n", version, n, since)
	fmt.Fprintln(w, "A CVE is counted when an upstream commit's message names it; one no commit names is not here.")
	fmt.Fprintln(w)
	fmt.Fprintln(w, "| | CVEs | |")
	fmt.Fprintln(w, "|---|---:|---:|")
	fmt.Fprintf(w, "| Fixed only in code this QEMU does not link %s\n", pct(qemuNotBuilt))
	fmt.Fprintf(w, "| In code it links, fixed in %s %s\n", version, pct(qemuFixed))
	fmt.Fprintf(w, "| Apply: in code it links, fixed upstream after %s %s\n", version, pct(qemuApplies))
	fmt.Fprintf(w, "| The fix changed no C source %s\n", pct(qemuNoSource))
	listQEMU(w, "Apply: fixed upstream after "+version, by[qemuApplies], true)
	listQEMU(w, "Fixed only in code this QEMU does not link", by[qemuNotBuilt], false)
}

func listQEMU(w io.Writer, heading string, cves []qemuCVE, missing bool) {
	if len(cves) == 0 {
		return
	}
	fmt.Fprintf(w, "\n<details><summary>%s (%d)</summary>\n\n", heading, len(cves))
	for _, c := range cves {
		var files []string
		for _, f := range c.fixes {
			files = append(files, f.files...)
		}
		slices.Sort(files)
		line := fmt.Sprintf("- [%s](https://www.cve.org/CVERecord?id=%s) %s (%s)", c.id, c.id, c.fixes[0].subject, strings.Join(slices.Compact(files), ", "))
		if missing {
			for _, m := range c.missing {
				line += fmt.Sprintf(" [%.12s](https://gitlab.com/qemu-project/qemu/-/commit/%s)", m, m)
			}
		}
		fmt.Fprintln(w, line)
	}
	fmt.Fprintln(w, "\n</details>")
}
