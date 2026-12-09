//go:build releasetestkeys

package store

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/e2e/relset"
)

// The extra migrations of the install end-to-end releases (internal/e2e/relset) do what the scenarios rely on, in the
// test build only: one that waits and finishes, one that the migration cap cuts, one that fails for good.
// Run with -tags releasetestkeys.
func e2eMigrations(t *testing.T, version string) []Migration {
	t.Helper()
	base := KnownSchema()
	for _, r := range relset.Releases(base) {
		if r.Version != version {
			continue
		}
		ms := BuiltinMigrations()
		for i, m := range r.Migrations {
			ms = append(ms, Migration{Version: base + 1 + i, Name: fmt.Sprintf("%04d_%s", base+1+i, m.Suffix), SQL: m.SQL})
		}
		return ms
	}
	t.Fatalf("no release %s", version)
	return nil
}

func TestE2EMigrationsSlowEndlessAndBad(t *testing.T) {
	// The marker migration alone applies and the schema moves by one.
	dir := t.TempDir()
	st, err := OpenWith(context.Background(), dir, Options{Migrations: e2eMigrations(t, relset.New)})
	if err != nil {
		t.Fatal(err)
	}
	st.Close()

	// The slow one finishes (the function waits for the number of milliseconds it is given; the real one waits 150 s).
	ms := e2eMigrations(t, relset.Slow)
	ms[len(ms)-1].SQL = "SELECT e2e_sleep(300);"
	start := time.Now()
	st, err = OpenWith(context.Background(), dir, Options{Migrations: ms})
	if err != nil {
		t.Fatal(err)
	}
	st.Close()
	if time.Since(start) < 300*time.Millisecond {
		t.Errorf("the slow migration took %s", time.Since(start))
	}
	if got := relset.Releases(KnownSchema()); got[2].Migrations[1].SQL != "SELECT e2e_sleep(150000);\n" {
		t.Errorf("the real slow migration is %q", got[2].Migrations[1].SQL)
	}

	// The endless one never ends: the context's end cuts it and rolls it back, which is what the cap does.
	dir2 := t.TempDir()
	st, err = OpenWith(context.Background(), dir2, Options{Migrations: e2eMigrations(t, relset.New)})
	if err != nil {
		t.Fatal(err)
	}
	st.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	_, err = OpenWith(ctx, dir2, Options{Migrations: e2eMigrations(t, relset.Cap)})
	var mc *MigrationCanceled
	if !errors.As(err, &mc) || !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("the endless migration ended with %v, want a cancel by the deadline", err)
	}
	if mc.Schema != KnownSchema()+1 {
		t.Errorf("the schema after the cut is %d, want %d", mc.Schema, KnownSchema()+1)
	}

	// The bad one is a refusal (exit 78 in the server), not a transient failure.
	dir3 := t.TempDir()
	_, err = OpenWith(context.Background(), dir3, Options{Migrations: e2eMigrations(t, relset.Bad)})
	if !IsRefusal(err) {
		t.Fatalf("the bad migration ended with %v, want a refusal", err)
	}
}
