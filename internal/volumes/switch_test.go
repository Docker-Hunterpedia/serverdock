package volumes

import (
	"context"
	"database/sql"
	"encoding/json"
	"slices"
	"strings"
	"testing"

	"github.com/Docker-Hunterpedia/serverdock/internal/actions"
	"github.com/Docker-Hunterpedia/serverdock/internal/deploy"
	"github.com/Docker-Hunterpedia/serverdock/internal/jobs"
)

// live gives the rig's service a live version that mounts the volume.
func (g *rig) live() {
	g.t.Helper()
	raw, err := deploy.Snapshot{ImageRef: "nginx:1", ContainerPort: 80, Health: deploy.SnapHealth{Kind: "tcp", TimeoutS: 60, Passes: 3}, Strategy: "stop_first", DrainS: 10, StopGraceS: 10,
		Mounts: []deploy.SnapMount{{Kind: "volume", Source: "data", Target: "/data"}}}.Marshal()
	if err != nil {
		g.t.Fatal(err)
	}
	for _, q := range []string{
		`INSERT INTO deploys(id, service_id, number, kind, snapshot_json, status, image_id, actor_kind, actor_id, created_at, committed_at) VALUES (7, 1, 1, 'deploy', '` + string(raw) + `', 'succeeded', 'sha256:` + strings.Repeat("a", 64) + `', 'user', '1', 'x', 'x')`,
		`UPDATE services SET active_deploy_id = 7 WHERE id = 1`,
	} {
		if _, err := g.d.DB.W.Exec(q); err != nil {
			g.t.Fatal(err)
		}
	}
}

func (g *rig) confirm(name string, in any) (any, error) {
	raw, _ := json.Marshal(in)
	res, err := g.reg.Invoke(context.Background(), admin(), name, raw, actions.Options{Confirm: svc})
	return res.Out, err
}

func (g *rig) spare(state, reason, part string) int64 {
	g.t.Helper()
	res, err := g.d.DB.W.Exec(`INSERT INTO spare_volumes(service_id, volume, part, state, reason, target, created_at, since) VALUES (1, 'data', ?, ?, ?, '/data', 'x', 'x')`, part, state, reason)
	if err != nil {
		g.t.Fatal(err)
	}
	id, _ := res.LastInsertId()
	return id
}

func (g *rig) rows(q string) (out string) {
	g.t.Helper()
	if err := g.d.DB.R.QueryRow(`SELECT COALESCE(group_concat(x, ' '), '') FROM (` + q + `)`).Scan(&out); err != nil {
		g.t.Fatal(err)
	}
	return out
}

