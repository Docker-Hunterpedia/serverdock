//go:build integration

package deploy

// Plan 0054 D6, each row against real Docker: what a restore of an older state must leave
// alone, and how "Deploy again" takes over.

import (
	"context"
	"database/sql"
	"fmt"
	"os"
	"os/exec"
	"strings"
	"testing"

	"github.com/Docker-Hunterpedia/serverdock/internal/policy"
	"github.com/Docker-Hunterpedia/serverdock/internal/statebackup"
)

// restoreTo makes the database look as a restore leaves it: the live version is deploy, what
// came later is unknown, and the id counters are raised with their mark.
func (x *itRunner) restoreTo(t *testing.T, deploy int64, forget ...int64) int64 {
	t.Helper()
	var mark int64
	if err := x.st.R.QueryRow(`SELECT max(id) + 1000 FROM deploys`).Scan(&mark); err != nil {
		t.Fatal(err)
	}
	for _, d := range forget {
		mustExec(t, x.st, `DELETE FROM deploys WHERE id = ?`, d)
	}
	mustExec(t, x.st, `UPDATE services SET active_deploy_id = ?, restore_hold = 1, needs_attention = NULL WHERE id = ?`, deploy, x.svc)
	mustExec(t, x.st, `UPDATE sqlite_sequence SET seq = ? WHERE name = 'deploys'`, mark)
	mustExec(t, x.st, `INSERT INTO meta(key, value) VALUES (?, ?) ON CONFLICT(key) DO UPDATE SET value = excluded.value`, statebackup.OutsideKey,
		fmt.Sprintf(`{"deploy":%d,"service":%d,"project":1000}`, mark, x.svc+1000))
	return mark
}

func (x *itRunner) resync(t *testing.T, rec *Reconciler) {
	t.Helper()
	if _, err := rec.fullResync(x.g.ctx, false, nil); err != nil {
		t.Fatal(err)
	}
}

func (x *itRunner) runningOfDeploy(t *testing.T, d int64) int {
	t.Helper()
	out := itDocker(t, "ps", "-q", "--filter", "label=serverdock.instance="+x.g.inst, "--filter", "label=serverdock.deploy="+itoa(d))
	return len(strings.Fields(out))
}

// two deploys an app with a volume and writes into the second one, then restores to the first.
type outsideRig struct {
	*itRunner
	rec    *Reconciler
	snap   Snapshot
	d1, d2 int64
}

func newOutsideRig(t *testing.T) *outsideRig {
	t.Helper()
	g, ref := newSwitchRig(t)
	x := newITRunner(t, g, nil)
	mustExec(t, x.st, `UPDATE services SET container_port = 8080 WHERE id = ?`, x.svc)
	o := &outsideRig{itRunner: x, rec: x.reconciler(t), snap: itStopFirstSnapshot(ref, SnapMount{Kind: "volume", Source: "data", Target: "/data"})}
	t.Cleanup(func() {
		_ = exec.Command("docker", "volume", "rm", "-f", policy.VolumeDockerName(g.inst, x.svc, "data")).Run()
	})
	var err error
	if o.d1, err = x.deploy(t, o.snap); err != nil {
		t.Fatal(err)
	}
	if o.d2, err = x.deploy(t, o.snap); err != nil {
		t.Fatal(err)
	}
	if code, body := itHTTP(t, "POST", o.dataURL(t, o.d2), "written-since"); code != 200 || body != "written-since" {
		t.Fatalf("writing: %d %q", code, body)
	}
	return o
}

func (o *outsideRig) dataURL(t *testing.T, d int64) string {
	t.Helper()
	ip := strings.TrimSpace(itDocker(t, "inspect", "-f", `{{range .NetworkSettings.Networks}}{{.IPAddress}} {{end}}`, o.containerOf(t, d)))
	return "http://" + strings.Fields(ip)[0] + ":8080/cgi-bin/data"
}

