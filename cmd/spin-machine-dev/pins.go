// SPDX-License-Identifier: Apache-2.0

package main

import (
	"cmp"
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/spf13/cobra"

	"github.com/spin-stack/go-tools/versions"

	"github.com/spin-stack/machine/internal/build"
)

func outdatedCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "outdated",
		Short: "Say which of versions.yaml's pins are behind their upstream (exits 1 when any is)",
		Args:  cobra.NoArgs,
		RunE: func(c *cobra.Command, _ []string) error {
			root, err := repo()
			if err != nil {
				return err
			}
			return versionsTool(c.Context(), c, root, "check")
		},
	}
}

// bumpedBy is this command as the entries it checks more than versions does name it in bump:
// (qemu, shirudo). go-tools' common bump is refused for those, and this one says -by that it is
// the command they name.
const bumpedBy = "spin-machine-dev bump"

func bumpCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "bump <entry> [version]",
		Short: "Pin one entry of versions.yaml at a version, the newest by default",
		Long: `Pin one entry of versions.yaml at a version, the newest by default. Nothing is built: the entry's
note says what the bump is checked with.

A QEMU bump keeps the machine type (machine.Type), and prints what QEMU's newer types change
against it - hw_compat_X_Y and pc_compat_X_Y, from the source of the version just pinned, checked
against its sha256 - for the bump's pull request.

A shirudo bump compares shirudo's kernel patches at the commit just pinned with the ones
kernel/patches carries from it, by Subject, and fails naming each carried patch upstream rewrote
or dropped, and each upstream patch neither carried nor declined (internal/build/shirudo.go).`,
		Args: cobra.RangeArgs(1, 2),
		RunE: func(c *cobra.Command, args []string) error {
			root, err := repo()
			if err != nil {
				return err
			}
			if err := versionsTool(c.Context(), c, root, append([]string{"bump", "-by", bumpedBy}, args...)...); err != nil {
				return err
			}
			if args[0] != "qemu" && args[0] != "shirudo" {
				return nil
			}
			w, err := open()
			if err != nil {
				return err
			}
			var out string
			if args[0] == "qemu" {
				out, err = build.QEMUCompat(c.Context(), w.pins)
			} else {
				out, err = build.ShirudoPatches(c.Context(), root, w.pins)
			}
			if out != "" {
				_, _ = fmt.Fprintln(c.OutOrStdout(), out)
			}
			if err != nil {
				return couldNot(err)
			}
			return nil
		},
	}
}

func refreshCmd() *cobra.Command {
	c := &cobra.Command{
		Use:    "refresh kernel|systemd|openssh|shirudo|builders",
		Short:  "Propose what upstream moved as a pull request: the kernel's series, the systemd and openssh sources, shirudo, the builders",
		Hidden: true,
		Long: `Propose, as a pull request, what upstream moved since the pin:

  kernel   the newest release of the kernel's series, and never past it (versions.yaml's note);
           most of what a stable release fixes is fixed before it is called a CVE
  systemd  the systemd source package the archive publishes now; parts.yml's image build on the
           pull request applies every patch in image/systemd, none included, to it without fuzz,
           as for openssh
  openssh  the openssh source package the archive publishes now; parts.yml's image build on the
           pull request applies every patch in image/openssh to it without fuzz, and fails there
           when one no longer applies
  shirudo  the commit the fork's spinbox branch is at now, with bump's comparison of the kernel
           patches. The pull request merges itself once its checks pass, compat's upgrade of a
           shirudo machine among them; where a patch moved it waits for a person, and this fails
  builders QEMU's and e2fsprogs' builder images (builder/Dockerfile) made again from each apk.list
           on the pinned Alpine, published, and pinned, when a package in them moved; the
           pull request lists the packages that did. Run on a branch other than main, it
           commits the pins to that branch instead: how a changed apk.list gets its builder.
           Needs docker, logged in to ghcr.io with packages: write

Each branch is named for what it proposes, so a set proposed once is not proposed again, closed or
not: a person who closed it said no to it; a newer one closes the one it supersedes. Nothing is
proposed when the pins are current. refresh.yml runs it as the release app: kernel, systemd and
openssh every day, shirudo when its fork moves, builders every week.`,
		ValidArgs: []string{"kernel", "systemd", "openssh", "shirudo", "builders"},
		Args:      cobra.MatchAll(cobra.ExactArgs(1), cobra.OnlyValidArgs),
		RunE: func(c *cobra.Command, args []string) error {
			w, err := open()
			if err != nil {
				return err
			}
			switch args[0] {
			case "kernel":
				return versionsTool(c.Context(), c, w.root, "refresh", "-propose", "-label", "kernel", "kernel")
			case "systemd":
				return versionsTool(c.Context(), c, w.root, "refresh", "-propose", "-label", "systemd", "systemd-source")
			case "openssh":
				return versionsTool(c.Context(), c, w.root, "refresh", "-propose", "-label", "openssh", "openssh-source")
			case "shirudo":
				return proposeShirudo(c.Context(), c, w)
			}
			return proposeBuilders(c.Context(), c, w)
		},
	}
	return c
}

// buildersBody is the builders' pull request's body, before the packages that moved.
const buildersBody = `QEMU's and e2fsprogs' builder images made again from each apk.list on the pinned Alpine, proposed
by refresh.yml (spin-machine-dev refresh builders). Nothing forces it: a pinned builder keeps its
packages after Alpine's mirror drops them, so this is taken when its fixes are wanted. parts.yml
compiles on it here; boot:compat after merge says checkpoints resume on the new QEMU.
`