func TestSwitchQueuesADataDeployAndKeepsTheOldVolume(t *testing.T) {
	g := newRig(t)
	g.live()
	id := g.spare("ready", "restore", "0a1b2c3d")
	in := map[string]any{"service": svc, "volume": "data", "to": id}
	if _, err := g.call(admin(), "volumes.switch", in); err == nil {
		t.Fatal("switched without the typed name")
	}
	if _, err := g.confirm("volumes.switch", map[string]any{"service": svc, "volume": "data", "to": 99}); err == nil {
		t.Fatal("switched to a volume that does not exist")
	}
	g.running = "a one-off command"
	if _, err := g.confirm("volumes.switch", in); err == nil || !strings.Contains(err.Error(), "is running") {
		t.Fatal(err)
	}
	g.running = ""
	out, err := g.confirm("volumes.switch", in)
	if err != nil {
		t.Fatal(err)
	}
	var raw string
	if err := g.d.DB.R.QueryRow(`SELECT d.snapshot_json FROM deploys d JOIN jobs j ON j.id = d.job_id WHERE j.id = ? AND j.kind = ?`, out.(SwitchOut).Job, jobs.KindDataDeploy).Scan(&raw); err != nil {
		t.Fatal(err)
	}
	snap, err := deploy.ParseSnapshot(raw)
	if err != nil || snap.Switch == nil || *snap.Switch != (deploy.DataSwitch{Reason: "restore", Volume: "data", ToPart: "0a1b2c3d"}) || snap.Mounts[0].Part != "0a1b2c3d" || snap.Strategy != "stop_first" {
		t.Fatalf("%v %s", err, raw)
	}
	if _, err := g.confirm("volumes.remove_kept", map[string]any{"service": svc, "spare": id}); err == nil || !strings.Contains(err.Error(), "switched") {
		t.Fatal("a volume a queued switch goes to was removed: ", err)
	}

	// What the deploy's commit records.
	if err := g.d.DB.WriteTx(context.Background(), func(tx *sql.Tx) error {
		return g.d.CommitSwitch(context.Background(), tx, deploy.DataDeploy{Deploy: 7, Service: 1, Snapshot: snap})
	}); err != nil {
		t.Fatal(err)
	}
	if got := g.rows(`SELECT part x FROM service_volumes`); got != "0a1b2c3d" {
		t.Fatal(got)
	}
	if got := g.rows(`SELECT state || ':' || reason || ':' || part x FROM spare_volumes`); got != "kept:restore:" {
		t.Fatal(got)
	}
	if got := g.rows(`SELECT reason || ':' || to_part x FROM volume_switches`); got != "restore:0a1b2c3d" {
		t.Fatal(got)
	}
	if err := g.d.Committed(context.Background(), deploy.DataDeploy{}); err != nil {
		t.Fatal(err)
	}
	if got := g.rows(`SELECT kind x FROM jobs WHERE kind = 'housekeeping' AND state = 'queued'`); got != "housekeeping" {
		t.Fatal("no state backup was queued: ", got)
	}
}

func TestRemoveKeptAndKeepCurrent(t *testing.T) {
	g := newRig(t)
	found := g.spare("found", "found", "0a1b2c3d")
	if _, err := g.confirm("volumes.remove_kept", map[string]any{"service": svc, "spare": found}); err == nil || len(g.agent.removed) != 0 {
		t.Fatal("found data was removed: ", err)
	}
	g.must(admin(), "volumes.keep_current", map[string]any{"service": svc, "volume": "data"})
	if got := g.rows(`SELECT state x FROM spare_volumes`); got != "kept" {
		t.Fatal(got)
	}
	// The volume in use is never removed, whatever a row says.
	inUse := g.spare("kept", "restore", "")
	if _, err := g.confirm("volumes.remove_kept", map[string]any{"service": svc, "spare": inUse}); err == nil || len(g.agent.removed) != 0 {
		t.Fatal(err)
	}
	if _, err := g.confirm("volumes.remove_kept", map[string]any{"service": svc, "spare": found}); err != nil {
		t.Fatal(err)
	}
	if len(g.agent.removed) != 1 || g.agent.removed[0] != "sd-01234567-s1-data.0a1b2c3d" {
		t.Fatal(g.agent.removed)
	}

	// Another version of a database is reached by its undo only.
	for _, q := range []string{
		`INSERT INTO databases(service_id, engine, db_name, db_user, engine_version, created_at) VALUES (1, 'postgres', 'app', 'app', '17', 'x')`,
		`UPDATE service_volumes SET target = '/var/lib/postgresql/data'`,
	} {
		if _, err := g.d.DB.W.Exec(q); err != nil {
			t.Fatal(err)
		}
	}
	id := g.spare("ready", "restore", "1a1b2c3d")
	if _, err := g.d.DB.W.Exec(`UPDATE spare_volumes SET engine_version = '18' WHERE id = ?`, id); err != nil {
		t.Fatal(err)
	}
	if _, err := g.confirm("volumes.switch", map[string]any{"service": svc, "volume": "data", "to": id}); err == nil || !strings.Contains(err.Error(), "upgrade_undo") {
		t.Fatal(err)
	}
}

