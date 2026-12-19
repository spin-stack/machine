// SPDX-License-Identifier: Apache-2.0

package machine

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"slices"
	"strconv"
	"sync"
	"time"

	"golang.org/x/sys/unix"

	"github.com/spin-stack/machine/internal/qmpdef"
	"github.com/spin-stack/machine/qmp"
)

// LoadOptions is how a checkpoint is read.
type LoadOptions struct {
	// Channels is how many threads read the guest's memory, each its own part of the file: QEMU's
	// multifd over a mapped-ram state. One is the migration's own thread; none given is
	// DefaultChannels for a full load of a mapped-ram state, and one for a fast load (loadsFast)
	// or a stream state, which one thread reads.
	Channels int
	// Phases, when set, is told each Phase of the resume as it happens, on Resume's goroutine:
	// LoadStarted, StateLoaded and GuestRunning. A fast load (loadsFast) runs the guest before its
	// state is all read, and Loaded tells StateLoaded. It asks QEMU nothing more: StateLoaded's
	// bytes are one fstat of the state.
	Phases func(Phase)
}

// SaveOptions is how a checkpoint is written.
type SaveOptions struct {
	// Channels is how many threads write the guest's memory, as LoadOptions.Channels reads it;
	// none given is DefaultChannels. The state is the same file whatever wrote it, and loads with
	// any number.
	Channels int
	// Phases, when set, is told each Phase of the checkpoint as it happens, one at a time and in
	// order: SaveStarted, RAMWritten, GuestStopped, Sealed and SaveCompleted, then GuestRunning
	// from Continue or GuestHeld from Hold. RAMWritten costs a query-migrate every progressEvery
	// while the guest runs; nothing else asks QEMU more. GuestStopped and Sealed are told with
	// the guest stopped, so the time Phases takes then is the guest's.
	Phases func(Phase)
}

// DefaultChannels is how many threads move a checkpoint's memory when SaveOptions or LoadOptions
// names none. Eight, not sixteen, because restores share a host: one restore into a QEMU started
// ahead reached the first login at 152 ms with 1 channel, 100 with 8 and 90 with 16, but four at
// once read 184, 140 and 143, 16 losing to 8 by 3.2 ms [1.1, 5.8], and eight at once 400, 329 and
// 337 (bench, spin's shape and login, 30 bursts, lab 44792429636, 2026-11-20). Each channel is a
// thread of QEMU's.
const DefaultChannels = 8

// channels is how many threads write s's state.
func (s SaveOptions) channels() int {
	if s.Channels == 0 {
		return DefaultChannels
	}
	return s.Channels
}

// channels is how many threads read a state in format with l, fast or not.
func (l LoadOptions) channels(format string, fast bool) int {
	switch {
	case l.Channels != 0:
		return l.Channels
	case fast || format == FormatStream:
		return 1
	}
	return DefaultChannels
}

// fastAbove is the state's data above which a resume runs the guest once its devices are in and
// reads its memory as the guest touches it, QEMU 11.2's fast snapshot load, instead of reading
// all of it first. Measured on the bench (nested, spin's shape and login, the state evicted from
// the page cache, 20 a side interleaved, 2026-11-22, #470), the first login in full against fast:
//
//	state's data   in full       fast          fast - full [95%]       lab
//	179 MiB         95 / 105 ms  489 / 563 ms   +394 [+388, +420]   45034868686
//	825 MiB        258 / 310     431 / 446      +173 [+149, +195]   45035462371
//	1.2 GiB        374 / 510     476 / 534      +103 [+88, +120]    45035462478
//	1.7 GiB        570 / 763     441 / 498      -129 [-167, -76]    45034881876
//	3.7 GiB       1410 / 1804    451 / 518      -959 [-1008, -911]  45034881433
//	7.3 GiB       3152 / 3658    538 / 581     -2615 [-2642, -2589] 45034881366
//
// A full load costs the disk's read of the data; a fast load's login barely moves with it. At 179
// MiB its ~2,500 faults blocked the vCPU 45 ms of the ~400 it adds, and with the state read ahead
// each fault took 5 µs instead of 69 and the login still 325 ms (lab 45035029887). What is left
// is the postcopy itself, which ran 0.8 s: QEMU's eager thread places every 4 KiB page of the RAM
// blocks at their ceilings, 8 GiB in spin's shape, one ioctl each (QEMU 11.2.0-rc0, #519).
const fastAbove = 1536 << 20

// loadsFast is whether a resume of state runs its guest before its memory is read where this
// process opens the userfaultfd device (fastLoad). Tests replace it.
var loadsFast = func(state *os.File, saved Saved) bool {
	return fastLoad(saved.Format, written(state))
}

// fastLoad is whether a state in format with data bytes loads fast where the host grants QEMU a
// userfaultfd: a mapped-ram state, whose pages are at fixed offsets a fault can be served from,
// with more than fastAbove of data.
func fastLoad(format string, data int64) bool {
	return format == FormatMappedRAM && data > fastAbove
}

// userfaultfdDevice is the device a fast load's userfaultfds are made from. Tests point it
// elsewhere.
var userfaultfdDevice = "/dev/userfaultfd"

// userfaultfdSet is the descriptor set a fast load hands QEMU the userfaultfd device in, which a
// restore's command line names (-userfaultfd, qemu/patches/0010). It is above any id QEMU picks
// itself for a set added with none, the lowest it does not have, so no disk's set takes it first.
const userfaultfdSet = 1 << 16

// userfaultfd is the userfaultfd device a resume of state loads fast with, opened for QEMU, or nil
// for a resume that loads it in full. A state loads fast (loadsFast) where this process opens the
// device: QEMU, run as a user of its own with no capability, makes its userfaultfds from nothing
// else, and no other process on the host is granted the device or vm.unprivileged_userfaultfd
// (spin-stack/spin#1711). spin's runner is root and opens it wherever the kernel has it.
//
// The fast load is decided by the device in hand, and not by asking first whether it would open:
// a device asked about and then not opened was a load chosen fast for a QEMU with no device,
// which failed instead of loading in full (#789).
func userfaultfd(state *os.File, saved Saved) *os.File {
	if !loadsFast(state, saved) {
		return nil
	}
	f, err := os.OpenFile(userfaultfdDevice, os.O_RDWR, 0) // mutate-exempt: the mode is read only with O_CREATE, which this has not
	if err != nil {
		return nil
	}
	return f
}

