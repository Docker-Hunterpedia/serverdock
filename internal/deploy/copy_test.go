package deploy

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/actions"
	"github.com/Docker-Hunterpedia/serverdock/internal/agent/dockerapi"
)

// copyIt is moves.copy as a signed-in admin, with the tick unless in says otherwise.
// copyPlan is the plan value that moves.plan answers for in; empty when it refuses.
func (m *moveRig) copyPlan(in CopyIn) string {
	raw, err := json.Marshal(in.move())
	if err != nil {
		m.t.Fatal(err)
	}
	res, err := m.reg.Invoke(context.Background(), adminActor(), "moves.plan", raw, actions.Options{})
	if err != nil {
		return ""
	}
	return res.Out.(MovePlanOut).Plan
}

func (m *moveRig) copyIt(who actions.Actor, in CopyIn) (MoveOut, error) {
	if in.Plan == "" {
		in.Plan = m.copyPlan(in)
	}
	raw, err := json.Marshal(in)
	if err != nil {
		return MoveOut{}, err
	}
	res, err := m.reg.Invoke(context.Background(), who, "moves.copy", raw, actions.Options{})
	if err != nil {
		return MoveOut{}, err
	}
	return res.Out.(MoveOut), nil
}

var theCopy = CopyIn{Service: "p/web", Server: "web2", Accept: []string{tickTwice, tickLive}}

// Until a copy has a transfer of its own it is refused: a move's would stop the original.
func TestCopyIsNotBuiltWithoutItsTransfer(t *testing.T) {
	m := newMoveRig(t)
	m.runner.cfg.Hooks.Copies = false
	if _, err := m.copyIt(adminActor(), theCopy); err == nil || !strings.Contains(err.Error(), "not built yet") {
		t.Fatal(err)
	}
	var n int
	if err := m.st.R.QueryRow(`SELECT count(*) FROM app_moves`).Scan(&n); err != nil || n != 0 {
		t.Fatal(n, err)
	}
}

// The plan of a copy: nothing is stopped, what the original keeps is named, running twice
// needs a tick, and what only a move would break does not block it.
func TestCopyPlan(t *testing.T) {
	m := newMoveRig(t)
	m.runner.cfg.Hooks.Copies = false
	if m.plan(t).CanCopy {
		t.Fatal("a copy is offered without its transfer")
	}
	m.runner.cfg.Hooks.Copies = true
	defer func() {
		if !m.plan(t).CanCopy {
			t.Error("a copy is not offered")
		}
	}()
	for _, q := range []string{
		`INSERT INTO domains(name, kind, service_id, created_at) VALUES ('a.example.com', 'app', 1, 'x')`,
		`UPDATE services SET public_port = 9000`,
		`INSERT INTO git_credentials(id, name, host, username, created_at, updated_at) VALUES (7, 'status', 'gitlab.example.com', 'ci', 'x', 'x')`,
		`INSERT INTO git_sources(service_id, kind, repo_url, branch, dockerfile, context_dir, auto_deploy, status_provider, status_credential_id, created_at, updated_at)
			VALUES (1, 'git', 'https://gitlab.example.com/a/b.git', 'main', 'Dockerfile', '.', 1, 'gitlab', 7, 'x', 'x')`,
	} {
		mustExec(t, m.st, q)
	}
	res, err := m.reg.Invoke(context.Background(), adminActor(), "moves.plan", []byte(`{"service":"p/web","server":"web2","mode":"copy"}`), actions.Options{})
	if err != nil {
		t.Fatal(err)
	}
	p := res.Out.(MovePlanOut)
	stays := strings.Join(p.Stays, "; ")
	for _, want := range []string{"a.example.com", "automatic deploys of branch main", "the token status", "job nightly is copied switched off", "public port 9000", "alert routing", "tokens limited"} {
		if !strings.Contains(stays, want) {
			t.Errorf("%q is not said: %s", want, stays)
		}
	}
	if !p.Ready || len(p.Ticks) != 2 || p.Ticks[1].Key != tickTwice || !strings.Contains(p.Ticks[1].Text, "queues") || !strings.Contains(p.Ticks[1].Text, "mail") ||
		!strings.Contains(p.Outage, "keeps running") {
		t.Fatalf("%+v", p)
	}
	// The same app cannot be moved as it is.
	if move := m.plan(t); move.Ready || len(move.Ticks) != 0 {
		t.Fatalf("%+v", move)
	}
}

