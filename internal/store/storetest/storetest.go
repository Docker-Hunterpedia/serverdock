// Package storetest opens a migrated store for tests without running every
// migration again. The first call migrates one database and keeps its bytes;
// each later call writes those bytes into the test's own directory and opens
// that copy with store.Open, which finds nothing left to apply. Under -race a
// full migration costs over a second, and packages with hundreds of tests
// otherwise spend most of their time there.
//
// Only test code imports this package.
package storetest

import (
	"context"
	"os"
	"path/filepath"
	"sync"
	"testing"

	"github.com/Docker-Hunterpedia/serverdock/internal/store"
)

// dbFile is the database file store.Open creates in its directory.
const dbFile = "serverdock.db"

var (
	once     sync.Once
	template []byte
	tmplErr  error
)

func build() {
	dir, err := os.MkdirTemp("", "storetest-")
	if err != nil {
		tmplErr = err
		return
	}
	defer os.RemoveAll(dir)
	st, err := store.Open(context.Background(), dir)
	if err != nil {
		tmplErr = err
		return
	}
	// Close merges the write-ahead log, so the one file holds the whole database.
	if err := st.Close(); err != nil {
		tmplErr = err
		return
	}
	if _, err := os.Stat(filepath.Join(dir, dbFile+"-wal")); err == nil {
		tmplErr = os.ErrExist // the log was not merged: a copy of the main file alone would be incomplete
		return
	}
	template, tmplErr = os.ReadFile(filepath.Join(dir, dbFile))
}

// Open returns a migrated store in a new temporary directory, closed when the
// test ends. It is the same as store.Open on t.TempDir().
func Open(t testing.TB) *store.Store {
	t.Helper()
	return OpenIn(t, t.TempDir())
}

// OpenIn is Open in a directory of the test's own. A database that is already there is
// opened as it is, so a test can close a store and open it again.
func OpenIn(t testing.TB, dir string) *store.Store {
	t.Helper()
	once.Do(build)
	if tmplErr != nil {
		t.Fatalf("storetest: build the migrated template: %v", tmplErr)
	}
	file := filepath.Join(dir, dbFile)
	if _, err := os.Stat(file); os.IsNotExist(err) {
		if err := os.WriteFile(file, template, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	st, err := store.Open(context.Background(), dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	return st
}
