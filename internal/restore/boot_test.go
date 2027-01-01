package restore

import (
	"context"
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"syscall"
	"testing"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/statebackup"
	"github.com/Docker-Hunterpedia/serverdock/internal/store"
)

var quiet = slog.New(slog.DiscardHandler)

func put(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
}

func get(path string) string {
	b, _ := os.ReadFile(path)
	return string(b)
}

// staged is a data directory with an old state, a new one prepared, and the journal that the
// running server wrote before it stopped.
func staged(t *testing.T) string {
	t.Helper()
	data := t.TempDir()
	put(t, filepath.Join(data, "keys", "master.key"), "old-key")
	put(t, filepath.Join(data, store.FileName), "old-db")
	put(t, filepath.Join(statebackup.NewDir(data), "keys", "master.key"), "new-key")
	put(t, filepath.Join(statebackup.NewDir(data), store.FileName), "new-db")
	put(t, filepath.Join(statebackup.RestoreDir(data), "in", "upload"), "left")
	j, err := statebackup.NewJournal(data, statebackup.KindRestore, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if err := statebackup.WriteJournal(data, j); err != nil {
		t.Fatal(err)
	}
	return data
}

func boot(t *testing.T, data string) Decision {
	t.Helper()
	d, err := Boot(context.Background(), data, time.Now(), quiet)
	if err != nil {
		t.Fatal(err)
	}
	return d
}

func live(data string) string {
	return get(filepath.Join(data, store.FileName)) + " " + get(filepath.Join(data, "keys", "master.key"))
}

// Two tries of the restored state; the third start returns the old one.
func TestTwoFailedTriesReturnTheOldState(t *testing.T) {
	data := staged(t)
	for try := 1; try <= Tries; try++ {
		d := boot(t, data)
		if d.Mode != Trial || d.Journal.Attempts != try || live(data) != "new-db new-key" {
			t.Fatalf("start %d: mode %d attempts %d live %q", try, d.Mode, d.Journal.Attempts, live(data))
		}
	}
	d := boot(t, data)
	if d.Mode != Normal || d.Journal.Phase != statebackup.PhaseReturned || d.Journal.Error == "" || live(data) != "old-db old-key" {
		t.Fatalf("the third start: %+v %q", d.Journal, live(data))
	}
	if _, err := os.Stat(statebackup.NewDir(data)); err == nil {
		t.Error("the prepared state was left")
	}
	if d := boot(t, data); d.Mode != Normal || live(data) != "old-db old-key" {
		t.Error("a later start changed something")
	}
}

func TestAPassedTrialStays(t *testing.T) {
	data := staged(t)
	d := boot(t, data)
	if err := Done(data, d.Journal, time.Now()); err != nil {
		t.Fatal(err)
	}
	for range 5 {
		if d := boot(t, data); d.Mode != Normal || live(data) != "new-db new-key" {
			t.Fatal("a restart after the trial changed something", live(data))
		}
	}
	if _, err := os.Stat(filepath.Join(statebackup.RestoreDir(data), "in")); err == nil {
		t.Error("the uploads were left")
	}
}

// done that cannot be written is an error: the caller opens nothing.
func TestDoneThatCannotBeWrittenFails(t *testing.T) {
	data := staged(t)
	d := boot(t, data)
	// The journal's folder is taken away and a file stands in its place: no write can work.
	if err := os.Rename(statebackup.RestoreDir(data), statebackup.RestoreDir(data)+".away"); err != nil {
		t.Fatal(err)
	}
	put(t, statebackup.RestoreDir(data), "in the way")
	if err := Done(data, d.Journal, time.Now()); err == nil {
		t.Fatal("done was said although it is not written")
	}
}

func TestARefusedTrialReturnsAtTheNextStart(t *testing.T) {
	data := staged(t)
	d := boot(t, data)
	if err := GiveUp(data, d.Journal, "refused"); err != nil {
		t.Fatal(err)
	}
	if d := boot(t, data); d.Journal.Phase != statebackup.PhaseReturned || live(data) != "old-db old-key" {
		t.Fatalf("%+v %q", d.Journal, live(data))
	}
}

// A second restore that is cut off while it is prepared leaves nothing behind (the journal of
// the first one says done).
func TestLeftoversOfALaterPreparationAreDeleted(t *testing.T) {
	data := staged(t)
	d := boot(t, data)
	if err := Done(data, d.Journal, time.Now()); err != nil {
		t.Fatal(err)
	}
	put(t, filepath.Join(statebackup.NewDir(data), "keys", "master.key"), "half")
	boot(t, data)
	if _, err := os.Stat(statebackup.NewDir(data)); err == nil {
		t.Error("new/ was left")
	}
	if _, err := os.Stat(filepath.Join(data, "backups", d.Journal.Kept)); err != nil {
		t.Error("the kept folder is gone:", err)
	}
}

// A missing item while placing is not taken as placed: the old state returns.
func TestPlacingThatCannotGoOnReturns(t *testing.T) {
	data := staged(t)
	if err := os.RemoveAll(filepath.Join(statebackup.NewDir(data), "keys")); err != nil {
		t.Fatal(err)
	}
	d := boot(t, data)
	if d.Mode != Normal || d.Journal.Phase != statebackup.PhaseReturned || live(data) != "old-db old-key" {
		t.Fatalf("%+v %q", d.Journal, live(data))
	}
}

func TestAnUnreadableJournalStopsTheStart(t *testing.T) {
	data := staged(t)
	put(t, filepath.Join(statebackup.RestoreDir(data), "journal.json"), `{"format":9}`)
	if _, err := Boot(context.Background(), data, time.Now(), quiet); err == nil {
		t.Fatal("started on a journal it cannot read")
	}
	if live(data) != "old-db old-key" {
		t.Error("something was changed")
	}
}

// A kept folder of the dashboard goes after 7 days, once its audit log is written out; one of
// the console stays; one whose audit log cannot be read stays.
func TestExpire(t *testing.T) {
	data := t.TempDir()
	ctx := context.Background()
	st, err := store.Open(ctx, data)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.W.ExecContext(ctx, `CREATE TABLE IF NOT EXISTS marker(x)`); err != nil {
		t.Fatal(err)
	}
	if err := st.Close(); err != nil {
		t.Fatal(err)
	}
	db, err := os.ReadFile(filepath.Join(data, store.FileName))
	if err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 6, 20, 12, 0, 0, 0, time.UTC)
	folder := func(name, content string, made time.Time) string {
		dir := filepath.Join(data, "backups", name)
		put(t, filepath.Join(dir, store.FileName), content)
		if !made.IsZero() {
			put(t, filepath.Join(dir, markFile), made.Format(time.RFC3339)+"\n")
		}
		return dir
	}
	old := folder("pre-restore-20260601T000000.000Z", string(db), now.Add(-8*24*time.Hour))
	young := folder("pre-restore-20260615T000000.000Z", string(db), now.Add(-6*24*time.Hour))
	console := folder("pre-restore-20260101T000000.000Z", string(db), time.Time{})
	broken := folder("pre-restore-20260102T000000.000Z", "not a database, and long enough to be refused", now.Add(-30*24*time.Hour))
	if err := Expire(ctx, data, now); err == nil {
		t.Error("the folder that could not be read was not reported")
	}
	for dir, want := range map[string]bool{old: false, young: true, console: true, broken: true} {
		_, err := os.Stat(dir)
		if (err == nil) != want {
			t.Errorf("%s: there %v, want %v", filepath.Base(dir), err == nil, want)
		}
	}
	fi, err := os.Stat(filepath.Join(data, "backups", "audit-pre-restore-20260601T000000.000Z.jsonl"))
	if err != nil || fi.Mode().Perm() != 0o600 {
		t.Errorf("the audit file: %v %v", fi, err)
	}
}

