package deploy

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/actions"
	"github.com/Docker-Hunterpedia/serverdock/internal/agent"
	"github.com/Docker-Hunterpedia/serverdock/internal/jobs"
	"github.com/Docker-Hunterpedia/serverdock/internal/policy"
)

func (g *rrig) deleteVolsAs(a actions.Actor, ref, confirm string, withVolumes bool) (DeleteOut, error) {
	g.t.Helper()
	in := map[string]any{"service": ref}
	if withVolumes {
		in["delete_volumes"] = true
		in["volumes"] = g.volumeNames(ref)
	}
	raw, _ := json.Marshal(in)
	res, err := g.reg.Invoke(context.Background(), a, "services.delete", raw, actions.Options{Confirm: confirm})
	if err != nil {
		return DeleteOut{}, err
	}
	return res.Out.(DeleteOut), nil
}

// volumeNames is what a page was shown: the service's named volumes.
func (g *rrig) volumeNames(ref string) []string {
	g.t.Helper()
	rows, err := g.st.R.Query(`SELECT DISTINCT v.name FROM service_volumes v JOIN services s ON s.id = v.service_id JOIN projects p ON p.id = s.project_id
		WHERE p.name || '/' || s.name = ? AND v.kind = 'volume'`, ref)
	if err != nil {
		g.t.Fatal(err)
	}
	defer func() { _ = rows.Close() }()
	names := []string{}
	for rows.Next() {
		var n string
		if err := rows.Scan(&n); err != nil {
			g.t.Fatal(err)
		}
		names = append(names, n)
	}
	return names
}

// volumeDelRig has a service with a live container, two volumes (one detached), a bind
// row and the matching volumes in the fake Docker.
type volumeDelRig struct {
	*rrig
	data, logs string // Docker names
	sess       actions.Actor
}

func newVolumeDelRig(t *testing.T) *volumeDelRig { return newVolumeDelRigGate(t, false) }

// newVolumeDelRigGate holds the scheduler's gate closed when hold is set (queued
// jobs are looked at, not run, until g.sched.OpenGate()).
func newVolumeDelRigGate(t *testing.T, hold bool) *volumeDelRig {
	t.Helper()
	g := newRRig(t)
	g.live(g.svc, 1, "10.250.0.2")
	g.start(hold)
	g.services()
	v := &volumeDelRig{rrig: g, data: policy.VolumeDockerName(instance, g.svc, "data"), logs: policy.VolumeDockerName(instance, g.svc, "old-logs")}
	mustExec(t, g.st, `INSERT INTO service_volumes(service_id, kind, name, target, read_only, created_at) VALUES (?, 'volume', 'data', '/data', 0, 'x')`, g.svc)
	mustExec(t, g.st, `INSERT INTO service_volumes(service_id, kind, name, target, read_only, detached_at, created_at) VALUES (?, 'volume', 'old-logs', '/logs', 0, 'x', 'x')`, g.svc)
	mustExec(t, g.st, `INSERT INTO service_volumes(service_id, kind, host_path, target, read_only, created_at) VALUES (?, 'bind', '/srv/bind/keep', '/keep', 1, 'x')`, g.svc)
	g.ops.mu.Lock()
	g.ops.vols = map[string]int64{v.data: g.svc, v.logs: g.svc}
	g.ops.volInUse = map[string]bool{}
	g.ops.mu.Unlock()
	v.sess = g.adminSession("sess-v", time.Now().Add(time.Hour))
	return v
}

func (v *volumeDelRig) volumes() map[string]int64 {
	v.ops.mu.Lock()
	defer v.ops.mu.Unlock()
	out := map[string]int64{}
	for k, s := range v.ops.vols {
		out[k] = s
	}
	return out
}

