// SPDX-License-Identifier: Apache-2.0

package lab

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"

	"github.com/spin-stack/go-tools/versions"

	"github.com/spin-stack/machine/internal/build"
	"github.com/spin-stack/machine/internal/release"
	"github.com/spin-stack/machine/machine"
)

// from is the tree a spec starts from and how a manifest names it.
func (s Sources) from(from string) (dir, source string, err error) {
	from = cmp.Or(from, "release")
	switch {
	case from == "release" || strings.HasPrefix(from, "release:"):
		tag, err := s.releaseTag(from)
		if err != nil {
			return "", "", err
		}
		dir, err := s.Release(tag)
		if err != nil {
			return "", "", err
		}
		return dir, "release " + tag, s.operator(tag, dir)
	default:
		abs, err := filepath.Abs(from)
		if err != nil {
			return "", "", fmt.Errorf("resolving %s: %w", from, err)
		}
		return abs, abs, nil
	}
}

// releaseTag is the tag "release:TAG" names, or the newest release's for "release".
//
// mutate-lane: TestTheLabTalksToGitHub, with SPIN_LAB_RELEASE set.
func (s Sources) releaseTag(from string) (string, error) {
	if tag := strings.TrimPrefix(from, "release:"); tag != from {
		return tag, nil
	}
	return s.GitHub.LatestRelease()
}

// Release is the unpacked usr/share/spin-stack of the release tag, downloaded and verified the
// first time it is asked for, in Cache/releases/TAG: the cache holds only what passed, and every
// verb that reads a release on a host shares its download.
//
// mutate-lane: TestTheLabTalksToGitHub
func (s Sources) Release(tag string) (string, error) {
	cache := filepath.Join(s.Cache, "releases", tag)
	dir := filepath.Join(cache, release.Name(tag), "usr", "share", "spin-stack")
	if _, err := os.Stat(filepath.Join(dir, partFiles["qemu"])); err == nil {
		return dir, nil
	}
	if err := os.RemoveAll(cache); err != nil {
		return "", fmt.Errorf("clearing %s: %w", cache, err)
	}
	pins, err := versions.Load(filepath.Join(s.Checkout, versions.File))
	if err != nil {
		return "", fmt.Errorf("reading the pins release %s is verified with: %w", tag, err)
	}
	if err := os.MkdirAll(cache, 0o755); err != nil {
		return "", fmt.Errorf("making %s: %w", cache, err)
	}
	return release.Fetch(context.Background(), pins, tag, cache)
}

// operator unpacks release tag's operator half, its second tarball, over the release at dir, the
// first time a tree starts from it, when the release publishes one: a tree of the release makes
// its shirudo machine with it (shirudo.go). A release that ships no guest/shirudo publishes none,
// and a tree of a release without it is refused that machine by name.
//
// mutate-lane: TestTheLabTalksToGitHub
func (s Sources) operator(tag, dir string) error {
	if !fileExists(filepath.Join(dir, build.ShirudoBinary)) || fileExists(filepath.Join(dir, build.ShirudoOperator, "install")) {
		return nil
	}
	published, err := release.Assets(context.Background(), tag)
	if err != nil {
		return err
	}
	if !slices.Contains(published, release.OperatorTarball(tag)) {
		return nil
	}
	pins, err := versions.Load(filepath.Join(s.Checkout, versions.File))
	if err != nil {
		return fmt.Errorf("reading the pins release %s's operator half is verified with: %w", tag, err)
	}
	_, err = release.FetchOperator(context.Background(), pins, tag, filepath.Join(s.Cache, "releases", tag))
	return err
}

// run is the artifacts of workflow run id that match pattern, downloaded the first time.
// mutate-lane: TestTheLabTalksToGitHub
func (s Sources) run(id, pattern string) (string, error) {
	for _, c := range id {
		if c < '0' || c > '9' {
			return "", fmt.Errorf("a run id is a number, not %q", id)
		}
	}
	dir := filepath.Join(s.Cache, "runs", id, strings.Trim(pattern, "*-"))
	if _, err := os.Stat(dir); err == nil {
		return dir, nil
	}
	if err := s.GitHub.DownloadRun(id, pattern, dir+".part"); err != nil {
		return "", err
	}
	if err := os.Rename(dir+".part", dir); err != nil {
		return "", fmt.Errorf("keeping run %s's %s: %w", id, pattern, err)
	}
	return dir, nil
}

