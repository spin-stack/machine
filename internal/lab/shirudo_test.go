// SPDX-License-Identifier: Apache-2.0

package lab

import (
	"context"
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/spin-stack/go-tools/versions"

	"github.com/spin-stack/machine/internal/build"
)

// sshFirstBoot is what ssh-first runs of a tree's spin-machine on the plain machine, and shirudo
// what the shirudo machine adds.
var (
	sshFirstBoot = []string{"release", "disk", "memory", "cpus", "max-memory", "max-cpus", "hotplug-disks", "vsock-cid", "console", "append", "qmp"}
	shirudoBoot  = []string{"initrd", "tpm", "lockdown", "disk-under"}
)

// withShirudo makes dir hold what a release ships for the shirudo machine: its guest/shirudo, and
// with operator its operator half.
func withShirudo(t *testing.T, dir string, operator bool) {
	t.Helper()
	write(t, filepath.Join(dir, build.ShirudoBinary), []byte("shirudo"))
	if operator {
		write(t, filepath.Join(dir, build.ShirudoOperator, "install"), []byte("#!/bin/sh\n"))
	}
}

// A probe boots the shirudo machine only on a tree that can: one whose spin-machine has its flags,
// and that has a shirudo machine or a release to make one from. Any other is refused, by name, before
// anything boots, and never booted plain; the plain machine is what machine=plain asks for, and a
// tree that cannot make the shirudo one boots it.
func TestAProbeBootsTheShirudoMachineOnlyOnATreeThatCan(t *testing.T) {
	boots := append(slices.Clone(sshFirstBoot), shirudoBoot...)
	whole := map[string][]string{"boot": boots, "memory": {"qmp", "to"}, "pcrs": {"tpm"}}
	tree := func(commands map[string][]string, shirudo, operator bool) *Tree {
		tr := treeWith(t, commands)
		if shirudo {
			withShirudo(t, tr.Dir, operator)
		}
		return tr
	}
	made := tree(whole, false, false)
	made.Manifest.Shirudo = &Part{Source: "made"}
	restores := map[string][]string{"boot": append(slices.Clone(boots), "restore"), "memory": {"qmp", "to"}, "pcrs": {"tpm"},
		"save": {"to"}, "restore": {"disk"}}
	const plain = "machine=plain boots the one without it"
	for _, tc := range []struct {
		name, probe string
		tree        *Tree
		want        string // empty when it can
	}{
		{"a release to make it from", "ssh-first", tree(whole, true, true), ""},
		{"a machine made before, and no release to make one", "ssh-first", made, ""},
		{"no shirudo", "ssh-first", tree(whole, false, false), "it cannot make the shirudo machine (" + plain + "): the release ships no shirudo"},
		{"no operator half", "ssh-first", tree(whole, true, false), "the release ships no operator half for its shirudo (shirudo-operator, its second tarball)"},
		{"a boot with no TPM", "ssh-first", tree(map[string][]string{"boot": append(slices.Clone(sshFirstBoot), "initrd", "lockdown", "disk-under"),
			"memory": {"qmp", "to"}, "pcrs": {"tpm"}}, true, true), "its spin-machine's boot has no --tpm, which the shirudo machine needs (" + plain + ")"},
		{"no pcrs to hash its initrd ahead", "ssh-first", tree(map[string][]string{"boot": boots, "memory": {"qmp", "to"}}, true, true), "has no pcrs command, which the shirudo machine needs"},
		{"a restore that cannot open its disk", "restore-first", tree(restores, true, true), "its spin-machine's restore has no --disk-under, which the shirudo machine needs"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := Probes[tc.probe]
			o, err := settle(p, Options{"machine": machineShirudo})
			if err != nil {
				t.Fatal(err)
			}
			err = CanRun(p, o, tc.tree)
			if (tc.want == "") != (err == nil) || (err != nil && !strings.Contains(err.Error(), tc.want)) {
				t.Errorf("CanRun = %v, want %q", err, tc.want)
			}
			// The plain machine asks none of it.
			if o, err = settle(p, Options{"machine": "plain"}); err != nil {
				t.Fatal(err)
			}
			if err := CanRun(p, o, tc.tree); err != nil {
				t.Errorf("CanRun of the plain machine = %v", err)
			}
		})
	}
	// The plain machine on a tree that has no flag of shirudo's, no shirudo and no operator half.
	o, _ := settle(Probes["ssh-first"], Options{"machine": "plain"})
	if err := CanRun(Probes["ssh-first"], o, treeWith(t, map[string][]string{"boot": sshFirstBoot, "memory": {"qmp", "to"}})); err != nil {
		t.Errorf("CanRun of the plain machine on a tree that cannot boot shirudo's = %v", err)
	}
	// A prestarted machine is started with its disk, which on the shirudo machine is over its root.
	start := tree(map[string][]string{"boot": append(slices.Clone(boots), "restore", "held"), "memory": {"qmp", "to"}, "pcrs": {"tpm"},
		"save": {"to"}, "restore": {"disk", "disk-under"}, "start": {"disk"}}, true, true)
	o, _ = settle(Probes["prestart"], nil)
	if err := CanRun(Probes["prestart"], o, start); err == nil || !strings.Contains(err.Error(), "start has no --disk-under, which the shirudo machine needs") {
		t.Errorf("CanRun of prestart with a start that cannot open the disk = %v", err)
	}
}

