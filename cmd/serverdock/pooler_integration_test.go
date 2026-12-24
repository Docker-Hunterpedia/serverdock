//go:build integration

package main

import (
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/store"
	"github.com/Docker-Hunterpedia/serverdock/internal/testbin"
)

// Plan 0042 E end to end: a real server, a real Postgres, a real PgBouncer, and clients on
// the project's network.

const pgClientImage = "postgres:17.6-alpine"

type poolerRig struct {
	t        *testing.T
	data     string
	args     []string
	https    string
	instance string
	proc     *testbin.Proc
	admin    *adminSession
	authed   time.Time
}

func (r *poolerRig) docker(args ...string) string {
	r.t.Helper()
	out, err := exec.Command("docker", args...).CombinedOutput()
	if err != nil {
		r.t.Fatalf("docker %s: %v: %s", strings.Join(args[:min(len(args), 2)], " "), err, out)
	}
	return strings.TrimSpace(string(out))
}

func (r *poolerRig) scan(q string, dst any, args ...any) {
	r.t.Helper()
	ro, err := store.OpenReadOnly(r.data, store.ReadOnlyOptions{})
	if err != nil {
		r.t.Fatal(err)
	}
	defer ro.Close()
	if err := ro.DB.QueryRow(q, args...).Scan(dst); err != nil {
		r.t.Fatalf("%s: %v", q, err)
	}
}

func (r *poolerRig) start() {
	r.t.Helper()
	r.proc = testbin.Start(r.t, testbin.Options{Args: r.args})
}

// fresh keeps the session's two-factor confirmation (good for 5 minutes) young enough for a
// sensitive call: a step up waits for a new code, so not on every call.
func (r *poolerRig) fresh() {
	r.t.Helper()
	if time.Since(r.authed) > 3*time.Minute {
		r.admin.reauth()
		r.authed = time.Now()
	}
}

func (r *poolerRig) must(name string, in any) map[string]any {
	r.t.Helper()
	r.fresh()
	code, out := r.admin.action(name, in)
	if code != 200 {
		r.t.Fatalf("%s: HTTP %d: %v", name, code, out["error_message"])
	}
	return out
}

// poolerSet is "Update pooler" on a database that may still be starting.
func (r *poolerRig) poolerSet(in map[string]any) {
	r.t.Helper()
	var message any
	r.wait("the database to answer", 2*time.Minute, func() bool {
		r.fresh()
		code, out := r.admin.action("databases.pooler_set", in)
		message = out["error_message"]
		if code != 200 && !strings.Contains(fmt.Sprint(message), "did not answer") {
			r.t.Fatalf("databases.pooler_set: HTTP %d: %v", code, message)
		}
		return code == 200
	})
}

func (r *poolerRig) wait(what string, d time.Duration, ok func() bool) {
	r.t.Helper()
	for deadline := time.Now().Add(d); !ok(); time.Sleep(500 * time.Millisecond) {
		if time.Now().After(deadline) {
			r.t.Fatalf("waiting for %s\n%s", what, r.proc.Logs())
		}
	}
}

const serviceID = `(SELECT s.id FROM services s JOIN projects p ON p.id = s.project_id WHERE p.name = ? AND s.name = ?)`

// settled waits until no job is queued or running.
func (r *poolerRig) settled() {
	r.t.Helper()
	r.wait("the jobs to end", 4*time.Minute, func() bool {
		var n int
		r.scan(`SELECT COUNT(*) FROM jobs WHERE state IN ('queued', 'running') AND kind IN ('deploy', 'service_delete', 'restart')`, &n)
		return n == 0
	})
}

func (r *poolerRig) deployed(project, name string) {
	r.t.Helper()
	r.settled()
	var status string
	r.scan(`SELECT status || ' ' || ifnull(reason_code, '') FROM deploys WHERE service_id = `+serviceID+` ORDER BY number DESC LIMIT 1`, &status, project, name)
	if !strings.HasPrefix(status, "succeeded") {
		r.t.Fatalf("the deploy of %s/%s: %s\n%s", project, name, status, r.proc.Logs())
	}
}

