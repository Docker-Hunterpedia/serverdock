package deploy

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strconv"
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
	m.deployed(t)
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

// A move that a restore ended may hold the only current data: the system never deletes it.
// The id counter is the restore command's and stays where that put it
// (statebackup: TestRestoreTwiceNeverRepeatsAnID).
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
	if err := m.st.R.QueryRow(`SELECT seq FROM sqlite_sequence WHERE name = 'services'`).Scan(&after); err != nil || after != before {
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
		if _, err := RetryMoveCleanup(ctx, m.st, away, c.server); err != nil || deletes() != c.want {
			t.Fatal(c.server, err, deletes())
		}
	}
	mustExec(t, m.st, `UPDATE jobs SET state = 'failed' WHERE kind = 'service_delete'`)
	if _, err := RetryMoveCleanup(ctx, m.st, away, "web2"); err != nil || deletes() != 2 {
		t.Fatal("not tried again", err, deletes())
	}
	mustExec(t, m.st, `UPDATE jobs SET state = 'failed' WHERE kind = 'service_delete'`)
	mustExec(t, m.st, `UPDATE servers SET state = 'revoked', cert_serial = NULL, cert_sha256 = NULL, cert_not_after = NULL`)
	if err := ForgetRevokedMoves(ctx, m.st, "", time.Now()); err != nil {
		t.Fatal(err)
	}
	var left int
	var reason string
	if err := m.st.R.QueryRow(`SELECT (SELECT count(*) FROM services WHERE id = ?), reason FROM app_moves`, newID).Scan(&left, &reason); err != nil ||
		left != 0 || !strings.Contains(reason, "still on the machine") || deletes() != 2 || indexOf(m.ops.names(), "volume_remove:") >= 0 {
		t.Fatal(left, reason, err, deletes())
	}
}

// failedMove is a move whose job ended badly, and the new app it left.
func failedMove(t *testing.T) (m *moveRig, move, job, newID int64) {
	t.Helper()
	m = newMoveRig(t)
	res, err := m.move()
	if err != nil {
		t.Fatal(err)
	}
	move, job = res.(MoveOut).Move, res.(MoveOut).Job
	if err := m.st.R.QueryRow(`SELECT to_service_id FROM app_moves WHERE id = ?`, move).Scan(&newID); err != nil {
		t.Fatal(err)
	}
	mustExec(t, m.st, `UPDATE jobs SET state = 'failed' WHERE id = ?`, job)
	mustExec(t, m.st, `UPDATE app_moves SET state = 'failed'`)
	return m, move, job, newID
}

// Each check of the clean-up holds by itself: what may be queued, what a job may run, what is
// looked at again under the lock, and which volumes are the move's.
func TestMoveCleanupChecksEachHold(t *testing.T) {
	ctx := context.Background()
	m, move, deployJob, newID := failedMove(t)
	left := func() int {
		t.Helper()
		all, err := leftApps(ctx, m.st, "")
		if err != nil {
			t.Fatal(err)
		}
		return len(all)
	}
	if left() != 1 {
		t.Fatal("not left")
	}
	mustExec(t, m.st, `UPDATE jobs SET state = 'queued' WHERE id = ?`, deployJob)
	if left() != 0 {
		t.Fatal("tried beside a queued job")
	}
	mustExec(t, m.st, `UPDATE jobs SET state = 'failed' WHERE id = ?`, deployJob)
	var denied *actions.DeniedError
	if _, err := m.runner.moveCleanup(ctx, actions.Call{}, deployJob); !errors.As(err, &denied) {
		t.Fatal("a job that is no clean-up", err)
	}
	mustExec(t, m.st, `INSERT INTO spare_volumes(service_id, volume, part, state, reason, target, created_at, since) VALUES (?, 'other', '', 'ready', 'restore', '/o', 'x', 'x')`, newID)
	made, is, err := madeByMove(ctx, m.st.R, newID)
	if err != nil || !is || made["other"] {
		t.Fatal(made, is, err)
	}
	d, err := m.sched.EnqueueMoveCleanup(ctx, jobs.NewDelete{ServiceID: newID, Target: "p-2/web"}, move)
	if err != nil {
		t.Fatal(err)
	}
	mustExec(t, m.st, `UPDATE app_moves SET reason_code = 'restored'`)
	if _, is, err := madeByMove(ctx, m.st.R, newID); err != nil || is {
		t.Fatal("a restored move's volumes are a person's to judge", err)
	}
	if left() != 0 {
		t.Fatal("a restored move is tried again")
	}
	if _, err := m.runner.moveCleanup(ctx, actions.Call{}, d.JobID); !errors.Is(err, actions.ErrDenied) {
		t.Fatal("run", err)
	}
	if _, err := m.runner.runDelete(context.WithValue(ctx, cleanupKey{}, move), actions.Call{}, d.JobID); !errors.Is(err, actions.ErrDenied) {
		t.Fatal("under the lock", err)
	}
	mustExec(t, m.st, `UPDATE jobs SET state = 'failed' WHERE id = ?`, d.JobID)
	if _, err := m.sched.EnqueueMoveCleanup(ctx, jobs.NewDelete{ServiceID: newID, Target: "p-2/web"}, move); !errors.Is(err, actions.ErrDenied) {
		t.Fatal("queue", err)
	}
}

