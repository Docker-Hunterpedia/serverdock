//go:build integration

package main

import (
	"context"
	"crypto/tls"
	"encoding/json"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/auth"
	"github.com/Docker-Hunterpedia/serverdock/internal/backup/stream/s3test"
	"github.com/Docker-Hunterpedia/serverdock/internal/store"
	"github.com/Docker-Hunterpedia/serverdock/internal/testbin"
)

// Plan 0042 track B through the built binary, the real runner and the real Docker: a volume is
// copied by the job, restored into a new volume, compared, and put in use by a data deploy;
// ServerDock is then killed at each hand-over. The app ends on exactly one volume every time
// and no volume or copy goes away unless volumes.remove_kept asked for it.
//
// Its name starts with TestKillNine so that CI's kill -9 step runs it.

// volumeFixture writes files that a copy can get wrong into the volume at /v.
const volumeFixture = `set -e
cd /v
printf a > 'name with spaces'
printf b > 'ünïcødé-файл'
printf c > "$(printf 'new\nline')"
printf d > "quo'te\"s"
printf e > ./-dash
printf f > '*glob?'
printf g > "$(printf 'n%.0s' $(seq 1 200))"
mkdir -p deep/a/b/c empty sticky setgid
printf h > deep/a/b/c/h
ln 'name with spaces' hardlink
ln -s 'name with spaces' softlink
ln -s /etc/passwd absolute-link
ln -s nowhere dangling-link
truncate -s 8M sparse
printf end >> sparse
printf i > owned
printf j > readonly
printf k > setuid
chown 1234:5678 owned deep/a
chown -h 4321:8765 softlink
chmod 0400 readonly
chmod 4755 setuid
chmod 1777 sticky
chmod 2775 setgid
chmod 0700 deep
chown 42:43 .
chmod 0751 .
`

// volumeManifest describes everything under $1: type, mode, owner, links, time, size,
// content and link targets.
const volumeManifest = `cd "$1" || exit 1
find . -print0 | sort -z | xargs -0 stat -c '%F|%a|%u|%g|%h|%Y|%n'
find . ! -type d -print0 | sort -z | xargs -0 stat -c 'size %s|%n'
find . -type f -print0 | sort -z | xargs -0 sha256sum
find . -type l -print0 | sort -z | xargs -0 -n1 sh -c 'printf "%s -> %s\n" "$0" "$(readlink "$0")"'
`

type volRig struct {
	*killRig
	c        *sclient
	seed     []byte
	counter  int64
	bucket   *s3test.Fake
	endpoint string
}