// one is the one file under dir whose path ends in suffix.
func one(dir, suffix string) (string, error) {
	var found []string
	err := filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if !d.IsDir() && strings.HasSuffix(p, string(filepath.Separator)+suffix) {
			found = append(found, p)
		}
		return nil
	})
	if err != nil {
		return "", fmt.Errorf("looking for %s under %s: %w", suffix, dir, err)
	}
	if len(found) != 1 {
		return "", fmt.Errorf("want one %s under %s, found %d", suffix, dir, len(found))
	}
	return found[0], nil
}

// traceable is release tag's traceable kernel, downloaded and its signature checked the first time
// it is asked for, in Cache/traceable/TAG: the vmlinux a release publishes from #697 on
// (release.TraceableVmlinux), or the bzImage one published before it (release.TraceableBzImage).
// A release publishes one of the two, so whichever the cache holds is the release's.
//
// mutate-lane: TestTheLabTalksToGitHub, with SPIN_LAB_TRACEABLE set to a release that has one.
func (s Sources) traceable(tag string) (string, error) {
	dir := filepath.Join(s.Cache, "traceable", tag)
	names := []string{release.TraceableVmlinux(tag), release.TraceableBzImage(tag)}
	for _, n := range names {
		if p := filepath.Join(dir, n); fileExists(p) {
			return p, nil
		}
	}
	published, err := release.Assets(context.Background(), tag)
	if err != nil {
		return "", err
	}
	i := slices.IndexFunc(names, func(n string) bool { return slices.Contains(published, n) })
	if i < 0 {
		return "", fmt.Errorf("release %s publishes no traceable kernel, neither %s nor %s (published beside releases from #536 on)", tag, names[0], names[1])
	}
	pins, err := versions.Load(filepath.Join(s.Checkout, versions.File))
	if err != nil {
		return "", fmt.Errorf("reading the pins release %s's traceable kernel is verified with: %w", tag, err)
	}
	if err := os.RemoveAll(dir + ".part"); err != nil {
		return "", fmt.Errorf("clearing %s.part: %w", dir, err)
	}
	if err := os.MkdirAll(dir+".part", 0o755); err != nil {
		return "", fmt.Errorf("making %s.part: %w", dir, err)
	}
	if _, err := release.Signed(context.Background(), pins, tag, dir+".part", names[i]); err != nil {
		return "", fmt.Errorf("release %s's traceable kernel: %w", tag, err)
	}
	if err := os.Rename(dir+".part", dir); err != nil {
		return "", fmt.Errorf("keeping release %s's traceable kernel: %w", tag, err)
	}
	return filepath.Join(dir, names[i]), nil
}

