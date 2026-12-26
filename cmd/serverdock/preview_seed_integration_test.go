//go:build integration

package main

import (
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/backup/stream/s3test"
	"github.com/Docker-Hunterpedia/serverdock/internal/testbin"
)

// seedDB is one database of a preview's copy test.
type seedDB struct {
	name, engine, passVar string
	run                   func(t *testing.T, container, script string) string
	fill, after           string // before the backup; after it, in the original only
	count, want, original string
	try                   string // connects with the password in $TRY, and fails without it
}

func inContainer(command string) func(*testing.T, string, string) string {
	return func(t *testing.T, c, script string) string {
		return strings.TrimSpace(dockerIn(t, script, "exec", "-i", c, "sh", "-c", command))
	}
}

// Plan 0045, B7, against real PostgreSQL and MySQL: a preview starts with the data of the
// newest backup that was read back, its own password works and the original's does not, a
// server killed during the copy copies again, and the originals are only read.
func TestIntegrationPreviewDatabaseCopy(t *testing.T) {
	previewCopy(t, "sd-pv-seed", "211", cutKill, []seedDB{
		{name: "pg", engine: "postgres", passVar: "POSTGRES_PASSWORD",
			run: inContainer(`psql -XAtq -v ON_ERROR_STOP=1 -U "$POSTGRES_USER" -d "$POSTGRES_DB"`),
			fill: `CREATE TABLE items(i int); INSERT INTO items SELECT generate_series(1, 1000);
				CREATE ROLE reporting; GRANT SELECT ON items TO reporting;`, after: `INSERT INTO items VALUES (-1);`,
			count: `SELECT COUNT(*), SUM(i) FROM items;`, want: "1000|500500", original: "1001|500499",
			try: `PGPASSWORD="$TRY" psql -XAtq -h "$(hostname -i | cut -d' ' -f1)" -U "$POSTGRES_USER" -d "$POSTGRES_DB" -c 'SELECT 1'`},
		{name: "my", engine: "mysql", passVar: "MYSQL_PASSWORD",
			run: inContainer(`MYSQL_PWD="$MYSQL_ROOT_PASSWORD" mysql -uroot -N -B "$MYSQL_DATABASE"`),
			fill: `CREATE TABLE items(i int, pad varchar(200)); SET SESSION cte_max_recursion_depth = 400000;
				INSERT INTO items WITH RECURSIVE n(i) AS (SELECT 1 UNION ALL SELECT i + 1 FROM n WHERE i < 300000) SELECT i, REPEAT('x', 200) FROM n;`,
			after: `INSERT INTO items VALUES (-1, '');`,
			count: `SELECT COUNT(*), SUM(i) FROM items;`, want: "300000\t45000150000", original: "300001\t45000149999",
			try: `MYSQL_PWD="$TRY" mysql -h "$(hostname -i | cut -d' ' -f1)" -u"$MYSQL_USER" -N -B "$MYSQL_DATABASE" -e 'SELECT 1'`},
	})
}

// Redis is stopped while its file is replaced: a load that fails, and then a server killed
// in the middle of one, can both be run again.
func TestIntegrationPreviewRedisCopy(t *testing.T) {
	previewCopy(t, "sd-pv-redis", "212", cutDownload, []seedDB{
		{name: "cache", engine: "redis", passVar: "REDIS_PASSWORD",
			run:  inContainer(`REDISCLI_AUTH="$REDIS_PASSWORD" redis-cli --no-auth-warning`),
			fill: "SET a one\nSET b two\n", after: "SET c three\n",
			count: "DBSIZE\nGET b\n", want: "2\ntwo", original: "3\ntwo",
			try: `REDISCLI_AUTH="$TRY" redis-cli --no-auth-warning PING | grep -q PONG`},
	})
}

func TestIntegrationPreviewMongoCopy(t *testing.T) {
	previewCopy(t, "sd-pv-mongo", "213", noCut, []seedDB{
		{name: "docs", engine: "mongodb", passVar: "MONGO_INITDB_ROOT_PASSWORD",
			run: func(t *testing.T, c, script string) string {
				return strings.TrimSpace(dockerIn(t, "", "exec", c, "mongosh", "--quiet", "--norc", "--eval",
					`db.getSiblingDB("admin").auth("app", process.env.MONGO_INITDB_ROOT_PASSWORD); const d = db.getSiblingDB("app"); `+script))
			},
			fill: `for (let i = 0; i < 500; i++) d.items.insertOne({i}); print("ok")`, after: `d.items.insertOne({i: -1}); print("ok")`,
			count: `print(d.items.countDocuments())`, want: "500", original: "501",
			try: `mongosh --quiet --norc --eval 'db.getSiblingDB("admin").auth("app", process.env.TRY)'`},
	})
}

// How a copy is cut before it succeeds.
const (
	noCut       = iota
	cutKill     // the server is killed during the copy
	cutDownload // the download breaks off once; then the server is killed while it hangs
)

// faultyS3 breaks or holds the next load's download. A load reads the object twice: its
// key first, then the whole of it.
type faultyS3 struct {
	inner *s3test.Fake
	mu    sync.Mutex
	arm   string // "", "break" or "hang"
	gets  int
	hung  chan struct{}
}

func (f *faultyS3) set(arm string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.arm, f.gets = arm, 0
}