func (r *poolerRig) network(project string) string {
	r.t.Helper()
	var id int64
	r.scan(`SELECT id FROM projects WHERE name = ?`, &id, project)
	return fmt.Sprintf("serverdock-%s-p%d", r.instance[:8], id)
}

func (r *poolerRig) containers(project, name string) []string {
	r.t.Helper()
	var id int64
	r.scan(`SELECT ifnull(`+serviceID+`, 0)`, &id, project, name)
	return strings.Fields(r.docker("ps", "-q", "--filter", "label=serverdock.instance="+r.instance, "--filter", "label=serverdock.service="+strconv.FormatInt(id, 10)))
}

// client runs a client program as an app of the project would, with the password in its
// environment.
func (r *poolerRig) client(project, password string, argv ...string) (string, error) {
	cmd := exec.Command("docker", append([]string{"run", "--rm", "--name", "sd-te-client-" + strconv.FormatInt(time.Now().UnixNano(), 36),
		"--network", r.network(project), "-e", "PGPASSWORD", "-e", "PGCONNECT_TIMEOUT=10", pgClientImage}, argv...)...)
	cmd.Env = append(os.Environ(), "PGPASSWORD="+password)
	out, err := cmd.CombinedOutput()
	return strings.TrimSpace(string(out)), err
}

func (r *poolerRig) psql(project, host, password, sql string) (string, error) {
	return r.client(project, password, "psql", "-XqtA", "-v", "ON_ERROR_STOP=1", "-h", host, "-U", "app", "-d", "app", "-c", sql)
}

func (r *poolerRig) mustQuery(project, password string) {
	r.t.Helper()
	var out string
	var err error
	for i := 0; i < 20; i++ {
		if out, err = r.psql(project, "db-pool", password, "SELECT 40+2"); err == nil && out == "42" {
			return
		}
		time.Sleep(time.Second)
	}
	r.t.Fatalf("through the pooler: %v: %s\n%s", err, out, r.docker("logs", "--tail", "20", r.containers(project, "db-pool")[0]))
}

func (r *poolerRig) password(project string) string {
	r.t.Helper()
	return r.must("services.env_reveal", map[string]any{"service": project + "/db", "name": "POSTGRES_PASSWORD"})["value"].(string)
}

func (r *poolerRig) state(project string) map[string]any {
	r.t.Helper()
	return r.must("databases.pooler_get", map[string]any{"service": project + "/db"})
}

