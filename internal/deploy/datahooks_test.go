package deploy

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/actions"
	"github.com/Docker-Hunterpedia/serverdock/internal/agent"
	"github.com/Docker-Hunterpedia/serverdock/internal/agentops"
	"github.com/Docker-Hunterpedia/serverdock/internal/jobs"
	"github.com/Docker-Hunterpedia/serverdock/internal/policy"
	"github.com/Docker-Hunterpedia/serverdock/internal/statebackup"
	"github.com/Docker-Hunterpedia/serverdock/internal/store"
)

const newPart = "aaaaaaaa"

// dataRig is a service with a live version on the volume "data".
type dataRig struct {
	*rrig
	mu        sync.Mutex
	committed int
}

func newDataRig(t *testing.T) *dataRig {
	t.Helper()
	g := newRRig(t)
	g.start(false)
	s := &dataRig{rrig: g}
	mustExec(t, g.st, `INSERT INTO service_volumes(service_id, kind, name, target, created_at) VALUES (?, 'volume', 'data', '/data', 'x')`, g.svc)
	_, job := g.deploy(g.svc, withData(""))
	if state := g.wait(job); state != jobs.StateSucceeded {
		t.Fatal("the first deploy:", state)
	}
	g.runner.cfg.Hooks = &DataHooks{
		CommitSwitch: func(ctx context.Context, tx *sql.Tx, d DataDeploy) error {
			sw := d.Snapshot.Switch
			if _, err := tx.ExecContext(ctx, `UPDATE service_volumes SET part = ? WHERE service_id = ? AND name = ?`, sw.ToPart, d.Service, sw.Volume); err != nil {
				return err
			}
			if _, err := tx.ExecContext(ctx, `DELETE FROM spare_volumes WHERE service_id = ? AND part = ?`, d.Service, sw.ToPart); err != nil {
				return err
			}
			_, err := tx.ExecContext(ctx, `INSERT INTO spare_volumes(service_id, volume, part, state, reason, target, created_at, since) VALUES (?, ?, ?, 'kept', ?, '/data', 'x', 'x')`,
				d.Service, sw.Volume, sw.FromPart, sw.Reason)
			return err
		},
		Committed: func(context.Context, DataDeploy) error { s.mu.Lock(); s.committed++; s.mu.Unlock(); return nil },
	}
	return s
}

func withData(part string) snapMod {
	return func(s *Snapshot) {
		s.Strategy = jobs.StrategyStopFirst
		s.Mounts = []SnapMount{{Kind: policy.MountVolume, Source: "data", Target: "/data", Part: part}}
	}
}

func switchSnap(reason string) Snapshot {
	s := baseSnap()
	withData(newPart)(&s)
	s.Switch = &DataSwitch{Reason: reason, Volume: "data", ToPart: newPart}
	if reason == SwitchUpgrade {
		s.Switch.FromVersion, s.Switch.ToVersion = "17", "18"
	}
	return s
}

func (s *dataRig) queueSwitch(reason string, mods ...snapMod) jobs.Enqueued {
	s.t.Helper()
	snap := switchSnap(reason)
	for _, m := range mods {
		m(&snap)
	}
	raw, err := snap.Marshal()
	if err != nil {
		s.t.Fatal(err)
	}
	mustExec(s.t, s.st, `INSERT OR IGNORE INTO spare_volumes(service_id, volume, part, state, reason, target, created_at, since) VALUES (?, 'data', ?, 'ready', ?, '/data', 'x', 'x')`, s.svc, newPart, reason)
	out, err := s.sched.EnqueueDataDeploy(context.Background(), jobs.NewDataDeploy{ServiceID: s.svc, Snapshot: raw,
		Actor: jobs.ActorOf(actions.TokenActor("1", actions.RoleAdmin, actions.ScopeAdmin))})
	if err != nil {
		s.t.Fatal(err)
	}
	return out
}

func (s *dataRig) part() string {
	var p string
	if err := s.st.R.QueryRow(`SELECT part FROM service_volumes WHERE service_id = ?`, s.svc).Scan(&p); err != nil {
		s.t.Fatal(err)
	}
	return p
}

func (s *dataRig) dockerName(part string) string { return volumeName(instance, s.svc, "data", part) }

// A data deploy mounts the new part without ever creating it, commits the switch in the
// deploy's transaction and leaves a snapshot an ordinary deploy still matches.
func TestDataDeploySwitchesTheVolume(t *testing.T) {
	s := newDataRig(t)
	out := s.queueSwitch(SwitchRestore)
	if state := s.wait(out.JobID); state != jobs.StateSucceeded {
		t.Fatalf("%s: %+v", state, s.row(out.DeployID))
	}
	calls := s.ops.names()
	if indexOf(calls, "volume_must_exist:"+s.dockerName(newPart)) < 0 || indexOf(calls, "volume_ensure:"+s.dockerName(newPart)) >= 0 {
		t.Fatal(calls)
	}
	if s.part() != newPart || s.committed != 1 {
		t.Fatal(s.part(), s.committed)
	}
	// An ordinary deploy frozen before the switch does not bring the old data back.
	d, job := s.deploy(s.svc, withData(""))
	s.wait(job)
	if r := s.row(d); r.status != StatusFailed || r.reason != staleDataMessage {
		t.Fatalf("%+v", r)
	}
	if _, job = s.deploy(s.svc, withData(newPart)); s.wait(job) != jobs.StateSucceeded {
		t.Fatal("a deploy with the new part")
	}
}

// Without the functions that record it, a switch is refused before anything stops.
func TestDataDeployNeedsItsHooks(t *testing.T) {
	for name, reason := range map[string]string{"no hooks": SwitchRestore, "no convert": SwitchUpgrade} {
		s := newDataRig(t)
		if reason == SwitchRestore {
			s.runner.cfg.Hooks = nil
		}
		stops := countPrefix(s.ops.names(), "stop:")
		out := s.queueSwitch(reason)
		s.wait(out.JobID)
		if r := s.row(out.DeployID); r.status != StatusFailed || r.code != CodePolicy || countPrefix(s.ops.names(), "stop:") != stops || s.part() != "" {
			t.Fatalf("%s: %+v", name, r)
		}
	}
}