func TestKillNineVolumeRestoreAndSwitch(t *testing.T) {
	image := os.Getenv("SD_TEST_APP_IMAGE")
	if image == "" {
		t.Skip("SD_TEST_APP_IMAGE is not set")
	}
	if _, err := exec.LookPath("docker"); err != nil {
		t.Skip("no docker CLI")
	}
	g := newVolRig(t, image)

	// Version 1 runs, writes into its volume and the fixture is added beside it.
	p := g.start()
	g.setup()
	p.Stop()
	g.seedService()
	p = g.start()
	g.waitFor("deploy 1", 3*time.Minute, func() bool {
		st := g.deployStatus(1)
		if st == "failed" {
			code, reason := g.deployReason(1)
			t.Fatalf("deploy 1 failed: %s: %s", code, reason)
		}
		return st == "succeeded"
	})
	g.waitFor("the app", time.Minute, func() bool { c, _ := g.data2("POST", "before-the-copy"); return c == 200 })
	orig := "sd-" + g.instance[:8] + "-s1-data"
	g.sh(orig, volumeFixture)

	// Backup by the job.
	g.do("backups.target_set", map[string]any{"endpoint": g.endpoint, "region": "us-east-1", "bucket": "bkt",
		"access_key": "AKID", "secret_key": "S3-SECRET-value", "path_style": true, "allow_http": true, "allow_private": true})
	g.job(g.do("volumes.backup", map[string]any{"service": g.name(), "volume": "data", "mode": "stop"}))
	b := g.do("volumes.backups", map[string]any{"service": g.name(), "volume": "data"})["backups"].([]any)[0].(map[string]any)
	if b["state"] != "verified" {
		t.Fatalf("the copy: %v", b)
	}
	backup := int64(b["id"].(float64))
	g.waitFor("the app again", time.Minute, func() bool { return g.get() == "before-the-copy" })

	// Restore by the job into a new volume; the app keeps what it has.
	want := g.manifest(orig)
	g.job(g.do("volumes.restore", map[string]any{"service": g.name(), "backup": backup}))
	spare, state := g.spare()
	if state != "ready" {
		t.Fatalf("the restored volume is %q", state)
	}
	both := g.volumes()
	if len(both) != 2 {
		t.Fatalf("volumes after the restore: %v", both)
	}
	restored := both[0]
	if restored == orig {
		restored = both[1]
	}
	if got := g.manifest(restored); got != want {
		t.Errorf("the restored volume differs:\n--- copied\n%s\n--- restored\n%s", want, got)
	}
	// From here the two can be told apart by what the app answers.
	if c, _ := g.data2("POST", "after-the-copy"); c != 200 {
		t.Fatal("the app could not write")
	}
	keys := len(g.bucket.Keys())

	// Killed after the restore finished and before the switch.
	g.kill(p)
	p = g.start()
	g.settled("killed before the switch", orig, "after-the-copy", both)
	if _, state := g.spare(); state != "ready" {
		t.Fatalf("the restored volume is %q after the restart", state)
	}

	// The switch by the job, with no fault: the app runs on the restored volume.
	g.switchTo(spare)
	g.waitFor("the switch", 2*time.Minute, func() bool { return g.deployStatus(2) == "succeeded" })
	g.settled("switched", restored, "before-the-copy", both)
	kept, state := g.spare()
	if state != "kept" {
		t.Fatalf("the old volume is %q", state)
	}
	g.switchTo(kept) // and back, so that the kills below go towards the restored one
	g.waitFor("the switch back", 2*time.Minute, func() bool { return g.deployStatus(3) == "succeeded" })
	g.settled("switched back", orig, "after-the-copy", both)
	spare, _ = g.spare()
	p.Stop()

	// Killed in the middle of the switch.
	for i, st := range []struct {
		pause     string
		committed bool
	}{{"stop_old_first:after", false}, {"start:after", false}, {"commit:before", false}, {"commit:after", true}} {
		number := 4 + i
		dir := testbin.ShortDir(t)
		p = g.start("SERVERDOCK_TESTHOOK_PAUSE="+st.pause, "SERVERDOCK_TESTHOOK_DIR="+dir)
		g.switchTo(spare)
		marker := filepath.Join(dir, "paused-"+strings.ReplaceAll(st.pause, ":", "-"))
		g.waitFor("the pause at "+st.pause, 2*time.Minute, func() bool { _, err := os.Stat(marker); return err == nil })
		if !st.committed {
			g.refuse("volumes.remove_kept", map[string]any{"service": g.name(), "spare": spare}, "being switched")
		}
		g.kill(p)
		twoVersions := g.watchTwoVersions()
		p = g.start()
		if st.committed {
			g.waitFor("the committed switch", 2*time.Minute, func() bool { return g.deployStatus(number) == "succeeded" })
			g.settled(st.pause, restored, "before-the-copy", both)
		} else {
			g.waitFor("the interrupted switch", 2*time.Minute, func() bool { return g.deployStatus(number) == "failed" })
			g.settled(st.pause, orig, "after-the-copy", both)
			if id, state := g.spare(); id != spare || state != "ready" && state != "kept" {
				t.Fatalf("%s: the restored volume is now %d %q", st.pause, id, state)
			}
		}
		if seen := twoVersions(); len(seen) > 0 {
			t.Errorf("%s: two versions ran at once: %v", st.pause, seen)
		}
		if n := len(g.bucket.Keys()); n < keys {
			t.Errorf("%s: a stored copy is gone (%d, was %d)", st.pause, n, keys)
		}
		if !st.committed {
			p.Stop()
		}
	}

	// remove_kept: the volume in use has no id to name; the kept one goes, and only it.
	kept, state = g.spare()
	if state != "kept" {
		t.Fatalf("the old volume is %q", state)
	}
	g.do("volumes.remove_kept", map[string]any{"service": g.name(), "spare": kept})
	if got := g.volumes(); len(got) != 1 || got[0] != restored {
		t.Fatalf("volumes after removing the kept one: %v, want [%s]", got, restored)
	}
	g.settled("removed", restored, "before-the-copy", []string{restored})
}