func TestIntegrationPooler(t *testing.T) {
	if os.Getenv("SD_TEST_APP_IMAGE") == "" {
		t.Skip("SD_TEST_APP_IMAGE is not set")
	}
	base := testbin.ShortDir(t)
	r := &poolerRig{t: t, data: filepath.Join(base, "data")}
	if err := os.MkdirAll(r.data, 0o700); err != nil {
		t.Fatal(err)
	}
	srv, release := testbin.ReserveAddrs(t, 2)
	_, port, _ := net.SplitHostPort(srv[1])
	r.https = "127.0.0.1:" + port
	r.args = []string{"server", "--data", r.data, "--control-socket", filepath.Join(base, "cp.sock"), "--listen", srv[0], "--https-listen", srv[1],
		"--docker-socket", "/var/run/docker.sock", "--allow-loopback-registry", "--app-subnet", "10.231.201.0/24", "--project-pool", "10.232.201.0/24"}
	release()
	r.start()
	t.Cleanup(func() {
		if t.Failed() {
			t.Logf("server log:\n%s", r.proc.Logs())
		}
		if r.instance == "" {
			return
		}
		label := "label=serverdock.instance=" + r.instance
		for _, kind := range [][]string{{"ps", "-aq"}, {"volume", "ls", "-q"}, {"network", "ls", "-q"}} {
			out, _ := exec.Command("docker", append(kind, "--filter", label)...).Output()
			for _, id := range strings.Fields(string(out)) {
				rm := map[string][]string{"ps": {"rm", "-f", "-v"}, "volume": {"volume", "rm"}, "network": {"network", "rm"}}[kind[0]]
				_ = exec.Command("docker", append(rm, id)...).Run()
			}
		}
	})
	if err := r.proc.WaitLog("control plane listening", 30*time.Second); err != nil {
		t.Fatal(err)
	}
	r.scan(`SELECT value FROM meta WHERE key = 'install_id'`, &r.instance)
	r.admin, r.authed = newAdminSession(t, r.https, r.data), time.Now()

	r.must("databases.create", map[string]any{"project": "te", "name": "db", "engine": "postgres", "deploy": true})
	r.deployed("te", "db")
	pw := r.password("te")
	secrets := []string{pw}

	// An app that holds the direct address is named.
	r.must("services.create", map[string]any{"project": "te", "name": "web", "image_ref": os.Getenv("SD_TEST_APP_IMAGE"),
		"env": []any{map[string]any{"name": "DATABASE_URL", "value": "postgres://app:x@db:5432/app", "secret": true}}})
	if s := r.state("te"); s["present"] != false {
		t.Fatalf("%v", s)
	}

	r.poolerSet(map[string]any{"service": "te/db", "pool_size": 3})
	r.deployed("te", "db-pool")
	r.mustQuery("te", pw)
	s := r.state("te")
	if s["password_state"] != "current" || s["update_available"] != false || s["applied"] != true ||
		s["pooled_url"] != "postgres://app:<password>@db-pool:5432/app" || s["direct_url"] != "postgres://app:<password>@db:5432/app" ||
		fmt.Sprint(s["direct_holders"]) != "[te/web]" {
		t.Errorf("state: %v", s)
	}
	if out, err := r.psql("te", "db-pool", "wrong-password", "SELECT 1"); err == nil || !strings.Contains(out, "authentication failed") {
		t.Errorf("a wrong password at the pooler: %v: %s", err, out)
	}

	// More clients than connections, with prepared statements, in transaction mode.
	if out, err := r.client("te", pw, "pgbench", "-h", "db-pool", "-U", "app", "-i", "-q", "app"); err != nil {
		t.Fatalf("pgbench -i: %v: %s", err, out)
	}
	done := make(chan string, 1)
	go func() {
		out, err := r.client("te", pw, "pgbench", "-h", "db-pool", "-U", "app", "-n", "-S", "-M", "prepared", "-c", "40", "-j", "2", "-T", "8", "app")
		if err != nil {
			out = "FAILED " + out
		}
		done <- out
	}()
	most := 0
	dbC := r.containers("te", "db")[0]
	var bench string
	for bench == "" {
		select {
		case bench = <-done:
		case <-time.After(500 * time.Millisecond):
			n, _ := strconv.Atoi(r.docker("exec", dbC, "psql", "-U", "app", "-d", "app", "-tAc",
				"SELECT count(*) FROM pg_stat_activity WHERE datname = 'app' AND pid <> pg_backend_pid() AND backend_type = 'client backend'"))
			most = max(most, n)
		}
	}
	if strings.HasPrefix(bench, "FAILED") || !strings.Contains(bench, "number of failed transactions: 0 ") || most == 0 || most > 3 {
		t.Errorf("40 clients on 3 connections (at most %d seen): %s", most, bench)
	}

	poolC := r.containers("te", "db-pool")[0]
	// Measured, for the plan: the cgroup of the pooler (version 2, or 1), idle after the load.
	measure := func() string {
		return r.docker("exec", poolC, "sh", "-c", `cd /sys/fs/cgroup; if [ -f memory.current ]; then
			echo max=$(cat memory.max) current=$(cat memory.current) peak=$(cat memory.peak) $(grep '^anon ' memory.stat) $(grep usage_usec cpu.stat); else
			echo max=$(cat memory/memory.limit_in_bytes) current=$(cat memory/memory.usage_in_bytes) peak=$(cat memory/memory.max_usage_in_bytes) $(grep '^total_rss ' memory/memory.stat) cpu_ns=$(cat cpuacct/cpuacct.usage); fi`)
	}
	before := measure()
	time.Sleep(60 * time.Second)
	t.Logf("MEASURE before: %s\nMEASURE after 60s idle: %s", before, measure())

	// The database is restarted, then stopped and started: the pooler follows by itself.
	r.must("services.restart", map[string]any{"service": "te/db"})
	r.settled()
	r.mustQuery("te", pw)
	dbC = r.containers("te", "db")[0]
	r.docker("stop", dbC)
	r.docker("start", dbC)
	r.mustQuery("te", pw)

	// The variable changes first; the database does not take it from that.
	const newPW = "a-new-password-for-the-database"
	secrets = append(secrets, newPW)
	env := r.must("services.env_get", map[string]any{"service": "te/db"})
	var vars []any
	for _, v := range env["vars"].([]any) {
		m := v.(map[string]any)
		switch {
		case m["name"] == "POSTGRES_PASSWORD":
			vars = append(vars, map[string]any{"name": m["name"], "value": newPW, "secret": true})
		case m["secret"] == true:
			vars = append(vars, map[string]any{"name": m["name"], "keep": true, "secret": true})
		default:
			vars = append(vars, map[string]any{"name": m["name"], "value": m["value"], "secret": false})
		}
	}
	r.must("services.env_set", map[string]any{"service": "te/db", "base_version": env["version"], "vars": vars})
	if s := r.state("te"); s["password_state"] != "old" {
		t.Errorf("after the variable changed: %v", s)
	}
	r.fresh()
	code, out := r.admin.action("databases.pooler_set", map[string]any{"service": "te/db"})
	if code != 409 || !strings.Contains(fmt.Sprint(out["error_message"]), "does not accept this password yet") {
		t.Errorf("update before ALTER ROLE: %d %v", code, out["error_message"])
	}
	r.mustQuery("te", pw)
	r.docker("exec", dbC, "psql", "-U", "app", "-d", "app", "-c", "ALTER ROLE app PASSWORD '"+newPW+"'")
	r.poolerSet(map[string]any{"service": "te/db"})
	r.deployed("te", "db-pool")
	r.mustQuery("te", newPW)
	if _, err := r.psql("te", "db-pool", pw, "SELECT 1"); err == nil {
		t.Error("the old password still works through the pooler")
	}
	if s := r.state("te"); s["password_state"] != "current" || s["pool_size"] != float64(3) {
		t.Errorf("after the update: %v", s)
	}

	// ServerDock is killed right after the pooler's deploy is queued: it is finished, or
	// Update pooler finishes it.
	r.poolerSet(map[string]any{"service": "te/db", "mode": "session"})
	_ = r.proc.Cmd.Process.Kill()
	_, _ = r.proc.Wait(10 * time.Second)
	r.start()
	if err := r.proc.WaitLog("control plane listening", 30*time.Second); err != nil {
		t.Fatal(err)
	}
	time.Sleep(3 * time.Second)
	r.poolerSet(map[string]any{"service": "te/db"})
	r.deployed("te", "db-pool")
	r.mustQuery("te", newPW)
	if s := r.state("te"); s["mode"] != "session" || s["applied"] != true || len(r.containers("te", "db-pool")) != 1 {
		t.Errorf("after the kill: %v", s)
	}

	// A copy of the project: the pooler comes with it, without the secret.
	r.must("projects.clone", map[string]any{"from": "te", "to": "te2", "secrets": "copy"})
	if s := r.must("databases.pooler_get", map[string]any{"service": "te2/db"}); s["present"] != true || s["password_state"] != "missing" || s["mode"] != "session" {
		t.Errorf("the copy: %v", s)
	}
	r.must("services.deploy", map[string]any{"service": "te2/db"})
	r.deployed("te2", "db")
	clonePW := r.password("te2")
	secrets = append(secrets, clonePW)
	if clonePW == newPW {
		t.Fatal("the copy kept the password")
	}
	r.poolerSet(map[string]any{"service": "te2/db"})
	r.deployed("te2", "db-pool")
	r.mustQuery("te2", clonePW)
	if _, err := r.psql("te2", "db-pool", newPW, "SELECT 1"); err == nil {
		t.Error("the original's password works through the copy's pooler")
	}

	// The pooler's process has no capability and can gain none; only the card changes it.
	poolC = r.containers("te", "db-pool")[0]
	status := r.docker("exec", poolC, "cat", "/proc/1/status")
	for _, want := range []string{"CapEff:\t0000000000000000", "NoNewPrivs:\t1"} {
		if !strings.Contains(status, want) {
			t.Errorf("the pooler's process lacks %q", want)
		}
	}
	r.fresh()
	if code, out := r.admin.action("services.set_command", map[string]any{"service": "te/db-pool", "command": []string{"sleep", "1"}}); code != 409 ||
		!strings.Contains(fmt.Sprint(out["error_message"]), "Connection pooler card") {
		t.Errorf("set_command on the pooler: %d %v", code, out["error_message"])
	}

	// No password in the pooler's inspect output, its logs or the server's log.
	poolC = r.containers("te", "db-pool")[0]
	for what, text := range map[string]string{"inspect": r.docker("inspect", poolC), "pooler log": r.docker("logs", poolC), "server log": r.proc.Logs()} {
		for _, secret := range secrets {
			if strings.Contains(text, secret) {
				t.Errorf("a password is in the %s", what)
			}
		}
		if strings.Contains(text, "SCRAM-SHA-256$") {
			t.Errorf("a SCRAM secret is in the %s", what)
		}
	}

	// Removing the pooler leaves the database.
	r.fresh()
	r.admin.mustConfirm("databases.pooler_remove", "te2/db", map[string]any{"service": "te2/db"})
	r.settled()
	if s := r.must("databases.pooler_get", map[string]any{"service": "te2/db"}); s["present"] != false || len(r.containers("te2", "db")) != 1 {
		t.Errorf("after the removal: %v", s)
	}

	// Deleting a database deletes its pooler first.
	r.poolerSet(map[string]any{"service": "te2/db"})
	r.deployed("te2", "db-pool")
	var two, twoPool int64
	r.scan(`SELECT `+serviceID, &two, "te2", "db")
	r.scan(`SELECT `+serviceID, &twoPool, "te2", "db-pool")
	r.fresh()
	r.admin.mustConfirm("services.delete", "te2/db", map[string]any{"service": "te2/db", "delete_volumes": true})
	r.settled()
	gone := func(id int64) bool {
		var n int
		r.scan(`SELECT COUNT(*) FROM services WHERE id = ?`, &n, id)
		return n == 0 && r.docker("ps", "-aq", "--filter", "label=serverdock.instance="+r.instance, "--filter", "label=serverdock.service="+strconv.FormatInt(id, 10)) == ""
	}
	if !gone(two) || !gone(twoPool) {
		t.Fatalf("after the delete: database gone=%v pooler gone=%v", gone(two), gone(twoPool))
	}
	var own int
	r.scan(`SELECT COUNT(*) FROM jobs WHERE kind = 'service_delete' AND lock_key = ?`, &own, "service:"+strconv.FormatInt(twoPool, 10))
	if own != 0 {
		t.Error("the pooler was deleted by a job of its own")
	}

	// The same when ServerDock is killed right after it was asked.
	var dbID, poolID int64
	r.scan(`SELECT `+serviceID, &dbID, "te", "db")
	r.scan(`SELECT `+serviceID, &poolID, "te", "db-pool")
	r.fresh()
	r.admin.mustConfirm("services.delete", "te/db", map[string]any{"service": "te/db", "delete_volumes": true})
	_ = r.proc.Cmd.Process.Kill()
	_, _ = r.proc.Wait(10 * time.Second)
	r.start()
	if err := r.proc.WaitLog("control plane listening", 30*time.Second); err != nil {
		t.Fatal(err)
	}
	time.Sleep(3 * time.Second)
	r.settled()
	if !gone(dbID) {
		// The killed delete is flagged; asking again finishes it.
		r.fresh()
		r.admin.mustConfirm("services.delete", "te/db", map[string]any{"service": "te/db", "delete_volumes": true})
		r.settled()
	}
	if !gone(dbID) || !gone(poolID) {
		t.Errorf("after the delete: database gone=%v pooler gone=%v", gone(dbID), gone(poolID))
	}
}