// The default is to keep every volume: no volume_remove is sent, the data stays, and
// the delete's output lists what was kept.
func TestDeleteKeepsVolumesByDefault(t *testing.T) {
	v := newVolumeDelRig(t)
	// What the delete says about each volume (asked before the rows are gone).
	notes, err := v.runner.deleteVolumes(context.Background(), v.svc, false)
	if err != nil || len(notes) != 2 || !strings.Contains(strings.Join(notes, "|"), v.data+" kept") || !strings.Contains(strings.Join(notes, "|"), v.logs+" kept") {
		t.Errorf("notes %q %v", notes, err)
	}
	out, err := v.deleteVolsAs(v.sess, "p/web", "p/web", false)
	if err != nil {
		t.Fatal(err)
	}
	if s := v.wait(out.Job); s != jobs.StateSucceeded {
		t.Fatalf("job %s: %s", s, v.jobError(out.Job))
	}
	if v.rows(`SELECT COUNT(*) FROM services`) != 0 {
		t.Error("the service is still there")
	}
	if n := v.ops.count("volume_remove"); n != 0 {
		t.Errorf("%d volume_remove calls with delete_volumes unset", n)
	}
	if got := v.volumes(); len(got) != 2 {
		t.Errorf("volumes after the delete: %v", got)
	}
}

// delete_volumes removes every named volume of the service, the detached one too, after
// the containers and before the rows; a bind mount is never touched.
func TestDeleteVolumesIncludesDetachedOnes(t *testing.T) {
	v := newVolumeDelRig(t)
	var rowsAtRemove []int
	v.ops.volRemoveFn = func(string) error {
		rowsAtRemove = append(rowsAtRemove, v.rows(`SELECT COUNT(*) FROM services`))
		return nil
	}
	out, err := v.deleteVolsAs(v.sess, "p/web", "p/web", true)
	if err != nil {
		t.Fatal(err)
	}
	if s := v.wait(out.Job); s != jobs.StateSucceeded {
		t.Fatalf("job %s: %s", s, v.jobError(out.Job))
	}
	if got := v.volumes(); len(got) != 0 {
		t.Errorf("volumes left: %v", got)
	}
	v.ops.mu.Lock()
	seq := append([]string(nil), v.ops.volRemoveSeq...)
	v.ops.mu.Unlock()
	if len(seq) != 2 || seq[0] != v.data || seq[1] != v.logs { // sorted by short name: data, old-logs
		t.Errorf("volume_remove calls: %v", seq)
	}
	for _, s := range seq {
		if strings.Contains(s, "keep") {
			t.Errorf("a bind mount was handed to volume_remove: %s", s)
		}
	}
	if len(rowsAtRemove) != 2 || rowsAtRemove[0] != 1 || rowsAtRemove[1] != 1 {
		t.Errorf("the rows must still exist while the volumes are removed: %v", rowsAtRemove)
	}
	// Containers first, then volumes (the call log).
	calls := v.ops.names()
	rm, vr := indexOf(calls, "remove:"), indexOf(calls, "volume_remove:")
	if rm < 0 || vr < 0 || rm > vr {
		t.Errorf("the containers must be removed before the volumes: %v", calls)
	}
	if v.rows(`SELECT COUNT(*) FROM service_volumes`) != 0 {
		t.Error("the rows of the volumes went with the service")
	}
}

