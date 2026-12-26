package deploy

// Where the panel and serverdock.toml meet (plan 0044, code review of track A).

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/actions"
	"github.com/Docker-Hunterpedia/serverdock/internal/appconfig"
	"github.com/Docker-Hunterpedia/serverdock/internal/policy"
)

func (g gitRig) serviceID(name string) (id int64) {
	g.t.Helper()
	if err := g.st.R.QueryRow(`SELECT id FROM services WHERE name = ?`, name).Scan(&id); err != nil {
		g.t.Fatal(err)
	}
	return id
}

// live builds file and makes the result the version that serves.
func (g gitRig) live(file string) int {
	g.t.Helper()
	if err := g.build(file); err != nil {
		g.t.Fatal(err)
	}
	n := g.deploys()
	goLive(g.t, g.svcRig, "web", n)
	return n
}

func (g gitRig) call(a actions.Actor, action string, in m) error {
	g.t.Helper()
	_, err := callAs[any](g.svcRig, a, action, in)
	return err
}

func TestCronJobsGetTheFilesVariables(t *testing.T) {
	g := newGitRig(t)
	g.live("[env]\nFROM_FILE = \"yes\"\n")
	c := NewCron(CronConfig{Runner: &Runner{cfg: RunnerConfig{DB: g.st, Box: g.box}}})
	s, _, skip, err := c.spec(context.Background(), cronJob{service: g.serviceID("web"), id: 1, command: []string{"work"}})
	if err != nil || skip != "" {
		t.Fatal(skip, err)
	}
	if !slices.ContainsFunc(s.In.Env, func(v policy.EnvVar) bool { return v.Name == "FROM_FILE" && v.Value == "yes" }) {
		t.Fatalf("%+v", s.In.Env)
	}
}

func TestTheFileOfAKeptDeployStays(t *testing.T) {
	g := newGitRig(t)
	g.live("[app]\nport = 3000\n")
	// Only the deploy names it: the build's row is gone, as old ones go.
	mustExec(t, g.st, `DELETE FROM builds`)
	if err := g.build("[app]\nport = 3001\n"); err != nil {
		t.Fatal(err)
	}
	id := snapOf(t, g.st.R, "web", 1).ConfigFileID
	if _, err := openConfig(context.Background(), g.st.R, g.box, g.serviceID("web"), id); err != nil {
		t.Fatal(err)
	}
}

func TestTheSwitchIsSavedAndGated(t *testing.T) {
	g := newGitRig(t)
	set := func(a actions.Actor, on bool) error {
		return g.call(a, "services.set_config_file", m{"service": "p/web", "enabled": on, "path": ""})
	}
	mustExec(t, g.st, `INSERT INTO service_volumes(service_id, kind, host_path, target, read_only, created_at) VALUES (?, 'bind', '/srv/x', '/x', 0, 'x')`, g.serviceID("web"))
	var denied *actions.DeniedError
	if err := set(adminTok, false); !errors.As(err, &denied) {
		t.Fatalf("a token beside a bind mount: %v", err)
	}
	if n := countRows(t, g.st, "git_sources WHERE config_path IS NULL"); n != 0 {
		t.Fatal("switched")
	}
	mustExec(t, g.st, `DELETE FROM service_volumes`)
	if err := set(adminTok, false); err != nil {
		t.Fatal(err)
	}
	out, err := callAs[ConfigFileOut](g.svcRig, adminTok, "services.config_file", m{"service": "p/web"})
	if err != nil || out.Enabled || countRows(t, g.st, "git_sources WHERE config_path IS NULL") != 1 {
		t.Fatalf("%v %+v", err, out)
	}
	// Another Git source leaves it off.
	if err := g.call(adminActor(), "services.set_git_source", m{"service": "p/web", "git": m{"repo_url": "https://github.com/acme/other.git", "branch": "main"}}); err != nil {
		t.Fatal(err)
	}
	if countRows(t, g.st, "git_sources WHERE config_path IS NULL AND repo_url LIKE '%other%'") != 1 {
		t.Fatal("a change of the source switched the file on again")
	}
}

