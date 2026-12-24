package databases

import (
	"context"
	"database/sql"
	"fmt"
	"testing"
)

// A database's delete is told which service goes first.
func TestPoolerDeleteFirst(t *testing.T) {
	g := newPoolRig(t)
	if ids, err := g.p.DeleteFirst(context.Background(), g.pg.service); err != nil || len(ids) != 0 {
		t.Errorf("no pooler: %v %v", ids, err)
	}
	g.set(t, map[string]any{"service": "shop/db"})
	if ids, err := g.p.DeleteFirst(context.Background(), g.pg.service); err != nil || len(ids) != 1 || ids[0] != g.id(t, "db-pool") {
		t.Errorf("%v %v", ids, err)
	}
}

func TestPoolerCloneRow(t *testing.T) {
	g := newPoolRig(t)
	g.set(t, map[string]any{"service": "shop/db", "mode": "session"})
	for _, c := range []struct {
		name string
		in   map[string]any
	}{
		{"databases.create", map[string]any{"project": "copy", "name": "db", "engine": Postgres}},
		{"services.create", map[string]any{"project": "copy", "name": "db-pool", "image_ref": PoolerImage}},
	} {
		if _, err := g.call(admin(), c.name, c.in); err != nil {
			t.Fatal(err)
		}
	}
	id := func(name string) (id int64) {
		if err := g.st.R.QueryRow(`SELECT s.id FROM services s JOIN projects p ON p.id = s.project_id WHERE p.name = 'copy' AND s.name = ?`, name).Scan(&id); err != nil {
			t.Fatal(err)
		}
		return id
	}
	var source int64
	if err := g.st.R.QueryRow(`SELECT service_id FROM db_poolers`).Scan(&source); err != nil {
		t.Fatal(err)
	}
	database, pooler := id("db"), id("db-pool")
	var notes []string
	err := g.st.WriteTx(context.Background(), func(tx *sql.Tx) error {
		note := func(f string, a ...any) { notes = append(notes, fmt.Sprintf(f, a...)) }
		if err := g.p.Cloned(context.Background(), tx, g.pg.service, database, note); err != nil {
			return err
		}
		return g.p.Cloned(context.Background(), tx, source, pooler, note)
	})
	var got int64
	var mode string
	if err != nil || g.st.R.QueryRow(`SELECT database_id, mode FROM db_poolers WHERE service_id = ?`, pooler).Scan(&got, &mode) != nil || got != database || mode != "session" || len(notes) != 1 {
		t.Fatalf("%v %d %s %q", err, got, mode, notes)
	}
}
