// SPDX-License-Identifier: Apache-2.0

package main

import (
	"bytes"
	"context"
	"crypto/sha512"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/spf13/cobra"
	"github.com/spin-stack/go-tools/attestgate"
	"github.com/spin-stack/go-tools/provenance"
	"github.com/spin-stack/go-tools/sign"

	"github.com/spin-stack/machine/internal/build"
	"github.com/spin-stack/machine/internal/modsign"
	"github.com/spin-stack/machine/internal/release"
	"github.com/spin-stack/machine/machine"
)

func releaseCmd() *cobra.Command {
	var f buildFlags
	var version string
	c := &cobra.Command{
		Use:   "release",
		Short: "Build everything that is missing or stale and pack one versioned tarball, refusing one with anything missing",
		Long: `Build every part (as build does), the kernel's modules signed with spin-stack/ci's KMS key before
the image installs them, then pack them into _output/release: one tarball, one
version - QEMU and its firmware, the kernel, the base image, the tools that make and read its
filesystem and spin-machine, which boots them by hand - with LICENSE, NOTICE, every patch each part was built with, machine.env (the
manifest: versions and checksums), SOURCES (where every part came from) and a CycloneDX SBOM,
inside the tarball and beside it.

A release missing a piece is worse than none: it installs, and what it left out fails somewhere
else. So every file is required, and a patch directory ships whole, never as a list.

--version names it; by default it is git describe's.`,
		Args: cobra.NoArgs,
		RunE: func(c *cobra.Command, _ []string) error {
			w, err := open()
			if err != nil {
				return err
			}
			o := f.options(c, w)
			kernel, _ := build.Plan([]string{"kernel"}) // a part Parts has, which needs none
			if _, err := build.Make(c.Context(), o, kernel); err != nil {
				return couldNot(err)
			}
			n, err := signModules(c.Context(), w, openModuleKey)
			if err != nil {
				return couldNot(err)
			}
			say(c, "kernel modules: %d signed with %s", n, modsign.Key)
			if _, err := build.Make(c.Context(), o, build.Parts); err != nil {
				return couldNot(err)
			}
			if err := build.Tools(c.Context(), o); err != nil {
				return couldNot(fmt.Errorf("building spin-machine: %w", err))
			}
			packed, err := pack(c.Context(), c, w, version)
			if err != nil {
				return couldNot(err)
			}
			say(c, "✓ %s", packed.Tarball)
			return emit(c.OutOrStdout(), packed)
		},
	}
	f.register(c)
	c.Flags().StringVar(&version, "version", "", "the release's version (default: git describe --tags --always --dirty)")
	c.AddCommand(releasePackCmd(), releaseAlpineLicensesCmd(), releaseVersionCmd(), releaseNotesCmd(), releaseProvenanceCmd(), releaseResignCmd(), releaseShirudoTestedCmd(), releaseSignCmd(), releaseTagCmd(), releaseTraceableKernelCmd(), releaseUploadCmd())
	return c
}

func releasePackCmd() *cobra.Command {
	var version string
	c := &cobra.Command{
		Use:    "pack",
		Short:  "Pack what _output holds as the release, building nothing",
		Hidden: true,
		Long: `Pack what _output holds into _output/release, as release does after it builds - for a tree built
by other means, or packed again. Refuses a tree with anything missing, as release does.`,
		Args: cobra.NoArgs,
		RunE: func(c *cobra.Command, _ []string) error {
			w, err := open()
			if err != nil {
				return err
			}
			packed, err := pack(c.Context(), c, w, version)
			if err != nil {
				return couldNot(err)
			}
			say(c, "✓ %s", packed.Tarball)
			return emit(c.OutOrStdout(), packed)
		},
	}
	c.Flags().StringVar(&version, "version", "", "the release's version (default: git describe --tags --always --dirty)")
	return c
}