func TestTheSwitchAsksTheAccessGate(t *testing.T) {
	g := newGitRig(t)
	// The mark of an access that was removed and is not confirmed closed: open, for the gate.
	mustExec(t, g.st, `INSERT INTO meta(key, value) VALUES (?, '9000')`, closingKey(g.serviceID("web")))
	set := func(a actions.Actor) error {
		return g.call(a, "services.set_config_file", m{"service": "p/web", "enabled": false, "path": ""})
	}
	for name, c := range map[string]struct {
		who  actions.Actor
		code string
	}{
		"an admin's token":        {adminTok, ""},
		"a member":                {actions.UserActor("1", actions.RoleMember, actions.ScopeAdmin, time.Now().Add(time.Hour)), ""},
		"an admin without a code": {actions.UserActor("1", actions.RoleAdmin, actions.ScopeAdmin, time.Time{}), "mfa_required"},
	} {
		var denied *actions.DeniedError
		if err := set(c.who); !errors.As(err, &denied) || c.code != "" && denied.Code != c.code {
			t.Errorf("%s: %v", name, err)
		}
	}
	if n := countRows(t, g.st, "git_sources WHERE config_path IS NULL"); n != 0 {
		t.Fatal("switched")
	}
	if err := set(adminActor()); err != nil {
		t.Fatal(err)
	}
}

func TestSwitchedOffTakesBackThePanelsSettings(t *testing.T) {
	g := newGitRig(t)
	text := "[app]\nstrategy = \"stop_first\"\ndrain = \"17s\"\nstop_grace = \"40s\"\n[health]\npath = \"/up\"\ntimeout = \"20s\"\npasses = 4\n"
	g.live(text)
	g.live(text)
	file := snapOf(t, g.st.R, "web", 1)
	mustExec(t, g.st, `UPDATE git_sources SET config_path = NULL`)
	// A rollback takes the strategy setting of its target, which here was the file's.
	for _, call := range []struct {
		action string
		in     m
	}{{"services.redeploy", m{"service": "p/web"}}, {"services.rollback", m{"service": "p/web", "to": 1}}} {
		if err := g.call(adminTok, call.action, call.in); err != nil {
			t.Fatal(call.action, err)
		}
		s := snapOf(t, g.st.R, "web", g.deploys())
		if s.Health.Path == "/up" || s.Health.TimeoutS == 20 || s.Health.Passes == 4 || s.DrainS == 17 || s.StopGraceS == 40 || s.Strategy == file.Strategy {
			t.Fatalf("%s: %+v", call.action, s)
		}
		mustExec(t, g.st, `UPDATE jobs SET state = 'succeeded' WHERE state = 'queued'`)
	}
}

func TestARollbackToAPortForwardedSince(t *testing.T) {
	g := newGitRig(t)
	g.live("[app]\nport = 5432\n")
	g.live("[app]\nport = 3000\n")
	mustExec(t, g.st, `UPDATE services SET public_port = 8081`)
	mustExec(t, g.st, `INSERT INTO port_forwards(service_id, proto, public_port, container_port, mode, allow_json, created_at, updated_at)
		SELECT id, 'tcp', 9000, 5432, 'plain', '["203.0.113.0/24"]', 1, 1 FROM services`)
	if err := g.call(adminTok, "services.rollback", m{"service": "p/web", "to": 1}); !errors.Is(err, actions.ErrConflict) || !strings.Contains(err.Error(), "forwarded") {
		t.Fatalf("%v", err)
	}
	if g.deploys() != 2 {
		t.Fatal("queued")
	}
}