// delete_volumes is not remembered: a delete that was refused (the sign-in
// ended while the service stopped) and is asked for again, without the flag,
// keeps the volumes.
func TestDeleteAgainAsksForDeleteVolumesAgain(t *testing.T) {
	v := newVolumeDelRigGate(t, true)
	var offset atomic.Int64
	v.clk = func() time.Time { return time.Now().Add(time.Duration(offset.Load())) }
	sess := v.adminSession("sess-first", v.clk().Add(5*time.Minute))
	out, err := v.deleteVolsAs(sess, "p/web", "p/web", true)
	if err != nil {
		t.Fatal(err)
	}
	offset.Store(int64(6 * time.Minute)) // the delete waited behind other work: the sign-in that queued it has ended when it starts
	v.sched.OpenGate()
	if s := v.wait(out.Job); s != jobs.StateFailed || v.jobError(out.Job) != ConfirmAgainMessage {
		t.Fatalf("the first delete: %s %q", s, v.jobError(out.Job))
	}
	if n := v.ops.count("volume_remove"); n != 0 || len(v.volumes()) != 2 {
		t.Fatalf("the refused delete touched the volumes: %d %v", n, v.volumes())
	}
	var payload string
	if err := v.st.R.QueryRow(`SELECT payload_json FROM jobs WHERE id = ?`, out.Job).Scan(&payload); err != nil || !strings.Contains(payload, `"delete_volumes":true`) {
		t.Fatalf("the flag travels in the job's payload: %q %v", payload, err)
	}
	// Nothing about the flag stays on the service.
	var attention *string
	v.st.R.QueryRow(`SELECT needs_attention FROM services WHERE id = ?`, v.svc).Scan(&attention)
	if attention == nil || *attention != AttentionDeleteConfirmAgain {
		t.Errorf("needs_attention %v", attention)
	}
	offset.Store(0)
	v.clk = func() time.Time { return time.Now() }
	again := v.adminSession("sess-again", time.Now().Add(time.Hour))
	out2, err := v.deleteVolsAs(again, "p/web", "p/web", false) // asked again: this time without the flag
	if err != nil {
		t.Fatal(err)
	}
	if s := v.wait(out2.Job); s != jobs.StateSucceeded {
		t.Fatalf("the second delete: %s %s", s, v.jobError(out2.Job))
	}
	if n := v.ops.count("volume_remove"); n != 0 || len(v.volumes()) != 2 {
		t.Errorf("the second delete removed volumes it was not asked to: %d %v", n, v.volumes())
	}
}

// A volume that a container still uses is kept, said so, and the delete finishes.
func TestVolumeInUseIsReportedKeptAndTheDeleteFinishes(t *testing.T) {
	v := newVolumeDelRig(t)
	v.ops.mu.Lock()
	v.ops.volInUse[v.data] = true
	v.ops.mu.Unlock()
	out, err := v.deleteVolsAs(v.sess, "p/web", "p/web", true)
	if err != nil {
		t.Fatal(err)
	}
	if s := v.wait(out.Job); s != jobs.StateSucceeded {
		t.Fatalf("job %s: %s", s, v.jobError(out.Job))
	}
	if v.rows(`SELECT COUNT(*) FROM services`) != 0 {
		t.Error("an in-use volume stopped the delete")
	}
	got := v.volumes()
	if _, kept := got[v.data]; !kept || len(got) != 1 {
		t.Errorf("volumes after: %v", got)
	}
	// What the delete says (re-run against the same fake: the rows are gone, so ask directly).
	mustExec(t, v.st, `INSERT OR IGNORE INTO projects(id, name, created_at) VALUES (1, 'p', 'x')`)
	svc := addService(t, v.st, "again")
	mustExec(t, v.st, `INSERT INTO service_volumes(service_id, kind, name, target, read_only, created_at) VALUES (?, 'volume', 'data', '/d', 0, 'x')`, svc)
	name := policy.VolumeDockerName(instance, svc, "data")
	v.ops.mu.Lock()
	v.ops.vols[name] = svc
	v.ops.volInUse[name] = true
	v.ops.mu.Unlock()
	notes, err := v.runner.deleteVolumes(context.Background(), svc, true)
	if err != nil || len(notes) != 1 || notes[0] != "volume "+name+" kept: in use by another container" {
		t.Errorf("notes %q %v", notes, err)
	}
}

