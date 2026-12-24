package store

import (
	"fmt"
	"strings"
	"testing"
)

// Migration 0027 (plan 0043): replicas and processes, static sites, the release step, the
// containers of a deploy and public ports.

const shapeService = `INSERT INTO services(id, project_id, name, image_ref, health_kind, health_timeout_s, health_passes, strategy, drain_s, stop_grace_s, created_at, updated_at, public_port, container_port)
	VALUES (%d, 1, '%s', 'nginx:1', 'running', 60, 3, 'blue_green', 10, 10, 'x', 'x', %s, %s)`

const shapeDeploy = `INSERT INTO deploys(id, service_id, number, kind, snapshot_json, ip, status, actor_kind, actor_id, created_at)
	VALUES (%d, 4, %d, 'deploy', '{}', %s, '%s', 'user', '1', 'x')`

// shapeSeed is the data that exists at schema n: deploys with and without an address, live and
// ended, and the stages of a command before a deploy.
func shapeSeed(n int) []string {
	var q []string
	if n >= 4 {
		q = append(q, `INSERT INTO projects(id, name, created_at) VALUES (1, 'p', 'x')`,
			fmt.Sprintf(volService, 4, "app", "nginx:1"),
			fmt.Sprintf(shapeDeploy, 1, 1, "'10.250.0.2'", "succeeded"),
			fmt.Sprintf(shapeDeploy, 2, 2, "'10.250.0.2'", "running"),
			fmt.Sprintf(shapeDeploy, 3, 3, "NULL", "queued"),
			fmt.Sprintf(shapeDeploy, 4, 4, "'10.250.0.3'", "failed"),
			`INSERT INTO deploy_stages(deploy_id, stage, state) VALUES (1, 'before_deploy', 'ok'), (2, 'before_deploy', 'running'),
				(3, 'before_deploy', 'pending'), (4, 'before_deploy', 'failed')`)
	}
	return q
}

func TestMigration0027FromEveryOlderSchema(t *testing.T) {
	for n := 1; n < 27; n++ {
		t.Run(fmt.Sprintf("from %d", n), func(t *testing.T) {
			dir := t.TempDir()
			s, err := openWithT(t, dir, Options{Migrations: builtin[:n]})
			if err != nil {
				t.Fatal(err)
			}
			for _, q := range shapeSeed(n) {
				if _, err := s.W.Exec(q); err != nil {
					t.Fatalf("%s: %v", q, err)
				}
			}
			s.Close()
			s, err = openWithT(t, dir, Options{})
			if err != nil {
				t.Fatal(err)
			}
			defer s.Close()
			want := map[string]string{`SELECT count(*) FROM pragma_foreign_key_check`: "0"}
			if n >= 4 {
				want[`SELECT group_concat(deploy_id || '/' || k || '/' || process || '/' || replica || '/' || ip || '/' || live) FROM (SELECT * FROM deploy_instances ORDER BY deploy_id)`] = "1/1//1/10.250.0.2/0,2/1//1/10.250.0.2/1,4/1//1/10.250.0.3/0"
				want[`SELECT group_concat(release_ran) FROM (SELECT release_ran FROM deploys ORDER BY id)`] = "1,1,0,1"
				want[`SELECT replicas || '/' || (processes_json IS NULL AND static_json IS NULL) FROM services WHERE id = 4`] = "1/1"
			}
			for q, w := range want {
				var got string
				if err := s.R.QueryRow(q).Scan(&got); err != nil {
					t.Fatalf("%s: %v", q, err)
				}
				if got != w {
					t.Errorf("%s = %q, want %q", q, got, w)
				}
			}
		})
	}
}