func countPrefix(calls []string, prefix string) (n int) {
	for _, c := range calls {
		if strings.HasPrefix(c, prefix) {
			n++
		}
	}
	return n
}

// The convert stage runs with the old version stopped; a failure starts it again.
func TestUpgradeConvertsBetweenStopAndStart(t *testing.T) {
	for _, fail := range []bool{false, true} {
		s := newDataRig(t)
		var stopsAt, startsAt, upgrades int
		s.runner.cfg.Hooks.Convert = func(ctx context.Context, d DataDeploy) error {
			calls := s.ops.names()
			stopsAt, startsAt = countPrefix(calls, "stop:"), countPrefix(calls, "start:")
			if _, ok := ctx.Deadline(); ok && !jobDeadline(ctx) {
				t.Error("convert runs under the limit of the steps before a switch")
			}
			if fail {
				return errors.New("the load failed")
			}
			return nil
		}
		s.runner.cfg.Hooks.CommitUpgrade = func(context.Context, *sql.Tx, DataDeploy) error { upgrades++; return nil }
		s.runner.cfg.Hooks.HelpersGone = func(context.Context, int64) error { return nil }
		out := s.queueSwitch(SwitchUpgrade)
		s.wait(out.JobID)
		r := s.row(out.DeployID)
		if stopsAt != 1 || startsAt != 1 {
			t.Fatal("stops, starts at convert:", stopsAt, startsAt)
		}
		if fail && (r.status != StatusFailed || r.appSafe != AppSafeYes || s.part() != "" || upgrades != 0) {
			t.Fatalf("%+v", r)
		}
		if !fail && (r.status != StatusSucceeded || s.part() != newPart || upgrades != 1) {
			t.Fatalf("%+v", r)
		}
	}
}

// The new version is converted and then does not start: the old one runs again on its volume
// and nothing of the upgrade is recorded.
func TestUpgradeWhoseNewVersionDoesNotStart(t *testing.T) {
	s := newDataRig(t)
	upgrades := 0
	s.ops.unmade = true // as with Docker: the new volume is there once convert made it
	s.runner.cfg.Hooks.Convert = func(_ context.Context, dd DataDeploy) error {
		sw := dd.Snapshot.Switch
		name, err := DockerVolumeName(dd.Input.Instance, dd.Service, sw.Volume, sw.ToPart)
		s.ops.mu.Lock()
		s.ops.made = name
		s.ops.mu.Unlock()
		if err != nil {
			return err
		}
		s.ops.startErrFn = func(string) error {
			s.ops.startErrFn = nil // the new version only
			return opErr(agent.CodeDocker, "it does not start")
		}
		return nil
	}
	s.runner.cfg.Hooks.CommitUpgrade = func(context.Context, *sql.Tx, DataDeploy) error { upgrades++; return nil }
	s.runner.cfg.Hooks.HelpersGone = func(context.Context, int64) error { return nil }
	starts := countPrefix(s.ops.names(), "start:")
	out := s.queueSwitch(SwitchUpgrade)
	s.wait(out.JobID)
	if r := s.row(out.DeployID); r.status != StatusFailed || r.appSafe != AppSafeYes || s.part() != "" || upgrades != 0 || countPrefix(s.ops.names(), "start:") != starts+2 {
		t.Fatalf("%+v %v", r, s.ops.names())
	}
}

// The volume the upgrade reads is looked for before the old version stops.
func TestUpgradeWithoutItsVolumeStopsNothing(t *testing.T) {
	s := newDataRig(t)
	s.runner.cfg.Hooks.Convert = func(context.Context, DataDeploy) error { t.Error("converted"); return nil }
	s.runner.cfg.Hooks.CommitUpgrade = func(context.Context, *sql.Tx, DataDeploy) error { return nil }
	s.runner.cfg.Hooks.HelpersGone = func(context.Context, int64) error { return nil }
	stops := countPrefix(s.ops.names(), "stop:")
	s.ops.mu.Lock()
	s.ops.gone = map[string]bool{}
	for _, call := range s.ops.calls { // the first deploy's volume
		if name, ok := strings.CutPrefix(call, "volume_ensure:"); ok {
			s.ops.gone[name] = true
		}
	}
	s.ops.mu.Unlock()
	out := s.queueSwitch(SwitchUpgrade)
	s.wait(out.JobID)
	if r := s.row(out.DeployID); r.status != StatusFailed || countPrefix(s.ops.names(), "stop:") != stops {
		t.Fatalf("%+v %v", r, s.ops.names())
	}
}

func jobDeadline(ctx context.Context) bool {
	d, ok := ctx.Deadline()
	return ok && time.Until(d) > time.Hour
}

// A helper that is not confirmed gone: nothing is started, and the service is flagged.
func TestNothingStartsWhileAHelperIsThere(t *testing.T) {
	s := newDataRig(t)
	s.runner.cfg.Hooks.HelpersGone = func(context.Context, int64) error { return errors.New("no answer") }
	starts := countPrefix(s.ops.names(), "start:")
	out := s.queueSwitch(SwitchRestore)
	s.wait(out.JobID)
	var attention string
	if err := s.st.R.QueryRow(`SELECT COALESCE(needs_attention, '') FROM services WHERE id = ?`, s.svc).Scan(&attention); err != nil {
		t.Fatal(err)
	}
	if r := s.row(out.DeployID); r.status != StatusFailed || countPrefix(s.ops.names(), "start:") != starts || attention != AttentionVersionsKept {
		t.Fatal(r, attention, s.ops.names())
	}
}

