package deploy

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"maps"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/Docker-Hunterpedia/serverdock/internal/actions"
	"github.com/Docker-Hunterpedia/serverdock/internal/appconfig"
	"github.com/Docker-Hunterpedia/serverdock/internal/build"
	"github.com/Docker-Hunterpedia/serverdock/internal/jobs"
)

func ptr[T any](v T) *T { return &v }

func panelSnap() Snapshot {
	return Snapshot{
		V: SnapshotVersion, ImageRef: "nginx:1", ContainerPort: 80, Strategy: jobs.StrategyBlueGreen,
		Health: SnapHealth{Kind: "tcp", TimeoutS: 60, Passes: 1}, DrainS: 5, StopGraceS: 10,
		MemoryMB: 256, CPUsMilli: 500, Replicas: 3, Command: []string{"panel"},
		Processes: []Process{{Name: "worker", Command: []string{"w"}, Replicas: 2, Health: ProcessHealth{Kind: HealthRunning, TimeoutS: 60, Passes: 1}}},
		Before:    &DeployCommand{Command: []string{"panel-before"}, TimeoutS: 60},
	}
}

// Every row of "What wins" that the overlay decides.
func TestOverlayOfAConfigFile(t *testing.T) {
	read := func(text string) appconfig.File {
		t.Helper()
		f, err := appconfig.Read([]byte("version = 1\n"+text), appconfig.Options{})
		if err != nil {
			t.Fatal(err)
		}
		return f
	}
	over := func(s Snapshot, text string, rollback bool) (Snapshot, error) {
		t.Helper()
		err := overlayFile(&s, read(text), rollback, false)
		return s, err
	}
	if s, err := over(panelSnap(), "", false); err != nil || !reflect.DeepEqual(s, panelSnap()) {
		t.Fatalf("an empty file changes nothing: %v %+v", err, s)
	}
	s, err := over(panelSnap(), `
[app]
port = 3000
command = ["node"]
replicas = 2
strategy = "stop_first"
stop_grace = "40s"
drain = "17s"
memory = "128MB"
cpus = 0.25
[health]
path = "/up"
timeout = "90s"
passes = 4
[processes.worker]
command = ["node", "w.js"]
replicas = 1
[deploy]
before = { command = ["migrate"] }
after = { command = ["warm"], timeout = "1m" }
`, false)
	if err != nil {
		t.Fatal(err)
	}
	if s.ContainerPort != 3000 || !slices.Equal(s.Command, []string{"node"}) || s.Replicas != 2 || s.Strategy != jobs.StrategyStopFirst ||
		s.StopGraceS != 40 || s.DrainS != 17 || s.MemoryMB != 128 || s.CPUsMilli != 250 ||
		s.Health != (SnapHealth{Kind: "http", Path: "/up", TimeoutS: 60, Passes: 4}) || // the panel's time is the ceiling
		!slices.Equal(s.Processes[0].Command, []string{"node", "w.js"}) || s.Processes[0].Replicas != 1 ||
		s.Before.TimeoutS != 60 || s.After.TimeoutS != 60 {
		t.Fatalf("%+v %+v %+v", s, s.Before, s.After)
	}
	// The panel's number is the ceiling, and one copy is absent.
	s, err = over(panelSnap(), "[app]\nreplicas = 9\nmemory = \"1GB\"\ncpus = 4\n[processes.worker]\nreplicas = 9\n", false)
	if err != nil || s.Replicas != 3 || s.MemoryMB != 256 || s.CPUsMilli != 500 || s.Processes[0].Replicas != 2 {
		t.Fatalf("higher numbers: %v %+v", err, s)
	}
	one := panelSnap()
	one.MemoryMB, one.Replicas = 0, 0
	if s, _ = over(one, "[app]\nreplicas = 5\nmemory = \"64MB\"\n", false); s.Replicas != 0 || s.MemoryMB != 64 {
		t.Fatalf("one copy, no limit: %+v", s)
	}
	// A writable volume forces stop-first whatever the file says.
	w := panelSnap()
	w.Mounts = []SnapMount{{Kind: "volume", Source: "data", Target: "/d"}}
	if s, _ = over(w, "[app]\nstrategy = \"blue_green\"\n", false); s.Strategy != jobs.StrategyStopFirst || !s.StrategyForced {
		t.Fatalf("writable: %+v", s)
	}
	// A rollback runs no command of the file, and skips a process the panel no longer has.
	if s, err = over(panelSnap(), "[processes.gone]\nreplicas = 1\n[deploy]\nafter = { command = [\"x\"] }\n", true); err != nil || s.After != nil {
		t.Fatalf("rollback: %v %+v", err, s)
	}
	if _, err = over(panelSnap(), "[processes.gone]\nreplicas = 1\n", false); err == nil || !strings.Contains(err.Error(), "add `gone` on the Processes card first") {
		t.Fatalf("a process only in the file: %v", err)
	}
	if _, err = over(panelSnap(), "[static]\ndir = \"/www\"\n", false); err == nil || !strings.Contains(err.Error(), "not one") {
		t.Fatalf("[static] on an ordinary app: %v", err)
	}
	site := Snapshot{Static: &StaticSpec{Dir: "/a", SPA: true}}
	for _, text := range []string{"[app]\nport = 80\n", "[health]\npath = \"/\"\n", "[processes.worker]\n"} {
		if _, err := over(site, text, false); err == nil || !strings.Contains(err.Error(), "static site") {
			t.Errorf("%q on a static site: %v", text, err)
		}
	}
	if s, err = over(site, "[static]\ndir = \"/www\"\n", false); err != nil || *s.Static != (StaticSpec{Dir: "/www", SPA: true}) || site.Static.Dir != "/a" {
		t.Fatalf("static: %v %+v", err, s.Static)
	}
	if _, err = over(site, "[static]\ndir = \"public\"\n", false); err == nil {
		t.Fatal("a folder of the image must be absolute")
	}
	folder := Snapshot{Static: &StaticSpec{Dir: "dist"}}
	if err := overlayFile(&folder, read("[static]\ndir = \"public\"\n"), false, true); err != nil || folder.Static.Dir != "public" {
		t.Fatalf("a folder of the repository: %v %+v", err, folder.Static)
	}
}

// gitRig is a git service with builds that run through the fake builder.
type gitRig struct{ *buildRig }

func newGitRig(t *testing.T) gitRig {
	g := gitRig{newBuildRig(t)}
	g.createGit("web", nil)
	return g
}