// lendUserfaultfd hands QEMU dev, the userfaultfd device, for the fast load about to start, in
// the set its command line names (userfaultfdSet). QEMU opens the device from the set for each
// userfaultfd it makes and closes it again (qemu/patches/0010), so once takeUserfaultfd removes
// the set QEMU holds none of it: the device makes userfaultfds that see the kernel's own faults
// over QEMU's memory, which a QEMU that loads in full, or has loaded, has no use for (#789).
func (m *QEMU) lendUserfaultfd(ctx context.Context, dev *os.File) error {
	set := userfaultfdSet
	if _, err := qmp.Do(ctx, m.c, qmp.AddFD, qmp.AddFDArgs{File: dev, Set: &set, Opaque: userfaultfdDevice}); err != nil {
		err = fmt.Errorf("handing QEMU the userfaultfd device: %w", err)
		// An add-fd that gave up once its line went out may yet make the set (#1068). Its id is
		// fixed, so it is removed by id, and a refusal of that is a set QEMU never made.
		refused := new(qmp.Error)
		if errors.As(err, &refused) {
			return err
		}
		if taken := answered(ctx, m.takeUserfaultfd); !errors.As(taken, &refused) {
			err = errors.Join(err, taken)
		}
		return err
	}
	return nil
}

// takeUserfaultfd removes the set lendUserfaultfd handed QEMU the device in. A fast load makes its
// one userfaultfd before postcopy-active, and keeps it until the state is all read.
func (m *QEMU) takeUserfaultfd(ctx context.Context) error {
	if _, err := qmp.Do(ctx, m.c, qmp.RemoveFD, qmp.RemoveFDArgs{Set: userfaultfdSet}); err != nil {
		return fmt.Errorf("taking the userfaultfd device back from QEMU: %w", err)
	}
	return nil
}

// Saved is what a checkpoint is besides its state file: what the caller keeps beside the state
// and hands back to Resume.
type Saved struct {
	// Format names how the state file is written. A VM resumes only formats it reads, and
	// says so before reading the file. Checkpoint sets it only on a state that is whole, its
	// migration completed, and returns such a Saved with the error of whatever failed after.
	Format string `json:"format"`
	// From is the machine the checkpoint was taken on, as it said at the checkpoint (VM.Target):
	// what CanResume holds the machine it resumes into to.
	From Target `json:"from"`
	// Added is what the VMM adds again before the state is loaded - the vCPUs and the disks added
	// while the guest ran - in a form only the VMM reads. It is not the machine: From is what the
	// machine was started with.
	Added json.RawMessage `json:"added,omitempty"`
	// Length is the state file's length in bytes as Checkpoint wrote it, which Resume holds the
	// file it is handed to before QEMU reads a byte: a state cut short or partly copied is the
	// checkpoint's own failure, and QEMU's load says only that it failed (#546). It does not
	// catch bytes changed in place. Zero is a checkpoint from before it was recorded, which
	// resumes without the check.
	Length int64 `json:"length,omitempty"`
}

// Checkpoint formats. A QEMU without mapped-ram, or told to load without it, cannot read a
// FormatMappedRAM state whatever the machine is: so the format is recorded with the state (Saved)
// and checked before a byte is read.
const (
	// FormatMappedRAM is QEMU's migration stream with mapped-ram: each RAM page at a fixed
	// offset of the file, which is what lets a load read a page when the guest touches it
	// (loadsFast). The file is sparse, as large as the machine's RAM blocks at their
	// ceilings; what is not written is holes.
	FormatMappedRAM = "qemu-mapped-ram"
	// FormatStream is the stream before it, every page in order: what a checkpoint saved by
	// a spin-machine before mapped-ram is, which still loads, but only in full.
	FormatStream = "qemu-stream"
)

// added is what a QEMU checkpoint adds again before its state is loaded (Saved.Added).
type added struct {
	CPUs  []addedCPU `json:"cpus,omitempty"`
	Disks []hotDisk  `json:"disks,omitempty"`
}

// checkpointBandwidth lifts QEMU's default migration cap, 128 MiB/s, which is meant for a
// network: a checkpoint is a local file.
const checkpointBandwidth = int64(64) << 30

// checkpointDowntime is the pause QEMU plans for, in milliseconds. QEMU stops the guest once what
// is left to write fits in it at the rate it last measured, and writes the rest with the guest
// stopped. Its default, 300, at the ~4 GB/s a save reaches into the page cache, stopped the guest
// part-way through the first pass with 0.8-0.9 GiB of a 1.6 GiB save still to write. At 30, QEMU's
// downtime went from 192 ms to 6, -186 [-189, -184], with the save's total within noise. With a
// writer in the guest, 64 MiB of a 512 MiB set every ~100 ms, it went from 221 ms to 8,
// -213 [-218, -208], and the total rose 39 ms [33, 45] for one more pass (bench, spin's shape
// plugged to 2 GiB, 20 saves an arm interleaved, lab 44940051596, 2026-11-21, #415).
const checkpointDowntime = 30

var (
	migrateOut = qmpdef.Define[migrateArgs, qmp.None]("migrate")
	migrateIn  = qmpdef.Define[migrateArgs, qmp.None]("migrate-incoming")
	// Unstable: they send or read x-defer-disk-flush, the capability qemu/patches adds.
	migrateSetCapabilities   = qmpdef.Define[capabilities, qmp.None]("migrate-set-capabilities", qmpdef.Unstable)
	queryMigrateCapabilities = qmpdef.Define[qmp.None, []capabilityState]("query-migrate-capabilities", qmpdef.Unstable)
	migrateSetParameters     = qmpdef.Define[migrationParameters, qmp.None]("migrate-set-parameters")
	migrateContinue          = qmpdef.Define[migrationState, qmp.None]("migrate-continue")
	migrateCancel            = qmpdef.Define[qmp.None, qmp.None]("migrate_cancel")
	queryMigrate             = qmpdef.Define[qmp.None, Migration]("query-migrate")
	// migrationEvent is sent at each change of a migration's state, either direction, once the
	// events capability is on: every wait on a migration waits on it.
	migrationEvent = qmpdef.DefineEvent[migrationNews]("MIGRATION")
	// resumeEvent is the guest's vCPUs started: by cont, or by a load's run BH.
	resumeEvent = qmpdef.DefineEvent[qmp.None]("RESUME")
)

type migrateArgs struct {
	URI string `json:"uri"`
}

// migrationCapability is a capability of QEMU's migration the machine sets.
type migrationCapability string