func releaseAlpineLicensesCmd() *cobra.Command {
	return &cobra.Command{
		Use:    "alpine-licenses DB...",
		Short:  "Find the licence text of each Alpine package the named apk databases link, as release does",
		Hidden: true,
		Long: `Read each named apk database under _output/sbom (qemu.apk, e2fsprogs.apk) and find the licence
text of every Alpine package a static binary links from it, as release does for alpine-licenses.txt,
writing nothing. Each part's build in parts.yml runs it on its own database, so a builder whose
source yields no text fails in the pull request that changed it, not at the next release (#835).`,
		Args:      cobra.MinimumNArgs(1),
		ValidArgs: release.AlpineDatabases(),
		RunE: func(c *cobra.Command, dbs []string) error {
			w, err := open()
			if err != nil {
				return err
			}
			if _, err := release.AlpineLicenses(c.Context(), release.Options{Out: w.out, Pins: w.pins, Alpine: alpineSources(w)}, dbs); err != nil {
				return exitError{code: 1, err: err}
			}
			say(c, "✓ alpine licences: %s", strings.Join(dbs, ", "))
			return nil
		},
	}
}

// alpineSources keeps the Alpine sources in the checkout's cache, between packs.
func alpineSources(w workspace) release.AlpineSources {
	return release.AlpineSources{Cache: filepath.Join(w.root, ".cache", "alpine-sources")}
}

// pack packs what _output holds as the release version.
func pack(ctx context.Context, c *cobra.Command, w workspace, version string) (release.Packed, error) {
	if version == "" {
		version = git(ctx, w.root, "describe", "--tags", "--always", "--dirty")
		if version == "" {
			version = "dev"
		}
	}
	commit := git(ctx, w.root, "rev-parse", "HEAD")
	if commit == "" {
		commit = "unknown"
	}
	epoch, err := sourceDateEpoch(ctx, w.root)
	if err != nil {
		return release.Packed{}, err
	}
	return release.Pack(ctx, release.Options{
		Root: w.root, Out: w.out, Version: version, Pins: w.pins, Commit: commit, Epoch: epoch, Now: time.Now(),
		Alpine: alpineSources(w),
		Stderr: c.ErrOrStderr(),
	})
}

// sourceDateEpoch is SOURCE_DATE_EPOCH, or the commit's time: the SBOM's clock, so a release
// built twice from one commit carries the same bytes.
func sourceDateEpoch(ctx context.Context, root string) (time.Time, error) {
	s := os.Getenv("SOURCE_DATE_EPOCH")
	if s == "" {
		s = git(ctx, root, "log", "-1", "--format=%ct")
	}
	if s == "" {
		return time.Unix(0, 0), nil
	}
	sec, err := strconv.ParseInt(s, 10, 64)
	if err != nil {
		return time.Time{}, fmt.Errorf("SOURCE_DATE_EPOCH %q is not a number of seconds", s)
	}
	return time.Unix(sec, 0), nil
}

// git is what git prints in root, trimmed; nothing when it fails.
func git(ctx context.Context, root string, args ...string) string {
	cmd := exec.CommandContext(ctx, "git", args...)
	cmd.Dir = root
	out, err := cmd.Output()
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(out))
}

// gh is what the GitHub CLI prints; it reads its token and repository from the environment.
func gh(ctx context.Context, args ...string) (string, error) {
	cmd := exec.CommandContext(ctx, "gh", args...)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		return "", fmt.Errorf("gh %s: %w: %s", strings.Join(args[:min(len(args), 2)], " "), err, bytes.TrimSpace(stderr.Bytes()))
	}
	return strings.TrimSpace(string(out)), nil
}

