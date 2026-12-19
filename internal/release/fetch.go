// SPDX-License-Identifier: Apache-2.0

package release

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	"github.com/spin-stack/go-tools/versions"

	"github.com/spin-stack/machine/internal/build"
)

// Repo is the repository releases are published from.
const Repo = "spin-stack/machine"

// Identity matches the workflow every published file is signed by: release.yml, on main, under
// the name the repository had when it ran. It was spin-stack/spin-machine until 2026-11-21, which
// signed every release up to v20261120.04, so those still verify.
const Identity = `^https://github\.com/spin-stack/(spin-)?machine/\.github/workflows/release\.yml@refs/heads/main$`

// OIDCIssuer is who issues the token a release is signed with.
const OIDCIssuer = "https://token.actions.githubusercontent.com"

// Fetch downloads release tag's tarball into dir, checks it against the sha256 published beside it
// and its signature by Identity, unpacks it there and returns its usr/share/spin-stack. Nothing is
// unpacked that did not pass: what a caller boots or reads is what was released.
func Fetch(ctx context.Context, pins *versions.Versions, tag, dir string) (string, error) {
	if err := unpack(ctx, pins, tag, dir, Name(tag)+".tar.gz"); err != nil {
		return "", err
	}
	share := filepath.Join(dir, Name(tag), "usr", "share", "spin-stack")
	if _, err := os.Stat(share); err != nil {
		return "", fmt.Errorf("release %s's tarball has no usr/share/spin-stack: %w", tag, err)
	}
	return share, nil
}

// FetchOperator downloads release tag's second tarball, shirudo's operator half (OperatorTarball),
// into dir, where Fetch put the first, checks it as Fetch checks that one, and unpacks it over it.
// It returns the operator half's directory in the release's usr/share/spin-stack.
func FetchOperator(ctx context.Context, pins *versions.Versions, tag, dir string) (string, error) {
	if err := unpack(ctx, pins, tag, dir, OperatorTarball(tag)); err != nil {
		return "", err
	}
	operator := filepath.Join(dir, Name(tag), "usr", "share", "spin-stack", build.ShirudoOperator)
	if _, err := os.Stat(filepath.Join(operator, "install")); err != nil {
		return "", fmt.Errorf("release %s's %s has no %s/install: %w", tag, OperatorTarball(tag), build.ShirudoOperator, err)
	}
	return operator, nil
}

// unpack downloads the tarball name of release tag into dir and unpacks it there once it is the
// sha256 published beside it and its signature is Identity's. Nothing is unpacked that did not
// pass.
func unpack(ctx context.Context, pins *versions.Versions, tag, dir, name string) error {
	if err := download(ctx, tag, dir, name, name+".sha256", name+".sigstore.json"); err != nil {
		return err
	}
	tarball := filepath.Join(dir, name)
	sum, err := os.ReadFile(tarball + ".sha256")
	if err != nil {
		return fmt.Errorf("reading release %s's published sha256: %w", tag, err)
	}
	got, err := build.FileSHA256(tarball)
	if err != nil {
		return err
	}
	if want, _, _ := strings.Cut(strings.TrimSpace(string(sum)), " "); want != got {
		return fmt.Errorf("release %s: %s is %s, and its published sha256 says %q", tag, name, got, want)
	}
	if err := verify(ctx, pins, tarball); err != nil {
		return err
	}
	if out, err := exec.CommandContext(ctx, "tar", "-xzf", tarball, "-C", dir).CombinedOutput(); err != nil {
		return fmt.Errorf("unpacking %s: %w: %s", tarball, err, bytes.TrimSpace(out))
	}
	return nil
}

// Signed downloads the file name published with release tag into dir and returns its path, once
// its signature is Identity's: one file of a release, when the tarball is more than is needed.
func Signed(ctx context.Context, pins *versions.Versions, tag, dir, name string) (string, error) {
	if err := download(ctx, tag, dir, name, name+".sigstore.json"); err != nil {
		return "", err
	}
	path := filepath.Join(dir, name)
	return path, verify(ctx, pins, path)
}

// Provenance downloads the provenance release tag published of name, a file Signed put in dir, and
// returns its predicate, once the attestation is Identity's and its subject that file: release
// assets can be replaced, and what the bundle says is read only after that.
func Provenance(ctx context.Context, pins *versions.Versions, tag, dir, name string) ([]byte, error) {
	bundle := name + ".provenance.sigstore.json"
	if err := download(ctx, tag, dir, bundle); err != nil {
		return nil, err
	}
	if err := cosign(ctx, pins, "provenance", filepath.Join(dir, name), filepath.Join(dir, bundle), Identity,
		"verify-blob-attestation", "--type", "slsaprovenance1"); err != nil {
		return nil, err
	}
	raw, err := os.ReadFile(filepath.Join(dir, bundle)) //nolint:gosec // the bundle just verified
	if err != nil {
		return nil, fmt.Errorf("reading release %s's provenance: %w", tag, err)
	}
	var b struct {
		DSSEEnvelope struct {
			Payload []byte `json:"payload"`
		} `json:"dsseEnvelope"`
	}
	var statement struct {
		Predicate json.RawMessage `json:"predicate"`
	}
	if err := json.Unmarshal(raw, &b); err != nil || json.Unmarshal(b.DSSEEnvelope.Payload, &statement) != nil || len(statement.Predicate) == 0 {
		return nil, fmt.Errorf("release %s's %s is no attestation with a predicate", tag, bundle)
	}
	return statement.Predicate, nil
}

