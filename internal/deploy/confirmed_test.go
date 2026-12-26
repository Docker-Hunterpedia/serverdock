package deploy

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"testing"

	"github.com/Docker-Hunterpedia/serverdock/internal/actions"
)

// What a person confirms is what is done: a request that names what it was shown is refused
// with 409 when that is no longer so, and a session cannot leave it out where data or another
// program is at stake.

func wantConflictCode(t *testing.T, err error, code string) {
	t.Helper()
	var ce *actions.UserError
	if !errors.Is(err, actions.ErrConflict) || !errors.As(err, &ce) || ce.Code != code {
		t.Fatalf("want a conflict %s, got %v", code, err)
	}
}

func TestDeleteTakesOnlyTheVolumesSeen(t *testing.T) {
	v := newVolumeDelRig(t)
	del := func(in m) error {
		in["service"], in["delete_volumes"] = "p/web", true
		raw, _ := json.Marshal(in)
		_, err := v.reg.Invoke(context.Background(), v.sess, "services.delete", raw, actions.Options{Confirm: "p/web"})
		return err
	}
	wantConflictCode(t, del(m{}), CodeVolumesChanged)                                    // a page that does not say
	wantConflictCode(t, del(m{"volumes": []string{"data"}}), CodeVolumesChanged)         // one appeared since
	wantConflictCode(t, del(m{"volumes": []string{"data", "gone"}}), CodeVolumesChanged) // another set
	var jobs int
	if err := v.st.R.QueryRow(`SELECT count(*) FROM jobs`).Scan(&jobs); err != nil || jobs != 0 {
		t.Fatal("a refused delete queued something", jobs, err)
	}
	if err := del(m{"volumes": []string{"old-logs", "data"}}); err != nil {
		t.Fatal(err)
	}
}

// liveNumber is the number of ref's live deploy, as a page shows it (0: none).
func (c *cfgRig) liveNumber(ref string) (n int) {
	c.t.Helper()
	err := c.st.R.QueryRow(`SELECT d.number FROM services s JOIN projects p ON p.id = s.project_id JOIN deploys d ON d.id = s.active_deploy_id
		WHERE p.name || '/' || s.name = ?`, ref).Scan(&n)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		c.t.Fatal(err)
	}
	return n
}

func TestPromoteAndRedeployTakeOnlyTheLiveDeploySeen(t *testing.T) {
	r := newProgRig(t)
	n := r.run("p-staging", "nginx:2")
	r.run("p", "nginx:1")
	promote := func(a actions.Actor, deploy int) error {
		in := m{"from": "p-staging/web", "to": "p/web", "ack_other_image": true, "deploy": deploy}
		_, err := r.do(a, "services.promote", in)
		return err
	}
	wantConflictCode(t, promote(adminActor(), n+1), CodeLiveChanged)
	wantConflictCode(t, promote(adminTok, n+1), CodeLiveChanged)
	wantConflictCode(t, promote(adminActor(), 0), CodeLiveChanged) // a page that does not say
	wantConflictCode(t, promote(adminTok, 0), CodeLiveChanged)     // an acknowledgement of no version
	_, err := r.do(rigWrite, "services.redeploy", m{"service": "p-staging/web", "deploy": n + 1})
	wantConflictCode(t, err, CodeLiveChanged)
	if err := promote(adminActor(), n); err != nil {
		t.Fatal(err)
	}
}

// An environment's delete takes only the volumes its dialog listed, the detached ones too, and
// a difference at any service leaves every service where it was.
func TestEnvironmentDeleteTakesOnlyTheVolumesSeen(t *testing.T) {
	g := newSvcRig(t, withJobs, func(d *ServiceDeps) { d.Box = testBox(t, 7) })
	open(t, g.r)
	g.create("shop", "web", nil)
	g.create("shop", "worker", nil)
	if _, err := g.newEnvironment(nil); err != nil {
		t.Fatal(err)
	}
	volume := func(service, name string, detached any) {
		mustExec(t, g.st, `INSERT INTO service_volumes(service_id, kind, name, target, read_only, detached_at, created_at)
			SELECT s.id, 'volume', ?, '/' || ?, 0, ?, 'x' FROM services s JOIN projects p ON p.id = s.project_id WHERE p.name = 'shop-staging' AND s.name = ?`, name, name, detached, service)
	}
	volume("worker", "data", nil)
	volume("worker", "old", "x")
	del := func(volumes []string) error {
		in := m{"project": "shop-staging", "services": []string{"web", "worker"}, "delete_volumes": true}
		if volumes != nil {
			in["volumes"] = volumes
		}
		raw, _ := json.Marshal(in)
		_, err := g.reg.Invoke(context.Background(), adminActor(), "environments.delete", raw, actions.Options{Confirm: "shop-staging"})
		return err
	}
	wantConflictCode(t, del(nil), CodeVolumesChanged)                     // a page that does not say
	wantConflictCode(t, del([]string{}), CodeVolumesChanged)              // the second service's are missing
	wantConflictCode(t, del([]string{"worker/data"}), CodeVolumesChanged) // the detached one
	wantConflictCode(t, del([]string{"web/x", "worker/data", "worker/old"}), CodeVolumesChanged)
	if n := countRows(t, g.st, "jobs"); n != 0 {
		t.Fatalf("a refused delete queued %d jobs", n)
	}
	if err := del([]string{"worker/old", "worker/data"}); err != nil {
		t.Fatal(err)
	}
	if n := countRows(t, g.st, "jobs"); n != 2 {
		t.Fatalf("%d jobs", n)
	}
}
