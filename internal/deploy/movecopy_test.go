package deploy

import (
	"context"
	"errors"
	"fmt"
	"io"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/actions"
	"github.com/Docker-Hunterpedia/serverdock/internal/agentops"
	"github.com/Docker-Hunterpedia/serverdock/internal/proxyspec"
)

// The new app is the old one: who may sign in, what is blocked, the protection's settings,
// the redirects, the variables with their secrets, the files and the settings.
func TestMoveCopiesTheAppsSettings(t *testing.T) {
	m := newMoveRig(t)
	RegisterEnvActions(m.reg, EnvDeps{DB: m.st, Box: testBox(t, 1)})
	mustExec(t, m.st, `INSERT INTO site_logins(service_id, username, password_hash, created_at, updated_at) VALUES (?, 'guest', 'hash', 1, 1)`, m.old)
	mustExec(t, m.st, `INSERT INTO guard_rules(service_id, name, action, match_json, created_at, updated_at) VALUES (?, 'no-admin', 'block', '{}', 1, 1)`, m.old)
	mustExec(t, m.st, `INSERT OR REPLACE INTO app_guard(service_id, log_mode, log_days, created_at, updated_at) VALUES (?, 'all', 9, 1, 1)`, m.old)
	mustExec(t, m.st, `INSERT INTO path_redirects(service_id, path, target, created_at) VALUES (?, '/old', '/new', 1)`, m.old)
	mustExec(t, m.st, `UPDATE services SET memory_mb = 192, cpus_milli = 750, command_json = '["serve"]', drain_s = 17, stop_grace_s = 23, keep_versions = 4 WHERE id = ?`, m.old)
	if _, err := m.invoke(adminActor(), "services.env_set", map[string]any{"service": "p/web", "base_version": 0,
		"vars": []map[string]any{{"name": "TOKEN", "value": "s3cr3t-value", "secret": true}, {"name": "MODE", "value": "live", "secret": false}}}); err != nil {
		t.Fatal(err)
	}
	if _, err := m.invoke(adminActor(), "services.files_set", map[string]any{"service": "p/web", "base_version": 0,
		"files": []map[string]any{{"path": "/etc/app.conf", "content": "x"}}}); err != nil {
		t.Fatal(err)
	}
	m.deployed(t)
	newID := m.queued(t)
	ctx := context.Background()
	for table, c := range map[string]struct {
		key  string
		skip []string
	}{
		"site_logins":    {"username", []string{"id"}},
		"guard_rules":    {"name", []string{"id"}},
		"app_guard":      {"", nil},
		"path_redirects": {"path", []string{"id", "created_at"}},
	} {
		old, err := serviceRows(ctx, m.st.R, table, c.key, m.old, c.skip)
		if err != nil || len(old) != 1 {
			t.Fatal(table, old, err)
		}
		if new, err := serviceRows(ctx, m.st.R, table, c.key, newID, c.skip); err != nil || !reflect.DeepEqual(old, new) {
			t.Error(table, old, new, err)
		}
	}
	settings := func(id int64) (s string) {
		t.Helper()
		if err := m.st.R.QueryRow(`SELECT concat_ws(' ', memory_mb, cpus_milli, command_json, drain_s, stop_grace_s, keep_versions) FROM services WHERE id = ?`, id).Scan(&s); err != nil {
			t.Fatal(err)
		}
		return s
	}
	if got := settings(newID); got != `192 750 ["serve"] 17 23 4` {
		t.Error("settings", got)
	}
	var env, file int64
	if err := m.st.R.QueryRow(`SELECT env_version_id, file_version_id FROM services WHERE id = ?`, newID).Scan(&env, &file); err != nil {
		t.Fatal(err)
	}
	_, doc, err := openEnvVersion(ctx, m.st.R, testBox(t, 1), newID, env)
	if err != nil {
		t.Fatal(err)
	}
	var vars []string
	for _, v := range doc.Vars {
		vars = append(vars, fmt.Sprint(v.Name, "=", v.Value, " ", v.Secret))
	}
	if got := strings.Join(vars, "; "); got != "TOKEN=s3cr3t-value true; MODE=live false" && got != "MODE=live false; TOKEN=s3cr3t-value true" {
		t.Error("variables", got)
	}
	_, files, err := openFileVersion(ctx, m.st.R, testBox(t, 1), newID, file)
	if err != nil || len(files) != 1 || files[0].Path != "/etc/app.conf" || string(files[0].Content) != "x" {
		t.Error("files", len(files), err)
	}
}