// A found volume runs with the image of the version its files say, one whose version cannot be
// told is refused, and so is one that was being filled when the state was saved.
func TestSwitchToAFoundDatabaseVolume(t *testing.T) {
	g := newRig(t)
	g.live()
	for _, q := range []string{
		`INSERT INTO databases(service_id, engine, db_name, db_user, engine_version, created_at) VALUES (1, 'postgres', 'app', 'app', '17', 'x')`,
		`UPDATE service_volumes SET target = '/var/lib/postgresql/data'`,
	} {
		if _, err := g.d.DB.W.Exec(q); err != nil {
			t.Fatal(err)
		}
	}
	says := ""
	g.d.Version = func(context.Context, int64, string, string) (string, error) { return says, nil }
	id := g.spare("found", "found", "1a1b2c3d")
	in := map[string]any{"service": svc, "volume": "data", "to": id}
	if _, err := g.confirm("volumes.switch", in); err == nil || !strings.Contains(err.Error(), "cannot tell which version") {
		t.Fatal(err)
	}
	if _, err := g.d.DB.W.Exec(`UPDATE spare_volumes SET error = 'was being filled' WHERE id = ?`, id); err != nil {
		t.Fatal(err)
	}
	says = "18"
	if _, err := g.confirm("volumes.switch", in); err == nil || !strings.Contains(err.Error(), "still being filled") {
		t.Fatal(err)
	}
	if _, err := g.d.DB.W.Exec(`UPDATE spare_volumes SET error = NULL WHERE id = ?`, id); err != nil {
		t.Fatal(err)
	}
	// What volumes.list says before the switch is what its answer says after.
	var notes []string
	for _, v := range g.must(admin(), "volumes.list", map[string]any{"service": svc}).(ListOut).Volumes {
		for _, sp := range v.Spares {
			notes = append(notes, sp.SwitchNotes...)
		}
	}
	out, err := g.confirm("volumes.switch", in)
	if err != nil {
		t.Fatal(err)
	}
	if len(notes) == 0 || out.(SwitchOut).Note != strings.Join(notes, " ") || !strings.Contains(out.(SwitchOut).Note, "pg_hba.conf") {
		t.Fatalf("%q %q", notes, out.(SwitchOut).Note)
	}
	snap, err := deploy.ParseSnapshot(g.rows(`SELECT snapshot_json AS x FROM deploys ORDER BY id DESC LIMIT 1`))
	if err != nil {
		t.Fatal(err)
	}
	if sw := snap.Switch; sw == nil || sw.ToVersion != "18" || sw.FromVersion != "17" || snap.ImageRef != "postgres:18.7-alpine" || snap.Mounts[0].Target != "/var/lib/postgresql" {
		t.Fatalf("%+v %+v", snap, snap.Switch)
	}
	if got := g.rows(`SELECT engine_version AS x FROM spare_volumes`); got != "18" {
		t.Fatal(got)
	}
}

// A volume that may hold the only copy of early writes says so before it is deleted.
func TestAVolumeWithEarlyWritesSaysSo(t *testing.T) {
	g := newRig(t)
	marked := g.spare("ready", "upgrade", "0a1b2c3d")
	g.spare("ready", "restore", "1a1b2c3d")
	if _, err := g.d.DB.W.Exec(`UPDATE spare_volumes SET engine_version = '18' WHERE id = ?`, marked); err != nil {
		t.Fatal(err)
	}
	const want = "Version 18 may have run on this volume for a moment. What was written then is only here."
	out := g.must(admin(), "volumes.list", map[string]any{"service": svc}).(ListOut)
	got := map[int64]string{}
	for _, s := range out.Volumes[0].Spares {
		got[s.ID] = s.EarlyWrites
	}
	if len(got) != 2 || got[marked] != want {
		t.Fatal(got)
	}
	for id, w := range got {
		if id != marked && w != "" {
			t.Error(w)
		}
	}
	res, err := g.dryRun("volumes.remove_kept", map[string]any{"service": svc, "spare": marked})
	if err != nil || res.Plan == nil || !slices.Contains(res.Plan.Steps, want) || len(g.agent.removed) != 0 {
		t.Fatal(res.Plan, err)
	}
}

func (g *rig) dryRun(name string, in any) (actions.Result, error) {
	raw, _ := json.Marshal(in)
	return g.reg.Invoke(context.Background(), admin(), name, raw, actions.Options{Confirm: svc, DryRun: true})
}