// Volumes are read while the app runs, so their copy needs a tick of its own; a database's
// files are not copied that way at all.
func TestCopyOfLiveFiles(t *testing.T) {
	m := newMoveRig(t)
	m.runner.cfg.Hooks.Copies = true
	m.ops.noEngines = true
	planned := func() MovePlanOut {
		t.Helper()
		res, err := m.reg.Invoke(context.Background(), adminActor(), "moves.plan", []byte(`{"service":"p/web","server":"web2","mode":"copy"}`), actions.Options{})
		if err != nil {
			t.Fatal(err)
		}
		return res.Out.(MovePlanOut)
	}
	p := planned()
	i := slices.IndexFunc(p.Ticks, func(k MoveTick) bool { return k.Key == tickLive })
	if i < 0 || !strings.Contains(p.Ticks[i].Text, "may not fit together") {
		t.Fatalf("%+v", p.Ticks)
	}
	if _, err := m.copyIt(adminActor(), CopyIn{Service: "p/web", Server: "web2", Accept: []string{tickTwice}}); err == nil || !strings.Contains(err.Error(), tickLive) {
		t.Fatal("without the tick", err)
	}

	// An image that says it is a database gets the stronger sentence.
	mustExec(t, m.st, `UPDATE deploys SET image_id = '`+testImageID+`'`)
	said := func() string {
		p := planned()
		return p.Ticks[slices.IndexFunc(p.Ticks, func(k MoveTick) bool { return k.Key == tickLive })].Text
	}
	m.ops.noEngines = false
	if got := said(); !strings.Contains(got, "looks like MySQL") || !strings.Contains(got, "may not start or may be damaged") {
		t.Fatal(got)
	}
	m.ops.noEngines = true
	if got := said(); strings.Contains(got, "looks like") {
		t.Fatal(got)
	}

	mustExec(t, m.st, `UPDATE service_volumes SET detached_at = 'x'`)
	m.deployed(t)
	if p := planned(); !p.Ready || slices.ContainsFunc(p.Ticks, func(k MoveTick) bool { return k.Key == tickLive }) {
		t.Fatalf("without volumes: %+v", p)
	}

	mustExec(t, m.st, `INSERT INTO databases(service_id, engine, db_name, db_user, keep, created_at) VALUES (1, 'postgres', 'app', 'app', 7, 'x')`)
	m.deployed(t)
	if p := planned(); p.Ready || !strings.Contains(strings.Join(p.Blocks, "; "), "not copied by its files while it runs") {
		t.Fatalf("%+v", p)
	}
	if _, err := m.copyIt(adminActor(), theCopy); err == nil || !strings.Contains(err.Error(), "dump it with its own tools") {
		t.Fatal(err)
	}
	var n int
	if err := m.st.R.QueryRow(`SELECT count(*) FROM app_moves`).Scan(&n); err != nil || n != 0 {
		t.Fatal(n, err)
	}
}

// What the input says is checked, and who may copy.
func TestCopyRefusals(t *testing.T) {
	m := newMoveRig(t)
	m.runner.cfg.Hooks.Copies = true
	for name, who := range map[string]actions.Actor{
		"an admin's token":   actions.TokenActor("3", actions.RoleAdmin, actions.ScopeAdmin),
		"a member's session": actions.UserActor("2", actions.RoleMember, actions.ScopeAdmin, time.Now().Add(time.Hour)),
		"no fresh code":      actions.UserActor("1", actions.RoleAdmin, actions.ScopeAdmin, time.Time{}),
	} {
		if _, err := m.copyIt(who, theCopy); err == nil {
			t.Error(name, "copied")
		}
	}
	if _, err := m.copyIt(adminActor(), CopyIn{Service: "p/web", Server: "web2", Accept: []string{tickLive}}); err == nil || !strings.Contains(err.Error(), tickTwice) {
		t.Error("without the tick", err)
	}
	for name, in := range map[string]MoveIn{
		"an unknown mode":            {Service: "p/web", Server: "web2", Mode: "swap"},
		"a move without the secrets": {Service: "p/web", Server: "web2", Secrets: "names"},
		"a copy that keeps the name": {Service: "p/web", Server: "web2", Mode: "copy", KeepName: true},
		"a copy with a time limit":   {Service: "p/web", Server: "web2", Mode: "copy", MaxMin: 5},
		"unknown secrets":            {Service: "p/web", Server: "web2", Mode: "copy", Secrets: "some"},
	} {
		if in.Validate() == nil {
			t.Error(name, "is valid")
		}
	}
	if _, err := m.reg.Invoke(context.Background(), adminActor(), "moves.move", []byte(`{"service":"p/web","server":"web2","mode":"copy"}`), actions.Options{Confirm: "p/web"}); err == nil {
		t.Error("moves.move made a copy")
	}
	var n int
	if err := m.st.R.QueryRow(`SELECT count(*) FROM app_moves`).Scan(&n); err != nil || n != 0 {
		t.Fatal(n, err)
	}
}

