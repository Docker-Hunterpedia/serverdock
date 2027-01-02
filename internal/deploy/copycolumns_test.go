package deploy

import (
	"fmt"
	"strings"
	"testing"
)

// Plan 0039, "Nothing is forgotten by a copy". projects.clone and environments.create list columns
// and tables by hand. Every column and table of a service is marked here, so a new setting fails
// this test until somebody decides what a copy does with it.
const (
	copied = "copied"
	reset  = "reset" // the new service has its own value, or none
	noted  = "noted" // left out, and the answer says so
)

var copyColumns = map[string]map[string]string{
	"services": {
		"id": reset, "project_id": reset, "name": copied, "image_ref": copied, "container_port": copied, "public_port": noted,
		"health_kind": copied, "health_path": copied, "health_timeout_s": copied, "health_passes": copied, "strategy": copied,
		"drain_s": copied, "stop_grace_s": copied, "replicas": copied, "processes_json": copied, "static_json": copied, "config_file_off": copied,
		"active_deploy_id": reset, "needs_attention": reset, "created_at": reset,
		"updated_at": reset, "last_oom_at": reset, "last_oom_deploy_id": reset, "env_version_id": reset, "env_lost": reset,
		"memory_mb": copied, "cpus_milli": copied, "no_new_privileges": copied, "command_json": copied, "keep_versions": copied,
		"maintenance": reset, "maintenance_message": reset, "before_deploy_json": copied, "after_deploy_json": copied,
		"file_version_id": reset, "files_lost": reset,
		// Plan 0042: the copy has its own, new database, and the check after a switch is about the data that was switched.
		"database_open": reset,
		// Plan 0053: the setting goes along; the revisions are the copy's own.
		"no_internet": copied, "network_rev": reset, "network_applied_rev": reset,
		"run_json": copied,
		// Plan 0046: only a state restore holds an app, and a push refused was refused on the original.
		"restore_hold": reset, "refused_push_stopped": reset,
		// Plan 0074: a copy is not locked.
		"locked_at": reset, "lock_reason": reset, "locked_by": reset, "locked_by_admin": reset, "refused_push_locked": reset,
		// Plan 0052: a copy was never stopped.
		"stopped_at": reset, "stop_job_id": reset, "stopped_by_kind": reset, "stopped_by_id": reset, "stopped_by_admin": reset,
		"refused_push_at": reset, "refused_push_commit": reset, "refused_push_reason": reset,
	},
	"git_sources": {
		"service_id": reset, "kind": copied, "repo_url": copied, "branch": copied, "dockerfile": copied, "context_dir": copied,
		"credential_id": copied, "github_installation": copied, "github_repo": copied, "auto_deploy": noted, "created_at": reset,
		"updated_at": reset, "static_folder": copied, "status_provider": noted, "status_credential_id": noted, "config_path": copied,
		// Plan 0045: pinned_ref is written by ServerDock on a preview's service only.
		"method": copied, "pinned_ref": reset,
		// Plan 0066: learned about this app's source; the copy learns its own.
		"repo_id": reset, "check_at": reset, "check_commit": reset, "check_result": reset, "repo_warning": reset, "repo_warning_at": reset,
		"push_proven_at": reset, "seen_sha": reset,
	},
	"databases": {
		"service_id": reset, "engine": copied, "db_name": copied, "db_user": copied, "schedule_cron": noted, "schedule_tz": reset,
		"keep": copied, "created_at": reset, "restore_test_days": noted,
		// Plan 0042. A copy takes the default target.
		"target_id": reset, "engine_version": copied,
		// Plan 0044: set in every copy, so that its first deploy tries a wrong password.
		"open_unchecked": reset,
		// Plan 0047: an old reader account that stayed is in the original's database; a copy's database is new.
		"reader_kept": reset,
	},
	"cron_jobs": {
		"id": reset, "service_id": reset, "name": copied, "schedule": copied, "timezone": copied, "command_json": copied,
		"timeout_s": copied, "enabled": noted, "next_at": reset, "created_at": reset, "updated_at": reset,
	},
	"path_redirects": {"id": reset, "service_id": reset, "path": copied, "target": copied, "permanent": copied, "created_at": reset},
	"service_volumes": {
		"id": reset, "service_id": reset, "kind": copied, "name": copied, "host_path": noted, "target": copied, "read_only": copied,
		"created_at": reset, "detached_at": reset,
		"part": reset, // plan 0042: a copy starts on new, empty volumes
	},
}