// A full disk: the reserve is given up and the journal is still written. When even that does
// not help the start fails as an I/O error, never as a refusal, and nothing is lost.
func TestAFullDiskStillReturnsTheOldState(t *testing.T) {
	full := func(data string, _ *statebackup.Journal) error {
		if _, err := os.Stat(filepath.Join(statebackup.RestoreDir(data), statebackup.ReserveFile)); err == nil {
			return syscall.ENOSPC
		}
		return nil
	}
	defer func() { statebackup.JournalFault = nil }()
	for _, booted := range []int{0, 1, 2} { // staged, the first try, the second
		statebackup.JournalFault = nil
		data := staged(t)
		for range booted {
			boot(t, data)
		}
		statebackup.JournalFault = full
		d, err := Boot(context.Background(), data, time.Now(), quiet)
		if err != nil {
			t.Fatalf("after %d starts: %v", booted, err)
		}
		if booted == 2 && (d.Journal.Phase != statebackup.PhaseReturned || live(data) != "old-db old-key") {
			t.Fatalf("%+v %q", d.Journal, live(data))
		}
	}
	// No room at all.
	statebackup.JournalFault = nil
	data := staged(t)
	boot(t, data)
	statebackup.JournalFault = func(string, *statebackup.Journal) error { return &os.PathError{Op: "write", Err: syscall.ENOSPC} }
	_, err := Boot(context.Background(), data, time.Now(), quiet)
	if !errors.Is(err, syscall.ENOSPC) || errors.Is(err, ErrStuck) || errors.Is(err, statebackup.ErrJournal) {
		t.Fatalf("%v", err)
	}
	statebackup.JournalFault = nil
	boot(t, data)
	if d := boot(t, data); d.Journal.Phase != statebackup.PhaseReturned || live(data) != "old-db old-key" {
		t.Fatalf("%+v %q", d.Journal, live(data))
	}
}