func releaseTraceableKernelCmd() *cobra.Command {
	var f buildFlags
	var version string
	c := &cobra.Command{
		Use:    "traceable-kernel --version <version>",
		Short:  "Build the lab's traceable kernel of a release into _output/release, beside it and never in it",
		Hidden: true,
		Long: `Build the release's kernel with lockdown forced to none instead of integrity, from the same
source and config, into _output/traceable, and hold its config to the series' committed one
(kernel/config-<series>-<arch>): that one option swapped and every other as the release has it.
The release kernel is not built: its build fails unless olddefconfig leaves the committed file
exactly as it is, so that file is the release kernel's config. The vmlinux, which build verified
as it verifies the release's (both Xen notes and a filled .data.reloc), is put in _output/release
as the release's traceable kernel, to be signed and published beside the release for the lab's
ledger, which reads a scheduler trace that lockdown takes away (kernel/README.md), and boots it
through PVH as the release boots its own (#697). It enters no tarball and nothing spin boots.`,
		Args: cobra.NoArgs,
		RunE: func(c *cobra.Command, _ []string) error {
			w, err := open()
			if err != nil {
				return err
			}
			if version == "" {
				return couldNot(errors.New("--version names the release whose traceable kernel this is"))
			}
			kernel, err := build.Plan([]string{"kernel"})
			if err != nil {
				return couldNot(err)
			}
			series, err := build.KernelSeries(w.pins)
			if err != nil {
				return couldNot(err)
			}
			t := f.options(c, w)
			t.Out, t.Traceable = filepath.Join(w.out, "traceable"), true
			if _, err := build.Make(c.Context(), t, kernel); err != nil {
				return couldNot(err)
			}
			committed := filepath.Join(w.root, "kernel", "config-"+series+"-"+build.Arch)
			if err := build.TraceableConfig(committed, filepath.Join(t.Out, "kernel", "kernel-config")); err != nil {
				return couldNot(err)
			}
			to := filepath.Join(w.out, "release", release.TraceableVmlinux(version))
			if err := os.MkdirAll(filepath.Dir(to), 0o755); err != nil {
				return couldNot(fmt.Errorf("making %s: %w", filepath.Dir(to), err))
			}
			if err := copyFile(filepath.Join(t.Out, "kernel", "vmlinux"), to); err != nil {
				return couldNot(err)
			}
			say(c, "✓ %s", to)
			return nil
		},
	}
	f.register(c)
	c.Flags().StringVar(&version, "version", "", "the release's version")
	return c
}

func releaseShirudoTestedCmd() *cobra.Command {
	return &cobra.Command{
		Use:    "shirudo-tested",
		Short:  "Refuse a shirudo pin whose long tests have not passed",
		Hidden: true,
		Long: `Ask GitHub whether the fork's long tests - the CI suite, with its VM tiers, and the proofs -
passed on the commit versions.yaml pins shirudo at. The fork runs them on each spinbox it publishes
and not on its pull requests, so a pin can be ahead of them or name a spinbox that failed. Exits 1
when they have not passed. Needs gh.`,
		Args: cobra.NoArgs,
		RunE: func(c *cobra.Command, _ []string) error {
			w, err := open()
			if err != nil {
				return err
			}
			pin, err := w.pins.Get("shirudo")
			if err != nil {
				return couldNot(err)
			}
			// By the app too: a check of that name from anything but the fork's workflows is not it.
			said, err := gh(c.Context(), "api", "--method", "GET", "repos/spin-stack/shirudo/commits/"+pin.Pin+"/check-runs",
				"-f", "check_name=spinbox tested", "-f", "filter=all",
				"--jq", `.check_runs[] | select(.app.slug == "github-actions") | .conclusion // .status`)
			if err != nil {
				return couldNot(err)
			}
			if !slices.Contains(strings.Fields(said), "success") {
				if said == "" {
					said = "never-run"
				}
				return exitError{code: 1, err: fmt.Errorf("shirudo %s has not passed the fork's long tests (%s): see https://github.com/spin-stack/shirudo/commit/%s/checks, and release once they pass or the pin is one that did",
					pin.Pin, strings.Join(strings.Fields(said), ", "), pin.Pin)}
			}
			say(c, "✓ shirudo %s passed the fork's long tests", pin.Pin)
			return nil
		},
	}
}

