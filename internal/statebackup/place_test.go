package statebackup

// Plan 0054 S1: a stop at any point of placing or returning ends in the old state or the new
// one, never a mix. Every point is tried, and every pair of points where a stopped placing is
// then given up and returned.

import (
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// side is what one side has: file path (relative to DATA) to content.
type side map[string]string

func oldSide(pki, wal bool) side {
	s := side{"keys/master.key": "old-key", "keys/retired/a.key": "old-retired", "serverdock.db": "old-db"}
	if pki {
		s["pki/ca.crt"], s["pki/agents/web1.crt"] = "old-ca", "old-web1"
	}
	if wal {
		s["serverdock.db-wal"] = "old-wal"
	}
	return s
}

func newSide(pki bool) side {
	s := side{"keys/master.key": "new-key", "serverdock.db": "new-db"}
	if pki {
		s["pki/ca.crt"] = "new-ca"
	}
	return s
}

func write(t *testing.T, root string, s side) {
	t.Helper()
	for p, c := range s {
		full := filepath.Join(root, p)
		if err := os.MkdirAll(filepath.Dir(full), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte(c), 0o600); err != nil {
			t.Fatal(err)
		}
	}
}

// read is the live state: keys, pki and the database files, not restore/ or backups/.
func read(t *testing.T, root string) side {
	t.Helper()
	s := side{}
	err := filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(root, p)
		if d.IsDir() {
			if rel == "restore" || rel == "backups" {
				return fs.SkipDir
			}
			return nil
		}
		if strings.HasSuffix(rel, "-shm") {
			return nil
		}
		b, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		s[filepath.ToSlash(rel)] = string(b)
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return s
}

type placeCase struct {
	name     string
	old, new side
}

func placeCases() []placeCase {
	return []placeCase{
		{"both with pki", oldSide(true, false), newSide(true)},
		{"the archive without pki", oldSide(true, false), newSide(false)},
		{"the live state without pki", oldSide(false, false), newSide(true)},
		{"a live -wal", oldSide(true, true), newSide(true)},
		{"a live -wal and an archive without pki", oldSide(true, true), newSide(false)},
	}
}

// staged makes a data directory with the old state and the new one staged, and its journal.
func staged(t *testing.T, c placeCase) (string, *Journal) {
	t.Helper()
	data := t.TempDir()
	write(t, data, c.old)
	write(t, NewDir(data), c.new)
	j, err := NewJournal(data, KindRestore, time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC))
	if err != nil {
		t.Fatal(err)
	}
	if err := WriteJournal(data, j); err != nil {
		t.Fatal(err)
	}
	return data, j
}

var errKilled = errors.New("killed")

// killAt stops the n-th point; fired says that there was one.
func killAt(n int, fired *bool) func(string) error {
	seen := 0
	return func(string) error {
		if seen == n {
			*fired = true
			return errKilled
		}
		seen++
		return nil
	}
}

func reread(t *testing.T, data string) *Journal {
	t.Helper()
	j, err := ReadJournal(data)
	if err != nil || j == nil {
		t.Fatalf("the journal: %v %v", j, err)
	}
	return j
}

func wantSide(t *testing.T, what string, got, want side) {
	t.Helper()
	if !maps.Equal(got, want) {
		t.Fatalf("%s:\n got  %v\n want %v", what, got, want)
	}
}

func TestPlacingStoppedAtEveryPointEndsInTheNewState(t *testing.T) {
	for _, c := range placeCases() {
		t.Run(c.name, func(t *testing.T) {
			for n := 0; ; n++ {
				data, j := staged(t, c)
				fired := false
				err := Place(data, j, killAt(n, &fired))
				if fired && !errors.Is(err, errKilled) {
					t.Fatalf("point %d: %v", n, err)
				}
				if fired { // the next start goes by the journal on the disk
					err = Place(data, reread(t, data), nil)
				}
				if err != nil {
					t.Fatalf("point %d: resumed: %v", n, err)
				}
				wantSide(t, fmt.Sprintf("point %d", n), read(t, data), c.new)
				kept, err := CheckKept(data, j.Kept)
				if err != nil {
					t.Fatal(err)
				}
				wantSide(t, fmt.Sprintf("point %d, what was kept", n), read(t, kept), c.old)
				if !fired {
					if n < 6 {
						t.Fatalf("only %d points", n)
					}
					return
				}
			}
		})
	}
}