// A version built from Git takes nothing from a file once the service has no Git source.
func TestAGitVersionOfAServiceWithoutASource(t *testing.T) {
	g := newGitRig(t)
	g.live("[app]\nport = 3000\n")
	must[ServiceChangeOut](g.svcRig, "services.create", m{"project": "p", "name": "two", "image_ref": "nginx:1", "container_port": 80})
	if err := g.call(adminTok, "services.promote", m{"from": "p/web", "to": "p/two", "deploy": 1, "ack_other_image": true}); err != nil {
		t.Fatal(err)
	}
	if s := snapOf(t, g.st.R, "two", 1); s.ConfigFileID != 0 || s.ContainerPort != 80 {
		t.Fatalf("promoted %+v", s)
	}
	mustExec(t, g.st, `UPDATE jobs SET state = 'succeeded' WHERE state = 'queued'`)
	mustExec(t, g.st, `DELETE FROM git_sources`)
	if err := g.call(adminTok, "services.redeploy", m{"service": "p/web"}); err != nil {
		t.Fatal(err)
	}
	var raw string
	if err := g.st.R.QueryRow(`SELECT snapshot_json FROM deploys WHERE service_id = ? ORDER BY id DESC LIMIT 1`, g.serviceID("web")).Scan(&raw); err != nil {
		t.Fatal(err)
	}
	if s, err := ParseSnapshot(raw); err != nil || s.ConfigFileID != 0 || s.ContainerPort != 80 {
		t.Fatalf("redeployed %v %+v", err, s)
	}
}

// Old build rows are removed, and then the image alone cannot say that it came from Git:
// the source of the promotion does.
func TestAPromotionAfterTheBuildRowsWent(t *testing.T) {
	g := newGitRig(t)
	g.live("[app]\nport = 3000\n")
	must[ServiceChangeOut](g.svcRig, "services.create", m{"project": "p", "name": "two", "image_ref": "nginx:1", "container_port": 80})
	mustExec(t, g.st, `DELETE FROM builds`)
	if err := g.call(adminTok, "services.promote", m{"from": "p/web", "to": "p/two", "deploy": 1, "ack_other_image": true}); err != nil {
		t.Fatal(err)
	}
	if s := snapOf(t, g.st.R, "two", 1); s.ConfigFileID != 0 || s.ContainerPort != 80 {
		t.Fatalf("%+v", s)
	}
}

func TestTheVariablesTogether(t *testing.T) {
	g := newGitRig(t)
	var vars []envDocVar
	for i := range 60 {
		vars = append(vars, envDocVar{Name: "PANEL_" + strconv.Itoa(i), Value: "1"})
	}
	g.env(vars...)
	file := "[env]\n"
	for i := range 41 {
		file += "FILE_" + strconv.Itoa(i) + " = \"1\"\n"
	}
	if err := g.build(file); err == nil || !strings.Contains(err.Error(), "together are more than") {
		t.Fatalf("%v", err)
	}
}

// The live version has no file, so the saved port is not to be compared either: the port of
// the target is the file's.
func TestAWriteTokenRollbackFromAVersionWithoutAFile(t *testing.T) {
	g := newGitRig(t)
	g.live("[app]\nport = 3000\n")
	g.live("")
	mustExec(t, g.st, `UPDATE services SET public_port = 8081, container_port = 3000`)
	var denied *actions.DeniedError
	if err := g.call(rigWrite, "services.rollback", m{"service": "p/web", "to": 1}); !errors.As(err, &denied) || !strings.Contains(denied.Reason, "container port") {
		t.Fatalf("%v", err)
	}
}

