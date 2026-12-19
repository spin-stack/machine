// SPDX-License-Identifier: Apache-2.0

package release

import (
	"context"
	"encoding/base64"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/spin-stack/go-tools/versions"

	"github.com/spin-stack/machine/internal/build"
)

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
	put(t, tarball+".sigstore.json", "{}", 0o644)
}

// A release's operator half is its second tarball, checked as the first is and unpacked over it,
// beside the first's files; one that is not the release's is not unpacked, and one that holds no
// operator half says so.
func TestAReleasesOperatorHalfIsItsSecondTarballUnpackedOverTheFirst(t *testing.T) {
	share := "usr/share/spin-stack/"
	pub := published(t, map[string]string{share + "machine.env": "version=v1\n"}, "")
	publish(t, pub, OperatorTarball("v1"), map[string]string{share + "shirudo-operator/install": "#!/bin/sh\n"}, "")
	calls := github(t, pub, "", "")
	dir := t.TempDir()
	if _, err := Fetch(context.Background(), pins(t), "v1", dir); err != nil {
		t.Fatal(err)
	}
	operator, err := FetchOperator(context.Background(), pins(t), "v1", dir)
	if err != nil {
		t.Fatal(err)
	}
	if operator != filepath.Join(dir, Name("v1"), share, "shirudo-operator") || read(t, filepath.Join(operator, "install")) != "#!/bin/sh\n" ||
		read(t, filepath.Join(dir, Name("v1"), share, "machine.env")) != "version=v1\n" {
		t.Errorf("FetchOperator = %s", operator)
	}
	name := OperatorTarball("v1")
	if got := read(t, calls); !strings.Contains(got, "gh release download v1 -R spin-stack/machine -D "+dir+" -p "+name+" -p "+name+".sha256 -p "+name+".sigstore.json\n") ||
		!strings.Contains(got, " verify-blob --bundle "+filepath.Join(dir, name)+".sigstore.json") {
		t.Errorf("asked\n%s", got)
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
			github(t, pub, "", "")
			dir := t.TempDir()
			if _, err := FetchOperator(context.Background(), pins(t), "v1", dir); err == nil || !strings.Contains(err.Error(), tc.says) {
				t.Fatalf("FetchOperator: %v, want an error saying %q", err, tc.says)
			}
			if _, err := os.Stat(filepath.Join(dir, Name("v1"), share, "shirudo-operator")); err == nil {
				t.Error("unpacked what did not pass")
			}
		})
	}
}

// github puts on the PATH a gh that serves release v1 from pub - each asset asked for that is
// there, and nothing else - and a go whose body is cosign's answer, and returns where the two
// record what they were asked.
func github(t *testing.T, pub, gh, cosign string) string {
	t.Helper()
	bin := t.TempDir()
	calls := filepath.Join(bin, "calls")
	if gh == "" {
		gh = `d=""; while [ $# -gt 0 ]; do case "$1" in -D) d=$2;; -p) [ -f "` + pub + `/$2" ] && cp "` + pub + `/$2" "$d/";; esac; shift; done`
	}
	put(t, filepath.Join(bin, "gh"), "#!/bin/sh\necho \"gh $*\" >> "+calls+"\n"+gh+"\n", 0o755)
	put(t, filepath.Join(bin, "go"), "#!/bin/sh\necho \"go $*\" >> "+calls+"\n"+cosign+"\n", 0o755)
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
	calls := github(t, pub, "", "")
	dir := t.TempDir()
	share, err := Fetch(context.Background(), pins(t), "v1", dir)
	if err != nil {
		t.Fatal(err)
	}
	if share != filepath.Join(dir, Name("v1"), "usr", "share", "spin-stack") || read(t, filepath.Join(share, "machine.env")) != "version=v1\n" {
		t.Errorf("Fetch = %s", share)
	}
	cosign, _ := pins(t).Get("cosign")
	tarball := filepath.Join(dir, Name("v1")+".tar.gz")
	want := "gh release download v1 -R spin-stack/machine -D " + dir +
		" -p " + Name("v1") + ".tar.gz -p " + Name("v1") + ".tar.gz.sha256 -p " + Name("v1") + ".tar.gz.sigstore.json\n" +
		"go run " + cosign.Source + "@" + cosign.Version + " verify-blob --bundle " + tarball + ".sigstore.json" +
		" --certificate-identity-regexp " + Identity +
		" --certificate-oidc-issuer https://token.actions.githubusercontent.com " + tarball + "\n"
	if got := read(t, calls); got != want {
		t.Errorf("asked\n%s\nwant\n%s", got, want)
	}
}