func releaseUploadCmd() *cobra.Command {
	var version string
	c := &cobra.Command{
		Use:    "upload --version <version>",
		Short:  "Add every file of _output/release to the published release",
		Hidden: true,
		Long: `Add every file of _output/release to the release --version, published already: release.yml's
traceable job publishes the release's traceable kernel and its bundles this way, after the release
itself. A file the release has already is refused, as gh release upload refuses it. Needs gh.`,
		Args: cobra.NoArgs,
		RunE: func(c *cobra.Command, _ []string) error {
			w, err := open()
			if err != nil {
				return err
			}
			if version == "" {
				return couldNot(errors.New("--version names the release the files are added to"))
			}
			files, err := filepath.Glob(filepath.Join(w.out, "release", "*"))
			if err != nil || len(files) == 0 {
				return couldNot(fmt.Errorf("nothing in %s to add to release %s (%v)", filepath.Join(w.out, "release"), version, err))
			}
			if _, err := gh(c.Context(), append([]string{"release", "upload", version}, files...)...); err != nil {
				return exitError{code: 1, err: err}
			}
			return nil
		},
	}
	c.Flags().StringVar(&version, "version", "", "the release's version")
	return c
}

func releaseVersionCmd() *cobra.Command {
	var given string
	c := &cobra.Command{
		Use:    "version",
		Short:  "Say the version a release is: the one given, or the next of today's",
		Hidden: true,
		Long: `Say the version a release is: --given, or a new one for today counted from the tags today
already has (vYYYYMMDD.NN, two digits so that .02 sorts after .01 and both before the next day's,
as strings, everywhere). Written to the step's outputs as version=. Needs every tag: a shallow
clone counts none and hands out .01 twice.`,
		Args: cobra.NoArgs,
		RunE: func(c *cobra.Command, _ []string) error {
			root, err := repo()
			if err != nil {
				return err
			}
			tags := strings.Fields(git(c.Context(), root, "tag", "-l", "v*"))
			version, origin, err := release.Version(given, tags, time.Now())
			if err != nil {
				return exitError{code: 2, err: err}
			}
			say(c, "Releasing %s — %s", version, origin)
			_, _ = fmt.Fprintln(c.OutOrStdout(), version)
			return output("version", version)
		},
	}
	c.Flags().StringVar(&given, "given", "", "the version the caller asked for")
	return c
}

func releaseNotesCmd() *cobra.Command {
	var version string
	c := &cobra.Command{
		Use:    "notes --version <version>",
		Short:  "Write the release's notes: what changed since the one before",
		Hidden: true,
		Long: `Write the notes of the release packed in _output/release: what reached the machine since the
newest release before it (the commits by part, the pins, the kernel options, the patches), whether
the QEMU shipped offers a newer machine type, and its machine.env. Which releases' checkpoints
resume on it is lab compat's to say, in the release's compat job. On stdout, and as notes= on the
step's outputs. Needs gh.`,
		Args: cobra.NoArgs,
		RunE: func(c *cobra.Command, _ []string) error {
			w, err := open()
			if err != nil {
				return err
			}
			if version == "" {
				return couldNot(errors.New("--version names the release whose notes these are"))
			}
			notes, err := notesOf(c.Context(), w, version)
			if err != nil {
				return couldNot(err)
			}
			_, _ = fmt.Fprint(c.OutOrStdout(), notes)
			return output("notes", notes)
		},
	}
	c.Flags().StringVar(&version, "version", "", "the release's version")
	return c
}