// placeKernel puts the kernel what names into the tree at dir and says where it came from and how
// the machine enters it.
//
// A vmlinux that randomizes itself (machine.PVH) is entered through PVH, as a release's is from
// v20261123.07 on (#645): it is put at kernel/vmlinux and the tree's bzImage is removed, which
// would be another kernel. Otherwise the kernel is a bzImage, entered through its decompressor,
// with the vmlinux beside it when there is one, for what reads symbols. A run's artifact or a
// path given may hold both, and the vmlinux is what the machine boots then (machine.OpenRelease).
// A Kernel run from before 2026-11-19 built neither, and is refused by name.
func (s Sources) placeKernel(what, dir string) (string, error) {
	var bz, vmlinux string
	source := what
	switch {
	case strings.HasPrefix(what, "traceable:"):
		tag := strings.TrimPrefix(what, "traceable:")
		k, err := s.traceable(tag)
		if err != nil {
			return "", err
		}
		bz, vmlinux, source = k, k, "release "+tag+"'s traceable kernel"
	case strings.HasPrefix(what, "run:"):
		id := strings.TrimPrefix(what, "run:")
		d, err := s.run(id, "vmlinux-*")
		if err != nil {
			return "", err
		}
		vmlinux, _ = one(d, "vmlinux")
		if bz, err = one(d, "bzImage"); err != nil && machine.PVH(vmlinux) != nil {
			return "", fmt.Errorf("kernel run %s: %w, and no vmlinux the machine enters through PVH (a run from before 2026-11-19 built neither)", id, err)
		}
		// Its modules, for --edit modules, when the run has them (#736 on).
		if modules := filepath.Join(filepath.Dir(vmlinux), "modules"); vmlinux != "" && fileExists(modules) {
			if out, err := exec.Command("cp", "-a", modules, filepath.Join(dir, "kernel", "modules")).CombinedOutput(); err != nil {
				return "", fmt.Errorf("kernel run %s: copying its modules: %w: %s", id, err, out)
			}
		}
		source = "run " + id
	default:
		bz, vmlinux = what, filepath.Join(filepath.Dir(what), "vmlinux")
		if machine.PVH(what) == nil {
			vmlinux = what
		}
	}
	tree := filepath.Join(dir, "kernel", "vmlinux")
	if machine.PVH(vmlinux) == nil {
		if err := replace(vmlinux, tree, 0o644); err != nil {
			return "", err
		}
		if err := removeIfThere(filepath.Join(dir, "kernel", "bzImage")); err != nil {
			return "", err
		}
		return source + ", a vmlinux entered through PVH", nil
	}
	if err := isBzImage(bz); err != nil {
		return "", err
	}
	if err := replace(bz, filepath.Join(dir, "kernel", "bzImage"), 0o644); err != nil {
		return "", err
	}
	// Without a vmlinux of its own, the release's would be left describing another kernel.
	if err := removeIfThere(tree); err != nil {
		return "", err
	}
	if fileExists(vmlinux) && vmlinux != bz {
		if err := replace(vmlinux, tree, 0o644); err != nil {
			return "", err
		}
	}
	return source + ", a bzImage entered through its decompressor", nil
}

// removeIfThere removes path, and is content when there is nothing to remove.
func removeIfThere(path string) error {
	if err := os.Remove(path); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("removing %s: %w", path, err)
	}
	return nil
}

// shirudoPins are pins with shirudo's at the commit --shirudo what names: "here", the one they pin,
// or "commit:SHA", another commit of the fork. A commit is named whole: shirudo/Dockerfile fetches
// it by its name and checks that what it got is that commit.
func shirudoPins(what string, pins *versions.Versions) (*versions.Versions, error) {
	if what == "here" {
		return pins, nil
	}
	commit, ok := strings.CutPrefix(what, "commit:")
	if !ok {
		return nil, fmt.Errorf("--shirudo is here or commit:SHA, not %q", what)
	}
	e, err := pins.Get("shirudo")
	if err != nil {
		return nil, err
	}
	raw, err := pins.Set("shirudo", e.Version, commit)
	if err != nil {
		return nil, fmt.Errorf("--shirudo %s: a commit is named by its 40 hexadecimal digits: %w", what, err)
	}
	return versions.Parse(raw)
}

