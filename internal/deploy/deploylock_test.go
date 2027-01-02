package deploy

import (
	"context"
	"errors"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/actions"
	"github.com/Docker-Hunterpedia/serverdock/internal/jobs"
)

const lockReason = "No deploys before the fair"

// lockRig is a service with one live version and the service actions; its queue stands still.
func lockRig(t *testing.T) *rrig {
	t.Helper()
	g := newRRig(t)
	g.start(false)
	g.services()
	g.liveVia()
	g.stop() // nothing runs from here: the queue is what a lock meets
	mustExec(t, g.st, `INSERT OR IGNORE INTO users(id, username, created_at) VALUES (1, 'anna', 1), (2, 'omar', 1)`)
	return g
}

func (g *rrig) lock(a actions.Actor, reason string) (LockDeploysOut, error) {
	g.t.Helper()
	out, err := g.invoke(a, "services.lock_deploys", m{"service": "p/web", "reason": reason})
	if err != nil {
		return LockDeploysOut{}, err
	}
	return out.(LockDeploysOut), nil
}

func (g *rrig) unlock(a actions.Actor) error {
	g.t.Helper()
	_, err := g.invoke(a, "services.unlock_deploys", m{"service": "p/web"})
	return err
}

func (g *rrig) lockOf() *LockOut {
	g.t.Helper()
	out, err := g.invoke(stopAdmin, "services.get", m{"service": "p/web"})
	if err != nil {
		g.t.Fatal(err)
	}
	return out.(ServiceOut).Lock
}

func (g *rrig) queueDeployOf(kind string, source int64, admin bool) jobs.Enqueued {
	g.t.Helper()
	raw, _ := baseSnap().Marshal()
	q, err := g.js.EnqueueDeploy(context.Background(), jobs.NewDeploy{ServiceID: g.svc, Kind: kind, SourceDeployID: source, ByAdmin: admin,
		Snapshot: raw, Settings: baseSnap().Settings(), Actor: jobs.ActorOf(rigWrite)})
	if err != nil {
		g.t.Fatal(err)
	}
	return q
}

func (g *rrig) queueBuildOf() jobs.BuildEnqueued {
	g.t.Helper()
	q, err := g.js.EnqueueBuild(context.Background(), jobs.NewBuild{ServiceID: g.svc, Ref: "main", Trigger: jobs.TriggerUser, Actor: jobs.ActorOf(rigWrite), TimeoutS: 600})
	if err != nil {
		g.t.Fatal(err)
	}
	return q
}

func (g *rrig) deployStatus(id int64) (status, reason string) {
	g.t.Helper()
	if err := g.st.R.QueryRow(`SELECT status, COALESCE(reason, '') FROM deploys WHERE id = ?`, id).Scan(&status, &reason); err != nil {
		g.t.Fatal(err)
	}
	return status, reason
}

