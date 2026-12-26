package store

import (
	"maps"
	"slices"
	"strings"
	"testing"
)

// Migration 0030 (plan 0045) on a filled database of the version before: what exists keeps its
// meaning, every CHECK refuses its bad row, and a removed wildcard, project or app takes with
// it only what it should.
func TestMigration0030OnAFilledDatabase(t *testing.T) {
	dir := t.TempDir()
	s, err := openWithT(t, dir, Options{Migrations: builtin[:29]})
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
	exec(`INSERT INTO servers(name, state, created_at, updated_at) VALUES ('web2', 'pending', 'x', 'x')`)
	exec(`INSERT INTO git_credentials(id, name, host, username, token, created_at, updated_at) VALUES (1, 'g', 'h', 'u', x'00', 'x', 'x')`)
	exec(`INSERT INTO projects(id, name, created_at) VALUES (1, 'shop', 'x'), (2, 'shop-pr-12', 'x'), (3, 'blog', 'x')`)
	for id, project := range map[int]int{1: 1, 2: 2} {
		exec(`INSERT INTO services(id, project_id, name, image_ref, container_port, health_kind, health_timeout_s, health_passes, strategy, drain_s, stop_grace_s, created_at, updated_at)
			VALUES (?, ?, 'web', 'nginx:1', 80, 'tcp', 60, 3, 'blue_green', 10, 10, 'x', 'x')`, id, project)
	}
	exec(`INSERT INTO git_sources(service_id, kind, repo_url, branch, dockerfile, context_dir, created_at, updated_at) VALUES (1, 'git', 'https://example.com/a.git', 'main', 'Dockerfile', '.', 'x', 'x')`)
	exec(`INSERT INTO builds(id, service_id, number, status, trigger, ref, actor_kind, actor_id, created_at) VALUES (1, 1, 1, 'succeeded', 'user', 'main', 'user', '1', 'x')`)
	exec(`INSERT INTO jobs(id, kind, lock_key, state, payload_json, actor_kind, actor_id, actor_blob, enqueued_at, run_after, timeout_s, created_at)
		VALUES (1, 'deploy', 'service:1', 'queued', '{}', 'user', '1', '{}', 'x', 'x', 1, 'x')`)
	exec(`INSERT INTO domains(id, name, kind, service_id, created_at) VALUES (1, 'wild.example.com', 'app', 1, 'x'), (2, 'pr.example.com', 'app', 2, 'x')`)
	exec(`INSERT INTO domains(id, name, kind, created_at) VALUES (3, 'panel.example.com', 'panel', 'x')`)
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
	if got := one(`SELECT (SELECT low_priority FROM jobs) || '/' || (SELECT method || quote(pinned_ref) FROM git_sources) || '/' ||
		(SELECT method || quote(builder_name) FROM builds) || '/' || (SELECT count(served_by_id) FROM domains)`); got != "0/dockerfileNULL/dockerfileNULL/0" {
		t.Errorf("existing rows: %s", got)
	}

	sha := strings.Repeat("a", 40)
	id24 := strings.Repeat("h", 24)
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
	settings := row{"project_id": 1, "provider": "gitea", "repo_url": "https://example.com/a.git", "base_domain": "preview.example.com", "created_at": "x", "updated_at": "x"}
	preview := row{"id": 1, "base_project": "shop", "number": 12, "state": "creating", "fork": 0, "head_ref": "feature", "head_sha": sha, "event_at": "x",
		"provider": "gitea", "status_host": "example.com", "status_repo": "a/b", "expires_at": "x", "created_at": "x", "updated_at": "x"}
	hook := row{"public_id": id24, "service_id": 1, "secret": []byte{1}, "created_at": "x"}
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
	for what, r := range map[string]row{
		"enabled 2":                       with(settings, "enabled", 2),
		"an unknown provider":             with(settings, "provider", "bitbucket"),
		"an empty compose path":           with(settings, "compose_path", ""),
		"a long compose path":             with(settings, "compose_path", strings.Repeat("p", 256)),
		"shared_site_ok 2":                with(settings, "shared_site_ok", 2),
		"forks 2":                         with(settings, "forks", 2, "server_name", "web2"),
		"no open preview":                 with(settings, "max_open", 0),
		"21 open previews":                with(settings, "max_open", 21),
		"age 0":                           with(settings, "max_age_days", 0),
		"age 91":                          with(settings, "max_age_days", 91),
		"too little memory":               with(settings, "memory_mb", 63),
		"too much memory":                 with(settings, "memory_mb", 65537),
		"too little processor":            with(settings, "cpus_milli", 49),
		"too much processor":              with(settings, "cpus_milli", 64001),
		"names that are not JSON":         with(settings, "env_names_json", "x"),
		"a seed that is no list":          with(settings, "seed_json", "{}"),
		"a short hook id":                 with(settings, "hook_public_id", "abc"),
		"github without an installation":  with(settings, "provider", "github", "github_repo", "a/b"),
		"an installation without github":  with(settings, "github_installation", 1, "github_repo", "a/b"),
		"github with a credential":        with(settings, "provider", "github", "github_installation", 1, "github_repo", "a/b", "credential_id", 1),
		"github with a status credential": with(settings, "provider", "github", "github_installation", 1, "github_repo", "a/b", "status_credential_id", 1),
		"github with a hook":              with(settings, "provider", "github", "github_installation", 1, "github_repo", "a/b", "hook_public_id", id24),
		"forks on this server":            with(settings, "forks", 1),
		"forks with shared cookies":       with(settings, "forks", 1, "server_name", "web2", "shared_site_ok", 1),
		"a seed on an enrolled server":    with(settings, "server_name", "web2", "seed_json", `["db"]`),
		"a login without a password":      with(settings, "login_user", "u"),
		"a secret without a hook":         with(settings, "hook_secret", []byte{1}),
		"an unknown server":               with(settings, "server_name", "nowhere"),
	} {
		refused("preview_settings", what, r)
	}
	for what, r := range map[string]row{
		"number 0":                     with(preview, "number", 0),
		"a huge number":                with(preview, "number", 1000000000),
		"an unknown state":             with(preview, "state", "open"),
		"a long reason":                with(preview, "reason", strings.Repeat("r", 513)),
		"fork 2":                       with(preview, "fork", 2),
		"a long branch":                with(preview, "head_ref", strings.Repeat("b", 256)),
		"a short commit":               with(preview, "head_sha", "abc"),
		"a short approved commit":      with(preview, "approved_sha", "abc", "approved_at", "x"),
		"an unknown provider":          with(preview, "provider", "bitbucket"),
		"three retries":                with(preview, "retries", 3),
		"closed without a time":        with(preview, "state", "closed"),
		"a time of an open preview":    with(preview, "closed_at", "x"),
		"a fork with an unapproved go": with(preview, "fork", 1, "project_id", 2),
		"an approval without a time":   with(preview, "approved_sha", sha),
		"a time without an approval":   with(preview, "approved_at", "x"),
		"a commit without its file":    with(preview, "read_sha", sha),
		"a file without its commit":    with(preview, "compose_file", []byte{1}),
		"applied without a time":       with(preview, "applied_sha", sha),
		"a time without applied":       with(preview, "applied_at", "x"),
	} {
		refused("previews", what, r)
	}
	refused("image_hooks", "a short public id", with(hook, "public_id", "abc"))
	for what, q := range map[string]string{
		"low_priority 2":          `UPDATE jobs SET low_priority = 2`,
		"an unknown source build": `UPDATE git_sources SET method = 'x'`,
		"a ref outside refs/":     `UPDATE git_sources SET pinned_ref = 'heads/x'`,
		"a long ref":              `UPDATE git_sources SET pinned_ref = 'refs/' || printf('%.296c', 'x')`,
		"an unknown build method": `UPDATE builds SET method = 'x'`,
		"a served panel name":     `UPDATE domains SET served_by_id = 1 WHERE id = 3`,
	} {
		if _, err := s.W.Exec(q); err == nil || !strings.Contains(err.Error(), "constraint") {
			t.Errorf("%s: %v", what, err)
		}
	}

	exec(`UPDATE git_sources SET pinned_ref = 'refs/pull/7/head', method = 'railpack'`)
	for table, r := range map[string]row{"preview_settings": with(settings, "enabled_by", 1), "previews": with(preview, "project_id", 2), "image_hooks": hook} {
		if err := insert(table, r); err != nil {
			t.Fatalf("a good row in %s: %v", table, err)
		}
	}
	refused("previews", "one pull request twice, in another case", with(preview, "id", 2, "base_project", "SHOP"))
	refused("previews", "one project for two pull requests", with(preview, "id", 2, "number", 13, "project_id", 2))
	refused("image_hooks", "a second hook of one service", with(hook, "public_id", strings.Repeat("i", 24)))
	refused("image_hooks", "a public id twice", with(hook, "service_id", 2))

	exec(`UPDATE domains SET served_by_id = 1 WHERE id = 2`)
	exec(`DELETE FROM domains WHERE id = 1`)
	if got := one(`SELECT quote(served_by_id) FROM domains WHERE id = 2`); got != "NULL" {
		t.Errorf("a name of a removed wildcard: %s", got)
	}
	exec(`DELETE FROM services WHERE id IN (1, 2)`)
	exec(`DELETE FROM projects WHERE id IN (1, 2)`)
	if got := one(`SELECT (SELECT count(*) FROM preview_settings) || (SELECT count(*) FROM image_hooks) || '/' ||
		(SELECT quote(project_id) FROM previews) || '/' || (SELECT count(*) FROM pragma_foreign_key_check)`); got != "00/NULL/0" {
		t.Errorf("after the deletes: %s", got)
	}
}
