// Package update holds the self-update's state machine (plan 0002 M7b; plan 0010):
// DATA/update.json, who may act on it, and the steps a starting binary takes before
// it opens the database (count the attempt, roll back, swap the old binary back).
//
// Phases: trial -> done, or trial -> rolling_back -> rolled_back. Every write is
// atomic (temp file, fsync, rename, directory fsync) and each phase is written
// before the step it guards. A binary acts on the file only when it is addressed
// to it; in every other case it ignores the file.
//
// Nothing here runs at package load or starts a goroutine.
package update

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"syscall"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/audit"
	"github.com/Docker-Hunterpedia/serverdock/internal/datadir"
	"github.com/Docker-Hunterpedia/serverdock/internal/store"
)

// Phases.
const (
	PhaseTrial       = "trial"
	PhaseDone        = "done"
	PhaseRollingBack = "rolling_back"
	PhaseRolledBack  = "rolled_back"
)

// File names.
const (
	FileName = "update.json"
	// BinDir is where the binary lives, relative to DATA (ADR 0016).
	BinDir = "bin"
	// Binary, New and Prev are the binary and its two reserved neighbours (plan 0009).
	Binary = "serverdock"
	New    = "serverdock.new"
	Prev   = "serverdock.prev"
	// MaxAttempts is the attempt at which the candidate rolls back instead of starting.
	// The unit's StartLimitBurst is at least 2*(MaxAttempts+1)+2 (TestStartLimitLeavesRoomForRollbacks).
	MaxAttempts = 3
	maxFile     = 16 << 10
	archTime    = "20060102T150405.000Z"
)

// State is DATA/update.json.
type State struct {
	Format    int       `json:"format"` // 1
	From      string    `json:"from"`
	To        string    `json:"to"`
	Phase     string    `json:"phase"`
	Attempts  int       `json:"attempts"`
	Snapshot  string    `json:"snapshot"` // file name in DATA/backups/
	StartedAt time.Time `json:"started_at"`
	JobID     int64     `json:"job_id,omitempty"`
	// When the trial ended (set by MarkDone or the rollback), and, after a rollback, the
	// trial's last audit head (the writes that were discarded end there; "" when it
	// could not be read).
	EndedAt   time.Time `json:"ended_at,omitzero"`
	TrialHead string    `json:"trial_head,omitempty"`
	TrialRows int64     `json:"trial_rows,omitempty"`
	// AuditID is the rollback audit row, once the old binary wrote it.
	AuditID int64 `json:"audit_id,omitempty"`
}

// Terminal reports whether no binary has work left on the file except archiving it.
func (s *State) Terminal() bool { return s.Phase == PhaseDone || s.Phase == PhaseRolledBack }

func (s *State) check() error {
	if s.Format != 1 {
		return fmt.Errorf("update.json: unknown format %d", s.Format)
	}
	switch s.Phase {
	case PhaseTrial, PhaseDone, PhaseRollingBack, PhaseRolledBack:
	default:
		return fmt.Errorf("update.json: unknown phase %q", s.Phase)
	}
	if s.From == "" || s.To == "" || s.StartedAt.IsZero() {
		return errors.New("update.json: from, to and started_at are required")
	}
	if s.Snapshot != "" && (filepath.Base(s.Snapshot) != s.Snapshot || strings.HasPrefix(s.Snapshot, ".")) {
		return errors.New("update.json: the snapshot must be a plain file name")
	}
	if s.Attempts < 0 {
		return errors.New("update.json: attempts below zero")
	}
	return nil
}

// ReserveName is DATA/update.reserve: see Reserve. It is given up reserveStep at a time, so that
// what one write does not use is still there for the next, when other programs fill the disk.
const (
	ReserveName = "update.reserve"
	reserveSize = 4 << 20
	reserveStep = 256 << 10
)

// WriteFile writes update.json (tests replace it to fail a write).
var WriteFile = datadir.WriteAtomic

// Reserve sets disk space aside for as long as an update runs, for the writes of update.json
// on the way back. The bytes are written, not only sized. It helps when the disk is just full;
// not when also the part a file system keeps for root (ext4: 5%) is used up, by processes that
// run as root. Then only free space helps, and the start waits for it.
func Reserve(dir string) error {
	return datadir.WriteAtomic(filepath.Join(dir, ReserveName), make([]byte, reserveSize), 0o600)
}