func TestMigration0027Rules(t *testing.T) {
	s, err := openWithT(t, t.TempDir(), Options{})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	ok := func(q string) {
		t.Helper()
		if _, err := s.W.Exec(q); err != nil {
			t.Errorf("refused: %s: %v", q, err)
		}
	}
	no := func(want, q string) {
		t.Helper()
		if _, err := s.W.Exec(q); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("err = %v, want %q: %s", err, want, q)
		}
	}
	ok(`INSERT INTO projects(id, name, created_at) VALUES (1, 'p', 'x')`)
	ok(fmt.Sprintf(shapeService, 4, "app", "NULL", "3000"))
	ok(fmt.Sprintf(shapeService, 5, "db", "NULL", "5432"))
	ok(fmt.Sprintf(shapeService, 6, "pool", "NULL", "6432"))
	ok(fmt.Sprintf(shapeService, 7, "web", "8080", "80"))
	ok(`INSERT INTO databases(service_id, engine, db_name, db_user, schedule_cron, schedule_tz, keep, created_at) VALUES (5, 'postgres', 'app', 'app', '', 'UTC', 5, 'x'),
		(6, 'postgres', 'x', 'x', '', 'UTC', 5, 'x')`)
	ok(`INSERT INTO db_poolers(service_id, database_id, mode, max_clients, pool_size, created_at) VALUES (6, 5, 'session', 100, 5, 'x')`)

	// The columns of a service.
	ok(`UPDATE services SET replicas = 10, processes_json = '[]', static_json = '{}' WHERE id = 4`)
	no(checkFailed, `UPDATE services SET replicas = 0 WHERE id = 4`)
	no(checkFailed, `UPDATE services SET replicas = 11 WHERE id = 4`)
	no(checkFailed, `UPDATE services SET processes_json = 'x' WHERE id = 4`)
	no(checkFailed, `UPDATE services SET processes_json = '"' || hex(zeroblob(16385)) || '"' WHERE id = 4`)
	no(checkFailed, `UPDATE services SET static_json = '"' || hex(zeroblob(600)) || '"' WHERE id = 4`)
	ok(`UPDATE services SET replicas = 1, processes_json = NULL, static_json = NULL WHERE id = 4`)

	// Addresses: held while the deploy is queued or running, one owner per server.
	ok(fmt.Sprintf(shapeDeploy, 1, 1, "NULL", "running"))
	ok(fmt.Sprintf(shapeDeploy, 2, 2, "NULL", "queued"))
	inst := func(vals string) string {
		return `INSERT INTO deploy_instances(deploy_id, k, process, replica, server_name, ip) VALUES (` + vals + `)`
	}
	ok(inst(`1, 1, '', 1, NULL, '10.250.0.9'`))
	ok(inst(`1, 2, 'worker', 1, NULL, '10.250.0.10'`))
	no(uniqueFailed, inst(`1, 3, 'worker', 1, NULL, '10.250.0.11'`))
	no(uniqueFailed, inst(`2, 1, '', 1, NULL, '10.250.0.9'`))
	ok(inst(`2, 1, '', 1, 'web1', '10.250.0.9'`))
	no(uniqueFailed, inst(`2, 2, 'worker', 1, 'WEB1', '10.250.0.9'`))
	no(checkFailed, inst(`2, 21, 'w', 1, NULL, '10.250.0.12'`))
	no(checkFailed, inst(`2, 3, 'w', 11, NULL, '10.250.0.12'`))
	ok(`UPDATE deploys SET status = 'failed' WHERE id = 1`)
	ok(inst(`2, 2, 'worker', 1, NULL, '10.250.0.9'`))
	no(checkFailed, `UPDATE deploys SET release_ran = 2 WHERE id = 1`)

	// Public ports.
	fwd := func(service int, proto string, port, container int, mode, allow string, public int) string {
		return fmt.Sprintf(`INSERT INTO port_forwards(service_id, proto, public_port, container_port, mode, allow_json, public, created_at, updated_at)
			VALUES (%d, '%s', %d, %d, '%s', '%s', %d, 1, 1)`, service, proto, port, container, mode, allow, public)
	}
	one := `["192.0.2.0/24"]`
	ok(fwd(4, "tcp", 5000, 4000, "plain", `[]`, 1))
	ok(fwd(4, "udp", 5000, 3000, "plain", one, 0))
	ok(fwd(5, "tcp", 5001, 5432, "postgres", one, 0))
	no(uniqueFailed, fwd(4, "tcp", 5000, 1, "plain", one, 0))
	no(checkFailed, fwd(4, "tcp", 1023, 1, "plain", one, 0))
	no(checkFailed, fwd(5, "udp", 5002, 5432, "postgres", one, 0)) // a database over UDP
	no(checkFailed, fwd(5, "tcp", 5002, 5432, "postgres", `[]`, 1))
	no(checkFailed, fwd(4, "tcp", 5002, 1, "plain", `[]`, 0))
	no(checkFailed, fwd(4, "tcp", 5002, 1, "plain", one, 1))
	no("the public port of a service", fwd(4, "tcp", 8080, 4000, "plain", one, 0))
	ok(fwd(4, "udp", 8080, 4000, "plain", one, 0))
	no("needs database access", fwd(5, "tcp", 5002, 5432, "plain", one, 0))
	no("needs database access", fwd(4, "tcp", 5002, 5432, "postgres", one, 0))
	no("pooler cannot be opened", fwd(6, "tcp", 5002, 6432, "postgres", one, 0))
	no("the web port of the service", fwd(7, "tcp", 5002, 80, "plain", one, 0))
	no("the web port of the service", `UPDATE port_forwards SET service_id = 7, container_port = 80 WHERE public_port = 5000 AND proto = 'tcp'`)
	no("the public port of a service", `UPDATE port_forwards SET public_port = 8080 WHERE public_port = 5000 AND proto = 'tcp'`)
	ok(`UPDATE port_forwards SET held = 1 WHERE public_port = 5001`)

	// The other side: a service, a domain and a database against a forward.
	no("used by a port forward", fmt.Sprintf(shapeService, 8, "x", "5000", "80"))
	no("used by a port forward", `UPDATE services SET public_port = 5000 WHERE id = 7`)
	ok(`UPDATE services SET public_port = 5000 + 100 WHERE id = 7`)
	// Service 4 has no web entry yet, so its own port 4000 is forwarded; a public port or a
	// domain that would make it the web port is refused.
	ok(`UPDATE services SET container_port = 4000 WHERE id = 4`)
	no("has a port forward", `UPDATE services SET public_port = 6000 WHERE id = 4`)
	domain := `INSERT INTO domains(name, kind, service_id, created_at) VALUES ('%s', 'app', %d, 'x')`
	no("has a port forward", fmt.Sprintf(domain, "a.example.com", 4))
	ok(fmt.Sprintf(domain, "b.example.com", 7))
	no("has a port forward", `UPDATE domains SET service_id = 4 WHERE name = 'b.example.com'`)
	ok(`UPDATE services SET container_port = 3000 WHERE id = 4`)
	ok(fmt.Sprintf(domain, "c.example.com", 4))
	no("has a port forward", `UPDATE services SET container_port = 4000 WHERE id = 4`)
	no("close the public ports", `INSERT INTO databases(service_id, engine, db_name, db_user, schedule_cron, schedule_tz, keep, created_at) VALUES (4, 'redis', '', '', '', 'UTC', 5, 'x')`)

	// A pooler and a database are never reached by a forward that was already there, neither
	// by a new row nor by moving one.
	ok(fmt.Sprintf(shapeService, 9, "other", "NULL", "9000"))
	ok(fwd(9, "tcp", 5009, 1234, "plain", one, 0))
	pooler := `INSERT INTO db_poolers(service_id, database_id, mode, max_clients, pool_size, created_at) VALUES (%d, 6, 'session', 100, 5, 'x')`
	no("close the public ports", fmt.Sprintf(pooler, 9))
	no("close the public ports", `UPDATE db_poolers SET service_id = 9 WHERE service_id = 6`)
	no("close the public ports", `UPDATE databases SET service_id = 9 WHERE service_id = 6`)
}
