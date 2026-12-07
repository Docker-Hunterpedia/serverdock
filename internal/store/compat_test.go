package store

import (
	"context"
	"database/sql"
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

// dbCase builds a database in a fresh dir and says what a start and CheckCompatible
// must both answer.
type dbCase struct {
	name    string
	build   func(t *testing.T, dir string)
	refusal bool // a start is refused for a reason no retry fixes
}

func compatCases() []dbCase {
	migrated := func(t *testing.T, dir string) {
		s, err := openWith(ctx, dir, Options{})
		if err != nil {
			t.Fatal(err)
		}
		s.Close()
	}
	exec := func(t *testing.T, dir, q string) {
		db, err := openRaw(dir)
		if err != nil {
			t.Fatal(err)
		}
		defer db.Close()
		if _, err := db.Exec(q); err != nil {
			t.Fatal(err)
		}
	}
	return []dbCase{
		{"no database", func(t *testing.T, dir string) {}, false},
		{"empty file", func(t *testing.T, dir string) {
			if err := os.WriteFile(filepath.Join(dir, fileName), nil, 0o600); err != nil {
				t.Fatal(err)
			}
		}, false},
		{"phase 0", func(t *testing.T, dir string) { makePhase0(t, dir, 0) }, false},
		{"current", migrated, false},
		{"newer schema", func(t *testing.T, dir string) {
			migrated(t, dir)
			exec(t, dir, `INSERT INTO schema_migrations (version, name, sha256, applied_at) VALUES (999, 'x', 'x', 'x')`)
		}, true},
		{"edited migration", func(t *testing.T, dir string) {
			migrated(t, dir)
			exec(t, dir, `UPDATE schema_migrations SET sha256 = 'edited' WHERE version = 1`)
		}, true},
		{"gap in the history", func(t *testing.T, dir string) {
			migrated(t, dir)
			exec(t, dir, `DELETE FROM schema_migrations WHERE version = 2`)
		}, true},
		{"tables but no meta", func(t *testing.T, dir string) {
			exec(t, dir, `CREATE TABLE stranger (a TEXT)`)
		}, true},
	}
}

func TestCheckCompatibleEqualsServerCheck(t *testing.T) {
	for _, c := range compatCases() {
		t.Run(c.name, func(t *testing.T) {
			dir := t.TempDir()
			c.build(t, dir)
			before := listDir(t, dir)
			cerr := CheckCompatible(dir)
			if after := listDir(t, dir); after != before {
				t.Errorf("CheckCompatible changed the directory: %s -> %s", before, after)
			}
			// A start on a copy of the same directory (a start migrates, so the check ran first).
			cp := t.TempDir()
			copyDir(t, dir, cp)
			s, serr := openWith(ctx, cp, Options{})
			if serr == nil {
				s.Close()
			}
			if (cerr == nil) != (serr == nil) {
				t.Fatalf("CheckCompatible = %v but a start gave %v", cerr, serr)
			}
			if cerr != nil && !IsRefusal(cerr) {
				t.Errorf("an incompatible database must be a refusal: %v", cerr)
			}
			if serr != nil && IsRefusal(serr) != c.refusal {
				t.Errorf("start error refusal=%v want %v: %v", IsRefusal(serr), c.refusal, serr)
			}
		})
	}
}

func listDir(t *testing.T, dir string) string {
	t.Helper()
	ents, _ := os.ReadDir(dir)
	var out []string
	for _, e := range ents {
		fi, _ := e.Info()
		out = append(out, e.Name()+":"+strconv.FormatInt(fi.Size(), 10))
	}
	return strings.Join(out, ",")
}

func copyDir(t *testing.T, from, to string) {
	t.Helper()
	ents, _ := os.ReadDir(from)
	for _, e := range ents {
		b, err := os.ReadFile(filepath.Join(from, e.Name()))
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(to, e.Name()), b, 0o600); err != nil {
			t.Fatal(err)
		}
	}
}

func TestRefusalClassification(t *testing.T) {
	// Newer, checksum, gap are covered above. The foreign key and free-space cases:
	dir := t.TempDir()
	s, err := openWithT(t, dir, Options{Migrations: list(mParentChild)})
	if err != nil {
		t.Fatal(err)
	}
	s.Close()
	_, err = openWith(ctx, dir, Options{Migrations: list(mParentChild, mBadFK)})
	if err == nil || !IsRefusal(err) {
		t.Fatalf("a foreign key violation is a refusal, got %v", err)
	}
	dir2 := t.TempDir()
	s, _ = openWith(ctx, dir2, Options{Migrations: list()})
	s.Close()
	_, err = openWith(ctx, dir2, Options{Migrations: list(mParentChild), FreeSpace: func(string) (uint64, error) { return 0, nil }})
	if err == nil || !IsRefusal(err) || !strings.Contains(err.Error(), "sudo serverdock start") {
		t.Fatalf("no space for the backup is a refusal that says how to continue: %v", err)
	}
	// A locked directory is not a refusal: a restart may succeed.
	dir3 := t.TempDir()
	first, err := openWith(ctx, dir3, Options{})
	if err != nil {
		t.Fatal(err)
	}
	defer first.Close()
	if _, err := openWith(ctx, dir3, Options{}); !errors.Is(err, ErrLocked) || IsRefusal(err) {
		t.Fatalf("a locked directory must stay retryable: %v", err)
	}
}