// ServerDock is killed just after the commit of a switch: the boot pass ends the job
// succeeded, and the records stay on the new part.
func TestBootPassAfterACommittedDataDeploy(t *testing.T) {
	s := newDataRig(t)
	out := s.queueSwitch(SwitchRestore)
	s.wait(out.JobID)
	mustExec(t, s.st, `UPDATE jobs SET state = 'running', finished_at = NULL, boot_id = 'old' WHERE id = ?`, out.JobID)
	mustExec(t, s.st, `UPDATE deploys SET status = 'running', finished_at = NULL WHERE id = ?`, out.DeployID)
	if _, err := ResolveInterrupted(context.Background(), s.st, "new", time.Now(), nil); err != nil {
		t.Fatal(err)
	}
	if r := s.row(out.DeployID); r.status != StatusSucceeded || s.jobState(out.JobID) != jobs.StateSucceeded || s.part() != newPart {
		t.Fatalf("%+v %s", r, s.jobState(out.JobID))
	}
}

// A member can neither repeat a switch (a redeploy copies no switch) nor cancel one.
func TestMembersCannotRepeatOrCancelASwitch(t *testing.T) {
	c := newCfgRig(t)
	snap := switchSnap(SwitchRestore)
	raw, err := snap.Marshal()
	if err != nil {
		t.Fatal(err)
	}
	image := sql.NullString{String: testImageID, Valid: true}
	got, err := pinned(string(raw), image, sql.NullString{})
	if err != nil || got.Switch != nil {
		t.Fatal(got.Switch, err)
	}
	out, err := c.js.EnqueueDataDeploy(context.Background(), jobs.NewDataDeploy{ServiceID: c.svc, Snapshot: raw,
		Actor: jobs.ActorOf(actions.TokenActor("1", actions.RoleAdmin, actions.ScopeAdmin))})
	if err != nil {
		t.Fatal(err)
	}
	cancel := m{"service": "p/web", "number": out.Number}
	_, err = c.invoke(actions.UserActor("1", actions.RoleMember, actions.ScopeWrite, time.Now().Add(time.Hour)), "deploys.cancel", cancel)
	if err == nil || c.jobState(out.JobID) != jobs.StateQueued {
		t.Fatal("a member cancelled a switch:", err)
	}
	if _, err = c.invoke(actions.TokenActor("1", actions.RoleAdmin, actions.ScopeAdmin), "deploys.cancel", cancel); err == nil || c.jobState(out.JobID) != jobs.StateQueued {
		t.Fatal("an admin's token cancelled a switch:", err)
	}
	if _, err = c.invoke(rigWrite, "services.deploy", m{"service": "p/web"}); err == nil || !strings.Contains(err.Error(), dataSwitchingMessage) {
		t.Fatal("a deploy during a switch:", err)
	}
	if _, err := c.invoke(rigWrite, "services.set_volumes", m{"service": "p/web", "volumes": []any{}}); err == nil {
		t.Fatal("volumes changed during a switch")
	}
	if _, err := c.invoke(actions.UserActor("1", actions.RoleAdmin, actions.ScopeAdmin, time.Now().Add(time.Hour)), "deploys.cancel", cancel); err != nil {
		t.Fatal("a signed-in admin cancels it:", err)
	}
}

// A found volume stops every deploy, at the queue and at the run.
func TestFoundVolumeRefusesDeploys(t *testing.T) {
	s := newDataRig(t)
	found := func() {
		mustExec(t, s.st, `INSERT INTO spare_volumes(service_id, volume, part, state, reason, target, created_at, since) VALUES (?, 'data', 'bbbbbbbb', 'found', 'found', '/data', 'x', 'x')`, s.svc)
	}
	found()
	d, job := s.deploy(s.svc, withData(""))
	s.wait(job)
	if r := s.row(d); r.reason != foundVolumeMessage {
		t.Fatalf("%+v", r)
	}
	err := s.st.WriteTx(context.Background(), func(tx *sql.Tx) error {
		return queueCheck(context.Background(), tx, nil, s.svc, baseSnap(), actions.Actor{})
	})
	if err == nil || !strings.Contains(err.Error(), "newer data") {
		t.Fatal(err)
	}
}

// The resync records a volume a container mounts that no record names, and removes the
// volume of a failed restore, also one a crash left filling.
func TestResyncRecordsFoundVolumesAndCleansFailedOnes(t *testing.T) {
	g := newRecRig(t, func(_ *recRig, c *ReconcilerConfig) {
		c.Instance = instance
		c.Hooks = &DataHooks{}
	})
	mustExec(t, g.st, `INSERT INTO service_volumes(service_id, kind, name, target, created_at) VALUES (?, 'volume', 'data', '/data', 'x')`, g.svc)
	_, id := g.activeDeploy(g.svc, 1, "10.250.0.2", true)
	other := volumeName(instance, g.svc, "data", "cccccccc")
	g.ops.inspectFn = func(ctx context.Context, got string) (agentops.ContainerState, error, bool) {
		if got != id {
			return agentops.ContainerState{}, nil, false
		}
		c := g.ops.find(id)
		return agentops.ContainerState{ID: id, State: "running", Running: true, IP: c.ip, ImageID: c.image, Owned: true, Labels: c.labels,
			Volumes: []agentops.StateVolume{{Name: other, Target: "/data"}, {Name: "somebody-elses", Target: "/x"}}}, nil, true
	}
	// A restore that was filling when ServerDock was killed.
	mustExec(t, g.st, `INSERT INTO jobs(id, kind, lock_key, state, actor_kind, actor_id, actor_blob, enqueued_at, payload_json, attempt, max_attempts, run_after, timeout_s, created_at, boot_id)
		VALUES (99, 'volume_restore', ?, 'running', 'user', '1', '{}', 'x', '{}', 1, 1, 'x', 60, 'x', 'old')`, jobs.LockKey(g.svc))
	mustExec(t, g.st, `INSERT INTO spare_volumes(service_id, volume, part, state, reason, target, job_id, created_at, since)
		VALUES (?, 'data', 'dddddddd', 'filling', 'restore', '/data', 99, 'x', 'x')`, g.svc)
	if _, err := ResolveInterrupted(context.Background(), g.st, "new", time.Now(), nil); err != nil {
		t.Fatal(err)
	}
	g.resync(true)
	g.resync(false) // twice: one row
	rows, err := g.st.R.Query(`SELECT part || ' ' || state FROM spare_volumes WHERE service_id = ? ORDER BY part`, g.svc)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var got []string
	for rows.Next() {
		var v string
		if err := rows.Scan(&v); err != nil {
			t.Fatal(err)
		}
		got = append(got, v)
	}
	if !slices.Equal(got, []string{"cccccccc found"}) {
		t.Fatal(got)
	}
	if removed := volumeName(instance, g.svc, "data", "dddddddd"); !slices.Contains(g.ops.volRemoveSeq, removed) || slices.Contains(g.ops.volRemoveSeq, other) {
		t.Fatal(g.ops.volRemoveSeq)
	}
}