const (
	mappedRAM             migrationCapability = "mapped-ram"
	pauseBeforeSwitchover migrationCapability = "pause-before-switchover"
	postcopyRAM           migrationCapability = "postcopy-ram"
	multifd               migrationCapability = "multifd"
	events                migrationCapability = "events"
	deferDiskFlush        migrationCapability = "x-defer-disk-flush"
)

type capabilities struct {
	Capabilities []capabilityState `json:"capabilities"`
}

type capabilityState struct {
	Capability migrationCapability `json:"capability"`
	State      bool                `json:"state"`
}

// migrationParameters are the parameters the machine sets: each left as it was when not given.
type migrationParameters struct {
	MaxBandwidth    int64 `json:"max-bandwidth,omitempty"`
	DowntimeLimit   int64 `json:"downtime-limit,omitempty"`
	MultifdChannels int   `json:"multifd-channels,omitempty"`
}

// MigrationStatus is a state of a migration, of the ones the machine waits on or refuses. The one
// exported is the one its callers tell apart. QEMU has others, which are passed on as they are.
type MigrationStatus string

const (
	preSwitchover MigrationStatus = "pre-switchover"
	// PostcopyActive is a fast resume whose guest runs while QEMU still reads its state.
	PostcopyActive MigrationStatus = "postcopy-active"
	completed      MigrationStatus = "completed"
	failed         MigrationStatus = "failed"
	cancelled      MigrationStatus = "cancelled"
)

func init() {
	qmpdef.Enum(mappedRAM, pauseBeforeSwitchover, postcopyRAM, multifd, events)
	// Asked for only when query-migrate-capabilities lists it (Checkpoint): a released QEMU may
	// not have it.
	qmpdef.Probed(deferDiskFlush)
	qmpdef.Enum(preSwitchover, PostcopyActive, completed, failed, cancelled)
}

type migrationState struct {
	State MigrationStatus `json:"state"`
}

// Migration is what QEMU says of the machine's migration: a checkpoint it writes, or a state it
// loads.
type Migration struct {
	Status MigrationStatus `json:"status"`
	// ErrorDesc is why a migration failed.
	ErrorDesc string `json:"error-desc"`
	// Downtime and TotalTime are in milliseconds.
	Downtime  int64 `json:"downtime"`
	TotalTime int64 `json:"total-time"`
	RAM       struct {
		Transferred int64 `json:"transferred"`
		Total       int64 `json:"total"`
	} `json:"ram"`
}

// Migration is what QEMU says of the machine's migration now. A caller that adopts a machine it
// did not resume asks it whether a fast load still reads its state (PostcopyActive), which Loaded
// does not know of a load another client started.
func (m *QEMU) Migration(ctx context.Context) (Migration, error) {
	info, err := qmp.Do(ctx, m.c, queryMigrate, qmp.None{})
	if err != nil {
		return Migration{}, fmt.Errorf("asking the machine's migration: %w", err)
	}
	return info, nil
}

// Cost is what a checkpoint cost the guest.
type Cost struct {
	// Paused is QEMU's downtime: from the guest's stop to the migration's end, the seal and the
	// last of the RAM included. The guest stays stopped until Continue, 6 ms p50 more (laptop,
	// 1.6 GiB written, 2026-11-21, #399).
	Paused time.Duration
	// Total is how long the save took, from its start to its end.
	Total time.Duration
	// RAM is how many bytes of the guest's memory were written.
	RAM int64
}

// migrationNews is MIGRATION's data.
type migrationNews struct {
	Status MigrationStatus `json:"status"`
}

// ended is whether a migration in st has ended without completing.
func ended(st MigrationStatus) bool { return st == failed || st == cancelled }

// expectMigration starts listening for the migration reaching one of states, or ending without
// completing. Armed before the command that moves the migration, it misses no state: QEMU can
// send one before its answer.
func (m *QEMU) expectMigration(states ...MigrationStatus) *qmp.Expected[migrationNews] {
	return qmp.Expect(m.c, migrationEvent, func(n migrationNews) bool {
		return slices.Contains(states, n.Status) || ended(n.Status)
	})
}

// saving is the state x waited for in a save, or an error for a save that ended without
// completing, with QEMU's reason: the event carries the state alone, and query-migrate the reason,
// which a saving QEMU keeps.
func (m *QEMU) saving(ctx context.Context, x *qmp.Expected[migrationNews]) (MigrationStatus, error) {
	n, err := x.Wait(ctx)
	if err != nil || !ended(n.Status) {
		return n.Status, err
	}
	info, err := qmp.Do(ctx, m.c, queryMigrate, qmp.None{})
	if err != nil {
		return "", fmt.Errorf("the migration %s, and asking why: %w", n.Status, err)
	}
	return "", fmt.Errorf("the migration %s: %s", n.Status, cmp.Or(info.ErrorDesc, "QEMU said nothing more"))
}

// loading returns once x matched, or an error for a load that failed.
func loading(ctx context.Context, x *qmp.Expected[migrationNews]) error {
	n, err := x.Wait(ctx)
	if err != nil {
		return err
	}
	return loadEnded(n.Status)
}

// loadEnded is the error for a load in st, nil unless it ended without completing.
//
// A loading QEMU has no reason to give its monitor: it exits once a load fails (migrate-incoming's
// exit-on-error, on by default), right after MIGRATION{failed}, and says why on its stderr. QEMU
// 11.2.0-rc0 given half a state sent setup, active and failed, printed "Unknown ramblock" and
// exited, and the query-migrate after the event found the connection reset
// (TestACheckpointIsWaitedOnByItsEvents, 2026-11-21).
//
// It is not a *Refusal: nothing a loading QEMU says tells a state no QEMU can load from a host
// that failed it. MIGRATION carries the status alone, and every failure of the load ends on one
// label, process_incoming_migration_co's fail, whose reason goes only to stderr: a section QEMU
// rejects, the file ending early and the host's read failing (qemu_fill_buffer makes both -EIO),
// and userfaultfd refused to a fast load's postcopy setup (QEMU 11.2.0-rc0).
func loadEnded(st MigrationStatus) error {
	if ended(st) {
		return fmt.Errorf("the load %s; QEMU exits on a failed load and says why on its stderr", st)
	}
	return nil
}