// copyTables is every table that has a service_id column.
var copyTables = map[string]string{
	"git_sources": copied, "databases": copied, "cron_jobs": copied, "path_redirects": copied, "service_volumes": copied,
	"service_env_versions": copied, "service_file_versions": copied, // as a new first version
	"domains": noted, "site_logins": noted, "auto_update_policies": noted,
	"deploys": reset, "builds": reset, "webhooks": reset, "backups": reset, "restores": reset, "restore_tests": reset, "task_runs": reset,
	"alerts": reset, "change_requests": reset, "image_updates": reset, "metrics_10m": reset,
	// Plan 0040: a copy starts unprotected (its note comes with that plan's actions).
	"app_guard": reset, "guard_rules": reset,
	"port_forwards": noted, // plan 0043
	// Plan 0042. The copies, spare volumes and switches belong to the original's data. Still to
	// come in clone.go: the note "backups are off in a copy" for volume_schedules (step 0b).
	// db_poolers is copied by the pooler's clone hook (databases.Pooler.Cloned).
	"dependency_checks": reset, "dependency_findings": reset, // sending names out is decided per app
	"volume_schedules": reset, "volume_backups": reset, "spare_volumes": reset, "volume_switches": reset, "db_poolers": copied,
	// Plan 0044: what builds read, and the records of an adoption, belong to the original.
	"service_config_files": reset, "adoption_containers": reset,
	// Plan 0045: a CI job holds the original's secret. Domains, with served_by_id, are noted above.
	"image_hooks": noted,
	// Plan 0047: a terminal belongs to the containers it ran in, and the copy's new database has no reader account.
	// Plan 0053: own networks are copied by name; shared ones never, and the answer says so.
	"network_members":   copied,
	"terminal_sessions": reset, "database_readers": reset,
	// Plan 0057: a load was of the original's database or volume; nothing of it is the copy's.
	"loads":             reset,
	"service_positions": reset, // plan 0051: the copy's cards are placed afresh
}

func TestEveryColumnAndTableIsDecidedByACopy(t *testing.T) {
	st := openStore(t)
	names := func(q string, args ...any) []string {
		rows, err := st.R.Query(q, args...)
		if err != nil {
			t.Fatal(err)
		}
		defer rows.Close()
		var out []string
		for rows.Next() {
			var s string
			if err := rows.Scan(&s); err != nil {
				t.Fatal(err)
			}
			out = append(out, s)
		}
		return out
	}
	check := func(what string, have []string, marks map[string]string) {
		seen := map[string]bool{}
		for _, n := range have {
			seen[n] = true
			if marks[n] == "" {
				t.Errorf("%s%s is new: decide in clone.go whether a copy takes it, and mark it here", what, n)
			}
		}
		for n := range marks {
			if !seen[n] {
				t.Errorf("%s%s is marked and does not exist", what, n)
			}
		}
	}
	for table, marks := range copyColumns {
		check(table+".", names(`SELECT name FROM pragma_table_info(?)`, table), marks)
	}
	check("table ", names(`SELECT m.name FROM sqlite_schema m JOIN pragma_table_info(m.name) c ON c.name = 'service_id' WHERE m.type = 'table'`), copyTables)
}