// placeShirudo builds guest/shirudo, its operator half and shirudo/ at the commit what names
// (shirudoPins), as a release's are built, and puts them into the tree at dir in place of its release's: the
// tree's shirudo machine is made with them (Tree.makeShirudo). shirudo's BPF objects are compiled
// against the BTF of the kernel they run on, so the build is handed the tree's kernel/vmlinux, after
// --kernel has placed it. It reads main's BuildKit cache and writes none back.
//
// mutate-lane: TestEveryProbeMeasuresATree, with SPIN_LAB_SHIRUDO=1.
func (s Sources) placeShirudo(what, dir string) (string, error) {
	pins, err := versions.Load(filepath.Join(s.Checkout, versions.File))
	if err != nil {
		return "", err
	}
	if pins, err = shirudoPins(what, pins); err != nil {
		return "", err
	}
	e, err := pins.Get("shirudo")
	if err != nil {
		return "", err
	}
	part, err := build.Lookup("shirudo")
	if err != nil {
		return "", err
	}
	out, err := os.MkdirTemp(filepath.Dir(dir), ".shirudo")
	if err != nil {
		return "", fmt.Errorf("making a directory to build shirudo in: %w", err)
	}
	defer func() { _ = os.RemoveAll(out) }()
	vmlinux := filepath.Join(out, "kernel", "vmlinux")
	if err := replace(filepath.Join(dir, "kernel", "vmlinux"), vmlinux, 0o644); err != nil {
		return "", fmt.Errorf("--shirudo builds against the BTF of the tree's kernel/vmlinux: %w", err)
	}
	// The build names the kernel it is made with by the kernel's manifest and its modules: here
	// the tree's, by its sum, and none.
	sum, err := build.FileSHA256(vmlinux)
	if err != nil {
		return "", err
	}
	if err := os.MkdirAll(filepath.Join(out, "kernel", "modules"), 0o755); err != nil {
		return "", fmt.Errorf("making %s: %w", filepath.Join(out, "kernel", "modules"), err)
	}
	if err := build.WriteManifest(out, build.Manifest{Part: "kernel", Inputs: sum, From: "tree " + filepath.Base(dir)}); err != nil {
		return "", err
	}
	o := build.Options{Root: s.Checkout, Out: out, Pins: pins, Registry: true, Stdout: s.Log, Stderr: s.Log}
	if _, err := build.Make(context.Background(), o, []build.Part{part}); err != nil {
		return "", fmt.Errorf("building shirudo %s: %w", e.Pin, err)
	}
	for _, bin := range []string{build.ShirudoBinary, build.ShirudoRuntime} {
		if err := replace(filepath.Join(out, bin), filepath.Join(dir, bin), 0o755); err != nil {
			return "", err
		}
	}
	// The operator half, and shirudo/: the objects and the signing subset a shirudo machine is made
	// with (internal/shirudo), whole, so that none of the release's is left beside them.
	for _, d := range []string{build.ShirudoOperator, filepath.Dir(build.ShirudoSigning)} {
		to := filepath.Join(dir, d)
		if err := os.RemoveAll(to); err != nil {
			return "", fmt.Errorf("removing the release's %s: %w", to, err)
		}
		if b, err := exec.Command("cp", "-a", filepath.Join(out, d), to).CombinedOutput(); err != nil {
			return "", fmt.Errorf("placing shirudo %s's %s: %w: %s", e.Pin, d, err, b)
		}
	}
	// What an installation may sign, as a release records it: spin's control plane makes a spin
	// machine's shirudo bootstrap only from objects that record names.
	if err := release.WriteObjects(dir); err != nil {
		return "", err
	}
	return "built from shirudo " + e.Pin, nil
}

// placeQEMU puts QEMU, swtpm, passt and the firmware beside them - a QEMU run's artifact, or a directory holding
// bin/qemu-system-x86_64 and qemu/ - into the tree at dir.
func (s Sources) placeQEMU(what, dir string) (string, error) {
	root, source := what, what
	if id, ok := strings.CutPrefix(what, "run:"); ok {
		d, err := s.run(id, "qemu-*-linux-amd64")
		if err != nil {
			return "", err
		}
		bin, err := one(d, filepath.Join("bin", "qemu-system-x86_64"))
		if err != nil {
			return "", fmt.Errorf("QEMU run %s: %w", id, err)
		}
		root, source = filepath.Dir(filepath.Dir(bin)), "run "+id
	}
	if err := replace(filepath.Join(root, "bin", "qemu-system-x86_64"), filepath.Join(dir, partFiles["qemu"]), 0o755); err != nil {
		return "", err
	}
	// swtpm and passt are built beside QEMU and come with it; a QEMU from before #719 has neither,
	// and one from before #751 no passt, and its tree keeps none of another build's.
	for _, name := range []string{"swtpm", "passt"} {
		placed := filepath.Join(dir, "bin", name)
		if err := removeIfThere(placed); err != nil {
			return "", err
		}
		if fileExists(filepath.Join(root, "bin", name)) {
			if err := replace(filepath.Join(root, "bin", name), placed, 0o755); err != nil {
				return "", err
			}
		}
	}
	firmware := filepath.Join(dir, "qemu")
	if err := os.RemoveAll(firmware); err != nil {
		return "", fmt.Errorf("removing %s: %w", firmware, err)
	}
	if out, err := exec.Command("cp", "-r", filepath.Join(root, "qemu"), firmware).CombinedOutput(); err != nil {
		return "", fmt.Errorf("copying %s's firmware: %w: %s", root, err, out)
	}
	return source, nil
}