// proposeBuilders makes each builder again and, for the ones whose packages moved, publishes it and
// pins it: as a pull request from main, or as a commit on any other branch.
func proposeBuilders(ctx context.Context, c *cobra.Command, w workspace) error {
	o := build.Options{Root: w.root, Pins: w.pins, Stdout: c.ErrOrStderr(), Stderr: c.ErrOrStderr()}
	moved, current, err := build.MovedBuilders(ctx, o)
	if err != nil {
		return couldNot(err)
	}
	for _, b := range current {
		say(c, "%s is current (%s)", build.BuilderEntry(b.Part), b.Tag)
	}
	var tags []string
	for _, b := range moved {
		tags = append(tags, b.Tag)
	}
	if len(moved) == 0 {
		say(c, "the builders are current")
		return summary("the builders are current\n")
	}
	branch := cmp.Or(os.Getenv("GITHUB_REF_NAME"), git(ctx, w.root, "branch", "--show-current"))
	onMain := branch == "main"
	if onMain {
		branch = "refresh/builders-" + strings.Join(tags, "-")
		if proposedAlready(c, w.root, branch) {
			return nil
		}
	}
	file, pinned, err := build.PinBuilders(ctx, o, moved)
	if err != nil {
		return couldNot(err)
	}
	body := buildersBody
	for _, p := range pinned {
		body += "\n### " + p.Entry + " " + p.Tag + "\n\n" + p.Changes
		say(c, "%s: %s@%s", p.Entry, p.Tag, p.Pin)
	}
	if err := os.WriteFile(filepath.Join(w.root, versions.File), file, 0o644); err != nil { //nolint:gosec // the tree's own file
		return couldNot(fmt.Errorf("writing %s: %w", versions.File, err))
	}
	if err := summary(body); err != nil {
		return couldNot(err)
	}
	title := "builders: QEMU's and e2fsprogs' packages at what Alpine has today"
	if !onMain {
		// A branch's own builder - what its apk.list asks for - committed where it was asked.
		for _, step := range [][]string{
			{"git", "commit", "-q", "-m", title + "\n\n" + body, "--", versions.File},
			{"git", "push", "origin", "HEAD:refs/heads/" + branch},
		} {
			if err := command(ctx, c, w.root, step[0], step[1:]...); err != nil {
				return err
			}
		}
		return nil
	}
	_, err = propose(ctx, c, w.root, "refresh/builders-", branch, title, body)
	return err
}

// proposeShirudo pins shirudo at the commit its branch is at now and proposes it, to merge itself
// once its checks pass. A kernel patch the comparison names is a person's to carry or decline, so
// that proposal is left to one, and the error says which.
func proposeShirudo(ctx context.Context, c *cobra.Command, w workspace) error {
	was, err := w.pins.Get("shirudo")
	if err != nil {
		return couldNot(err)
	}
	if err := versionsTool(ctx, c, w.root, "bump", "-by", bumpedBy, "shirudo"); err != nil {
		return err
	}
	if w, err = open(); err != nil {
		return err
	}
	now, err := w.pins.Get("shirudo")
	if err != nil {
		return couldNot(err)
	}
	if now.Pin == was.Pin {
		say(c, "shirudo is current (%s)", now.Pin)
		return nil
	}
	const prefix = "refresh/shirudo-"
	branch := prefix + now.Pin[:12]
	if proposedAlready(c, w.root, branch) {
		return command(ctx, c, w.root, "git", "checkout", "-q", "--", versions.File)
	}
	patches, moved := build.ShirudoPatches(ctx, w.root, w.pins)
	body := fmt.Sprintf("What spinbox gained: %s/compare/%s...%s\n\nshirudo's kernel patches against the ones carried here:\n\n```\n%s\n```\n",
		strings.TrimSuffix(now.Source, ".git"), was.Pin, now.Pin, strings.TrimSpace(patches))
	if moved != nil {
		body += "\nThis waits for a person:\n\n```\n" + moved.Error() + "\n```\n"
	}
	url, err := propose(ctx, c, w.root, prefix, branch, "versions: shirudo "+now.Pin[:9], body)
	if err != nil {
		return err
	}
	if moved != nil {
		return couldNot(moved)
	}
	if _, err := gh(ctx, "pr", "merge", url, "--auto", "--rebase"); err != nil {
		return couldNot(err)
	}
	return nil
}

// propose commits versions.yaml on branch, opens its pull request and closes the open ones of
// prefix it supersedes. It answers the pull request's URL.
func propose(ctx context.Context, c *cobra.Command, root, prefix, branch, title, body string) (string, error) {
	for _, step := range [][]string{
		{"git", "switch", "-c", branch},
		{"git", "commit", "-q", "-m", title, "--", versions.File},
		{"git", "push", "origin", branch},
	} {
		if err := command(ctx, c, root, step[0], step[1:]...); err != nil {
			return "", err
		}
	}
	url, err := openPR(c, branch, title, body)
	if err != nil {
		return "", err
	}
	open, err := gh(ctx, "pr", "list", "--state", "open", "--json", "number,headRefName", "--jq",
		`.[] | select((.headRefName | startswith("`+prefix+`")) and .headRefName != "`+branch+`") | .number`)
	if err != nil {
		return "", couldNot(err)
	}
	for _, n := range strings.Fields(open) {
		if _, err := gh(ctx, "pr", "close", n, "--delete-branch", "--comment", "Superseded by "+url+"."); err != nil {
			return "", couldNot(err)
		}
	}
	return url, nil
}