// env gives p/web its variables, as services.env_set stores them.
func (g gitRig) env(vars ...envDocVar) {
	g.t.Helper()
	c := &cfgRig{rrig: &rrig{t: g.t, st: g.st}, box: g.box}
	if err := g.st.R.QueryRow(`SELECT id FROM services WHERE name = 'web'`).Scan(&c.svc); err != nil {
		g.t.Fatal(err)
	}
	c.pointAt(c.envVersion(1, vars...))
}

func (g gitRig) build(file string) error {
	g.t.Helper()
	g.fb.file = nil
	if file != "" {
		g.fb.file = []byte("version = 1\n" + file)
	}
	q, err := callAs[BuildStartOut](g.svcRig, adminTok, "builds.start", m{"service": "p/web", "commit": strings.Repeat("c", 40)})
	if err != nil {
		g.t.Fatal(err)
	}
	return g.runJob(q.Job)
}

func (g gitRig) deploys() int { return countRows(g.t, g.st, "deploys") }

func snapOf(t *testing.T, st interface{ QueryRow(string, ...any) *sql.Row }, service string, number int) Snapshot {
	t.Helper()
	var raw string
	if err := st.QueryRow(`SELECT d.snapshot_json FROM deploys d JOIN services s ON s.id = d.service_id WHERE s.name = ? AND d.number = ?`, service, number).Scan(&raw); err != nil {
		t.Fatal(err)
	}
	s, err := ParseSnapshot(raw)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

// goLive marks a queued deploy as the one that serves.
func goLive(t *testing.T, g *svcRig, service string, number int) {
	t.Helper()
	mustExec(t, g.st, `UPDATE deploys SET status = 'succeeded', committed_at = '2026-01-01T00:00:00Z', image_id = 'sha256:' || substr('`+strings.Repeat("b", 64)+`', 1, 64)
		WHERE number = ? AND service_id = (SELECT id FROM services WHERE name = ?)`, number, service)
	mustExec(t, g.st, `UPDATE services SET active_deploy_id = (SELECT id FROM deploys d WHERE d.service_id = services.id AND d.number = ?) WHERE name = ?`, number, service)
	mustExec(t, g.st, `UPDATE jobs SET state = 'succeeded' WHERE state = 'queued'`)
}

const appFile = "[app]\nport = 3000\ncommand = [\"serve\"]\n[env]\nLOG_LEVEL = \"info\"\n[deploy]\nbefore = { command = [\"migrate\"] }\n"

func TestABuildTakesItsFile(t *testing.T) {
	g := newGitRig(t)
	if err := g.build(appFile + "[build]\ndockerfile = \"docker/Dockerfile\"\n"); err != nil {
		t.Fatal(err)
	}
	req := g.fb.reqs[0]
	if req.Dockerfile != "docker/Dockerfile" || req.Config == nil || req.Config.Path != appconfig.FileName {
		t.Fatalf("%+v %+v", req, req.Config)
	}
	s := snapOf(t, g.st.R, "web", 1)
	if s.ContainerPort != 3000 || !slices.Equal(s.Command, []string{"serve"}) || s.Before == nil || s.ConfigFileID == 0 {
		t.Fatalf("%+v", s)
	}
	// Nothing of it is written to the service.
	var port int
	var cmd sql.NullString
	var body []byte
	if err := g.st.R.QueryRow(`SELECT container_port, command_json FROM services`).Scan(&port, &cmd); err != nil || port != 80 || cmd.Valid {
		t.Fatalf("services: %v %d %v", err, port, cmd)
	}
	if err := g.st.R.QueryRow(`SELECT body FROM service_config_files WHERE id = ?`, s.ConfigFileID).Scan(&body); err != nil || strings.Contains(string(body), "LOG_LEVEL") {
		t.Fatalf("the file is not sealed: %v", err)
	}
	if n := countRows(t, g.st, "builds WHERE config_file_id IS NOT NULL"); n != 1 {
		t.Fatalf("%d builds name the file", n)
	}
	// What the file overrides is no change that waits.
	goLive(t, g.svcRig, "web", 1)
	if p := g.get("p/web").PendingChanges; len(p) != 0 {
		t.Fatalf("pending %v", p)
	}
}

func TestTheFileIsReadAtTheConfiguredPath(t *testing.T) {
	g := newGitRig(t)
	mustExec(t, g.st, `UPDATE git_sources SET config_path = 'ops/app.toml'`)
	if err := g.build(""); err != nil {
		t.Fatal(err)
	}
	mustExec(t, g.st, `UPDATE git_sources SET config_path = '', context_dir = 'svc'`)
	if err := g.build(""); err != nil {
		t.Fatal(err)
	}
	mustExec(t, g.st, `UPDATE git_sources SET config_path = NULL`)
	if err := g.build("[app]\nport = 3000\n"); err != nil {
		t.Fatal(err)
	}
	r := g.fb.reqs
	if r[0].Config.Path != "ops/app.toml" || r[1].Config.Path != "svc/serverdock.toml" || r[2].Config != nil {
		t.Fatalf("%+v %+v %+v", r[0].Config, r[1].Config, r[2].Config)
	}
	// Switched off: exactly as without a file.
	if s := snapOf(t, g.st.R, "web", 3); s.ContainerPort != 80 || s.ConfigFileID != 0 {
		t.Fatalf("%+v", s)
	}
}

func TestAWrongFileEndsTheBuildAndQueuesNothing(t *testing.T) {
	g := newGitRig(t)
	g.env(envDocVar{Name: "DB_URL_X", Value: "s3cret-value", Secret: true})
	for name, c := range map[string]struct{ file, want string }{
		"not TOML":                  {"[app\n", "line 3"},
		"an unknown key":            {"[app]\nprot = 1\n", "line 3"},
		"a secret variable":         {"[env]\nDB_URL_X = \"x\"\n", "secret variable"},
		"a process only in it":      {"[processes.worker]\nreplicas = 1\n", "Processes card"},
		"[static] on an app":        {"[static]\ndir = \"/x\"\n", "static site"},
		"a missing variable":        {"[require]\nenv = [\"DATABASE_URL\"]\n", "DATABASE_URL"},
		"a setting that cannot run": {"[app]\nport = 70000\n", "port"},
	} {
		err := g.build(c.file)
		if err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: %v", name, err)
		}
		var code, reason string
		if qerr := g.st.R.QueryRow(`SELECT reason_code, reason FROM builds ORDER BY id DESC LIMIT 1`).Scan(&code, &reason); qerr != nil || code != build.CodeConfig || strings.Contains(reason, "s3cret") {
			t.Errorf("%s: %v %s %s", name, qerr, code, reason)
		}
	}
	if g.deploys() != 0 || countRows(t, g.st, "service_config_files") != 0 {
		t.Fatalf("%d deploys, %d files kept", g.deploys(), countRows(t, g.st, "service_config_files"))
	}
	// A required variable may come from the file's own [env] or from the panel.
	if err := g.build("[require]\nenv = [\"DB_URL_X\", \"LEVEL\"]\n[env]\nLEVEL = \"1\"\n"); err != nil {
		t.Fatal(err)
	}
}