// placeImage puts the base image what names - a parts.yml run's, or a qcow2 - into the tree at dir.
func (s Sources) placeImage(what, dir string) (string, error) {
	image, source := what, what
	if id, ok := strings.CutPrefix(what, "run:"); ok {
		d, err := s.run(id, "rootfs-*")
		if err != nil {
			return "", err
		}
		if image, err = one(d, "rootfs.qcow2"); err != nil {
			return "", fmt.Errorf("image run %s: %w", id, err)
		}
		source = "run " + id
	}
	return source, replace(image, filepath.Join(dir, partFiles["image"]), 0o444)
}

// buildSpinMachine builds this checkout's spin-machine at to, static as a release's is.
func (s Sources) buildSpinMachine(to string) (string, error) {
	if err := os.Remove(to); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return "", fmt.Errorf("removing %s: %w", to, err)
	}
	cmd := exec.Command("go", "build", "-o", to, "./cmd/spin-machine")
	cmd.Dir, cmd.Env = s.Checkout, append(os.Environ(), "CGO_ENABLED=0")
	if out, err := cmd.CombinedOutput(); err != nil {
		return "", fmt.Errorf("building this checkout's spin-machine: %w: %s", err, out)
	}
	// Named by its commit when the checkout is a git one; a copy of it (mutate's) is named by its
	// directory, which is what there is to name.
	if rev, err := exec.Command("git", "-C", s.Checkout, "describe", "--always", "--dirty").Output(); err == nil {
		return "built from " + strings.TrimSpace(string(rev)), nil
	}
	return "built from " + s.Checkout, nil
}

// releaseSpinMachine builds, at to, the spin-machine of the commit the release tree at base was
// made from (machine.env's source_commit): the machine as that release defined it - its devices,
// its places, its checkpoints - which this checkout's would not be.
//
// It builds that commit's tree, fetched alone into a repository of its own from wherever this
// checkout's origin points. It used go install through the module proxy, which fetches a module
// by the path its go.mod declares: after the module became github.com/spin-stack/machine (#376),
// the proxy could fetch no release from before it, and none after it until GitHub had the new
// name. A fetch by commit names neither. The checkout is only read: CI's is shallow, and a fetch
// into it would deepen it, or make a full clone shallow.
func (s Sources) releaseSpinMachine(base, to string) (string, error) {
	env, err := readEnv(filepath.Join(base, "machine.env"))
	if err != nil {
		return "", err
	}
	commit := env["source_commit"]
	if commit == "" {
		return "", fmt.Errorf("%s names no source_commit to build its spin-machine from", filepath.Join(base, "machine.env"))
	}
	if err := s.buildAt(commit, env["version"]+"'s spin-machine", to); err != nil {
		return "", err
	}
	return "built from " + commit + ", " + env["version"] + "'s", nil
}

// commitSpinMachine builds, at to, the spin-machine of one commit of this repository, fetched as
// a release's is. Two trees with two commits' spin-machines boot interleaved in one run, which is
// how a change since a release is found commit by commit (#438). GitHub refuses a fetch by an
// abbreviated name, so the commit is named whole.
func (s Sources) commitSpinMachine(commit, to string) (string, error) {
	if len(commit) != 40 || strings.Trim(commit, "0123456789abcdef") != "" {
		return "", fmt.Errorf("--spin-machine commit:%s: a commit is named by its 40 hexadecimal digits", commit)
	}
	if err := s.buildAt(commit, "the spin-machine of "+commit, to); err != nil {
		return "", err
	}
	return "built from " + commit, nil
}

