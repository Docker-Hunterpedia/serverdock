package deploy

import (
	"context"
	"slices"
	"strings"
	"testing"

	"github.com/Docker-Hunterpedia/serverdock/internal/actions"
	"github.com/Docker-Hunterpedia/serverdock/internal/agent"
	"github.com/Docker-Hunterpedia/serverdock/internal/agent/dockerapi"
	"github.com/Docker-Hunterpedia/serverdock/internal/jobs"
)

// Rules of a move that the security review of 46-A2 found held by no test.

// cancels is a queue that writes down what is cancelled.
type cancels struct {
	DeployQueue
	got   *[]int64
	first func() // runs at the first cancel, which then finds its job ended
}

func (q cancels) CancelDeploy(ctx context.Context, job int64, why string, stages []string) (string, error) {
	*q.got = append(*q.got, job)
	if len(*q.got) == 1 && q.first != nil {
		q.first()
		return "", jobs.ErrNotCancellable
	}
	return q.DeployQueue.CancelDeploy(ctx, job, why, stages)
}

// The job that moves.cancel meant can end while it is cancelled, with the next one of the move
// queued: that one is cancelled too.
func TestCancelTakesTheMovesNextJob(t *testing.T) {
	m := newMoveRig(t)
	res, err := m.move()
	if err != nil {
		t.Fatal(err)
	}
	job := res.(MoveOut).Job
	var got []int64
	next := job + 100
	d := &svcDeps{ServiceDeps: ServiceDeps{DB: m.st}}
	d.Jobs = cancels{m.sched, &got, func() {
		mustExec(t, m.st, `INSERT INTO jobs(id, kind, lock_key, state, actor_kind, actor_id, actor_blob, enqueued_at, payload_json, attempt, max_attempts, run_after, timeout_s, created_at)
			SELECT id + 100, kind, lock_key, state, actor_kind, actor_id, actor_blob, enqueued_at, payload_json, attempt, max_attempts, run_after, timeout_s, created_at FROM jobs WHERE id = (SELECT job_id FROM app_moves)`)
		mustExec(t, m.st, `UPDATE app_moves SET job_id = job_id + 100`)
	}}
	if _, err := d.cancelMove(context.Background(), actions.Call{}, MoveRefIn{Move: 1}); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(got, []int64{job, next}) {
		t.Fatal(got)
	}
}

// From the switch of the traffic on, a move is not cancelled.
func TestCancelRefusedAtTheSwitch(t *testing.T) {
	m := newMoveRig(t)
	if _, err := m.move(); err != nil {
		t.Fatal(err)
	}
	mustExec(t, m.st, `UPDATE jobs SET state = 'running'`)
	mustExec(t, m.st, `UPDATE deploys SET status = 'running', stage = '`+StageSwitch+`' WHERE job_id IS NOT NULL`)
	_, err := m.reg.Invoke(context.Background(), adminActor(), "moves.cancel", []byte(`{"move":1}`), actions.Options{})
	if err == nil || !strings.Contains(err.Error(), "not_cancellable") {
		t.Fatal(err)
	}
}

// Sizes are the source's, room is the target's: by the plan and by the job.
func TestMoveRoomIsAskedOfTheTarget(t *testing.T) {
	m := newMoveRig(t)
	full := newFakeOps()
	full.diskFree, full.diskTotal = 1, 200<<30
	full.volSizes = []dockerapi.VolumeSize{{Name: volumeName(instance, m.old, "data", ""), Size: 1 << 50, SizeKnown: true}}
	src := &moveOpsFake{fakeOps: m.ops}
	dst := &moveOpsFake{fakeOps: full}
	on := func(o *moveOpsFake) *Runner {
		r := &Runner{cfg: m.runner.cfg}
		r.cfg.Ops = o
		return r
	}
	room := m.runner.readRoom(context.Background(), m.old, on(src), on(dst))
	if room.Sizes["data"] != 100 || room.Free != 1 {
		t.Fatalf("%+v", room)
	}
	res, err := m.move()
	if err != nil {
		t.Fatal(err)
	}
	out := res.(MoveOut)
	var newID int64
	if err := m.st.R.QueryRow(`SELECT to_service_id FROM app_moves`).Scan(&newID); err != nil {
		t.Fatal(err)
	}
	m.runner.cfg.Ops = src
	_, err = m.runner.roomForMove(context.Background(), DataDeploy{Job: out.Job, Service: newID, Snapshot: Snapshot{Move: out.Move}, on: on(dst)})
	if err == nil || !strings.Contains(err.Error(), "do not fit") {
		t.Fatal(err)
	}
}

// The volumes must fit together, not each alone.
func TestMoveRoomCountsAllVolumes(t *testing.T) {
	room := MoveRoom{Sizes: map[string]int64{"a": 6 << 30, "b": 6 << 30}, Free: 15 << 30, Total: 100 << 30}
	if got := roomBlocks([]string{"a"}, room, "local", "web2"); len(got) != 0 {
		t.Fatal(got)
	}
	if got := roomBlocks([]string{"a", "b"}, room, "local", "web2"); len(got) != 1 || !strings.Contains(got[0], "do not fit") {
		t.Fatal(got)
	}
}

type askedGate struct{ asked *[]string }

func (g askedGate) Check(_ context.Context, _ Server, caps ...string) error {
	*g.asked = append(*g.asked, caps...)
	return nil
}

// An app with volumes needs a server whose agent can say their size.
func TestMoveWithVolumesNeedsTheSizeOps(t *testing.T) {
	m := newMoveRig(t)
	var asked []string
	d := &svcDeps{ServiceDeps: ServiceDeps{DB: m.st, Gate: askedGate{&asked}}}
	d.judgeServers(context.Background(), &MovePlanOut{}, moveSubject{to: "web2", volumes: 1})
	if !slices.Contains(asked, agent.CapServerOps) || !slices.Contains(asked, agent.CapVolumeStream) {
		t.Fatal(asked)
	}
}