func TestReturningFromEveryPointEndsInTheOldState(t *testing.T) {
	for _, c := range placeCases() {
		t.Run(c.name, func(t *testing.T) {
			for n := 0; ; n++ {
				placed := true
				for m := 0; ; m++ {
					data, j := staged(t, c)
					killed := false
					if err := Place(data, j, killAt(n, &killed)); killed != errors.Is(err, errKilled) {
						t.Fatalf("placing %d: %v", n, err)
					}
					placed = !killed
					again := false
					err := Return(data, reread(t, data), killAt(m, &again))
					if again {
						if !errors.Is(err, errKilled) {
							t.Fatalf("placing %d, returning %d: %v", n, m, err)
						}
						err = Return(data, reread(t, data), nil)
					}
					if err != nil {
						t.Fatalf("placing %d, returning %d: %v", n, m, err)
					}
					wantSide(t, fmt.Sprintf("placing stopped at %d, returning at %d", n, m), read(t, data), c.old)
					if !again {
						break
					}
				}
				if placed {
					return
				}
			}
		})
	}
}

// An item that is in neither place is never taken as done.
func TestPlacingNeverTakesAMissingItemAsPlaced(t *testing.T) {
	for _, gone := range []string{"keys", "pki", "serverdock.db"} {
		data, j := staged(t, placeCases()[0])
		if err := os.RemoveAll(filepath.Join(NewDir(data), gone)); err != nil {
			t.Fatal(err)
		}
		// keys and pki: the old one was moved away, so it must be in DATA afterwards, and is not.
		if err := Place(data, j, nil); err == nil {
			t.Errorf("%s is missing and placing went through", gone)
		}
		if err := Return(data, reread(t, data), nil); err != nil {
			t.Fatalf("%s: returning: %v", gone, err)
		}
		wantSide(t, gone, read(t, data), oldSide(true, false))
	}
}

func TestJournalThatCannotBeReadIsNeverNone(t *testing.T) {
	data := t.TempDir()
	if j, err := ReadJournal(data); j != nil || err != nil {
		t.Fatal("no journal:", j, err)
	}
	for name, content := range map[string]string{
		"cut":             `{"format":1,"id":"a","kind":"rest`,
		"a newer format":  `{"format":2,"id":"a","kind":"restore","phase":"done"}`,
		"foreign":         `{"hello":"world"}`,
		"empty":           ``,
		"unknown phase":   `{"format":1,"id":"a","kind":"restore","phase":"half","kept":"pre-restore-20260102T030405.000Z"}`,
		"a path for kept": `{"format":1,"id":"a","kind":"restore","phase":"placing","kept":"../../etc"}`,
	} {
		write(t, data, side{"restore/journal.json": content})
		if _, err := ReadJournal(data); !errors.Is(err, ErrJournal) {
			t.Errorf("%s: %v", name, err)
		}
	}
}

func TestCheckKeptRefusesAnythingButAKeptFolder(t *testing.T) {
	data := t.TempDir()
	write(t, data, side{"backups/pre-restore-20260102T030405.000Z/serverdock.db": "x", "backups/other/serverdock.db": "x"})
	if _, err := CheckKept(data, "pre-restore-20260102T030405.000Z"); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(data, "backups", "other"), filepath.Join(data, "backups", "pre-restore-20260102T030406.000Z")); err != nil {
		t.Fatal(err)
	}
	for _, bad := range []string{"other", "pre-restore-20260102T030406.000Z", "pre-restore-20260102T030407.000Z", "../x", "", "pre-restore-20260102T030405.000Z/.."} {
		if _, err := CheckKept(data, bad); err == nil {
			t.Errorf("%q was taken", bad)
		}
	}
}