// Checkpoint saves the machine to a file in FormatMappedRAM, its memory written by save.Channels
// threads, DefaultChannels when it names none.
//
// pause-before-switchover stops the migration with the guest paused and the disks quiet, before
// the RAM still to write and the device state are written: seal runs there. QEMU stops the guest
// once what is left fits in checkpointDowntime. The vCPUs and disks
// added while the machine ran are read before the migration starts, because QEMU refuses a query
// of some of them once one is under way. The machine's record is read while it runs: QEMU answers
// its monitors while it writes the guest's RAM.
//
// Its Cost is what QEMU reports of the migration once it has completed, asked once after it: the
// state still says what the save cost. A checkpoint is not on either goal number's clock.
//
// Checkpoint returns with the machine Postmigrate, for Hold or Continue (finished).
//
// Checkpoint returns the Saved of a migration that completed even with an error, when what follows
// it fails (Saved.Format): the release of the state's descriptor set, after which a QEMU that did
// not answer (ErrNoAnswer) is asked nothing more, the cost, or the wait to leave finish-migrate.
// The one completed state it does not return is one whose record QEMU never gave, which no
// machine can be shown to resume.
// Its caller keeps such a state, and stops a machine that did not answer; after any other error
// it continues or holds the machine, which QEMU refuses until it leaves finish-migrate
// (spin-stack/spin#3350).
//
// Checkpoint does not sync the state to its disk, and QEMU does not either: what the page cache
// still holds when it returns is the caller's to fdatasync, after Continue. A sync inside seal
// keeps the guest stopped while the disk writes, 275 ms p50 at 1.6 GiB, and syncing every 100 ms
// while QEMU writes only shortens that to 167; syncing after Continue took 2-3 ms, the kernel
// having written the rest during the save (laptop, ext4, 2026-11-21, docs/memory-and-disk.md).
// On a busy disk that sync, or the state's first close, which ext4 makes write back a file QEMU
// truncated, takes as long as the disk needs: up to 75 s on a laptop with its disk busy and its
// swap full. The machine runs meanwhile, and a plug sent then reaches the guest at once. A caller
// that holds the machine's next command behind the close holds the workspace's growth with it,
// as a test did in #433.
//
// Nor does it sync the disks. QEMU drains them at the stop, so every flush the guest asked for is
// on the disk, and then defers its own flushes to the host's disk until the guest runs again
// (x-defer-disk-flush, qemu/patches): the stop's, the seal's blockdev-snapshot and cont's
// activation write to the page cache, and the guest's next flush forces them. A caller that keeps
// the checkpoint's disk syncs it with the state, after Continue. On a host whose disk other
// writers keep busy, the stop's fdatasync of the overlay held the guest stopped for it (#426).
// A QEMU without the patch, as v20261121.01 and every release before it ship, refuses the
// capability: it is asked for only when query-migrate-capabilities lists it, and such a QEMU
// checkpoints as it did before, the stop's flush on the host's disk.
func (m *QEMU) Checkpoint(ctx context.Context, to *os.File, save SaveOptions, seal func(context.Context) error) (Saved, Cost, error) {
	var a added
	var err error
	if a.CPUs, err = m.addedCPUs(ctx); err != nil {
		return Saved{}, Cost{}, fmt.Errorf("checkpointing: %w", err)
	}
	if a.Disks, err = m.hotDisks(ctx); err != nil {
		return Saved{}, Cost{}, fmt.Errorf("checkpointing: %w", err)
	}
	again, err := json.Marshal(a)
	if err != nil {
		return Saved{}, Cost{}, fmt.Errorf("checkpointing: recording what was added: %w", err)
	}
	channels := save.channels()
	caps := map[migrationCapability]bool{mappedRAM: true, pauseBeforeSwitchover: true, postcopyRAM: false, multifd: channels > 1, events: true}
	offered, err := qmp.Do(ctx, m.c, queryMigrateCapabilities, qmp.None{})
	if err != nil {
		return Saved{}, Cost{}, fmt.Errorf("checkpointing: %w", err)
	}
	if slices.ContainsFunc(offered, func(c capabilityState) bool { return c.Capability == deferDiskFlush }) {
		caps[deferDiskFlush] = true
	}
	if err := m.setCapabilities(ctx, caps); err != nil {
		return Saved{}, Cost{}, fmt.Errorf("checkpointing: %w", err)
	}
	params := migrationParameters{MaxBandwidth: checkpointBandwidth, DowntimeLimit: checkpointDowntime}
	if channels > 1 {
		params.MultifdChannels = channels
	}
	if _, err := qmp.Do(ctx, m.c, migrateSetParameters, params); err != nil {
		return Saved{}, Cost{}, fmt.Errorf("checkpointing: %w", err)
	}
	at := m.expectMigration(preSwitchover, completed)
	defer at.Stop()
	var completedAt time.Time
	var wrote bool
	writing := func() error {
		tell(save.Phases, SaveStarted{At: time.Now()})
		stop := m.progress(ctx, save.Phases)
		defer stop()
		// Read before the migration, the record's round trips made `spin-machine save` 7.0 and
		// 10.6 ms slower (bench, lab 44866054104); read here they overlap the RAM being written,
		// and the record is the same (laptop, 2026-11-21). Target keeps what it read, and is
		// asked again below, where an error counts.
		_, _ = m.Target(ctx)
		var err error
		completedAt, err = m.switchover(ctx, at, seal, stop, save.Phases)
		wrote = err == nil
		return err
	}
	// A migration left at pre-switchover holds the guest paused with nobody to continue it; a
	// cancel with none running succeeds.
	cancelling := func(ctx context.Context) error {
		_, err := qmp.Do(ctx, m.c, migrateCancel, qmp.None{})
		return err
	}
	released := m.migrate(ctx, migrateOut, to, os.O_WRONLY, writing, cancelling)
	if !wrote {
		return Saved{}, Cost{}, fmt.Errorf("checkpointing: %w", released)
	}
	// The migration completed, so the state is whole: from here a failure comes with it.
	st, err := to.Stat()
	if err != nil {
		return Saved{}, Cost{}, fmt.Errorf("checkpointing: reading the length of the state it wrote: %w", err)
	}
	// A QEMU that did not answer the release of the state's set, or is gone, is asked nothing
	// more, and what the checkpoint cost is not known. One that refused it answers still.
	asked := !errors.Is(released, ErrNoAnswer) && !errors.Is(released, qmp.ErrClosed)
	// A state is resumable only with its record (CanResume): one QEMU never gave, during the
	// migration or now, is not returned. Target asks again only for a record it does not have.
	if asked {
		if _, err := m.Target(ctx); err != nil {
			return Saved{}, Cost{}, fmt.Errorf("checkpointing: %w", errors.Join(released, err))
		}
	}
	if m.record == nil {
		return Saved{}, Cost{}, fmt.Errorf("checkpointing: %w", released)
	}
	saved := Saved{Format: FormatMappedRAM, From: *m.record, Added: again, Length: st.Size()}
	if !asked {
		return saved, Cost{}, fmt.Errorf("checkpointing: %w", released)
	}
	var cost Cost
	info, err := qmp.Do(ctx, m.c, queryMigrate, qmp.None{})
	if err == nil {
		cost = Cost{Paused: time.Duration(info.Downtime) * time.Millisecond, Total: time.Duration(info.TotalTime) * time.Millisecond, RAM: info.RAM.Transferred}
	} else {
		err = fmt.Errorf("reading what it cost: %w", err)
	}
	if finishErr := m.finished(ctx); finishErr != nil || err != nil || released != nil {
		return saved, cost, fmt.Errorf("checkpointing: %w", errors.Join(released, err, finishErr))
	}
	tell(save.Phases, SaveCompleted{At: completedAt, Cost: cost})
	m.leave(save.Phases, 0) // mutate-exempt: Hold and Continue end a checkpoint's phases, and neither tells the data
	return saved, cost, nil
}