// The image a kept volume's data was written by is kept.
func TestKeepSetHoldsTheImageOfAKeptVolume(t *testing.T) {
	st := openStore(t)
	mustExec(t, st, `INSERT INTO projects(id, name, created_at) VALUES (1, 'p', 'x')`)
	mustExec(t, st, `INSERT INTO services(id, project_id, name, image_ref, health_kind, health_timeout_s, health_passes, strategy, drain_s, stop_grace_s, created_at, updated_at)
		VALUES (1, 1, 's', 'i', 'tcp', 60, 3, 'stop_first', 10, 10, 'x', 'x')`)
	mustExec(t, st, `INSERT INTO spare_volumes(service_id, volume, part, state, reason, target, created_at, since) VALUES (1, 'data', '', 'kept', 'upgrade', '/data', 'x', 'x')`)
	mustExec(t, st, `INSERT INTO volume_switches(service_id, volume, reason, from_part, to_part, from_target, to_target, from_image, to_image, created_at)
		VALUES (1, 'data', 'upgrade', '', 'aaaaaaaa', '/data', '/data', 'postgres:17.6-alpine', 'postgres:18.7-alpine', 'x')`)
	mustExec(t, st, `INSERT INTO deploys(id, service_id, number, kind, snapshot_json, status, image_id, actor_kind, actor_id, created_at, committed_at)
		VALUES (1, 1, 1, 'deploy', '{"image_ref":"postgres:17.6-alpine"}', 'succeeded', ?, 'user', '1', 'x', 'x')`, testImageID)
	ks, err := keepSet(context.Background(), st.R)
	if err != nil || !ks.Kept(testImageID) || ks.Kept("sha256:new") {
		t.Fatal(ks, err)
	}
}

// A state archive made while a restore was filling a volume, put back after the app switched to
// it: the volume is never removed, a person decides, whatever its row said.
func TestAStateRestoreNeverLosesTheSwitchedVolume(t *testing.T) {
	for _, state := range []string{"filling", "ready", "failed"} {
		for _, container := range []string{"unknown deploy", "gone"} {
			for _, marked := range []bool{true, false} {
				if container == "gone" && !marked {
					continue // nothing tells of the newer time
				}
				name := state + ", container " + container
				g := newRecRig(t, func(_ *recRig, c *ReconcilerConfig) { c.Instance = instance })
				mustExec(t, g.st, `INSERT INTO service_volumes(service_id, kind, name, target, created_at) VALUES (?, 'volume', 'data', '/data', 'x')`, g.svc)
				mustExec(t, g.st, `INSERT INTO spare_volumes(service_id, volume, part, state, reason, target, created_at, since)
					VALUES (?, 'data', 'eeeeeeee', ?, 'restore', '/data', 'x', 'x')`, g.svc, state)
				g.activeDeploy(g.svc, 1, "10.250.0.2", true)
				x := volumeName(instance, g.svc, "data", "eeeeeeee")
				if container != "gone" {
					// The deploy that switched to X is not in the archive.
					id := g.put(g.svc, 4711, 1, "10.250.0.3", false)
					g.ops.inspectFn = func(_ context.Context, got string) (agentops.ContainerState, error, bool) {
						if got != id {
							return agentops.ContainerState{}, nil, false
						}
						c := g.ops.find(id)
						if c == nil {
							return agentops.ContainerState{}, nil, false
						}
						return agentops.ContainerState{ID: id, State: "exited", ImageID: c.image, Owned: true, Labels: c.labels,
							Volumes: []agentops.StateVolume{{Name: x, Target: "/data"}}}, nil, true
					}
				}
				if marked {
					if err := markStateRestored(g.st); err != nil {
						t.Fatal(err)
					}
				}
				g.resync(true)
				g.resync(false)
				var got string
				if err := g.st.R.QueryRow(`SELECT state FROM spare_volumes WHERE part = 'eeeeeeee'`).Scan(&got); err != nil || got != "found" {
					t.Fatal(name, marked, got, err)
				}
				if len(g.ops.volRemoveSeq) != 0 {
					t.Fatal(name, "removed:", g.ops.volRemoveSeq)
				}
			}
		}
	}
}

// markStateRestored is what `serverdock state restore` does to the archive's copy.
func markStateRestored(db *store.Store) error {
	return db.WriteTx(context.Background(), func(tx *sql.Tx) error {
		return statebackup.KeepVolumesTx(context.Background(), tx, time.Now())
	})
}

