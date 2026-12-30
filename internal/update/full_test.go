package update

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
)

// fullDisk makes every write of update.json fail with ENOSPC while full says so.
func fullDisk(t *testing.T, full func() bool) {
	t.Helper()
	was := WriteFile
	WriteFile = func(path string, b []byte, mode os.FileMode) error {
		if full() {
			return &fs.PathError{Op: "write", Path: path, Err: syscall.ENOSPC}
		}
		return was(path, b, mode)
	}
	t.Cleanup(func() { WriteFile = was })
}

func exists(p string) bool { _, err := os.Lstat(p); return err == nil }

// A trial whose rollback snapshot is gone has passed: only "done" removes it (a rollback renames
// it only after rolling_back is on disk). Nothing is counted and no program is changed.
func TestTrialWithNoSnapshotHasPassed(t *testing.T) {
	dir, s := fixture(t)
	if err := os.Remove(filepath.Join(dir, "backups", s.Snapshot)); err != nil {
		t.Fatal(err)
	}
	for range MaxAttempts + 1 {
		d, err := Boot(dir, newV)
		if err != nil || d.Mode != Finish {
			t.Fatalf("%+v %v", d, err)
		}
		if st, _, ok := Outcome(d.State); !ok || st != "succeeded" {
			t.Fatalf("outcome %q", st)
		}
	}
	binIs(t, dir, "new")
}

// With no free space "done" is still recorded: the snapshot of a passed trial is not needed, and
// removing it makes the room.
func TestMarkDoneFreesTheSnapshotOnAFullDisk(t *testing.T) {
	dir, s := fixture(t)
	snap := filepath.Join(dir, "backups", s.Snapshot)
	fullDisk(t, func() bool { return exists(snap) })
	if err := MarkDone(dir, s); err != nil {
		t.Fatal(err)
	}
	if got := phase(t, dir); got.Phase != PhaseDone || exists(snap) {
		t.Fatalf("%+v", got)
	}
}

// Even when the room is taken at once, the next start reads the trial as passed.
func TestMarkDoneThatStaysFullStillCountsAsPassed(t *testing.T) {
	dir, s := fixture(t)
	full := true
	fullDisk(t, func() bool { return full })
	if err := MarkDone(dir, s); !errors.Is(err, syscall.ENOSPC) {
		t.Fatal(err)
	}
	full = false
	if d, err := Boot(dir, newV); err != nil || d.Mode != Finish {
		t.Fatalf("%+v %v", d, err)
	}
	binIs(t, dir, "new")
}

// An error that is not a full disk keeps the snapshot: the way back is still there.
func TestMarkDoneKeepsTheSnapshotOnAnotherError(t *testing.T) {
	dir, s := fixture(t)
	was := WriteFile
	WriteFile = func(string, []byte, os.FileMode) error { return syscall.EIO }
	t.Cleanup(func() { WriteFile = was })
	if err := MarkDone(dir, s); err == nil || !exists(filepath.Join(dir, "backups", s.Snapshot)) {
		t.Fatal(err)
	}
}

// The way back needs no free space: what was set aside before the update is given up for the
// journal's writes, so the third start still rolls back.
func TestRollbackOnAFullDiskUsesTheReserve(t *testing.T) {
	dir, _ := fixture(t)
	if err := Reserve(dir); err != nil {
		t.Fatal(err)
	}
	reserve := filepath.Join(dir, ReserveName)
	if st, err := os.Stat(reserve); err != nil || st.Size() != reserveSize {
		t.Fatal(st, err)
	}
	// Other programs take every freed byte: a write succeeds only after more of the reserve was
	// given up.
	last := int64(reserveSize)
	fullDisk(t, func() bool {
		st, err := os.Stat(reserve)
		if err != nil || st.Size() >= last {
			return true
		}
		last = st.Size()
		return false
	})
	for want := 1; want <= 2; want++ {
		if d, err := Boot(dir, newV); err != nil || d.State.Attempts != want {
			t.Fatalf("start %d: %+v %v", want, d, err)
		}
	}
	if d, err := Boot(dir, newV); err != nil || d.Mode != Exit {
		t.Fatalf("third start: %+v %v", d, err)
	}
	binIs(t, dir, "old")
	if s := phase(t, dir); s.Phase != PhaseRolledBack {
		t.Fatalf("%+v", s)
	}
}

// An older version started this update and set nothing aside: the first start of the trial does,
// and the end of the update removes it.
func TestFirstStartSetsAsideAndArchiveRemoves(t *testing.T) {
	dir, _ := fixture(t)
	d, err := Boot(dir, newV)
	if err != nil || !exists(filepath.Join(dir, ReserveName)) {
		t.Fatal(err)
	}
	if err := MarkDone(dir, d.State); err != nil {
		t.Fatal(err)
	}
	if err := Archive(dir, d.State); err != nil || exists(filepath.Join(dir, ReserveName)) {
		t.Fatal("the reserve was kept", err)
	}
}

// The dashboard tells a rollback from a refusal by these first words.
func TestRolledBackOutcomeStartsSo(t *testing.T) {
	_, msg, ok := Outcome(&State{Phase: PhaseRolledBack, From: oldV, To: newV})
	if !ok || !strings.HasPrefix(msg, "rolled back") {
		t.Fatal(msg)
	}
}

// The second try of a way back that stopped after the database was restored keeps the audit head
// read the first time, and writes rolling_back before it goes on.
func TestRollbackAgainKeepsTheAuditHead(t *testing.T) {
	dir, s := fixture(t)
	fail := true
	was := WriteFile
	t.Cleanup(func() { WriteFile = was })
	WriteFile = func(path string, b []byte, mode os.FileMode) error {
		if fail && strings.Contains(string(b), `"phase": "rolled_back"`) {
			return syscall.EIO
		}
		return was(path, b, mode)
	}
	if err := Rollback(dir, s); err == nil {
		t.Fatal("no error")
	}
	s.TrialHead, s.TrialRows, fail = "first", 7, false
	if err := Rollback(dir, s); err != nil {
		t.Fatal(err)
	}
	if got := phase(t, dir); got.Phase != PhaseRolledBack || got.TrialHead != "first" || got.TrialRows != 7 {
		t.Fatalf("%+v", got)
	}
	binIs(t, dir, "old")
}

func TestReleaseRemovesAHalfWrittenReserve(t *testing.T) {
	dir := t.TempDir()
	left := filepath.Join(dir, ReserveName+".tmp123")
	if err := os.WriteFile(left, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	Release(dir)
	if exists(left) {
		t.Fatal("left behind")
	}
}