// Release removes what Reserve set aside.
func Release(dir string) {
	_ = os.Remove(filepath.Join(dir, ReserveName))
	// What a process killed while it wrote the reserve left behind.
	tmp, _ := filepath.Glob(filepath.Join(dir, ReserveName+".tmp*"))
	for _, p := range tmp {
		_ = os.Remove(p)
	}
}

// releaseStep gives up a part of the reserve; false when nothing is left.
func releaseStep(dir string) bool {
	p := filepath.Join(dir, ReserveName)
	st, err := os.Lstat(p)
	if err != nil || !st.Mode().IsRegular() || st.Size() == 0 {
		return false
	}
	f, err := os.OpenFile(p, os.O_WRONLY, 0o600)
	if err != nil {
		return false
	}
	defer f.Close()
	if f.Truncate(max(st.Size()-reserveStep, 0)) != nil {
		return false
	}
	// A copy-on-write file system gives the space back only after a commit.
	_ = f.Sync()
	return true
}

// Path is DATA/update.json.
func Path(dir string) string { return filepath.Join(dir, FileName) }

// Read reads DATA/update.json: (nil, nil) when there is none. It is capped and
// strict; a file that cannot be read is an error, never "no update".
func Read(dir string) (*State, error) {
	f, err := os.Open(Path(dir))
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	defer f.Close()
	b, err := io.ReadAll(io.LimitReader(f, maxFile+1))
	if err != nil {
		return nil, err
	}
	if len(b) > maxFile {
		return nil, errors.New("update.json is too large")
	}
	return parse(b)
}

// Parse reads the bytes of update.json, for a reader that opens the file its own way.
func Parse(b []byte) (*State, error) { return parse(b) }

func parse(b []byte) (*State, error) {
	var s State
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&s); err != nil {
		return nil, fmt.Errorf("update.json: %w", err)
	}
	if err := s.check(); err != nil {
		return nil, err
	}
	return &s, nil
}

// Write writes DATA/update.json atomically (mode 0600). On a full disk it takes room from
// the reserve.
func Write(dir string, s *State) error {
	if err := s.check(); err != nil {
		return err
	}
	b, err := json.MarshalIndent(s, "", "  ")
	if err != nil {
		return err
	}
	b = append(b, '\n')
	for {
		err := WriteFile(Path(dir), b, 0o600)
		if !errors.Is(err, syscall.ENOSPC) || !releaseStep(dir) {
			return err
		}
	}
}

// SkipPreMigrateBackup says whether the migration runner may skip its own backup:
// only when the update is in its trial and addressed to this binary (plan 0002 M7b
// step 8). A stale or terminal file never suppresses it.
func SkipPreMigrateBackup(s *State, self string) bool {
	return s != nil && s.Phase == PhaseTrial && s.To == self
}

// Mode is what a starting binary does about update.json.
type Mode int

const (
	// Normal: no file, or one not addressed to this binary (shown as stale).
	Normal Mode = iota
	// Trial: start as the candidate (no Docker actions until done).
	Trial
	// Exit: a rollback step was done and the process must exit so systemd starts
	// the old binary.
	Exit
	// RecordRollback: the old binary after a rollback: write the audit row, settle
	// the job, archive the file.
	RecordRollback
	// Finish: the file is "done": settle the job, clean up and archive it.
	Finish
)

// Decision is the result of Boot.
type Decision struct {
	Mode  Mode
	State *State
	// Stale is set for a non-terminal file that is not addressed to this binary:
	// never acted on, shown by `status`.
	Stale bool
}