func (o *outsideRig) containerOf(t *testing.T, d int64) string {
	t.Helper()
	ids := strings.Fields(itDocker(t, "ps", "-aq", "--filter", "label=serverdock.instance="+o.g.inst, "--filter", "label=serverdock.deploy="+itoa(d)))
	if len(ids) != 1 {
		t.Fatalf("deploy %d has %d containers", d, len(ids))
	}
	return ids[0]
}

// Deployed since the backup: the newer container runs on with its data.
func TestOutsideDeployedSinceIsKept(t *testing.T) {
	o := newOutsideRig(t)
	o.restoreTo(t, o.d1, o.d2)
	o.resync(t, o.rec)
	o.resync(t, o.rec)
	if o.runningOfDeploy(t, o.d2) != 1 {
		t.Fatal("the container deployed since the backup was stopped or removed")
	}
	if _, body := itHTTP(t, "GET", o.dataURL(t, o.d2), ""); body != "written-since" {
		t.Errorf("its data: %q", body)
	}
	apps, _, err := o.r.OutsideApps(o.g.ctx)
	if err != nil || len(apps) != 1 || !apps[0].Known || !apps[0].Running {
		t.Fatalf("outside apps: %+v %v", apps, err)
	}
	if _, _, err := o.r.removeOutside(o.g.ctx, o.svc, apps[0].Name); err == nil {
		t.Error("an app ServerDock knows could be removed as unknown")
	}
}

// A deploy that was under way when the backup was made: its row is there, never committed.
func TestOutsideDeployUnderWayAtBackupIsKept(t *testing.T) {
	o := newOutsideRig(t)
	o.restoreTo(t, o.d1)
	mustExec(t, o.st, `UPDATE deploys SET status = 'failed', reason_code = 'interrupted', committed_at = NULL WHERE id = ?`, o.d2)
	mustExec(t, o.st, `UPDATE services SET needs_attention = ? WHERE id = ?`, AttentionVersionsKept, o.svc)
	o.resync(t, o.rec)
	if o.runningOfDeploy(t, o.d2) != 1 {
		t.Fatal("the only running container of the app was removed")
	}
	// "Deploy again" is allowed although the boot pass flagged the app.
	err := o.st.WriteTx(context.Background(), func(tx *sql.Tx) error { return keptCheck(context.Background(), tx, o.svc, "stop_first") })
	if err != nil {
		t.Errorf("the deploy is refused when it is queued: %v", err)
	}
	d3, err := o.deploy(t, o.snap)
	if err != nil {
		t.Fatal(err)
	}
	o.resync(t, o.rec)
	if o.containersOfDeploy(t, o.d2) != 0 || o.runningOfDeploy(t, d3) != 1 {
		t.Error("after the new deploy the old container should be gone and the new one running")
	}
}

// "Deploy again": the outside container is stopped before the new one starts, and removed only
// after the commit. Never two at once.
func TestOutsideDeployAgain(t *testing.T) {
	o := newOutsideRig(t)
	o.restoreTo(t, o.d1, o.d2)
	o.resync(t, o.rec)
	looked := false
	hook := func(name string) {
		if name == "outside_stopped" {
			looked = true
			if n := o.runningOfDeploy(t, o.d2); n != 0 {
				t.Error("the outside container still runs when the new version is about to start")
			}
			if o.containersOfDeploy(t, o.d2) != 1 {
				t.Error("the outside container was removed before the new version is live")
			}
		}
	}
	o.r.trace = hook
	d3, err := o.deploy(t, o.snap)
	if err != nil {
		t.Fatal(err)
	}
	if !looked {
		t.Error("the outside container was never stopped")
	}
	o.resync(t, o.rec)
	if o.containersOfDeploy(t, o.d2) != 0 {
		t.Error("the old container is still there after the commit")
	}
	if _, body := itHTTP(t, "GET", o.dataURL(t, d3), ""); body != "written-since" {
		t.Errorf("the new version does not see the data: %q", body)
	}
}

