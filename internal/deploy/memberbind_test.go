package deploy

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/actions"
)

// memberCallers: a signed-in member (whose second factor is fresh) and a member's write token.
func memberCallers(c *cfgRig) map[string]actions.Actor {
	mustExec(c.t, c.st, `INSERT OR IGNORE INTO users(id, username, scope, created_at) VALUES (2, 'mem', 'write', 1)`)
	mustExec(c.t, c.st, `INSERT INTO sessions(id_hash, public_id, user_id, created_at, last_seen_at, idle_expires_at, abs_expires_at, mfa_fresh_until, ip_key, user_agent)
		VALUES (x'aa', 'sm', 2, 1, 1, 9, 9, 9, 'ip', 'ua')`)
	return map[string]actions.Actor{
		"session": actions.UserSessionActor("2", "sm", actions.RoleMember, actions.ScopeWrite, time.Now().Add(time.Hour)),
		"token":   actions.TokenActor("9", actions.RoleMember, actions.ScopeWrite),
	}
}

func imageRef(ref string) snapMod { return func(s *Snapshot) { s.ImageRef = ref } }

func withBind(s *Snapshot) {
	s.Mounts = []SnapMount{{Kind: "bind", Source: "/srv/bind/x", Target: "/host"}}
	s.Strategy = "stop_first"
}

func refusedByBind(t *testing.T, what string, out any, err error) {
	t.Helper()
	var de *actions.DeniedError
	if !errors.As(err, &de) || de.Reason != MemberBindMessage {
		t.Errorf("%s: %+v %v", what, out, err)
	}
}

func forMembers(t *testing.T, run func(t *testing.T, c *cfgRig, mem actions.Actor)) {
	for _, who := range []string{"session", "token"} {
		t.Run(who, func(t *testing.T) {
			c := newCfgRig(t)
			run(t, c, memberCallers(c)[who])
		})
	}
}

// A tag that never ran with the mount: neither deployed nor rolled back to.
func TestAMemberCannotGetAnOldImageBesideABindMount(t *testing.T) {
	forMembers(t, func(t *testing.T, c *cfgRig, mem actions.Actor) {
		mustExec(t, c.st, `UPDATE services SET image_ref='nginx:good' WHERE id=?`, c.svc)
		c.fixture(1, snapWith(imageRef("nginx:evil")), false)
		c.fixture(2, snapWith(imageRef("nginx:good")), true)
		mustExec(t, c.st, `UPDATE deploys SET committed_at='2026-01-01T00:00:00Z' WHERE number=1`)
		c.addBind("/srv/bind/x", "/host", false)
		out, err := c.invoke(mem, "services.deploy", m{"service": "p/web", "image_ref": "nginx:evil"})
		refusedByBind(t, "deploy of another tag", out, err)
		out, err = c.invoke(mem, "services.rollback", m{"service": "p/web", "to": 1})
		refusedByBind(t, "rollback", out, err)
	})
}

// A cancelled deploy leaves the member's tag as the desired image; a later bind mount must not
// let a plain deploy run it.
func TestAMemberCannotPlainDeployADesiredImageBesideABindMount(t *testing.T) {
	forMembers(t, func(t *testing.T, c *cfgRig, mem actions.Actor) {
		mustExec(t, c.st, `UPDATE services SET image_ref='nginx:good' WHERE id=?`, c.svc)
		c.fixture(1, snapWith(imageRef("nginx:good")), true)
		out, err := c.invoke(mem, "services.deploy", m{"service": "p/web", "image_ref": "nginx:evil"})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := c.invoke(mem, "deploys.cancel", m{"service": "p/web", "number": out.(DeployOut).Deploy}); err != nil {
			t.Fatal(err)
		}
		c.addBind("/srv/bind/x", "/host", false)
		got, err := c.invoke(mem, "services.deploy", m{"service": "p/web"})
		refusedByBind(t, "plain deploy", got, err)
	})
}

// Redeploy adds the current mounts to the live image: only once an administrator has put the
// two together. A deploy pulls, so the same name may be another image: never for a member.
func TestAMemberRedeploysOnlyWhatAlreadyRunsBesideTheBindMount(t *testing.T) {
	forMembers(t, func(t *testing.T, c *cfgRig, mem actions.Actor) {
		mustExec(t, c.st, `UPDATE services SET image_ref='nginx:evil' WHERE id=?`, c.svc)
		c.fixture(1, snapWith(imageRef("nginx:evil")), true)
		c.addBind("/srv/bind/x", "/host", false)
		for _, a := range []string{"services.redeploy", "services.deploy"} {
			out, err := c.invoke(mem, a, m{"service": "p/web"})
			refusedByBind(t, a+" before the mount ran", out, err)
		}
		c.fixture(20, snapWith(func(s *Snapshot) { s.ImageRef = "nginx:evil"; withBind(s) }), true)
		out, err := c.invoke(mem, "services.deploy", m{"service": "p/web"})
		refusedByBind(t, "a deploy of the live name", out, err)
		if _, err := c.invoke(mem, "services.redeploy", m{"service": "p/web"}); err != nil {
			t.Errorf("redeploy of the live version: %v", err)
		}
	})
}

