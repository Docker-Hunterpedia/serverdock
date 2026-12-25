package deploy

import (
	"context"
	"strings"
	"testing"

	"github.com/Docker-Hunterpedia/serverdock/internal/actions"
)

// A move and a way back run the same version on copied data: no command before or after.
func TestMoveAndGoBackRunNoCommands(t *testing.T) {
	m := newMoveRig(t)
	mustExec(t, m.st, `UPDATE services SET before_deploy_json = '{"command":["migrate"],"timeout_s":60}' WHERE id = ?`, m.old)
	var raw string
	if err := m.st.R.QueryRow(`SELECT snapshot_json FROM deploys WHERE id = ?`, m.live).Scan(&raw); err != nil {
		t.Fatal(err)
	}
	with, err := ParseSnapshot(raw)
	if err != nil {
		t.Fatal(err)
	}
	with.Before = &DeployCommand{Command: []string{"migrate"}, TimeoutS: 60}
	with.After = &DeployCommand{Command: []string{"warm"}, TimeoutS: 60}
	full, err := with.Marshal()
	if err != nil {
		t.Fatal(err)
	}
	mustExec(t, m.st, `DELETE FROM deploys`)
	mustExec(t, m.st, `INSERT INTO deploys(id, service_id, number, kind, snapshot_json, status, repo_digest, image_id, actor_kind, actor_id, created_at)
		VALUES (?, ?, 1, 'deploy', ?, 'succeeded', ?, ?, 'user', '1', 'x')`, m.live, m.old, string(full), moveDigest, "sha256:"+strings.Repeat("d", 64))
	mustExec(t, m.st, `UPDATE services SET active_deploy_id = ? WHERE id = ?`, m.live, m.old)
	if out := m.plan(t); indexOf(out.Stays, noCommandsNote) < 0 {
		t.Fatal(out.Stays)
	}
	queued := func(job int64) {
		t.Helper()
		var raw string
		if err := m.st.R.QueryRow(`SELECT snapshot_json FROM deploys WHERE job_id = ?`, job).Scan(&raw); err != nil {
			t.Fatal(err)
		}
		snap, err := ParseSnapshot(raw)
		if err != nil || snap.Before != nil || snap.After != nil {
			t.Fatal(err, snap.Before, snap.After)
		}
	}
	m.switched(t)
	var job int64
	if err := m.st.R.QueryRow(`SELECT job_id FROM app_moves`).Scan(&job); err != nil {
		t.Fatal(err)
	}
	queued(job)
	mustExec(t, m.st, `UPDATE servers SET cert_serial = '09'`)
	out, err := m.back(adminActor(), `{"service":"p-2/web","accept":["server_away"]}`)
	if err != nil {
		t.Fatal(err)
	}
	queued(out.Job)
}

// The old app of a switched move is kept for going back: every action that is not a read is
// refused on it unless it is listed, so a new action is refused too.
func TestSwitchedOldAppIsOnlyReadDeletedOrGoneBackTo(t *testing.T) {
	m := newMoveRig(t)
	m.switched(t)
	d := &svcDeps{ServiceDeps: ServiceDeps{DB: m.st}}
	in := map[string]any{"service": "p/web"}
	refused := 0
	for _, a := range m.reg.List() {
		if a.Risk == actions.RiskRead {
			continue
		}
		err := d.moveGuard(context.Background(), a.Name, in)
		if may := switchedOldMay(a.Name) || moveFree(a.Name); may != (err == nil) {
			t.Errorf("%s: %v", a.Name, err)
		}
		if err != nil {
			refused++
		}
	}
	if refused < 20 {
		t.Error("only", refused)
	}
	// Another app of the same project is not the moved one; what changes the project's apps
	// together names the moved app and the way out.
	mustExec(t, m.st, `INSERT INTO services(project_id, name, image_ref, health_kind, health_timeout_s, health_passes, strategy, drain_s, stop_grace_s, created_at, updated_at)
		SELECT project_id, 'api', image_ref, health_kind, health_timeout_s, health_passes, strategy, drain_s, stop_grace_s, 'x', 'x' FROM services WHERE id = ?`, m.old)
	for _, name := range []string{"services.restart", "services.env_set", "cron.create"} {
		if err := d.moveGuard(context.Background(), name, map[string]any{"service": "p/api"}); err != nil {
			t.Error(name, err)
		}
	}
	for _, name := range []string{"projects.clone", "environments.create"} {
		if err := d.moveGuard(context.Background(), name, map[string]any{"from": "p", "project": "p", "name": "staging"}); err != nil {
			t.Error(name, err)
		}
	}
	for _, name := range []string{"previews.settings_set", "environments.set", "templates.update"} {
		err := d.moveGuard(context.Background(), name, map[string]any{"project": "p"})
		if err == nil || !strings.Contains(err.Error(), "p/web was moved to web2 and is kept for going back: delete it or go back first") {
			t.Error(name, err)
		}
	}
	for _, name := range []string{"webhooks.create", "image_hooks.create", "services.env_set", "cron.create", "services.restart", "a.new_action"} {
		if err := d.moveGuard(context.Background(), name, in); err == nil {
			t.Error(name, "allowed")
		}
	}
}

// Two rows of an address that one app may have once are named before anything stops.
func TestGoBackNamesASecondWebhook(t *testing.T) {
	m := newMoveRig(t)
	newID := m.switched(t)
	for i, id := range []int64{m.old, newID} {
		mustExec(t, m.st, `INSERT INTO webhooks(public_id, service_id, secret, created_at) VALUES (?, ?, x'00', 'x')`, strings.Repeat("a", 23)+string(rune('0'+i)), id)
	}
	mustExec(t, m.st, `UPDATE servers SET cert_serial = '09'`)
	if _, err := m.back(adminActor(), `{"service":"p-2/web","accept":["server_away"]}`); err == nil || !strings.Contains(err.Error(), "each have a webhook") {
		t.Fatal(err)
	}
}
