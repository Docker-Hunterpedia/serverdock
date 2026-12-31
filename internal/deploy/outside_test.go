package deploy

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/Docker-Hunterpedia/serverdock/internal/agent/dockerapi"
	"github.com/Docker-Hunterpedia/serverdock/internal/agentops"
	"github.com/Docker-Hunterpedia/serverdock/internal/policy"
	"github.com/Docker-Hunterpedia/serverdock/internal/statebackup"
	"github.com/Docker-Hunterpedia/serverdock/internal/store"
)

func setMarks(t *testing.T, st *store.Store, deploy, service, project int64) {
	t.Helper()
	mustExec(t, st, `INSERT INTO meta(key, value) VALUES (?, ?) ON CONFLICT(key) DO UPDATE SET value = excluded.value`, statebackup.OutsideKey,
		fmt.Sprintf(`{"deploy":%d,"service":%d,"project":%d}`, deploy, service, project))
}

func TestOutsideRule(t *testing.T) {
	st := openStore(t)
	svc := addService(t, st, "web")
	committed := addDeploy(t, st, svc, 1, "succeeded", nil)
	mustExec(t, st, `UPDATE deploys SET committed_at = '2026-01-01T00:00:00.000Z' WHERE id = ?`, committed)
	open := addDeploy(t, st, svc, 2, "failed", nil)
	const mark = 1000
	for _, c := range []struct {
		name                 string
		mark, active, deploy int64
		activeUp, want       bool
	}{
		{"never restored", 0, committed, 500, false, false},
		{"no row, before the restore", mark, committed, 500, true, true},
		{"no row, no live version", mark, 0, 500, false, true},
		{"made after the restore", mark, committed, mark + 1, false, false},
		{"the live one", mark, committed, committed, false, false},
		{"deployed again since", mark, mark + 5, 500, false, false},
		{"committed and not live", mark, open, committed, false, false},
		{"never committed, the live one runs", mark, committed, open, true, false},
		{"never committed, the live one does not run", mark, committed, open, false, true},
	} {
		if got := outsideRule(context.Background(), st.R, c.mark, c.active, c.deploy, c.activeUp); got != c.want {
			t.Errorf("%s: %v, want %v", c.name, got, c.want)
		}
	}
}

// The same rule on an enrolled server's sync: an app added since is kept, an ordinary orphan
// goes.
func TestResyncOfAnEnrolledServerKeepsOutsideContainers(t *testing.T) {
	g := newRecRig(t, func(_ *recRig, c *ReconcilerConfig) { c.Server, c.Proxy = "web1", false })
	setMarks(t, g.st, 1000, 1000, 1000)
	added := g.put(900, 901, 1, "10.250.0.9", true)
	newer := g.put(900, 1001, 1, "10.250.0.10", true)
	if _, err := g.rec.fullResync(context.Background(), true, nil); err != nil {
		t.Fatal(err)
	}
	if !g.runningC(added) {
		t.Error("the app added since the backup was removed")
	}
	if g.runningC(newer) {
		t.Error("an orphan made after the restore stayed")
	}
}