// D4, each row: what is queued ends, what runs goes on, a queued rollback stays.
func TestALockCancelsWhatIsQueued(t *testing.T) {
	t.Run("queued deploy and build, and a retry that waits", func(t *testing.T) {
		g := lockRig(t)
		build := g.queueBuildOf()
		dep := g.queueDeployOf("deploy", 0, false)
		mustExec(t, g.st, `UPDATE jobs SET attempt = 2, run_after = '2999-01-01T00:00:00Z' WHERE id = ?`, dep.JobID)
		out, err := g.lock(stopMember, lockReason)
		if err != nil {
			t.Fatal(err)
		}
		if !slices.Equal(out.CancelledDeploys, []int{dep.Number}) || !slices.Equal(out.CancelledBuilds, []int{build.Number}) || out.RunningDeploy != 0 {
			t.Errorf("%+v", out)
		}
		for _, job := range []int64{dep.JobID, build.JobID} {
			if s := g.jobState(job); s != jobs.StateCancelled {
				t.Errorf("job %d is %s", job, s)
			}
		}
		if status, reason := g.deployStatus(dep.DeployID); status != "cancelled" || reason != jobs.ReasonLocked {
			t.Errorf("deploy: %s %q", status, reason)
		}
	})
	t.Run("a queued rollback stays", func(t *testing.T) {
		g := lockRig(t)
		var live int64
		if err := g.st.R.QueryRow(`SELECT active_deploy_id FROM services WHERE id = ?`, g.svc).Scan(&live); err != nil {
			t.Fatal(err)
		}
		q := g.queueDeployOf("rollback", live, false)
		out, err := g.lock(stopAdmin, lockReason)
		if err != nil || len(out.CancelledDeploys) != 0 {
			t.Fatal(out, err)
		}
		if s := g.jobState(q.JobID); s != jobs.StateQueued {
			t.Errorf("the rollback is %s", s)
		}
	})
	// The database lets one job of a service run, so each is tried alone.
	for _, kind := range []string{"deploy", "build"} {
		t.Run("a running "+kind+" goes on", func(t *testing.T) {
			g := lockRig(t)
			var job int64
			var number int
			if kind == "build" {
				q := g.queueBuildOf()
				job, number = q.JobID, q.Number
			} else {
				q := g.queueDeployOf("deploy", 0, false)
				job, number = q.JobID, q.Number
			}
			mustExec(t, g.st, `UPDATE jobs SET state = 'running' WHERE id = ?`, job)
			out, err := g.lock(stopAdmin, lockReason)
			if err != nil {
				t.Fatal(err)
			}
			want := LockDeploysOut{Service: "p/web", RunningDeploy: number}
			if kind == "build" {
				want = LockDeploysOut{Service: "p/web", RunningBuild: number}
			}
			if !reflect.DeepEqual(out, want) {
				t.Errorf("%+v", out)
			}
			var flagged bool
			if err := g.st.R.QueryRow(`SELECT state <> 'running' OR cancel_requested <> 0 FROM jobs WHERE id = ?`, job).Scan(&flagged); err != nil || flagged {
				t.Error(flagged, err)
			}
		})
	}
	for name, prepare := range map[string]func(g *rrig){
		"data deploy": func(g *rrig) {
			q := g.queueDeployOf("deploy", 0, false)
			mustExec(g.t, g.st, `UPDATE jobs SET kind = 'data_deploy' WHERE id = ?`, q.JobID)
		},
		"move": func(g *rrig) {
			mustExec(g.t, g.st, `INSERT INTO app_moves(mode, from_service_id, from_ref, from_deploy_id, to_service_id, to_ref, to_server, to_instance, to_cert_serial, state, choices_json, max_hold_min, actor_kind, actor_id, created_at, swap_names)
				VALUES ('move', ?, 'p/web', 1, NULL, 'p-2/web', 'web2', 'i', '09', 'preparing', '{}', 10, 'user', '1', 'x', 0)`, g.svc)
		},
	} {
		t.Run("refused during a "+name, func(t *testing.T) {
			g := lockRig(t)
			prepare(g)
			// The action (the move's guard speaks first for a move) and the transaction both refuse.
			if _, err := g.lock(stopAdmin, lockReason); !errors.Is(err, actions.ErrConflict) {
				t.Fatalf("%v", err)
			}
			if _, err := g.sched.LockDeploys(context.Background(), jobs.NewLock{ServiceID: g.svc, Reason: "x", By: "1", ByAdmin: true}); err == nil || err.Error() != jobs.LockBusyMessage {
				t.Fatalf("%v", err)
			}
			var locked bool
			if err := g.st.R.QueryRow(`SELECT locked_at IS NOT NULL FROM services WHERE id = ?`, g.svc).Scan(&locked); err != nil || locked {
				t.Error("locked", locked, err)
			}
		})
	}
}