// What the panel is told came from the file, with real data: deploys.get and
// services.config_file say the same.
func TestWhatAVersionTookFromItsFile(t *testing.T) {
	g := newGitRig(t)
	RegisterDeployReadActions(g.reg, DeployReadDeps{DB: g.st, Box: g.box})
	mustExec(t, g.st, `UPDATE services SET memory_mb = 128`)
	mustExec(t, g.st, `INSERT INTO service_volumes(service_id, kind, name, target, read_only, created_at) VALUES (?, 'volume', 'data', '/d', 0, 'x')`, g.serviceID("web"))
	g.env(envDocVar{Name: "LOG_LEVEL", Value: "debug"})
	mustExec(t, g.st, `UPDATE services SET processes_json = '[{"name":"worker","command":["w"],"replicas":1,"health":{"kind":"running","timeout_s":60,"passes":1}}]'`)
	file := "[app]\nport = 3000\nmemory = \"1GB\"\nstrategy = \"blue_green\"\n[env]\nLOG_LEVEL = \"info\"\nEXTRA = \"1\"\n[processes.worker]\nreplicas = 1\n[deploy]\nbefore = { command = [\"migrate\"] }\n"
	g.live(file)
	check := func(number int, used []string, unused map[string]string) {
		t.Helper()
		d, err := callAs[DeploysGetOut](g.svcRig, adminTok, "deploys.get", m{"service": "p/web", "number": number})
		if err != nil || d.FromFile == nil || d.FromFile.Lost {
			t.Fatalf("%v %+v", err, d.FromFile)
		}
		c, err := callAs[ConfigFileOut](g.svcRig, adminTok, "services.config_file", m{"service": "p/web"})
		if err != nil || c.Live == nil {
			t.Fatalf("%v %+v", err, c)
		}
		for _, f := range []*FromFileOut{d.FromFile, c.Live} {
			if !slices.Equal(f.Keys, used) || len(f.NotUsed) != len(unused) {
				t.Fatalf("%d: %v %+v", number, f.Keys, f.NotUsed)
			}
			for _, n := range f.NotUsed {
				if unused[n.Key] == "" || !strings.Contains(n.Reason, unused[n.Key]) {
					t.Fatalf("%d: %+v", number, n)
				}
			}
			if !slices.Contains(f.Lowered, LoweredOut{Key: "app.memory", File: 1024, Used: 128}) {
				t.Fatalf("%d: %+v", number, f.Lowered)
			}
		}
	}
	check(1, []string{"app.port", "app.memory", "processes.worker.replicas", "deploy.before", "env.EXTRA"},
		map[string]string{"app.strategy": "volume", "env.LOG_LEVEL": "panel wins"})
	// A rollback, after the worker went from the panel.
	g.live(file)
	mustExec(t, g.st, `UPDATE services SET processes_json = NULL`)
	if err := g.call(adminTok, "services.rollback", m{"service": "p/web", "to": 1}); err != nil {
		t.Fatal(err)
	}
	goLive(t, g.svcRig, "web", 3)
	check(3, []string{"app.port", "app.memory", "env.EXTRA"},
		map[string]string{"app.strategy": "volume", "env.LOG_LEVEL": "panel wins", "deploy.before": "rollback", "processes.worker.replicas": "Processes card"})
}

// A stored file is not judged again for what looks like a secret: a later ServerDock that
// knows more shapes must still start the versions that run today.
func TestAStoredFileThatOnlyTheNewFileCheckRefuses(t *testing.T) {
	g := newGitRig(t)
	g.live("[app]\nport = 3000\n")
	data := []byte("version = 1\n[env]\nADDRESS = \"postgres://u:" + "made-up@db/x\"\n")
	if _, err := appconfig.Read(data, appconfig.Options{}); err == nil {
		t.Fatal("a new file with this is accepted")
	}
	if err := g.build(strings.TrimPrefix(string(data), "version = 1\n")); err == nil || !strings.Contains(err.Error(), "secret") {
		t.Fatalf("%v", err)
	}
	sum := fmt.Sprintf("%x", sha256.Sum256(data))
	sealed, err := g.box.Seal(configAAD(g.serviceID("web"), sum), data)
	if err != nil {
		t.Fatal(err)
	}
	mustExec(t, g.st, `UPDATE service_config_files SET sha256 = ?, body = ?`, sum, sealed)
	if err := g.call(adminTok, "services.redeploy", m{"service": "p/web"}); err != nil {
		t.Fatal(err)
	}
	if out, err := callAs[ConfigFileOut](g.svcRig, adminTok, "services.config_file", m{"service": "p/web"}); err != nil || out.Live == nil || out.Live.Lost {
		t.Fatalf("%v %+v", err, out.Live)
	}
}
