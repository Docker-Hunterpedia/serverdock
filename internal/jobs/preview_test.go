package jobs

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/Docker-Hunterpedia/serverdock/internal/actions"
)

const headSHA = "0123456789abcdef0123456789abcdef01234567"

// previewWorld is base project "p" with previews switched on by an admin, and one open
// preview per pull request 1..n, each with its own project and service "web".
func previewWorld(t *testing.T, n int) (e *env, ordinary int64, services []int64) {
	t.Helper()
	e = newEnv(t)
	ordinary = e.service(t, "web")
	e.exec(t, `UPDATE users SET scope = 'admin' WHERE id = 1`)
	e.exec(t, `INSERT INTO preview_settings(project_id, enabled, enabled_by, provider, repo_url, base_domain, created_at, updated_at)
		VALUES (1, 1, 1, 'gitea', 'https://git.example/a/b', 'preview.example.com', 'x', 'x')`)
	for i := 1; i <= n; i++ {
		e.exec(t, `INSERT INTO projects(id, name, created_at, environment, environment_of) VALUES (?, ?, 'x', ?, 'p')`, 100+i, fmt.Sprintf("p-pr-%d", i), fmt.Sprintf("pr-%d", i))
		e.exec(t, `INSERT INTO previews(id, base_project, number, project_id, state, fork, head_ref, head_sha, event_at, provider, status_host, status_repo, expires_at, created_at, updated_at)
			VALUES (?, 'p', ?, ?, 'creating', 0, 'topic', ?, 'x', 'gitea', 'git.example', 'a/b', 'x', 'x', 'x')`, i, i, 100+i, headSHA)
		res, err := e.st.W.Exec(`INSERT INTO services(project_id, name, image_ref, health_kind, health_timeout_s, health_passes, strategy, drain_s, stop_grace_s, created_at, updated_at)
			VALUES (?, 'web', 'nginx:1', 'tcp', 60, 3, 'blue_green', 10, 10, 'x', 'x')`, 100+i)
		if err != nil {
			t.Fatal(err)
		}
		id, _ := res.LastInsertId()
		services = append(services, id)
	}
	return e, ordinary, services
}

func previewStep(i int) PreviewStep { return PreviewStep{Preview: int64(i), Commit: headSHA} }

func previewBuild(svc int64) NewBuild {
	return NewBuild{ServiceID: svc, Ref: "topic", Trigger: TriggerWebhook, TimeoutS: 1800}
}

// Ten queued preview builds hold up no hotfix, backup or restore test, and none of them
// stops a running restore test.
func TestPreviewWorkRunsAfterEverythingElse(t *testing.T) {
	ctx := context.Background()
	e, web, svcs := previewWorld(t, 10)
	s, err := NewScheduler(Config{Store: e.js, Run: func(context.Context, Job) error { return nil }})
	if err != nil {
		t.Fatal(err)
	}
	for i, svc := range svcs {
		if _, err := s.EnqueuePreviewBuild(ctx, previewStep(i+1), previewBuild(svc)); err != nil {
			t.Fatal(err)
		}
	}
	test, err := e.js.Enqueue(ctx, NewJob{Kind: KindRestoreTest, LockKey: RestoreTestLockKey, Actor: testActor, Payload: json.RawMessage(`{}`), TimeoutS: 600})
	if err != nil {
		t.Fatal(err)
	}
	pick := func() Job {
		t.Helper()
		j, ok, err := e.js.Pick(ctx, "boot")
		if err != nil || !ok {
			t.Fatalf("pick: %v %v", ok, err)
		}
		return j
	}
	done := func(j Job) {
		t.Helper()
		if err := e.js.Finish(ctx, j.ID, StateSucceeded, ""); err != nil {
			t.Fatal(err)
		}
	}
	running := pick()
	if running.ID != test {
		t.Fatalf("the restore test did not come before the preview builds: %+v", running)
	}
	cancelled := func() (n int) {
		e.st.R.QueryRow(`SELECT cancel_requested FROM jobs WHERE id = ?`, test).Scan(&n)
		return n
	}
	// A new preview build leaves the running test alone.
	if _, err := s.EnqueuePreviewBuild(ctx, previewStep(1), previewBuild(svcs[0])); err != nil {
		t.Fatal(err)
	}
	if cancelled() != 0 {
		t.Fatal("preview work stopped a restore test")
	}
	done(running)

	hotfix, err := e.js.EnqueueDeploy(ctx, deploy(web))
	if err != nil {
		t.Fatal(err)
	}
	other := e.service(t, "db")
	backup, err := e.js.Enqueue(ctx, NewJob{Kind: KindBackup, LockKey: LockKey(other), Actor: testActor, Payload: json.RawMessage(`{}`), TimeoutS: 600})
	if err != nil {
		t.Fatal(err)
	}
	first, second := pick(), pick()
	if got := map[int64]bool{first.ID: true, second.ID: true}; !got[hotfix.JobID] || !got[backup] {
		t.Fatalf("the hotfix and the backup did not come first: %s %s", first.Kind, second.Kind)
	}
	done(first)
	done(second)
	if j := pick(); j.Kind != KindBuild || j.Actor.Kind != systemActor {
		t.Fatalf("then a preview build: %+v", j)
	}
}

