package statebackup

import (
	"fmt"
	"path/filepath"
	"testing"
	"time"
)

// After a restore no public port opens by itself: database access is gone and every other
// forward is held until an administrator confirms it. The live records are untouched when
// the restore is only rehearsed.
func TestRestoreHoldsThePublicPortsAndDropsDatabaseAccess(t *testing.T) {
	dir, st := liveData(t)
	app := addApp(t, st.W, "shop")
	db := addApp(t, st.W, "data")
	insertID(t, st.W, `INSERT INTO databases(service_id, engine, db_name, db_user, schedule_cron, schedule_tz, keep, created_at) VALUES (?, 'postgres', 'app', 'app', '', 'UTC', 5, 'x')`, db)
	add := func(svc int64, port int, mode string) {
		insertID(t, st.W, `INSERT INTO port_forwards(service_id, proto, public_port, container_port, mode, allow_json, created_at, updated_at)
			VALUES (?, 'tcp', ?, 5432, ?, '["192.0.2.0/24"]', 1, 1)`, svc, port, mode)
	}
	add(app, 5000, "plain")
	add(db, 5001, "postgres")
	c, err := create(t, dir, st, testKey(t), time.Now(), nil)
	if err != nil {
		t.Fatal(err)
	}
	st.Close()
	at := time.Date(2026, 12, 24, 12, 0, 0, 0, time.UTC)
	restoreInto(t, dir, filepath.Join(dir, StateDir, c.Name), at)
	after := reopen(t, dir)
	var got string
	if err := after.R.QueryRow(`SELECT group_concat(public_port || ':' || mode || ':' || held || ':' || updated_at) FROM port_forwards`).Scan(&got); err != nil {
		t.Fatal(err)
	}
	if want := fmt.Sprintf("5000:plain:1:%d", at.Unix()); got != want {
		t.Errorf("forwards %q, want %q", got, want)
	}
}
