package store

import (
	"maps"
	"slices"
	"strings"
	"testing"
)

// Migration 0031 (plan 0046) on a filled database of the version before: what exists keeps its
// meaning, every CHECK and unique index refuses its bad row, and a deleted app ends the way
// back.
func TestMigration0031OnAFilledDatabase(t *testing.T) {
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
	exec(`INSERT INTO servers(name, state, created_at, updated_at) VALUES ('web2', 'pending', 'x', 'x')`)
	exec(`INSERT INTO projects(id, name, created_at) VALUES (1, 'shop', 'x'), (2, 'shop-2', 'x'), (3, 'blog', 'x')`)
	for id := 1; id <= 6; id++ {
		exec(`INSERT INTO services(id, project_id, name, image_ref, container_port, health_kind, health_timeout_s, health_passes, strategy, drain_s, stop_grace_s, created_at, updated_at)
			VALUES (?, ?, ?, 'nginx:1', 80, 'tcp', 60, 3, 'blue_green', 10, 10, 'x', 'x')`, id, (id+1)/2, string(rune('a'+id)))
	}
	exec(`INSERT INTO domains(id, name, kind, service_id, created_at) VALUES (1, 'a.example.com', 'app', 1, 'x')`)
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
	if got := one(`SELECT sum(restore_hold) || '/' || count(*) FROM services`); got != "0/6" {
		t.Errorf("existing apps: %s", got)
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
	refused := func(table, what string, r row) {
		t.Helper()
		err := insert(table, r)
		if err == nil {
			t.Errorf("%s: %s was accepted", table, what)
			s.W.Exec(`DELETE FROM ` + table)
		} else if !strings.Contains(err.Error(), "constraint") {
			t.Errorf("%s: %s: %v", table, what, err)
		}
	}

	move := row{"mode": "move", "from_service_id": 1, "from_ref": "shop/a", "to_service_id": 3, "to_ref": "shop-2/a",
		"to_server": "web2", "to_instance": "i", "to_cert_serial": "s", "state": "preparing", "choices_json": "{}",
		"actor_kind": "user", "actor_id": "1", "created_at": "x"}
	for what, r := range map[string]row{
		"an unknown mode":                with(move, "mode", "clone"),
		"an unknown state":               with(move, "state", "open"),
		"choices that are not JSON":      with(move, "choices_json", "x"),
		"swap_names 2":                   with(move, "swap_names", 2),
		"swapped 2":                      with(move, "swapped", 2),
		"a hold of 0 minutes":            with(move, "max_hold_min", 0),
		"a hold of 361 minutes":          with(move, "max_hold_min", 361),
		"a long reason":                  with(move, "reason", strings.Repeat("r", 513)),
		"the same server":                with(move, "from_server", "WEB2", "from_instance", "i", "from_cert_serial", "s"),
		"both the panel's server":        with(move, "to_server", nil, "to_instance", nil, "to_cert_serial", nil),
		"a server without its instance":  with(move, "to_instance", nil),
		"a server without its serial":    with(move, "to_cert_serial", nil),
		"a panel's server with a serial": with(move, "from_cert_serial", "s"),
		"a switched copy":                with(move, "mode", "copy", "state", "switched"),
		"a copy that swaps names":        with(move, "mode", "copy", "swap_names", 1),
	} {
		refused("app_moves", what, r)
	}

	ca := row{"id": 1, "name": "corp", "zones_json": `["corp.internal"]`, "root_pem": "r", "issuer_pem": "i", "issuer_key": []byte{1}, "state": "active", "not_after": "x", "created_at": "x"}
	for what, r := range map[string]row{
		"an empty name":          with(ca, "name", ""),
		"zones that are no list": with(ca, "zones_json", "{}"),
		"an unknown state":       with(ca, "state", "new"),
		"active without a key":   with(ca, "issuer_key", nil),
		"retired with a key":     with(ca, "state", "retired"),
	} {
		refused("internal_ca", what, r)
	}
	if err := insert("internal_ca", ca); err != nil {
		t.Fatal(err)
	}
	refused("internal_ca", "a second active one", with(ca, "id", 2, "name", "two"))

	cert := row{"domain_id": 1, "server_name": "web2", "source": "own", "state": "requested", "requested_at": "x"}
	for what, r := range map[string]row{
		"an unknown source":         with(cert, "source", "public"),
		"an unknown state":          with(cert, "state", "new"),
		"internal without a CA":     with(cert, "source", "internal"),
		"own with a CA":             with(cert, "ca_id", 1),
		"installed without a chain": with(cert, "state", "installed"),
		"a long reason":             with(cert, "reason", strings.Repeat("r", 301)),
		"an unknown server":         with(cert, "server_name", "nowhere"),
		"an unknown domain":         with(cert, "domain_id", 99),
	} {
		refused("site_certificates", what, r)
	}
	if err := insert("site_certificates", cert); err != nil {
		t.Fatal(err)
	}
	refused("site_certificates", "a second row of one server, in another case", with(cert, "server_name", "WEB2"))
	if err := insert("site_certificates", with(cert, "server_name", nil, "source", "internal", "ca_id", 1)); err != nil {
		t.Fatal("the panel's server beside an enrolled one: ", err)
	}
	refused("site_certificates", "a second row of the panel's server", with(cert, "server_name", nil))
	if _, err := s.W.Exec(`DELETE FROM internal_ca`); err == nil {
		t.Error("a CA that a certificate uses was deleted")
	}

	if err := insert("app_moves", move); err != nil {
		t.Fatal(err)
	}
	refused("app_moves", "a second open move of one app", with(move, "to_service_id", 4))
	refused("app_moves", "one new app for two moves", with(move, "from_service_id", 2))
	// A chain: the new app of one move is the old one of the next.
	for _, r := range []row{
		with(move, "from_service_id", 3, "to_service_id", 5, "state", "switched"),
		with(move, "from_service_id", 2, "to_service_id", 4, "state", "returned"),
		with(move, "from_service_id", 4, "to_service_id", 6, "state", "done"),
	} {
		if err := insert("app_moves", r); err != nil {
			t.Fatal(err)
		}
	}
	exec(`UPDATE app_moves SET state = 'switched' WHERE from_service_id = 1`)

	exec(`DELETE FROM services WHERE id = 1`)
	if got := one(`SELECT state || quote(from_service_id) || (finished_at IS NOT NULL) FROM app_moves WHERE to_service_id = 3`); got != "doneNULL1" {
		t.Errorf("after the old app was deleted: %s", got)
	}
	exec(`DELETE FROM services WHERE id = 5`)
	if got := one(`SELECT state || quote(to_service_id) FROM app_moves WHERE from_service_id = 3`); got != "doneNULL" {
		t.Errorf("after the new app was deleted: %s", got)
	}
	// A project does not take its apps along (services.project_id is RESTRICT): each is deleted.
	exec(`DELETE FROM services WHERE id = 2`)
	if got := one(`SELECT state || quote(from_service_id) FROM app_moves WHERE to_service_id = 4`); got != "doneNULL" {
		t.Errorf("after the third delete: %s", got)
	}
	exec(`DELETE FROM domains`)
	exec(`DELETE FROM servers`)
	if got := one(`SELECT (SELECT count(*) FROM site_certificates) || '/' || (SELECT count(*) FROM pragma_foreign_key_check)`); got != "0/0" {
		t.Errorf("after the deletes: %s", got)
	}
}
