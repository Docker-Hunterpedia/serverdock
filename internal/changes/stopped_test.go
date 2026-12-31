package changes_test

import (
	"fmt"
	"strings"
	"testing"

	"github.com/Docker-Hunterpedia/serverdock/internal/changes"
	"github.com/Docker-Hunterpedia/serverdock/internal/deploy"
)

const stopWeb = `UPDATE services SET stopped_at = 'x', stop_job_id = 999999, stopped_by_kind = 'user', stopped_by_id = '1', stopped_by_admin = 1 WHERE id = 1`

var deploying = map[string]m{
	"services.deploy":   {"service": "shop/web"},
	"services.redeploy": {"service": "shop/web"},
	"services.rollback": {"service": "shop/web", "to": 1},
	"builds.start":      {"service": "shop/web"},
}

// Plan 0052, D8: an AI client says start: true to ask for a deploy of a stopped service, and
// the person who approves it is told that it starts the service.
func TestAskingToDeployAStoppedServiceSaysStart(t *testing.T) {
	for action, in := range deploying {
		t.Run(action, func(t *testing.T) {
			r := newRig(t)
			r.exec(`INSERT INTO git_sources(service_id, kind, repo_url, branch, created_at, updated_at) VALUES (1, 'git', 'https://github.com/a/b', 'main', 'x', 'x')`)
			r.exec(stopWeb)
			_, err := r.propose(asker, action, in)
			r.refused(err, deploy.StoppedNeedsStart)
			with := m{"start": true}
			for k, v := range in {
				with[k] = v
			}
			id := r.ask(action, with)
			q := r.shown(id)
			if plan := fmt.Sprint(q.Plan.Lines); !strings.Contains(plan, "Also starts it") {
				t.Errorf("the plan does not say it starts the service: %s", plan)
			}
		})
	}
}

// A service that was stopped after the request was made: the list says why it can't be
// approved.
func TestARequestForAServiceStoppedSinceIsBlocked(t *testing.T) {
	r := newRig(t)
	id := r.ask("services.redeploy", m{"service": "shop/web"})
	r.exec(stopWeb)
	q := r.shown(id)
	if q.Blocked != deploy.StoppedNeedsStart {
		t.Errorf("blocked: %q", q.Blocked)
	}
	_, err := call[changes.DecisionOut](r, r.admin, "changes.approve", m{"id": id, "digest": strings.Repeat("0", 64)})
	r.refused(err, deploy.StoppedNeedsStart)
	if r.count(`SELECT COUNT(*) FROM deploys`) != 1 {
		t.Error("a deploy was queued")
	}
}