// buildAt builds cmd/spin-machine at commit, fetched alone from this checkout's origin, to to.
// what names it in an error.
func (s Sources) buildAt(commit, what, to string) error {
	origin, err := exec.Command("git", "-C", s.Checkout, "remote", "get-url", "origin").Output()
	if err != nil {
		return fmt.Errorf("finding %s's origin, to fetch %s from: %w", s.Checkout, what, err)
	}
	tree, err := os.MkdirTemp(filepath.Dir(to), ".source")
	if err != nil {
		return fmt.Errorf("making a directory to build %s in: %w", what, err)
	}
	defer func() { _ = os.RemoveAll(tree) }()
	for _, args := range [][]string{
		{"init", "-q"},
		{"fetch", "-q", "--depth=1", strings.TrimSpace(string(origin)), commit},
		{"-c", "advice.detachedHead=false", "checkout", "-q", commit},
	} {
		if out, err := exec.Command("git", append([]string{"-C", tree}, args...)...).CombinedOutput(); err != nil {
			return fmt.Errorf("checking out %s at %s: %w: %s", what, commit, err, out)
		}
	}
	if err := os.Remove(to); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("removing %s: %w", to, err)
	}
	cmd := exec.Command("go", "build", "-o", to, "./cmd/spin-machine")
	cmd.Dir, cmd.Env = tree, append(os.Environ(), "CGO_ENABLED=0")
	if out, err := cmd.CombinedOutput(); err != nil {
		return fmt.Errorf("building %s at %s: %w: %s", what, commit, err, out)
	}
	return nil
}

// readEnv reads a KEY=VALUE file such as machine.env.
func readEnv(path string) (map[string]string, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("reading %s: %w", path, err)
	}
	env := map[string]string{}
	for line := range strings.Lines(string(b)) {
		if k, v, ok := strings.Cut(strings.TrimSpace(line), "="); ok {
			env[k] = v
		}
	}
	return env, nil
}

// systemd builds systemd with the experiment patch on this host, puts its packages under the
// tree at dir, and returns the edit that installs them into an overlay.
// mutate-lane: TestEveryProbeMeasuresATree
func (s Sources) systemd(patch, dir string) (NamedEdit, error) {
	// --rebuild: the packages under _output/systemd are whatever was last built, and an
	// experiment's are not the release's.
	debs, err := s.packages(dir, "systemd", "--systemd-experiment", patch, "--rebuild")
	if err != nil {
		return NamedEdit{}, fmt.Errorf("building systemd with the experiment %s: %w", patch, err)
	}
	return NamedEdit{Name: "systemd " + patch, Edit: packagesEdit(debs, systemdIsRebuilt)}, nil
}

// addOpenSSH builds OpenSSH as this checkout does on this host, puts its packages under the tree
// at dir, and adds the edit that installs them into an overlay to m.
// mutate-lane: TestEveryProbeMeasuresATree, with SPIN_LAB_OPENSSH=1.
func (s Sources) addOpenSSH(m *Manifest, dir string) error {
	debs, err := s.packages(dir, "openssh")
	if err != nil {
		return fmt.Errorf("building this checkout's OpenSSH: %w", err)
	}
	m.Edits = append(m.Edits, NamedEdit{Name: "openssh", Edit: packagesEdit(debs, opensshIsRebuilt)})
	return nil
}

// packages builds part's packages in this checkout with flags and copies them into dir/part.
// mutate-lane: TestEveryProbeMeasuresATree
func (s Sources) packages(dir, part string, flags ...string) (string, error) {
	cmd := exec.Command("go", append([]string{"run", "./cmd/spin-machine-dev", "build", part, "--cache-export=false"}, flags...)...)
	cmd.Dir, cmd.Stdout, cmd.Stderr = s.Checkout, s.Log, s.Log
	if err := cmd.Run(); err != nil {
		return "", err
	}
	debs := filepath.Join(dir, part)
	if err := os.MkdirAll(debs, 0o755); err != nil {
		return "", fmt.Errorf("making %s: %w", debs, err)
	}
	built, err := filepath.Glob(filepath.Join(s.Checkout, "_output", part, "*.deb"))
	if err != nil || len(built) == 0 {
		return "", fmt.Errorf("the %s build left no packages in _output/%s (%v)", part, part, err)
	}
	for _, d := range built {
		if err := replace(d, filepath.Join(debs, filepath.Base(d)), 0o644); err != nil {
			return "", err
		}
	}
	return debs, nil
}