// booter is a recorder that says it boots.
type booter struct{ *recorder }

func (booter) Needs(Options) []Need { return []Need{{"boot", "release"}} }

// shirudoTree is a tree named name whose spin-machine has what the shirudo machine runs, writes each
// command line it runs to asked, and holds a shirudo machine when made, or the release's halves to
// make one from otherwise.
func shirudoTree(t *testing.T, name string, made bool) (tree *Tree, asked string) {
	t.Helper()
	asked = filepath.Join(t.TempDir(), "asked")
	usage := "echo 'Usage of boot:'; for f in release " + strings.Join(shirudoBoot, " ") + `; do echo "  -$f string"; done`
	tree = fakeSpinMachine(t, `[ "$2" = -h ] || echo "$@" >> `+asked+`
case "$1" in
boot) `+usage+` ;;
pcrs) echo 'Usage of pcrs:'; echo '  -tpm string' ;;
esac`)
	tree.Manifest.Name = name
	if made {
		tree.Manifest.Shirudo = &Part{Source: "made"}
	} else {
		withShirudo(t, tree.Dir, true)
	}
	return tree, asked
}

// A tree's shirudo machine is made once: a tree whose manifest names one boots it and makes
// nothing, and every experiment over it first has its spin-machine hash the machine's kernel and
// initrd with a boot's flags, once, before anything is measured. A tree that has none makes it
// before anything is measured, and one that cannot is an experiment that stops saying so. The plain
// machine asks for none of it.
func TestATreesShirudoMachineIsMadeOnceAndHashedBeforeAnythingIsMeasured(t *testing.T) {
	tree, asked := shirudoTree(t, "made", true)
	p := booter{&recorder{phases: 1, rows: []string{"x"}}}
	var log strings.Builder
	if _, err := (Experiment{Probe: p, Trees: []*Tree{tree}, Reps: 2, Scratch: t.TempDir(), Log: &log}).Run(t.Context()); err != nil {
		t.Fatal(err)
	}
	if said := "made, before measuring, repetition 1: its shirudo machine's kernel and initrd hashed, so that no boot hashes them on its clock\n"; !strings.Contains(log.String(), said) {
		t.Errorf("the log does not say %q:\n%s", said, log.String())
	}
	pcrs := lines(t, asked, "pcrs")
	if len(pcrs) != 1 || !strings.HasPrefix(pcrs[0], "pcrs --release "+tree.Dir+" --disk - --memory 2048 ") ||
		!strings.Contains(pcrs[0], " --initrd "+tree.ShirudoInitrd()+" --tpm ") || !strings.HasSuffix(pcrs[0], " --lockdown shirudo --disk-under "+tree.ShirudoRoot()) {
		t.Errorf("hashed with %q, want once, with a boot's flags on the shirudo machine", pcrs)
	}
	if len(p.calls) != 2 {
		t.Errorf("measured %v", p.calls)
	}

	plain, plainAsked := shirudoTree(t, "plain", false)
	if _, err := (Experiment{Probe: p, Trees: []*Tree{plain}, Reps: 1, Options: Options{"machine": "plain"}, Scratch: t.TempDir(), Log: io.Discard}).Run(t.Context()); err != nil {
		t.Fatal(err)
	}
	if got := lines(t, plainAsked, "pcrs"); len(got) != 0 || plain.Manifest.Shirudo != nil {
		t.Errorf("the plain machine hashed %q and made %v", got, plain.Manifest.Shirudo)
	}

	unmade, unmadeAsked := shirudoTree(t, "unmade", false)
	p.calls = nil
	_, err := Experiment{Probe: p, Trees: []*Tree{unmade}, Reps: 1, Scratch: t.TempDir(), Log: io.Discard}.Run(t.Context())
	if err == nil || !strings.Contains(err.Error(), "making tree unmade's shirudo machine: ") {
		t.Errorf("an experiment over a tree whose shirudo machine cannot be made: %v", err)
	}
	if len(p.calls) != 0 || len(lines(t, unmadeAsked, "pcrs")) != 0 || unmade.Manifest.Shirudo != nil {
		t.Errorf("a tree whose machine was not made measured %v, hashed %q, and says %v", p.calls, lines(t, unmadeAsked, "pcrs"), unmade.Manifest.Shirudo)
	}
	// A probe that boots nothing makes nothing.
	if _, err := (Experiment{Probe: &recorder{phases: 1, rows: []string{"x"}}, Trees: []*Tree{unmade}, Reps: 1, Scratch: t.TempDir(), Log: io.Discard}).Run(context.Background()); err != nil {
		t.Errorf("a probe that boots nothing: %v", err)
	}
}