// The rows of a queued copy, and which app may do what: the original goes on as before, the
// copy waits for its job.
func TestCopyRows(t *testing.T) {
	m := newMoveRig(t)
	m.runner.cfg.Hooks.Copies = true
	ctx := context.Background()
	out, err := m.copyIt(adminActor(), theCopy)
	if err != nil {
		t.Fatal(err)
	}
	var newID, job int64
	var mode, state string
	var jobsOn, domains, live int
	if err := m.st.R.QueryRow(`SELECT to_service_id, job_id, mode, state, (SELECT count(*) FROM cron_jobs WHERE service_id = a.to_service_id AND enabled = 1),
			(SELECT count(*) FROM domains WHERE service_id = a.to_service_id), (SELECT count(*) FROM services WHERE id = a.from_service_id AND active_deploy_id = a.from_deploy_id)
		FROM app_moves a WHERE id = ?`, out.Move).Scan(&newID, &job, &mode, &state, &jobsOn, &domains, &live); err != nil {
		t.Fatal(err)
	}
	if mode != "copy" || state != "preparing" || jobsOn != 0 || domains != 0 || live != 1 || out.Service != "p-2/web" {
		t.Fatal(mode, state, jobsOn, domains, live, out.Service)
	}
	for _, s := range []string{"preparing", "running", "failed", "done"} {
		mustExec(t, m.st, `UPDATE app_moves SET state = '`+s+`', stopped_at = NULL`)
		if err := mayRunMove(ctx, m.st.R, m.old, 0); err != nil {
			t.Error(s, "the original:", err)
		}
		if got := mayRunMove(ctx, m.st.R, newID, 0) != nil; got != (s != "done") {
			t.Error(s, "the copy: refused", got)
		}
		open := s == "preparing" || s == "running"
		// What a failed one left behind can only be deleted.
		for ref, refused := range map[string]bool{"p/web": false, "p-2/web": open || s == "failed"} {
			err := m.reg.Guarded(ctx, "services.env_set", map[string]string{"service": ref})
			if (err != nil) != refused {
				t.Error(s, "a change of", ref, err)
			}
		}
	}
	mustExec(t, m.st, `UPDATE app_moves SET state = 'preparing'`)
	if mayRunMove(ctx, m.st.R, newID, job) != nil {
		t.Error("the copy's own job is refused")
	}
	// Nothing else moves or copies the original meanwhile.
	if _, err := m.copyIt(adminActor(), CopyIn{Service: "p/web", Server: "web2", Project: "q", Accept: []string{tickTwice}}); err == nil {
		t.Error("copied twice at once")
	}
	if _, err := m.move(); err == nil {
		t.Error("moved while it is copied")
	}
	// A copy that is done gives its project to the next copy of the same project, not to a move.
	mustExec(t, m.st, `UPDATE app_moves SET state = 'done'`)
	mustExec(t, m.st, `UPDATE jobs SET state = 'succeeded'`)
	var projects []string
	for _, mode := range []string{"copy", "move"} {
		res, err := m.reg.Invoke(ctx, adminActor(), "moves.plan", []byte(`{"service":"p/web","server":"web2","mode":"`+mode+`"}`), actions.Options{})
		if err != nil {
			t.Fatal(err)
		}
		projects = append(projects, res.Out.(MovePlanOut).Project)
	}
	if !slices.Equal(projects, []string{"p-2", "p-3"}) {
		t.Fatal(projects)
	}
}

// Secret variables go along with a copy, or are left out as in a clone; a move takes them.
func TestCopyWithoutSecrets(t *testing.T) {
	for secrets, want := range map[string]int{"": 2, "names": 1} {
		m := newMoveRig(t)
		m.runner.cfg.Hooks.Copies = true
		if err := m.st.WriteTx(context.Background(), func(tx *sql.Tx) error {
			id, err := insertEnvVersion(context.Background(), tx, testBox(t, 1), m.old, 1, []envDocVar{{Name: "A", Value: "1"}, {Name: "B", Value: "2", Secret: true}}, adminActor(), "x")
			if err != nil {
				return err
			}
			_, err = tx.Exec(`UPDATE services SET env_version_id = ? WHERE id = ?`, id, m.old)
			return err
		}); err != nil {
			t.Fatal(err)
		}
		m.deployed(t)
		in := theCopy
		in.Secrets = secrets
		if _, err := m.copyIt(adminActor(), in); err != nil {
			t.Fatal(err)
		}
		var id, version int64
		if err := m.st.R.QueryRow(`SELECT s.id, s.env_version_id FROM app_moves a JOIN services s ON s.id = a.to_service_id`).Scan(&id, &version); err != nil {
			t.Fatal(err)
		}
		_, doc, err := openEnvVersion(context.Background(), m.st.R, testBox(t, 1), id, version)
		if err != nil || len(doc.Vars) != want {
			t.Fatal(secrets, len(doc.Vars), err)
		}
	}
}

// While a copy waits or runs, the original and its project are refused nothing, whatever the
// action: only the new app waits. A new action is held to this too.
func TestCopyNeverRefusesTheOriginal(t *testing.T) {
	ctx := context.Background()
	m := newMoveRig(t)
	m.runner.cfg.Hooks.Copies = true
	if _, err := m.copyIt(adminActor(), theCopy); err != nil {
		t.Fatal(err)
	}
	d := &svcDeps{ServiceDeps: ServiceDeps{DB: m.st}}
	for _, state := range []string{"preparing", "running"} {
		mustExec(t, m.st, `UPDATE app_moves SET state = '`+state+`'`)
		waiting := 0
		for _, a := range m.reg.List() {
			if a.Risk == actions.RiskRead {
				continue
			}
			for _, in := range []map[string]any{{"service": "p/web"}, {"project": "p"}} {
				if err := d.moveGuard(ctx, a.Name, in); err != nil {
					t.Error(state, a.Name, in, err)
				}
			}
			if d.moveGuard(ctx, a.Name, map[string]any{"service": "p-2/web"}) != nil {
				waiting++
			}
		}
		if waiting < 20 {
			t.Error(state, "the copy itself: only", waiting, "actions wait")
		}
		if err := errors.Join(mayRunMove(ctx, m.st.R, m.old, 0), movingRefusal(ctx, m.st.R, m.old), swapRefusal(ctx, m.st.R, m.old)); err != nil {
			t.Error(state, err)
		}
	}
}

