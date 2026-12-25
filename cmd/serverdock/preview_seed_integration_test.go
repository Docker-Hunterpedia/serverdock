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
	"github.com/Docker-Hunterpedia/serverdock/internal/testbin"
)

// Plan 0045, B7, against real PostgreSQL and MySQL: a preview starts with the data of the
// newest backup that was read back, its own password works and the original's does not, a
// server killed during the copy copies again, and the originals are only read.
func TestIntegrationPreviewDatabaseCopy(t *testing.T) {
	image := os.Getenv("SD_TEST_APP_IMAGE")
	if image == "" {
		t.Skip("SD_TEST_APP_IMAGE is not set")
	}
	gw, err := exec.Command("docker", "network", "inspect", "bridge", "-f", "{{(index .IPAM.Config 0).Gateway}}").Output()
	if err != nil {
		t.Fatal(err)
	}
	l, err := net.Listen("tcp", net.JoinHostPort(strings.TrimSpace(string(gw)), "0"))
	if err != nil {
		t.Fatal(err)
	}
	s3 := httptest.NewUnstartedServer(s3test.New())
	_ = s3.Listener.Close()
	s3.Listener = l
	s3.Start()
	t.Cleanup(s3.Close)

	base := testbin.ShortDir(t)
	r := &dbRig{t: t, data: filepath.Join(base, "data")}
	if err := os.MkdirAll(r.data, 0o700); err != nil {
		t.Fatal(err)
	}
	addr, release := testbin.ReserveAddrs(t, 2)
	_, port, _ := net.SplitHostPort(addr[1])
	args := []string{"server", "--data", r.data, "--control-socket", filepath.Join(base, "cp.sock"), "--listen", addr[0], "--https-listen", addr[1],
		"--docker-socket", "/var/run/docker.sock", "--allow-loopback-registry", "--app-subnet", "10.231.203.0/24", "--project-pool", "10.232.203.0/24"}
	release()
	var instance string
	start := func() {
		r.proc = testbin.Start(t, testbin.Options{Args: args})
		if err := r.proc.WaitLog("control plane listening", time.Minute); err != nil {
			t.Fatal(err)
		}
	}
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
	start()
	r.scan(`SELECT value FROM meta WHERE key = 'install_id'`, &instance)
	r.admin, r.authed = newAdminSession(t, "127.0.0.1:"+port, r.data), time.Now()
	r.must("backups.target_set", "", map[string]any{"endpoint": "http://" + l.Addr().String(), "region": "us-east-1", "bucket": "backups",
		"access_key": "test", "secret_key": "a-secret-key-of-the-test-bucket", "path_style": true, "allow_http": true, "allow_private": true})

	const project, preview = "sd-pv-seed", "sd-pv-seed-pr-1"
	r.must("databases.create", "", map[string]any{"project": project, "name": "pg", "engine": "postgres", "deploy": true})
	r.must("databases.create", "", map[string]any{"project": project, "name": "my", "engine": "mysql", "deploy": true})
	r.must("services.create", "", map[string]any{"project": project, "name": "web", "image_ref": image, "deploy": true})
	r.settled()

	// container is the running container of a service of a project.
	container := func(project, name string) string {
		var id int64
		r.scan(`SELECT s.id FROM services s JOIN projects p ON p.id = s.project_id WHERE p.name = ? AND s.name = ?`, &id, project, name)
		out := strings.Fields(dockerIn(t, "", "ps", "-q", "--filter", "label=serverdock.instance="+instance, "--filter", "label=serverdock.service="+strconv.FormatInt(id, 10)))
		if len(out) != 1 {
			t.Fatalf("%s/%s has %d containers", project, name, len(out))
		}
		return out[0]
	}
	// The passwords are read from the containers' own environment, never an argument.
	sql := map[string]func(c, query string) string{
		"pg": func(c, query string) string {
			return strings.TrimSpace(dockerIn(t, query, "exec", "-i", c, "sh", "-c", `psql -XAtq -v ON_ERROR_STOP=1 -U "$POSTGRES_USER" -d "$POSTGRES_DB"`))
		},
		"my": func(c, query string) string {
			return strings.TrimSpace(dockerIn(t, query, "exec", "-i", c, "sh", "-c", `MYSQL_PWD="$MYSQL_ROOT_PASSWORD" mysql -uroot -N -B "$MYSQL_DATABASE"`))
		},
	}
	sql["pg"](container(project, "pg"), `CREATE TABLE items(i int); INSERT INTO items SELECT generate_series(1, 1000);`)
	sql["my"](container(project, "my"), `CREATE TABLE items(i int, pad varchar(200));
		SET SESSION cte_max_recursion_depth = 400000;
		INSERT INTO items WITH RECURSIVE n(i) AS (SELECT 1 UNION ALL SELECT i + 1 FROM n WHERE i < 300000) SELECT i, REPEAT('x', 200) FROM n;`)

	set := func() map[string]any {
		return map[string]any{"project": project, "enabled": true, "provider": "gitea", "repository": "https://git.example.net/acme/app",
			"base_domain": "pr-previews.example.org", "seed": []string{"pg", "my"}, "memory_mb": 1024, // MySQL is killed under the default 512 MB while it loads
			"login_user": "reviewer", "login_password": "a-preview-password-1"}
	}
	path, secret := previewHook(r.admin, set())
	send := giteaPulls(t, "127.0.0.1:"+port, path, secret, strings.Repeat("0", 40))
	state := func() (state, reason string) {
		var both string
		r.scan(`SELECT state || '|' || ifnull(reason, '') FROM previews`, &both)
		state, reason, _ = strings.Cut(both, "|")
		return state, reason
	}
	wait := func(want string) string {
		var reason string
		r.wait("the preview to be "+want, 10*time.Minute, func() bool {
			s, why := state()
			if s == "failed" && want != "failed" {
				t.Fatalf("the preview failed: %s", why)
			}
			reason = why
			return s == want
		})
		return reason
	}

	// No backup was read back: the preview says which database has none, and copies nothing.
	send("opened", strings.Repeat("a", 40))
	if why := wait("failed"); !strings.Contains(why, "no backup of the database") {
		t.Fatalf("without a backup: %q", why)
	}
	for _, name := range []string{"pg", "my"} {
		r.must("backups.run", "", map[string]any{"service": project + "/" + name})
		if b := r.newest(project+"/"+name, "backups"); b["state"] != "verified" {
			t.Fatalf("the backup of %s: %v", name, b)
		}
	}
	// What the originals get now is not in the backups, so not in the preview.
	sql["pg"](container(project, "pg"), `INSERT INTO items VALUES (-1);`)

	// The server is killed while the data is copied, and started again.
	r.must("previews.rebuild", "", map[string]any{"project": project, "number": 1})
	cut := false
	for deadline := time.Now().Add(5 * time.Minute); time.Now().Before(deadline); time.Sleep(20 * time.Millisecond) {
		var running int
		r.scan(`SELECT COUNT(*) FROM jobs WHERE kind = 'preview_seed' AND state = 'running'`, &running)
		if running == 1 {
			time.Sleep(time.Second) // into the copy
			if err := r.proc.Cmd.Process.Kill(); err != nil {
				t.Fatal(err)
			}
			_ = r.proc.Cmd.Wait()
			cut = true
			break
		}
	}
	if !cut {
		s, why := state()
		var jobs string
		r.scan(`SELECT group_concat(kind || " " || state || " " || ifnull(error, ""), "; ") FROM jobs WHERE kind LIKE "preview%" OR state = "failed"`, &jobs)
		t.Fatal("no copy ran: ", s, why, " | ", jobs)
	}
	start()
	wait("active")
	var cuts int
	r.scan(`SELECT COUNT(*) FROM jobs WHERE kind = 'preview_seed' AND state = 'failed' AND error = 'interrupted by restart'`, &cuts)
	if cuts != 1 {
		t.Errorf("%d interrupted copies", cuts)
	}
	for name, want := range map[string]string{"pg": "1000|500500", "my": "300000\t45000150000"} {
		if got := sql[name](container(preview, name), `SELECT COUNT(*), SUM(i) FROM items;`); got != want {
			t.Errorf("%s in the preview: %q, want %q", name, got, want)
		}
	}
	// The preview's own password works over the network, the original's does not.
	for _, e := range []struct{ name, variable, script string }{
		{"pg", "POSTGRES_PASSWORD", `PGPASSWORD="$TRY" psql -XAtq -h "$(hostname -i | cut -d' ' -f1)" -U "$POSTGRES_USER" -d "$POSTGRES_DB" -c 'SELECT 1'`},
		{"my", "MYSQL_PASSWORD", `MYSQL_PWD="$TRY" mysql -h "$(hostname -i | cut -d' ' -f1)" -u"$MYSQL_USER" -N -B "$MYSQL_DATABASE" -e 'SELECT 1'`},
	} {
		password := func(project string) string {
			return strings.TrimSpace(dockerIn(t, "", "exec", container(project, e.name), "printenv", e.variable))
		}
		try := func(pw string) error {
			cmd := exec.Command("docker", "exec", "-e", "TRY", container(preview, e.name), "sh", "-c", e.script)
			cmd.Env = append(os.Environ(), "TRY="+pw)
			return cmd.Run()
		}
		own, original := password(preview), password(project)
		if own == original {
			t.Errorf("%s: the preview has the original's password", e.name)
		}
		if err := try(own); err != nil {
			t.Errorf("%s: the preview's own password: %v", e.name, err)
		}
		if try(original) == nil {
			t.Errorf("%s: the original's password works in the preview", e.name)
		}
	}
	if got := sql["pg"](container(project, "pg"), `SELECT COUNT(*) FROM items;`); got != "1001" {
		t.Errorf("the original has %q rows", got)
	}

	send("closed", strings.Repeat("a", 40))
	wait("closed")
}
