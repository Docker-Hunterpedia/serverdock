package hostjob

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/hostbase"
)

const (
	bootA = "11111111-1111-1111-1111-111111111111"
	bootB = "22222222-2222-2222-2222-222222222222"
)

func id(n int) string { return fmt.Sprintf("%032x", n) }

func writer(t *testing.T) Writer {
	t.Helper()
	return Writer{Dir: filepath.Join(t.TempDir(), "serverdock-host", "jobs"), UID: os.Geteuid(), GID: os.Getegid()}
}

func load(w Writer) (*Record, error) {
	return ReadRecord(hostbase.OSFS{}, w.Dir, uint32(w.UID), uint32(w.GID))
}

func entry(n int) Entry {
	return Entry{ID: id(n), Job: JobUnitRestart, BootID: bootA, StartedAt: time.Date(2026, 12, 28, 10, 0, 0, 0, time.UTC)}
}

func TestRecordOwnerAndModeWhateverTheUmask(t *testing.T) {
	old := syscall.Umask(0o077)
	defer syscall.Umask(old)
	w := writer(t)
	if err := w.Begin(entry(1)); err != nil {
		t.Fatal(err)
	}
	for p, want := range map[string]os.FileMode{filepath.Dir(w.Dir): 0o755, w.Dir: 0o750, filepath.Join(w.Dir, RecordFile): 0o640} {
		st, err := os.Lstat(p)
		if err != nil || st.Mode().Perm() != want {
			t.Errorf("%s: %v %v", p, st.Mode().Perm(), err)
		}
	}
	if err := w.WriteSetup(Setup{At: time.Now(), State: SetupOn}); err != nil {
		t.Fatal(err)
	}
	if s, err := ReadSetup(hostbase.OSFS{}, w.Dir, uint32(w.UID), uint32(w.GID)); err != nil || s.State != SetupOn {
		t.Errorf("%v %v", s, err)
	}
	// A run killed between making it and setting it, or another group id: put right.
	if err := os.Chmod(w.Dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := w.Begin(entry(2)); err != nil {
		t.Fatal(err)
	}
	if st, err := os.Lstat(w.Dir); err != nil || st.Mode().Perm() != 0o750 {
		t.Errorf("not repaired: %v %v", st.Mode(), err)
	}
	// A link, a file, or a parent others can write: refused, and the directory is named.
	for name, spoil := range map[string]func(w Writer) error{
		"a link": func(w Writer) error { return os.Symlink(t.TempDir(), w.Dir) },
		"a file": func(w Writer) error { return os.WriteFile(w.Dir, nil, 0o600) },
		"a parent others can write": func(w Writer) error {
			if err := os.Mkdir(w.Dir, 0o700); err != nil {
				return err
			}
			return os.Chmod(filepath.Dir(w.Dir), 0o777)
		},
	} {
		w := writer(t)
		if err := os.MkdirAll(filepath.Dir(w.Dir), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := spoil(w); err != nil {
			t.Fatal(err)
		}
		if err := w.Begin(entry(1)); err == nil || !strings.Contains(err.Error(), w.Dir) {
			t.Errorf("%s: %v", name, err)
		}
	}
}

// An older "running" entry is interrupted only when the server restarted since.
func TestBeginClosesAnOlderEntryByBoot(t *testing.T) {
	w := writer(t)
	a, b, c := entry(1), entry(2), entry(3)
	b.BootID, c.BootID = a.BootID, "99999999-9999-9999-9999-999999999999"
	for _, e := range []Entry{a, b, c} {
		if err := w.Begin(e); err != nil {
			t.Fatal(err)
		}
	}
	r, err := load(w)
	if err != nil {
		t.Fatal(err)
	}
	if r.Jobs[0].State != StateUnknown || r.Jobs[1].State != StateInterrupted || r.Jobs[2].State != StateRunning {
		t.Errorf("%+v", r.Jobs)
	}
}

func TestRecordKeepsTwentyAndClosesTheDead(t *testing.T) {
	w := writer(t)
	for i := 1; i <= 25; i++ {
		if err := w.Begin(entry(i)); err != nil {
			t.Fatal(err)
		}
	}
	r, err := load(w)
	if err != nil || len(r.Jobs) != 20 {
		t.Fatalf("%v %d", err, len(r.Jobs))
	}
	// A new job proves the helpers of the older ones are gone: none is left "running".
	for _, e := range r.Jobs[:19] {
		if e.State != StateUnknown {
			t.Fatalf("%s is %s", e.ID, e.State)
		}
	}
	if err := w.End(id(25), StateFailed, ReasonCommand, time.Now()); err != nil {
		t.Fatal(err)
	}
	r, _ = load(w)
	if e, newest, ok := r.Find(id(25)); !ok || !newest || e.State != StateFailed || e.Reason != ReasonCommand {
		t.Errorf("%+v", e)
	}
	if err := w.End(id(1), StateSucceeded, "", time.Now()); err == nil {
		t.Error("ended a job that is not there")
	}
}

// The table of D3, and never "done" from anything but an end state.
func TestDecide(t *testing.T) {
	rec := func(state, boot string) *Record {
		e := entry(1)
		e.State, e.BootID = state, boot
		return &Record{Format: 1, Jobs: []Entry{e}}
	}
	older := rec(StateRunning, bootA)
	older.Jobs = append(older.Jobs, Entry{ID: id(2), State: StateRunning, BootID: bootA, StartedAt: time.Now()})
	for name, c := range map[string]struct {
		r     *Record
		alive bool
		boot  string
		want  string
	}{
		"succeeded":                     {rec(StateSucceeded, bootA), false, bootA, StateSucceeded},
		"succeeded before the restart":  {rec(StateSucceeded, bootA), false, bootB, StateSucceeded},
		"failed":                        {rec(StateFailed, bootA), true, bootA, StateFailed},
		"interrupted":                   {rec(StateInterrupted, bootA), true, bootA, StateInterrupted},
		"running and locked":            {rec(StateRunning, bootA), true, bootA, StateRunning},
		"running, another boot":         {rec(StateRunning, bootA), false, bootB, StateInterrupted},
		"running, another boot, locked": {rec(StateRunning, bootA), true, bootB, StateInterrupted},
		"running, no lock":              {rec(StateRunning, bootA), false, bootA, StateUnknown},
		"running, the boot unknown":     {rec(StateRunning, bootA), true, "", StateUnknown},
		"the lock is a newer job's":     {older, true, bootA, StateUnknown},
		"no record":                     {nil, true, bootA, StateUnknown},
		"not in the record":             {&Record{Format: 1}, true, bootA, StateUnknown},
	} {
		if got, _ := Decide(c.r, id(1), c.boot, c.alive); got != c.want {
			t.Errorf("%s: %s, want %s", name, got, c.want)
		}
	}
}

// A file that is missing, foreign or cut says nothing.
func TestReadRecordRefuses(t *testing.T) {
	w := writer(t)
	if _, err := load(w); err == nil {
		t.Fatal("no directory")
	}
	if err := w.Begin(entry(1)); err != nil {
		t.Fatal(err)
	}
	if err := w.End(id(1), StateSucceeded, "", time.Now()); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(w.Dir, RecordFile)
	good, _ := os.ReadFile(path)
	if _, err := load(w); err != nil {
		t.Fatal(err)
	}
	for name, content := range map[string]string{
		"cut":            string(good[:len(good)/2]),
		"empty":          "",
		"two documents":  string(good) + string(good),
		"another format": strings.Replace(string(good), `"format":1`, `"format":2`, 1),
		"another state":  strings.Replace(string(good), StateSucceeded, "done", 1),
		"another reason": strings.Replace(string(good), `"state":"succeeded"`, `"state":"succeeded","reason":"<b>"`, 1),
		"too large":      string(good) + strings.Repeat(" ", maxFile),
	} {
		if err := os.WriteFile(path, []byte(content), 0o640); err != nil {
			t.Fatal(err)
		}
		if _, err := load(w); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	_ = os.WriteFile(path, good, 0o640)
	if _, err := ReadRecord(hostbase.OSFS{}, w.Dir, uint32(w.UID)+1, uint32(w.GID)); err == nil {
		t.Error("another owner accepted")
	}
	if err := os.Chmod(path, 0o666); err != nil {
		t.Fatal(err)
	}
	if _, err := load(w); err == nil {
		t.Error("a file others can write accepted")
	}
	// A link in its place.
	other := filepath.Join(t.TempDir(), "x")
	_ = os.WriteFile(other, good, 0o640)
	_ = os.Remove(path)
	if err := os.Symlink(other, path); err != nil {
		t.Fatal(err)
	}
	if _, err := load(w); err == nil {
		t.Error("a link accepted")
	}
}

func TestRecordOfARepair(t *testing.T) {
	w := writer(t)
	e := entry(1)
	e.State = StateRunning
	if err := w.Begin(e); err != nil {
		t.Fatal(err)
	}
	if err := w.Found(id(1), []string{PartFloor, PartUnit}); err != nil {
		t.Fatal(err)
	}
	if err := w.Found(id(2), nil); err == nil {
		t.Error("a job that is not there")
	}
	rec, err := load(w)
	if err != nil || !slices.Equal(rec.Jobs[0].Found, []string{PartFloor, PartUnit}) || rec.Jobs[0].State != StateRunning {
		t.Fatalf("%+v %v", rec, err)
	}
	rec.Jobs[0].Found = []string{"<b>"}
	if rec.valid() == nil {
		t.Error("not a name")
	}
	// What a later version wrote is read after going back to this one.
	b, err := os.ReadFile(filepath.Join(w.Dir, RecordFile))
	if err != nil {
		t.Fatal(err)
	}
	later := strings.Replace(string(b), `"state":"running"`, `"state":"failed","reason":"a_later_reason","later":{"a":1}`, 1)
	if err := os.WriteFile(filepath.Join(w.Dir, RecordFile), []byte(strings.Replace(later, `"floor"`, `"later-part"`, 1)), 0o640); err != nil {
		t.Fatal(err)
	}
	rec, err = load(w)
	if err != nil || rec.Jobs[0].State != StateFailed || len(namedParts(rec.Jobs[0].Found)) != 1 {
		t.Fatalf("%+v %v", rec, err)
	}
}