// finishPoll is how long finished waits between two asks. QEMU leaves finish-migrate as soon as its
// migration thread takes the BQL back, which the monitor's commands hold in turn.
const finishPoll = time.Millisecond

// finished returns once QEMU has left finish-migrate, which it does after it said completed, or
// once ctx ends the query-status it is waiting on.
//
// QEMU 11.2.0-rc0's migration thread sends MIGRATION{completed} and lets the BQL go
// (migration_completion_end), and moves the run state to postmigrate only once it has the BQL
// again (migration_iteration_finish). cont is refused in between ("Migration is not finalized
// yet"), and blockdev-set-active is not, leaving a Hold that is not postmigrate. No event marks
// the move, so the run state is asked for, in the common case once. Before this wait, a Continue
// right after Checkpoint was refused once in about 235 checkpoints with a writer in the guest, and
// in 102 of 300 with QEMU sharing two busy host CPUs (laptop, 2026-11-21, #421).
func (m *QEMU) finished(ctx context.Context) error {
	for {
		st, err := m.Status(ctx)
		if err != nil {
			return fmt.Errorf("waiting for QEMU to leave %s: %w", finishMigrate, err)
		}
		if st != finishMigrate {
			return nil
		}
		time.Sleep(finishPoll)
	}
}

// switchover runs seal at pre-switchover, waits for the migration to complete and returns when
// the host learned it had. at is the wait for pre-switchover, armed before the migration started.
// stop ends the progress before the guest is told stopped, so that p is told one phase at a time.
func (m *QEMU) switchover(ctx context.Context, at *qmp.Expected[migrationNews], seal func(context.Context) error, stop func(), p func(Phase)) (time.Time, error) {
	st, err := m.saving(ctx, at)
	if err != nil {
		return time.Time{}, err
	}
	// pause-before-switchover stops every save there, so a completion first is a QEMU that skipped
	// the pause: its state is whole and no seal made the disks match it (#1008). completed stays
	// among the states waited for so that such a save fails now and not at its context's end.
	if st == completed {
		return time.Time{}, errors.New("the migration completed without stopping at pre-switchover, so the seal never ran")
	}
	stop()
	sealing := time.Now()
	tell(p, GuestStopped{At: sealing})
	if err := seal(ctx); err != nil {
		return time.Time{}, fmt.Errorf("sealing: %w", err)
	}
	tell(p, Sealed{At: time.Now(), Took: time.Since(sealing)})
	done := m.expectMigration(completed)
	defer done.Stop()
	if _, err := qmp.Do(ctx, m.c, migrateContinue, migrationState{State: preSwitchover}); err != nil {
		return time.Time{}, err
	}
	_, err = m.saving(ctx, done)
	return time.Now(), err
}

func (m *QEMU) setCapabilities(ctx context.Context, caps map[migrationCapability]bool) error {
	var list []capabilityState
	for _, c := range slices.Sorted(maps.Keys(caps)) {
		list = append(list, capabilityState{Capability: c, State: caps[c]})
	}
	if _, err := qmp.Do(ctx, m.c, migrateSetCapabilities, capabilities{Capabilities: list}); err != nil {
		return fmt.Errorf("setting the migration's capabilities: %w", err)
	}
	return nil
}

// migrate runs migrate or migrate-incoming over f, handed to QEMU as a descriptor set, and then
// done, which waits for the migration. The set is removed once done returns, not once the command
// is in: a multifd channel opens the file again from the set, and a save's channels open theirs on
// QEMU's migration thread, after the command has returned. QEMU frees the set when it closes the
// last descriptor it took from it.
//
// A migration that failed is undone, when undo is not nil and QEMU did not refuse it, and its set
// removed by unwind, whose bound is its own: ctx may be what ended it.
//
// f is reopened for access, because QEMU takes from a set only a descriptor whose access mode
// is the one it opens the file with - write-only to save, read-only to load ("Failed to find file
// descriptor with matching flags") - and the caller's file need not be either.
func (m *QEMU) migrate(ctx context.Context, command qmp.Command[migrateArgs, qmp.None], f *os.File, access int, done func() error, undo func(context.Context) error) error {
	if f == nil {
		return errors.New("no file for the state")
	}
	g, err := os.OpenFile(fmt.Sprintf("/proc/self/fd/%d", f.Fd()), access, 0) // mutate-exempt: the mode is read only with O_CREATE, which access never has
	if err != nil {
		return fmt.Errorf("reopening the state's file for QEMU: %w", err)
	}
	// QEMU holds its own copy and closes it first, so g's close is the file's last, and it is left
	// to a goroutine. QEMU truncates a state it writes, and ext4 then writes the file's dirty pages
	// back on its last close (auto_da_alloc). Closed here, before Checkpoint returned, that kept a
	// 1.6 GiB checkpoint's guest stopped 238 ms p50 from QEMU's completion to cont's return, and
	// 6 ms closed apart; the caller's sync after Continue takes that time instead (laptop ext4,
	// 16 saves an arm interleaved, 2026-11-21, #399).
	defer func() { go func() { _ = g.Close() }() }()
	set, err := qmp.Do(ctx, m.c, qmp.AddFD, qmp.AddFDArgs{File: g, Opaque: stateOpaque})
	if err != nil {
		err = fmt.Errorf("handing state to QEMU: %w", err)
		if refused := new(qmp.Error); errors.As(err, &refused) {
			return err
		}
		return errors.Join(err, answered(ctx, m.forgetStates))
	}
	_, err = qmp.Do(ctx, m.c, command, migrateArgs{URI: "file:" + set.Path()})
	if refused := new(qmp.Error); errors.As(err, &refused) {
		// A migrate QEMU refused started nothing to undo, and the migration QEMU may have is
		// another's, a second checkpoint's, which an undo would cancel under it (#1117).
		undo = nil
	} else if err == nil {
		err = done()
	}
	if err != nil {
		return errors.Join(err, m.unwind(ctx, set.Set, undo))
	}
	return answered(ctx, func(ctx context.Context) error { return m.removeSet(ctx, set.Set) })
}