func TestEnvOfTheFileIsADefault(t *testing.T) {
	g := newGitRig(t)
	g.env(envDocVar{Name: "LOG_LEVEL", Value: "debug"})
	if err := g.build("[env]\nLOG_LEVEL = \"info\"\nEXTRA = \"yes\"\n"); err != nil {
		t.Fatal(err)
	}
	rn := &run{r: &Runner{cfg: RunnerConfig{DB: g.st, Box: g.box}}, snap: snapOf(t, g.st.R, "web", 1)}
	if err := g.st.R.QueryRow(`SELECT id FROM services`).Scan(&rn.svc.id); err != nil {
		t.Fatal(err)
	}
	load := func() map[string]string {
		t.Helper()
		env, f := rn.loadEnv(context.Background())
		if f != nil {
			t.Fatal(f.msg)
		}
		out := map[string]string{}
		for _, v := range env {
			out[v.Name] = v.Value
		}
		return out
	}
	if got := load(); !reflect.DeepEqual(got, map[string]string{"LOG_LEVEL": "debug", "EXTRA": "yes"}) {
		t.Fatalf("%v", got)
	}
	// With no variables in the panel the file's still arrive.
	rn.snap.EnvVersionID, rn.snap.EnvVersion = 0, 0
	if got := load(); got["LOG_LEVEL"] != "info" || got["EXTRA"] != "yes" {
		t.Fatalf("%v", got)
	}
	// A file that was lost with the key stops the start.
	mustExec(t, g.st, `UPDATE service_config_files SET body = NULL`)
	if _, f := rn.loadEnv(context.Background()); f == nil || f.code != CodeConfigUnreadable || !strings.Contains(f.msg, "build again") {
		t.Fatalf("%+v", f)
	}
}

func TestRedeployAndRollbackUseTheFileOfThatVersion(t *testing.T) {
	g := newGitRig(t)
	if err := g.build(appFile); err != nil {
		t.Fatal(err)
	}
	goLive(t, g.svcRig, "web", 1)
	if err := g.build("[app]\nport = 4000\n"); err != nil {
		t.Fatal(err)
	}
	goLive(t, g.svcRig, "web", 2)

	// Rollback: the target's file, without its commands, over the panel's settings of now.
	mustExec(t, g.st, `UPDATE services SET memory_mb = 128`)
	if _, err := callAs[DeployOut](g.svcRig, adminTok, "services.rollback", m{"service": "p/web", "to": 1}); err != nil {
		t.Fatal(err)
	}
	s := snapOf(t, g.st.R, "web", 3)
	if s.ContainerPort != 3000 || !slices.Equal(s.Command, []string{"serve"}) || s.Before != nil || s.MemoryMB != 128 || s.ConfigFileID != snapOf(t, g.st.R, "web", 1).ConfigFileID {
		t.Fatalf("rollback %+v", s)
	}
	// Redeploy: the live version's file, commands included.
	goLive(t, g.svcRig, "web", 3)
	if _, err := callAs[DeployOut](g.svcRig, adminTok, "services.redeploy", m{"service": "p/web"}); err != nil {
		t.Fatal(err)
	}
	if s = snapOf(t, g.st.R, "web", 4); s.ContainerPort != 3000 || s.Before == nil {
		t.Fatalf("redeploy %+v", s)
	}
	// Switched off: no file, and the panel's port and command again.
	goLive(t, g.svcRig, "web", 4)
	mustExec(t, g.st, `UPDATE git_sources SET config_path = NULL`)
	for _, call := range []struct {
		action string
		in     m
	}{{"services.redeploy", m{"service": "p/web"}}, {"services.rollback", m{"service": "p/web", "to": 2}}} {
		if _, err := callAs[DeployOut](g.svcRig, adminTok, call.action, call.in); err != nil {
			t.Fatal(call.action, err)
		}
		s = snapOf(t, g.st.R, "web", g.deploys())
		if s.ContainerPort != 80 || s.Command != nil || s.ConfigFileID != 0 || s.Before != nil {
			t.Fatalf("%s switched off: %+v", call.action, s)
		}
		mustExec(t, g.st, `UPDATE jobs SET state = 'succeeded' WHERE state = 'queued'`)
	}
	// A file lost with the key refuses both.
	mustExec(t, g.st, `UPDATE git_sources SET config_path = ''`)
	mustExec(t, g.st, `UPDATE service_config_files SET body = NULL`)
	n := g.deploys()
	if _, err := callAs[DeployOut](g.svcRig, adminTok, "services.redeploy", m{"service": "p/web"}); !errors.Is(err, actions.ErrConflict) || !strings.Contains(err.Error(), "build again") {
		t.Fatalf("lost: %v", err)
	}
	if g.deploys() != n {
		t.Fatal("something was queued")
	}
}

// A push may move the port that receives visitors; a write token's rollback compares with the
// port that is live, not with the saved one.
func TestAWriteTokenRollbackComparesWithTheLivePort(t *testing.T) {
	g := newGitRig(t)
	for i := range 2 {
		if err := g.build("[app]\nport = 3000\n"); err != nil {
			t.Fatal(err)
		}
		goLive(t, g.svcRig, "web", i+1)
	}
	// The saved port stays 80; the live version listens on the file's 3000.
	mustExec(t, g.st, `UPDATE services SET public_port = 8081`)
	if _, err := callAs[DeployOut](g.svcRig, rigWrite, "services.rollback", m{"service": "p/web", "to": 1}); err != nil {
		t.Fatalf("same port as the live version: %v", err)
	}
}

