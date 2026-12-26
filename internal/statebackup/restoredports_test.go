package statebackup

import (
	"fmt"
	"path/filepath"
	"strings"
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

// Plan 0044: a restored app from a template that stands in public with a claimed first
// account is closed until an administrator looked at it; one behind a login, one that
// generates its password and one of one's own stay as they were.
func TestRestoreClosesClaimedTemplateApps(t *testing.T) {
	dir, st := liveData(t)
	stack := func(name, source string, account any) int64 {
		svc := addApp(t, st.W, name)
		var project int64
		if err := st.W.QueryRow(`SELECT project_id FROM services WHERE id = ?`, svc).Scan(&project); err != nil {
			t.Fatal(err)
		}
		if _, err := st.W.Exec(`INSERT INTO compose_stacks(project_id, source, template, template_version, account, applied_at) VALUES (?, ?, 'uptime-kuma', '1', ?, 'x')`, project, source, account); err != nil {
			t.Fatal(err)
		}
		if _, err := st.W.Exec(`INSERT INTO domains(service_id, name, kind, created_at) VALUES (?, ?, 'app', 'x')`, svc, name+".example.com"); err != nil {
			t.Fatal(err)
		}
		return svc
	}
	stack("public", "template", "claimed")
	behind := stack("behind", "template", "claimed")
	stack("generated", "template", nil)
	// A public port and no domain is in public too.
	ported := stack("ported", "template", "claimed")
	if _, err := st.W.Exec(`DELETE FROM domains WHERE service_id = ?`, ported); err != nil {
		t.Fatal(err)
	}
	if _, err := st.W.Exec(`UPDATE services SET public_port = 3999 WHERE id = ?`, ported); err != nil {
		t.Fatal(err)
	}
	if _, err := st.W.Exec(`INSERT INTO site_logins(service_id, username, password_hash, created_at, updated_at) VALUES (?, 'owner', 'h', 1, 1)`, behind); err != nil {
		t.Fatal(err)
	}
	c, err := create(t, dir, st, testKey(t), time.Now(), nil)
	if err != nil {
		t.Fatal(err)
	}
	st.Close()
	restoreInto(t, dir, filepath.Join(dir, StateDir, c.Name), time.Date(2026, 12, 24, 12, 0, 0, 0, time.UTC))
	var got string
	after := reopen(t, dir)
	if err := after.R.QueryRow(`SELECT group_concat(p.name) FROM services s JOIN projects p ON p.id = s.project_id WHERE s.maintenance = 1`).Scan(&got); err != nil {
		t.Fatal(err)
	}
	if got != "public,ported" {
		t.Errorf("in maintenance: %q", got)
	}
	if err := after.R.QueryRow(`SELECT group_concat(p.name || ':' || ifnull(c.account, '-')) FROM (SELECT * FROM compose_stacks ORDER BY project_id) c JOIN projects p ON p.id = c.project_id`).Scan(&got); err != nil {
		t.Fatal(err)
	}
	if got != "public:unclaimed,behind:unclaimed,generated:-,ported:unclaimed" {
		t.Errorf("accounts: %q", got)
	}
}

// Plan 0045: previews are thrown away by a restore; one that already ended stays as it was.
func TestRestoreRemovesOpenPreviews(t *testing.T) {
	dir, st := liveData(t)
	addApp(t, st.W, "shop")
	for i, state := range []string{"active", "waiting", "closed"} {
		if _, err := st.W.Exec(`INSERT INTO previews(base_project, number, state, fork, head_ref, head_sha, event_at, provider, status_host, status_repo, expires_at, created_at, updated_at, closed_at)
			VALUES ('shop', ?1, ?2, 0, 'topic', ?3, 'x', 'gitea', 'git.example', 'a/b', 'x', 'x', 'x', CASE ?2 WHEN 'closed' THEN 'x' END)`, i+1, state, strings.Repeat("a", 40)); err != nil {
			t.Fatal(err)
		}
	}
	// One that was being removed to be made again would be made after the restore, unasked.
	if _, err := st.W.Exec(`INSERT INTO previews(base_project, number, state, reason_code, fork, head_ref, head_sha, event_at, provider, status_host, status_repo, expires_at, created_at, updated_at)
		VALUES ('shop', 4, 'removing', 'reopened', 0, 'topic', ?, 'x', 'gitea', 'git.example', 'a/b', 'x', 'x', 'x')`, strings.Repeat("a", 40)); err != nil {
		t.Fatal(err)
	}
	c, err := create(t, dir, st, testKey(t), time.Now(), nil)
	if err != nil {
		t.Fatal(err)
	}
	st.Close()
	restoreInto(t, dir, filepath.Join(dir, StateDir, c.Name), time.Date(2026, 12, 24, 12, 0, 0, 0, time.UTC))
	var got string
	if err := reopen(t, dir).R.QueryRow(`SELECT group_concat(state || ':' || ifnull(reason_code, '-')) FROM (SELECT * FROM previews ORDER BY number)`).Scan(&got); err != nil {
		t.Fatal(err)
	}
	if got != "removing:restored,removing:restored,closed:-,removing:restored" {
		t.Errorf("previews: %q", got)
	}
}