// stateOpaque is what a state's descriptor set says it is in query-fdsets, which forgetStates
// finds it by.
const stateOpaque = "state"

// forgetStates lets go of every set QEMU holds a state in. An add-fd that gave up once its line
// had gone out leaves a set whose id nobody learns, its answer dropped (qmp.Do), and the client
// sends nothing more until QEMU has answered a command that carries a descriptor, so a query sent
// after it finds that set (#1068). A machine runs one migration at a time, so a state's set found
// here is that one's, or one an earlier migration left.
func (m *QEMU) forgetStates(ctx context.Context) error {
	sets, err := qmp.Do(ctx, m.c, qmp.QueryFDSets, qmp.None{})
	if err != nil {
		return err
	}
	var errs []error
	for _, s := range sets {
		for _, fd := range s.FDs {
			if fd.Opaque == stateOpaque {
				errs = append(errs, m.removeSet(ctx, s.ID))
				break
			}
		}
	}
	return errors.Join(errs...)
}

func (m *QEMU) removeSet(ctx context.Context, set int) error {
	_, err := qmp.Do(ctx, m.c, qmp.RemoveFD, qmp.RemoveFDArgs{Set: set})
	return err
}

// ErrNoAnswer is a QEMU whose monitor did not answer, within answerWait or the caller's deadline if
// that is later, what a checkpoint or a resume asked of it to let go of a descriptor or to undo a
// migration that failed (answered), what an attach asked to hand it an image or to undo the attach,
// or what a detach asked to let go of one: its main loop is held at least that long, the guest may be
// paused with no one to continue it, and the caller stops the machine, as Process.Stop does one
// that does not answer in the same time. Checkpoint, Resume, AttachDisk, DetachDisk and Boot can
// return it; Checkpoint returns it with the Saved of a migration that completed before QEMU stopped
// answering.
var ErrNoAnswer = errors.New("QEMU did not answer")

// answered asks command of QEMU on a context of its own, which ends answerWait from now, as
// Process.Stop bounds each command, or at the caller's deadline when that is later, and in any
// case answerWait after the caller's context ends: what lets go
// of a descriptor, or undoes a migration, is asked whether or not the caller's context has ended,
// which may be what ended the migration, and on which QEMU would be sent nothing, keeping the
// descriptor for its life (#1011, #1068).
func answered(ctx context.Context, command func(context.Context) error) error {
	until := time.Now().Add(answerWait)
	if d, ok := ctx.Deadline(); ok && d.After(until) {
		until = d
	}
	asked, cancel := context.WithDeadline(context.WithoutCancel(ctx), until)
	defer cancel()
	return outlive(ctx, asked, cancel, command)
}

// heard asks command of QEMU on ctx, and past its end for answerWait more, as answered does, but
// with no bound of its own while ctx lasts: for a command whose answer names what QEMU made, an
// add-fd's set, which a caller that gave up before the answer could never let go of.
func heard(ctx context.Context, command func(context.Context) error) error {
	asked, cancel := context.WithCancel(context.WithoutCancel(ctx))
	defer cancel()
	return outlive(ctx, asked, cancel, command)
}

// outlive runs command on asked, which cancel ends answerWait after ctx does.
func outlive(ctx, asked context.Context, cancel func(), command func(context.Context) error) error {
	// Started stopped: it runs answerWait after the caller's context ends, if it ends first. A
	// cancel after the ask is over cancels nothing.
	after := time.AfterFunc(time.Hour, cancel)
	after.Stop()
	stop := context.AfterFunc(ctx, func() { after.Reset(answerWait) })
	defer func() { stop(); after.Stop() }()
	err := command(asked)
	if err != nil && asked.Err() != nil {
		return fmt.Errorf("%w within %s of its own or of the caller's end: %v", ErrNoAnswer, answerWait, err)
	}
	return err
}

// unwind undoes a migration that failed and lets go of the state's set, each answered on its own
// bound. The set's removal is asked after an undo that went unanswered too, since QEMU answers its
// monitor's commands in order and one slower than the bound may yet run both.
func (m *QEMU) unwind(ctx context.Context, set int, undo func(context.Context) error) error {
	var undoErr error
	if undo != nil {
		undoErr = answered(ctx, undo)
	}
	return errors.Join(undoErr, answered(ctx, func(ctx context.Context) error { return m.removeSet(ctx, set) }))
}

