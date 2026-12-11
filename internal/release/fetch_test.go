// SPDX-License-Identifier: Apache-2.0

package release

import (
	"context"
	"crypto/sha512"
	"encoding/hex"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/spin-stack/machine/internal/build"
)

// checker passes a bundle that holds the hex SHA-384 it is checked over, as sigcheck passes one
// signed over those bytes, unless it refuses everything; it records each bundle it was given.
type checker struct {
	refuse  bool
	checked []string
}

func (c *checker) Check(bundle []byte, sum [sha512.Size384]byte) error {
	c.checked = append(c.checked, string(bundle))
	if c.refuse || string(bundle) != hex.EncodeToString(sum[:]) {
		return errors.New("not what the workflow signed")
	}
	return nil
}

// signature is the bundle checker passes for the file at path.
func signature(t *testing.T, path string) string {
	t.Helper()
	sum, err := FileSHA384(path)
	if err != nil {
		t.Fatal(err)
	}
	return hex.EncodeToString(sum[:])
}

// published is a release v1 as GitHub would serve it, from a directory: its tarball, holding
// files, the tarball's sha256 (sum, or the tarball's own when sum is "") and a bundle beside it.
func published(t *testing.T, files map[string]string, sum string) string {
	t.Helper()
	pub := t.TempDir()
	publish(t, pub, Name("v1")+".tar.gz", files, sum)
	return pub
}

// publish puts the tarball name in pub, holding files under the release's top directory, with its
// sha256 (sum, or the tarball's own when sum is "") and a bundle beside it.
func publish(t *testing.T, pub, name string, files map[string]string, sum string) {
	t.Helper()
	tree := t.TempDir()
	for name, body := range files {
		put(t, filepath.Join(tree, Name("v1"), name), body, 0o644)
	}
	tarball := filepath.Join(pub, name)
	if out, err := exec.Command("tar", "-czf", tarball, "-C", tree, Name("v1")).CombinedOutput(); err != nil {
		t.Fatalf("%v: %s", err, out)
	}
	if sum == "" {
		sum, _ = build.FileSHA256(tarball)
	}
	put(t, tarball+".sha256", sum+"  "+filepath.Base(tarball)+"\n", 0o644)
	put(t, tarball+".sigstore.json", signature(t, tarball), 0o644)
}

// A release's operator half is its second tarball, checked as the first is and unpacked over it,
// beside the first's files; one that is not the release's is not unpacked, and one that holds no
// operator half says so.
func TestAReleasesOperatorHalfIsItsSecondTarballUnpackedOverTheFirst(t *testing.T) {
	share := "usr/share/spin-stack/"
	pub := published(t, map[string]string{share + "machine.env": "version=v1\n"}, "")
	publish(t, pub, OperatorTarball("v1"), map[string]string{share + "shirudo-operator/install": "#!/bin/sh\n"}, "")
	calls := github(t, pub, "")
	dir := t.TempDir()
	c := &checker{}
	if _, err := Fetch(context.Background(), c, "v1", dir); err != nil {
		t.Fatal(err)
	}
	operator, err := FetchOperator(context.Background(), c, "v1", dir)
	if err != nil {
		t.Fatal(err)
	}
	if operator != filepath.Join(dir, Name("v1"), share, "shirudo-operator") || read(t, filepath.Join(operator, "install")) != "#!/bin/sh\n" ||
		read(t, filepath.Join(dir, Name("v1"), share, "machine.env")) != "version=v1\n" {
		t.Errorf("FetchOperator = %s", operator)
	}
	name := OperatorTarball("v1")
	if got := read(t, calls); !strings.Contains(got, "gh release download v1 -R spin-stack/machine -D "+dir+" -p "+name+" -p "+name+".sha256 -p "+name+".sigstore.json\n") {
		t.Errorf("asked\n%s", got)
	}
	if len(c.checked) != 2 || c.checked[1] != signature(t, filepath.Join(dir, name)) {
		t.Errorf("the operator half's signature was not checked: %q", c.checked)
	}

	for _, tc := range []struct {
		name, sum, says string
		files           map[string]string
	}{
		{"a sha256 that differs", "0000", "its published sha256 says \"0000\"", map[string]string{share + "shirudo-operator/install": ""}},
		{"no operator half in it", "", "release v1's " + name + " has no shirudo-operator/install", map[string]string{share + "README": ""}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pub := t.TempDir()
			publish(t, pub, name, tc.files, tc.sum)
			github(t, pub, "")
			dir := t.TempDir()
			if _, err := FetchOperator(context.Background(), &checker{}, "v1", dir); err == nil || !strings.Contains(err.Error(), tc.says) {
				t.Fatalf("FetchOperator: %v, want an error saying %q", err, tc.says)
			}
			if _, err := os.Stat(filepath.Join(dir, Name("v1"), share, "shirudo-operator")); err == nil {
				t.Error("unpacked what did not pass")
			}
		})
	}
}