// A port from the file passes the same rule as a change of the web port.
func TestAPortFromTheFileCannotBeAForwardedOne(t *testing.T) {
	g := newGitRig(t)
	mustExec(t, g.st, `UPDATE services SET public_port = 8081`)
	mustExec(t, g.st, `INSERT INTO port_forwards(service_id, proto, public_port, container_port, mode, allow_json, created_at, updated_at)
		SELECT id, 'tcp', 9000, 5432, 'plain', '["203.0.113.0/24"]', 1, 1 FROM services`)
	if err := g.build("[app]\nport = 5432\n"); err == nil || !strings.Contains(err.Error(), "forwarded") {
		t.Fatalf("%v", err)
	}
	if g.deploys() != 0 {
		t.Fatal("queued")
	}
	// At the config stage, before anything is built.
	var code string
	if err := g.st.R.QueryRow(`SELECT reason_code FROM builds`).Scan(&code); err != nil || code != build.CodeConfig {
		t.Fatal(err, code)
	}
}

type fakeUploads struct{ err error }

func (f fakeUploads) Source(context.Context, int64, string, string, int64) (build.Source, error) {
	return noFiles{}, f.err
}

type noFiles struct{ build.Source }

// upload queues and runs a build of an uploaded folder, as builds.start_upload will.
func (g gitRig) upload(service, file string) error {
	g.t.Helper()
	var id int64
	if err := g.st.R.QueryRow(`SELECT id FROM services WHERE name = ?`, service).Scan(&id); err != nil {
		g.t.Fatal(err)
	}
	g.fb.file = []byte("version = 1\n" + file)
	q, err := g.e.Jobs.EnqueueBuild(context.Background(), jobs.NewBuild{ServiceID: id, Ref: "upload", Trigger: jobs.TriggerUser, TimeoutS: 600,
		Actor: jobs.ActorOf(adminTok), Upload: &jobs.BuildUpload{ID: strings.Repeat("u", 32), SHA256: strings.Repeat("a", 64), Bytes: 10}})
	if err != nil {
		g.t.Fatal(err)
	}
	return g.runJob(q.JobID)
}

