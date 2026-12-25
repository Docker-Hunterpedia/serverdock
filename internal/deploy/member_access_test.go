package deploy

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/actions"
)

// Plan 0039 C: what a member is refused inside an action that he may otherwise run.

func memberSession(t *testing.T, g *svcRig, public string) actions.Actor {
	t.Helper()
	mustExec(t, g.st, `INSERT OR IGNORE INTO users(id, username, scope, created_at) VALUES (2, 'mem', 'write', 1)`)
	mustExec(t, g.st, `INSERT INTO sessions(id_hash, public_id, user_id, created_at, last_seen_at, idle_expires_at, abs_expires_at, mfa_fresh_until, ip_key, user_agent)
		VALUES (?, ?, 2, 1, 1, 9, 9, 9, 'ip', 'ua')`, []byte(strings.Repeat(public, 32)[:32]), public)
	return actions.UserSessionActor("2", public, actions.RoleMember, actions.ScopeWrite, time.Now().Add(time.Hour))
}

var memberTok = actions.TokenActor("9", actions.RoleMember, actions.ScopeWrite)

func TestAMemberCannotNameACommit(t *testing.T) {
	g := newBuildRig(t)
	g.createGit("web", nil)
	mem := memberSession(t, g.svcRig, "sess-mem")
	commit := strings.Repeat("e", 40)
	for who, a := range map[string]actions.Actor{"session": mem, "token": memberTok} {
		_, err := callAs[BuildStartOut](g.svcRig, a, "builds.start", m{"service": "p/web", "commit": commit})
		if !errors.Is(err, actions.ErrDenied) || !strings.Contains(err.Error(), "commit") {
			t.Errorf("a commit by a member's %s: %v", who, err)
		}
	}
	// The branch's newest commit is theirs to build, and a write token of an admin keeps the field.
	if _, err := callAs[BuildStartOut](g.svcRig, mem, "builds.start", m{"service": "p/web"}); err != nil {
		t.Errorf("a member's build of the branch: %v", err)
	}
	if _, err := callAs[BuildStartOut](g.svcRig, rigWrite, "builds.start", m{"service": "p/web", "commit": commit}); err != nil {
		t.Errorf("an admin's write token with a commit: %v", err)
	}
}

func addBind(t *testing.T, g *svcRig, service string) {
	t.Helper()
	mustExec(t, g.st, `INSERT INTO service_volumes(service_id, kind, host_path, target, read_only, created_at)
		SELECT id, 'bind', '/srv/bind/a', '/a', 1, 'x' FROM services WHERE name = ?`, service)
}