// Nothing is unpacked that did not pass, and each refusal says what failed on which release.
func TestAFetchRefusesWhatIsNotTheRelease(t *testing.T) {
	share := map[string]string{"usr/share/spin-stack/machine.env": "version=v1\n"}
	for _, tc := range []struct {
		name, gh, cosign, says string
		pub                    func(t *testing.T) string
	}{
		{"gh fails", "echo no such release >&2; exit 1", "", "downloading " + Name("v1") + ".tar.gz, " + Name("v1") + ".tar.gz.sha256, " + Name("v1") + ".tar.gz.sigstore.json of release v1: exit status 1: no such release", func(t *testing.T) string { return published(t, share, "") }},
		{"no sha256 published", "", "", "reading release v1's published sha256", func(t *testing.T) string {
			p := published(t, share, "")
			_ = os.Remove(filepath.Join(p, Name("v1")+".tar.gz.sha256"))
			return p
		}},
		{"a sha256 that differs", "", "", "its published sha256 says \"0000\"", func(t *testing.T) string { return published(t, share, "0000") }},
		{"an empty sha256", "", "", "its published sha256 says \"\"", func(t *testing.T) string {
			p := published(t, share, "")
			put(t, filepath.Join(p, Name("v1")+".tar.gz.sha256"), "", 0o644)
			return p
		}},
		{"a signature not the release's", "", "echo no matching signatures; exit 1", "signature is not " + Identity + "'s: exit status 1: no matching signatures", func(t *testing.T) string { return published(t, share, "") }},
		{"no usr/share/spin-stack", "", "", "release v1's tarball has no usr/share/spin-stack", func(t *testing.T) string { return published(t, map[string]string{"README": "x"}, "") }},
		{"not a tarball", "", "", "unpacking", func(t *testing.T) string {
			p := t.TempDir()
			tarball := filepath.Join(p, Name("v1")+".tar.gz")
			put(t, tarball, "not gzip", 0o644)
			sum, _ := build.FileSHA256(tarball)
			put(t, tarball+".sha256", sum+"\n", 0o644)
			return p
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			github(t, tc.pub(t), tc.gh, tc.cosign)
			dir := t.TempDir()
			if _, err := Fetch(context.Background(), pins(t), "v1", dir); err == nil || !strings.Contains(err.Error(), tc.says) {
				t.Fatalf("Fetch: %v, want an error saying %q", err, tc.says)
			}
			if _, err := os.Stat(filepath.Join(dir, Name("v1"))); err == nil && tc.name != "no usr/share/spin-stack" {
				t.Error("unpacked what did not pass")
			}
		})
	}
}