// A failed volume a listed container mounts stays, and after a state restore nothing is removed.
func TestCleanSparesKeepsRatherThanDeletes(t *testing.T) {
	g := newRecRig(t, func(_ *recRig, c *ReconcilerConfig) { c.Instance = instance })
	mustExec(t, g.st, `INSERT INTO spare_volumes(service_id, volume, part, state, reason, target, created_at, since)
		VALUES (?, 'data', 'eeeeeeee', 'failed', 'restore', '/data', '2026-01-02T00:00:00.000Z', 'x')`, g.svc)
	x := volumeName(instance, g.svc, "data", "eeeeeeee")
	clean := func(mounted map[string]bool) {
		if err := CleanSpares(context.Background(), g.st, g.ops, instance, []int64{g.svc}, mounted, g.rec.cfg.Log); err != nil {
			t.Fatal(err)
		}
	}
	clean(map[string]bool{x: true})
	if err := markStateRestored(g.st); err != nil {
		t.Fatal(err)
	}
	if _, err := g.st.W.Exec(`UPDATE spare_volumes SET state = 'failed'`); err == nil {
		t.Fatal("a found volume became a failed one")
	}
	// The clean-up does not rely on that alone: here is a failed row from before.
	mustExec(t, g.st, `DROP TRIGGER spare_volumes_no_silent_removal`)
	mustExec(t, g.st, `UPDATE spare_volumes SET state = 'failed'`) // from before the archive was put back
	clean(nil)
	if len(g.ops.volRemoveSeq) != 0 {
		t.Fatal(g.ops.volRemoveSeq)
	}
	mustExec(t, g.st, `UPDATE spare_volumes SET created_at = ?`, jobs.FormatTime(time.Now().Add(time.Minute))) // made since
	clean(nil)
	if !slices.Equal(g.ops.volRemoveSeq, []string{x}) {
		t.Fatal(g.ops.volRemoveSeq)
	}
}

// The commands of the service are held before the old version stops and released on every way
// out; a Committed that failed or was lost is called again by the resync, once.
func TestSwitchHoldsCommandsAndCatchesUpCommitted(t *testing.T) {
	s := newDataRig(t)
	var held, released, stopsAtHold, calls int
	s.runner.cfg.HoldTasks = func(context.Context, int64) func() {
		held++
		stopsAtHold = countPrefix(s.ops.names(), "stop:")
		return func() { released++ }
	}
	lost := true
	s.runner.cfg.Hooks.Committed = func(_ context.Context, d DataDeploy) error {
		calls++
		if lost {
			return errors.New("killed")
		}
		return nil
	}
	out := s.queueSwitch(SwitchRestore)
	if state := s.wait(out.JobID); state != jobs.StateSucceeded {
		t.Fatalf("%s: %+v", state, s.row(out.DeployID))
	}
	if held != 1 || released != 1 || stopsAtHold != 0 || calls != 1 {
		t.Fatal(held, released, stopsAtHold, calls)
	}
	lost = false
	rc := &Reconciler{cfg: ReconcilerConfig{DB: s.st, Hooks: s.runner.cfg.Hooks, Log: s.runner.cfg.Log}}
	rc.reportMissedSwitch(context.Background())
	rc.reportMissedSwitch(context.Background())
	if calls != 2 {
		t.Fatal("caught up", calls)
	}
}

// A found volume that cannot be written stops the changes to its own service, not the resync.
func TestAFailedFoundWriteLeavesOnlyThatServiceAlone(t *testing.T) {
	g := newRecRig(t, func(_ *recRig, c *ReconcilerConfig) { c.Instance = instance })
	mustExec(t, g.st, `INSERT INTO service_volumes(service_id, kind, name, target, created_at) VALUES (?, 'volume', 'data', '/data', 'x')`, g.svc)
	mustExec(t, g.st, `CREATE TRIGGER no_found BEFORE INSERT ON spare_volumes BEGIN SELECT RAISE(ABORT, 'no'); END`)
	g.activeDeploy(g.svc, 1, "10.250.0.2", true)
	id := g.put(g.svc, 4711, 1, "10.250.0.3", false)
	g.ops.inspectFn = func(_ context.Context, got string) (agentops.ContainerState, error, bool) {
		c := g.ops.find(id)
		if got != id || c == nil {
			return agentops.ContainerState{}, nil, false
		}
		return agentops.ContainerState{ID: id, State: "exited", ImageID: c.image, Owned: true, Labels: c.labels,
			Volumes: []agentops.StateVolume{{Name: volumeName(instance, g.svc, "data", "eeeeeeee"), Target: "/data"}}}, nil, true
	}
	g.resync(true)
	g.resync(false)
	if g.ops.find(id) == nil {
		t.Fatal("the container that tells where the data is was removed")
	}
}

// A switch back to the first volume (part "") never creates it: an undo whose old volume is
// gone must fail, not start on an empty one.
func TestASwitchToAMissingFirstVolumeCreatesNothing(t *testing.T) {
	s := newDataRig(t)
	if state := s.wait(s.queueSwitch(SwitchRestore).JobID); state != jobs.StateSucceeded {
		t.Fatal(state)
	}
	s.ops.mu.Lock()
	if s.ops.gone == nil {
		s.ops.gone = map[string]bool{}
	}
	s.ops.gone[s.dockerName("")] = true
	s.ops.mu.Unlock()
	before := len(s.ops.names())
	snap := switchSnap(SwitchUndo)
	withData("")(&snap)
	snap.Switch = &DataSwitch{Reason: SwitchUndo, Volume: "data", FromPart: newPart}
	raw, err := snap.Marshal()
	if err != nil {
		t.Fatal(err)
	}
	out, err := s.sched.EnqueueDataDeploy(context.Background(), jobs.NewDataDeploy{ServiceID: s.svc, Snapshot: raw,
		Actor: jobs.ActorOf(actions.TokenActor("1", actions.RoleAdmin, actions.ScopeAdmin))})
	if err != nil {
		t.Fatal(err)
	}
	if state := s.wait(out.JobID); state != jobs.StateFailed || s.part() != newPart {
		t.Fatal(state, s.part(), s.row(out.DeployID))
	}
	if calls := s.ops.names()[before:]; indexOf(calls, "volume_ensure:"+s.dockerName("")) >= 0 {
		t.Fatal(calls)
	}
}

// The run-time check is told what the pulled image says it is, and refuses before the version
// that runs is stopped.
func TestCheckRunSeesTheImageBeforeTheStop(t *testing.T) {
	s := newDataRig(t)
	var seen RunImage
	s.runner.cfg.Hooks.CheckRun = func(_ context.Context, _ int64, _ Snapshot, img RunImage) error {
		seen = img
		return errors.New("another version")
	}
	stops := countPrefix(s.ops.names(), "stop:")
	_, job := s.deploy(s.svc, withData(""))
	if state := s.wait(job); state != jobs.StateFailed || countPrefix(s.ops.names(), "stop:") != stops || seen.ID != testImageID || seen.Engines["mysql"] != "9.7.4" {
		t.Fatal(state, seen, s.ops.names())
	}
}

