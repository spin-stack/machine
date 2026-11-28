// SPDX-License-Identifier: Apache-2.0

package scan

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// commit is one commit as git log prints it with QEMULogFormat and --name-only.
func commit(hash, message string, files ...string) string {
	return "\x00" + hash + "\x01" + message + "\n\x01\n\n" + strings.Join(files, "\n") + "\n"
}

func sourcesFile(t *testing.T, lines ...string) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "sources")
	if err := os.WriteFile(p, []byte(strings.Join(lines, "\n")+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	return p
}

func TestEachQEMUCVEIsJudgedByWhatTheBuildLinkedAndTheVersion(t *testing.T) {
	built := map[string]bool{"hw/block/virtio-blk.c": true, "include/hw/virtio/virtio.h": true}
	for _, tc := range []struct {
		name  string
		files []string
		have  map[string]bool
		want  qemuVerdict
	}{
		{"a file it linked, the version has the fix", []string{"hw/block/virtio-blk.c"}, map[string]bool{"a": true}, qemuFixed},
		{"a file it linked, the version lacks the fix", []string{"hw/block/virtio-blk.c"}, nil, qemuApplies},
		{"a header it linked", []string{"include/hw/virtio/virtio.h", "hw/usb/hcd-xhci.c"}, nil, qemuApplies},
		{"only code it did not link", []string{"hw/usb/hcd-xhci.c", "hw/usb/hcd-xhci.h"}, nil, qemuNotBuilt},
		{"an included fragment it did not link", []string{"target/i386/tcg/emit.c.inc"}, nil, qemuNotBuilt},
		{"a test and a document", []string{"tests/qtest/xhci-test.c", "docs/system/devices/usb.rst"}, nil, qemuNoSource},
		{"no file at all", nil, nil, qemuNoSource},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := classifyQEMU([]qemuFix{{commit: "a", cves: []string{"CVE-2026-1"}, files: tc.files}}, tc.have, built)
			if len(got) != 1 || got[0].verdict != tc.want {
				t.Errorf("got %+v, want verdict %d", got, tc.want)
			}
		})
	}
}

func TestAQEMUCVEWithTwoFixesIsFixedOnlyWhenTheVersionHasBoth(t *testing.T) {
	built := map[string]bool{"hw/net/virtio-net.c": true}
	fixes := []qemuFix{
		{commit: "a", cves: []string{"CVE-2026-1"}, files: []string{"hw/usb/hcd-xhci.c"}},
		{commit: "b", cves: []string{"CVE-2026-1", "CVE-2026-2"}, files: []string{"hw/net/virtio-net.c"}},
	}
	got := classifyQEMU(fixes, map[string]bool{"b": true}, built)
	if len(got) != 2 || got[0].id != "CVE-2026-1" || got[1].id != "CVE-2026-2" {
		t.Fatalf("got %+v", got)
	}
	// One of its fixes is in linked code, so the CVE is, and the version lacks the other.
	if got[0].verdict != qemuApplies || strings.Join(got[0].missing, " ") != "a" || len(got[0].fixes) != 2 {
		t.Errorf("CVE-2026-1: %+v", got[0])
	}
	if got[1].verdict != qemuFixed || len(got[1].missing) != 0 {
		t.Errorf("CVE-2026-2: %+v", got[1])
	}
}

