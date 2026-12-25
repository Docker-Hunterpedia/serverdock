package store

import (
	"maps"
	"slices"
	"strings"
	"testing"
)

// Migration 0031 (plan 0047; the plan's 0032 until 0046 lands), on an empty database and on a
// filled one of the version before: what exists keeps its meaning, every CHECK refuses its
// bad row, and a removed app, database, token, project or person takes with it what it should.
func TestMigration0031EmptyAndFilled(t *testing.T) {
	empty, err := openWithT(t, t.TempDir(), Options{})
	if err != nil {
		t.Fatal(err)
	}
	empty.Close()

	dir := t.TempDir()
	s, err := openWithT(t, dir, Options{Migrations: builtin[:30]})
	if err != nil {
		t.Fatal(err)
	}
	exec := func(q string, args ...any) {
		t.Helper()
		if _, err := s.W.Exec(q, args...); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
	exec(`INSERT INTO users(id, username, created_at) VALUES (1, 'a', 1)`)
	exec(`INSERT INTO projects(id, name, created_at) VALUES (1, 'shop', 'x')`)
	exec(`INSERT INTO services(id, project_id, name, image_ref, container_port, health_kind, health_timeout_s, health_passes, strategy, drain_s, stop_grace_s, created_at, updated_at)
		VALUES (1, 1, 'db', 'postgres:18', 5432, 'tcp', 60, 3, 'recreate', 10, 10, 'x', 'x')`)
	exec(`INSERT INTO databases(service_id, engine, db_name, db_user, created_at) VALUES (1, 'postgres', 'app', 'app', 'x')`)
	exec(`INSERT INTO api_tokens(id, user_id, name, prefix, hash, scope, created_at, expires_at) VALUES (1, 1, 'ai', 'sd_', x'01', 'read', 1, 9999999999), (2, 1, 'ci', 'sd_', x'02', 'write', 1, 9999999999)`)
	exec(`INSERT INTO notify_channels(name, kind, config_json, created_at, updated_at) VALUES ('ops', 'webhook', '{}', 1, 1)`)
	s.Close()
	if s, err = openWithT(t, dir, Options{}); err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	one := func(q string) (v string) {
		t.Helper()
		if err := s.R.QueryRow(q).Scan(&v); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
		return v
	}
	if got := one(`SELECT (SELECT sum(can_read_logs) FROM api_tokens) || '/' || (SELECT count(services_json) FROM notify_channels) || '/' || (SELECT count(push_sent_at) FROM alerts)`); got != "0/0/0" {
		t.Errorf("existing rows: %s", got)
	}

	type row = map[string]any
	insert := func(table string, r row) error {
		cols := slices.Sorted(maps.Keys(r))
		args := make([]any, len(cols))
		for i, c := range cols {
			args[i] = r[c]
		}
		_, err := s.W.Exec(`INSERT INTO `+table+`(`+strings.Join(cols, ",")+`) VALUES (?`+strings.Repeat(",?", len(cols)-1)+`)`, args...)
		return err
	}
	with := func(base row, kv ...any) row {
		r := maps.Clone(base)
		for i := 0; i < len(kv); i += 2 {
			r[kv[i].(string)] = kv[i+1]
		}
		return r
	}
	id24 := strings.Repeat("t", 24)
	term := row{"public_id": id24, "kind": "container", "user_id": 1, "session_ref": "s", "service_id": 1, "target": "shop/db", "created_at": 1}
	host := row{"public_id": id24, "kind": "host", "user_id": 1, "session_ref": "s", "target": "deploy", "created_at": 1}
	ended := []any{"state", "ended", "ended_at", 2, "end_reason", "closed"}
	reader := row{"service_id": 1, "account": "serverdock_reader", "password_enc": []byte{1}, "created_at": 1}
	key := row{"id": 1, "public_key": make([]byte, 65), "private_enc": []byte{1}, "created_at": 1}
	sub := row{"public_id": id24, "user_id": 1, "session_ref": "s", "endpoint_hash": make([]byte, 32), "sub_enc": []byte{1},
		"provider": "google", "origin": "https://panel.example.com", "label": "phone", "created_at": 1}
	for _, c := range []struct {
		table, what string
		row         row
	}{
		{"terminal_sessions", "a short id", with(term, "public_id", "abc")},
		{"terminal_sessions", "an unknown kind", with(term, "kind", "vm")},
		{"terminal_sessions", "an empty target", with(term, "target", "")},
		{"terminal_sessions", "a long target", with(term, "target", strings.Repeat("x", 201))},
		{"terminal_sessions", "an unknown state", with(term, "state", "closing")},
		{"terminal_sessions", "an unknown end reason", with(term, "state", "ended", "ended_at", 2, "end_reason", "other")},
		{"terminal_sessions", "may_still_run 2", with(term, "may_still_run", 2)},
		{"terminal_sessions", "ended without a time", with(term, "state", "ended", "end_reason", "closed")},
		{"terminal_sessions", "ended without a reason", with(term, "state", "ended", "ended_at", 2)},
		{"terminal_sessions", "a reason while waiting", with(term, "end_reason", "closed")},
		{"terminal_sessions", "open without an opening", with(term, "state", "open")},
		{"terminal_sessions", "a host terminal with an app", with(host, "service_id", 1)},
		{"terminal_sessions", "a host terminal with a container", with(host, "container_id", "c")},
		{"terminal_sessions", "a host terminal with an exec", with(host, "exec_id", "e")},
		{"terminal_sessions", "a host shell that may run", with(host, append(ended, "may_still_run", 1)...)},
		{"database_readers", "another account", with(reader, "account", "postgres")},
		{"push_keys", "a second key", with(key, "id", 2)},
		{"push_keys", "a short public key", with(key, "public_key", []byte{4})},
		{"push_subscriptions", "a short id", with(sub, "public_id", "abc")},
		{"push_subscriptions", "a short endpoint hash", with(sub, "endpoint_hash", []byte{1})},
		{"push_subscriptions", "an unknown provider", with(sub, "provider", "other")},
		{"push_subscriptions", "an empty label", with(sub, "label", "")},
		{"push_subscriptions", "a long label", with(sub, "label", strings.Repeat("x", 61))},
		{"push_subscriptions", "show_names 2", with(sub, "show_names", 2)},
		{"push_subscriptions", "an unknown error", with(sub, "last_error", "x", "last_error_at", 1, "failing_since", 1)},
		{"push_subscriptions", "an error without a time", with(sub, "last_error", "busy")},
		{"push_subscriptions", "a time without an error", with(sub, "last_error_at", 1)},
		{"push_subscriptions", "an error without its start", with(sub, "last_error", "busy", "last_error_at", 1)},
		{"push_subscriptions", "a start without an error", with(sub, "failing_since", 1)},
	} {
		if err := insert(c.table, c.row); err == nil {
			t.Errorf("%s: %s was accepted", c.table, c.what)
			s.W.Exec(`DELETE FROM ` + c.table)
		} else if !strings.Contains(err.Error(), "constraint") {
			t.Errorf("%s: %s: %v", c.table, c.what, err)
		}
	}
	for what, q := range map[string]string{
		"a write token that reads logs":  `UPDATE api_tokens SET can_read_logs = 1 WHERE id = 2`,
		"can_read_logs 2":                `UPDATE api_tokens SET can_read_logs = 2 WHERE id = 1`,
		"a list of apps that is no JSON": `UPDATE notify_channels SET services_json = 'x'`,
	} {
		if _, err := s.W.Exec(q); err == nil || !strings.Contains(err.Error(), "constraint") {
			t.Errorf("%s: %v", what, err)
		}
	}
	for table, r := range map[string]row{"terminal_sessions": term, "database_readers": reader, "push_keys": key, "push_subscriptions": sub} {
		if err := insert(table, r); err != nil {
			t.Fatalf("%s: %v", table, err)
		}
	}
	if err := insert("terminal_sessions", with(host, append(ended, "public_id", strings.Repeat("h", 24))...)); err != nil {
		t.Fatal(err)
	}
	exec(`UPDATE api_tokens SET can_read_logs = 1 WHERE id = 1`)
	exec(`INSERT INTO token_log_projects(token_id, project_id) VALUES (1, 1)`)
	exec(`UPDATE notify_channels SET services_json = '[1]'`)

	// The trail of a terminal outlives its app; the reader account and the log grant do not.
	exec(`DELETE FROM services WHERE id = 1`)
	exec(`DELETE FROM projects WHERE id = 1`)
	if got := one(`SELECT (SELECT count(*) || quote(max(service_id)) FROM terminal_sessions) || '/' || (SELECT count(*) FROM database_readers) || '/' || (SELECT count(*) FROM token_log_projects)`); got != "2NULL/0/0" {
		t.Errorf("after the app and project went: %s", got)
	}
	exec(`DELETE FROM api_tokens`)
	exec(`DELETE FROM users WHERE id = 1`)
	if got := one(`SELECT (SELECT count(*) FROM terminal_sessions) + (SELECT count(*) FROM push_subscriptions)`); got != "0" {
		t.Errorf("after the person went: %s", got)
	}
}