func fileExists(p string) bool {
	_, err := os.Stat(p)
	return err == nil
}

// isBzImage refuses a kernel that is not a bzImage, "HdrS" at 0x202, when the tree is made: the
// machine refuses it too (machine.Spec.Args), but only once the tree boots, and a tree is made to
// be booted many times somewhere else.
func isBzImage(path string) error {
	f, err := os.Open(path) //nolint:gosec // the kernel the tree spec names
	if err != nil {
		return fmt.Errorf("opening kernel %s: %w", path, err)
	}
	defer func() { _ = f.Close() }()
	magic := make([]byte, 4)
	if _, err := f.ReadAt(magic, 0x202); err != nil || string(magic) != "HdrS" {
		return fmt.Errorf("%s is not a bzImage (no HdrS at 0x202), nor a vmlinux the machine enters through PVH: the machine boots one of the two", path)
	}
	return nil
}

// Spin is the spin release versions.yaml pins (spin), downloaded, verified and unpacked the first
// time it is asked for, in Cache/spin/VERSION, with its runner given CAP_NET_BIND_SERVICE: what
// makes and hands off machineSpin. local, when given, is a spin tarball built by hand instead,
// unpacked beside the releases and named local in every result, for a run that needs a spin not
// yet released; a goal is never measured on one.
//
// mutate-lane: TestTheLabTalksToGitHub
func (s Sources) Spin(ctx context.Context, local string) (*Spin, error) {
	if s.Net == nil {
		return nil, errors.New("spin's machine is booted in a network namespace of the lab's own, and this process has none: InSpinNet runs one that has")
	}
	sp := Spin{Net: s.Net}
	if local != "" {
		sum, err := build.FileSHA256(local)
		if err != nil {
			return nil, err
		}
		sp.Version, sp.Dir = "local "+sum[:12], filepath.Join(s.Cache, "spin", "local-"+sum[:12])
	} else {
		pins, err := versions.Load(filepath.Join(s.Checkout, versions.File))
		if err != nil {
			return nil, fmt.Errorf("reading the spin release's pin: %w", err)
		}
		pin, err := pins.Get("spin")
		if err != nil {
			return nil, err
		}
		sp.Version, sp.Dir = pin.Version, filepath.Join(s.Cache, "spin", pin.Version)
	}
	if fileExists(sp.Runner()) {
		return &sp, nil
	}
	part := sp.Dir + ".part"
	if err := os.RemoveAll(part); err != nil {
		return nil, fmt.Errorf("clearing %s: %w", part, err)
	}
	if err := os.MkdirAll(part, 0o755); err != nil {
		return nil, fmt.Errorf("making %s: %w", part, err)
	}
	if local != "" {
		if err := run("tar", "-xzf", local, "-C", part); err != nil {
			return nil, err
		}
	} else {
		pins, err := versions.Load(filepath.Join(s.Checkout, versions.File))
		if err != nil {
			return nil, err
		}
		if err := release.FetchSpin(ctx, pins, part); err != nil {
			return nil, err
		}
	}
	// A handoff is dialled from a reserved port, the only one vminitd answers. Given before the
	// cache keeps it, so a cached runner always has it.
	if err := run("sudo", "setcap", "cap_net_bind_service+ep", filepath.Join(part, strings.TrimPrefix(sp.Runner(), sp.Dir))); err != nil {
		return nil, fmt.Errorf("letting spin's runner dial from a reserved port: %w", err)
	}
	if err := os.Rename(part, sp.Dir); err != nil {
		return nil, fmt.Errorf("keeping spin %s: %w", sp.Version, err)
	}
	return &sp, nil
}