func TestABuildBesideABindMount(t *testing.T) {
	g := newBuildRig(t)
	g.createGit("web", nil)
	addBind(t, g.svcRig, "web")
	g.clk.t = time.Now()
	mem := memberSession(t, g.svcRig, "sess-mem")
	sess := seedSession(t, g.svcRig, "sess-adm")
	for who, a := range map[string]actions.Actor{
		"a member": mem, "a member's token": memberTok, "an admin's write token": rigWrite, "an admin token": adminTok,
		"an admin without a fresh code": actions.UserSessionActor("1", "sess-adm", actions.RoleAdmin, actions.ScopeAdmin, time.Now().Add(-time.Minute)),
	} {
		if _, err := callAs[BuildStartOut](g.svcRig, a, "builds.start", m{"service": "p/web"}); !errors.Is(err, actions.ErrDenied) {
			t.Errorf("builds.start by %s: %v", who, err)
		}
	}
	builds := func() (n int) {
		if err := g.st.R.QueryRow(`SELECT count(*) FROM builds`).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	if builds() != 0 {
		t.Fatalf("a refused build was queued")
	}
	deploys := func() (n int) {
		if err := g.st.R.QueryRow(`SELECT count(*) FROM deploys`).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	// An admin's build that outlasts the five minutes still deploys: the deploy asks who, not when.
	q, err := callAs[BuildStartOut](g.svcRig, sess, "builds.start", m{"service": "p/web"})
	if err != nil {
		t.Fatal(err)
	}
	g.clk.t = time.Now().Add(2 * time.Hour)
	if err := g.runJob(q.Job); err != nil {
		t.Fatalf("a long build of an admin: %v", err)
	}
	if deploys() != 1 {
		t.Fatalf("%d deploys", deploys())
	}
	// A webhook's build deploys as before.
	hook := actions.WebhookActor("hook:0123456789abcdef01234567", "p/web")
	q, err = callAs[BuildStartOut](g.svcRig, hook, "builds.start", m{"service": "p/web", "commit": strings.Repeat("c", 40)})
	if err != nil {
		t.Fatalf("webhook: %v", err)
	}
	if err := g.runJob(q.Job); err != nil {
		t.Fatalf("a webhook's build: %v", err)
	}
	if deploys() != 2 {
		t.Fatalf("%d deploys", deploys())
	}
}

// A bind mount added while a build runs: the deploy of a member's or a token's build is refused
// inside the enqueue's own transaction.
func TestABindMountAddedBeforeTheBuiltDeploy(t *testing.T) {
	for who, mk := range map[string]func(*buildRig) actions.Actor{
		"a member":               func(g *buildRig) actions.Actor { return memberSession(g.t, g.svcRig, "sess-mem") },
		"an admin's write token": func(*buildRig) actions.Actor { return rigWrite },
	} {
		g := newBuildRig(t)
		g.createGit("web", nil)
		a := mk(g)
		var svc int64
		if err := g.st.R.QueryRow(`SELECT id FROM services WHERE name = 'web'`).Scan(&svc); err != nil {
			t.Fatal(err)
		}
		addBind(t, g.svcRig, "web")
		_, _, err := g.e.svc.queueBuilt(context.Background(), actions.Call{Actor: a}, svc, "serverdock.invalid/s1:b1", "sha256:"+strings.Repeat("b", 64), "", builtFrom{})
		if !errors.Is(err, actions.ErrDenied) {
			t.Errorf("%s: %v", who, err)
		}
		var n int
		if err := g.st.R.QueryRow(`SELECT count(*) FROM deploys`).Scan(&n); err != nil || n != 0 {
			t.Errorf("%s: %d deploys %v", who, n, err)
		}
	}
}

// A member's rollback or promote past a bind mount is refused like a token's.
func TestAMemberIsNotTheBindPerson(t *testing.T) {
	d := &svcDeps{Now: time.Now}
	fresh := time.Now().Add(time.Hour)
	err := d.bindPerson(actions.Call{Actor: actions.UserSessionActor("2", "s", actions.RoleMember, actions.ScopeWrite, fresh)})
	if !errors.Is(err, actions.ErrDenied) || !strings.Contains(err.Error(), "administrator") {
		t.Errorf("a member: %v", err)
	}
	if err := d.bindPerson(actions.Call{Actor: actions.UserSessionActor("1", "s", actions.RoleAdmin, actions.ScopeAdmin, fresh)}); err != nil {
		t.Errorf("an admin: %v", err)
	}
	if err := d.bindPerson(actions.Call{Actor: adminTok}); !errors.Is(err, actions.ErrDenied) {
		t.Errorf("an admin token: %v", err)
	}
}

// The output of an admin's one-off command does not exist for a member.
func TestAMemberDoesNotReadAOneOffCommandsOutput(t *testing.T) {
	r := newCronRig(t)
	mustExec(t, r.st, `INSERT INTO task_runs(id, service_id, kind, state, started_at, finished_at, command_json, output) VALUES (70, ?, 'run', 'succeeded', 1, 2, '["env"]', 'SECRET=1')`, r.svc)
	mem := actions.UserSessionActor("2", "s", actions.RoleMember, actions.ScopeWrite, time.Now().Add(time.Hour))
	for who, a := range map[string]actions.Actor{"session": mem, "token": memberTok} {
		out, err := r.invoke(a, "services.command_output", m{"service": "p/web", "run": 70})
		if !errors.Is(err, actions.ErrNotFound) {
			t.Errorf("%s: %v %+v", who, err, out)
		}
	}
	if o := must2[CommandOutputOut](t, r.rrig, "services.command_output", m{"service": "p/web", "run": 70}); o.Text != "SECRET=1" {
		t.Errorf("an admin: %q", o.Text)
	}
}