func TestPreviewEnqueueStoresTheSystemActorAndTheStep(t *testing.T) {
	ctx := context.Background()
	e, _, svcs := previewWorld(t, 1)
	s, err := NewScheduler(Config{Store: e.js, Run: func(context.Context, Job) error { return nil }})
	if err != nil {
		t.Fatal(err)
	}
	b, err := s.EnqueuePreviewBuild(ctx, previewStep(1), previewBuild(svcs[0]))
	if err != nil {
		t.Fatal(err)
	}
	d, err := s.EnqueuePreviewDeploy(ctx, previewStep(1), deploy(svcs[0])) // the given actor is not used
	if err != nil {
		t.Fatal(err)
	}
	read, err := s.EnqueuePreviewJob(ctx, KindPreviewRead, previewStep(1), 600)
	if err != nil {
		t.Fatal(err)
	}
	seed, err := s.EnqueuePreviewJob(ctx, KindPreviewSeed, previewStep(1), 600)
	if err != nil {
		t.Fatal(err)
	}
	e.exec(t, `UPDATE previews SET state = 'removing'`)
	del, err := s.EnqueuePreviewDelete(ctx, previewStep(1), NewDelete{ServiceID: svcs[0], Target: "p-pr-1/web"})
	if err != nil {
		t.Fatal(err)
	}
	for _, id := range []int64{b.JobID, d.JobID, read, seed, del.JobID} {
		var actor, blob, payload string
		var low int
		if err := e.st.R.QueryRow(`SELECT actor_kind, actor_blob, payload_json, low_priority FROM jobs WHERE id = ?`, id).Scan(&actor, &blob, &payload, &low); err != nil {
			t.Fatal(err)
		}
		if actor != "system" || blob != SystemActorBlob || low != 1 || !strings.Contains(payload, `"preview":1`) || !strings.Contains(payload, headSHA) {
			t.Errorf("job %d: %s %s low=%d %s", id, actor, blob, low, payload)
		}
	}
	var lock string
	e.st.R.QueryRow(`SELECT lock_key FROM jobs WHERE id = ?`, read).Scan(&lock)
	if lock != "preview:1" {
		t.Errorf("lock of a read: %q", lock)
	}
}

