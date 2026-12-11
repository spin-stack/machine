// SPDX-License-Identifier: Apache-2.0

package release

import (
	"bytes"
	"context"
	"crypto/sha512"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	"github.com/spin-stack/go-tools/attestgate"
	"github.com/spin-stack/go-tools/sigcheck"

	"github.com/spin-stack/machine/internal/build"
)

// Repo is the repository releases are published from.
const Repo = "spin-stack/machine"

// Workflow is the workflow every published file is signed by, and Ref the one ref it runs on: a
// release is made from main and nothing else (release.yml).
const (
	Workflow = "https://github.com/" + Repo + "/.github/workflows/release.yml"
	Ref      = "refs/heads/main"
)

// Policy is what every published file's signature is held to: Workflow at Ref, with an ECDSA
// P-384 key, under go-tools' pinned trust root (sigcheck).
func Policy() (sigcheck.Checker, error) { return sigcheck.Workflows(Ref, Workflow) }

// Fetch downloads release tag's tarball into dir, checks it against the sha256 published beside it
// and its signature against check, unpacks it there and returns its usr/share/spin-stack. Nothing is
// unpacked that did not pass: what a caller boots or reads is what was released.
func Fetch(ctx context.Context, check sigcheck.Checker, tag, dir string) (string, error) {
	if err := unpack(ctx, check, tag, dir, Name(tag)+".tar.gz"); err != nil {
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
func FetchOperator(ctx context.Context, check sigcheck.Checker, tag, dir string) (string, error) {
	if err := unpack(ctx, check, tag, dir, OperatorTarball(tag)); err != nil {
		return "", err
	}
	operator := filepath.Join(dir, Name(tag), "usr", "share", "spin-stack", build.ShirudoOperator)
	if _, err := os.Stat(filepath.Join(operator, "install")); err != nil {
		return "", fmt.Errorf("release %s's %s has no %s/install: %w", tag, OperatorTarball(tag), build.ShirudoOperator, err)
	}
	return operator, nil
}

// unpack downloads the tarball name of release tag into dir and unpacks it there once it is the
// sha256 published beside it and its signature passes check. Nothing is unpacked that did not
// pass.
func unpack(ctx context.Context, check sigcheck.Checker, tag, dir, name string) error {
	if err := download(ctx, tag, dir, name, name+".sha256", name+attestgate.BundleSuffix); err != nil {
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
	if err := verify(check, tarball); err != nil {
		return err
	}
	if out, err := exec.CommandContext(ctx, "tar", "-xzf", tarball, "-C", dir).CombinedOutput(); err != nil {
		return fmt.Errorf("unpacking %s: %w: %s", tarball, err, bytes.TrimSpace(out))
	}
	return nil
}

// Signed downloads the file name published with release tag into dir and returns its path, once
// its signature passes check: one file of a release, when the tarball is more than is needed.
func Signed(ctx context.Context, check sigcheck.Checker, tag, dir, name string) (string, error) {
	if err := download(ctx, tag, dir, name, name+attestgate.BundleSuffix); err != nil {
		return "", err
	}
	path := filepath.Join(dir, name)
	return path, verify(check, path)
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

// verify holds file to check over its SHA-384, with the sigstore bundle beside it.
func verify(check sigcheck.Checker, file string) error {
	bundle, err := os.ReadFile(file + attestgate.BundleSuffix) //nolint:gosec // the bundle download put beside it
	if err != nil {
		return fmt.Errorf("reading %s's signature: %w", filepath.Base(file), err)
	}
	sum, err := FileSHA384(file)
	if err != nil {
		return err
	}
	if err := check.Check(bundle, sum); err != nil {
		return fmt.Errorf("%s's signature is not %s@%s's: %w", filepath.Base(file), Workflow, Ref, err)
	}
	return nil
}

// FileSHA384 is the SHA-384 of the file at path: the digest a P-384 signature is made over, and the
// one an attestation's subject names.
func FileSHA384(path string) ([sha512.Size384]byte, error) {
	f, err := os.Open(path) //nolint:gosec // a file of a release
	if err != nil {
		return [sha512.Size384]byte{}, fmt.Errorf("hashing %s: %w", path, err)
	}
	defer func() { _ = f.Close() }() // read only
	h := sha512.New384()
	if _, err := io.Copy(h, f); err != nil {
		return [sha512.Size384]byte{}, fmt.Errorf("hashing %s: %w", path, err)
	}
	return [sha512.Size384]byte(h.Sum(nil)), nil
}

// Kernel fetches the release tag into dir, emptied first (Fetch), and says its kernel's version and
// where its sources list is: what spin-machine-dev cves judges CVEs against. The tarball and not a
// file of its own, because the sources list is in what a release signs already.
func Kernel(ctx context.Context, check sigcheck.Checker, tag, dir string) (version, sources string, err error) {
	if err := os.RemoveAll(dir); err != nil {
		return "", "", fmt.Errorf("emptying %s: %w", dir, err)
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return "", "", fmt.Errorf("making %s: %w", dir, err)
	}
	share, err := Fetch(ctx, check, tag, dir)
	if err != nil {
		return "", "", err
	}
	sources = filepath.Join(share, "kernel", "sources")
	if _, err := os.Stat(sources); err != nil {
		return "", "", fmt.Errorf("%s carries no kernel/sources: cves reads releases from the one after kernel/Dockerfile wrote it: %w", tag, err)
	}
	env, err := os.ReadFile(filepath.Join(share, "machine.env"))
	if err != nil {
		return "", "", fmt.Errorf("reading %s's manifest: %w", tag, err)
	}
	return ParseEnv(string(env))["kernel_version"], sources, nil
}

// QEMU fetches the release tag into dir, emptied first (Fetch), and says its QEMU's version and
// where its sources list is: what spin-machine-dev qemu-cves judges CVEs against.
func QEMU(ctx context.Context, check sigcheck.Checker, tag, dir string) (version, sources string, err error) {
	if err := os.RemoveAll(dir); err != nil {
		return "", "", fmt.Errorf("emptying %s: %w", dir, err)
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return "", "", fmt.Errorf("making %s: %w", dir, err)
	}
	share, err := Fetch(ctx, check, tag, dir)
	if err != nil {
		return "", "", err
	}
	sources = filepath.Join(share, "qemu", "sources")
	if _, err := os.Stat(sources); err != nil {
		return "", "", fmt.Errorf("%s carries no qemu/sources: qemu-cves reads releases from the one after qemu/Dockerfile wrote it: %w", tag, err)
	}
	env, err := os.ReadFile(filepath.Join(share, "machine.env"))
	if err != nil {
		return "", "", fmt.Errorf("reading %s's manifest: %w", tag, err)
	}
	version = ParseEnv(string(env))["qemu_version"]
	if version == "" {
		return "", "", fmt.Errorf("%s's manifest names no qemu_version", tag)
	}
	return version, sources, nil
}