// A tree's shirudo machine is what its manifest says, or the tree is refused: the root there, and
// the initrd the one it was made with.
func TestATreesShirudoMachineIsWhatItsManifestSays(t *testing.T) {
	tr, err := MakeTree(filepath.Join(t.TempDir(), "t"), TreeSpec{Name: "t", From: fakeRelease(t, "k")}, src(t))
	if err != nil {
		t.Fatal(err)
	}
	write(t, tr.ShirudoInitrd(), []byte("initrd"))
	write(t, tr.ShirudoRoot(), []byte("root"))
	sum, _ := build.FileSHA256(tr.ShirudoInitrd())
	tr.Manifest.Shirudo = &Part{Source: "made", SHA256: sum}
	if err := writeManifest(tr.Dir, tr.Manifest); err != nil {
		t.Fatal(err)
	}
	if again, err := OpenTree(tr.Dir); err != nil || *again.Manifest.Shirudo != *tr.Manifest.Shirudo {
		t.Fatalf("reopened: %v, %v", again, err)
	}
	write(t, tr.ShirudoInitrd(), []byte("another initrd"))
	if _, err := OpenTree(tr.Dir); err == nil || !strings.Contains(err.Error(), "and its manifest says "+sum) {
		t.Errorf("a tree whose shirudo initrd is another: %v", err)
	}
	write(t, tr.ShirudoInitrd(), []byte("initrd"))
	if err := os.Remove(tr.ShirudoRoot()); err != nil {
		t.Fatal(err)
	}
	if _, err := OpenTree(tr.Dir); err == nil || !strings.Contains(err.Error(), "says it has a shirudo machine, and it has no root for one") {
		t.Errorf("a tree with no shirudo root: %v", err)
	}
	if err := os.Remove(tr.ShirudoInitrd()); err != nil {
		t.Fatal(err)
	}
	write(t, tr.ShirudoRoot(), []byte("root"))
	if _, err := OpenTree(tr.Dir); !errors.Is(err, fs.ErrNotExist) || !strings.Contains(err.Error(), "says it has a shirudo machine") {
		t.Errorf("a tree with no shirudo initrd: %v", err)
	}
}