// Boot is the first thing a starting server does, before it opens the database
// (plan 0002 M7b step 3). It reads update.json and, when the file is addressed to
// this binary: counts the attempt (an atomic write before anything else), rolls
// back at attempt MaxAttempts, continues an interrupted rollback, or swaps the old
// binary back. Errors reading or writing the file stop the start: an update in an
// unknown state must not be guessed at.
func Boot(dir, self string) (Decision, error) {
	s, err := Read(dir)
	if err != nil {
		return Decision{}, err
	}
	if s == nil {
		return Decision{Mode: Normal}, nil
	}
	switch {
	case s.Phase == PhaseTrial && s.To == self:
		// Only MarkDone removes the snapshot of a trial (a rollback renames it after
		// rolling_back is written): without it the trial has passed, and there is no way back.
		if SnapshotGone(dir, s) {
			s.Phase = PhaseDone
			return Decision{Mode: Finish, State: s}, nil
		}
		// A version that set nothing aside started this update; without room the start goes on.
		if s.Attempts == 0 {
			if _, err := os.Lstat(filepath.Join(dir, ReserveName)); errors.Is(err, os.ErrNotExist) {
				_ = Reserve(dir)
			}
		}
		s.Attempts++
		if s.Attempts >= MaxAttempts {
			return Decision{Mode: Exit, State: s}, Rollback(dir, s)
		}
		if err := Write(dir, s); err != nil {
			return Decision{}, err
		}
		return Decision{Mode: Trial, State: s}, nil
	case s.Phase == PhaseRollingBack && s.To == self:
		return Decision{Mode: Exit, State: s}, continueRollback(dir, s)
	case s.Phase == PhaseRolledBack && s.To == self:
		// Only the swap is left (step 5.4); then exit so systemd starts the old binary.
		return Decision{Mode: Exit, State: s}, swapBack(dir)
	case s.Phase == PhaseRolledBack && s.From == self:
		return Decision{Mode: RecordRollback, State: s}, nil
	case s.Phase == PhaseDone:
		return Decision{Mode: Finish, State: s}, nil
	}
	return Decision{Mode: Normal, State: s, Stale: !s.Terminal()}, nil
}

// Rollback runs plan 0002 M7b step 5 from the start: write rolling_back, then the
// rest. The caller has not opened the database.
func Rollback(dir string, s *State) error {
	unlock, err := store.Lock(dir)
	if err != nil {
		return err
	}
	// A second try: the database may be the snapshot again, so the audit head read the first
	// time stays. rolling_back is written again before anything else is touched.
	if s.Phase != PhaseTrial {
		s.Phase = PhaseRollingBack
		err := Write(dir, s)
		unlock()
		if err != nil {
			return err
		}
		return continueRollback(dir, s)
	}
	// The trial's last audit head, before its writes are discarded (best effort: a
	// crashed trial can leave a log that cannot be read without the server).
	if ro, err := store.OpenReadOnly(dir, store.ReadOnlyOptions{}); err == nil {
		if h, err := audit.ReadHead(context.Background(), ro.DB); err == nil {
			s.TrialHead, s.TrialRows = h.HashHex(), h.Count
		}
		ro.Close()
	}
	s.Phase, s.EndedAt = PhaseRollingBack, time.Now().UTC()
	if err := Write(dir, s); err != nil {
		unlock()
		return err
	}
	unlock()
	return continueRollback(dir, s)
}

// continueRollback is step 5 from 5.2: restore the snapshot (safe to repeat), write
// rolled_back, swap .prev back.
func continueRollback(dir string, s *State) error {
	unlock, err := store.Lock(dir)
	if err != nil {
		return err
	}
	err = store.RestoreSnapshot(dir, filepath.Join(dir, "backups", s.Snapshot))
	unlock()
	switch {
	case err == nil:
	case errors.Is(err, os.ErrNotExist) && s.Phase == PhaseRollingBack:
		// "snapshot gone + rolling_back": the rename already happened.
	default:
		return fmt.Errorf("update: restoring the rollback snapshot: %w", err)
	}
	s.Phase = PhaseRolledBack
	if err := Write(dir, s); err != nil {
		return err
	}
	return swapBack(dir)
}

// swapBack puts bin/serverdock.prev back as bin/serverdock (a rename and a directory
// fsync). When .prev is already gone the swap happened.
func swapBack(dir string) error {
	bin := filepath.Join(dir, BinDir)
	err := os.Rename(filepath.Join(bin, Prev), filepath.Join(bin, Binary))
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("update: swapping the previous binary back: %w", err)
	}
	// The previous version needs the room to start.
	Release(dir)
	return store.SyncDir(bin)
}

// Swap is the old process's last step (plan 0002 M7b step 2): bin/serverdock becomes
// bin/serverdock.prev and bin/serverdock.new becomes bin/serverdock, then the
// directory is fsynced.
func Swap(dir string) error {
	bin := filepath.Join(dir, BinDir)
	if err := os.Rename(filepath.Join(bin, Binary), filepath.Join(bin, Prev)); err != nil {
		return fmt.Errorf("update: moving the current binary aside: %w", err)
	}
	if err := os.Rename(filepath.Join(bin, New), filepath.Join(bin, Binary)); err != nil {
		// Put the current one back so the service can start.
		_ = os.Rename(filepath.Join(bin, Prev), filepath.Join(bin, Binary))
		return fmt.Errorf("update: putting the new binary in place: %w", err)
	}
	return store.SyncDir(bin)
}

