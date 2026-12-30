package deploy

import (
	"context"
	"strings"
	"testing"

	"github.com/Docker-Hunterpedia/serverdock/internal/jobs"
)

// The upload-only token of a CI system never starts a stopped app, whatever it says.
func TestAnUploadOnlyTokenDoesNotStartAStoppedApp(t *testing.T) {
	u := newUploadRig(t)
	token := u.uploadToken("web")
	id, sum := u.send(token, "p/web")
	mustExec(t, u.st, `UPDATE services SET stopped_at = 'x', stop_job_id = 999999, stopped_by_kind = 'user', stopped_by_id = '1' WHERE name = 'web'`)
	for _, start := range []bool{false, true} {
		_, err := callAs[BuildStartOut](u.svcRig, token, "builds.start_upload", m{"service": "p/web", "upload": id, "sha256": sum, "start": start})
		wantRefused(t, err, stoppedUnattended)
	}
	if u.builds() != 0 {
		t.Error("a build was queued")
	}
}

// A build that runs while the service is stopped does not deploy when it ends: Stop is the
// newer wish (plan 0052, D4). "pressed" is the real action while the builder runs, which also
// cancels the build; "written only" leaves the cancel out, so that the check at the moment the
// deploy is queued is what refuses.
func TestABuildFromBeforeAStopDoesNotDeploy(t *testing.T) {
	for name, want := range map[string]string{"pressed": jobs.ReasonStopped, "written only": stoppedNotDeployed} {
		t.Run(name, func(t *testing.T) {
			g := newBuildRig(t)
			sess := seedSession(t, g.svcRig, "sess-stop")
			g.createGit("web", nil)
			mustExec(t, g.st, `INSERT INTO deploys(id, service_id, number, kind, status, snapshot_json, actor_kind, actor_id, created_at)
				SELECT 100, id, 100, 'deploy', 'succeeded', '{}', 'user', '1', 'x' FROM services WHERE name = 'web'`)
			mustExec(t, g.st, `UPDATE services SET active_deploy_id = 100 WHERE name = 'web'`)
			q, err := callAs[BuildStartOut](g.svcRig, sess, "builds.start", m{"service": "p/web"})
			if err != nil {
				t.Fatal(err)
			}
			mustExec(t, g.st, `UPDATE jobs SET state = 'running' WHERE id = ?`, q.Job)
			g.fb.during = func() {
				if name == "written only" {
					var id int64
					if err := g.st.R.QueryRow(`SELECT id FROM services WHERE name = 'web'`).Scan(&id); err != nil {
						t.Error(err)
					}
					markStopped(t, g.st, id)
				} else if _, err := callAs[PowerOut](g.svcRig, sess, "services.stop", m{"service": "p/web"}); err != nil {
					t.Error(err)
				}
			}
			_ = g.runJob(q.Job)
			var deploys, queued int
			var status, reason string
			if err := g.st.R.QueryRow(`SELECT (SELECT COUNT(*) FROM deploys WHERE id <> 100), (SELECT COUNT(*) FROM jobs WHERE kind = 'deploy'), status, COALESCE(reason, '') FROM builds`).
				Scan(&deploys, &queued, &status, &reason); err != nil {
				t.Fatal(err)
			}
			if deploys != 0 || queued != 0 || !strings.Contains(reason, want) {
				t.Fatalf("%d deploys, %d jobs, build %s %q", deploys, queued, status, reason)
			}
		})
	}
}

// stopsFirst presses Stop between an action's own check and its write.
type stopsFirst struct {
	BuildQueue
	stop func()
}

func (q stopsFirst) EnqueueBuild(ctx context.Context, n jobs.NewBuild) (jobs.BuildEnqueued, error) {
	q.stop()
	return q.BuildQueue.EnqueueBuild(ctx, n)
}

// A token that did not say start: true queues no build of a stopped service, also when the
// Stop comes between the action's check and the queueing: such a build would deploy, and
// start the service, at its end.
func TestAStopBesideABuildRequestIsNotOvertaken(t *testing.T) {
	for _, action := range []string{"builds.start", "builds.start_upload"} {
		t.Run(action, func(t *testing.T) {
			u := newUploadRig(t)
			in := m{"service": "p/web"}
			if action == "builds.start_upload" {
				id, sum := u.send(adminTok, "p/web")
				in = m{"service": "p/web", "upload": id, "sha256": sum}
			}
			u.e.Jobs = stopsFirst{u.e.Jobs, func() {
				mustExec(t, u.st, `UPDATE services SET stopped_at = 'x', stop_job_id = 0, stopped_by_kind = 'user', stopped_by_id = '1', stopped_by_admin = 1 WHERE name = 'web'`)
			}}
			_, err := callAs[BuildStartOut](u.svcRig, adminTok, action, in)
			wantRefused(t, err, stoppedNeedsStart)
			var n int
			if err := u.st.R.QueryRow(`SELECT COUNT(*) FROM builds`).Scan(&n); err != nil || n != 0 {
				t.Errorf("%d builds were queued (%v)", n, err)
			}
		})
	}
}