// --shirudo here builds the commit this checkout pins, and commit:SHA another commit of the fork,
// with every other pin as it was: what shirudo/Dockerfile is handed is that commit and nothing else.
func TestATreesShirudoIsBuiltAtTheCommitItNames(t *testing.T) {
	pins, err := versions.Load(filepath.Join(checkoutRoot(t), versions.File))
	if err != nil {
		t.Fatal(err)
	}
	pinned, _ := pins.Get("shirudo")
	llvm, _ := pins.Get("llvm")
	const other = "2081a2dc0123456789abcdef0123456789abcdef"
	for what, want := range map[string]string{"here": pinned.Pin, "commit:" + other: other} {
		got, err := shirudoPins(what, pins)
		if err != nil {
			t.Fatalf("%s: %v", what, err)
		}
		e, _ := got.Get("shirudo")
		l, _ := got.Get("llvm")
		if e.Pin != want || e.Source != pinned.Source || l.Pin != llvm.Pin || l.Version != llvm.Version {
			t.Errorf("%s: shirudo %s at %s and llvm %s, want %s at %s and llvm %s", what, e.Source, e.Pin, l.Version, pinned.Source, want, llvm.Version)
		}
	}
	if e, _ := pins.Get("shirudo"); e.Pin != pinned.Pin {
		t.Errorf("another commit changed this checkout's pins to %s", e.Pin)
	}
}

// A tree whose shirudo was built is measured on the shirudo machine only: on the plain one its
// shirudo would never run, and the tree would be its release under another name.
func TestATreeWhoseShirudoIsBuiltRunsOnlyOnTheShirudoMachine(t *testing.T) {
	tr := treeWith(t, map[string][]string{"boot": append(slices.Clone(sshFirstBoot), shirudoBoot...), "memory": {"qmp", "to"}, "pcrs": {"tpm"}})
	withShirudo(t, tr.Dir, true)
	tr.Manifest.Parts = map[string]Part{"shirudo": {Source: "built from shirudo 2081a2dc"}}
	p := Probes["ssh-first"]
	o, _ := settle(p, Options{"machine": machineShirudo})
	if err := CanRun(p, o, tr); err != nil {
		t.Errorf("CanRun on the shirudo machine = %v", err)
	}
	o, _ = settle(p, Options{"machine": "plain"})
	if err := CanRun(p, o, tr); err == nil || !strings.Contains(err.Error(), "its shirudo is built from shirudo 2081a2dc, and this run boots no shirudo machine") {
		t.Errorf("CanRun on the plain machine = %v", err)
	}
}

// The shirudo machine's boots name no init= for /sbin/init, so its initrd's systemd hands its
// state to the root's; spin's handoff is still named, and the plain machine's /sbin/init too.
func TestTheShirudoMachineLetsItsInitrdPickTheRootsSystemd(t *testing.T) {
	tree := &Tree{Manifest: Manifest{Append: "quiet"}}
	for _, c := range []struct{ machine, init, want string }{
		{machineShirudo, "/sbin/init", "quiet"},
		{machineShirudo, spinHandoffInit, "init=" + spinHandoffInit + " quiet"},
		{machinePlain, "/sbin/init", "init=/sbin/init quiet"},
	} {
		m := &Measurement{Tree: tree, Options: Options{"machine": c.machine}}
		if got := m.cmdline(c.init); got != c.want {
			t.Errorf("%s with %s: %q, want %q", c.machine, c.init, got, c.want)
		}
	}
}