// D5: who may set and lift it.
func TestWhoMayLockAndLift(t *testing.T) {
	var denied *actions.DeniedError
	g := lockRig(t)
	if _, err := g.lock(stopMember, "member"); err != nil {
		t.Fatal(err)
	}
	if l := g.lockOf(); l == nil || l.ByAdmin || l.By != "omar" || l.Reason != "member" {
		t.Fatalf("%+v", l)
	}
	since := g.lockOf().At
	if err := g.unlock(stopMember); err != nil {
		t.Fatal("a member lifts a member's lock:", err)
	}
	if err := g.unlock(stopMember); !errors.Is(err, actions.ErrConflict) {
		t.Error("lifted twice:", err)
	}
	// An administrator takes over a member's lock; it keeps its date.
	if _, err := g.lock(stopMember, "member"); err != nil {
		t.Fatal(err)
	}
	since = g.lockOf().At
	time.Sleep(1100 * time.Millisecond)
	if _, err := g.lock(stopAdmin, "admin"); err != nil {
		t.Fatal(err)
	}
	if l := g.lockOf(); !l.ByAdmin || l.By != "anna" || l.Reason != "admin" || l.At != since {
		t.Fatalf("%+v, since %s", l, since)
	}
	// A member whose page is older than the lock: neither lock again nor lift, and nothing changes.
	_, err := g.lock(stopMember, "mine now")
	if !errors.As(err, &denied) || denied.Reason != jobs.LockAdminMessage {
		t.Error("lock again:", err)
	}
	if err := g.unlock(stopMember); !errors.As(err, &denied) || denied.Reason != jobs.LockAdminMessage {
		t.Error("lift:", err)
	}
	if l := g.lockOf(); !l.ByAdmin || l.By != "anna" || l.Reason != "admin" {
		t.Errorf("%+v", l)
	}
	// No token, whatever its scope, and no AI client.
	for name, a := range map[string]actions.Actor{
		"write token": rigWrite, "admin token": adminTok, "mcp": actions.MCPActor("9", actions.RoleAdmin),
		"webhook": actions.WebhookActor("w", "p/web"),
	} {
		if _, err := g.lock(a, "x"); !errors.As(err, &denied) {
			t.Error(name, "locked:", err)
		}
		if err := g.unlock(a); !errors.As(err, &denied) {
			t.Error(name, "lifted:", err)
		}
	}
	if err := g.unlock(stopAdmin); err != nil {
		t.Fatal(err)
	}
	if g.lockOf() != nil {
		t.Error("still locked")
	}
}

// Who set the lock is named to a signed-in person only, as in the deploy list.
func TestTheNameOfWhoLockedIsForPeople(t *testing.T) {
	g := lockRig(t)
	if _, err := g.lock(stopAdmin, lockReason); err != nil {
		t.Fatal(err)
	}
	for _, action := range []string{"services.get", "services.list"} {
		for a, want := range map[*actions.Actor]string{&stopMember: "anna", &rigRead: ""} {
			out, err := g.invoke(*a, action, m{})
			if action == "services.get" {
				out, err = g.invoke(*a, action, m{"service": "p/web"})
			}
			if err != nil {
				t.Fatal(err)
			}
			var l *LockOut
			if action == "services.get" {
				l = out.(ServiceOut).Lock
			} else {
				l = out.(ServicesOut).Services[0].Lock
			}
			if l == nil || l.By != want || l.Reason != lockReason {
				t.Errorf("%s: %+v, want by %q", action, l, want)
			}
		}
	}
}