// The same name, an older image: the image id counts too.
func TestAMemberCannotRollBackToAnOlderImageOfTheSameTag(t *testing.T) {
	forMembers(t, func(t *testing.T, c *cfgRig, mem actions.Actor) {
		c.fixture(1, snapWith(nil), false)
		c.fixture(2, snapWith(withBind), true)
		mustExec(t, c.st, `UPDATE deploys SET image_id = 'sha256:' || substr(hex(zeroblob(32)),1,64) WHERE number = 1`)
		c.addBind("/srv/bind/x", "/host", false)
		out, err := c.invoke(mem, "services.rollback", m{"service": "p/web", "to": 1})
		refusedByBind(t, "rollback", out, err)
	})
}

// A job queued before the mount was saved runs its own snapshot, which does not have it.
func TestAJobQueuedBeforeTheBindMountDoesNotGetIt(t *testing.T) {
	forMembers(t, func(t *testing.T, c *cfgRig, mem actions.Actor) {
		mustExec(t, c.st, `UPDATE services SET image_ref='nginx:good' WHERE id=?`, c.svc)
		c.fixture(1, snapWith(imageRef("nginx:good")), true)
		out, err := c.invoke(mem, "services.deploy", m{"service": "p/web", "image_ref": "nginx:other"})
		if err != nil {
			t.Fatal(err)
		}
		c.addBind("/srv/bind/x", "/host", false)
		if s := c.numbered(out.(DeployOut).Deploy); len(s.Mounts) != 0 {
			t.Errorf("the queued snapshot has mounts: %+v", s.Mounts)
		}
	})
}

// A build can outlast a role change: what an administrator started, a member may not finish.
func TestADemotedAdministratorsBuildDoesNotQueueItsDeploy(t *testing.T) {
	g := newBuildRig(t)
	g.createGit("web", nil)
	mustExec(t, g.st, `INSERT OR IGNORE INTO users(id, username, scope, created_at) VALUES (7, 'was', 'write', 1)`)
	var svc int64
	if err := g.st.R.QueryRow(`SELECT id FROM services WHERE name = 'web'`).Scan(&svc); err != nil {
		t.Fatal(err)
	}
	a := actions.UserActor("7", actions.RoleAdmin, actions.ScopeAdmin, time.Now().Add(time.Hour))
	queue := func() error {
		_, _, err := g.e.svc.queueBuilt(context.Background(), actions.Call{Actor: a}, svc, "serverdock.invalid/s1:b1", "sha256:"+strings.Repeat("b", 64), "", builtFrom{})
		return err
	}
	if err := queue(); !errors.Is(err, actions.ErrDenied) || !strings.Contains(err.Error(), "role") {
		t.Errorf("demoted: %v", err)
	}
	mustExec(t, g.st, `UPDATE users SET scope = 'admin' WHERE id = 7`)
	if err := queue(); err != nil {
		t.Errorf("still an administrator: %v", err)
	}
}

// Saving a folder says what will first run beside it, when that is not what runs now.
func TestSavingABindMountNamesTheImageOfTheNextDeploy(t *testing.T) {
	g := newVolRig(t)
	open(t, g.r)
	g.create("shop", "api", nil)
	var svc, dep int64
	if err := g.st.R.QueryRow(`SELECT id FROM services WHERE name = 'api'`).Scan(&svc); err != nil {
		t.Fatal(err)
	}
	mustExec(t, g.st, `INSERT INTO deploys(service_id, number, kind, snapshot_json, status, committed_at, actor_kind, actor_id, created_at)
		VALUES (?, 9, 'deploy', '{"image_ref":"nginx:good"}', 'succeeded', 'x', 'user', '1', 'x')`, svc)
	if err := g.st.R.QueryRow(`SELECT id FROM deploys WHERE service_id = ? AND number = 9`, svc).Scan(&dep); err != nil {
		t.Fatal(err)
	}
	mustExec(t, g.st, `UPDATE services SET active_deploy_id = ?, image_ref = 'nginx:evil' WHERE id = ?`, dep, svc)
	out, err := g.set("shop/api", bind("/srv/bind/x", "/host", false))
	if err != nil || !strings.Contains(out.Notice, "The next deploy runs nginx:evil") {
		t.Errorf("another image wanted: %q %v", out.Notice, err)
	}
	mustExec(t, g.st, `UPDATE services SET image_ref = 'nginx:good' WHERE id = ?`, svc)
	out, err = g.set("shop/api", bind("/srv/bind/x", "/host", false))
	if err != nil || strings.Contains(out.Notice, "The next deploy runs") {
		t.Errorf("the live image: %q %v", out.Notice, err)
	}
}