// The job of a copy judges its row as a copy: what only speaks against a move does not stop it.
func TestCopyIsNotJudgedAsAMove(t *testing.T) {
	m := newMoveRig(t)
	m.runner.cfg.Hooks.Copies = true
	mustExec(t, m.st, `INSERT INTO domains(name, kind, service_id, created_at) VALUES ('a.example.com', 'app', 1, 'x')`)
	out, err := m.copyIt(adminActor(), theCopy)
	if err != nil {
		t.Fatal(err)
	}
	mustExec(t, m.st, `UPDATE jobs SET state = 'running' WHERE id = ?`, out.Job)
	if err := m.runner.moveRuns(context.Background(), openMove{id: out.Move}); err != nil {
		t.Fatal(err)
	}
}

// With names only, what holds a managed database's password stays too, marked secret or not,
// and the plan names what goes and what does not, never with a value.
func TestCopyNamesOnlyKeepsDatabasePasswords(t *testing.T) {
	ctx := context.Background()
	m := newMoveRig(t)
	m.runner.cfg.Hooks.Copies = true
	const pw = "s3cretPassw0rdOfTheDatabase"
	mustExec(t, m.st, `INSERT INTO services(id, project_id, name, image_ref, container_port, health_kind, health_timeout_s, health_passes, drain_s, stop_grace_s, strategy, created_at, updated_at)
		SELECT 50, 1, 'db', image_ref, container_port, health_kind, health_timeout_s, health_passes, drain_s, stop_grace_s, strategy, created_at, updated_at FROM services WHERE id = 1`)
	mustExec(t, m.st, `INSERT INTO databases(service_id, engine, db_name, db_user, keep, created_at) VALUES (50, 'postgres', 'app', 'app', 7, 'x')`)
	setEnv := func(service int64, vars ...envDocVar) {
		c := &cfgRig{rrig: &rrig{t: t, st: m.st}, box: m.runner.cfg.Box}
		if c.box == nil {
			c.box = testBox(t, 1)
		}
		c.svc = service
		c.pointAt(c.envVersion(1, vars...))
	}
	setEnv(50, envDocVar{Name: "POSTGRES_PASSWORD", Value: pw, Secret: true})
	setEnv(m.old, envDocVar{Name: "DATABASE_URL", Value: "postgres://app:" + pw + "@db/app"}, envDocVar{Name: "KEY", Value: "k-value", Secret: true})
	mustExec(t, m.st, `UPDATE services SET command_json = '["run","--db=`+pw+`"]' WHERE id = ?`, m.old)
	if _, err := m.invoke(adminActor(), "services.files_set", map[string]any{"service": "p/web", "base_version": 0,
		"files": []map[string]any{{"path": "/etc/app.conf", "content": "db=" + pw}}}); err != nil {
		t.Fatal(err)
	}
	m.deployed(t)
	for _, secrets := range []string{"names", "copy"} {
		res, err := m.reg.Invoke(ctx, adminActor(), "moves.plan", []byte(`{"service":"p/web","server":"web2","mode":"copy","secrets":"`+secrets+`"}`), actions.Options{})
		if err != nil {
			t.Fatal(err)
		}
		p := res.Out.(MovePlanOut)
		said := strings.Join(p.Stays, "; ") + " | " + strings.Join(p.Goes, "; ")
		if strings.Contains(said, pw) || strings.Contains(said, "k-value") {
			t.Fatal(secrets, "a value is shown", said)
		}
		for _, want := range map[string][]string{
			"names": {"variable DATABASE_URL is left out", "secret variable KEY is left out", "file /etc/app.conf is left out", "the command is left out", "the volumes, in full"},
			"copy":  {"the secret variable KEY", "the volumes, in full"},
		}[secrets] {
			if !strings.Contains(said, want) {
				t.Error(secrets, "not said:", want, "in", said)
			}
		}
		tick := p.Ticks[slices.IndexFunc(p.Ticks, func(k MoveTick) bool { return k.Key == tickTwice })].Text
		if strings.Contains(tick, "same variables") != (secrets == "copy") {
			t.Error(secrets, tick)
		}
	}
	in := theCopy
	in.Secrets, in.Accept = "names", append([]string{tickSiblings}, theCopy.Accept...)
	out, err := m.copyIt(adminActor(), in)
	if err != nil {
		t.Fatal(err)
	}
	var newID int64
	var command, files sql.NullString
	if err := m.st.R.QueryRow(`SELECT to_service_id, (SELECT command_json FROM services WHERE id = to_service_id),
		(SELECT file_version_id FROM services WHERE id = to_service_id) FROM app_moves WHERE id = ?`, out.Move).Scan(&newID, &command, &files); err != nil {
		t.Fatal(err)
	}
	if command.Valid || files.Valid {
		t.Error("the command or the file went along", command, files)
	}
	var env sql.NullInt64
	if err := m.st.R.QueryRow(`SELECT env_version_id FROM services WHERE id = ?`, newID).Scan(&env); err != nil {
		t.Fatal(err)
	}
	if env.Valid {
		tx, err := m.st.R.Begin()
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = tx.Rollback() }()
		_, doc, err := openEnvVersion(ctx, tx, testBox(t, 1), newID, env.Int64)
		if err != nil {
			t.Fatal(err)
		}
		if len(doc.Vars) != 0 {
			t.Error("variables went along:", len(doc.Vars))
		}
	}
}

