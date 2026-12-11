package update

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/store"
)

const (
	oldV = "0.1.0"
	newV = "0.2.0"
)

// fixture makes DATA as the old process leaves it right after the swap: a database
// with the row "before" in the rollback snapshot and the row "trial" written after it
// (the trial's writes), bin/serverdock = the new binary, bin/serverdock.prev = the
// old one, and update.json in phase trial.
func fixture(t *testing.T) (string, *State) {
	t.Helper()
	dir := t.TempDir()
	st, err := store.Open(context.Background(), dir)
	if err != nil {
		t.Fatal(err)
	}
	exec := func(q string) {
		if _, err := st.W.Exec(q); err != nil {
			t.Fatal(err)
		}
	}
	exec(`INSERT INTO meta(key, value) VALUES ('before', '1')`)
	os.MkdirAll(filepath.Join(dir, "backups"), 0o700)
	snap := "update-snapshot.db"
	if err := st.Snapshot(context.Background(), filepath.Join(dir, "backups", snap)); err != nil {
		t.Fatal(err)
	}
	exec(`INSERT INTO meta(key, value) VALUES ('trial', '1')`)
	st.Close()
	bin := filepath.Join(dir, BinDir)
	os.MkdirAll(bin, 0o755)
	os.WriteFile(filepath.Join(bin, Binary), []byte("new"), 0o755)
	os.WriteFile(filepath.Join(bin, Prev), []byte("old"), 0o755)
	s := &State{Format: 1, From: oldV, To: newV, Phase: PhaseTrial, Snapshot: snap, StartedAt: time.Date(2026, 12, 10, 9, 0, 0, 0, time.UTC), JobID: 42}
	if err := Write(dir, s); err != nil {
		t.Fatal(err)
	}
	return dir, s
}

func binIs(t *testing.T, dir, want string) {
	t.Helper()
	b, _ := os.ReadFile(filepath.Join(dir, BinDir, Binary))
	if string(b) != want {
		t.Fatalf("bin/serverdock is %q, want %q", b, want)
	}
}

func rows(t *testing.T, dir string) map[string]bool {
	t.Helper()
	st, err := store.Open(context.Background(), dir)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	out := map[string]bool{}
	r, _ := st.R.Query(`SELECT key FROM meta WHERE key IN ('before', 'trial')`)
	for r.Next() {
		var k string
		r.Scan(&k)
		out[k] = true
	}
	r.Close()
	return out
}

