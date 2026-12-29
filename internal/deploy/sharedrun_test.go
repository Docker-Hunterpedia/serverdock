package deploy

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/Docker-Hunterpedia/serverdock/internal/jobs"
)

func (c *cfgRig) lastEnv() []string {
	c.ops.mu.Lock()
	defer c.ops.mu.Unlock()
	if len(c.ops.specs) == 0 {
		return nil
	}
	return c.ops.specs[len(c.ops.specs)-1].Env
}

// Plan 0051 through the runner: the container gets the value of the snapshot's version, a
// short one too; a redeploy takes the current one and a rollback the earlier one, which only
// a signed-in administrator may ask for once it differs.
func TestSharedValuesThroughDeploys(t *testing.T) {
	c := newCfgRig(t)
	admin := seedSession(t, c.svcRig(), "runsession")
	old := sharedAt(c, "p", "3000")
	env := c.envVersion(1, envDocVar{Name: "PORT_X", Value: "${{project.PW}}", Ref: true})
	c.pointAt(env)
	run := func(job int64, want string) {
		t.Helper()
		if s := c.wait(job); s != jobs.StateSucceeded {
			t.Fatalf("job %s: %s", s, c.jobError(job))
		}
		if !slices.Contains(c.lastEnv(), want) {
			t.Fatalf("env %q lacks %s", c.lastEnv(), want)
		}
	}
	_, job := c.deploy(c.svc, sv(env, 1), func(s *Snapshot) { s.V, s.SharedProjectID = SnapshotVersion, old })
	// A change made while the deploy waits is not for it.
	sharedAt(c, "p", "changed-while-queued")
	c.sched.OpenGate()
	run(job, "PORT_X=3000")
	sharedAt(c, "p", "new-password-2")
	run(c.deployOut(c.invoke(rigWrite, "services.redeploy", m{"service": "p/web"})).Job, "PORT_X=new-password-2")
	if _, err := c.invoke(rigWrite, "services.rollback", m{"service": "p/web", "to": 1}); !denied(err) {
		t.Fatalf("a write token brought back the old value: %v", err)
	}
	mem := memberSession(t, c.svcRig(), "sess-mem")
	if _, err := c.invoke(mem, "services.rollback", m{"service": "p/web", "to": 1}); !denied(err) {
		t.Fatalf("a member brought back the old value: %v", err)
	}
	run(c.deployOut(c.invoke(admin, "services.rollback", m{"service": "p/web", "to": 1})).Job, "PORT_X=3000")
}

// A deploy that cannot fill a reference in fails before anything is made, and says which
// without a value; a preview never fills one in.
func TestSharedDeployRefusals(t *testing.T) {
	for name, tc := range map[string]struct {
		preview bool
		ids     bool
		want    string
	}{
		"a missing name": {false, false, "${{project.PW}}, which does not exist"},
		"a preview":      {true, true, "Previews cannot read shared variables"},
	} {
		t.Run(name, func(t *testing.T) {
			c := newCfgRig(t)
			id := sharedAt(c, "p", "canary-shared-value")
			if tc.preview {
				mustExec(t, c.st, `INSERT INTO previews(base_project, number, project_id, state, fork, head_ref, head_sha, event_at, provider, status_host, status_repo, expires_at, created_at, updated_at)
					SELECT 'base', 7, id, 'active', 0, 'topic', ?, 'x', 'gitea', 'git.example', 'a/b', 'x', 'x', 'x' FROM projects WHERE name = 'p'`, strings.Repeat("a", 40))
			}
			env := c.envVersion(1, envDocVar{Name: "URL", Value: "${{project.PW}}", Ref: true})
			c.pointAt(env)
			c.sched.OpenGate()
			d, job := c.deploy(c.svc, sv(env, 1), func(s *Snapshot) {
				s.V = SnapshotVersion
				if tc.ids {
					s.SharedProjectID = id
				}
			})
			c.wait(job)
			r := c.row(d)
			said := fmt.Sprintf("%+v %s", r, c.jobError(job))
			if r.status != StatusFailed || !strings.Contains(said, tc.want) || strings.Contains(said, "canary") || len(c.lastEnv()) != 0 {
				t.Fatalf("%s; env %q", said, c.lastEnv())
			}
		})
	}
}

// Systems review 2: a shared variable marks only the apps that refer to shared variables.
func TestSharedChangeLeavesOtherAppsAlone(t *testing.T) {
	for name, v := range map[string]envDocVar{"without a reference": {Name: "A", Value: "one"}, "with one": sharedRef} {
		t.Run(name, func(t *testing.T) {
			c := newCfgRig(t)
			old := sharedAt(c, "p", "old-password-1")
			env := c.envVersion(1, v)
			c.pointAt(env)
			// The live deploy is what a deploy made now would freeze.
			d := &svcDeps{}
			r, err := d.load(context.Background(), c.st.R, "p/web")
			if err != nil {
				t.Fatal(err)
			}
			f, err := loadFrozen(context.Background(), c.st.R, c.svc)
			if err != nil {
				t.Fatal(err)
			}
			if want := (sharedIDs{}); v.Ref {
				want.project = old
				if f.shared != want {
					t.Fatalf("frozen %+v", f.shared)
				}
			}
			c.fixture(1, d.snapshotOf(r, r.imageRef, f), true)
			upToDate := func() bool {
				ok, err := UpToDate(context.Background(), c.st, "p/web")
				if err != nil {
					t.Fatal(err)
				}
				return ok
			}
			if !upToDate() {
				t.Fatal("not up to date before the change")
			}
			sharedAt(c, "p", "new-password-2")
			now, err := loadFrozen(context.Background(), c.st.R, c.svc)
			if err != nil {
				t.Fatal(err)
			}
			if upToDate() == v.Ref || (now.shared == sharedIDs{}) == v.Ref {
				t.Errorf("up to date %v, ids %+v", upToDate(), now.shared)
			}
		})
	}
}
