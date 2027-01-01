//go:build integration

package main

import (
	"net"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/backup/stream/s3test"
	"github.com/Docker-Hunterpedia/serverdock/internal/store"
	"github.com/Docker-Hunterpedia/serverdock/internal/testbin"
)

// Plan 0042 C end to end: a real server, the real MongoDB and ClickHouse images, and an S3 in
// memory on the Docker bridge (a backup target may not be loopback).

type dbRig struct {
	t      *testing.T
	data   string
	proc   *testbin.Proc
	admin  *adminSession
	authed time.Time
}

func (r *dbRig) scan(q string, dst any, args ...any) {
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

// call runs an action with a recent two-factor confirmation; confirm is what a destructive
// action asks to be typed. A long test can outlive the confirmation however young it thinks it
// is (the server judges by the wall clock), so an answer that asks for it steps up once more.
func (r *dbRig) call(name, confirm string, in any) (int, map[string]any) {
	r.t.Helper()
	if time.Since(r.authed.Round(0)) > 3*time.Minute {
		r.stepUp()
	}
	act := func() (int, map[string]any) {
		r.admin.confirm = confirm
		defer func() { r.admin.confirm = "" }()
		return r.admin.action(name, in)
	}
	code, out := act()
	if code == 403 && out["error_code"] == "mfa_required" {
		r.t.Logf("%s: confirming the second factor again (%s after the last time)", name, time.Since(r.authed.Round(0)).Round(time.Second))
		r.stepUp()
		code, out = act()
	}
	return code, out
}

// deleteWithData is what a person's delete of ref and its data sends: the volumes services.get
// names, the detached ones too.
func (a *adminSession) deleteWithData(ref string) map[string]any {
	a.t.Helper()
	s := a.must("services.get", map[string]any{"service": ref})
	names := []string{}
	for _, list := range []string{"volumes", "detached_volumes"} {
		volumes, _ := s[list].([]any)
		for _, v := range volumes {
			m := v.(map[string]any)
			if kind, _ := m["kind"].(string); list == "detached_volumes" || kind == "volume" {
				names = append(names, m["name"].(string))
			}
		}
	}
	return map[string]any{"service": ref, "delete_volumes": true, "volumes": names}
}

func (r *dbRig) stepUp() {
	r.t.Helper()
	r.admin.reauth()
	r.authed = time.Now()
}

func (r *dbRig) must(name, confirm string, in any) map[string]any {
	r.t.Helper()
	code, out := r.call(name, confirm, in)
	if code != 200 {
		r.t.Fatalf("%s: HTTP %d: %v", name, code, out["error_message"])
	}
	return out
}

func (r *dbRig) wait(what string, d time.Duration, ok func() bool) {
	r.t.Helper()
	for deadline := time.Now().Add(d); !ok(); time.Sleep(time.Second) {
		if time.Now().After(deadline) {
			r.t.Fatalf("waiting for %s\n%s", what, r.proc.Logs())
		}
	}
}

// settled waits until no job is queued or running (a schedule's next run and the look for
// missed pushes, 2 to 3 minutes after the start, aside).
func (r *dbRig) settled() {
	r.t.Helper()
	r.wait("the jobs to end", 15*time.Minute, func() bool {
		var n int
		r.scan(`SELECT COUNT(*) FROM jobs WHERE state IN ('queued', 'running') AND kind NOT IN ('housekeeping', 'missed_pushes')`, &n)
		return n == 0
	})
}

// newest is the newest entry of a list of backups.list, after the jobs have ended.
func (r *dbRig) newest(ref, list string) map[string]any {
	r.t.Helper()
	r.settled()
	out := r.must("backups.list", "", map[string]any{"service": ref})
	if list == "restore_test" {
		m, _ := out[list].(map[string]any)
		return m
	}
	all, _ := out[list].([]any)
	if len(all) == 0 {
		return map[string]any{}
	}
	return all[0].(map[string]any)
}

func TestIntegrationDocumentAndColumnDatabases(t *testing.T) {
	if os.Getenv("SD_TEST_DATABASES") == "" {
		t.Skip("SD_TEST_DATABASES is not set (needs the MongoDB and ClickHouse images)")
	}
	gw, err := exec.Command("docker", "network", "inspect", "bridge", "-f", "{{(index .IPAM.Config 0).Gateway}}").Output()
	if err != nil {
		t.Fatal(err)
	}
	l, err := net.Listen("tcp", net.JoinHostPort(strings.TrimSpace(string(gw)), "0"))
	if err != nil {
		t.Fatal(err)
	}
	bucket := s3test.New()
	s3 := httptest.NewUnstartedServer(bucket)
	s3.Listener.Close()
	s3.Listener = l
	s3.Start()
	t.Cleanup(s3.Close)

	base := testbin.ShortDir(t)
	r := &dbRig{t: t, data: filepath.Join(base, "data")}
	if err := os.MkdirAll(r.data, 0o700); err != nil {
		t.Fatal(err)
	}
	srv, release := testbin.ReserveAddrs(t, 2)
	_, port, _ := net.SplitHostPort(srv[1])
	args := []string{"server", "--data", r.data, "--control-socket", filepath.Join(base, "cp.sock"), "--listen", srv[0], "--https-listen", srv[1],
		"--docker-socket", "/var/run/docker.sock", "--allow-loopback-registry", "--app-subnet", "10.231.202.0/24", "--project-pool", "10.232.202.0/24"}
	release()
	r.proc = testbin.Start(t, testbin.Options{Args: args})
	var instance string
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
	if err := r.proc.WaitLog("control plane listening", 30*time.Second); err != nil {
		t.Fatal(err)
	}
	r.scan(`SELECT value FROM meta WHERE key = 'install_id'`, &instance)
	r.admin, r.authed = newAdminSession(t, "127.0.0.1:"+port, r.data), time.Now()

	const s3Secret = "a-secret-key-of-the-test-bucket"
	r.must("backups.target_set", "", map[string]any{"endpoint": "http://" + l.Addr().String(), "region": "us-east-1", "bucket": "backups",
		"access_key": "test", "secret_key": s3Secret, "path_style": true, "allow_http": true, "allow_private": true})

	// In each: write sets n rows, count reads them, login fails with a wrong password. The
	// password is read from the container's environment, never an argument.
	engines := []struct {
		engine, name, passVar string
		tooLittle             int    // MB under which a restore cannot run
		ping                  string // answers without any data
		client                func(container, script string, env ...string) (string, error)
		write                 func(n int) string
		count, drop           string
	}{
		{"mongodb", "docs", "MONGO_INITDB_ROOT_PASSWORD", 110, `print("ok")`,
			func(c, script string, env ...string) (string, error) {
				argv := []string{"exec"}
				for _, e := range env {
					argv = append(argv, "-e", e)
				}
				out, err := exec.Command("docker", append(argv, c, "mongosh", "--quiet", "--norc", "--eval",
					`db.getSiblingDB("admin").auth("app", process.env.MONGO_INITDB_ROOT_PASSWORD); const d = db.getSiblingDB("app"); `+script)...).CombinedOutput()
				return strings.TrimSpace(string(out)), err
			},
			func(n int) string {
				return `d.items.drop(); for (let i = 0; i < ` + strconv.Itoa(n) + `; i++) d.items.insertOne({i}); print("ok")`
			},
			`print(d.items.countDocuments())`, `d.items.drop(); print("ok")`},
		{"clickhouse", "columns", "CLICKHOUSE_PASSWORD", 110, "SELECT 1",
			func(c, script string, env ...string) (string, error) {
				argv := []string{"exec"}
				for _, e := range env {
					argv = append(argv, "-e", e)
				}
				out, err := exec.Command("docker", append(argv, c, "sh", "-c", `clickhouse-client --host "$(hostname -i | cut -d' ' -f1)" --user app --database app --multiquery -q "$1"`, "sh", script)...).CombinedOutput()
				return strings.TrimSpace(string(out)), err
			},
			func(n int) string {
				return "DROP TABLE IF EXISTS items SYNC; CREATE TABLE items (i UInt32) ENGINE = MergeTree ORDER BY i; INSERT INTO items SELECT number FROM numbers(" + strconv.Itoa(n) + ")"
			},
			"SELECT count() FROM items", "DROP TABLE items SYNC"},
	}
	for _, e := range engines {
		ref := "it/" + e.name
		r.must("databases.create", "", map[string]any{"project": "it", "name": e.name, "engine": e.engine, "deploy": true})
		r.settled()
		var status string
		r.scan(`SELECT d.status || ' ' || ifnull(d.reason, '') FROM deploys d JOIN services s ON s.id = d.service_id WHERE s.name = ? ORDER BY d.number DESC LIMIT 1`, &status, e.name)
		if !strings.HasPrefix(status, "succeeded") {
			t.Fatalf("the deploy of %s: %s", ref, status)
		}
		if h := r.must("services.get", "", map[string]any{"service": ref})["health"].(map[string]any); h["timeout_s"] != float64(600) {
			t.Errorf("%s: the health limit: %v", ref, h)
		}
		var id int64
		r.scan(`SELECT id FROM services WHERE name = ?`, &id, e.name)
		out, err := exec.Command("docker", "ps", "-q", "--filter", "label=serverdock.instance="+instance, "--filter", "label=serverdock.service="+strconv.FormatInt(id, 10)).Output()
		if err != nil || len(strings.Fields(string(out))) != 1 {
			t.Fatalf("%s: its container: %q %v", ref, out, err)
		}
		c := strings.Fields(string(out))[0]
		run := func(script string) string {
			t.Helper()
			out, err := e.client(c, script)
			if err != nil {
				t.Fatalf("%s: %s: %v: %s", ref, script, err, out)
			}
			return out
		}

		// The `app` database of ClickHouse is there: the health gate made it.
		run(e.write(1000))
		inside := func(script string) string {
			out, _ := exec.Command("docker", "exec", c, "sh", "-c", script).CombinedOutput()
			return string(out)
		}
		if e.engine == "clickhouse" {
			if got := run("SYSTEM FLUSH LOGS; SELECT count() FROM system.tables WHERE database = 'system' AND name IN ('part_log', 'query_metric_log', 'text_log', 'trace_log', 'metric_log', 'error_log', 'processors_profile_log')"); got != "0" {
				t.Errorf("%s: logs that were to be off: %s", ref, got)
			}
			if got := inside(`grep -A8 '<send_crash_reports>' /var/lib/clickhouse/preprocessed_configs/config.xml; grep -c '<Trace>\|<Debug>' /var/log/clickhouse-server/clickhouse-server.log`); !strings.Contains(got, "<enabled>false</enabled>") || !strings.HasSuffix(strings.TrimSpace(got), "\n0") {
				t.Errorf("%s: reports and log level: %s", ref, got)
			}
		} else if got := inside(`mongosh --quiet --nodb --eval 'print(JSON.stringify(config.get("updateURL")))'`); strings.TrimSpace(got) != `""` {
			t.Errorf("%s: the shell asks for updates: %s", ref, got)
		}
		if out, err := e.client(c, e.count, e.passVar+"=not-the-password"); err == nil {
			t.Errorf("%s: a wrong password was accepted: %s", ref, out)
		}
		r.must("backups.run", "", map[string]any{"service": ref})
		b := r.newest(ref, "backups")
		if b["state"] != "verified" {
			t.Fatalf("%s: the backup: %v", ref, b)
		}

		run(e.drop)
		run(e.write(7))
		r.must("backups.restore", ref, map[string]any{"service": ref, "backup": b["id"]})
		if res := r.newest(ref, "restores"); res["state"] != "succeeded" {
			t.Fatalf("%s: the restore: %v", ref, res)
		}
		if got := run(e.count); got != "1000" {
			t.Errorf("%s: after the restore: %s", ref, got)
		}

		// The restore test loads the backup into a new, throwaway database.
		r.must("backups.test_restore", "", map[string]any{"service": ref, "backup": b["id"]})
		if res := r.newest(ref, "restore_test"); res["state"] != "passed" {
			t.Fatalf("%s: the restore test: %v", ref, res)
		} else {
			t.Logf("%s: restore test: %v", ref, res["detail"])
		}

		// The variable changes and the database does not: ServerDock's own backup fails.
		old := r.must("services.env_reveal", "", map[string]any{"service": ref, "name": e.passVar})["value"].(string)
		env := r.must("services.env_get", "", map[string]any{"service": ref})
		vars := func(password string) []any {
			var out []any
			for _, v := range env["vars"].([]any) {
				m := v.(map[string]any)
				switch {
				case m["name"] == e.passVar && password != "":
					out = append(out, map[string]any{"name": m["name"], "value": password, "secret": true})
				case m["secret"] == true:
					out = append(out, map[string]any{"name": m["name"], "keep": true, "secret": true})
				default:
					out = append(out, map[string]any{"name": m["name"], "value": m["value"], "secret": false})
				}
			}
			return out
		}
		var without []any
		for _, v := range vars("") {
			if v.(map[string]any)["name"] != e.passVar {
				without = append(without, v)
			}
		}
		if code, out := r.call("services.env_set", "", map[string]any{"service": ref, "base_version": env["version"], "vars": without}); code != 409 || !strings.Contains(out["error_message"].(string), "no password") {
			t.Errorf("%s: the password was removed: %d %v", ref, code, out["error_message"])
		}
		// Not deployed, the running database and its backups keep the password they have.
		r.must("services.env_set", "", map[string]any{"service": ref, "base_version": env["version"], "vars": vars("not-the-password-of-this-one")})
		r.must("backups.run", "", map[string]any{"service": ref})
		if ok := r.newest(ref, "backups"); ok["state"] != "verified" {
			t.Errorf("%s: a backup before the deploy: %v", ref, ok)
		}
		// The change cut halfway. ClickHouse reads the variable at every start, so a deploy
		// finishes it. MongoDB keeps the password of its first start: a deploy with another one
		// fails at once, and the version that ran is started again.
		lastDeploy := func() string {
			var status string
			r.scan(`SELECT d.status || ' ' || ifnull(d.reason, '') FROM deploys d JOIN services s ON s.id = d.service_id WHERE s.name = ? ORDER BY d.number DESC LIMIT 1`, &status, e.name)
			return status
		}
		deploy := func() string {
			t.Helper()
			r.must("services.deploy", "", map[string]any{"service": ref})
			r.settled()
			return lastDeploy()
		}
		container := func() string {
			out, _ := exec.Command("docker", "ps", "-q", "--filter", "label=serverdock.instance="+instance, "--filter", "label=serverdock.service="+strconv.FormatInt(id, 10)).Output()
			return strings.TrimSpace(string(out))
		}
		if e.engine == "clickhouse" {
			if got := deploy(); !strings.HasPrefix(got, "succeeded") {
				t.Fatalf("%s: the deploy of a new password: %s", ref, got)
			}
			c = container()
			r.wait("the new password", time.Minute, func() bool { _, err := e.client(c, e.count); return err == nil })
		} else {
			start := time.Now()
			if got := deploy(); !strings.HasPrefix(got, "failed") || !strings.Contains(got, "does not accept the password") || time.Since(start) > 5*time.Minute {
				t.Fatalf("%s: the deploy of a password the database does not have: %s after %s", ref, got, time.Since(start))
			}
			c = container()
			r.wait("the previous version", time.Minute, func() bool {
				_, err := e.client(c, e.count, e.passVar+"="+old)
				return c != "" && err == nil
			})
			// The other half: the database gets the password too, and the deploy passes.
			if out, err := e.client(c, `db.getSiblingDB("admin").changeUserPassword("app", "not-the-password-of-this-one"); print("ok")`, e.passVar+"="+old); err != nil {
				t.Fatalf("%s: %v: %s", ref, err, out)
			}
			// Changed in the database first: ServerDock's backup says so until the deploy.
			r.must("backups.run", "", map[string]any{"service": ref})
			if got := r.newest(ref, "backups"); got["state"] != "failed" {
				t.Errorf("%s: a backup between the two halves: %v", ref, got)
			}
			if got := deploy(); !strings.HasPrefix(got, "succeeded") {
				t.Fatalf("%s: the deploy after both halves: %s", ref, got)
			}
			c = container()
		}
		r.must("backups.run", "", map[string]any{"service": ref})
		if got := r.newest(ref, "backups"); got["state"] != "verified" {
			t.Errorf("%s: a backup with the new password: %v", ref, got)
		}

		// Out of memory: the limit is taken away under a restore. It is reported, the
		// service is flagged, and the same restore works once there is memory again.
		limit := func(mb int) {
			t.Helper()
			out, err := exec.Command("docker", "update", "--memory", strconv.Itoa(mb)+"m", "--memory-swap", strconv.Itoa(mb)+"m", container()).CombinedOutput()
			if err != nil {
				t.Fatalf("docker update: %v: %s", err, out)
			}
		}
		good := r.newest(ref, "backups")
		limit(e.tooLittle)
		r.must("backups.restore", ref, map[string]any{"service": ref, "backup": good["id"]})
		res := r.newest(ref, "restores")
		var killed, restarts string
		if out, err := exec.Command("docker", "inspect", "-f", "{{.State.OOMKilled}} {{.RestartCount}}", container()).Output(); err == nil {
			killed, restarts, _ = strings.Cut(strings.TrimSpace(string(out)), " ")
		}
		var attention string
		r.scan(`SELECT ifnull(needs_attention, '') FROM services WHERE id = ?`, &attention, id)
		t.Logf("%s: restore under %d MB: state %v, error %v, attention %q, oom %s, restarts %s", ref, e.tooLittle, res["state"], res["error"], attention, killed, restarts)
		if res["state"] == "succeeded" {
			t.Errorf("%s: the limit did not bite", ref)
		}
		limit(1024)
		r.wait("the database after the memory came back", 5*time.Minute, func() bool { c = container(); _, err := e.client(c, e.ping); return err == nil })
		r.must("backups.restore", ref, map[string]any{"service": ref, "backup": good["id"]})
		if res := r.newest(ref, "restores"); res["state"] != "succeeded" {
			t.Fatalf("%s: the restore after the memory came back: %v", ref, res)
		}
		if got := run(e.count); got != "1000" {
			t.Errorf("%s: after that restore: %s", ref, got)
		}

		if code, out := r.call("services.set_command", "", map[string]any{"service": ref, "command": []string{"sh"}}); code != 409 {
			t.Errorf("%s: its command was changed: %d %v", ref, code, out)
		}

		r.must("services.delete", ref, r.admin.deleteWithData(ref))
		r.settled()
		var left int
		r.scan(`SELECT COUNT(*) FROM services WHERE name = ?`, &left, e.name)
		volumes, _ := exec.Command("docker", "volume", "ls", "-q", "--filter", "label=serverdock.instance="+instance, "--filter", "label=serverdock.service="+strconv.FormatInt(id, 10)).Output()
		containers, _ := exec.Command("docker", "ps", "-aq", "--filter", "label=serverdock.instance="+instance, "--filter", "label=serverdock.service="+strconv.FormatInt(id, 10)).Output()
		if left != 0 || len(strings.Fields(string(volumes))) != 0 || len(strings.Fields(string(containers))) != 0 {
			t.Errorf("%s: after the delete: %d rows, volumes %q, containers %q", ref, left, volumes, containers)
		}
	}
	if logs := r.proc.Logs(); strings.Contains(logs, s3Secret) || strings.Contains(logs, "not-the-password-of-this-one") {
		t.Error("a secret is in the server's log")
	}
}
