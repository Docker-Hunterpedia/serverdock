package audit

import (
	"strconv"
	"testing"
)

func readSplit(t *testing.T, l *Logger) (string, bool) {
	t.Helper()
	var v string
	err := l.st.R.QueryRowContext(ctx, `SELECT value FROM meta WHERE key = ?`, LoginSplitKey).Scan(&v)
	return v, err == nil
}

func TestEnsureLoginSplitIsTheNextIDAndWrittenOnce(t *testing.T) {
	st := newStore(t)
	l := newLogger(t, st)
	seed(t, l, 3) // ids 1..3
	if _, ok := readSplit(t, l); ok {
		t.Fatal("the setting exists before it was written")
	}
	if err := EnsureLoginSplit(ctx, st); err != nil {
		t.Fatal(err)
	}
	if v, ok := readSplit(t, l); !ok || v != "4" {
		t.Fatalf("split = %q, %v; want 4", v, ok)
	}
	// Rows appended later and a second start do not move it.
	seed(t, l, 5)
	if err := EnsureLoginSplit(ctx, st); err != nil {
		t.Fatal(err)
	}
	if v, _ := readSplit(t, l); v != "4" {
		t.Fatalf("a later start moved the boundary to %q", v)
	}
}

func TestEnsureLoginSplitOnAnEmptyLog(t *testing.T) {
	st := newStore(t)
	l := newLogger(t, st)
	if err := EnsureLoginSplit(ctx, st); err != nil {
		t.Fatal(err)
	}
	v, ok := readSplit(t, l)
	if n, err := strconv.Atoi(v); !ok || err != nil || n != 1 {
		t.Fatalf("split = %q", v)
	}
}