// notesOf is the notes of the release version packed in w.out.
func notesOf(ctx context.Context, w workspace, version string) (string, error) {
	share := filepath.Join(w.out, "release", release.Name(version), "usr", "share", "spin-stack")
	raw, err := os.ReadFile(filepath.Join(share, "machine.env"))
	if err != nil {
		return "", fmt.Errorf("reading the release's manifest: %w", err)
	}
	// The newest published release that is not this one, so a re-run of a version that already
	// published compares against its predecessor, and not withdrawn (releases withdraw): what
	// changed is said against what a consumer has, and none has a withdrawn release. A listing
	// that fails fails: read as "no releases", it would announce a first release that is not one.
	listed, err := gh(ctx, "release", "list", "--exclude-pre-releases", "--limit", "30", "--json", "tagName", "-q", ".[].tagName")
	if err != nil {
		return "", err
	}
	previous := ""
	for _, t := range strings.Fields(listed) {
		if t != version {
			previous = t
			break
		}
	}
	notes := "The first release: nothing before it to say what changed against.\n"
	if previous != "" {
		if notes, err = release.Changes(w.root, previous); err != nil {
			return "", fmt.Errorf("what changed since %s: %w", previous, err)
		}
	}
	// Whether the QEMU shipped offers a machine type newer than the one every checkpoint is saved
	// on: said, never acted on (machine.Type).
	r, err := machine.OpenRelease(share)
	if err != nil {
		return "", err
	}
	s, err := r.Spec("")
	if err != nil {
		return "", err
	}
	offer, err := build.MachineType(s.QEMU)
	if err != nil {
		return "", err
	}
	if offer != "" {
		notes += "\n" + offer + "\n"
	}
	return notes + "\nThe machine as it stood on this date.\n\n```\n" + string(raw) + "```\n", nil
}

func releaseProvenanceCmd() *cobra.Command {
	var version string
	c := &cobra.Command{
		Use:    "provenance --version <version>",
		Short:  "Write who built the release and from what, as SLSA provenance, to _output/provenance.json",
		Hidden: true,
		Long: `Write who built the release and from what - this workflow at this commit, every pin in
versions.yaml - as SLSA provenance in _output/provenance.json. It refuses an environment that is
not a GitHub Actions run: provenance with no builder in it says nothing.`,
		Args: cobra.NoArgs,
		RunE: func(c *cobra.Command, _ []string) error {
			w, err := open()
			if err != nil {
				return err
			}
			p, err := provenance.Build(os.Getenv, version, w.pins, nil)
			if err != nil {
				return couldNot(err)
			}
			b, err := p.JSON()
			if err != nil {
				return couldNot(err)
			}
			if err := os.MkdirAll(w.out, 0o755); err != nil {
				return couldNot(err)
			}
			if err := os.WriteFile(filepath.Join(w.out, "provenance.json"), b, 0o644); err != nil { //nolint:gosec // published beside its files
				return couldNot(fmt.Errorf("writing the provenance: %w", err))
			}
			return nil
		},
	}
	c.Flags().StringVar(&version, "version", "", "the release's version")
	return c
}

func releaseSignCmd() *cobra.Command {
	var identity string
	c := &cobra.Command{
		Use:    "sign --identity <workflow@ref>",
		Short:  "Sign and attest every file of _output/release, and check each bundle against the identity",
		Hidden: true,
		Long: `Sign and attest, with go-tools' sign, every file of _output/release as --identity - the workflow
at its ref - and check each bundle against it with go-tools' sigcheck: a bundle nothing verifies is
a step that can quietly stop working. Each file gets a signature and the provenance; the tarball
also its SBOM. Every key is ECDSA P-384 and every attestation's subject the file's SHA-384. Then
nothing in the directory may lack an attestation (attestgate). Needs a GitHub Actions job with
id-token: write.`,
		Args: cobra.NoArgs,
		RunE: func(c *cobra.Command, _ []string) error {
			w, err := open()
			if err != nil {
				return err
			}
			workflow, ref, err := workflowAt(identity)
			if err != nil {
				return err
			}
			predicate, err := os.ReadFile(filepath.Join(w.out, "provenance.json"))
			if err != nil {
				return couldNot(fmt.Errorf("reading the provenance: %w", err))
			}
			return signRelease(c.Context(), filepath.Join(w.out, "release"), predicate, workflow, ref)
		},
	}
	c.Flags().StringVar(&identity, "identity", "", "the certificate identity: the workflow at its ref")
	return c
}

// workflowAt is --identity split into the workflow and the ref it names.
func workflowAt(identity string) (workflow, ref string, err error) {
	workflow, ref, ok := strings.Cut(identity, "@")
	if !ok || workflow == "" || ref == "" {
		return "", "", couldNot(fmt.Errorf("--identity %q names no workflow at its ref (workflow@ref): every bundle is checked against it", identity))
	}
	return workflow, ref, nil
}