// Once the new version of an upgrade is started an app may write to it: its volume is then one
// that nothing removes by itself, and the failure says where what was written is.
func TestUpgradeKeepsTheVolumeTheNewVersionRanOn(t *testing.T) {
	for _, started := range []bool{false, true} {
		s := newDataRig(t)
		s.ops.unmade = true
		s.runner.cfg.Hooks.Convert = func(_ context.Context, dd DataDeploy) error {
			sw := dd.Snapshot.Switch
			name, err := DockerVolumeName(dd.Input.Instance, dd.Service, sw.Volume, sw.ToPart)
			if err != nil {
				return err
			}
			s.ops.mu.Lock()
			s.ops.made = name
			s.ops.mu.Unlock()
			if _, err := s.st.W.Exec(`INSERT INTO spare_volumes(service_id, volume, part, state, reason, target, job_id, created_at, since)
				VALUES (?, ?, ?, 'filling', 'upgrade', '/data', ?, 'x', 'x')
				ON CONFLICT(service_id, volume, part) DO UPDATE SET state = 'filling', reason = 'upgrade', job_id = excluded.job_id`, dd.Service, sw.Volume, sw.ToPart, dd.Job); err != nil {
				return err
			}
			if !started {
				return errors.New("it did not load")
			}
			s.ops.startErrFn = func(string) error {
				s.ops.startErrFn = nil // the new version only
				return opErr(agent.CodeDocker, "it does not start")
			}
			return nil
		}
		s.runner.cfg.Hooks.CommitUpgrade = func(context.Context, *sql.Tx, DataDeploy) error { return nil }
		s.runner.cfg.Hooks.HelpersGone = func(context.Context, int64) error { return nil }
		out := s.queueSwitch(SwitchUpgrade)
		s.wait(out.JobID)
		var state, reason string
		if err := s.st.R.QueryRow(`SELECT COALESCE((SELECT state FROM spare_volumes WHERE job_id = ?), ''), reason FROM deploys WHERE id = ?`, out.JobID, out.DeployID).Scan(&state, &reason); err != nil {
			t.Fatal(err)
		}
		if started != (state == "ready") || started != strings.Contains(reason, "in its kept volume") {
			t.Errorf("started %v: %q %q", started, state, reason)
		}
	}
}

// A volume the records do not explain gets the version its files say, asked with the image of
// the container that uses it, and is asked once.
func TestAFoundVolumeRecordsItsVersion(t *testing.T) {
	s := newDataRig(t)
	calls := 0
	rc := &Reconciler{cfg: ReconcilerConfig{DB: s.st, Instance: strings.Repeat("e", 32), Log: slog.New(slog.DiscardHandler),
		Hooks: &DataHooks{VolumeVersion: func(_ context.Context, _ int64, volume, image string) (string, error) {
			calls++
			if !strings.HasSuffix(volume, ".cafecafe") || image != "sha256:used" {
				t.Error(volume, image)
			}
			return "18", nil
		}}}}
	it := &rcItem{svc: s.svc, listed: agentops.ListedContainer{ImageID: "sha256:used"}}
	for range 2 {
		if err := rc.insertFound(context.Background(), it, "data", "cafecafe", "/data"); err != nil {
			t.Fatal(err)
		}
	}
	var version string
	if err := s.st.R.QueryRow(`SELECT engine_version FROM spare_volumes WHERE part = 'cafecafe' AND state = 'found'`).Scan(&version); err != nil || version != "18" || calls != 1 {
		t.Fatal(version, calls, err)
	}
}

// After a switch of a database a wrong password is tried over the network: accepted, the service
// is flagged; refused later, the flag goes.
func TestCheckOpenFlagsADatabaseThatTakesAnyPassword(t *testing.T) {
	s := newDataRig(t)
	rn := &run{r: s.runner, svc: svcInfo{id: s.svc}, cid: "c", gate: dbGate{engine: "postgres"}, jobCtx: context.Background(),
		snap:  Snapshot{Switch: &DataSwitch{Reason: SwitchUndo}},
		input: CreateInput{Env: []policy.EnvVar{{Name: "POSTGRES_USER", Value: "app"}, {Name: "POSTGRES_PASSWORD", Value: "right", Secret: true}, {Name: "OTHER", Value: "x"}}}}
	// Its own column: the safety flag of needs_attention neither hides it nor is hidden.
	flags := func() (open bool, attention string) {
		if err := s.st.R.QueryRow(`SELECT database_open, COALESCE(needs_attention, '') FROM services WHERE id = ?`, s.svc).Scan(&open, &attention); err != nil {
			t.Fatal(err)
		}
		return open, attention
	}
	open := func() bool { o, _ := flags(); return o }
	s.ops.dbOpen = true
	rn.checkOpen(context.Background())
	if env := s.ops.dbChecked[0].Env.Get(); !open() || !slices.Equal(env, []string{"POSTGRES_USER=app", "POSTGRES_PASSWORD=not-right"}) {
		t.Fatal(open(), len(env))
	}
	// A flagged database is looked at by any deploy.
	s.ops.dbOpen, rn.snap.Switch = false, nil
	rn.checkOpen(context.Background())
	if open() {
		t.Fatal("still flagged")
	}
	rn.checkOpen(context.Background())
	if len(s.ops.dbChecked) != 2 {
		t.Fatal("an ordinary deploy of an unflagged database asked")
	}
	rn.snap.Switch, s.ops.dbOpen = &DataSwitch{Reason: SwitchUndo}, true
	rn.checkOpen(context.Background())
	if _, err := s.st.W.Exec(`UPDATE services SET needs_attention = ? WHERE id = ? AND needs_attention IS NULL`, AttentionVersionsKept, s.svc); err != nil {
		t.Fatal(err)
	}
	if o, a := flags(); !o || a != AttentionVersionsKept {
		t.Fatal(o, a)
	}
	if kept, err := serviceVersionsKept(context.Background(), s.st.R, s.svc); err != nil || !kept {
		t.Fatal(kept, err)
	}
	rows, err := s.st.R.Query(`SELECT `+serviceCols+serviceFrom+` WHERE s.id = ?`, s.svc)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	shown := 0
	for rows.Next() {
		r, err := scanService(rows)
		if err != nil || !r.databaseOpen || r.attention.String != AttentionVersionsKept {
			t.Fatal(r.databaseOpen, r.attention.String, err)
		}
		shown++
	}
	if shown != 1 {
		t.Fatal(shown)
	}
}