// An earlier copy's project takes another only from the same project, and the limit of apps
// holds for a copy, while a move may stand one over it.
func TestCopyTargetAndLimit(t *testing.T) {
	m := newMoveRig(t)
	m.runner.cfg.Hooks.Copies = true
	if _, err := m.copyIt(adminActor(), theCopy); err != nil {
		t.Fatal(err)
	}
	mustExec(t, m.st, `UPDATE app_moves SET state = 'done'`)
	mustExec(t, m.st, `UPDATE jobs SET state = 'succeeded'`)
	planned := func(service string) string {
		res, err := m.reg.Invoke(context.Background(), adminActor(), "moves.plan", []byte(`{"service":"`+service+`","server":"web2","mode":"copy"}`), actions.Options{})
		if err != nil {
			t.Fatal(err)
		}
		return res.Out.(MovePlanOut).Project
	}
	if got := planned("p/web"); got != "p-2" {
		t.Fatal(got)
	}
	// Another project that has the name "p" by now.
	mustExec(t, m.st, `UPDATE projects SET name = 'old' WHERE name = 'p'`)
	mustExec(t, m.st, `INSERT INTO projects(id, name, created_at) VALUES (60, 'p', 'x')`)
	mustExec(t, m.st, `INSERT INTO services(id, project_id, name, image_ref, container_port, health_kind, health_timeout_s, health_passes, drain_s, stop_grace_s, strategy, created_at, updated_at)
		SELECT 61, 60, 'api', image_ref, container_port, health_kind, health_timeout_s, health_passes, drain_s, stop_grace_s, strategy, created_at, updated_at FROM services WHERE id = 1`)
	if got := planned("p/api"); got == "p-2" {
		t.Fatal("offered the other project's copy")
	}
	// Its own original gone, the copy's project is still the one of the project it came from.
	mustExec(t, m.st, `INSERT INTO services(id, project_id, name, image_ref, container_port, health_kind, health_timeout_s, health_passes, drain_s, stop_grace_s, strategy, created_at, updated_at)
		SELECT 62, 1, 'later', image_ref, container_port, health_kind, health_timeout_s, health_passes, drain_s, stop_grace_s, strategy, created_at, updated_at FROM services WHERE id = 1`)
	mustExec(t, m.st, `UPDATE app_moves SET from_service_id = NULL`)
	if got := planned("old/later"); got != "p-2" {
		t.Fatal("after the original was deleted:", got)
	}
	mustExec(t, m.st, `UPDATE app_moves SET from_service_id = 1 WHERE from_service_id IS NULL`)
	mustExec(t, m.st, `WITH RECURSIVE n(i) AS (SELECT 1 UNION ALL SELECT i + 1 FROM n WHERE i < 100 - (SELECT count(*) FROM services))
		INSERT INTO services(project_id, name, image_ref, container_port, health_kind, health_timeout_s, health_passes, drain_s, stop_grace_s, strategy, created_at, updated_at)
		SELECT 60, 'x' || i, image_ref, container_port, health_kind, health_timeout_s, health_passes, drain_s, stop_grace_s, strategy, created_at, updated_at FROM n, services WHERE services.id = 61`)
	if _, err := m.copyIt(adminActor(), CopyIn{Service: "old/web", Server: "web2", Project: "q", Accept: theCopy.Accept}); err == nil || !strings.Contains(err.Error(), "100") {
		t.Fatal("copied past the limit", err)
	}
	if _, err := m.reg.Invoke(context.Background(), adminActor(), "moves.move", []byte(m.planned("moves.plan", `{"service":"old/web","server":"web2","project":"q"}`)), actions.Options{Confirm: "old/web"}); err != nil {
		t.Fatal("a move stands one over the limit", err)
	}
}

