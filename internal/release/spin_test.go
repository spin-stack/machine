// SPDX-License-Identifier: Apache-2.0

package release

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/spin-stack/go-tools/versions"
)

// registry serves a spin release as ghcr.io does: an anonymous token for repo, the manifest by
// its digest, and each file a blob of it. It returns the manifest's digest.
func registry(t *testing.T, repo string, files map[string][]byte, corrupt string) (*httptest.Server, string) {
	t.Helper()
	type layer struct {
		Digest      string            `json:"digest"`
		Annotations map[string]string `json:"annotations"`
	}
	var layers []layer
	blobs := map[string][]byte{}
	for name, body := range files {
		d := fmt.Sprintf("sha256:%x", sha256.Sum256(body))
		layers = append(layers, layer{d, map[string]string{"org.opencontainers.image.title": name}})
		if name == corrupt {
			body = append([]byte("not "), body...)
		}
		blobs[d] = body
	}
	manifest, err := json.Marshal(map[string]any{"layers": layers})
	if err != nil {
		t.Fatal(err)
	}
	digest := fmt.Sprintf("sha256:%x", sha256.Sum256(manifest))
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/token" && slices.Equal(r.URL.Query()["scope"], []string{"repository:" + repo + ":pull"}):
			_, _ = w.Write([]byte(`{"token":"anonymous"}`))
		case r.Header.Get("Authorization") != "Bearer anonymous":
			w.WriteHeader(http.StatusUnauthorized)
		// as ghcr.io does, an OCI manifest is served only to a client that says it reads one
		case r.URL.Path == "/v2/"+repo+"/manifests/"+digest && r.Header.Get("Accept") == "application/vnd.oci.image.manifest.v1+json":
			_, _ = w.Write(manifest)
		case strings.HasPrefix(r.URL.Path, "/v2/"+repo+"/blobs/") && blobs[strings.TrimPrefix(r.URL.Path, "/v2/"+repo+"/blobs/")] != nil:
			_, _ = w.Write(blobs[strings.TrimPrefix(r.URL.Path, "/v2/"+repo+"/blobs/")])
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(s.Close)
	return s, digest
}

// A spin release is the pinned manifest's tarball, unpacked once each file is its manifest's
// digest and the tarball's signature is spin's; anything else unpacks nothing.
func TestASpinReleaseIsUnpackedOnlyWhenItIsThePinnedSignedOne(t *testing.T) {
	tree := t.TempDir()
	put(t, filepath.Join(tree, "usr/local/bin/controlplane"), "the control plane", 0o755)
	tarball := filepath.Join(t.TempDir(), SpinTarball)
	if out, err := exec.Command("tar", "-czf", tarball, "-C", tree, "usr").CombinedOutput(); err != nil {
		t.Fatalf("%v: %s", err, out)
	}
	body, err := os.ReadFile(tarball)
	if err != nil {
		t.Fatal(err)
	}
	files := map[string][]byte{SpinTarball: body, SpinTarball + ".sigstore.json": []byte("{}"), "other.cdx.json": []byte("{}")}
	const repo = "spin-stack/spin-release"
	signed := func(string) error { return nil }
	for _, tc := range []struct {
		name, corrupt, pin string
		pad                bool
		verify             func(string) error
		want               string
	}{
		{name: "the pinned, signed release"},
		{name: "another manifest", pin: "sha256:" + strings.Repeat("0", 64), want: "404"},
		{name: "a file not its manifest's", corrupt: SpinTarball, want: "the spin release's manifest says"},
		{name: "a signature not spin's", verify: func(string) error { return fmt.Errorf("not spin's") }, want: "not spin's"},
		// A manifest is read to its first MiB, and one past it is not the one pinned.
		{name: "a manifest past a MiB", pad: true, want: "versions.yaml pins"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			served := files
			if tc.pad {
				served = map[string][]byte{strings.Repeat("x", 1<<20): []byte("a file named past a MiB")}
				for name, body := range files {
					served[name] = body
				}
			}
			s, digest := registry(t, repo, served, tc.corrupt)
			pin, verify := digest, signed
			if tc.pin != "" {
				pin = tc.pin
			}
			if tc.verify != nil {
				verify = tc.verify
			}
			dir := t.TempDir()
			var verified string
			err := fetchSpin(context.Background(), s.Client(), s.URL, repo, pin, dir, func(f string) error { verified = f; return verify(f) })
			_, unpacked := os.Stat(filepath.Join(dir, "usr/local/bin/controlplane"))
			if tc.want == "" {
				if err != nil || unpacked != nil || verified != filepath.Join(dir, SpinTarball) {
					t.Fatalf("fetchSpin = %v, unpacked: %v, verified %q", err, unpacked, verified)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), tc.want) || unpacked == nil {
				t.Fatalf("fetchSpin = %v (unpacked: %v), want an error saying %q and nothing unpacked", err, unpacked == nil, tc.want)
			}
		})
	}
}

// A spin release is fetched only when versions.yaml pins one.
func TestASpinReleaseIsFetchedOnlyWhenOneIsPinned(t *testing.T) {
	none, err := versions.Parse([]byte("[]"))
	if err != nil {
		t.Fatal(err)
	}
	if err := FetchSpin(context.Background(), none, t.TempDir()); err == nil || !strings.Contains(err.Error(), "there is no spin in") {
		t.Errorf("FetchSpin with no spin pinned: %v", err)
	}
}

// A registry that answers a pull with no token gives none to pull with.
func TestAnAnswerWithNoTokenIsNoToken(t *testing.T) {
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte(`{}`)) }))
	t.Cleanup(s.Close)
	if token, err := pullToken(context.Background(), s.Client(), s.URL, "spin-stack/spin-release"); err == nil || !strings.Contains(err.Error(), "none in the answer") {
		t.Errorf("pullToken = %q, %v; want none", token, err)
	}
}

// brokenAfter yields body, then fails: a download cut after its last byte arrived.
type brokenAfter struct{ body io.Reader }

func (b brokenAfter) Read(p []byte) (int, error) {
	n, err := b.body.Read(p)
	if err == io.EOF {
		return n, io.ErrUnexpectedEOF
	}
	return n, err
}

// A download that fails is not written, even when every byte it was to carry arrived.
func TestADownloadThatFailsIsNotWritten(t *testing.T) {
	body := []byte("the tarball")
	digest := fmt.Sprintf("sha256:%x", sha256.Sum256(body))
	path := filepath.Join(t.TempDir(), SpinTarball)
	if err := writeDigested(brokenAfter{bytes.NewReader(body)}, path, digest); err == nil || !strings.Contains(err.Error(), "writing") {
		t.Errorf("writeDigested of a failed download = %v", err)
	}
	if err := writeDigested(bytes.NewReader(body), path, digest); err != nil {
		t.Errorf("writeDigested of the download = %v", err)
	}
}