// What CheckRun refuses is in the deploy's reason.
func TestCheckRunRefusalSaysWhy(t *testing.T) {
	s := newDataRig(t)
	s.runner.cfg.Hooks.CheckRun = func(context.Context, int64, Snapshot, RunImage) error {
		return actions.Conflict("the data is of another version")
	}
	out := s.queueSwitch(SwitchRestore)
	s.wait(out.JobID)
	var reason string
	if err := s.st.R.QueryRow(`SELECT COALESCE(reason, '') FROM deploys WHERE id = ?`, out.DeployID).Scan(&reason); err != nil || !strings.Contains(reason, "another version") {
		t.Fatal(reason, err)
	}
}

// A failed undo or volume switch whose container was started may have written to the volume
// it switched to: the deploy says so, and the volume counts as one that may hold the only
// copy of something.
func TestAFailedSwitchThatStartedSaysWhereTheWritesAre(t *testing.T) {
	for _, reason := range []string{SwitchRestore, SwitchUndo} {
		s := newDataRig(t)
		s.runner.cfg.Hooks.HelpersGone = func(context.Context, int64) error { return nil }
		s.ops.startErrFn = func(string) error {
			s.ops.startErrFn = nil // the new side only
			return opErr(agent.CodeDocker, "it does not start")
		}
		out := s.queueSwitch(reason)
		s.wait(out.JobID)
		if r := s.row(out.DeployID); r.status != StatusFailed || !strings.HasPrefix(r.reason, store.OtherDataNote) {
			t.Errorf("%s: %+v", reason, r)
		}
		var raw []byte
		var snap Snapshot
		if err := s.st.R.QueryRow(`SELECT snapshot_json FROM deploys WHERE id = ?`, out.DeployID).Scan(&raw); err != nil || json.Unmarshal(raw, &snap) != nil {
			t.Fatal(err)
		}
		sw := snap.Switch
		if _, err := s.st.W.Exec(`INSERT INTO spare_volumes(service_id, volume, part, state, reason, target, engine_version, created_at, since)
			VALUES (?, ?, ?, 'kept', 'upgrade', '/data', '17', '2000-01-01T00:00:00.000Z', '2000-01-01T00:00:00.000Z')
			ON CONFLICT(service_id, volume, part) DO UPDATE SET state = 'kept', since = excluded.since`, s.svc, sw.Volume, sw.ToPart); err != nil {
			t.Fatal(err)
		}
		may := func() (yes bool) {
			if err := s.st.R.QueryRow(`SELECT `+EarlyWrites+` FROM spare_volumes x WHERE x.service_id = ? AND x.part = ?`, s.svc, sw.ToPart).Scan(&yes); err != nil {
				t.Fatal(err)
			}
			return yes
		}
		if !may() {
			t.Errorf("%s: not marked", reason)
		}
		// Since a later change of its state, that failure says nothing any more.
		if _, err := s.st.W.Exec(`UPDATE spare_volumes SET since = '2999-01-01T00:00:00.000Z' WHERE part = ?`, sw.ToPart); err != nil {
			t.Fatal(err)
		}
		if may() {
			t.Errorf("%s: an old failure still marks it", reason)
		}
	}
}

// The command before a switch already runs on the volume switched to: when it fails, or
// ServerDock is killed while it runs, what it wrote is named too, though nothing was started.
func TestACommandBeforeASwitchCountsAsAWriter(t *testing.T) {
	for _, reason := range []string{SwitchRestore, SwitchUndo} {
		s := newDataRig(t)
		s.ops.script = func(agentops.TaskStartArgs) agentops.TaskWaitResult {
			return agentops.TaskWaitResult{Done: true, ExitCode: 3}
		}
		out := s.queueSwitch(reason, withCommands(cmd("migrate"), nil))
		s.wait(out.JobID)
		if r := s.row(out.DeployID); r.status != StatusFailed || !strings.HasPrefix(r.reason, store.OtherDataNote) {
			t.Errorf("%s, the command failed: %+v", reason, r)
		}
		if st := s.stages(out.DeployID); st[StageStart] == StageOK || st[StageStart] == StageFailed {
			t.Fatalf("something was started: %v", st)
		}
		mustExec(t, s.st, `INSERT INTO spare_volumes(service_id, volume, part, state, reason, target, created_at, since) VALUES (?, 'data', ?, 'kept', 'upgrade', '/data', 'x', '2000-01-01T00:00:00.000Z')
			ON CONFLICT(service_id, volume, part) DO UPDATE SET state = 'kept', since = excluded.since`, s.svc, newPart)
		var may bool
		if err := s.st.R.QueryRow(`SELECT `+EarlyWrites+` FROM spare_volumes x WHERE x.service_id = ? AND x.part = ?`, s.svc, newPart).Scan(&may); err != nil || !may {
			t.Errorf("%s: the volume is not marked: %v %v", reason, may, err)
		}
		mustExec(t, s.st, `UPDATE jobs SET state = 'running', finished_at = NULL, boot_id = 'old' WHERE id = ?`, out.JobID)
		mustExec(t, s.st, `UPDATE deploys SET status = 'running', reason = NULL, finished_at = NULL WHERE id = ?`, out.DeployID)
		mustExec(t, s.st, `UPDATE deploy_stages SET state = 'running' WHERE deploy_id = ? AND stage = ?`, out.DeployID, StageBefore)
		if _, err := ResolveInterrupted(context.Background(), s.st, "new", time.Now(), nil); err != nil {
			t.Fatal(err)
		}
		if r := s.row(out.DeployID); r.status != StatusFailed || !strings.HasPrefix(r.reason, store.OtherDataNote) {
			t.Errorf("%s, killed during the command: %+v", reason, r)
		}
	}
}