// Assets are the names of the files published with release tag.
func Assets(ctx context.Context, tag string) ([]string, error) {
	var stderr bytes.Buffer
	cmd := exec.CommandContext(ctx, "gh", "release", "view", tag, "-R", Repo, "--json", "assets", "-q", ".assets[].name")
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		return nil, fmt.Errorf("listing release %s's files: %w: %s", tag, err, bytes.TrimSpace(stderr.Bytes()))
	}
	return strings.Fields(string(out)), nil
}

// download puts the files names of release tag in dir.
func download(ctx context.Context, tag, dir string, names ...string) error {
	args := []string{"release", "download", tag, "-R", Repo, "-D", dir}
	for _, n := range names {
		args = append(args, "-p", n)
	}
	var stderr bytes.Buffer
	cmd := exec.CommandContext(ctx, "gh", args...)
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("downloading %s of release %s: %w: %s", strings.Join(names, ", "), tag, err, bytes.TrimSpace(stderr.Bytes()))
	}
	return nil
}

// verify checks file against the sigstore bundle beside it, as signed by Identity.
func verify(ctx context.Context, pins *versions.Versions, file string) error {
	return verifyBy(ctx, pins, file, Identity)
}

// verifyBy is verify, as signed by identity.
func verifyBy(ctx context.Context, pins *versions.Versions, file, identity string) error {
	return cosign(ctx, pins, "signature", file, file+".sigstore.json", identity, "verify-blob")
}

// cosign checks file against bundle, its what, as signed by identity, with the cosign versions.yaml
// pins, built by go run: one pin for a laptop and a runner alike, and nothing on the PATH to drift
// from it. It takes the P-256 keys releases before spin-stack/spin#2318 were signed with, which
// go-tools' sigcheck does not. An attestation's file is read whole, and refused over 128 MiB unless
// told otherwise; 2 GiB is the largest file GitHub publishes with a release.
func cosign(ctx context.Context, pins *versions.Versions, what, file, bundle, identity string, verb ...string) error {
	pin, err := pins.Get("cosign")
	if err != nil {
		return fmt.Errorf("verifying %s: %w", filepath.Base(file), err)
	}
	args := append([]string{"run", pin.Source + "@" + pin.Version}, verb...)
	cmd := exec.CommandContext(ctx, "go", append(args,
		"--bundle", bundle, "--certificate-identity-regexp", identity, "--certificate-oidc-issuer", OIDCIssuer, file)...)
	cmd.Env = append(os.Environ(), "COSIGN_MAX_ATTACHMENT_SIZE=2GiB")
	if out, err := cmd.CombinedOutput(); err != nil {
		return fmt.Errorf("%s's %s is not %s's: %w: %s", filepath.Base(file), what, identity, err, bytes.TrimSpace(out))
	}
	return nil
}

// Part fetches the release tag into dir, emptied first (Fetch), and says part's version, as its
// manifest names it (part_version), and where its sources list is (part/sources): what
// spin-machine-dev cves judges the kernel's CVEs against, and qemu-cves QEMU's. The tarball and not
// a file of its own, because the sources list is in what a release signs already. A release from
// before either is refused by what it lacks.
func Part(ctx context.Context, pins *versions.Versions, tag, dir, part string) (version, sources string, err error) {
	if err := os.RemoveAll(dir); err != nil {
		return "", "", fmt.Errorf("emptying %s: %w", dir, err)
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return "", "", fmt.Errorf("making %s: %w", dir, err)
	}
	share, err := Fetch(ctx, pins, tag, dir)
	if err != nil {
		return "", "", err
	}
	sources = filepath.Join(share, part, "sources")
	if _, err := os.Stat(sources); err != nil {
		return "", "", fmt.Errorf("%s carries no %s/sources: it is read from the release after %s/Dockerfile wrote it: %w", tag, part, part, err)
	}
	env, err := os.ReadFile(filepath.Join(share, "machine.env"))
	if err != nil {
		return "", "", fmt.Errorf("reading %s's manifest: %w", tag, err)
	}
	version = ParseEnv(string(env))[part+"_version"]
	if version == "" {
		return "", "", fmt.Errorf("%s's manifest names no %s_version", tag, part)
	}
	return version, sources, nil
}