// github puts on the PATH a gh that serves release v1 from pub - each asset asked for that is
// there, and nothing else - and returns where it records what it was asked.
func github(t *testing.T, pub, gh string) string {
	t.Helper()
	bin := t.TempDir()
	calls := filepath.Join(bin, "calls")
	if gh == "" {
		gh = `d=""; while [ $# -gt 0 ]; do case "$1" in -D) d=$2;; -p) [ -f "` + pub + `/$2" ] && cp "` + pub + `/$2" "$d/";; esac; shift; done`
	}
	put(t, filepath.Join(bin, "gh"), "#!/bin/sh\necho \"gh $*\" >> "+calls+"\n"+gh+"\n", 0o755)
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	return calls
}

func read(t *testing.T, path string) string {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func TestAFetchedReleaseIsItsTarballOnceItsSumAndSignatureAreTheReleases(t *testing.T) {
	pub := published(t, map[string]string{"usr/share/spin-stack/machine.env": "version=v1\n"}, "")
	calls := github(t, pub, "")
	dir := t.TempDir()
	c := &checker{}
	share, err := Fetch(context.Background(), c, "v1", dir)
	if err != nil {
		t.Fatal(err)
	}
	if share != filepath.Join(dir, Name("v1"), "usr", "share", "spin-stack") || read(t, filepath.Join(share, "machine.env")) != "version=v1\n" {
		t.Errorf("Fetch = %s", share)
	}
	want := "gh release download v1 -R spin-stack/machine -D " + dir +
		" -p " + Name("v1") + ".tar.gz -p " + Name("v1") + ".tar.gz.sha256 -p " + Name("v1") + ".tar.gz.sigstore.json\n"
	if got := read(t, calls); got != want {
		t.Errorf("asked\n%s\nwant\n%s", got, want)
	}
	if len(c.checked) != 1 {
		t.Errorf("signatures checked: %q", c.checked)
	}
}

// What a release's files are held to is release.yml on main, at exactly that ref and workflow.
func TestAReleaseIsSignedByReleaseYMLOnMain(t *testing.T) {
	if Workflow != "https://github.com/spin-stack/machine/.github/workflows/release.yml" || Ref != "refs/heads/main" {
		t.Errorf("signed by %s@%s", Workflow, Ref)
	}
	// A bundle that is not one is refused by the policy itself, not by a root that failed to load.
	if err := Policy().Check([]byte("{}"), [sha512.Size384]byte{}); err == nil || !strings.Contains(err.Error(), "not a bundle") {
		t.Errorf("Policy: %v", err)
	}
}

// Nothing is unpacked that did not pass, and each refusal says what failed on which release.
func TestAFetchRefusesWhatIsNotTheRelease(t *testing.T) {
	share := map[string]string{"usr/share/spin-stack/machine.env": "version=v1\n"}
	for _, tc := range []struct {
		name, gh, says string
		refuse         bool
		pub            func(t *testing.T) string
	}{
		{"gh fails", "echo no such release >&2; exit 1", "downloading " + Name("v1") + ".tar.gz, " + Name("v1") + ".tar.gz.sha256, " + Name("v1") + ".tar.gz.sigstore.json of release v1: exit status 1: no such release", false, func(t *testing.T) string { return published(t, share, "") }},
		{"no sha256 published", "", "reading release v1's published sha256", false, func(t *testing.T) string {
			p := published(t, share, "")
			_ = os.Remove(filepath.Join(p, Name("v1")+".tar.gz.sha256"))
			return p
		}},
		{"a sha256 that differs", "", "its published sha256 says \"0000\"", false, func(t *testing.T) string { return published(t, share, "0000") }},
		{"an empty sha256", "", "its published sha256 says \"\"", false, func(t *testing.T) string {
			p := published(t, share, "")
			put(t, filepath.Join(p, Name("v1")+".tar.gz.sha256"), "", 0o644)
			return p
		}},
		{"a signature not the release's", "", "signature is not " + Workflow + "@" + Ref + "'s: not what the workflow signed", true, func(t *testing.T) string { return published(t, share, "") }},
		{"no signature published", "", "reading " + Name("v1") + ".tar.gz's signature", false, func(t *testing.T) string {
			p := published(t, share, "")
			_ = os.Remove(filepath.Join(p, Name("v1")+".tar.gz.sigstore.json"))
			return p
		}},
		{"no usr/share/spin-stack", "", "release v1's tarball has no usr/share/spin-stack", false, func(t *testing.T) string { return published(t, map[string]string{"README": "x"}, "") }},
		{"not a tarball", "", "unpacking", false, func(t *testing.T) string {
			p := t.TempDir()
			tarball := filepath.Join(p, Name("v1")+".tar.gz")
			put(t, tarball, "not gzip", 0o644)
			sum, _ := build.FileSHA256(tarball)
			put(t, tarball+".sha256", sum+"\n", 0o644)
			put(t, tarball+".sigstore.json", signature(t, tarball), 0o644)
			return p
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			github(t, tc.pub(t), tc.gh)
			dir := t.TempDir()
			if _, err := Fetch(context.Background(), &checker{refuse: tc.refuse}, "v1", dir); err == nil || !strings.Contains(err.Error(), tc.says) {
				t.Fatalf("Fetch: %v, want an error saying %q", err, tc.says)
			}
			if _, err := os.Stat(filepath.Join(dir, Name("v1"))); err == nil && tc.name != "no usr/share/spin-stack" {
				t.Error("unpacked what did not pass")
			}
		})
	}
}

func TestASignedFileIsTheOneAskedForOnceItsSignatureIsTheReleases(t *testing.T) {
	pub := t.TempDir()
	put(t, filepath.Join(pub, "r.cdx.json"), "{}", 0o644)
	put(t, filepath.Join(pub, "r.cdx.json.sigstore.json"), signature(t, filepath.Join(pub, "r.cdx.json")), 0o644)
	calls := github(t, pub, "")
	dir := t.TempDir()
	c := &checker{}
	path, err := Signed(context.Background(), c, "v1", dir, "r.cdx.json")
	if err != nil || path != filepath.Join(dir, "r.cdx.json") {
		t.Fatalf("Signed = %s, %v", path, err)
	}
	if got := read(t, calls); got != "gh release download v1 -R spin-stack/machine -D "+dir+" -p r.cdx.json -p r.cdx.json.sigstore.json\n" || len(c.checked) != 1 {
		t.Errorf("asked %s, checked %q", got, c.checked)
	}
	github(t, pub, "exit 1")
	if _, err := Signed(context.Background(), &checker{}, "v1", dir, "r.cdx.json"); err == nil || !strings.Contains(err.Error(), "downloading r.cdx.json, r.cdx.json.sigstore.json of release v1") {
		t.Errorf("Signed with gh failing: %v", err)
	}
	only := t.TempDir()
	put(t, filepath.Join(only, "r.cdx.json.sigstore.json"), signature(t, filepath.Join(pub, "r.cdx.json")), 0o644)
	github(t, only, "")
	if _, err := Signed(context.Background(), &checker{}, "v1", t.TempDir(), "r.cdx.json"); err == nil || !strings.Contains(err.Error(), "hashing ") {
		t.Errorf("Signed with only the signature published: %v", err)
	}
	github(t, pub, "")
	if _, err := Signed(context.Background(), &checker{refuse: true}, "v1", dir, "r.cdx.json"); err == nil || !strings.Contains(err.Error(), "r.cdx.json's signature is not") {
		t.Errorf("Signed with a signature not the release's: %v", err)
	}
}

// A release's files are the names GitHub lists for it, and a listing that fails says which release.
func TestAReleasesAssetsAreTheNamesItPublished(t *testing.T) {
	calls := github(t, "", "echo a.vmlinux; echo a.vmlinux.sigstore.json")
	got, err := Assets(context.Background(), "v1")
	if err != nil || !slices.Equal(got, []string{"a.vmlinux", "a.vmlinux.sigstore.json"}) {
		t.Errorf("Assets = %q, %v", got, err)
	}
	if asked := read(t, calls); asked != "gh release view v1 -R spin-stack/machine --json assets -q .assets[].name\n" {
		t.Errorf("asked %s", asked)
	}
	github(t, "", "echo no such release >&2; exit 1")
	if _, err := Assets(context.Background(), "v9"); err == nil || !strings.Contains(err.Error(), "listing release v9's files") || !strings.Contains(err.Error(), "no such release") {
		t.Errorf("Assets with gh failing: %v", err)
	}
}

// A release's kernel is its signed tarball's: the version its manifest names and the sources list
// it carries, in a dir emptied first. A release from before either is refused by what it lacks.
func TestAReleasesKernelIsItsSignedTarballs(t *testing.T) {
	dir := t.TempDir()
	put(t, filepath.Join(dir, "stale"), "x", 0o644)
	github(t, published(t, map[string]string{
		"usr/share/spin-stack/machine.env":    "kernel_version=7.3.3\n",
		"usr/share/spin-stack/kernel/sources": "a.c\n",
	}, ""), "")
	version, sources, err := Kernel(context.Background(), &checker{}, "v1", dir)
	if err != nil || version != "7.3.3" || read(t, sources) != "a.c\n" {
		t.Fatalf("Kernel = %q, %q, %v", version, sources, err)
	}
	if _, err := os.Stat(filepath.Join(dir, "stale")); err == nil {
		t.Error("dir was not emptied first")
	}
	github(t, published(t, map[string]string{"usr/share/spin-stack/machine.env": "kernel_version=7.3.3\n"}, ""), "")
	if _, _, err := Kernel(context.Background(), &checker{}, "v1", dir); err == nil || !strings.Contains(err.Error(), "v1 carries no kernel/sources") {
		t.Errorf("a release with no sources list: %v", err)
	}
	github(t, published(t, map[string]string{"usr/share/spin-stack/kernel/sources": "a.c\n"}, ""), "")
	if _, _, err := Kernel(context.Background(), &checker{}, "v1", dir); err == nil || !strings.Contains(err.Error(), "reading v1's manifest") {
		t.Errorf("a release with no manifest: %v", err)
	}
	github(t, published(t, map[string]string{"usr/share/spin-stack/machine.env": "kernel_version=7.3.3\n"}, ""), "")
	if _, _, err := Kernel(context.Background(), &checker{refuse: true}, "v1", dir); err == nil {
		t.Error("a tarball not signed by the release: fetched")
	}
	if _, _, err := Kernel(context.Background(), &checker{}, "v1", "/proc/version/x"); err == nil {
		t.Error("a dir that cannot be made: fetched")
	}
}

// A release's QEMU is its signed tarball's, as its kernel is: the version its manifest names and the
// sources list it carries, in a dir emptied first.
func TestAReleasesQEMUIsItsSignedTarballs(t *testing.T) {
	dir := t.TempDir()
	put(t, filepath.Join(dir, "stale"), "x", 0o644)
	github(t, published(t, map[string]string{
		"usr/share/spin-stack/machine.env":  "qemu_version=11.2.0\nkernel_version=7.3.3\n",
		"usr/share/spin-stack/qemu/sources": "hw/block/virtio-blk.c\n",
	}, ""), "")
	version, sources, err := QEMU(context.Background(), &checker{}, "v1", dir)
	if err != nil || version != "11.2.0" || read(t, sources) != "hw/block/virtio-blk.c\n" {
		t.Fatalf("QEMU = %q, %q, %v", version, sources, err)
	}
	if _, err := os.Stat(filepath.Join(dir, "stale")); err == nil {
		t.Error("dir was not emptied first")
	}
	github(t, published(t, map[string]string{"usr/share/spin-stack/machine.env": "qemu_version=11.2.0\n"}, ""), "")
	if _, _, err := QEMU(context.Background(), &checker{}, "v1", dir); err == nil || !strings.Contains(err.Error(), "v1 carries no qemu/sources") {
		t.Errorf("a release with no sources list: %v", err)
	}
	github(t, published(t, map[string]string{"usr/share/spin-stack/qemu/sources": "a.c\n"}, ""), "")
	if _, _, err := QEMU(context.Background(), &checker{}, "v1", dir); err == nil || !strings.Contains(err.Error(), "reading v1's manifest") {
		t.Errorf("a release with no manifest: %v", err)
	}
	github(t, published(t, map[string]string{"usr/share/spin-stack/machine.env": "kernel_version=7.3.3\n", "usr/share/spin-stack/qemu/sources": "a.c\n"}, ""), "")
	if _, _, err := QEMU(context.Background(), &checker{}, "v1", dir); err == nil || !strings.Contains(err.Error(), "names no qemu_version") {
		t.Errorf("a manifest naming no QEMU: %v", err)
	}
	github(t, published(t, map[string]string{"usr/share/spin-stack/machine.env": "qemu_version=11.2.0\n"}, ""), "")
	if _, _, err := QEMU(context.Background(), &checker{refuse: true}, "v1", dir); err == nil {
		t.Error("a tarball not signed by the release: fetched")
	}
	if _, _, err := QEMU(context.Background(), &checker{}, "v1", "/proc/version/x"); err == nil {
		t.Error("a dir that cannot be made: fetched")
	}
}