// A deploy cut off by a kill has no run that could alert: the start-up pass does it.
func TestInterruptedDeploysAreAlerted(t *testing.T) {
	s := newDataRig(t)
	s.runner.cfg.Hooks.HelpersGone = func(context.Context, int64) error { return nil }
	out := s.queueSwitch(SwitchRestore)
	s.wait(out.JobID)
	if _, err := s.st.W.Exec(`UPDATE deploys SET status = 'failed', reason_code = 'interrupted', finished_at = '2030-01-02T00:00:00.000Z' WHERE id = ?`, out.DeployID); err != nil {
		t.Fatal(err)
	}
	var got []string
	tell := func(service int64, number int, status, stage, code string, final bool) {
		got = append(got, fmt.Sprint(service == s.svc, number, status, code, final))
	}
	AlertInterrupted(context.Background(), s.st, time.Date(2030, 1, 1, 0, 0, 0, 0, time.UTC), tell)
	AlertInterrupted(context.Background(), s.st, time.Date(2030, 1, 3, 0, 0, 0, 0, time.UTC), tell)
	var number int
	if err := s.st.R.QueryRow(`SELECT number FROM deploys WHERE id = ?`, out.DeployID).Scan(&number); err != nil {
		t.Fatal(err)
	}
	if want := fmt.Sprint(true, number, "failed", "interrupted", true); len(got) != 1 || got[0] != want {
		t.Fatal(got, want)
	}
}

// Plan 0044: a database that was recorded from a service brought its own access rules, so
// its deploys try a wrong password until there was an answer, and no longer.
func TestARecordedDatabaseIsTriedUntilItAnswers(t *testing.T) {
	s := newDataRig(t)
	rn := &run{r: s.runner, svc: svcInfo{id: s.svc}, deploy: 999999, cid: "c", gate: dbGate{engine: "postgres"}, jobCtx: context.Background(),
		input: CreateInput{Env: []policy.EnvVar{{Name: "POSTGRES_PASSWORD", Value: "right", Secret: true}}}}
	mustExec(t, s.st, `DELETE FROM databases WHERE service_id = ?`, s.svc)
	mustExec(t, s.st, `INSERT INTO databases(service_id, engine, db_name, db_user, engine_version, created_at, open_unchecked) VALUES (?, 'postgres', 'a', 'a', '17', 'x', 1)`, s.svc)
	unchecked := func() bool {
		var u bool
		if err := s.st.R.QueryRow(`SELECT open_unchecked FROM databases WHERE service_id = ?`, s.svc).Scan(&u); err != nil {
			t.Fatal(err)
		}
		return u
	}
	s.ops.dbErr = errors.New("no answer")
	for range 2 {
		rn.checkOpen(context.Background())
		if !unchecked() {
			t.Fatal("counted as answered")
		}
	}
	s.ops.dbErr = nil
	rn.checkOpen(context.Background())
	rn.checkOpen(context.Background())
	if unchecked() || len(s.ops.dbChecked) != 3 {
		t.Fatalf("asked %d times", len(s.ops.dbChecked))
	}
	// Other data that could not be asked about is tried again.
	s.ops.dbErr, rn.snap.Switch = errors.New("no answer"), &DataSwitch{Reason: SwitchUndo}
	rn.checkOpen(context.Background())
	if !unchecked() {
		t.Error("new data counted as checked")
	}
	if _, err := s.runner.DatabaseOpen(context.Background(), 999999); !errors.Is(err, ErrDatabaseNotRunning) {
		t.Error(err)
	}
}

// Plan 0067 D17b: a deploy that a stop of ServerDock ended is told at the next start, the app's
// newest only and nothing older than a day.
func TestDeploysEndedByAStopAreToldAtTheNextStart(t *testing.T) {
	s := newDataRig(t)
	s.runner.cfg.Hooks.HelpersGone = func(context.Context, int64) error { return nil }
	out := s.queueSwitch(SwitchRestore)
	s.wait(out.JobID)
	if _, err := s.st.W.Exec(`UPDATE deploys SET status = 'failed', reason_code = 'shutdown', finished_at = '2030-01-02T00:00:00.000Z' WHERE id = ?`, out.DeployID); err != nil {
		t.Fatal(err)
	}
	var got []string
	tell := func(_ int64, _ int, status, _, code string, final bool) {
		got = append(got, fmt.Sprint(status, code, final))
	}
	start := time.Date(2030, 1, 2, 0, 1, 0, 0, time.UTC) // the new process, after the end
	AlertInterrupted(context.Background(), s.st, start, tell)
	if len(got) != 1 || got[0] != fmt.Sprint("failed", "shutdown", true) {
		t.Fatal(got)
	}
	got = nil
	AlertInterrupted(context.Background(), s.st, start.Add(24*time.Hour), tell)
	if len(got) != 0 {
		t.Fatal("told a day later", got)
	}
	if _, err := s.st.W.Exec(`INSERT INTO deploys(service_id, number, kind, snapshot_json, status, actor_kind, actor_id, created_at)
		SELECT service_id, number + 1, kind, snapshot_json, 'succeeded', actor_kind, actor_id, created_at FROM deploys WHERE id = ?`, out.DeployID); err != nil {
		t.Fatal(err)
	}
	AlertInterrupted(context.Background(), s.st, start, tell)
	if len(got) != 0 {
		t.Fatal("told after a newer deploy", got)
	}
}