func releaseResignCmd() *cobra.Command {
	var version, identity string
	c := &cobra.Command{
		Use:    "resign --version <version> --identity <workflow@ref>",
		Short:  "Sign a published release's files again as --identity, and replace its bundles",
		Hidden: true,
		Long: `Download every file release --version published into _output/release, hold each to the bundle
published with it, as signed by release.yml on main, and sign and attest each again as release sign
does - with the provenance the release was attested with, read back from its tarball's provenance
bundle, held to the tarball and release.yml too, and the tarball's SBOM - and replace the release's
bundles with the new ones. A file or a provenance with no such bundle, and nothing is signed. Its
files stay as they are. For a release whose signatures are not P-384
(spin-stack/spin#2318), which nothing that fetches a release takes. Needs gh and a GitHub Actions
job with id-token: write.`,
		Args: cobra.NoArgs,
		RunE: func(c *cobra.Command, _ []string) error {
			w, err := open()
			if err != nil {
				return err
			}
			workflow, ref, err := workflowAt(identity)
			if err != nil {
				return err
			}
			if version == "" {
				return couldNot(errors.New("--version names the release to sign again"))
			}
			return resign(c.Context(), w, version, workflow, ref)
		},
	}
	c.Flags().StringVar(&version, "version", "", "the published release")
	c.Flags().StringVar(&identity, "identity", "", "the certificate identity: the workflow at its ref")
	return c
}

// resign signs release version's published files again into w.out/release and replaces its
// bundles with the new ones. Whoever can write a release can replace its files, so each is signed
// only once the bundle published with it, and the provenance published with the tarball, are
// release.yml's: one that is not, and nothing is signed.
func resign(ctx context.Context, w workspace, version, workflow, ref string) error {
	dir := filepath.Join(w.out, "release")
	if err := os.RemoveAll(dir); err != nil {
		return couldNot(err)
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return couldNot(err)
	}
	assets, err := release.Assets(ctx, version)
	if err != nil {
		return couldNot(err)
	}
	for _, a := range assets {
		if strings.HasSuffix(a, attestgate.BundleSuffix) {
			continue
		}
		if _, err := release.Signed(ctx, w.pins, version, dir, a); err != nil {
			return couldNot(err)
		}
	}
	// Read, then written over by the tarball's new attestation, which has its name.
	predicate, err := release.Provenance(ctx, w.pins, version, dir, release.Name(version)+".tar.gz")
	if err != nil {
		return couldNot(err)
	}
	if err := signRelease(ctx, dir, predicate, workflow, ref); err != nil {
		return err
	}
	bundles, _ := filepath.Glob(filepath.Join(dir, "*"+attestgate.BundleSuffix))
	if _, err := gh(ctx, append([]string{"release", "upload", version, "-R", release.Repo, "--clobber"}, bundles...)...); err != nil {
		return exitError{code: 1, err: err}
	}
	return nil
}

// signer makes a release's bundles, each beside its file: what go-tools' sign.Sigstore does.
type signer interface {
	File(ctx context.Context, path string) (string, error)
	AttestFile(ctx context.Context, path string, p sign.Predicate, predicate []byte) (string, error)
}

// sigstore is Sigstore's public instance, signing as the GitHub Actions job this runs in.
var sigstore = func() (signer, error) {
	token, err := sign.GitHub(os.Getenv)
	if err != nil {
		return nil, err
	}
	return sign.PublicGood(token)
}

// signedBy is what every bundle release sign makes is held to: workflow at ref.
var signedBy = release.SignedBy