// MarkDone writes phase done with the time it ended (the candidate, after READY) and
// deletes the rollback snapshot: only the newest snapshot is ever kept. On a full disk the
// snapshot goes first: a passed trial does not need it, and it frees the size of the database.
// Boot reads a trial without its snapshot as passed, so this holds when the write fails again.
func MarkDone(dir string, s *State) error {
	s.Phase = PhaseDone
	if s.EndedAt.IsZero() {
		s.EndedAt = time.Now().UTC()
	}
	err := Write(dir, s)
	if err != nil && (!errors.Is(err, syscall.ENOSPC) || s.Snapshot == "") {
		return err
	}
	full := err != nil
	if s.Snapshot != "" {
		bdir := filepath.Join(dir, "backups")
		if rerr := os.Remove(filepath.Join(bdir, s.Snapshot)); rerr != nil && !errors.Is(rerr, os.ErrNotExist) {
			return errors.Join(err, rerr)
		}
		if full {
			if serr := store.SyncDir(bdir); serr != nil {
				return errors.Join(err, serr)
			}
			err = Write(dir, s)
		}
	}
	if err == nil {
		Release(dir)
	}
	return err
}

// SnapshotGone says that the rollback snapshot of s was removed: the trial has passed.
func SnapshotGone(dir string, s *State) bool {
	if s.Snapshot == "" {
		return false
	}
	_, err := os.Lstat(filepath.Join(dir, "backups", s.Snapshot))
	return errors.Is(err, os.ErrNotExist)
}

// Outcome is the update job's result for a terminal file: done -> succeeded;
// rolled_back -> failed ("rolled back").
func Outcome(s *State) (state, msg string, ok bool) {
	switch s.Phase {
	case PhaseDone:
		return "succeeded", "", true
	case PhaseRolledBack:
		m := fmt.Sprintf("rolled back: %s did not pass its trial; %s is serving again and writes made during the trial were discarded", s.To, s.From)
		if s.AuditID > 0 {
			m += fmt.Sprintf(" (audit row %d)", s.AuditID)
		}
		return "failed", m, true
	}
	return "", "", false
}

// ArchiveName is the archived file's name: update-<started_at>.json.
func ArchiveName(s *State) string {
	return "update-" + s.StartedAt.UTC().Format(archTime) + ".json"
}

// Archive moves a terminal update.json to DATA/backups/update-<utc>.json, once. The
// caller settles the job first (settle before archiving).
func Archive(dir string, s *State) error {
	if !s.Terminal() {
		return errors.New("update: only a terminal update.json is archived")
	}
	bdir := filepath.Join(dir, "backups")
	if err := os.MkdirAll(bdir, 0o700); err != nil {
		return err
	}
	// The file is rewritten there (with the audit id the old binary may have added),
	// then the live one is removed.
	b, err := json.MarshalIndent(s, "", "  ")
	if err != nil {
		return err
	}
	if err := datadir.WriteAtomic(filepath.Join(bdir, ArchiveName(s)), append(b, '\n'), 0o600); err != nil {
		return err
	}
	if err := os.Remove(Path(dir)); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	Release(dir)
	return store.SyncDir(dir)
}

// FindArchived returns the archived state of the update job id, newest first, if any
// (the boot pass reads it when update.json was archived before the job settled).
func FindArchived(dir string, jobID int64) (*State, error) {
	files, err := filepath.Glob(filepath.Join(dir, "backups", "update-*.json"))
	if err != nil {
		return nil, err
	}
	sort.Sort(sort.Reverse(sort.StringSlice(files)))
	for _, p := range files {
		b, err := os.ReadFile(p)
		if err != nil || len(b) > maxFile {
			continue
		}
		s, err := parse(b)
		if err != nil {
			continue
		}
		if s.JobID == jobID {
			return s, nil
		}
	}
	return nil, nil
}

// LatestArchived returns the newest archived update (for the Updates page).
func LatestArchived(dir string) (*State, error) {
	files, err := filepath.Glob(filepath.Join(dir, "backups", "update-*.json"))
	if err != nil || len(files) == 0 {
		return nil, err
	}
	sort.Strings(files)
	b, err := os.ReadFile(files[len(files)-1])
	if err != nil {
		return nil, err
	}
	if len(b) > maxFile {
		return nil, errors.New("archived update file too large")
	}
	return parse(b)
}