// Resume loads a checkpoint into a machine started with Spec.Restore, once CanResume(saved, here)
// allows it. That comes first, so a checkpoint of another machine is refused before QEMU is asked
// anything, and before a byte of its state is read.
//
// here is this machine's Target, and Resume trusts it: it does not ask QEMU. The caller is
// responsible for here describing this machine. spin reads it once, when its runner starts, with
// ReadTarget of the Spec it resumes workspaces into, and holds each machine of its pool to it
// once, when it starts it (spin-stack/spin#1416). A caller with no such constant asks
// Target first. Read here, the record cost restore-first's first login +4.3 ms [+0.2, +7.5] with
// the state on the disk and +8.2 [+6.2, +10.8] from the page cache (bench, lab 44868324811,
// 2026-11-21), and no part of it could leave the clock: QEMU's main loop is busy from its exec to
// the load's end, and QEMU answers no monitor while it loads a state.
//
// A state over fastAbove loads fast where the host allows it (loadsFast): QEMU 11.2's fast
// snapshot load (docs/devel/migration/fast-snapshot-load.rst), mapped-ram and postcopy-ram on a
// file: URI, the guest running once its device state is in while userfaultfd serves its faults
// from the file and an eager thread reads the rest. It returns once QEMU runs the guest, after
// postcopy-active, and Loaded says when the state is all read. The guest's faults are taken in
// the kernel, which an unprivileged UFFD_USER_MODE_ONLY descriptor does not see, so QEMU needs a
// full userfaultfd, which it makes from the device Resume hands it for the load and takes back
// before it returns (userfaultfd). A QEMU that loads in full is never handed the device.
//
// A *Refusal in its error is the checkpoint itself: CanResume's, a state file of another length
// than Saved.Length, a format this QEMU does not read, or a Saved.Added it cannot read. Every other error, a load that failed among them
// (loadEnded), may be this host or this try, and is not typed.
func (m *QEMU) Resume(ctx context.Context, state *os.File, saved Saved, here Target, load LoadOptions, disks ...Disk) (err error) {
	if err := CanResume(saved, here); err != nil {
		return fmt.Errorf("resuming: %w", err)
	}
	if err := holdsWhatWasWritten(state, saved); err != nil {
		return fmt.Errorf("resuming: %w", err)
	}
	dev := userfaultfd(state, saved)
	fast := dev != nil
	if fast {
		defer func() { _ = dev.Close() }()
	}
	channels := load.channels(saved.Format, fast)
	caps := map[migrationCapability]bool{pauseBeforeSwitchover: false, events: true}
	switch {
	case saved.Format == FormatMappedRAM:
		caps[mappedRAM] = true
		caps[postcopyRAM] = fast
		caps[multifd] = channels > 1
	case saved.Format == FormatStream && channels > 1:
		return errors.New("resuming: a stream checkpoint is one sequence of pages, which one thread reads")
	case saved.Format == FormatStream:
		caps[mappedRAM] = false
	default:
		// CanResume refused it already unless here says it reads a format this QEMU does not.
		return fmt.Errorf("resuming: %w", &Refusal{[]Difference{{Part: "format", Checkpoint: saved.Format, Here: FormatMappedRAM + " " + FormatStream, Rule: Reads}}})
	}
	if prefetches(saved, fast) {
		prefetch(state)
	}
	var again added
	if len(saved.Added) > 0 {
		if err := json.Unmarshal(saved.Added, &again); err != nil {
			return fmt.Errorf("resuming: %w", &Refusal{[]Difference{{Part: "added", Checkpoint: "unreadable: " + err.Error(), Rule: Reads}}})
		}
	}
	st, err := m.Status(ctx)
	if err != nil {
		return fmt.Errorf("resuming: %w", err)
	}
	if st != Inmigrate {
		return fmt.Errorf("resuming into a machine that is %s: only one started with Spec.Restore takes a checkpoint", st)
	}
	if err := m.bindAll(ctx, disks, again.Disks); err != nil {
		return fmt.Errorf("resuming: %w", err)
	}
	// The disks are taken here, before a byte of the state is read. QEMU adds a held machine's
	// nodes inactive and takes them where it runs the guest, and when it cannot it leaves the
	// guest stopped and tells the monitor nothing: the load completes, no RESUME comes, and the
	// run state stays inmigrate (QEMU 11.2.0-rc0, migration_block_activate(NULL) in both run
	// BHs). A lock on an image that another process held did that to a fast load in compat, and
	// to a full one on purpose (#459). Taken here, QEMU's reason is Resume's error, and the run BHs
	// find every node active.
	if _, err := qmp.Do(ctx, m.c, blockdevSetActive, activeArgs{Active: true}); err != nil {
		return fmt.Errorf("resuming: taking the machine's disks: %w", err)
	}
	for _, c := range again.CPUs {
		args, err := c.deviceArgs()
		if err != nil {
			return fmt.Errorf("resuming: %w", err)
		}
		if _, err := qmp.Do(ctx, m.c, deviceAdd, args); err != nil {
			return fmt.Errorf("resuming: adding vCPU %s: %w", c.ID, err)
		}
	}
	lent := false
	if fast {
		if err := m.lendUserfaultfd(ctx, dev); err != nil {
			return fmt.Errorf("resuming: %w", err)
		}
		lent = true
		defer func() {
			if lent { // a resume that failed with QEMU holding the device
				err = errors.Join(err, answered(ctx, m.takeUserfaultfd))
			}
		}()
	}
	if err := m.setCapabilities(ctx, caps); err != nil {
		return fmt.Errorf("resuming: %w", err)
	}
	if channels > 1 {
		if _, err := qmp.Do(ctx, m.c, migrateSetParameters, migrationParameters{MultifdChannels: channels}); err != nil {
			return fmt.Errorf("resuming: %w", err)
		}
	}
	until := []MigrationStatus{completed}
	if fast {
		until = append(until, PostcopyActive)
	}
	running := m.expectMigration(until...)
	defer running.Stop()
	resumed := qmp.Expect(m.c, resumeEvent, nil)
	defer resumed.Stop()
	var data int64
	if load.Phases != nil {
		data = written(state)
	}
	loaded := func() error {
		tell(load.Phases, LoadStarted{At: time.Now()})
		if err := loading(ctx, running); err != nil {
			return err
		}
		if !fast {
			tell(load.Phases, StateLoaded{At: time.Now(), Bytes: data})
		}
		return nil
	}
	if err := m.migrate(ctx, migrateIn, state, os.O_RDONLY, loaded, nil); err != nil {
		return fmt.Errorf("resuming: %w", err)
	}
	// At postcopy-active QEMU has made the one userfaultfd a fast load uses, and the device goes
	// back while QEMU's main loop starts the guest, which Resume waits for next.
	if fast {
		lent = false
		if err := answered(ctx, m.takeUserfaultfd); err != nil {
			return fmt.Errorf("resuming: %w", err)
		}
	}
	if !fast {
		if err := m.runLoaded(ctx); err != nil {
			return fmt.Errorf("resuming: %w", err)
		}
	}
	// A fast load says postcopy-active and then starts the guest from a BH on QEMU's main loop
	// (QEMU 11.2.0-rc0, qemu_loadvm_run_fast_snapshot_load), so the guest runs at RESUME and not
	// before: #459's guest, which never ran, was told running at postcopy-active (#465). A full
	// load's RESUME came before completed, or with cont's answer.
	if _, err := resumed.Wait(ctx); err != nil {
		return fmt.Errorf("resuming: waiting for QEMU to run the guest: %w", err)
	}
	tell(load.Phases, GuestRunning{At: time.Now()})
	if fast {
		m.leave(load.Phases, data)
	}
	return nil
}