// copying is a queued move at its transfer: the old app's container runs on this server and
// its volume has a file.
type copying struct {
	*moveRig
	d    DataDeploy
	c    *fcont
	src  *moveOpsFake
	move int64
}

// set is done to the old app before the move is queued, and is deployed there.
func newCopying(t *testing.T, set ...string) *copying {
	t.Helper()
	m := newMoveRig(t)
	for _, q := range set {
		mustExec(t, m.st, q)
	}
	m.deployed(t)
	res, err := m.move()
	if err != nil {
		t.Fatal(err)
	}
	out := res.(MoveOut)
	var newID int64
	var raw string
	if err := m.st.R.QueryRow(`SELECT a.to_service_id, d.snapshot_json FROM app_moves a JOIN deploys d ON d.job_id = a.job_id`).Scan(&newID, &raw); err != nil {
		t.Fatal(err)
	}
	snap, err := ParseSnapshot(raw)
	if err != nil {
		t.Fatal(err)
	}
	c := &fcont{id: strings.Repeat("c", 64), name: "old", running: true,
		labels: map[string]string{agentops.LabelService: fmt.Sprint(m.old), agentops.LabelDeploy: fmt.Sprint(m.live)}}
	m.ops.cs[c.id] = c
	src := &moveOpsFake{fakeOps: m.ops, vols: map[string][]byte{volumeName(instance, m.old, "data", ""): volumeTar()}}
	m.runner.cfg.Ops = src
	other := &Runner{cfg: m.runner.cfg}
	other.cfg.Ops, other.cfg.Instance = &moveOpsFake{fakeOps: newFakeOps(), vols: map[string][]byte{}}, "bbbbbbbbbbbbbbbb"
	return &copying{moveRig: m, d: DataDeploy{Job: out.Job, Service: newID, Snapshot: snap, on: other}, c: c, src: src, move: out.Move}
}

// measured is what the job read of the volume's size before anything stopped.
func (c *copying) measured() map[string]int64 { return map[string]int64{"data": 5} }

func (c *copying) page() bool {
	o, ok := c.routes.overrideOf(c.old)
	return ok && o.Kind == OverrideMaintenance
}

// The maintenance page is up while the old app is stopped, and down again when the transfer
// is given back; the app gets its own stop time, and the stop the bound of the move.
func TestMoveShowsTheMaintenancePageWhileItCopies(t *testing.T) {
	c := newCopying(t, `UPDATE services SET stop_grace_s = 23`)
	var during bool
	var grace int
	c.ops.stopGraceFn = func(g int) { during, grace = c.page(), g }
	release, err := c.runner.moveTransfer(context.Background(), c.d, c.measured())
	if err != nil {
		t.Fatal(err)
	}
	if !during || !c.page() || grace != 23 {
		t.Error("page at the stop", during, "after the copy", c.page(), "stop time", grace)
	}
	release()
	if c.page() {
		t.Error("the page stays")
	}
}