func phase(t *testing.T, dir string) *State {
	t.Helper()
	s, err := Read(dir)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

// The candidate counts each start first; at attempt 3 it rolls back: the database is
// the snapshot again (trial writes gone), the old binary is back, the phase is
// rolled_back. Then the old binary records it, and never rolls back again.
func TestThirdAttemptRollsBackBinaryAndDatabase(t *testing.T) {
	dir, _ := fixture(t)
	for want := 1; want <= 2; want++ {
		d, err := Boot(dir, newV)
		if err != nil || d.Mode != Trial || d.State.Attempts != want {
			t.Fatalf("start %d: %+v %v", want, d, err)
		}
		if got := phase(t, dir).Attempts; got != want {
			t.Fatalf("attempts on disk %d, want %d (written before anything else)", got, want)
		}
		if !SkipPreMigrateBackup(d.State, newV) {
			t.Error("the trial's own start must skip the pre-migrate backup")
		}
	}
	d, err := Boot(dir, newV)
	if err != nil || d.Mode != Exit {
		t.Fatalf("third start: %+v %v", d, err)
	}
	s := phase(t, dir)
	if s.Phase != PhaseRolledBack || s.Attempts != MaxAttempts || s.EndedAt.IsZero() {
		t.Fatalf("after rollback: %+v", s)
	}
	binIs(t, dir, "old")
	if r := rows(t, dir); !r["before"] || r["trial"] {
		t.Fatalf("database after rollback: %v", r)
	}
	if _, err := os.Stat(filepath.Join(dir, "backups", s.Snapshot)); err == nil {
		t.Error("the snapshot is still there (it was renamed into place)")
	}
	// The old binary: records, never rolls back.
	for range 2 {
		d, err := Boot(dir, oldV)
		if err != nil || d.Mode != RecordRollback {
			t.Fatalf("old binary: %+v %v", d, err)
		}
		binIs(t, dir, "old")
	}
	state, msg, ok := Outcome(s)
	if !ok || state != "failed" || msg == "" {
		t.Errorf("outcome %q %q", state, msg)
	}
	if err := Archive(dir, s); err != nil {
		t.Fatal(err)
	}
	if got := phase(t, dir); got != nil {
		t.Fatalf("update.json still there: %+v", got)
	}
	if a, _ := FindArchived(dir, 42); a == nil || a.Phase != PhaseRolledBack {
		t.Fatalf("archived %+v", a)
	}
	if d, _ := Boot(dir, oldV); d.Mode != Normal {
		t.Errorf("after archiving: %+v", d)
	}
}

// A kill between each step of the rollback: the next start finishes it.
func TestKillBetweenEachRollbackStep(t *testing.T) {
	cases := map[string]func(t *testing.T, dir string, s *State){
		// Killed after writing rolling_back, before the restore.
		"before restore": func(t *testing.T, dir string, s *State) {
			s.Phase = PhaseRollingBack
			Write(dir, s)
		},
		// Killed after the rename: "snapshot gone + rolling_back".
		"after rename": func(t *testing.T, dir string, s *State) {
			s.Phase = PhaseRollingBack
			Write(dir, s)
			if err := store.RestoreSnapshot(dir, filepath.Join(dir, "backups", s.Snapshot)); err != nil {
				t.Fatal(err)
			}
		},
		// Killed after deleting -wal/-shm but before the rename.
		"after wal delete": func(t *testing.T, dir string, s *State) {
			s.Phase = PhaseRollingBack
			Write(dir, s)
			os.Remove(filepath.Join(dir, store.FileName+"-wal"))
			os.Remove(filepath.Join(dir, store.FileName+"-shm"))
		},
		// Killed after writing rolled_back, before the swap.
		"before swap": func(t *testing.T, dir string, s *State) {
			s.Phase = PhaseRollingBack
			Write(dir, s)
			store.RestoreSnapshot(dir, filepath.Join(dir, "backups", s.Snapshot))
			s.Phase = PhaseRolledBack
			Write(dir, s)
		},
	}
	for name, kill := range cases {
		t.Run(name, func(t *testing.T) {
			dir, s := fixture(t)
			kill(t, dir, s)
			d, err := Boot(dir, newV)
			if err != nil || d.Mode != Exit {
				t.Fatalf("restart: %+v %v", d, err)
			}
			if got := phase(t, dir); got.Phase != PhaseRolledBack {
				t.Fatalf("phase %s", got.Phase)
			}
			binIs(t, dir, "old")
			if r := rows(t, dir); !r["before"] || r["trial"] {
				t.Fatalf("database: %v", r)
			}
			if d, _ := Boot(dir, oldV); d.Mode != RecordRollback {
				t.Fatalf("old binary: %+v", d)
			}
		})
	}
}

// A kill between each phase write of a good update: trial (any attempt) continues as
// a trial, done finishes.
func TestKillBetweenPhaseWritesOfAGoodUpdate(t *testing.T) {
	dir, s := fixture(t)
	if d, _ := Boot(dir, newV); d.Mode != Trial {
		t.Fatal(d)
	}
	// Killed after done was written, before the snapshot was deleted and the job settled.
	s, _ = Read(dir)
	s.Phase = PhaseDone
	Write(dir, s)
	d, err := Boot(dir, newV)
	if err != nil || d.Mode != Finish {
		t.Fatalf("%+v %v", d, err)
	}
	if err := MarkDone(dir, d.State); err != nil {
		t.Fatal(err)
	}
	// B9: the done record carries the time it ended, on disk too.
	if got := phase(t, dir); got.Phase != PhaseDone || got.EndedAt.IsZero() || got.EndedAt.Before(got.StartedAt) {
		t.Errorf("done without ended_at: %+v", got)
	}
	if _, err := os.Stat(filepath.Join(dir, "backups", s.Snapshot)); err == nil {
		t.Error("the snapshot was not deleted after done")
	}
	if st, _, ok := Outcome(d.State); !ok || st != "succeeded" {
		t.Errorf("outcome %q", st)
	}
	if r := rows(t, dir); !r["trial"] {
		t.Error("a good update must keep the writes after the snapshot")
	}
	binIs(t, dir, "new")
}

// A stale file (to is not this binary, or a terminal phase) is never acted on and
// never suppresses the next pre-migrate backup.
func TestStaleUpdateFileIsIgnored(t *testing.T) {
	dir, s := fixture(t)
	s.To = "0.9.9"
	Write(dir, s)
	d, err := Boot(dir, newV)
	if err != nil || d.Mode != Normal || !d.Stale {
		t.Fatalf("%+v %v", d, err)
	}
	if SkipPreMigrateBackup(d.State, newV) {
		t.Error("a stale file suppressed the backup")
	}
	if got := phase(t, dir); got.Attempts != 0 {
		t.Error("a stale file was counted")
	}
	s.To, s.Phase = newV, PhaseRolledBack
	Write(dir, s)
	if SkipPreMigrateBackup(s, newV) {
		t.Error("a terminal file suppressed the backup")
	}
	// From the old binary's side, a trial addressed to the new one is stale too.
	s.Phase = PhaseTrial
	Write(dir, s)
	if d, _ := Boot(dir, oldV); d.Mode != Normal || !d.Stale {
		t.Errorf("old binary on a trial: %+v", d)
	}
}

// A file that cannot be read stops the start; it is never taken as "no update".
func TestUnreadableUpdateFileStopsTheStart(t *testing.T) {
	dir := t.TempDir()
	for _, body := range []string{"{", `{"format":1,"phase":"maybe","from":"a","to":"b","started_at":"2026-12-10T00:00:00Z"}`, `{"format":1,"extra":1}`, `{"format":1,"phase":"trial","from":"a","to":"b","started_at":"2026-12-10T00:00:00Z","snapshot":"../serverdock.db"}`} {
		os.WriteFile(Path(dir), []byte(body), 0o600)
		if _, err := Boot(dir, newV); err == nil {
			t.Errorf("%s accepted", body)
		}
	}
}

func TestSwapAndItsUndo(t *testing.T) {
	dir := t.TempDir()
	bin := filepath.Join(dir, BinDir)
	os.MkdirAll(bin, 0o755)
	os.WriteFile(filepath.Join(bin, Binary), []byte("old"), 0o755)
	// No .new: the swap fails and the current binary stays in place.
	if err := Swap(dir); err == nil {
		t.Fatal("swapped without a new binary")
	}
	binIs(t, dir, "old")
	os.WriteFile(filepath.Join(bin, New), []byte("new"), 0o755)
	if err := Swap(dir); err != nil {
		t.Fatal(err)
	}
	binIs(t, dir, "new")
	if b, _ := os.ReadFile(filepath.Join(bin, Prev)); string(b) != "old" {
		t.Errorf(".prev %q", b)
	}
}