// A release is verified with the cosign versions.yaml pins, and with none there is nothing to
// verify it with.
func TestAFetchNeedsCosignsPin(t *testing.T) {
	github(t, published(t, map[string]string{"usr/share/spin-stack/machine.env": ""}, ""), "", "")
	none, err := versions.Parse([]byte("[]"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := Fetch(context.Background(), none, "v1", t.TempDir()); err == nil || !strings.Contains(err.Error(), "verifying "+Name("v1")+".tar.gz") {
		t.Errorf("Fetch with no cosign pinned: %v", err)
	}
}

func TestASignedFileIsTheOneAskedForOnceItsSignatureIsTheReleases(t *testing.T) {
	pub := t.TempDir()
	put(t, filepath.Join(pub, "r.cdx.json"), "{}", 0o644)
	put(t, filepath.Join(pub, "r.cdx.json.sigstore.json"), "{}", 0o644)
	calls := github(t, pub, "", "")
	dir := t.TempDir()
	path, err := Signed(context.Background(), pins(t), "v1", dir, "r.cdx.json")
	if err != nil || path != filepath.Join(dir, "r.cdx.json") {
		t.Fatalf("Signed = %s, %v", path, err)
	}
	if got := read(t, calls); !strings.HasPrefix(got, "gh release download v1 -R spin-stack/machine -D "+dir+" -p r.cdx.json -p r.cdx.json.sigstore.json\n") ||
		!strings.Contains(got, " verify-blob --bundle "+path+".sigstore.json ") || !strings.HasSuffix(got, " "+path+"\n") {
		t.Errorf("asked %s", got)
	}
	github(t, pub, "exit 1", "")
	if _, err := Signed(context.Background(), pins(t), "v1", dir, "r.cdx.json"); err == nil || !strings.Contains(err.Error(), "downloading r.cdx.json, r.cdx.json.sigstore.json of release v1") {
		t.Errorf("Signed with gh failing: %v", err)
	}
	github(t, pub, "", "exit 1")
	if _, err := Signed(context.Background(), pins(t), "v1", dir, "r.cdx.json"); err == nil || !strings.Contains(err.Error(), "r.cdx.json's signature is not") {
		t.Errorf("Signed with a signature not the release's: %v", err)
	}
}

// A release's provenance is read only once its attestation is the release's and over the file asked
// about, however large that file is.
func TestAReleasesProvenanceIsTheOneAttestedOfTheFile(t *testing.T) {
	envelope := func(statement string) string {
		return `{"dsseEnvelope":{"payload":"` + base64.StdEncoding.EncodeToString([]byte(statement)) + `"}}`
	}
	good := envelope(`{"_type":"https://in-toto.io/Statement/v1","predicate":{"run":1}}`)
	for _, tc := range []struct{ name, bundle, gh, cosign, says string }{
		{"the release's", good, "", `echo "limit $COSIGN_MAX_ATTACHMENT_SIZE" >> "${0%/*}/calls"`, ""},
		{"not downloaded", good, "exit 1", "", "downloading r.tar.gz.provenance.sigstore.json of release v1"},
		{"somebody else's", good, "", "echo no matching signatures; exit 1", "r.tar.gz's provenance is not " + Identity + "'s: exit status 1: no matching signatures"},
		{"not there", good, "exit 0", "", "reading release v1's provenance"},
		{"no statement", `{"messageSignature":{}}`, "", "", "no attestation with a predicate"},
		{"a statement, no predicate", envelope(`{"_type":"https://in-toto.io/Statement/v1"}`), "", "", "no attestation with a predicate"},
		{"not JSON", "{", "", "", "no attestation with a predicate"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pub, dir := t.TempDir(), t.TempDir()
			put(t, filepath.Join(pub, "r.tar.gz.provenance.sigstore.json"), tc.bundle, 0o644)
			calls := github(t, pub, tc.gh, tc.cosign)
			got, err := Provenance(context.Background(), pins(t), "v1", dir, "r.tar.gz")
			if tc.says != "" {
				if err == nil || !strings.Contains(err.Error(), tc.says) || got != nil {
					t.Errorf("Provenance = %q, %v, want an error saying %q", got, err, tc.says)
				}
				return
			}
			if err != nil || string(got) != `{"run":1}` {
				t.Fatalf("Provenance = %q, %v", got, err)
			}
			file := filepath.Join(dir, "r.tar.gz")
			if asked := read(t, calls); !strings.Contains(asked, " verify-blob-attestation --type slsaprovenance1 --bundle "+file+".provenance.sigstore.json --certificate-identity-regexp "+Identity+
				" --certificate-oidc-issuer "+OIDCIssuer+" "+file+"\nlimit 2GiB\n") {
				t.Errorf("asked\n%s", asked)
			}
		})
	}
}

// A release's files are the names GitHub lists for it, and a listing that fails says which release.
func TestAReleasesAssetsAreTheNamesItPublished(t *testing.T) {
	calls := github(t, "", "echo a.vmlinux; echo a.vmlinux.sigstore.json", "")
	got, err := Assets(context.Background(), "v1")
	if err != nil || !slices.Equal(got, []string{"a.vmlinux", "a.vmlinux.sigstore.json"}) {
		t.Errorf("Assets = %q, %v", got, err)
	}
	if asked := read(t, calls); asked != "gh release view v1 -R spin-stack/machine --json assets -q .assets[].name\n" {
		t.Errorf("asked %s", asked)
	}
	github(t, "", "echo no such release >&2; exit 1", "")
	if _, err := Assets(context.Background(), "v9"); err == nil || !strings.Contains(err.Error(), "listing release v9's files") || !strings.Contains(err.Error(), "no such release") {
		t.Errorf("Assets with gh failing: %v", err)
	}
}

// A release's kernel and its QEMU are its signed tarball's: the version its manifest names and the
// sources list it carries, in a dir emptied first. A release from before either is refused by what
// it lacks.
func TestAReleasesPartIsItsSignedTarballs(t *testing.T) {
	for _, tc := range []struct{ part, version, sources string }{
		{"kernel", "7.3.3", "a.c\n"},
		{"qemu", "11.2.0", "hw/block/virtio-blk.c\n"},
	} {
		t.Run(tc.part, func(t *testing.T) {
			env := "usr/share/spin-stack/machine.env"
			list := "usr/share/spin-stack/" + tc.part + "/sources"
			manifest := tc.part + "_version=" + tc.version + "\n"
			dir := t.TempDir()
			put(t, filepath.Join(dir, "stale"), "x", 0o644)
			github(t, published(t, map[string]string{env: "other_version=1\n" + manifest, list: tc.sources}, ""), "", "")
			version, sources, err := Part(context.Background(), pins(t), "v1", dir, tc.part)
			if err != nil || version != tc.version || read(t, sources) != tc.sources {
				t.Fatalf("Part = %q, %q, %v", version, sources, err)
			}
			if _, err := os.Stat(filepath.Join(dir, "stale")); err == nil {
				t.Error("dir was not emptied first")
			}
			for name, c := range map[string]struct {
				files map[string]string
				gh    string
				want  string
			}{
				"no sources list":             {map[string]string{env: manifest}, "", "v1 carries no " + tc.part + "/sources"},
				"no manifest":                 {map[string]string{list: tc.sources}, "", "reading v1's manifest"},
				"no version":                  {map[string]string{env: "other_version=1\n", list: tc.sources}, "", "names no " + tc.part + "_version"},
				"a tarball not the release's": {map[string]string{env: manifest, list: tc.sources}, "exit 1", ""},
			} {
				github(t, published(t, c.files, ""), "", c.gh)
				if _, _, err := Part(context.Background(), pins(t), "v1", dir, tc.part); err == nil || !strings.Contains(err.Error(), c.want) {
					t.Errorf("%s: %v", name, err)
				}
			}
			if _, _, err := Part(context.Background(), pins(t), "v1", "/proc/version/x", tc.part); err == nil {
				t.Error("a dir that cannot be made: fetched")
			}
		})
	}
}