func (f *faultyS3) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	arm := ""
	if f.arm != "" && r.Method == http.MethodGet && r.URL.RawQuery == "" {
		if f.gets++; f.gets == 2 {
			arm, f.arm = f.arm, ""
		}
	}
	f.mu.Unlock()
	if arm == "" {
		f.inner.ServeHTTP(w, r)
		return
	}
	rec := httptest.NewRecorder()
	f.inner.ServeHTTP(rec, r)
	body := rec.Body.Bytes()
	w.Header().Set("Content-Length", strconv.Itoa(len(body)))
	_, _ = w.Write(body[:len(body)*3/4])
	_ = http.NewResponseController(w).Flush()
	if arm == "hang" {
		f.hung <- struct{}{}
		<-r.Context().Done()
	}
	panic(http.ErrAbortHandler)
}

// previewCopy runs one project with these databases through a preview with a copy.
func previewCopy(t *testing.T, project, subnet string, cut int, dbs []seedDB) {
	t.Helper()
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
	faults := &faultyS3{inner: s3test.New(), hung: make(chan struct{}, 1)}
	s3 := httptest.NewUnstartedServer(faults)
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
		"--docker-socket", "/var/run/docker.sock", "--allow-loopback-registry", "--app-subnet", "10.231." + subnet + ".0/24", "--project-pool", "10.232." + subnet + ".0/24"}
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

	preview := project + "-pr-1"
	var names []string
	for _, d := range dbs {
		names = append(names, d.name)
		r.must("databases.create", "", map[string]any{"project": project, "name": d.name, "engine": d.engine, "deploy": true})
	}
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
	for _, d := range dbs {
		d.run(t, container(project, d.name), d.fill)
	}

	set := func() map[string]any {
		return map[string]any{"project": project, "enabled": true, "provider": "gitea", "repository": "https://git.example.net/acme/app",
			"base_domain": "pr-previews.example.org", "seed": names,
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
	for _, name := range names {
		r.must("backups.run", "", map[string]any{"service": project + "/" + name})
		if b := r.newest(project+"/"+name, "backups"); b["state"] != "verified" {
			t.Fatalf("the backup of %s: %v", name, b)
		}
	}
	// What the originals get now is not in the backups, so not in the preview.
	for _, d := range dbs {
		d.run(t, container(project, d.name), d.after)
	}
	if cut == cutDownload {
		faults.set("break")
		r.must("previews.rebuild", "", map[string]any{"project": project, "number": 1})
		if why := wait("failed"); !strings.Contains(why, "backup") {
			t.Fatalf("a broken download: %q", why)
		}
		faults.set("hang")
	}
	r.must("previews.rebuild", "", map[string]any{"project": project, "number": 1})
	kill := func() {
		if err := r.proc.Cmd.Process.Kill(); err != nil {
			t.Fatal(err)
		}
		if _, err := r.proc.Wait(time.Minute); err != nil { // the rig itself waits for the process: a second Cmd.Wait is a race
			t.Fatal(err)
		}
	}
	if cut == cutDownload {
		select {
		case <-faults.hung:
		case <-time.After(5 * time.Minute):
			t.Fatal("no download hung")
		}
		time.Sleep(time.Second) // the agent writes what it has
		kill()
		start()
	}
	if cut == cutKill {
		// The server is killed while the data is copied, and started again.
		killed := false
		for deadline := time.Now().Add(5 * time.Minute); time.Now().Before(deadline); time.Sleep(20 * time.Millisecond) {
			var running int
			r.scan(`SELECT COUNT(*) FROM jobs WHERE kind = 'preview_seed' AND state = 'running'`, &running)
			if running == 1 {
				time.Sleep(time.Second) // into the copy
				kill()
				killed = true
				break
			}
		}
		if !killed {
			s, why := state()
			var jobs string
			r.scan(`SELECT group_concat(kind || " " || state || " " || ifnull(error, ""), "; ") FROM jobs WHERE kind LIKE "preview%" OR state = "failed"`, &jobs)
			t.Fatal("no copy ran: ", s, why, " | ", jobs)
		}
		start()
	}
	wait("active")
	if cut != noCut {
		var cuts int
		r.scan(`SELECT COUNT(*) FROM jobs WHERE kind = 'preview_seed' AND state = 'failed' AND error = 'interrupted by restart'`, &cuts)
		if cuts != 1 {
			t.Errorf("%d interrupted copies", cuts)
		}
	}
	for _, d := range dbs {
		if got := d.run(t, container(preview, d.name), d.count); got != d.want {
			t.Errorf("%s in the preview: %q, want %q", d.name, got, d.want)
		}
		if got := d.run(t, container(project, d.name), d.count); got != d.original {
			t.Errorf("the original %s: %q, want %q", d.name, got, d.original)
		}
	}
	// The preview's own password works over the network, the original's does not.
	for _, d := range dbs {
		password := func(project string) string {
			return strings.TrimSpace(dockerIn(t, "", "exec", container(project, d.name), "printenv", d.passVar))
		}
		try := func(pw string) error {
			cmd := exec.Command("docker", "exec", "-e", "TRY", container(preview, d.name), "sh", "-c", d.try)
			cmd.Env = append(os.Environ(), "TRY="+pw)
			return cmd.Run()
		}
		own, original := password(preview), password(project)
		if own == original {
			t.Errorf("%s: the preview has the original's password", d.name)
		}
		if err := try(own); err != nil {
			t.Errorf("%s: the preview's own password: %v", d.name, err)
		}
		if try(original) == nil {
			t.Errorf("%s: the original's password works in the preview", d.name)
		}
	}

	send("closed", strings.Repeat("a", 40))
	wait("closed")
}