func TestQEMUsLogIsReadByItsFence(t *testing.T) {
	log := commit("a1", "virtio-net: fix an OOB read\n\nFixes: CVE-2026-63320\nFixes: cve-2026-63320\nAlso CVE-2025-1234.\nhw/fake/path.c", "hw/net/virtio-net.c") +
		commit("b2", "build: nothing to do with a CVE", "meson.build") +
		commit("c3", "vga: bounds (CVE-2026-97889)", "hw/display/vga.c", "tests/qtest/vga-test.c")
	fixes, err := parseQEMULog(log)
	if err != nil {
		t.Fatal(err)
	}
	if len(fixes) != 2 {
		t.Fatalf("a commit that names no CVE was kept: %+v", fixes)
	}
	a := fixes[0]
	if a.commit != "a1" || a.subject != "virtio-net: fix an OOB read" || strings.Join(a.cves, " ") != "CVE-2025-1234 CVE-2026-63320" || strings.Join(a.files, " ") != "hw/net/virtio-net.c" {
		t.Errorf("first commit: %+v", a)
	}
	if strings.Join(fixes[1].files, " ") != "hw/display/vga.c tests/qtest/vga-test.c" {
		t.Errorf("second commit's files: %q", fixes[1].files)
	}
	if _, err := parseQEMULog(commit("b2", "no CVE", "meson.build")); err == nil {
		t.Error("a log naming no CVE was read as a QEMU with nothing against it")
	}
	if _, err := parseQEMULog("\x00a1 virtio-net CVE-2026-1\n"); err == nil || !strings.Contains(err.Error(), "not in its format") {
		t.Errorf("a log not in its format: %v", err)
	}
}

func TestTheQEMUSummaryCountsEachVerdictAndListsWhatApplies(t *testing.T) {
	log := commit("1111111111111111", "virtio-blk: fix (CVE-2026-1001)", "hw/block/virtio-blk.c") +
		commit("2222222222222222", "xhci: fix (CVE-2026-1002)", "hw/usb/hcd-xhci.c") +
		commit("3333333333333333", "vnc: fix (CVE-2026-1003)", "ui/vnc.c") +
		commit("4444444444444444", "virtio-net: fix (CVE-2026-1004)", "hw/net/virtio-net.c") +
		commit("5555555555555555", "qga: msi (CVE-2026-1005)", "qga/installer/qemu-ga.wxs")
	src := sourcesFile(t, "hw/block/virtio-blk.c", "hw/net/./virtio-net.c")
	out, err := QEMUCVEs(log, "4444444444444444\n", "11.2.0", "2023-01-01", src)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		"## QEMU 11.2.0 against the 5 CVEs QEMU's commits have named since 2023-01-01",
		"| Fixed only in code this QEMU does not link | 2 | 40.0% |",
		"| In code it links, fixed in 11.2.0 | 1 | 20.0% |",
		"| Apply: in code it links, fixed upstream after 11.2.0 | 1 | 20.0% |",
		"| The fix changed no C source | 1 | 20.0% |",
		"<summary>Apply: fixed upstream after 11.2.0 (1)</summary>",
		"- [CVE-2026-1001](https://www.cve.org/CVERecord?id=CVE-2026-1001) virtio-blk: fix (CVE-2026-1001) (hw/block/virtio-blk.c) [111111111111](https://gitlab.com/qemu-project/qemu/-/commit/1111111111111111)\n",
		"<summary>Fixed only in code this QEMU does not link (2)</summary>",
		"- [CVE-2026-1002](https://www.cve.org/CVERecord?id=CVE-2026-1002) xhci: fix (CVE-2026-1002) (hw/usb/hcd-xhci.c)\n",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("the summary lacks %q:\n%s", want, out)
		}
	}
	if strings.Contains(out, "CVE-2026-1004)") && strings.Contains(out, "id=CVE-2026-1004") {
		t.Error("a CVE fixed in the version was listed")
	}
}

func TestQEMUCVEsRefuseWhatTheyCannotRead(t *testing.T) {
	log := commit("a", "fix (CVE-2026-1001)", "hw/block/virtio-blk.c")
	if _, err := QEMUCVEs(log, "", "11.2.0", "2023-01-01", filepath.Join(t.TempDir(), "none")); err == nil || !strings.Contains(err.Error(), "QEMU's sources") {
		t.Errorf("a missing sources list: %v", err)
	}
	if _, err := QEMUCVEs(log, "", "11.2.0", "2023-01-01", sourcesFile(t, "")); err == nil || !strings.Contains(err.Error(), "name no file") {
		t.Errorf("an empty sources list: %v", err)
	}
	if _, err := QEMUCVEs("", "", "11.2.0", "2023-01-01", sourcesFile(t, "a.c")); err == nil {
		t.Error("an empty log was read")
	}
}