// The logs and the network of what was made before the restore stay, although they have no row.
func TestSweepsLeaveWhatWasMadeBeforeARestore(t *testing.T) {
	st := openStore(t)
	setMarks(t, st, 1000, 100, 100)
	root := filepath.Join(t.TempDir(), "logs")
	for _, id := range []int64{50, 101} {
		if err := os.MkdirAll(filepath.Join(root, strconv.FormatInt(id, 10)), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	(&DeployLogs{Root: root, DB: st}).Sweep(context.Background())
	if _, err := os.Stat(filepath.Join(root, "50")); err != nil {
		t.Error("the logs of an app added since the backup were removed")
	}
	if _, err := os.Stat(filepath.Join(root, "101")); err == nil {
		t.Error("the logs of a deleted app stayed")
	}
	if ok, err := restoredNotDeployed(context.Background(), st.R, 1001); ok || err != nil {
		t.Error("an app deployed after the restore counts as restored", err)
	}
}

// The network of a project that was added after the restored backup stays.
func TestOrphanNetworkOfAnOutsideProjectStays(t *testing.T) {
	nets := &fakeNets{}
	r := newProjRecRig(t, nets)
	setMarks(t, r.st, 1000, 1000, 42)
	old, new := policy.ProjectNetworkName(instance, 41), policy.ProjectNetworkName(instance, 43)
	r.ops.pnets = map[string]string{old: "10.250.9.0/25", new: "10.250.10.0/25"}
	nets.nets = []dockerapi.NetworkSubnet{projNet(old, ourProjLabels(41)), projNet(new, ourProjLabels(43))}
	r.rc.removeOrphanNetworks(context.Background())
	if len(r.ops.pnetRemoveSeq) != 1 || r.ops.pnetRemoveSeq[0] != new {
		t.Errorf("removed %v, want only %s", r.ops.pnetRemoveSeq, new)
	}
}

// Nothing of an app that is being deleted is started again.
func TestStoppedOutsideStaysWhileTheAppIsBeingDeleted(t *testing.T) {
	g := newRecRig(t, nil)
	svc := addService(t, g.st, "going")
	mustExec(t, g.st, `UPDATE services SET needs_attention = ? WHERE id = ?`, AttentionDeleteInterrupted, svc)
	if _, err := g.rec.startOutside(context.Background(), StartOutsideIn{Service: svc}); err == nil || !strings.Contains(err.Error(), "deleted") {
		t.Fatal(err)
	}
}

// What a failed "Deploy again" stopped is not started once a person has stopped the app. A
// Stop that only came with the restored state does not count: the backup may be older than a
// Start.
func TestStoppedOutsideStaysAfterAStop(t *testing.T) {
	g := newRecRig(t, nil)
	svc := addService(t, g.st, "halted")
	added := g.put(svc, 901, 1, "10.250.0.9", false)
	record := func() {
		mustExec(t, g.st, `INSERT INTO meta(key, value) VALUES (?, ?) ON CONFLICT(key) DO UPDATE SET value = excluded.value`, stoppedOutsideKey(svc), `["`+added+`"]`)
	}
	record()
	mustExec(t, g.st, `UPDATE services SET stopped_at = 'x', stopped_by_kind = 'user', stopped_by_id = '1' WHERE id = ?`, svc)
	out, err := g.rec.startOutside(context.Background(), StartOutsideIn{Service: svc})
	if err != nil || out.Started != 0 || g.runningC(added) {
		t.Fatalf("a stopped app was started: %+v %v", out, err)
	}
	if ids, _ := stoppedOutside(context.Background(), g.st.R, svc); len(ids) != 1 {
		t.Error("the record was forgotten")
	}
	// Only the restored state's word: what the deploy stopped comes back.
	mustExec(t, g.st, `UPDATE services SET restore_hold = 1, stopped_by_kind = NULL, stopped_by_id = NULL WHERE id = ?`, svc)
	out, err = g.rec.startOutside(context.Background(), StartOutsideIn{Service: svc})
	if err != nil || out.Started != 1 || !g.runningC(added) {
		t.Fatalf("not started again: %+v %v", out, err)
	}
}

// A Stop of an app that runs outside, cut off before its container was down, is finished by
// the resync, and nothing starts it afterwards.
func TestResyncFinishesAStopOfAnOutsideApp(t *testing.T) {
	g := newRecRig(t, func(_ *recRig, c *ReconcilerConfig) { c.Proxy = false })
	setMarks(t, g.st, 1000, 1000, 1000)
	svc := addService(t, g.st, "halted")
	up := g.put(svc, 901, 1, "10.250.0.9", true)
	mustExec(t, g.st, `UPDATE services SET stopped_at = 'x', stopped_by_kind = 'user', stopped_by_id = '1', stop_job_id = 1 WHERE id = ?`, svc)
	for i := range 2 {
		if _, err := g.rec.fullResync(context.Background(), true, nil); err != nil {
			t.Fatal(err)
		}
		if g.runningC(up) {
			t.Fatalf("resync %d: the stopped app runs", i+1)
		}
	}
}

// A connected server that cannot be reached is named, never passed over: the list says it was
// not checked, a removal says the app may still run there, and an app that is found nowhere
// is not reported as gone.
func TestOutsideNamesTheServersThatCannotBeAsked(t *testing.T) {
	ctx := context.Background()
	g := newRecRig(t, nil)
	setMarks(t, g.st, 1000, 1000, 1000)
	mustExec(t, g.st, `INSERT INTO servers(name, state, cert_serial, cert_sha256, cert_not_after, enrolled_at, created_at, updated_at) VALUES ('away', 'enrolled', '01', '01', 'x', 'x', 'x', 'x')`)
	away := newFakeJobServers()
	away.err = errors.New("the server is offline")
	g.runner.cfg.Servers = away
	added := g.put(900, 901, 1, "10.250.0.9", true)
	// The real agent sends the Docker name with an inspect; the fake does not.
	g.ops.inspectFn = func(_ context.Context, id string) (agentops.ContainerState, error, bool) {
		g.ops.mu.Lock()
		defer g.ops.mu.Unlock()
		c := g.ops.cs[id]
		if c == nil {
			return agentops.ContainerState{}, nil, false
		}
		return agentops.ContainerState{ID: id, Name: c.name, Running: c.running, State: "running", Owned: true}, nil, true
	}

	apps, unchecked, err := g.runner.OutsideApps(ctx)
	if err != nil || len(apps) != 1 || apps[0].Service != 900 || !slices.Equal(unchecked, []string{"away"}) {
		t.Fatalf("list: %+v %v %v", apps, unchecked, err)
	}
	// Not found here: it may be on the server that does not answer, and the refusal says so.
	if _, unchecked, err := g.runner.removeOutside(ctx, 902, "p-w"); !errors.Is(err, errOutsideName) || !strings.Contains(err.Error(), "away") || len(unchecked) != 1 {
		t.Fatalf("unknown app: %v %v", unchecked, err)
	}
	n, unchecked, err := g.runner.removeOutside(ctx, 900, apps[0].Name)
	if err != nil || n != 1 || !slices.Equal(unchecked, []string{"away"}) {
		t.Fatalf("remove: %d %v %v", n, unchecked, err)
	}
	if g.runningC(added) {
		t.Error("the container here was not removed")
	}
	if len(away.asked) == 0 || away.freed != 0 {
		t.Errorf("asked %v, leases ended %d", away.asked, away.freed)
	}
}
