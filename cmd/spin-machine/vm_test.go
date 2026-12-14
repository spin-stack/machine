// SPDX-License-Identifier: Apache-2.0

package main

import (
	"bytes"
	"encoding/json"
	"flag"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/spin-stack/machine/machine"
)

// save writes beside the state the machine it was taken on and what was added to it, and restore
// reads it: into that machine the state loads, into another it is refused before a byte of it is
// read, each difference on a line of its own, and a state with nothing beside it is no checkpoint.
// The machine's own record is asked of it, or with --target taken from the file as given, and the
// machine is not asked for it.
func TestSaveAndRestoreKeepTheMachineBesideTheState(t *testing.T) {
	state := filepath.Join(t.TempDir(), "vm.state")
	// The migration's pause for the seal and its end, as QEMU sends each before its answer to
	// migrate, migrate-continue or migrate-incoming.
	paused := `{"event": "MIGRATION", "data": {"status": "pre-switchover"}, "timestamp": {"seconds": 1, "microseconds": 1}}` + "\n" + ok
	completed := `{"event": "MIGRATION", "data": {"status": "completed"}, "timestamp": {"seconds": 1, "microseconds": 2}}` + "\n" + ok

	saving := newMonitor(t, slices.Concat([]string{ok, `{"return": []}`, `{"return": []}`, `{"return": []}`, ok, ok, `{"return": {"fdset-id": 1}}`, paused},
		readRecord, []string{completed, ok, `{"return": {"status": "completed", "downtime": 12, "total-time": 345, "ram": {"transferred": 104857600}}}`, `{"return": {"status": "postmigrate"}}`, ok})...)
	if err := save(saveFlags{qmp: saving.socket, to: state, channels: 4, timeout: time.Minute}); err != nil {
		t.Fatal(err)
	}
	var asked []string
	for _, r := range saving.commands(t) {
		asked = append(asked, r.Execute)
		if r.Execute == "migrate-set-parameters" && r.Arguments["multifd-channels"] != float64(4) {
			t.Errorf("save --channels 4 set %v", r.Arguments)
		}
	}
	want := slices.Concat([]string{"qmp_capabilities", "query-hotpluggable-cpus", "qom-list", "query-migrate-capabilities", "migrate-set-capabilities", "migrate-set-parameters", "add-fd", "migrate"},
		readRecordAsked, []string{"migrate-continue", "remove-fd", "query-migrate", "query-status", "quit"})
	if !slices.Equal(asked, want) {
		t.Errorf("save asked %v, want %v", asked, want)
	}
	b, err := os.ReadFile(savedPath(state))
	if err != nil {
		t.Fatal(err)
	}
	var saved machine.Saved
	if err := json.Unmarshal(b, &saved); err != nil || saved.Format != machine.FormatMappedRAM || saved.From.VMM != "qemu 11.2.0" {
		t.Fatalf("save recorded %s (%v), want the mapped-ram format and the machine it was taken on", b, err)
	}

	// The machine held for the checkpoint, the QEMU it greets as, and the record restore is given
	// of it, if any.
	restoringOn := func(hello, target string, replies ...string) (*monitor, error) {
		m := greetedBy(t, hello, append([]string{ok}, replies...)...)
		return m, restore(restoreFlags{qmp: m.socket, from: state, target: target, disks: diskFlags{path: "-"}, timeout: time.Minute})
	}
	restoring := func(target string, replies ...string) (*monitor, error) {
		return restoringOn(greeting, target, replies...)
	}
	askedOf := func(m *monitor) (out []string) {
		for _, r := range m.commands(t)[1:] {
			out = append(out, r.Execute)
		}
		return out
	}
	// The run state, the disks bound (none), taken (blockdev-set-active), and the capabilities.
	load := []string{`{"return": {"status": "inmigrate"}}`, `{"return": []}`, ok, ok}
	if machine.DefaultChannels > 1 { // migrate-set-parameters: a mapped-ram state loads by the default's channels
		load = append(load, ok)
	}
	// The load runs the guest (RESUME) before it says completed.
	resumed := `{"event": "RESUME", "timestamp": {"seconds": 1, "microseconds": 2}}` + "\n"
	load = append(load, `{"return": {"fdset-id": 1}}`, resumed+completed, ok, `{"return": {"status": "running"}}`)
	m, err := restoring("", slices.Concat(readRecord, load)...)
	if err != nil {
		t.Errorf("restore into the machine it was taken on: %v", err)
	}
	if got := askedOf(m); !slices.Equal(got[:len(readRecordAsked)], readRecordAsked) || !slices.Contains(got, "migrate-incoming") {
		t.Errorf("restore into the machine it was taken on asked %v, want what it is and then the load", got)
	}
	// An older QEMU, whose conversation ends at what it is: a restore that went on to load the
	// state would keep the monitor past it, which the monitor reports.
	older := strings.Replace(greeting, `"minor": 2`, `"minor": 1`, 1)
	refusal := "restore: the checkpoint's machine is not this one:\n  vmm: checkpoint qemu 11.2.0, here qemu 11.1.0 (as new)"
	m, err = restoringOn(older, "", readRecord...)
	if err == nil || err.Error() != refusal {
		t.Errorf("restore into an older QEMU: %v, want %q", err, refusal)
	}
	m.commands(t)

	// --target: the record target printed, as given, and only the load asked of the machine.
	var printed bytes.Buffer
	reading := newMonitor(t, append([]string{ok}, readRecord...)...)
	if err := targetReport(reading.socket, &printed); err != nil {
		t.Fatal(err)
	}
	reading.commands(t)
	target := filepath.Join(t.TempDir(), "target.json")
	if err := os.WriteFile(target, printed.Bytes(), 0o600); err != nil {
		t.Fatal(err)
	}
	m, err = restoring(target, load...)
	if err != nil {
		t.Errorf("restore --target of the machine it was taken on: %v", err)
	}
	if got := askedOf(m); len(got) == 0 || got[0] != "query-status" || !slices.Contains(got, "migrate-incoming") {
		t.Errorf("restore --target asked %v, want the load and nothing of what the machine is", got)
	}
	// --target of an older QEMU: refused before the machine is asked anything.
	from := saved.From
	from.VMM = "qemu 11.1.0"
	if b, err := json.Marshal(from); err != nil || os.WriteFile(target, b, 0o600) != nil {
		t.Fatalf("writing the machine's record: %v", err)
	}
	m, err = restoring(target)
	if err == nil || err.Error() != refusal {
		t.Errorf("restore --target of an older QEMU: %v, want %q", err, refusal)
	}
	if got := askedOf(m); len(got) != 0 {
		t.Errorf("restore --target of an older QEMU asked %v, want nothing", got)
	}
	// A record that is not one is refused before the machine is dialled.
	if err := os.WriteFile(target, []byte(`{"machine": {"exact": [{"name": "a"}, {"name": "a"}]}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := restore(restoreFlags{qmp: "/nowhere", from: state, target: target}); err == nil || !strings.Contains(err.Error(), "reading "+target) {
		t.Errorf("restore --target of a record that is not one: %v", err)
	}
	if err := restore(restoreFlags{qmp: "/nowhere", from: state, target: "/nonexistent/target.json"}); err == nil || !strings.Contains(err.Error(), "reading the machine's record") {
		t.Errorf("restore --target of no file: %v", err)
	}

	if err := os.Remove(savedPath(state)); err != nil {
		t.Fatal(err)
	}
	if err := restore(restoreFlags{qmp: "/nowhere", from: state}); err == nil || !strings.Contains(err.Error(), "what save wrote beside the state") {
		t.Errorf("restore of a state with nothing beside it: %v", err)
	}
}

// save and restore name no count of channels unless told one, so that the machine's default moves
// the guest's memory - and a stream state, which one thread reads, still loads - and pass on a
// count they are told, one included.
func TestSaveAndRestoreLeaveTheChannelsToTheMachineUnlessGivenThem(t *testing.T) {
	for _, tc := range []struct {
		args []string
		want int
	}{{nil, 0}, {[]string{"--channels", "1"}, 1}, {[]string{"--channels", "4"}, 4}} {
		var s saveFlags
		var r restoreFlags
		for _, f := range []interface{ register(*flag.FlagSet) }{&s, &r} {
			fs := flag.NewFlagSet("x", flag.ContinueOnError)
			f.register(fs)
			if err := fs.Parse(tc.args); err != nil {
				t.Fatal(err)
			}
		}
		if s.channels != tc.want || r.channels != tc.want {
			t.Errorf("%v: save --channels %d, restore --channels %d, want %d", tc.args, s.channels, r.channels, tc.want)
		}
	}
}

// save and restore print what the call told, each phase at its time from the first.
func TestATimelineSaysEachPhaseAtItsTimeFromTheFirst(t *testing.T) {
	t0 := time.Date(2026, 11, 21, 12, 0, 0, 0, time.UTC)
	l := timeline{
		machine.SaveStarted{At: t0},
		machine.RAMWritten{At: t0.Add(1500 * time.Microsecond), Bytes: 2 << 20, Total: 8 << 30},
		machine.Sealed{At: t0.Add(12250 * time.Microsecond), Took: 3 * time.Millisecond},
	}
	var b bytes.Buffer
	l.print(&b)
	want := "     0.00 ms  SaveStarted\n     1.50 ms  RAMWritten 2 MiB\n    12.25 ms  Sealed in 3ms\n"
	if b.String() != want {
		t.Errorf("printed\n%s\nwant\n%s", b.String(), want)
	}
}

// A script piped to a console on stdio reaches the guest behind a newline for each byte the UART
// can drop; a terminal, and a console that is not on stdio, get stdin as it is.
func TestAPipedConsoleGoesInBehindTheBytesTheUARTDrops(t *testing.T) {
	sent := func(console, script string) string {
		r, w, err := os.Pipe()
		if err != nil {
			t.Fatal(err)
		}
		if _, err := w.WriteString(script); err != nil {
			t.Fatal(err)
		}
		_ = w.Close()
		in, err := consoleStdin(console, r)
		if err != nil {
			t.Fatal(err)
		}
		b, err := io.ReadAll(in)
		if err != nil {
			t.Fatal(err)
		}
		return string(b)
	}
	pad := strings.Repeat("\n", 16)
	if got := sent("stdio", "echo hi\n"); got != pad+"echo hi\n" {
		t.Errorf("console stdio: the guest is sent %q", got)
	}
	if got := sent("mon:stdio", ""); got != pad {
		t.Errorf("console mon:stdio: the guest is sent %q", got)
	}

	f, err := os.Open(os.DevNull)
	if err != nil {
		t.Fatal(err)
	}
	if got, _ := consoleStdin("file:/var/tmp/console", f); got != f {
		t.Error("a console on a file was handed a stdin of spin-machine's making")
	}
	tty, err := os.OpenFile("/dev/ptmx", os.O_RDWR, 0)
	if err != nil {
		t.Skipf("no terminal to hand over: %v", err)
	}
	defer func() { _ = tty.Close() }()
	if got, _ := consoleStdin("mon:stdio", tty); got != tty {
		t.Error("a terminal on stdin was not handed to QEMU as it is")
	}
}