// holdsWhatWasWritten refuses a state whose length is not the one its checkpoint recorded
// (Saved.Length), a *Refusal: QEMU reads a state cut short until it ends, then exits with the
// reason on its stderr and the monitor told only that the load failed, which a host's failed
// read says too (QEMU 11.2.0-rc0, process_incoming_migration_co's fail: label, #546). A file
// that cannot be asked its length is this host's, and not typed.
func holdsWhatWasWritten(state *os.File, saved Saved) error {
	if saved.Length == 0 {
		return nil
	}
	st, err := state.Stat()
	if err != nil {
		return fmt.Errorf("reading the state's length: %w", err)
	}
	if st.Size() != saved.Length {
		return &Refusal{[]Difference{{Part: "state length", Checkpoint: strconv.FormatInt(saved.Length, 10), Here: strconv.FormatInt(st.Size(), 10), Rule: Same}}}
	}
	return nil
}

// runLoaded runs a fully loaded guest that QEMU left stopped. QEMU runs it before it says
// completed when it was saved running, and leaves it stopped when it was saved stopped, carrying
// the source's run state across. Any other state is a guest that will not run.
func (m *QEMU) runLoaded(ctx context.Context) error {
	st, err := m.Status(ctx)
	switch {
	case err != nil:
		return err
	case st == Paused:
		return m.Continue(ctx)
	case st != Running:
		return fmt.Errorf("the load completed and left the machine %s", st)
	}
	return nil
}

// ReadAhead starts reading state into the page cache, when Resume would read it in full, and
// returns at once. Resume calls it too, once it holds the machine's monitor. A restore that starts
// QEMU itself holds the state ~20 ms before QEMU answers its monitor, and calling ReadAhead then
// runs the read beside QEMU's start instead of after it.
//
// Call it there for a state on a local disk, and not for one on a volume that limits its requests:
// Resume's own call comes while the first is still reading. A resume out of the page cache took
// 3.2 ms less [2.0, 4.9] on local NVMe, in as many requests. On EBS it made 14% more: 7.0 ms less
// [4.4, 9.1] on a rested volume, and 109 ms more [97, 122] on one with its burst spent (spin's
// resume, 100 a side each, #1227). A state already in the page cache gains nothing.
//
// It reads ahead a state that would load in full wherever it is resumed, and leaves to Resume a
// state that loads fast where the host grants QEMU a userfaultfd: Resume reads it ahead where the
// device does not open (userfaultfd), and only Resume opens it.
func ReadAhead(state *os.File, saved Saved) {
	if prefetches(saved, loadsFast(state, saved)) {
		prefetch(state)
	}
}

// prefetches is whether a resume reads the state ahead: only a full load of a mapped-ram state.
// A stream state is read once, in order, by the load itself. A fast load's guest faults pages in
// faster than a read in the file's order reaches them: read ahead, a 3.7 GiB state's faults took
// 78 µs against 85 and its login 436 ms against 458, p95 713 against 490 (bench, spin's shape,
// 10 a side, lab 45035048486, 2026-11-22, #470).
func prefetches(saved Saved, fast bool) bool {
	return saved.Format == FormatMappedRAM && !fast
}

// prefetch asks the kernel to start reading the state's data into the page cache, extent by
// extent, while the machine is still being told what to load: the load reads every page of data
// anyway, and from a state out of the page cache it waits on the disk. QEMU's channels share one
// open file and its readahead, and each reads the pages it is handed in turn; asked for here, the
// data is read in the file's order, in large requests, from the moment Resume starts.
//
// It is best effort and returns at once: data the kernel does not read ahead is read by the load
// as before.
//
// Four goroutines ask, each for every fourth piece. One asking alone left a restore from the disk
// 6 ms behind the same restore from the page cache, and four made the two equal (restore-first's
// login −6.2 ms [−9.1, −4.3], bench, 30 a side, lab 44976924478). Each request is a syscall that
// allocates the pages and submits their read, and one goroutine making them in turn was slower
// than the disk.
func prefetch(state *os.File) {
	const prefetchChunk = 128 << 10 // mutate-exempt: the size of each request is speed, not what is read; the loop asks for every byte of each extent whatever it is
	f, err := os.Open(fmt.Sprintf("/proc/self/fd/%d", state.Fd()))
	if err != nil {
		return
	}
	const askers = 4 // mutate-exempt: how many ask is speed, not what is read; the pieces of each extent are shared out among them whatever their number
	var left sync.WaitGroup
	left.Add(askers)
	go func() {
		left.Wait()
		_ = f.Close()
	}()
	for i := range int64(askers) {
		go func() {
			defer left.Done()
			fd := int(f.Fd())
			for off := int64(0); ; { // mutate-exempt: SEEK_DATA from 1 finds the data the page at 0 starts, so a start of 1 reads the same pages
				start, err := unix.Seek(fd, off, unix.SEEK_DATA)
				if err != nil {
					return
				}
				end, err := unix.Seek(fd, start, unix.SEEK_HOLE)
				if err != nil {
					return
				}
				// The kernel reads at most the device's readahead window of one request (128 KiB
				// unless the disk says more) and drops the rest, so the extent is asked for in pieces.
				first := start + i*prefetchChunk // mutate-exempt: starting i pieces before the extent instead hands each goroutine the same pieces, four apart, so every piece is still asked for
				for off = first; off < end; off += askers * prefetchChunk {
					_ = unix.Fadvise(fd, off, min(prefetchChunk, end-off), unix.FADV_WILLNEED) // mutate-exempt: past the extent's end a request reads the hole after it, which holds nothing; what is read of the data is the same
				}
				// The last stride can end past a short hole, inside the next extent.
				off = end
			}
		}()
	}
}

// Loaded returns once the load is complete, which it may be before Loaded is called: the client
// keeps the last MIGRATION it saw, and the wait is armed before that is read, so a completion
// between the two is in one or the other.
func (m *QEMU) Loaded(ctx context.Context) error {
	done := m.expectMigration(completed)
	defer done.Stop()
	var err error
	if n, ok := qmp.Last(m.c, migrationEvent); ok && (n.Status == completed || ended(n.Status)) {
		err = loadEnded(n.Status)
	} else {
		err = loading(ctx, done)
	}
	if err != nil {
		return fmt.Errorf("finishing the load: %w", err)
	}
	then, data := m.last()
	tell(then, StateLoaded{At: time.Now(), Bytes: data})
	return nil
}