// A timeout from volume_remove means the outcome is unknown (the volume may be gone):
// it is asked again; "not found" then means removed, never "kept"; and a second
// timeout fails the delete (rows stay, the service is flagged) instead of guessing.
func TestVolumeRemoveTimeoutIsUnknownNeverKept(t *testing.T) {
	v := newVolumeDelRig(t)
	timeout := &agent.OpError{Code: agent.CodeTimeout, Msg: "the op timed out"}
	var calls atomic.Int32
	v.ops.volRemoveFn = func(name string) error {
		if calls.Add(1) == 1 && name == v.data {
			// The remove went through at Docker, and only the answer was lost.
			v.ops.mu.Lock()
			delete(v.ops.vols, name)
			v.ops.mu.Unlock()
			return timeout
		}
		return nil
	}
	notes, err := v.runner.deleteVolumes(context.Background(), v.svc, true)
	if err != nil || len(notes) != 2 || notes[0] != "volume "+v.data+" removed" {
		t.Fatalf("notes %q %v", notes, err)
	}
	if v.routes.State().Unknown(v.svc) {
		t.Error("a volume_remove timeout left the service marked unknown")
	}
	for _, n := range notes {
		if strings.Contains(n, "kept") {
			t.Errorf("a volume that timed out was reported kept: %q", n)
		}
	}
	// Timeout both times: the delete fails and the rows stay.
	v2 := newVolumeDelRig(t)
	v2.ops.volRemoveFn = func(string) error { return timeout }
	out, err := v2.deleteVolsAs(v2.sess, "p/web", "p/web", true)
	if err != nil {
		t.Fatal(err)
	}
	if s := v2.wait(out.Job); s != jobs.StateFailed || !strings.Contains(v2.jobError(out.Job), "is unknown") || strings.Contains(v2.jobError(out.Job), "kept") {
		t.Fatalf("job %s: %q", s, v2.jobError(out.Job))
	}
	var attention string
	v2.st.R.QueryRow(`SELECT needs_attention FROM services WHERE id = ?`, v2.svc).Scan(&attention)
	if attention != AttentionDeleteInterrupted || v2.rows(`SELECT COUNT(*) FROM services`) != 1 {
		t.Errorf("attention %q", attention)
	}
}

// A volume that exists under the right name but is not ServerDock's is not removed (the
// agent refuses it), and the delete finishes.
func TestDeleteLeavesAnUnownedVolumeAlone(t *testing.T) {
	v := newVolumeDelRig(t)
	v.ops.volRemoveFn = func(string) error { return &agent.OpError{Code: agent.CodeRefusedUnowned, Msg: "not ours"} }
	out, err := v.deleteVolsAs(v.sess, "p/web", "p/web", true)
	if err != nil {
		t.Fatal(err)
	}
	if s := v.wait(out.Job); s != jobs.StateSucceeded {
		t.Fatalf("job %s: %s", s, v.jobError(out.Job))
	}
	if len(v.volumes()) != 2 {
		t.Errorf("an unowned volume was removed: %v", v.volumes())
	}
}