// A stop that fails ends the move before anything is read, and the page comes down.
func TestMoveWhoseStopFailsCopiesNothing(t *testing.T) {
	c := newCopying(t)
	c.ops.stopErrFn = func(string) error { return errors.New("no") }
	release, err := c.runner.moveTransfer(context.Background(), c.d, c.measured())
	release()
	if err == nil || !strings.Contains(err.Error(), "the old app could not be stopped") {
		t.Fatal(err)
	}
	for _, call := range c.ops.names() {
		if strings.HasPrefix(call, "volume_") {
			t.Error(call)
		}
	}
	if c.page() || !c.c.running {
		t.Error("page", c.page(), "running", c.c.running)
	}
}

// New runs are held off and running ones waited for before anything stops; scheduled jobs are
// held for the copy. Every hold is given back.
func TestMoveHoldsTheAppsRunsAndWaitsForOne(t *testing.T) {
	c := newCopying(t)
	var log []string
	c.runner.cfg.HoldNewTasks = func(id int64) func() {
		log = append(log, fmt.Sprint("hold new ", id))
		return func() { log = append(log, "free new") }
	}
	c.runner.cfg.HoldTasks = func(_ context.Context, id int64) func() {
		log = append(log, fmt.Sprint("hold ", id))
		return func() { log = append(log, "free") }
	}
	mustExec(t, c.st, `INSERT INTO task_runs(service_id, kind, state, started_at, command_json) VALUES (?, 'run', 'running', 1, '["true"]')`, c.old)
	ctx, cancel := context.WithTimeout(context.Background(), 500*time.Millisecond)
	defer cancel()
	release, err := c.runner.moveTransfer(ctx, c.d, c.measured())
	release()
	if err == nil || !c.c.running || c.page() {
		t.Fatal("it went on beside a running command", err)
	}
	if got := strings.Join(log, ", "); got != fmt.Sprintf("hold new %d, free new", c.old) {
		t.Error(got)
	}
	log = nil
	mustExec(t, c.st, `UPDATE task_runs SET state = 'succeeded', finished_at = 2`)
	release, err = c.runner.moveTransfer(context.Background(), c.d, c.measured())
	if err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(log, ", "); got != fmt.Sprintf("hold new %d, hold %d", c.old, c.old) {
		t.Error(got)
	}
	release()
	if got := strings.Join(log, ", "); got != fmt.Sprintf("hold new %d, hold %d, free, free new", c.old, c.old) {
		t.Error(got)
	}
}

// max_down_min bounds the stop and the copy.
func TestMoveBoundsTheOutage(t *testing.T) {
	c := newCopying(t)
	mustExec(t, c.st, `UPDATE app_moves SET max_hold_min = 2`)
	release, err := c.runner.moveTransfer(context.Background(), c.d, c.measured())
	release()
	if err != nil {
		t.Fatal(err)
	}
	for _, op := range []string{"stop", "volume_out"} {
		c.ops.mu.Lock()
		left := c.ops.dls[op]
		c.ops.mu.Unlock()
		if len(left) != 1 || left[0] <= time.Minute || left[0] > 2*time.Minute {
			t.Error(op, left)
		}
	}
}

// lies is a server that says something else arrived than was sent.
type lies struct {
	*moveOpsFake
	change func(*agentops.VolumeStreamResult)
}

func (l lies) VolumeIn(ctx context.Context, a agentops.VolumeInArgs, produce func(io.Writer) error) (agentops.VolumeStreamResult, error) {
	res, err := l.moveOpsFake.VolumeIn(ctx, a, produce)
	l.change(&res)
	return res, err
}