// A failing "Deploy again" leaves the outside container running with its data.
func TestOutsideDeployAgainFails(t *testing.T) {
	o := newOutsideRig(t)
	o.restoreTo(t, o.d1, o.d2)
	o.resync(t, o.rec)
	bad := o.snap
	bad.Health = SnapHealth{Kind: "http", Path: "/nothing-here", TimeoutS: 5, Passes: 1}
	d3, err := o.deploy(t, bad)
	if err == nil {
		t.Fatal("the deploy should fail its health check")
	}
	if o.containersOfDeploy(t, d3) != 0 {
		t.Fatal("the candidate is still there")
	}
	if o.runningOfDeploy(t, o.d2) != 1 {
		_, _, reason, _ := o.row(t, d3)
		t.Fatalf("the outside container was not started again: %s", reason)
	}
	if _, body := itHTTP(t, "GET", o.dataURL(t, o.d2), ""); body != "written-since" {
		t.Errorf("its data: %q", body)
	}
	if ids, err := stoppedOutside(o.g.ctx, o.st.R, o.svc); err != nil || len(ids) != 0 {
		t.Errorf("the record is left: %v %v", ids, err)
	}
	o.resync(t, o.rec)
	if o.runningOfDeploy(t, o.d2) != 1 {
		t.Error("a later resync took it away")
	}
}

// Killed after the outside container was stopped: the next resync starts it again.
func TestOutsideStoppedByAKilledDeployComesBack(t *testing.T) {
	o := newOutsideRig(t)
	o.restoreTo(t, o.d1, o.d2)
	o.resync(t, o.rec)
	id := o.containerOf(t, o.d2)
	full := strings.TrimSpace(itDocker(t, "inspect", "-f", "{{.Id}}", id))
	mustExec(t, o.st, `INSERT INTO meta(key, value) VALUES (?, ?)`, stoppedOutsideKey(o.svc), `["`+full+`"]`)
	itDocker(t, "stop", "-t", "1", id)
	o.resync(t, o.rec)
	if o.runningOfDeploy(t, o.d2) != 1 {
		t.Fatal("the stopped container was not started again")
	}
	// One that a person stopped (no record) stays stopped.
	itDocker(t, "stop", "-t", "1", id)
	o.resync(t, o.rec)
	if o.runningOfDeploy(t, o.d2) != 0 {
		t.Error("a container that nobody's deploy stopped was started")
	}
}

// Added since the backup: it runs on, is listed, and goes only when a person says so. Its
// volume stays.
func TestOutsideAddedSince(t *testing.T) {
	o := newOutsideRig(t)
	o.restoreTo(t, o.d1, o.d2)
	id := o.containerOf(t, o.d2)
	mustExec(t, o.st, `UPDATE services SET active_deploy_id = NULL WHERE id = ?`, o.svc)
	mustExec(t, o.st, `DELETE FROM jobs`)
	mustExec(t, o.st, `DELETE FROM services WHERE id = ?`, o.svc)
	o.resync(t, o.rec)
	if o.runningOfDeploy(t, o.d2) != 1 {
		t.Fatal("an app added since the backup was removed")
	}
	apps, unchecked, err := o.r.OutsideApps(o.g.ctx)
	if err != nil || len(unchecked) != 0 || len(apps) != 1 || apps[0].Known || apps[0].Service != o.svc || apps[0].Name == "" {
		t.Fatalf("outside apps: %+v %v %v", apps, unchecked, err)
	}
	if _, _, err := o.r.removeOutside(o.g.ctx, o.svc, "something-else"); err == nil {
		t.Error("removed with a wrong name")
	}
	if n, _, err := o.r.removeOutside(o.g.ctx, o.svc, apps[0].Name); err != nil || n != 1 {
		t.Fatalf("remove: %d %v", n, err)
	}
	if itDocker(t, "ps", "-aq", "--filter", "id="+id) != "" {
		t.Error("the container is still there")
	}
	if !strings.Contains(itDocker(t, "volume", "ls", "-q"), policy.VolumeDockerName(o.g.inst, o.svc, "data")) {
		t.Error("the volume was removed")
	}
}

