package deploy

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/actions"
	"github.com/Docker-Hunterpedia/serverdock/internal/agent/dockerapi"
	"github.com/Docker-Hunterpedia/serverdock/internal/jobs"
	"github.com/Docker-Hunterpedia/serverdock/internal/statebackup"
)

// A failed move's new app is deleted by the system, with the volumes this move made and no
// other: a volume that was there under its name is somebody's data.
func TestFailedMoveDeletesOnlyWhatItMade(t *testing.T) {
	m := newMoveRig(t)
	ctx := context.Background()
	mustExec(t, m.st, `INSERT INTO service_volumes(service_id, kind, name, target, created_at) VALUES (?, 'volume', 'logs', '/logs', 'x')`, m.old)
	m.ops.volSizes = append(m.ops.volSizes, dockerapi.VolumeSize{Name: volumeName(instance, m.old, "logs", ""), Size: 1, SizeKnown: true})
	res, err := m.move()
	if err != nil {
		t.Fatal(err)
	}
	out := res.(MoveOut)
	var newID int64
	if err := m.st.R.QueryRow(`SELECT to_service_id FROM app_moves WHERE id = ?`, out.Move).Scan(&newID); err != nil {
		t.Fatal(err)
	}
	// The run makes "data"; "logs" is there already.
	data, logs := volumeName(instance, newID, "data", ""), volumeName(instance, newID, "logs", "")
	m.ops.newFails = map[string]bool{logs: true}
	rn := &run{r: m.runner, snap: Snapshot{Move: out.Move}}
	rn.svc.id = newID
	if f := rn.ensureVolume(ctx, "data", "", data); f != nil {
		t.Fatal(f.msg)
	}
	if f := rn.ensureVolume(ctx, "logs", "", logs); f == nil || !strings.Contains(f.msg, "does not know") {
		t.Fatal(f)
	}
	// Another attempt of the run takes its own volume again.
	if f := rn.ensureVolume(ctx, "data", "", data); f != nil || indexOf(m.ops.names(), "volume_must_exist:"+data) < 0 {
		t.Fatal(f, m.ops.names())
	}
	if err := jobs.CheckMoveCleanup(ctx, m.st.R, newID, out.Move); !errors.Is(err, actions.ErrDenied) {
		t.Fatal("an open move's app may be cleaned up", err)
	}
	mustExec(t, m.st, `UPDATE jobs SET state = 'failed' WHERE id = ?`, out.Job)
	// Long after the administrator's code: nobody is asked again.
	if err := SettleMoves(ctx, m.st, m.sched, 0, time.Now().Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	var job int64
	var actor string
	if err := m.st.R.QueryRow(`SELECT id, actor_kind FROM jobs WHERE kind = 'service_delete'`).Scan(&job, &actor); err != nil || actor != "system" {
		t.Fatal(actor, err)
	}
	for _, c := range []struct{ service, move int64 }{{m.old, out.Move}, {newID, out.Move + 1}} {
		if err := jobs.CheckMoveCleanup(ctx, m.st.R, c.service, c.move); !errors.Is(err, actions.ErrDenied) {
			t.Error(c, err)
		}
	}
	// A copy that failed leaves a new app too, under the same limits.
	mustExec(t, m.st, `UPDATE app_moves SET mode = 'copy'`)
	m.sched.OpenGate()
	if state := m.wait(job); state != jobs.StateSucceeded {
		t.Fatal(state)
	}
	var removed []string
	for _, c := range m.ops.names() {
		if v, ok := strings.CutPrefix(c, "volume_remove:"); ok {
			removed = append(removed, v)
		}
	}
	var left int
	if err := m.st.R.QueryRow(`SELECT count(*) FROM services WHERE id = ?`, newID).Scan(&left); err != nil || left != 0 || !slices.Equal(removed, []string{data}) {
		t.Fatal(left, err, removed)
	}
}

// A move that a restore ended may hold the only current data: the system never deletes it,
// and ids of services that the archive does not know are not given out again.
func TestRestoreKeepsMovedDataApart(t *testing.T) {
	m := newMoveRig(t)
	ctx := context.Background()
	res, err := m.move()
	if err != nil {
		t.Fatal(err)
	}
	out := res.(MoveOut)
	var newID, before, after int64
	if err := m.st.R.QueryRow(`SELECT to_service_id, (SELECT seq FROM sqlite_sequence WHERE name = 'services') FROM app_moves`).Scan(&newID, &before); err != nil {
		t.Fatal(err)
	}
	mustExec(t, m.st, `INSERT INTO meta(key, value) VALUES (?, 'x')`, statebackup.RestoredAtKey)
	if _, err := HoldRestored(ctx, m.st, time.Now()); err != nil {
		t.Fatal(err)
	}
	if err := m.st.R.QueryRow(`SELECT seq FROM sqlite_sequence WHERE name = 'services'`).Scan(&after); err != nil || after < before+1000000 {
		t.Fatal(before, after, err)
	}
	if err := jobs.CheckMoveCleanup(ctx, m.st.R, newID, out.Move); !errors.Is(err, actions.ErrDenied) {
		t.Fatal(err)
	}
}

// The new app of a failed move waits for its server: nothing is queued while it is away, it
// is queued at each sync until it is gone, and for a revoked server only the rows go.
func TestFailedMoveWaitsForItsServer(t *testing.T) {
	m := newMoveRig(t)
	ctx := context.Background()
	res, err := m.move()
	if err != nil {
		t.Fatal(err)
	}
	out := res.(MoveOut)
	var newID int64
	if err := m.st.R.QueryRow(`SELECT to_service_id FROM app_moves WHERE id = ?`, out.Move).Scan(&newID); err != nil {
		t.Fatal(err)
	}
	deletes := func() (n int) {
		if err := m.st.R.QueryRow(`SELECT count(*) FROM jobs WHERE kind = 'service_delete'`).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	away := MoveCleaner{Scheduler: m.sched, Ready: func(string) bool { return false }}
	mustExec(t, m.st, `UPDATE jobs SET state = 'failed' WHERE id = ?`, out.Job)
	if err := SettleMoves(ctx, m.st, away, 0, time.Now()); err != nil || deletes() != 0 {
		t.Fatal(err, deletes())
	}
	got, err := m.invoke(adminActor(), "services.get", map[string]any{"service": "p-2/web"})
	if err != nil || got.(ServiceOut).MoveLeft != "from a move that failed, will be removed when web2 is back" {
		t.Fatal(err, got)
	}
	if err := mayRunMove(ctx, m.st.R, newID, 0); err == nil {
		t.Fatal("it may be deployed")
	}
	for _, c := range []struct {
		server string
		want   int
	}{{"other", 0}, {"web2", 1}, {"web2", 1}} { // one queued job at a time
		if err := RetryMoveCleanup(ctx, m.st, away, c.server); err != nil || deletes() != c.want {
			t.Fatal(c.server, err, deletes())
		}
	}
	mustExec(t, m.st, `UPDATE jobs SET state = 'failed' WHERE kind = 'service_delete'`)
	if err := RetryMoveCleanup(ctx, m.st, away, "web2"); err != nil || deletes() != 2 {
		t.Fatal("not tried again", err, deletes())
	}
	mustExec(t, m.st, `UPDATE jobs SET state = 'failed' WHERE kind = 'service_delete'`)
	mustExec(t, m.st, `UPDATE servers SET state = 'revoked', cert_serial = NULL, cert_sha256 = NULL, cert_not_after = NULL`)
	if err := ForgetRevokedMoves(ctx, m.st, time.Now()); err != nil {
		t.Fatal(err)
	}
	var left int
	var reason string
	if err := m.st.R.QueryRow(`SELECT (SELECT count(*) FROM services WHERE id = ?), reason FROM app_moves`, newID).Scan(&left, &reason); err != nil ||
		left != 0 || !strings.Contains(reason, "still on that machine") || deletes() != 2 || indexOf(m.ops.names(), "volume_remove:") >= 0 {
		t.Fatal(left, reason, err, deletes())
	}
}