// A server that is another machine now would say "already gone" of data that stays: the rows
// go, with the logs, and the move says what was left.
func TestFailedMoveOnAnotherMachineIsForgotten(t *testing.T) {
	ctx := context.Background()
	m, move, _, newID := failedMove(t)
	logs := t.TempDir()
	dir := filepath.Join(logs, strconv.FormatInt(newID, 10))
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	mustExec(t, m.st, `UPDATE servers SET instance_id = 'cccccccccccccccc'`)
	if err := jobs.CheckMoveCleanup(ctx, m.st.R, newID, move); !errors.Is(err, actions.ErrDenied) {
		t.Fatal(err)
	}
	if _, err := RetryMoveCleanup(ctx, m.st, MoveCleaner{Scheduler: m.sched, LogRoot: logs}, "web2"); err != nil {
		t.Fatal(err)
	}
	var left, deletes int
	var reason string
	if err := m.st.R.QueryRow(`SELECT (SELECT count(*) FROM services WHERE id = ?), (SELECT count(*) FROM jobs WHERE kind = 'service_delete'), reason FROM app_moves`, newID).
		Scan(&left, &deletes, &reason); err != nil || left != 0 || deletes != 0 || !strings.Contains(reason, "still on the machine") {
		t.Fatal(left, deletes, reason, err)
	}
	if _, err := os.Stat(dir); !os.IsNotExist(err) {
		t.Fatal("the logs stay", err)
	}
}

// A move's volume is never removed by the pass that removes a failed restore's.
func TestSparePassLeavesAMovesVolume(t *testing.T) {
	m, _, _, newID := failedMove(t)
	mustExec(t, m.st, `UPDATE spare_volumes SET state = 'failed' WHERE service_id = ? AND reason = 'move'`, newID)
	mustExec(t, m.st, `DELETE FROM service_volumes WHERE service_id = ?`, newID)
	var removed []string
	ops := removeFunc(func(name string) { removed = append(removed, name) })
	if err := CleanSpares(context.Background(), m.st, ops, instance, []int64{newID}, nil, m.runner.cfg.Log); err != nil || len(removed) != 0 {
		t.Fatal(err, removed)
	}
}

type removeFunc func(name string)

func (f removeFunc) VolumeRemove(_ context.Context, name string, _ int64) error { f(name); return nil }