// The copy counts only when what arrived sums to what was read, in every part of the sum.
func TestCopyVolumeComparesWhatArrived(t *testing.T) {
	for name, change := range map[string]func(*agentops.VolumeStreamResult){
		"":         func(*agentops.VolumeStreamResult) {},
		"contents": func(r *agentops.VolumeStreamResult) { r.TreeSHA256 = strings.Repeat("0", 64) },
		"entries":  func(r *agentops.VolumeStreamResult) { r.Entries++ },
		"bytes":    func(r *agentops.VolumeStreamResult) { r.Bytes++ },
	} {
		src := &moveOpsFake{fakeOps: newFakeOps(), vols: map[string][]byte{"a": volumeTar()}}
		dst := &moveOpsFake{fakeOps: newFakeOps(), vols: map[string][]byte{}}
		n, _, _, err := copyVolume(context.Background(), src, lies{dst, change}, agentops.VolumeOutArgs{Volume: "a"}, agentops.VolumeInArgs{Volume: "b"})
		if name == "" {
			if err != nil || n != 5 {
				t.Fatal(n, err)
			}
			continue
		}
		var u *actions.UserError
		if err == nil || errors.As(err, &u) || n != 0 || !strings.Contains(err.Error(), "not what was read") {
			t.Error(name, n, err)
		}
	}
}

// The plan refuses what cannot be moved, and moves.move with it.
func TestMovePlanRefusesPoolersStacksPreviewsAndForkServers(t *testing.T) {
	const otherProject = `INSERT INTO projects(id, name, created_at) VALUES (9, 'other', 'x')`
	preview := func(base string, project any, state string) []string {
		return []string{fmt.Sprintf(`INSERT INTO previews(base_project, number, project_id, state, fork, head_ref, head_sha, event_at, provider, status_host, status_repo, expires_at, created_at, updated_at, closed_at)
			VALUES ('%s', 1, %v, '%s', 0, 'b', '%s', 'x', 'gitlab', 'h', 'r', 'x', 'x', 'x', %s)`, base, project, state, strings.Repeat("a", 40),
			map[bool]string{true: "'x'", false: "NULL"}[state == "closed"])}
	}
	settings := func(project int, enabled, forks int, server string) string {
		return fmt.Sprintf(`INSERT INTO preview_settings(project_id, enabled, forks, server_name, provider, repo_url, base_domain, created_at, updated_at)
			VALUES (%d, %d, %d, %s, 'gitlab', 'https://git.example.com/a/b.git', 'p.example.com', 'x', 'x')`, project, enabled, forks, server)
	}
	for name, c := range map[string]struct {
		sql  []string
		want string
	}{
		"a pooler": {[]string{
			`INSERT INTO services(id, project_id, name, image_ref, health_kind, health_timeout_s, health_passes, strategy, drain_s, stop_grace_s, created_at, updated_at)
				SELECT 50, project_id, 'db', image_ref, health_kind, health_timeout_s, health_passes, strategy, drain_s, stop_grace_s, 'x', 'x' FROM services WHERE id = 1`,
			`INSERT INTO databases(service_id, engine, db_name, db_user, keep, created_at) VALUES (50, 'postgres', 'a', 'a', 7, 'x')`,
			`INSERT INTO db_poolers(service_id, database_id, mode, max_clients, pool_size, created_at) VALUES (1, 50, 'session', 10, 1, 'x')`,
		}, "connection pooler cannot be moved"},
		"a Compose project": {[]string{`INSERT INTO compose_stacks(project_id, source, applied_at) VALUES (1, 'file', 'x')`}, "Compose project cannot be moved"},
		"a preview":         {preview("gone", 1, "active"), "a preview cannot be moved"},
		"previews are on":   {[]string{settings(1, 1, 0, "NULL")}, "previews are on for this project"},
		"an open preview":   {preview("p", "NULL", "waiting"), "previews that are not closed"},
		"a server of forks": {[]string{otherProject, settings(9, 0, 1, "'web2'")}, "kept for the previews of forks"},
	} {
		t.Run(name, func(t *testing.T) {
			m := newMoveRig(t)
			for _, q := range c.sql {
				mustExec(t, m.st, q)
			}
			out := m.plan(t)
			if out.Ready || !strings.Contains(strings.Join(out.Blocks, "; "), c.want) {
				t.Fatalf("%q", out.Blocks)
			}
			var n int
			if _, err := m.move(); err == nil {
				t.Error("moved all the same")
			}
			if err := m.st.R.QueryRow(`SELECT count(*) FROM app_moves`).Scan(&n); err != nil || n != 0 {
				t.Error(n, err)
			}
		})
	}
}

