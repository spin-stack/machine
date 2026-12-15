// SPDX-License-Identifier: Apache-2.0

package release

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	"github.com/spin-stack/go-tools/versions"
)

// SpinIdentity matches the workflow every file of a spin release is signed by: spin's release.yml,
// on main.
const SpinIdentity = `^https://github\.com/spin-stack/spin/\.github/workflows/release\.yml@refs/heads/main$`

// SpinTarball is the file of a spin release that holds its runner, with vminitd's initrd built
// into it, its control plane and its supervisor's extension: what the lab makes spin's machine
// with (internal/lab, machine=spin).
const SpinTarball = "spin-controlplane-linux-amd64.tar.gz"

// FetchSpin downloads the spin release versions.yaml pins (spin) into dir and unpacks it there,
// once its manifest is the pinned digest, each file the digest its manifest names, and its tarball
// signed by SpinIdentity. spin publishes each file of a release as an OCI artifact of its own,
// tagged VERSION-FILE, in a package anyone may pull (spin's taskfiles/release.yml, push), so this
// needs no token of spin's.
func FetchSpin(ctx context.Context, pins *versions.Versions, dir string) error {
	spin, err := pins.Get("spin")
	if err != nil {
		return err
	}
	host, repo, ok := strings.Cut(spin.Source, "/")
	if !ok {
		return fmt.Errorf("versions.yaml's spin is %q, not a registry's host and repository", spin.Source)
	}
	return fetchSpin(ctx, http.DefaultClient, "https://"+host, repo, spin.Pin, dir, func(file string) error {
		return verifyBy(ctx, pins, file, SpinIdentity)
	})
}

// fetchSpin is FetchSpin from the registry at base, through client, verifying the tarball's
// signature with verify.
func fetchSpin(ctx context.Context, client *http.Client, base, repo, pin, dir string, verify func(string) error) error {
	token, err := pullToken(ctx, client, base, repo)
	if err != nil {
		return err
	}
	get := func(path, accept string) (*http.Response, error) {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, base+"/v2/"+repo+path, nil)
		if err != nil {
			return nil, err
		}
		req.Header.Set("Authorization", "Bearer "+token)
		if accept != "" {
			req.Header.Set("Accept", accept)
		}
		resp, err := client.Do(req)
		if err != nil {
			return nil, err
		}
		if resp.StatusCode != http.StatusOK {
			_ = resp.Body.Close()
			return nil, fmt.Errorf("%s%s: %s", repo, path, resp.Status)
		}
		return resp, nil
	}
	resp, err := get("/manifests/"+pin, "application/vnd.oci.image.manifest.v1+json")
	if err != nil {
		return fmt.Errorf("the spin release's manifest: %w", err)
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	_ = resp.Body.Close()
	if err != nil {
		return fmt.Errorf("reading the spin release's manifest: %w", err)
	}
	if got := fmt.Sprintf("sha256:%x", sha256.Sum256(body)); got != pin {
		return fmt.Errorf("the spin release's manifest is %s, and versions.yaml pins %s", got, pin)
	}
	var manifest struct {
		Layers []struct {
			Digest      string            `json:"digest"`
			Annotations map[string]string `json:"annotations"`
		} `json:"layers"`
	}
	if err := json.Unmarshal(body, &manifest); err != nil {
		return fmt.Errorf("reading the spin release's manifest: %w", err)
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return fmt.Errorf("making %s: %w", dir, err)
	}
	for _, name := range []string{SpinTarball, SpinTarball + ".sigstore.json"} {
		digest := ""
		for _, l := range manifest.Layers {
			if l.Annotations["org.opencontainers.image.title"] == name {
				digest = l.Digest
			}
		}
		if digest == "" {
			return fmt.Errorf("the spin release %s has no %s", pin, name)
		}
		resp, err := get("/blobs/"+digest, "")
		if err != nil {
			return fmt.Errorf("the spin release's %s: %w", name, err)
		}
		err = writeDigested(resp.Body, filepath.Join(dir, name), digest)
		_ = resp.Body.Close()
		if err != nil {
			return err
		}
	}
	tarball := filepath.Join(dir, SpinTarball)
	if err := verify(tarball); err != nil {
		return err
	}
	if out, err := exec.CommandContext(ctx, "tar", "-xzf", tarball, "-C", dir).CombinedOutput(); err != nil {
		return fmt.Errorf("unpacking %s: %w: %s", tarball, err, bytes.TrimSpace(out))
	}
	return nil
}

// pullToken is the anonymous token the registry at base gives to pull repo.
func pullToken(ctx context.Context, client *http.Client, base, repo string) (string, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, base+"/token?scope=repository:"+repo+":pull", nil)
	if err != nil {
		return "", err
	}
	resp, err := client.Do(req)
	if err != nil {
		return "", fmt.Errorf("a token to pull %s: %w", repo, err)
	}
	defer func() { _ = resp.Body.Close() }()
	var token struct {
		Token string `json:"token"`
	}
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("a token to pull %s: %s", repo, resp.Status)
	}
	if err := json.NewDecoder(resp.Body).Decode(&token); err != nil || token.Token == "" {
		return "", fmt.Errorf("a token to pull %s: none in the answer (%v)", repo, err)
	}
	return token.Token, nil
}

// writeDigested writes r to path, and is an error when what it wrote is not digest.
func writeDigested(r io.Reader, path, digest string) error {
	f, err := os.Create(path) //nolint:gosec // a path under the caller's directory
	if err != nil {
		return fmt.Errorf("making %s: %w", path, err)
	}
	h := sha256.New()
	_, err = io.Copy(io.MultiWriter(f, h), r)
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		return fmt.Errorf("writing %s: %w", path, err)
	}
	if got := "sha256:" + hex.EncodeToString(h.Sum(nil)); got != digest {
		return fmt.Errorf("%s is %s, and the spin release's manifest says %s", filepath.Base(path), got, digest)
	}
	return nil
}