func TestPreviewPathRefusals(t *testing.T) {
	ctx := context.Background()
	const other = "1111111111111111111111111111111111111111"
	type want struct{ build, deploy, del bool }
	for name, c := range map[string]struct {
		sql      string
		ordinary bool
		commit   string
		ok       want
	}{
		"as it is":                    {ok: want{build: true, deploy: true}},
		"a service of an own project": {ordinary: true},
		"another commit":              {commit: other},
		"closed":                      {sql: `UPDATE previews SET state = 'closed', closed_at = 'x'`},
		"removing":                    {sql: `UPDATE previews SET state = 'removing'`, ok: want{del: true}},
		"over the limit":              {sql: `UPDATE previews SET state = 'limit'`},
		"previews off":                {sql: `UPDATE preview_settings SET enabled = 0`},
		"no settings":                 {sql: `DELETE FROM preview_settings`},
		"the enabler was demoted":     {sql: `UPDATE users SET scope = 'write'`},
		"the enabler was removed":     {sql: `UPDATE users SET removed_at = 1, removed_name = 'x'`},
		"a fork nobody approved":      {sql: `UPDATE previews SET fork = 1, project_id = NULL`},
		"removing, settings gone":     {sql: `UPDATE previews SET state = 'removing'; DELETE FROM preview_settings`, ok: want{del: true}},
		"removing, enabler demoted":   {sql: `UPDATE previews SET state = 'removing'; UPDATE users SET scope = 'write'`, ok: want{del: true}},
		"removing, renamed env":       {sql: `UPDATE previews SET state = 'removing'; UPDATE projects SET environment = 'staging' WHERE id = 101`},
		"removing, another base":      {sql: `UPDATE previews SET state = 'removing'; UPDATE projects SET environment_of = 'q' WHERE id = 101`},
	} {
		t.Run(name, func(t *testing.T) {
			e, web, svcs := previewWorld(t, 1)
			s, err := NewScheduler(Config{Store: e.js, Run: func(context.Context, Job) error { return nil }})
			if err != nil {
				t.Fatal(err)
			}
			if c.sql != "" {
				e.exec(t, c.sql)
			}
			svc, step := svcs[0], previewStep(1)
			if c.ordinary {
				svc = web
			}
			if c.commit != "" {
				step.Commit = c.commit
			}
			check := func(what string, ok bool, err error) {
				t.Helper()
				if ok && err != nil {
					t.Errorf("%s refused: %v", what, err)
				}
				if !ok && !errors.Is(err, actions.ErrDenied) {
					t.Errorf("%s: %v", what, err)
				}
			}
			_, err = s.EnqueuePreviewBuild(ctx, step, previewBuild(svc))
			check("build", c.ok.build, err)
			_, err = s.EnqueuePreviewDeploy(ctx, step, deploy(svc))
			check("deploy", c.ok.deploy, err)
			_, err = s.EnqueuePreviewDelete(ctx, step, NewDelete{ServiceID: svc, Target: "x/web"})
			check("delete", c.ok.del, err)
			var n, wanted int
			e.st.R.QueryRow(`SELECT count(*) FROM jobs`).Scan(&n)
			for _, ok := range []bool{c.ok.build, c.ok.deploy, c.ok.del} {
				if ok {
					wanted++
				}
			}
			if n != wanted {
				t.Errorf("%d jobs queued, want %d", n, wanted)
			}
		})
	}
}

// A fork's work runs for the approved commit only, while forks stay allowed and the
// approver stays an administrator.
func TestPreviewForkNeedsTheApproval(t *testing.T) {
	ctx := context.Background()
	onPanel := `DELETE FROM services WHERE project_id = 101; DELETE FROM projects WHERE id = 101; INSERT INTO projects(id, name, created_at, environment, environment_of) VALUES (101, 'p-pr-1', 'x', 'pr-1', 'p');
		UPDATE previews SET project_id = 101`
	for name, c := range map[string]struct {
		sql string
		ok  bool
	}{
		"approved":                  {ok: true},
		"on the panel's own server": {sql: onPanel},
		"a newer commit":        {sql: `UPDATE previews SET approved_sha = '2222222222222222222222222222222222222222'`},
		"forks switched off":    {sql: `UPDATE preview_settings SET forks = 0`},
		"the approver was gone": {sql: `UPDATE previews SET approved_by = NULL`},
		"the approver demoted":  {sql: `INSERT INTO users(id, username, scope, created_at) VALUES (2, 'two', 'write', 1); UPDATE previews SET approved_by = 2`},
	} {
		t.Run(name, func(t *testing.T) {
			e, _, _ := previewWorld(t, 1)
			e.exec(t, `INSERT INTO servers(name, state, created_at, updated_at) VALUES ('s2', 'pending', 'x', 'x')`)
			e.exec(t, `UPDATE preview_settings SET forks = 1, server_name = 's2'`)
			// A fork's project is on the server for forks.
			e.exec(t, `DELETE FROM services WHERE project_id = 101; DELETE FROM projects WHERE id = 101; INSERT INTO projects(id, name, created_at, environment, environment_of, server_name) VALUES (101, 'p-pr-1', 'x', 'pr-1', 'p', 's2')`)
			e.exec(t, `UPDATE previews SET project_id = 101, fork = 1, approved_sha = ?, approved_at = 'x', approved_by = 1`, headSHA)
			if c.sql != "" {
				e.exec(t, c.sql)
			}
			s, err := NewScheduler(Config{Store: e.js, Run: func(context.Context, Job) error { return nil }})
			if err != nil {
				t.Fatal(err)
			}
			_, err = s.EnqueuePreviewJob(ctx, KindPreviewRead, previewStep(1), 600)
			if c.ok != (err == nil) || !c.ok && !errors.Is(err, actions.ErrDenied) {
				t.Errorf("%v", err)
			}
		})
	}
}

// With the longest build setting a build's time limit is 11,520 s once it also sends the
// image to another server.
func TestBuildAcceptsTheLongestTimeLimit(t *testing.T) {
	e := newEnv(t)
	n := newBuild(e.service(t, "web"))
	n.TimeoutS = 11520
	if _, err := e.js.EnqueueBuild(context.Background(), n); err != nil {
		t.Fatal(err)
	}
}