// signRelease signs and attests every published file of dir, its provenance predicate, checking each
// bundle as it goes.
func signRelease(ctx context.Context, dir string, predicate []byte, workflow, ref string) error {
	policy := signedBy(workflow, ref)
	s, err := sigstore()
	if err != nil {
		return couldNot(err)
	}
	// checked holds the bundle a step made to the identity, over the SHA-384 of the file it is of.
	checked := func(step, bundle string, err error, sum [sha512.Size384]byte) error {
		if err != nil {
			return exitError{code: 1, err: fmt.Errorf("%s: %w", step, err)}
		}
		raw, err := os.ReadFile(bundle) //nolint:gosec // the bundle sign just wrote
		if err != nil {
			return couldNot(err)
		}
		if err := policy.Check(raw, sum); err != nil {
			return exitError{code: 1, err: fmt.Errorf("%s: %s: %w", step, filepath.Base(bundle), err)}
		}
		return nil
	}
	var files []string
	for _, g := range []string{"*.tar.gz", "*.tar.gz.sha256", "machine.env", "*.cdx.json", release.TraceableVmlinux("*")} {
		found, _ := filepath.Glob(filepath.Join(dir, g))
		files = append(files, found...)
	}
	sums := map[string][sha512.Size384]byte{}
	for _, f := range files {
		sum, err := release.FileSHA384(f)
		if err != nil {
			return couldNot(err)
		}
		sums[f] = sum
		bundle, err := s.File(ctx, f)
		if err := checked("sign blob", bundle, err, sum); err != nil {
			return err
		}
		bundle, err = s.AttestFile(ctx, f, sign.Provenance, predicate)
		if err := checked("sign attest -type slsaprovenance1", bundle, err, sum); err != nil {
			return err
		}
	}
	// The tarball's SBOM, attested over it: what it is made of, by the workflow that built it.
	tarballs, _ := filepath.Glob(filepath.Join(dir, "*.tar.gz"))
	for _, f := range tarballs {
		bom, err := os.ReadFile(strings.TrimSuffix(f, ".tar.gz") + ".cdx.json") //nolint:gosec // the SBOM pack wrote beside its tarball
		if err != nil {
			return couldNot(err)
		}
		bundle, err := s.AttestFile(ctx, f, sign.SBOM, bom)
		if err := checked("sign attest -type cyclonedx", bundle, err, sums[f]); err != nil {
			return err
		}
	}
	for _, g := range []struct{ require, except []string }{
		{[]string{"provenance"}, nil},
		{[]string{"cdx"}, []string{"*.sha256", "machine.env", "*.cdx.json", release.TraceableVmlinux("*")}},
	} {
		missing, err := attestgate.Files(dir, g.require, g.except)
		if err != nil {
			return couldNot(err)
		}
		if len(missing) > 0 {
			return exitError{code: 1, err: fmt.Errorf("not attested: %s", strings.Join(missing, ", "))}
		}
	}
	return nil
}

func releaseTagCmd() *cobra.Command {
	var version string
	c := &cobra.Command{
		Use:    "tag --version <version>",
		Short:  "Tag this commit as the release's version on GitHub; a version tagged already is refused",
		Hidden: true,
		Long: `Tag this commit as --version on GitHub, through the API and not git push: GitHub refuses a pushed
ref from GITHUB_TOKEN when the commits under it change .github/workflows/, a permission that token
cannot hold (v20261119.01). Creating the ref is contents: write, which the release has, and
creating one that exists fails, so a version is tagged once. Needs gh and GITHUB_REPOSITORY.`,
		Args: cobra.NoArgs,
		RunE: func(c *cobra.Command, _ []string) error {
			root, err := repo()
			if err != nil {
				return err
			}
			if version == "" || os.Getenv("GITHUB_REPOSITORY") == "" {
				return couldNot(errors.New("--version and GITHUB_REPOSITORY say what to tag where"))
			}
			commit := git(c.Context(), root, "rev-parse", "HEAD")
			if _, err := gh(c.Context(), "api", "repos/"+os.Getenv("GITHUB_REPOSITORY")+"/git/refs",
				"-f", "ref=refs/tags/"+version, "-f", "sha="+commit, "--jq", ".ref"); err != nil {
				return exitError{code: 1, err: err}
			}
			return command(c.Context(), c, root, "git", "fetch", "--quiet", "origin", "refs/tags/"+version+":refs/tags/"+version)
		},
	}
	c.Flags().StringVar(&version, "version", "", "the release's version")
	return c
}