// Networks and a restore (plan 0053 with plan 0054). At the time of the backup web and its
// database are on a network of their own. After it, a new app (api) with its own database
// (store) was added, and both apps' database db was given to api on another network. After
// the restore neither app loses a database by itself; "Apply now" separates as saved.
func TestOutsideNetworksAreKeptUntilApplyNow(t *testing.T) {
	n := newIsoRig(t)
	ref := os.Getenv("SD_TEST_APP_IMAGE")
	n.svc["p/store"] = addServiceTo(t, n.x.st, 1, "store")
	mustExec(t, n.x.st, `UPDATE services SET container_port = 8080`)
	d, err := n.x.deployService(t, n.svc["p/store"], itPeerSnapshot(ref, "/cgi-bin/id", 30))
	if err != nil {
		t.Fatal(err)
	}
	n.deploy["p/store"] = d
	n.call("networks.save", map[string]any{"project": "p", "create": []map[string]any{{"name": "back", "services": []string{"web", "db"}}}})
	n.call("networks.save", map[string]any{"project": "p", "create": []map[string]any{{"name": "later", "services": []string{"api", "store", "db"}}}})
	web, api, db, store := n.container("p/web"), n.container("p/api"), n.container("p/db"), n.container("p/store")
	n.nets.Wait()

	uses := func(when string, want bool, from, to, name string) {
		t.Helper()
		if body, ok := isoFetch(from, name); (ok && body == "app-"+to[:12]) != want {
			t.Errorf("%s: reaches %s: %v, want %v (%q)", when, name, !want, want, body)
		}
	}
	uses("before", true, web, db, "db")
	uses("before", true, api, db, "db")
	uses("before", true, api, store, "store")

	// The database as the backup had it: no api, no store, no network "later".
	var mark int64
	if err := n.x.st.R.QueryRow(`SELECT max(id) + 1000 FROM deploys`).Scan(&mark); err != nil {
		t.Fatal(err)
	}
	mustExec(t, n.x.st, `DELETE FROM networks WHERE name = 'later'`)
	for _, name := range []string{"p/api", "p/store"} {
		mustExec(t, n.x.st, `UPDATE services SET active_deploy_id = NULL WHERE id = ?`, n.svc[name])
		mustExec(t, n.x.st, `DELETE FROM deploys WHERE service_id = ?`, n.svc[name])
		mustExec(t, n.x.st, `DELETE FROM services WHERE id = ?`, n.svc[name])
	}
	mustExec(t, n.x.st, `UPDATE services SET network_applied_rev = network_rev`)
	mustExec(t, n.x.st, `UPDATE sqlite_sequence SET seq = ? WHERE name = 'deploys'`, mark)
	mustExec(t, n.x.st, `INSERT INTO meta(key, value) VALUES (?, ?) ON CONFLICT(key) DO UPDATE SET value = excluded.value`, statebackup.OutsideKey,
		fmt.Sprintf(`{"deploy":%d,"service":100000,"project":100000}`, mark))

	nets := func() string {
		var out []string
		for _, c := range []string{web, api, db, store} {
			out = append(out, itDocker(t, "inspect", "-f", `{{range $n, $v := .NetworkSettings.Networks}}{{$n}} {{end}}`, c))
		}
		return strings.Join(out, " | ")
	}
	before := nets()
	n.nets.Repair(context.Background(), "")
	if got := nets(); got != before {
		t.Errorf("the repair changed networks:\n%s\n%s", before, got)
	}
	uses("after the restore", true, web, db, "db")
	uses("after the restore", true, api, db, "db")
	uses("after the restore", true, api, store, "store")
	pending := func(name string) bool { return pendingNow(t, n.x.st, n.svc[name]) }
	if !pending("p/db") || pending("p/web") {
		t.Errorf("not applied is said of what differs only: db %v, web %v", pending("p/db"), pending("p/web"))
	}

	n.call("networks.save", map[string]any{"project": "p"}) // Apply now
	n.nets.Wait()
	uses("after Apply now", true, web, db, "db")
	uses("after Apply now", false, api, db, "db")
	uses("after Apply now", true, api, store, "store")
	n.nets.Repair(context.Background(), "")
	if pending("p/db") || pending("p/web") {
		t.Error("applied, and said as not applied again")
	}
}
