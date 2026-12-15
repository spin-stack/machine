// SPDX-License-Identifier: Apache-2.0

package release

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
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
		case r.URL.Path == "/v2/"+repo+"/manifests/"+digest:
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
		verify             func(string) error
		want               string
	}{
		{name: "the pinned, signed release"},
		{name: "another manifest", pin: "sha256:" + strings.Repeat("0", 64), want: "404"},
		{name: "a file not its manifest's", corrupt: SpinTarball, want: "the spin release's manifest says"},
		{name: "a signature not spin's", verify: func(string) error { return fmt.Errorf("not spin's") }, want: "not spin's"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, digest := registry(t, repo, files, tc.corrupt)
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