// A push and a lock at once: whichever the database takes first, no queued deploy is left on
// a locked service.
func TestAPushAndALockAtOnce(t *testing.T) {
	g := lockRig(t)
	raw, _ := baseSnap().Marshal()
	push := func() error {
		_, err := g.js.EnqueueDeploy(context.Background(), jobs.NewDeploy{ServiceID: g.svc, Kind: "deploy", Snapshot: raw, Settings: baseSnap().Settings(), Actor: jobs.ActorOf(rigWrite)})
		return err
	}
	check := func(i int, err error) {
		t.Helper()
		var le *jobs.LockedError
		if err != nil && !errors.As(err, &le) {
			t.Fatal(i, err)
		}
		var queued int
		if qerr := g.st.R.QueryRow(`SELECT COUNT(*) FROM jobs WHERE lock_key = ? AND state = 'queued'`, jobs.LockKey(g.svc)).Scan(&queued); qerr != nil || queued != 0 {
			t.Fatal(i, "queued on a locked service:", queued, qerr)
		}
		if uerr := g.unlock(stopAdmin); uerr != nil {
			t.Fatal(i, uerr)
		}
	}
	// Both orders, one after the other.
	if err := push(); err != nil {
		t.Fatal(err)
	}
	if out, err := g.lock(stopAdmin, lockReason); err != nil || len(out.CancelledDeploys) != 1 {
		t.Fatal("push first:", out, err)
	}
	check(0, nil)
	if _, err := g.lock(stopAdmin, lockReason); err != nil {
		t.Fatal(err)
	}
	var le *jobs.LockedError
	err := push()
	if !errors.As(err, &le) {
		t.Fatal("lock first:", err)
	}
	check(0, err)
	// And a hundred times at once.
	for i := 1; i <= 100; i++ {
		var wg sync.WaitGroup
		var pushed, locked error
		wg.Add(2)
		go func() { defer wg.Done(); pushed = push() }()
		go func() { defer wg.Done(); _, locked = g.lock(stopAdmin, lockReason) }()
		wg.Wait()
		if locked != nil {
			t.Fatal(i, locked)
		}
		check(i, pushed)
	}
}

// D6: one line, 1 to 200 characters, no control or direction-changing characters. Text that
// looks like markup is text.
func TestTheReasonOfALock(t *testing.T) {
	g := lockRig(t)
	arabic := strings.Repeat("ع", LockReasonMax)
	for _, ok := range []string{"x", strings.Repeat("a", 200), arabic, "<script>alert(1)</script>", "[see](https://example.com) **now**"} {
		if _, err := g.lock(stopAdmin, ok); err != nil {
			t.Errorf("%.40q: %v", ok, err)
		} else if got := g.lockOf().Reason; got != ok {
			t.Errorf("kept %q", got)
		}
	}
	for _, bad := range []string{"", "   ", strings.Repeat("a", 201), arabic + "ع", "two\nlines", "tab\there", "bell\a", "turn \u202e around",
		"mark \u200f here", "zero\u200bwidth", "line\u2028separator", "bad \xff byte"} {
		if err := checkLockReason(bad); err == nil {
			t.Errorf("%.40q was taken", bad)
		}
		if _, err := g.lock(stopAdmin, bad); bad != "bad \xff byte" && !errors.Is(err, actions.ErrInvalidInput) {
			t.Errorf("%.40q: %v", bad, err)
		}
	}
}

// The guards of moves, adoptions and previews know the two actions.
func TestALockIsRefusedForAPreviewAndAHeldApp(t *testing.T) {
	t.Run("preview", func(t *testing.T) {
		g := lockRig(t)
		mustExec(t, g.st, `INSERT INTO previews(project_id, base_project, number, state, fork, head_ref, head_sha, event_at, created_at, updated_at, provider, status_host, status_repo, expires_at)
			VALUES ((SELECT project_id FROM services WHERE id = ?), 'other', 1, 'active', 0, 'b', printf('%040d', 1), 'x', 'x', 'x', 'github', 'github.com', 'a/b', 'x')`, g.svc)
		RegisterPreviewGuard(g.reg, g.st)
		if _, err := g.lock(stopAdmin, lockReason); err == nil || !strings.Contains(err.Error(), "preview") {
			t.Error(err)
		}
	})
	t.Run("adoption", func(t *testing.T) {
		g := lockRig(t)
		holdService(t, g.st, g.svc, "returning")
		if _, err := g.lock(stopAdmin, lockReason); err == nil || !strings.Contains(err.Error(), "shop") {
			t.Error(err)
		}
	})
}