// A connected server's agent has no such check, so a copy there would be shown as waiting for one forever.
func TestCopyOnAConnectedServerWaitsForNoCheck(t *testing.T) {
	c := cloneRig(t)
	mustExec(t, c.st, `INSERT INTO servers(name, state, cert_serial, cert_sha256, cert_not_after, enrolled_at, created_at, updated_at) VALUES ('web1', 'enrolled', '01', '01', 'x', 'x', 'x', 'x')`)
	mustExec(t, c.st, `DROP TRIGGER projects_server_fixed`)
	mustExec(t, c.st, `UPDATE projects SET server_name = 'web1' WHERE name = ?`, cloneMe)
	if _, err := c.clone(adminActor(), m{"from": cloneMe, "to": "far", "secrets": "copy"}); err != nil {
		t.Fatal(err)
	}
	var n, unchecked int
	if err := c.st.R.QueryRow(`SELECT count(*), sum(open_unchecked) FROM databases d JOIN services s ON s.id = d.service_id JOIN projects p ON p.id = s.project_id WHERE p.name = 'far'`).Scan(&n, &unchecked); err != nil || n != 1 || unchecked != 0 {
		t.Error(n, unchecked, err)
	}
}

// The marks hold: a column marked copied has the original's value in a copy.
func TestCopiedColumnsKeepTheirValue(t *testing.T) {
	c := cloneRig(t)
	web := c.svc
	mustExec(t, c.st, `INSERT INTO git_credentials(id, name, host, username, token, created_at, updated_at) VALUES (7, 'status', 'example.com', 'u', x'00', 'x', 'x')`)
	mustExec(t, c.st, `UPDATE git_sources SET status_provider = 'gitea', status_credential_id = 7, dockerfile = 'D', context_dir = 'sub', config_path = 'ops/serverdock.toml', method = 'railpack' WHERE service_id = ?`, web)
	mustExec(t, c.st, `UPDATE databases SET restore_test_days = 7`)
	mustExec(t, c.st, `INSERT INTO image_hooks(public_id, service_id, secret, created_at) VALUES ('abcdefghijklmnopqrstuvwx', ?, x'00', 'x')`, web)
	mustExec(t, c.st, `UPDATE services SET health_kind = 'http', health_path = '/up', health_timeout_s = 99, health_passes = 4, drain_s = 11, stop_grace_s = 12,
		cpus_milli = 300, no_new_privileges = 1, keep_versions = 7, config_file_off = 1, run_json = '{"user":"1000"}', before_deploy_json = '{"command":["a"],"timeout_s":5}', after_deploy_json = '{"command":["b"],"timeout_s":5}' WHERE id = ?`, web)
	out, err := c.clone(adminActor(), m{"from": cloneMe, "to": "staging", "secrets": "copy"})
	if err != nil {
		t.Fatal(err)
	}
	var notes []string
	for _, n := range out.Notes {
		notes = append(notes, n.Text)
	}
	for _, part := range []string{"restore test", "commit statuses", "CI deploy hook"} {
		if !strings.Contains(strings.Join(notes, "\n"), part) {
			t.Errorf("no note about the %s: %v", part, notes)
		}
	}
	row := func(table, column, project, service string) (v string) {
		key := "service_id"
		if table == "services" {
			key = "id"
		}
		q := fmt.Sprintf(`SELECT ifnull(group_concat(quote(%s)), '') FROM %s WHERE %s = (SELECT s.id FROM services s JOIN projects p ON p.id = s.project_id WHERE p.name = ? AND s.name = ?)`, column, table, key)
		if table == "service_volumes" {
			q += ` AND kind = 'volume'`
		}
		if err := c.st.R.QueryRow(q, project, service).Scan(&v); err != nil {
			t.Fatalf("%s.%s: %v", table, column, err)
		}
		return v
	}
	if v := row("databases", "open_unchecked", "staging", "db"); v != "1" {
		t.Errorf("the first deploy of a database's copy does not try a wrong password: %s", v)
	}
	if must[ServiceOut](c.svcRig(), "services.get", m{"service": "staging/db"}).DatabaseUnchecked {
		t.Error("a copy that never ran is shown as one whose check got no answer")
	}
	for table, marks := range copyColumns {
		service := "web"
		if table == "databases" {
			service = "db"
		}
		for column, mark := range marks {
			// The original builds from git, so its copy has no image yet.
			if mark != copied || column == "image_ref" {
				continue
			}
			if a, b := row(table, column, "p", service), row(table, column, "staging", service); a != b {
				t.Errorf("%s.%s is marked copied: %s became %s", table, column, a, b)
			}
		}
	}
}