// The transfer of a copy reads the volumes of the running app and stops, locks and routes
// nothing; the commit ends the copy and hands nothing over. A deleted or changed original,
// or a machine that was enrolled again, ends it with a reason.
func TestCopyTransfer(t *testing.T) {
	const gone = `UPDATE services SET active_deploy_id = NULL`
	for name, c := range map[string]struct {
		before, during string
		want           string
	}{
		"arrives":            {},
		"deleted before":     {before: `DELETE FROM services WHERE id = 1`, want: "was deleted"},
		"deleted meanwhile":  {during: `DELETE FROM services WHERE id = 1`, want: "was deleted"},
		"changed meanwhile":  {during: gone, want: "changed since the copy"},
		"enrolled meanwhile": {during: `UPDATE servers SET cert_serial = '09' WHERE name = 'web2'`, want: "not the machine"},
		"enrolled before":    {before: `UPDATE servers SET cert_serial = '09' WHERE name = 'web2'`, want: "not the machine"},
		"volume detached":    {before: `UPDATE service_volumes SET detached_at = 'x' WHERE service_id = 1`, want: "volumes of p/web changed"},
		"volume added":       {before: `INSERT INTO service_volumes(service_id, kind, name, target, created_at) VALUES (1, 'volume', 'more', '/more', 'x')`, want: "volumes of p/web changed"},
	} {
		t.Run(name, func(t *testing.T) {
			ctx := context.Background()
			m := newMoveRig(t)
			m.ops.volSizes[0].Size = 5
			out, err := m.copyIt(adminActor(), theCopy)
			if err != nil {
				t.Fatal(err)
			}
			var newID int64
			if err := m.st.R.QueryRow(`SELECT to_service_id FROM app_moves WHERE id = ?`, out.Move).Scan(&newID); err != nil {
				t.Fatal(err)
			}
			mustExec(t, m.st, `UPDATE jobs SET state = 'running' WHERE id = ?`, out.Job)
			from := volumeName(instance, m.old, "data", "")
			src := &moveOpsFake{fakeOps: m.ops, vols: map[string][]byte{from: volumeTar()}, changed: 2}
			if c.during != "" {
				src.during = func() { mustExec(t, m.st, c.during) }
			}
			m.runner.cfg.Ops = src
			dst := &moveOpsFake{fakeOps: newFakeOps(), vols: map[string][]byte{}}
			dst.diskFree, dst.diskTotal = 100<<30, 200<<30
			other := &Runner{cfg: m.runner.cfg}
			other.cfg.Ops, other.cfg.Instance = dst, "bbbbbbbbbbbbbbbb"
			if c.before != "" {
				mustExec(t, m.st, c.before)
			}
			d := DataDeploy{Job: out.Job, Service: newID, Snapshot: Snapshot{Move: out.Move}, ImageID: testImageID, on: other}
			release, err := m.runner.cfg.Hooks.MoveTransfer(ctx, d)
			release()
			for _, call := range src.calls {
				if strings.HasPrefix(call, "stop:") {
					t.Error("the original was stopped", call)
				}
			}
			if c.want != "" {
				if err == nil || !strings.Contains(err.Error(), c.want) {
					t.Fatal(err)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			to := volumeName("bbbbbbbbbbbbbbbb", newID, "data", "")
			if len(src.asked) != 1 || !src.asked[0].Live || src.asked[0].Hold != "" || len(dst.vols[to]) == 0 {
				t.Fatalf("%+v", src.asked)
			}
			if err := m.st.WriteTx(ctx, func(tx *sql.Tx) error { return m.runner.cfg.Hooks.MoveCommit(ctx, tx, d) }); err != nil {
				t.Fatal(err)
			}
			var state, stopped, why string
			var jobsOn, spare int
			if err := m.st.R.QueryRow(`SELECT state, ifnull(stopped_at, ''), ifnull(reason, ''),
				(SELECT count(*) FROM cron_jobs WHERE service_id = to_service_id AND enabled = 1),
				(SELECT count(*) FROM spare_volumes WHERE service_id = to_service_id) FROM app_moves WHERE id = ?`, out.Move).Scan(&state, &stopped, &why, &jobsOn, &spare); err != nil {
				t.Fatal(err)
			}
			if state != "done" || stopped != "" || !strings.HasPrefix(why, "2 files changed") || jobsOn != 0 || spare != 0 {
				t.Fatal(state, stopped, why, jobsOn, spare)
			}
			if mayRunMove(ctx, m.st.R, m.old, 0) != nil || mayRunMove(ctx, m.st.R, newID, 0) != nil {
				t.Fatal("both apps run")
			}
		})
	}
}

// The image clean-up, of this server and of every other, waits while a "service:" job is
// queued or running. A move's and a copy's job is one from the start to its end, so no
// image of either app is removed while it is built, pulled or read.
func TestCopyJobPausesTheImageCleanup(t *testing.T) {
	ctx := context.Background()
	m := newMoveRig(t)
	out, err := m.copyIt(adminActor(), theCopy)
	if err != nil {
		t.Fatal(err)
	}
	for _, state := range []string{"queued", "running"} {
		mustExec(t, m.st, `UPDATE jobs SET state = '`+state+`' WHERE id = `+strconv.FormatInt(out.Job, 10))
		var n int
		if err := m.st.R.QueryRow(`SELECT count(*) FROM jobs j JOIN app_moves a ON a.job_id = j.id
			WHERE j.id = ? AND j.lock_key = 'service:' || a.to_service_id`, out.Job).Scan(&n); err != nil || n != 1 {
			t.Fatal("the job does not hold the new app's lock", n, err)
		}
		if busy, err := busyJobs(ctx, m.st.R); err != nil || busy != 1 {
			t.Fatal(state, "the clean-up does not wait", busy, err)
		}
	}
}

// What was read is what is copied: another choice for the secrets, another project, or other
// names that go along or stay make it another plan.
func TestCopyPlanChanged(t *testing.T) {
	m := newMoveRig(t)
	refused := func(what string, in CopyIn) {
		t.Helper()
		if _, err := m.copyIt(adminActor(), in); err == nil || !strings.Contains(err.Error(), "plan has changed") {
			t.Error(what, err)
		}
	}
	read := theCopy
	read.Plan = m.copyPlan(theCopy)
	if read.Plan == "" || read.Plan != m.copyPlan(theCopy) {
		t.Fatal("no stable plan")
	}
	other := read
	other.Secrets = "names"
	refused("other secrets", other)
	other = read
	other.Project = "elsewhere"
	refused("another project", other)
	if _, err := m.invoke(adminActor(), "services.files_set", map[string]any{"service": "p/web", "base_version": 0,
		"files": []map[string]any{{"path": "/etc/key", "content": "k", "secret": true}}}); err != nil {
		t.Fatal(err)
	}
	m.deployed(t)
	refused("a new secret file", read)
	read.Plan = m.copyPlan(theCopy)
	if _, err := m.copyIt(adminActor(), read); err != nil {
		t.Fatal(err)
	}
}

// A copy takes the saved settings and the volumes of the live version, so it waits for unsaved
// ones as a move does. Once queued its settings are its own: the original may be saved again.
func TestCopyWaitsForDeployedSettings(t *testing.T) {
	ctx := context.Background()
	m := newMoveRig(t)
	save := func(mb int) {
		mustExec(t, m.st, `UPDATE services SET memory_mb = `+strconv.Itoa(mb)+` WHERE id = ?`, m.old)
	}
	save(64)
	if _, err := m.copyIt(adminActor(), theCopy); err == nil || !strings.Contains(err.Error(), "not deployed") {
		t.Fatal(err)
	}
	m.deployed(t)
	out, err := m.copyIt(adminActor(), theCopy)
	if err != nil {
		t.Fatal(err)
	}
	save(128)
	var newID int64
	if err := m.st.R.QueryRow(`SELECT to_service_id FROM app_moves WHERE id = ?`, out.Move).Scan(&newID); err != nil {
		t.Fatal(err)
	}
	open, err := m.runner.moveOfDeploy(ctx, m.st.R, DataDeploy{Job: out.Job, Service: newID, Snapshot: Snapshot{Move: out.Move}}, "preparing")
	if err != nil {
		t.Fatal(err)
	}
	if err := m.runner.moveRuns(ctx, open); err != nil {
		t.Fatal("a save on the original stopped the copy", err)
	}
}

// A copy stops nothing, so it gets the six hours a volume copy may take, and says no time
// the app is down for.
func TestCopyHasTheLongestTime(t *testing.T) {
	m := newMoveRig(t)
	out, err := m.copyIt(adminActor(), theCopy)
	if err != nil {
		t.Fatal(err)
	}
	var stored int
	if err := m.st.R.QueryRow(`SELECT max_hold_min FROM app_moves WHERE id = ?`, out.Move).Scan(&stored); err != nil || stored != 360 {
		t.Fatal(stored, err)
	}
	got, err := m.invoke(adminActor(), "moves.get", MoveRefIn{Move: out.Move})
	if err != nil || got.(MoveGetOut).MaxDownMin != 0 {
		t.Fatal(got, err)
	}
}

// A volume switch leaves the live version with the switch in it and another Docker volume
// under the same name: neither is a saved change, and the copy reads the volume in use.
func TestCopyOfAnAppWithASwitchedVolume(t *testing.T) {
	ctx := context.Background()
	m := newMoveRig(t)
	part := "0123abcd"
	mustExec(t, m.st, `UPDATE service_volumes SET part = '`+part+`' WHERE service_id = 1`)
	m.deployed(t)
	var raw string
	if err := m.st.R.QueryRow(`SELECT snapshot_json FROM deploys WHERE id = ?`, m.live).Scan(&raw); err != nil {
		t.Fatal(err)
	}
	snap, err := ParseSnapshot(raw)
	if err != nil {
		t.Fatal(err)
	}
	snap.Switch = &DataSwitch{Reason: SwitchRestore, Volume: "data", ToPart: part}
	switched, err := snap.Marshal()
	if err != nil {
		t.Fatal(err)
	}
	mustExec(t, m.st, `UPDATE services SET active_deploy_id = NULL WHERE id = 1`)
	mustExec(t, m.st, `DELETE FROM deploys WHERE id = ?`, m.live)
	mustExec(t, m.st, `INSERT INTO deploys(id, service_id, number, kind, snapshot_json, status, repo_digest, image_id, actor_kind, actor_id, created_at)
		VALUES (?, 1, 1, 'deploy', ?, 'succeeded', ?, ?, 'user', '1', 'x')`, m.live, string(switched), moveDigest, "sha256:"+strings.Repeat("d", 64))
	mustExec(t, m.st, `UPDATE services SET active_deploy_id = ? WHERE id = 1`, m.live)

	from := volumeName(instance, m.old, "data", part)
	m.ops.volSizes = []dockerapi.VolumeSize{{Name: from, Size: 5, SizeKnown: true}}
	out, err := m.copyIt(adminActor(), theCopy)
	if err != nil {
		t.Fatal(err)
	}
	var newID int64
	if err := m.st.R.QueryRow(`SELECT to_service_id FROM app_moves WHERE id = ?`, out.Move).Scan(&newID); err != nil {
		t.Fatal(err)
	}
	mustExec(t, m.st, `UPDATE jobs SET state = 'running' WHERE id = ?`, out.Job)
	src := &moveOpsFake{fakeOps: m.ops, vols: map[string][]byte{from: volumeTar()}}
	m.runner.cfg.Ops = src
	dst := &moveOpsFake{fakeOps: newFakeOps(), vols: map[string][]byte{}}
	dst.diskFree, dst.diskTotal = 100<<30, 200<<30
	other := &Runner{cfg: m.runner.cfg}
	other.cfg.Ops, other.cfg.Instance = dst, "bbbbbbbbbbbbbbbb"
	release, err := m.runner.cfg.Hooks.MoveTransfer(ctx, DataDeploy{Job: out.Job, Service: newID, Snapshot: Snapshot{Move: out.Move}, ImageID: testImageID, on: other})
	release()
	if err != nil || len(src.asked) != 1 || src.asked[0].Volume != from {
		t.Fatal(err, src.asked)
	}
}

// With names only, the file that goes along must neither hold a database's password nor
// require a variable that stays; the plan says both, and always that the file goes.
func TestCopyWithAConfigFileAndNames(t *testing.T) {
	ctx := context.Background()
	const pw = "s3cretPassw0rdOfTheDatabase"
	for name, c := range map[string]struct{ file, want string }{
		"password": {"version = 1\n[env]\nDB_DSN = \"host=db user=app password=" + pw + "\"\n", "sets DB_DSN with a database password"},
		"required": {"version = 1\n[require]\nenv = [\"API_KEY\"]\n", "requires API_KEY, which stays behind"},
		"command":  {"version = 1\n[app]\ncommand = [\"/app\", \"--key=$(API_KEY)\"]\n", "app.command: argument 2 refers to a variable"},
		"neither":  {"version = 1\n[env]\nMODE = \"prod\"\n", ""},
	} {
		t.Run(name, func(t *testing.T) {
			m := newMoveRig(t)
			box := m.runner.cfg.Box
			if box == nil {
				box = testBox(t, 1)
			}
			mustExec(t, m.st, `INSERT INTO services(id, project_id, name, image_ref, container_port, health_kind, health_timeout_s, health_passes, drain_s, stop_grace_s, strategy, created_at, updated_at)
				SELECT 50, 1, 'db', image_ref, container_port, health_kind, health_timeout_s, health_passes, drain_s, stop_grace_s, strategy, created_at, updated_at FROM services WHERE id = 1`)
			mustExec(t, m.st, `INSERT INTO databases(service_id, engine, db_name, db_user, keep, created_at) VALUES (50, 'postgres', 'app', 'app', 7, 'x')`)
			setEnv := func(service int64, v envDocVar) {
				g := &cfgRig{rrig: &rrig{t: t, st: m.st}, box: box}
				g.svc = service
				g.pointAt(g.envVersion(1, v))
			}
			setEnv(50, envDocVar{Name: "POSTGRES_PASSWORD", Value: pw, Secret: true})
			setEnv(m.old, envDocVar{Name: "API_KEY", Value: "k", Secret: true})
			var file int64
			if err := m.st.WriteTx(ctx, func(tx *sql.Tx) (err error) {
				file, err = storeConfig(ctx, tx, box, m.old, []byte(c.file), "x")
				return err
			}); err != nil {
				t.Fatal(err)
			}
			m.deployed(t)
			var raw string
			if err := m.st.R.QueryRow(`SELECT snapshot_json FROM deploys WHERE id = ?`, m.live).Scan(&raw); err != nil {
				t.Fatal(err)
			}
			snap, err := ParseSnapshot(raw)
			if err != nil {
				t.Fatal(err)
			}
			snap.ConfigFileID = file
			d := &svcDeps{ServiceDeps: ServiceDeps{DB: m.st, Box: box}}
			judged := moveSubject{app: m.old, projectID: 1, project: "p", mode: modeCopy, secrets: CloneSecretNames, snap: snap}
			for _, secrets := range []string{CloneSecretNames, CloneCopySecrets} {
				judged.secrets = secrets
				out := MovePlanOut{}
				tx, err := m.st.R.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
				if err != nil {
					t.Fatal(err)
				}
				err = d.copyContents(ctx, tx, &out, judged)
				_ = tx.Rollback()
				if err != nil {
					t.Fatal(err)
				}
				goes, blocks := strings.Join(out.Goes, "; "), strings.Join(out.Blocks, "; ")
				if !strings.Contains(goes, "serverdock.toml") || strings.Contains(goes+blocks, pw) {
					t.Fatal(secrets, goes, blocks)
				}
				want := c.want
				if secrets == CloneCopySecrets {
					want = ""
				}
				if (blocks == "") != (want == "") || !strings.Contains(blocks, want) {
					t.Fatal(secrets, blocks)
				}
			}
		})
	}
}
