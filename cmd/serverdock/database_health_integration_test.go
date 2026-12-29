//go:build integration

package main

// Plan 0064 A6 on the real server: slow queries are turned on by deploying a real PostgreSQL
// again with the library appended, and a database that does not start with it comes back.

import (
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/testbin"
)

func TestIntegrationDatabaseSlowQueries(t *testing.T) {
	base := testbin.ShortDir(t)
	r := &dbRig{t: t, data: filepath.Join(base, "data")}
	if err := os.MkdirAll(r.data, 0o700); err != nil {
		t.Fatal(err)
	}
	addr, release := testbin.ReserveAddrs(t, 2)
	_, port, _ := net.SplitHostPort(addr[1])
	args := []string{"server", "--data", r.data, "--control-socket", filepath.Join(base, "cp.sock"), "--listen", addr[0], "--https-listen", addr[1],
		"--docker-socket", "/var/run/docker.sock", "--app-subnet", "10.231.214.0/24", "--project-pool", "10.232.214.0/24"}
	release()
	var instance string
	r.proc = testbin.Start(t, testbin.Options{Args: args})
	t.Cleanup(func() {
		if t.Failed() {
			t.Logf("server log:\n%s", r.proc.Logs())
		}
		if instance == "" {
			return
		}
		label := "label=serverdock.instance=" + instance
		for _, k := range [][2][]string{{{"ps", "-aq"}, {"rm", "-f", "-v"}}, {{"volume", "ls", "-q"}, {"volume", "rm"}}, {{"network", "ls", "-q"}, {"network", "rm"}}} {
			out, _ := exec.Command("docker", append(k[0], "--filter", label)...).Output()
			for _, id := range strings.Fields(string(out)) {
				_ = exec.Command("docker", append(k[1], id)...).Run()
			}
		}
	})
	if err := r.proc.WaitLog("control plane listening", time.Minute); err != nil {
		t.Fatal(err)
	}
	r.scan(`SELECT value FROM meta WHERE key = 'install_id'`, &instance)
	r.admin, r.authed = newAdminSession(t, "127.0.0.1:"+port, r.data), time.Now()
	r.admin.hc.Timeout = 5 * time.Minute // turning on answers when the database runs again
	const ref = "sd-dbhealth/pg"
	r.must("databases.create", "", map[string]any{"project": "sd-dbhealth", "name": "pg", "engine": "postgres", "deploy": true})
	r.settled()

	container := func() string {
		var id int64
		r.scan(`SELECT s.id FROM services s JOIN projects p ON p.id = s.project_id WHERE p.name = 'sd-dbhealth' AND s.name = 'pg'`, &id)
		out := strings.Fields(dockerIn(t, "", "ps", "-q", "--filter", "label=serverdock.instance="+instance, "--filter", "label=serverdock.service="+strconv.FormatInt(id, 10)))
		if len(out) != 1 {
			t.Fatalf("%d containers", len(out))
		}
		return out[0]
	}
	sql := func(script string) string {
		return strings.TrimSpace(dockerIn(t, script, "exec", "-i", container(), "sh", "-c", `psql -XAtq -v ON_ERROR_STOP=1 -U "$POSTGRES_USER" -d "$POSTGRES_DB"`))
	}
	sql(`CREATE TABLE items(i int); INSERT INTO items VALUES (1);`)
	slow := func() (state string, out map[string]any) {
		out = r.must("databases.health", "", map[string]any{"service": ref})
		return out["slow"].(map[string]any)["state"].(string), out
	}
	// What the live version was started with: nothing else holds the setting.
	stored := func() string {
		var snap string
		r.scan(`SELECT d.snapshot_json FROM services s JOIN databases x ON x.service_id = s.id JOIN deploys d ON d.id = s.active_deploy_id`, &snap)
		_, list, _ := strings.Cut(snap, "shared_preload_libraries=")
		list, _, _ = strings.Cut(list, `"`)
		return list
	}
	if state, out := slow(); state != "off" || len(out["findings"].([]any)) != 0 {
		t.Fatalf("a new database: %v", out)
	}

	// Saved changes that are not deployed would go with the redeploy: refused, nothing stored.
	got := r.must("services.env_get", "", map[string]any{"service": ref})
	vars := []map[string]any{{"name": "PGAPPNAME", "value": "x", "secret": false}}
	for _, v := range got["vars"].([]any) {
		if m := v.(map[string]any); m["secret"] == true {
			vars = append(vars, map[string]any{"name": m["name"], "secret": true, "keep": true})
		} else {
			vars = append(vars, map[string]any{"name": m["name"], "value": m["value"], "secret": false})
		}
	}
	r.must("services.env_set", "", map[string]any{"service": ref, "base_version": got["version"], "vars": vars})
	code, refused := r.call("databases.slow_queries_set", "", map[string]any{"service": ref, "on": true})
	if code != 409 || !strings.Contains(refused["error_message"].(string), "not deployed") || stored() != "" {
		t.Fatalf("saved changes: HTTP %d %v, stored %q", code, refused["error_message"], stored())
	}
	redeploy := func() {
		t.Helper()
		live := r.must("services.get", "", map[string]any{"service": ref})["active_deploy"]
		r.must("services.redeploy", "", map[string]any{"service": ref, "deploy": live})
		r.settled()
	}
	// The database loads a library of its own, which must stay.
	sql(`ALTER SYSTEM SET shared_preload_libraries = 'auto_explain'`)
	redeploy()

	// A database that does not start with the module: this setting is read only when it is
	// loaded, and asks for more shared memory than there is.
	sql(`ALTER SYSTEM SET pg_stat_statements.max = 1000000000`)
	code, failed := r.call("databases.slow_queries_set", "", map[string]any{"service": ref, "on": true})
	if code != 409 || !strings.Contains(failed["error_message"].(string), "started as before") || stored() != "" {
		t.Fatalf("a failed start: HTTP %d %v, stored %q", code, failed["error_message"], stored())
	}
	if got := sql(`SELECT i FROM items; SHOW shared_preload_libraries;`); got != "1\nauto_explain" {
		t.Fatalf("the database did not come back as before: %q", got)
	}
	sql(`ALTER SYSTEM RESET pg_stat_statements.max`)

	out := r.must("databases.slow_queries_set", "", map[string]any{"service": ref, "on": true})
	t.Log(out["note"])
	if got := sql(`SHOW shared_preload_libraries; SHOW pg_stat_statements.track_utility; SELECT i FROM items;`); got != "auto_explain,pg_stat_statements\noff\n1" {
		t.Fatalf("after turning on: %q", got)
	}
	sql(`SELECT count(*) FROM items;`)
	texts := r.must("databases.health_texts", "", map[string]any{"service": ref})
	if state := texts["slow"].(map[string]any)["state"]; state != "on" || len(texts["reading"].(map[string]any)["slow"].([]any)) == 0 {
		t.Fatalf("no slow queries: %v", texts)
	}
	r.must("databases.health_reset", "", map[string]any{"service": ref})
	// A later deploy keeps the list.
	redeploy()
	if got := sql(`SHOW shared_preload_libraries`); got != "auto_explain,pg_stat_statements" {
		t.Fatalf("after another deploy: %q", got)
	}

	r.must("databases.slow_queries_set", "", map[string]any{"service": ref, "on": false})
	if got := sql(`SHOW shared_preload_libraries; SELECT i FROM items;`); got != "auto_explain\n1" || stored() != "" {
		t.Fatalf("after turning off: %q, stored %q", got, stored())
	}
	if state, _ := slow(); state != "off" {
		t.Error("state", state)
	}
}