// The helper of a cut transfer can still hold a volume that the move made: the delete looks a
// few times, and if it stays held keeps the app's rows, to be tried again.
func TestFailedMoveCleanupWaitsForAHeldVolume(t *testing.T) {
	tries, wait := leftTries, leftWait
	leftTries, leftWait = 3, time.Millisecond
	t.Cleanup(func() { leftTries, leftWait = tries, wait })
	for name, heldFor := range map[string]int{"let go": 2, "stays held": 100} {
		t.Run(name, func(t *testing.T) {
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
			data := volumeName(instance, newID, "data", "")
			rn := &run{r: m.runner, snap: Snapshot{Move: out.Move}}
			rn.svc.id = newID
			if f := rn.ensureVolume(ctx, "data", "", data); f != nil {
				t.Fatal(f.msg)
			}
			asked := 0
			m.ops.volInUse, m.ops.vols = map[string]bool{data: true}, map[string]int64{data: newID}
			m.ops.volRemoveFn = func(string) error {
				if asked++; asked > heldFor {
					m.ops.mu.Lock()
					delete(m.ops.volInUse, data)
					m.ops.mu.Unlock()
				}
				return nil
			}
			mustExec(t, m.st, `UPDATE jobs SET state = 'failed' WHERE id = ?`, out.Job)
			if err := SettleMoves(ctx, m.st, m.sched, 0, time.Now()); err != nil {
				t.Fatal(err)
			}
			var job int64
			if err := m.st.R.QueryRow(`SELECT id FROM jobs WHERE kind = 'service_delete'`).Scan(&job); err != nil {
				t.Fatal(err)
			}
			m.sched.OpenGate()
			state := m.wait(job)
			var left int
			if err := m.st.R.QueryRow(`SELECT count(*) FROM services WHERE id = ?`, newID).Scan(&left); err != nil {
				t.Fatal(err)
			}
			if heldFor < 3 && (state != jobs.StateSucceeded || left != 0 || asked != 3) || heldFor >= 3 && (state != jobs.StateFailed || left != 1 || asked != 3) {
				t.Fatal(state, left, asked)
			}
		})
	}
}

// A stop of ServerDock ends the wait for a held volume at once: the rows stay for the next
// start.
func TestFailedMoveCleanupDoesNotHoldUpAStop(t *testing.T) {
	wait := leftWait
	leftWait = time.Hour
	t.Cleanup(func() { leftWait = wait })
	m := newMoveRig(t)
	ctx := context.Background()
	stopped := make(chan struct{})
	close(stopped)
	m.runner.cfg.Stopping = func() <-chan struct{} { return stopped }
	res, err := m.move()
	if err != nil {
		t.Fatal(err)
	}
	out := res.(MoveOut)
	var newID int64
	if err := m.st.R.QueryRow(`SELECT to_service_id FROM app_moves WHERE id = ?`, out.Move).Scan(&newID); err != nil {
		t.Fatal(err)
	}
	data := volumeName(instance, newID, "data", "")
	rn := &run{r: m.runner, snap: Snapshot{Move: out.Move}}
	rn.svc.id = newID
	if f := rn.ensureVolume(ctx, "data", "", data); f != nil {
		t.Fatal(f.msg)
	}
	m.ops.volInUse, m.ops.vols = map[string]bool{data: true}, map[string]int64{data: newID}
	mustExec(t, m.st, `UPDATE jobs SET state = 'failed' WHERE id = ?`, out.Job)
	if err := SettleMoves(ctx, m.st, m.sched, 0, time.Now()); err != nil {
		t.Fatal(err)
	}
	var job int64
	if err := m.st.R.QueryRow(`SELECT id FROM jobs WHERE kind = 'service_delete'`).Scan(&job); err != nil {
		t.Fatal(err)
	}
	m.sched.OpenGate()
	if state := m.wait(job); state != jobs.StateFailed {
		t.Fatal(state)
	}
}

// Two clean-ups that failed the same way hold the next one back for an hour; one does not.
func TestCleanupHeldAfterTheSameFailureTwice(t *testing.T) {
	m := newMoveRig(t)
	now := time.Now()
	add := func(state, why string, at time.Time) {
		mustExec(t, m.st, `INSERT INTO jobs(kind, lock_key, state, actor_kind, actor_id, actor_blob, enqueued_at, payload_json, run_after, timeout_s, created_at, finished_at, error)
			VALUES ('service_delete', 'service:999', ?, 'system', 's', '{}', 'x', '{}', 'x', 1, 'x', ?, ?)`, state, jobs.FormatTime(at), why)
	}
	held := func(at time.Time) bool {
		h, err := cleanupHeld(context.Background(), m.st, 999, at)
		if err != nil {
			t.Fatal(err)
		}
		return h
	}
	add("failed", "a", now)
	if held(now) {
		t.Fatal("held after one failure")
	}
	add("failed", "b", now)
	if held(now) {
		t.Fatal("held after two different failures")
	}
	add("failed", "b", now)
	if !held(now) || held(now.Add(retrySlow+time.Minute)) {
		t.Fatal("not held for an hour")
	}
	add("succeeded", "", now)
	if held(now) {
		t.Fatal("held after a success")
	}
}