// The per-volume result of a delete is kept on the job and read by services.delete_result
// after the service is gone: removed, kept and why, never a secret; admin only.
func TestDeleteResultIsReadableAfterTheServiceIsGone(t *testing.T) {
	v := newVolumeDelRig(t)
	v.ops.mu.Lock()
	v.ops.volInUse[v.data] = true
	v.ops.mu.Unlock()
	out, err := v.deleteVolsAs(v.sess, "p/web", "p/web", true)
	if err != nil {
		t.Fatal(err)
	}
	if s := v.wait(out.Job); s != jobs.StateSucceeded {
		t.Fatalf("job %s: %s", s, v.jobError(out.Job))
	}
	if v.rows(`SELECT COUNT(*) FROM services`) != 0 {
		t.Fatal("the service is still there")
	}
	raw, _ := json.Marshal(map[string]any{"job": out.Job})
	res, err := v.reg.Invoke(context.Background(), v.sess, "services.delete_result", raw, actions.Options{})
	if err != nil {
		t.Fatal(err)
	}
	got := res.Out.(DeleteResultOut)
	if got.Service != "p/web" || got.State != jobs.StateSucceeded || len(got.Volumes) != 2 ||
		got.Volumes[0] != "volume "+v.data+" kept: in use by another container" || got.Volumes[1] != "volume "+v.logs+" removed" {
		t.Errorf("%+v", got)
	}
	// Not an admin: refused. Not a delete job, or no job: not found.
	if _, err := v.reg.Invoke(context.Background(), rigWrite, "services.delete_result", raw, actions.Options{}); !errors.Is(err, actions.ErrDenied) {
		t.Errorf("a write token: %v", err)
	}
	for _, id := range []int64{9999, 1} {
		raw, _ := json.Marshal(map[string]any{"job": id})
		if _, err := v.reg.Invoke(context.Background(), v.sess, "services.delete_result", raw, actions.Options{}); err != nil && !errors.Is(err, actions.ErrNotFound) {
			t.Errorf("job %d: %v", id, err)
		}
	}
	// A delete with the flag off says so; one that cannot tell says unknown.
	v2 := newVolumeDelRig(t)
	o2, _ := v2.deleteVolsAs(v2.sess, "p/web", "p/web", false)
	v2.wait(o2.Job)
	var res2 string
	v2.st.R.QueryRow(`SELECT result FROM jobs WHERE id = ?`, o2.Job).Scan(&res2)
	if !strings.Contains(res2, "kept: delete_volumes off") || strings.Contains(res2, "removed") {
		t.Errorf("flag off: %s", res2)
	}
	v3 := newVolumeDelRig(t)
	v3.ops.volRemoveFn = func(string) error { return &agent.OpError{Code: agent.CodeTimeout, Msg: "t"} }
	o3, _ := v3.deleteVolsAs(v3.sess, "p/web", "p/web", true)
	v3.wait(o3.Job)
	var res3 string
	v3.st.R.QueryRow(`SELECT result FROM jobs WHERE id = ?`, o3.Job).Scan(&res3)
	if !strings.Contains(res3, "unknown") {
		t.Errorf("a timeout: %s", res3)
	}
}

// The saved result never exceeds 4 KiB, whatever the number of volumes.
func TestDeleteResultIsBounded(t *testing.T) {
	g := newRRig(t)
	g.start(true)
	var notes []string
	for i := 0; i < 400; i++ {
		notes = append(notes, "volume sd-01234567-s1-"+strings.Repeat("x", 30)+" removed")
	}
	d, job := g.deploy(g.svc)
	_ = d
	mustExec(t, g.st, `UPDATE jobs SET state = 'running' WHERE id = ?`, job)
	g.runner.saveDeleteResult(job, notes)
	var res string
	if err := g.st.R.QueryRow(`SELECT result FROM jobs WHERE id = ?`, job).Scan(&res); err != nil || len(res) == 0 || len(res) > jobs.MaxResultBytes {
		t.Fatalf("result of %d bytes: %v", len(res), err)
	}
}

// A preview's service takes its volumes with it whatever was asked, and one that another
// container holds fails the delete: a copy of data does not stay behind.
func TestDeleteOfAPreviewsServiceLeavesNoData(t *testing.T) {
	v := newVolumeDelRig(t)
	makePreview(t, v.st, "p", "active")
	v.ops.mu.Lock()
	v.ops.volInUse[v.data] = true
	v.ops.mu.Unlock()
	out, err := v.deleteVolsAs(v.sess, "p/web", "p/web", false)
	if err != nil {
		t.Fatal(err)
	}
	if s := v.wait(out.Job); s != jobs.StateFailed || !strings.Contains(v.jobError(out.Job), "in use by another container") || v.rows(`SELECT COUNT(*) FROM services`) != 1 {
		t.Fatalf("job %s: %s", s, v.jobError(out.Job))
	}
	v.ops.mu.Lock()
	v.ops.volInUse[v.data] = false
	v.ops.mu.Unlock()
	out, err = v.deleteVolsAs(v.sess, "p/web", "p/web", false)
	if err != nil {
		t.Fatal(err)
	}
	if s := v.wait(out.Job); s != jobs.StateSucceeded || len(v.volumes()) != 0 {
		t.Fatalf("job %s: %s, left %v", s, v.jobError(out.Job), v.volumes())
	}
}