func newVolRig(t *testing.T, image string) *volRig {
	t.Helper()
	// The server refuses a loopback S3 endpoint, so the fake one listens on Docker's bridge.
	gw, err := exec.Command("docker", "network", "inspect", "bridge", "-f", "{{(index .IPAM.Config 0).Gateway}}").Output()
	if err != nil {
		t.Fatal(err)
	}
	ln, err := net.Listen("tcp", net.JoinHostPort(strings.TrimSpace(string(gw)), "0"))
	if err != nil {
		t.Skip("the Docker bridge address cannot be listened on: ", err)
	}
	bucket := s3test.New()
	srv := httptest.NewUnstartedServer(bucket)
	_ = srv.Listener.Close()
	srv.Listener = ln
	srv.Start()
	t.Cleanup(srv.Close)

	k := &killRig{t: t, image: image, strategy: "stop_first", volume: true}
	base := testbin.ShortDir(t)
	k.data, k.sock = filepath.Join(base, "data"), filepath.Join(base, "cp.sock")
	a, relSrv := testbin.ReserveAddrs(t, 2)
	app, relApp := testbin.ReserveAddrs(t, 1)
	k.listen, k.https = a[0], a[1]
	_, p, _ := net.SplitHostPort(app[0])
	k.port, _ = strconv.Atoi(p)
	k.releaseServer, k.releaseApp = relSrv, relApp
	k.project = "sd-vb-switch"
	k.args = []string{"server", "--data", k.data, "--control-socket", k.sock, "--listen", k.listen, "--https-listen", k.https,
		"--docker-socket", "/var/run/docker.sock", "--allow-loopback-registry", "--app-subnet", "10.233.1.0/24", "--project-pool", "10.234.1.0/24"}
	t.Cleanup(k.cleanup)
	return &volRig{killRig: k, bucket: bucket, endpoint: srv.URL}
}

func (g *volRig) name() string { return g.project + "/web" }

func (g *volRig) start(env ...string) *testbin.Proc {
	g.t.Helper()
	p := g.server(env...)
	for _, w := range []string{"control plane listening", "proxy listening"} {
		if err := p.WaitLog(w, time.Minute); err != nil {
			g.t.Fatal(err)
		}
	}
	return p
}

func (g *volRig) kill(p *testbin.Proc) {
	g.t.Helper()
	if err := p.Cmd.Process.Kill(); err != nil {
		g.t.Fatal(err)
	}
	if _, err := p.Wait(30 * time.Second); err != nil {
		g.t.Fatal(err)
	}
}

// setup makes the administrator through the panel's first run; the session stays in g.c.
func (g *volRig) setup() {
	t := g.t
	t.Helper()
	var records []recorded
	var sent []string
	g.c = &sclient{t: t, addr: g.https, cookies: map[string]string{}, records: &records, headerSn: &sent,
		hc: &http.Client{Transport: &http.Transport{TLSClientConfig: &tls.Config{InsecureSkipVerify: true}, DisableKeepAlives: true}, Timeout: time.Minute}}
	tok, err := os.ReadFile(filepath.Join(g.data, "setup-token"))
	if err != nil {
		t.Fatal(err)
	}
	token := strings.TrimSpace(string(tok))
	_, en := g.c.do("POST", "/api/v1/setup/enroll", map[string]string{"token": token, "username": "admin"}, nil, nil)
	secret, _ := en["secret"].(string)
	if g.seed, err = decodeB32(secret); err != nil {
		t.Fatal(err, en)
	}
	g.counter = auth.TOTPCounter(time.Now())
	code, out := g.c.do("POST", "/api/v1/setup/complete", map[string]string{"token": token, "enrollment_id": en["enrollment_id"].(string), "username": "admin",
		"password": "a long test passphrase 0042", "code": auth.TOTPCode(g.seed, g.counter)}, nil, nil)
	if code != 200 {
		t.Fatalf("setup: %d %v", code, out)
	}
}

// seedService writes the service with its volume and queues its first deploy (the server is down).
func (g *volRig) seedService() {
	t := g.t
	t.Helper()
	ctx := context.Background()
	// A job queued in the second its user's password was set is refused.
	time.Sleep(1100 * time.Millisecond)
	s, err := store.Open(ctx, g.data)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	var session string
	var user int64
	if err := s.R.QueryRowContext(ctx, `SELECT public_id, user_id FROM sessions`).Scan(&session, &user); err != nil {
		t.Fatal(err)
	}
	for _, q := range []struct {
		sql  string
		args []any
	}{
		{`INSERT INTO projects(id, name, created_at) VALUES (1, ?, 'x')`, []any{g.project}},
		{`INSERT INTO services(id, project_id, name, image_ref, container_port, public_port, health_kind, health_timeout_s, health_passes, strategy, drain_s, stop_grace_s, created_at, updated_at)
			VALUES (1, 1, 'web', ?, 8080, ?, 'tcp', 60, 1, 'stop_first', 10, 2, 'x', 'x')`, []any{g.image, g.port}},
		{`INSERT INTO service_volumes(service_id, kind, name, target, read_only, created_at) VALUES (1, 'volume', 'data', '/data', 0, 'x')`, nil},
	} {
		if _, err := s.W.ExecContext(ctx, q.sql, q.args...); err != nil {
			t.Fatalf("%s: %v", q.sql, err)
		}
	}
	g.svc = 1
	if err := s.R.QueryRowContext(ctx, `SELECT value FROM meta WHERE key = 'install_id'`).Scan(&g.instance); err != nil {
		t.Fatal(err)
	}
	g.enqueueSession(ctx, s, strconv.FormatInt(user, 10), session, 1)
}