func TestStatusLinesDuringMigration(t *testing.T) {
	dir := t.TempDir()
	s, _ := openWith(ctx, dir, Options{Migrations: list()})
	s.Close()
	var mu sync.Mutex
	var got []string
	s, err := openWithT(t, dir, Options{Migrations: list(mParentChild, mRebuild), Status: func(m string) { mu.Lock(); got = append(got, m); mu.Unlock() }})
	if err != nil {
		t.Fatal(err)
	}
	_ = s
	want := "backing up the database before migrating|migrating 1 of 2|migrating 2 of 2"
	if strings.Join(got, "|") != want {
		t.Fatalf("got %q want %q", got, want)
	}
}

// A migration that is stuck inside SQLite stops when its context ends: the
// transaction is rolled back and the backup's temporary file is removed.
func TestCancelDuringMigrationInterruptsSQLiteAndRollsBack(t *testing.T) {
	dir := t.TempDir()
	s, _ := openWith(ctx, dir, Options{Migrations: list()})
	s.Close()
	slow := Migration{2, "0002_slow", `CREATE TABLE t (a INTEGER) STRICT;
		WITH RECURSIVE c(x) AS (SELECT 1 UNION ALL SELECT x + 1 FROM c WHERE x < 2000000000) INSERT INTO t SELECT max(x) FROM c;`}
	cctx, cancel := context.WithTimeout(ctx, 300*time.Millisecond)
	defer cancel()
	start := time.Now()
	_, err := openWith(cctx, dir, Options{Migrations: list(slow)})
	if err == nil {
		t.Fatal("the stuck migration finished")
	}
	if took := time.Since(start); took > 10*time.Second {
		t.Fatalf("the interrupt took %v", took)
	}
	s, err = openWith(ctx, dir, Options{Migrations: list()})
	if err != nil {
		t.Fatalf("the database must be as before: %v", err)
	}
	defer s.Close()
	if v := versions(t, s.R); len(v) != 1 {
		t.Fatalf("versions %v: the stuck migration left a trace", v)
	}
	var n int
	if err := s.R.QueryRow(`SELECT count(*) FROM sqlite_master WHERE name = 't'`).Scan(&n); err != nil || n != 0 {
		t.Fatalf("table t exists after rollback: %d %v", n, err)
	}
	tmps, _ := filepath.Glob(filepath.Join(dir, backupDir, "*.tmp"))
	if len(tmps) != 0 {
		t.Fatalf("backup temp files left: %v", tmps)
	}
}

func openRaw(dir string) (*sql.DB, error) {
	return sql.Open("sqlite", dsn(filepath.Join(dir, fileName), true))
}

// After a crash the -wal holds writes the database file lacks: reading it without a
// server would show the wrong history, so CheckCompatible says "unknown", which is
// neither a refusal nor "compatible".
func TestCheckCompatibleUnmergedWALIsUnknown(t *testing.T) {
	dir := t.TempDir()
	s, err := openWith(ctx, dir, Options{})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if _, err := s.W.Exec(`CREATE TABLE crash_t (a INTEGER)`); err != nil {
		t.Fatal(err)
	}
	// Copy the files while the server still has the database open: a crash image.
	cp := t.TempDir()
	copyDir(t, dir, cp)
	if st, err := os.Stat(filepath.Join(cp, fileName+"-wal")); err != nil || st.Size() == 0 {
		t.Skipf("no unmerged -wal in the copy (%v): cannot build the case", err)
	}
	err = CheckCompatible(cp)
	if err == nil {
		t.Fatal("an unmerged -wal was reported as compatible")
	}
	if !IsUnknown(err) || IsRefusal(err) {
		t.Fatalf("want unknown and not a refusal, got %v", err)
	}
	// A real refusal stays a refusal.
	bad := t.TempDir()
	cases := compatCases()
	for _, c := range cases {
		if c.name == "newer schema" {
			c.build(t, bad)
		}
	}
	if err := CheckCompatible(bad); !IsRefusal(err) || IsUnknown(err) {
		t.Fatalf("a newer schema must be a refusal, not unknown: %v", err)
	}
}