// Every reason against a way back that would otherwise show only after the outage.
func TestJudgeBackRefuses(t *testing.T) {
	const third = `INSERT INTO projects(id, name, created_at) VALUES (9, 'far', 'x')`
	for name, c := range map[string]struct {
		sql  []string // ?1 is the old app, ?2 the moved one
		want string
	}{
		"moved on since": {[]string{third,
			`INSERT INTO services(id, project_id, name, image_ref, health_kind, health_timeout_s, health_passes, strategy, drain_s, stop_grace_s, created_at, updated_at)
				SELECT 60, 9, name, image_ref, health_kind, health_timeout_s, health_passes, strategy, drain_s, stop_grace_s, 'x', 'x' FROM services WHERE id = ?1`,
			`INSERT INTO app_moves(mode, from_service_id, from_ref, to_service_id, to_ref, to_server, to_instance, to_cert_serial, state, choices_json, max_hold_min, actor_kind, actor_id, created_at)
				VALUES ('move', ?2, 'p-2/web', 60, 'far/web', 'web2', 'b', '02', 'switched', '{}', 30, 'user', '1', 'x')`,
		}, "it is at far/web now: go back there first"},
		"an address for CI on both": {[]string{
			`INSERT INTO image_hooks(public_id, service_id, secret, created_at) VALUES ('aaaaaaaaaaaaaaaaaaaaaaaa', ?1, x'00', 'x')`,
			`INSERT INTO image_hooks(public_id, service_id, secret, created_at) VALUES ('bbbbbbbbbbbbbbbbbbbbbbbb', ?2, x'00', 'x')`,
		}, "each have an address for CI"},
		"a job of the old app":   {[]string{`UPDATE jobs SET state = 'queued', lock_key = 'service:' || ?1`}, "a job of one of the two apps"},
		"a job of the moved app": {[]string{`UPDATE jobs SET state = 'running', lock_key = 'service:' || ?2`}, "a job of one of the two apps"},
	} {
		t.Run(name, func(t *testing.T) {
			m := newMoveRig(t)
			newID := m.switched(t)
			if _, err := judgeBack(context.Background(), m.st.R, m.old); err != nil {
				t.Fatal("refused already", err)
			}
			for _, q := range c.sql {
				var args []any
				if strings.Contains(q, "?2") {
					args = []any{m.old, newID}
				} else if strings.Contains(q, "?1") {
					args = []any{m.old}
				}
				mustExec(t, m.st, q, args...)
			}
			if _, err := judgeBack(context.Background(), m.st.R, m.old); err == nil || !strings.Contains(err.Error(), c.want) {
				t.Error(err)
			}
		})
	}
}

// A domain of the moved app is no reason by itself: it goes back with the app. A name that
// cannot be moved is refused by name.
func TestGoBackJudgesTheDomainsOfTheMovedApp(t *testing.T) {
	const domain = "a.example.com"
	for set, want := range map[string]string{"": "", "via = '" + proxyspec.ViaMoving + "', via_to = 'tunnel'": "it is changing between tunnel and direct"} {
		m := newMoveRig(t)
		newID := m.switched(t)
		m.domain(t, domain, newID, set)
		out, err := m.invoke(adminActor(), "moves.back_plan", map[string]any{"service": "p-2/web"})
		if err != nil {
			t.Fatal(err)
		}
		plan := out.(GoBackPlanOut)
		blocks := strings.Join(plan.Blocks, "; ")
		if want == "" && (blocks != "" || len(plan.Domains) != 1 || plan.Domains[0].Name != domain) || !strings.Contains(blocks, want) {
			t.Error(set, blocks, plan.Domains)
		}
	}
}