// stepUp is a fresh second factor: the next code that was not used yet.
func (g *volRig) stepUp() {
	g.t.Helper()
	g.counter = max(g.counter+1, auth.TOTPCounter(time.Now())-1)
	waitForCounter(g.counter - 1)
	if code, out := g.c.do("POST", "/api/v1/auth/reauth", map[string]string{"code": auth.TOTPCode(g.seed, g.counter)}, nil, nil); code != 200 {
		g.t.Fatalf("reauth: %d %v", code, out)
	}
}

func (g *volRig) invoke(action string, in any) (int, map[string]any) {
	g.t.Helper()
	return g.c.do("POST", "/api/v1/actions/"+action, in, map[string]string{"SD-Confirm": g.name()}, nil)
}

// do runs an action with a fresh second factor and returns its data.
func (g *volRig) do(action string, in any) map[string]any {
	g.t.Helper()
	g.stepUp()
	code, out := g.invoke(action, in)
	if code != 200 {
		g.t.Fatalf("%s: %d %v", action, code, out)
	}
	data, _ := out["data"].(map[string]any)
	return data
}

func (g *volRig) refuse(action string, in any, why string) {
	g.t.Helper()
	code, out := g.invoke(action, in)
	if raw, _ := json.Marshal(out); code == 200 || !strings.Contains(string(raw), why) {
		g.t.Fatalf("%s was not refused with %q: %d %v", action, why, code, out)
	}
}

// job waits for the job an action queued.
func (g *volRig) job(out map[string]any) {
	g.t.Helper()
	id := int64(out["job"].(float64))
	var state string
	g.waitFor("job "+strconv.FormatInt(id, 10), 3*time.Minute, func() bool {
		g.scan(`SELECT state FROM jobs WHERE id = ?`, []any{id}, &state)
		return state == "succeeded" || state == "failed" || state == "cancelled"
	})
	if state != "succeeded" {
		g.t.Fatalf("job %d ended %s", id, state)
	}
}

func (g *volRig) switchTo(spare int64) {
	g.t.Helper()
	g.do("volumes.switch", map[string]any{"service": g.name(), "volume": "data", "to": spare})
}

// spare is the one volume kept beside the one in use.
func (g *volRig) spare() (int64, string) {
	g.t.Helper()
	var id int64
	var state string
	var n int
	if !g.scan(`SELECT count(*), COALESCE(max(id), 0), COALESCE(max(state), '') FROM spare_volumes`, nil, &n, &id, &state) || n != 1 {
		g.t.Fatalf("%d spare volumes", n)
	}
	return id, state
}

func (g *volRig) volumes() []string {
	v := strings.Fields(g.docker("volume", "ls", "-q", "--filter", "label=serverdock.instance="+g.instance))
	sort.Strings(v)
	return v
}

func (g *volRig) get() string {
	_, body := g.data2("GET", "")
	return body
}

// settled: the app answers from the volume want, exactly one container runs with exactly that
// volume, and the install's volumes are exactly all.
func (g *volRig) settled(when, want, answer string, all []string) {
	g.t.Helper()
	var mounts []string
	g.waitFor(when+": one container on "+want, 2*time.Minute, func() bool {
		ids := strings.Fields(g.docker("ps", "-aq", "--filter", "label=serverdock.instance="+g.instance))
		if len(ids) != 1 || g.state(ids[0]) != "running" {
			return false
		}
		mounts = strings.Fields(g.docker("inspect", "-f", "{{range .Mounts}}{{.Name}} {{end}}", ids[0]))
		return len(mounts) == 1 && mounts[0] == want && g.get() == answer
	})
	got := g.volumes()
	exp := append([]string(nil), all...)
	sort.Strings(exp)
	if strings.Join(got, " ") != strings.Join(exp, " ") {
		g.t.Fatalf("%s: volumes %v, want %v", when, got, exp)
	}
}

func (g *volRig) alpine(args ...string) string {
	g.t.Helper()
	name := "sd-vb-" + strconv.FormatInt(time.Now().UnixNano(), 36)
	out, err := exec.Command("docker", append([]string{"run", "--rm", "--name", name, "--network", "none"}, args...)...).CombinedOutput()
	if err != nil {
		g.t.Fatalf("docker run: %v: %s", err, out)
	}
	return string(out)
}

func (g *volRig) sh(volume, script string) {
	g.t.Helper()
	g.alpine("-v", volume+":/v", "alpine", "sh", "-c", script)
}

func (g *volRig) manifest(volume string) string {
	g.t.Helper()
	return g.alpine("-v", volume+":/v:ro", "alpine", "sh", "-c", volumeManifest, "sh", "/v")
}