func TestAnUploadedApp(t *testing.T) {
	g := newGitRig(t)
	for _, name := range []string{"one", "two"} {
		must[ServiceChangeOut](g.svcRig, "services.create", m{"project": "p", "name": name, "image_ref": "nginx:1", "container_port": 80})
	}
	if err := g.upload("one", "[app]\nport = 3000\n"); err == nil || !strings.Contains(err.Error(), "uploads are not available") {
		t.Fatalf("%v", err)
	}
	g.e.Uploads = fakeUploads{err: errors.New("gone")}
	if err := g.upload("one", ""); err == nil || !strings.Contains(err.Error(), "serverdock up") {
		t.Fatalf("%v", err)
	}
	g.e.Uploads = fakeUploads{}
	if err := g.upload("one", "[app]\nport = 3000\n"); err != nil {
		t.Fatal(err)
	}
	req := g.fb.reqs[len(g.fb.reqs)-1]
	if req.Source == nil || req.Repo.URL != "" || req.Dockerfile != "Dockerfile" || req.Config.Path != appconfig.FileName {
		t.Fatalf("%+v", req)
	}
	s := snapOf(t, g.st.R, "one", 1)
	if s.ContainerPort != 3000 || s.ConfigFileID == 0 {
		t.Fatalf("%+v", s)
	}
	mustExec(t, g.st, `UPDATE builds SET image_id = ? WHERE source = 'upload'`, "sha256:"+strings.Repeat("b", 64))
	goLive(t, g.svcRig, "one", 1)
	// The file's port stays after a redeploy.
	if _, err := callAs[DeployOut](g.svcRig, adminTok, "services.redeploy", m{"service": "p/one"}); err != nil {
		t.Fatal(err)
	}
	if s = snapOf(t, g.st.R, "one", 2); s.ContainerPort != 3000 || s.ConfigFileID == 0 {
		t.Fatalf("redeploy %+v", s)
	}
	goLive(t, g.svcRig, "one", 2)
	// And goes with the version to another app without a Git source, kept there as its own.
	if _, err := callAs[PromoteOut](g.svcRig, adminTok, "services.promote", m{"from": "p/one", "to": "p/two", "deploy": 2, "ack_other_image": true}); err != nil {
		t.Fatal(err)
	}
	promoted := snapOf(t, g.st.R, "two", 1)
	var owner string
	if err := g.st.R.QueryRow(`SELECT s.name FROM service_config_files f JOIN services s ON s.id = f.service_id WHERE f.id = ?`, promoted.ConfigFileID).Scan(&owner); err != nil || owner != "two" || promoted.ContainerPort != 3000 {
		t.Fatalf("%v %s %+v", err, owner, promoted)
	}
	var two int64
	_ = g.st.R.QueryRow(`SELECT id FROM services WHERE name = 'two'`).Scan(&two)
	if _, err := openConfig(context.Background(), g.st.R, g.box, two, promoted.ConfigFileID); err != nil {
		t.Fatal(err)
	}
	// A preview of an app without a Git source runs what the live version runs: the port of
	// its file, not the saved one, and no limit above the preview's own (plan 0045).
	goLive(t, g.svcRig, "two", 1)
	must[ServiceChangeOut](g.svcRig, "services.create", m{"project": "p", "name": "three", "image_ref": "nginx:1"})
	var three int64
	_ = g.st.R.QueryRow(`SELECT id FROM services WHERE name = 'three'`).Scan(&three)
	mustExec(t, g.st, `UPDATE services SET memory_mb = 256 WHERE id = ?`, three)
	var queued Snapshot
	if err := g.st.WriteTx(context.Background(), func(tx *sql.Tx) error {
		d, err := (&PreviewKit{d: g.e.svc}).Deploy(context.Background(), tx, three, two)
		if err != nil {
			return err
		}
		queued, err = ParseSnapshot(string(d.Snapshot))
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if queued.ContainerPort != 3000 || queued.MemoryMB != 256 || queued.ConfigFileID == 0 || queued.ConfigFileID == promoted.ConfigFileID {
		t.Fatalf("preview %+v", queued)
	}
	if _, err := openConfig(context.Background(), g.st.R, g.box, three, queued.ConfigFileID); err != nil {
		t.Fatal(err)
	}
}

func TestPromotionAndTheTargetsSwitch(t *testing.T) {
	g := newGitRig(t)
	g.createGit("prod", nil)
	if err := g.build("[app]\nport = 3000\n"); err != nil {
		t.Fatal(err)
	}
	goLive(t, g.svcRig, "web", 1)
	promote := func() (PromoteOut, error) {
		return callAs[PromoteOut](g.svcRig, adminTok, "services.promote", m{"from": "p/web", "to": "p/prod", "deploy": 1, "ack_other_image": true})
	}
	mustExec(t, g.st, `UPDATE git_sources SET config_path = 'other.toml' WHERE service_id = (SELECT id FROM services WHERE name = 'prod')`)
	if _, err := promote(); !errors.Is(err, actions.ErrConflict) || !strings.Contains(err.Error(), "different places") {
		t.Fatalf("%v", err)
	}
	mustExec(t, g.st, `UPDATE git_sources SET config_path = NULL WHERE service_id = (SELECT id FROM services WHERE name = 'prod')`)
	out, err := promote()
	if err != nil || !strings.Contains(out.Notice, "does not read serverdock.toml") {
		t.Fatalf("%v %q", err, out.Notice)
	}
	if s := snapOf(t, g.st.R, "prod", 1); s.ContainerPort != 80 || s.ConfigFileID != 0 {
		t.Fatalf("%+v", s)
	}
	mustExec(t, g.st, `UPDATE git_sources SET config_path = '' WHERE service_id = (SELECT id FROM services WHERE name = 'prod')`)
	mustExec(t, g.st, `UPDATE jobs SET state = 'succeeded' WHERE state = 'queued'`)
	if _, err := promote(); err != nil {
		t.Fatal(err)
	}
	if s := snapOf(t, g.st.R, "prod", 2); s.ContainerPort != 3000 || s.ConfigFileID == 0 {
		t.Fatalf("%+v", s)
	}
}

func TestOldConfigFilesGoWithTheirBuilds(t *testing.T) {
	g := newGitRig(t)
	if err := g.build("[app]\nport = 3000\n"); err != nil {
		t.Fatal(err)
	}
	// One that no build and no deploy names.
	mustExec(t, g.st, `INSERT INTO service_config_files(service_id, sha256, body, created_at) SELECT id, ?, x'00', 'x' FROM services`, strings.Repeat("e", 64))
	if err := g.build("[app]\nport = 3001\n"); err != nil {
		t.Fatal(err)
	}
	if n := countRows(t, g.st, "service_config_files"); n != 2 {
		t.Fatalf("%d files", n)
	}
}

func TestANewUploadRowIsChecked(t *testing.T) {
	g := newGitRig(t)
	ok := jobs.BuildUpload{ID: strings.Repeat("u", 32), SHA256: strings.Repeat("a", 64), Bytes: 1}
	for name, set := range map[string]func(*jobs.BuildUpload){
		"a short id": func(u *jobs.BuildUpload) { u.ID = "u" }, "no hash": func(u *jobs.BuildUpload) { u.SHA256 = "" },
		"not hex": func(u *jobs.BuildUpload) { u.SHA256 = strings.Repeat("g", 64) }, "empty": func(u *jobs.BuildUpload) { u.Bytes = 0 },
	} {
		u := ok
		set(&u)
		_, err := g.e.Jobs.EnqueueBuild(context.Background(), jobs.NewBuild{ServiceID: 1, Ref: "upload", Trigger: jobs.TriggerUser, TimeoutS: 600, Actor: jobs.ActorOf(adminTok), Upload: &u})
		if !errors.Is(err, jobs.ErrInvalid) {
			t.Errorf("%s: %v", name, err)
		}
	}
}

// With health kind container the first result comes after an interval: a shorter timeout in
// the file could never pass.
func TestAHealthTimeoutShorterThanDockersCheckIsRefused(t *testing.T) {
	g := newGitRig(t)
	mustExec(t, g.st, `UPDATE services SET health_kind = 'container', health_path = NULL, run_json = '{"healthcheck":{"command":["true"],"interval_s":60,"timeout_s":10}}'`)
	err := g.build("[health]\ntimeout = \"60s\"\n")
	if err == nil || !strings.Contains(err.Error(), "line 3") || !strings.Contains(err.Error(), "75 seconds") {
		t.Fatalf("%v", err)
	}
	if g.deploys() != 0 {
		t.Fatal("queued")
	}
	if err := g.build("[health]\ntimeout = \"75s\"\n"); err != nil {
		t.Fatal(err)
	}
	// A path asks over HTTP instead, so the check's interval says nothing.
	if err := g.build("[health]\npath = \"/up\"\ntimeout = \"20s\"\n"); err != nil {
		t.Fatal(err)
	}
}

// The file's build arguments and the named secret variables reach the build; a name that is
// no secret variable ends it, and no value is shown anywhere.
func TestBuildArgumentsAndSecretsOfTheFile(t *testing.T) {
	g := newGitRig(t)
	const value = "s3cret-npm-token-value"
	g.env(envDocVar{Name: "NPM_TOKEN", Value: value, Secret: true}, envDocVar{Name: "PLAIN", Value: "x"},
		envDocVar{Name: "BIG", Value: strings.Repeat("v", build.MaxBuildArgBytes+1), Secret: true})
	for file, want := range map[string]string{
		"secrets = [\"MISSING\"]":      "not a secret variable",
		"secrets = [\"PLAIN\"]":        "not a secret variable",
		"secrets = [\"BIG\"]":          "longer than",
		"args = { NPM_TOKEN = \"a\" }": "secret",
	} {
		err := g.build("[build]\n" + file + "\n")
		if err == nil || !strings.Contains(err.Error(), want) || strings.Contains(err.Error(), value) {
			t.Errorf("%s: %v", file, err)
		}
	}
	if g.deploys() != 0 {
		t.Fatal("queued")
	}
	if err := g.build("[build]\nargs = { NODE_ENV = \"production\" }\nsecrets = [\"NPM_TOKEN\"]\n"); err != nil {
		t.Fatal(err)
	}
	req := g.fb.reqs[len(g.fb.reqs)-1]
	if req.BuildArgs["NODE_ENV"] != "production" || !reflect.DeepEqual(req.BuildSecrets, []build.BuildSecret{{Name: "NPM_TOKEN", Value: value}}) {
		t.Fatalf("%+v", req.BuildArgs)
	}
}

// What a Railpack build cannot take is refused in the file as in the panel.
func TestRailpackRefusesTheFilesDockerfileSettings(t *testing.T) {
	g := newGitRig(t)
	mustExec(t, g.st, `UPDATE git_sources SET method = 'railpack'`)
	for file, want := range map[string]string{
		"dockerfile = \"docker/Dockerfile\"": "build.dockerfile: a Railpack build uses no Dockerfile: leave it out",
		"args = { NODE_ENV = \"x\" }":        "build.args",
	} {
		if err := g.build("[build]\n" + file + "\n"); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: %v", file, err)
		}
	}
	if g.deploys() != 0 {
		t.Fatal("queued")
	}
}

func TestASwitchChangedWhileQueuingIsNoticed(t *testing.T) {
	on, moved := "", "ops/app.toml"
	was := frozen{git: true, configPath: &on}
	for name, now := range map[string]frozen{"switched off": {git: true}, "another path": {git: true, configPath: &moved}} {
		if was.equal(now.comparable(was), false) {
			t.Error(name)
		}
	}
	// A source that went is left to the rules of a change of program.
	if !was.equal(frozen{}.comparable(was), false) {
		t.Error("a source that went")
	}
}

// A push must not hold a job worker: the panel's times are the ceiling (security S1).
func TestTheFilesTimesOnlyGoDown(t *testing.T) {
	read := func(text string) appconfig.File {
		t.Helper()
		f, err := appconfig.Read([]byte("version = 1\n"+text), appconfig.Options{})
		if err != nil {
			t.Fatal(err)
		}
		return f
	}
	hour := read("[health]\ntimeout = \"600s\"\n[deploy]\nbefore = { command = [\"a\"], timeout = \"1h\" }\nafter = { command = [\"b\"], timeout = \"1h\" }\n")
	s := panelSnap() // health 60 s, a before of 60 s, no after
	if err := overlayFile(&s, hour, false, false); err != nil {
		t.Fatal(err)
	}
	if s.Health.TimeoutS != 60 || s.Before.TimeoutS != 60 || s.After.TimeoutS != DefaultCommandTimeoutS {
		t.Fatalf("%+v %+v %+v", s.Health, s.Before, s.After)
	}
	want := []LoweredOut{{"health.timeout", 600, 60}, {"deploy.before", 3600, 60}, {"deploy.after", 3600, 600}}
	if got := lowered(hour, s); !slices.Equal(got, want) {
		t.Fatalf("%+v", got)
	}
	// A longer time of the panel lets the file have it.
	s = panelSnap()
	s.Health.TimeoutS, s.Before.TimeoutS = 600, 3600
	if err := overlayFile(&s, hour, false, false); err != nil || s.Health.TimeoutS != 600 || s.Before.TimeoutS != 3600 {
		t.Fatalf("%v %+v %+v", err, s.Health, s.Before)
	}
}

func TestAReferenceOfTheFileIsNamedByItsArgumentOnly(t *testing.T) {
	g := newGitRig(t)
	for _, text := range []string{
		"[app]\ncommand = [\"run\", \"$(hunter2_value)\"]\n",
		"[app]\ncommand = [\"run\", \"$(hunter2-value)\"]\n",
	} {
		err := g.build(text)
		if err == nil || !strings.Contains(err.Error(), "argument 2") || strings.Contains(err.Error(), "hunter2") {
			t.Errorf("%v", err)
		}
	}
	// A variable of [env] counts.
	if err := g.build("[app]\ncommand = [\"run\", \"$(WORD)\"]\n[env]\nWORD = \"x\"\n"); err != nil {
		t.Fatal(err)
	}
}

func TestAFileSwitchedOffStaysOff(t *testing.T) {
	g := newGitRig(t)
	again := func() ConfigFileOut {
		t.Helper()
		must[ServiceChangeOut](g.svcRig, "services.set_source", m{"service": "p/web", "image_ref": "nginx:1"})
		must[ServiceChangeOut](g.svcRig, "services.set_git_source", m{"service": "p/web", "git": m{"repo_url": "https://github.com/example/app", "branch": "main"}})
		return must[ConfigFileOut](g.svcRig, "services.config_file", m{"service": "p/web"})
	}
	if o := again(); !o.Enabled {
		t.Fatalf("was on: %+v", o)
	}
	must[ConfigFileOut](g.svcRig, "services.set_config_file", m{"service": "p/web", "enabled": false})
	if o := again(); o.Enabled {
		t.Fatalf("was off: %+v", o)
	}
	// And stays off through a second round, until someone switches it on.
	if o := again(); o.Enabled {
		t.Fatalf("still off: %+v", o)
	}
}

func TestTheAuditRowSaysOnOffAndThePath(t *testing.T) {
	g := newGitRig(t)
	for _, in := range []m{{"enabled": true, "path": "ops/app.toml"}, {"enabled": false}} {
		in["service"] = "p/web"
		must[ConfigFileOut](g.svcRig, "services.set_config_file", in)
	}
	var on, off int
	if err := g.st.R.QueryRow(`SELECT count(*) FILTER (WHERE target = 'p/web on ops/app.toml'), count(*) FILTER (WHERE target = 'p/web off')
		FROM audit_log WHERE action = 'services.set_config_file'`).Scan(&on, &off); err != nil || on == 0 || off == 0 {
		t.Fatalf("%v on %d off %d", err, on, off)
	}
}

// Saving a value that the live version's file decides says so, to every client (accessibility M1).
func TestSavingWhatTheFileDecidesSaysSo(t *testing.T) {
	g := newGitRig(t)
	mustExec(t, g.st, `UPDATE services SET memory_mb = 512`)
	if err := g.build("[app]\nport = 3000\nmemory = \"256MB\"\n"); err != nil {
		t.Fatal(err)
	}
	goLive(t, g.svcRig, "web", 1)
	notice := func(action string, in m) string {
		t.Helper()
		in["service"] = "p/web"
		return must[ServiceChangeOut](g.svcRig, action, in).Notice
	}
	got := notice("services.update", m{"container_port": 9000})
	if !strings.Contains(got, "serverdock.toml sets app.port and wins") || !strings.Contains(got, "in serverdock.toml in the repository and build again") ||
		strings.Contains(got, "Deploy to apply") || strings.Contains(got, "other changes") {
		t.Errorf("port: %q", got)
	}
	if got = notice("services.update", m{"container_port": 9001, "drain_s": 20}); !strings.Contains(got, "app.port") || !strings.Contains(got, "other changes apply at the next deploy") {
		t.Errorf("port and drain: %q", got)
	}
	// What the file does not name applies as before.
	if got = notice("services.update", m{"drain_s": 30}); got != "Saved. Deploy to apply." {
		t.Errorf("drain: %q", got)
	}
	// Switched off, the next build uses what is saved.
	must[ConfigFileOut](g.svcRig, "services.set_config_file", m{"service": "p/web", "enabled": false})
	if got = notice("services.update", m{"container_port": 9002}); got != "Saved. Deploy to apply." {
		t.Errorf("switched off: %q", got)
	}
	o := must[ConfigFileOut](g.svcRig, "services.config_file", m{"service": "p/web"})
	if o.Values["app.port"] != "3000" || o.Values["app.memory"] != "256 MB" || len(o.Values) != 2 {
		t.Errorf("%v", o.Values)
	}
}

// Copies, limits and times take the smaller number: a lower one saved applies, a higher one
// or none does not.
func TestOnlyANumberAboveTheFilesIsOverridden(t *testing.T) {
	f, err := appconfig.Read([]byte("version = 1\n[app]\nmemory = \"256MB\"\n[deploy]\nbefore = { command = [\"a\"] }\n"), appconfig.Options{})
	if err != nil {
		t.Fatal(err)
	}
	up := func(n int) savedSetting { return savedSetting{value: strconv.Itoa(n), ceiling: true, number: n} }
	before := savedSettings{"app.memory": up(512), "deploy.before": {value: "x"}, "deploy.before/timeout": up(600)}
	for name, tc := range map[string]struct {
		key  string
		now  savedSetting
		wins []string
	}{
		"lower":           {"app.memory", up(128), nil},
		"higher":          {"app.memory", up(1024), []string{"app.memory"}},
		"no limit":        {"app.memory", up(0), []string{"app.memory"}},
		"another command": {"deploy.before", savedSetting{value: "y"}, []string{"deploy.before"}},
		"a shorter time":  {"deploy.before/timeout", up(60), nil},
		"a longer time":   {"deploy.before/timeout", up(900), []string{"deploy.before"}},
		"a key not named": {"app.cpus", up(2000), nil},
	} {
		after := maps.Clone(before)
		after[tc.key] = tc.now
		if wins, _ := overridden(f, before, after); !slices.Equal(wins, tc.wins) {
			t.Errorf("%s: %v", name, wins)
		}
	}
}

// A data switch starts what a redeploy would: the file of the live version over the panel's
// settings, or nothing of it when the file is switched off (systems MUST).
func TestADataSwitchStartsWhatARedeployDoes(t *testing.T) {
	g := newGitRig(t)
	mustExec(t, g.st, `INSERT INTO service_volumes(service_id, kind, name, target, read_only, created_at) SELECT id, 'volume', 'data', '/data', 0, 'x' FROM services`)
	if err := g.build("[app]\nport = 3000\ncommand = [\"serve\"]\nmemory = \"128MB\"\n[env]\nLOG_LEVEL = \"info\"\n"); err != nil {
		t.Fatal(err)
	}
	goLive(t, g.svcRig, "web", 1)
	var id int64
	if err := g.st.R.QueryRow(`SELECT id FROM services WHERE name = 'web'`).Scan(&id); err != nil {
		t.Fatal(err)
	}
	f, err := loadFrozen(context.Background(), g.st.R, id)
	if err != nil || len(f.mounts) != 1 {
		t.Fatalf("%v %+v", err, f.mounts)
	}
	switched := func() Snapshot {
		t.Helper()
		raw, _, err := SwitchSnapshot(context.Background(), g.st, g.box, id, DataSwitch{Reason: SwitchRestore, Volume: f.mounts[0].Source, FromPart: "", ToPart: "0a1b2c3d"})
		if err != nil {
			t.Fatal(err)
		}
		s, err := ParseSnapshot(string(raw))
		if err != nil {
			t.Fatal(err)
		}
		return s
	}
	if s := switched(); !slices.Equal(s.Command, []string{"serve"}) || s.MemoryMB != 128 || s.ContainerPort != 3000 || s.ConfigFileID == 0 {
		t.Errorf("file on: %+v", s)
	}
	must[ConfigFileOut](g.svcRig, "services.set_config_file", m{"service": "p/web", "enabled": false})
	if s := switched(); len(s.Command) != 0 || s.MemoryMB != 0 || s.ContainerPort != 80 || s.ConfigFileID != 0 {
		t.Errorf("file off: %+v", s)
	}
}

// The card says when a typed path had no file.
func TestATypedPathWithNoFileIsSaid(t *testing.T) {
	g := newGitRig(t)
	set := func(path string) {
		must[ConfigFileOut](g.svcRig, "services.set_config_file", m{"service": "p/web", "enabled": true, "path": path})
	}
	missing := func() bool {
		return must[ConfigFileOut](g.svcRig, "services.config_file", m{"service": "p/web"}).Missing
	}
	set("ops/app.toml")
	if missing() {
		t.Fatal("no build yet")
	}
	mustExec(t, g.st, `INSERT INTO builds (service_id, number, status, trigger, ref, actor_kind, actor_id, created_at) SELECT id, 1, 'succeeded', 'user', 'main', 'user', '1', '2999-01-01T00:00:00Z' FROM services`)
	if !missing() {
		t.Error("the build found none")
	}
	set("")
	if missing() {
		t.Error("the default path may well be absent")
	}
}

// An app whose port is named only by its file can be exposed once that version is live.
func TestAPortOnlyInTheFileCanBeExposed(t *testing.T) {
	g := newGitRig(t)
	mustExec(t, g.st, `UPDATE services SET container_port = NULL, health_kind = 'running'`)
	open := m{"service": "p/web", "public_port": 8081}
	if _, err := callAs[ServiceChangeOut](g.svcRig, adminTok, "services.set_public_port", open); err == nil || !strings.Contains(err.Error(), "no container port") {
		t.Fatalf("with no version: %v", err)
	}
	if err := g.build("[app]\nport = 3000\n"); err != nil {
		t.Fatal(err)
	}
	goLive(t, g.svcRig, "web", 1)
	if _, err := callAs[ServiceChangeOut](g.svcRig, adminTok, "services.set_public_port", open); err != nil {
		t.Fatal(err)
	}
}

// While a domain or a public port sends visitors to an app, no version without a port is
// queued: a build ends before it builds, and a rollback or promotion is refused.
func TestAnExposedAppKeepsAPort(t *testing.T) {
	g := newGitRig(t)
	g.createGit("prod", nil)
	mustExec(t, g.st, `UPDATE services SET container_port = NULL, health_kind = 'running'`)
	expose := func(name string) {
		mustExec(t, g.st, `INSERT INTO domains(name, kind, service_id, cert_source, created_at) SELECT ?1 || '.example.com', 'app', id, 'acme', 'x' FROM services WHERE name = ?1`, name)
	}
	refused := func(what string, err error) {
		t.Helper()
		if err == nil || !strings.Contains(err.Error(), "this version names no port") {
			t.Errorf("%s: %v", what, err)
		}
	}
	// #1 names no port (a worker so far); it can be promoted only to an app with no exposure.
	if err := g.build("[env]\nA = \"1\"\n"); err != nil {
		t.Fatal(err)
	}
	goLive(t, g.svcRig, "web", 1)
	expose("prod")
	_, err := callAs[PromoteOut](g.svcRig, adminTok, "services.promote", m{"from": "p/web", "to": "p/prod", "deploy": 1, "ack_other_image": true})
	refused("promote", err)
	// #2 names one and is exposed.
	if err := g.build("[app]\nport = 3000\n"); err != nil {
		t.Fatal(err)
	}
	goLive(t, g.svcRig, "web", 2)
	expose("web")
	built := len(g.fb.reqs)
	refused("a file without the port", g.build("[env]\nA = \"2\"\n"))
	refused("no file", g.build(""))
	_, err = callAs[DeployOut](g.svcRig, adminTok, "services.rollback", m{"service": "p/web", "to": 1})
	refused("rollback", err)

	// The file switched off: the service's own settings count, and they name no port.
	must[ConfigFileOut](g.svcRig, "services.set_config_file", m{"service": "p/web", "enabled": false})
	_, err = callAs[DeployOut](g.svcRig, adminTok, "services.redeploy", m{"service": "p/web"})
	refused("redeploy", err)
	refused("a build with the file switched off", g.build(""))
	if n := len(g.fb.reqs) - built; n != 0 {
		t.Errorf("%d builds were built before their refusal", n)
	}

	// With a port of its own, and without exposure, nothing changes.
	mustExec(t, g.st, `UPDATE services SET container_port = 8080 WHERE name = 'web'`)
	if err := g.build(""); err != nil {
		t.Errorf("a saved port: %v", err)
	}
	mustExec(t, g.st, `DELETE FROM domains`)
	mustExec(t, g.st, `UPDATE services SET container_port = NULL`)
	mustExec(t, g.st, `UPDATE jobs SET state = 'succeeded' WHERE state = 'queued'`)
	if err := g.build(""); err != nil {
		t.Errorf("a worker: %v", err)
	}
	mustExec(t, g.st, `UPDATE services SET public_port = 8081 WHERE name = 'web'`)
	var id int64
	if err := g.st.R.QueryRow(`SELECT id FROM services WHERE name = 'web'`).Scan(&id); err != nil {
		t.Fatal(err)
	}
	if err := portNeeded(context.Background(), g.st.R, id, Snapshot{Static: &StaticSpec{Dir: "dist"}}); err != nil {
		t.Errorf("a static site: %v", err)
	}
	refused("a public port", portNeeded(context.Background(), g.st.R, id, Snapshot{}))
}

// A domain added while a portless deploy waits: the run refuses it and the old version serves.
func TestADomainAddedBeforeThePortlessDeployRuns(t *testing.T) {
	g := newRRig(t)
	svc := g.service("late")
	g.start(true)
	d, job := g.deploy(svc, func(s *Snapshot) { s.ContainerPort, s.Health = 0, SnapHealth{Kind: "running", TimeoutS: 5, Passes: 1} })
	mustExec(t, g.st, `UPDATE services SET container_port = NULL, health_kind = 'running' WHERE id = ?`, svc)
	mustExec(t, g.st, `INSERT INTO domains(name, kind, service_id, cert_source, created_at) VALUES ('late.example.com', 'app', ?, 'acme', 'x')`, svc)
	g.sched.OpenGate()
	g.wait(job)
	var status, code, reason string
	if err := g.st.R.QueryRow(`SELECT status, reason_code, reason FROM deploys WHERE id = ?`, d).Scan(&status, &code, &reason); err != nil {
		t.Fatal(err)
	}
	if status != StatusFailed || code != CodePolicy || !strings.Contains(reason, "this version names no port") {
		t.Fatalf("%s %s %q", status, code, reason)
	}
}

// The routes send to the saved port when a version names none, so such a version is as good
// as any while a port is saved.
func TestASavedPortServesAPortlessVersion(t *testing.T) {
	g := newGitRig(t)
	mustExec(t, g.st, `UPDATE services SET container_port = NULL, health_kind = 'running'`)
	if err := g.build(""); err != nil {
		t.Fatal(err)
	}
	goLive(t, g.svcRig, "web", 1)
	mustExec(t, g.st, `UPDATE services SET container_port = 8080`)
	mustExec(t, g.st, `INSERT INTO domains(name, kind, service_id, cert_source, created_at) SELECT 'w.example.com', 'app', id, 'acme', 'x' FROM services`)
	if _, err := callAs[DeployOut](g.svcRig, adminTok, "services.redeploy", m{"service": "p/web"}); err != nil {
		t.Fatalf("redeploy: %v", err)
	}
	goLive(t, g.svcRig, "web", 2)
	if _, err := callAs[DeployOut](g.svcRig, adminTok, "services.rollback", m{"service": "p/web", "to": 1}); err != nil {
		t.Fatalf("rollback: %v", err)
	}
}

// A domain added while a portless version is checked: the switch refuses it.
func TestADomainAddedDuringTheHealthCheckStopsTheSwitch(t *testing.T) {
	g := newRRig(t)
	svc := g.service("late")
	mustExec(t, g.st, `UPDATE services SET container_port = NULL, health_kind = 'running' WHERE id = ?`, svc)
	worker := func(s *Snapshot) {
		s.ContainerPort, s.Health = 0, SnapHealth{Kind: "running", TimeoutS: 5, Passes: 1}
	}
	g.start(false)
	first, job := g.deploy(svc, worker)
	g.wait(job)
	mustExec(t, g.st, fmt.Sprintf(`CREATE TRIGGER late_domain AFTER UPDATE OF stage ON deploys WHEN NEW.stage = 'health' BEGIN
		INSERT INTO domains(name, kind, service_id, cert_source, created_at) VALUES ('late.example.com', 'app', %d, 'acme', 'x'); END`, svc))
	second, job := g.deploy(svc, worker)
	g.wait(job)
	var status, code, reason, safe string
	if err := g.st.R.QueryRow(`SELECT status, ifnull(reason_code, ''), ifnull(reason, ''), ifnull(app_safe, '') FROM deploys WHERE id = ?`, second).Scan(&status, &code, &reason, &safe); err != nil {
		t.Fatal(err)
	}
	if status != StatusFailed || code != CodePolicy || !strings.Contains(reason, "this version names no port") || safe != AppSafeYes {
		t.Fatalf("%s %s %q %s", status, code, reason, safe)
	}
	var active int64
	if err := g.st.R.QueryRow(`SELECT active_deploy_id FROM services WHERE id = ?`, svc).Scan(&active); err != nil || active != first {
		t.Fatalf("live: %d %v, want %d", active, err, first)
	}
}
