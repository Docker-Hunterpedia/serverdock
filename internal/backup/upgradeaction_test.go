package backup

import (
	"context"
	"database/sql"
	"errors"
	"strings"
	"testing"

	"github.com/Docker-Hunterpedia/serverdock/internal/actions"
	"github.com/Docker-Hunterpedia/serverdock/internal/deploy"
)

// queued is the snapshot of the data deploy that was queued last.
func (g *rig) queued() deploy.Snapshot {
	g.t.Helper()
	snap, err := deploy.ParseSnapshot(g.column(`SELECT d.snapshot_json FROM deploys d JOIN jobs j ON j.id = d.job_id WHERE j.kind = 'data_deploy' ORDER BY d.id DESC LIMIT 1`))
	if err != nil {
		g.t.Fatal(err)
	}
	return snap
}

func TestUpgradeAction(t *testing.T) {
	g, ops, _ := convertRig(t)
	g.exec(`UPDATE jobs SET state = 'succeeded' WHERE id = 90`)
	ops.diskFree = 100 << 30
	upgrade := func(in map[string]any) error {
		in["service"] = "shop/db"
		_, err := g.call(admin(), "databases.upgrade", in, "shop/db")
		return err
	}
	refused := func(want string, in map[string]any) {
		t.Helper()
		if err := upgrade(in); err == nil || !strings.Contains(err.Error(), want) {
			t.Error(want, err)
		}
		if n := g.column(`SELECT count(*) FROM jobs WHERE kind = 'data_deploy' AND state = 'queued'`); n != "0" {
			t.Fatal("something was queued")
		}
	}
	ops.check.Roles = []string{"boss"}
	refused("not in accept", map[string]any{})
	accept := []string{"user or role: boss"}
	refused("skip_try", map[string]any{"accept": accept})
	ops.check.OK = false
	refused("password does not work", map[string]any{"accept": accept, "skip_try": true})
	ops.check.OK = true
	g.exec(`INSERT INTO spare_volumes(service_id, volume, part, state, reason, target, created_at, since) VALUES (1, 'data', 'ffffffff', 'found', 'found', '/x', 'x', 'x')`)
	refused("found", map[string]any{"accept": accept, "skip_try": true})
	g.exec(`DELETE FROM spare_volumes`)

	if err := upgrade(map[string]any{"accept": accept, "skip_try": true}); err != nil {
		t.Fatal(err)
	}
	snap := g.queued()
	sw := snap.Switch
	if sw == nil || sw.Reason != deploy.SwitchUpgrade || sw.FromVersion != "17" || sw.ToVersion != "18" || sw.ToPart == "" || snap.ImageRef != "postgres:18.7-alpine" ||
		snap.ImageID != "" || len(snap.Mounts) != 1 || snap.Mounts[0].Part != sw.ToPart || snap.Mounts[0].Target != "/var/lib/postgresql" {
		t.Fatalf("%+v %+v", snap, sw)
	}
	if err := upgrade(map[string]any{"accept": accept, "skip_try": true}); err == nil {
		t.Fatal("a second upgrade was queued")
	}
}

// The commit of an upgrade, its undo and the way forward again, as the deploy side calls the
// hooks.
func TestUpgradeCommitAndUndo(t *testing.T) {
	g, ops, dd := convertRig(t)
	g.exec(`UPDATE jobs SET state = 'succeeded' WHERE id = 90`)
	old := g.column(`SELECT image_ref FROM services WHERE id = 1`)
	undo := func() (UpgradeOut, error) {
		out, err := g.call(admin(), "databases.upgrade_undo", map[string]any{"service": "shop/db"}, "shop/db")
		o, _ := out.(UpgradeOut)
		return o, err
	}
	if _, err := undo(); err == nil || !strings.Contains(err.Error(), "no upgrade") {
		t.Fatal(err)
	}
	// What volumes.CommitSwitch leaves behind.
	g.exec(`UPDATE service_volumes SET part = '0123abcd' WHERE service_id = 1`)
	g.exec(`INSERT INTO spare_volumes(service_id, volume, part, state, reason, target, created_at, since) VALUES (1, 'data', '', 'kept', 'upgrade', '/var/lib/postgresql/data', 'x', 'x')`)
	g.exec(`INSERT INTO deploys(id, service_id, number, kind, snapshot_json, status, actor_kind, actor_id, created_at, committed_at, image_id)
		SELECT 9, 1, 2, kind, json_set(snapshot_json, '$.image_ref', 'postgres:18.7-alpine'),
		status, actor_kind, actor_id, created_at, committed_at, 'sha256:' || substr(image_id, 8) FROM deploys WHERE id = 7`)
	g.exec(`INSERT INTO volume_switches(service_id, volume, reason, from_part, to_part, from_target, to_target, from_image, to_image, deploy_id, created_at)
		VALUES (1, 'data', 'upgrade', '', '0123abcd', '/var/lib/postgresql/data', '/var/lib/postgresql/data', 'x', 'x', 9, '2026-01-03T10:00:00.000Z')`)
	commit := func(dd deploy.DataDeploy) {
		t.Helper()
		if err := g.st.WriteTx(context.Background(), func(tx *sql.Tx) error { return g.deps.CommitUpgrade(context.Background(), tx, dd) }); err != nil {
			t.Fatal(err)
		}
	}
	dd.Snapshot.Mounts = []deploy.SnapMount{{Kind: "volume", Source: "data", Target: "/var/lib/postgresql", Part: "0123abcd"}}
	// An image that was saved and never deployed is not the one that ran.
	g.exec(`UPDATE services SET image_ref = 'postgres:17.99-saved-only' WHERE id = 1`)
	// The explorer's old account was in the volume of before, not in the new one.
	g.exec(`UPDATE databases SET reader_kept = 1`)
	commit(dd)
	if got := g.column(`SELECT reader_kept FROM databases`); got != "0" {
		t.Error("the upgrade left reader_kept:", got)
	}
	g.exec(`UPDATE services SET active_deploy_id = 9`)
	state := func() string {
		return g.column(`SELECT x.engine_version || ' ' || s.image_ref || ' ' || v.target FROM databases x JOIN services s ON s.id = x.service_id JOIN service_volumes v ON v.service_id = s.id`)
	}
	if got := state(); got != "18 postgres:18.7-alpine /var/lib/postgresql" {
		t.Fatal(got)
	}
	if got := g.column(`SELECT from_image || ' ' || to_target || ' ' || from_version || ' ' || to_version FROM volume_switches`); got != old+" /var/lib/postgresql 17 18" {
		t.Fatal(got)
	}

	// The dialog named another version than the one the way back leads to now.
	_, stale := g.call(admin(), "databases.upgrade_undo", map[string]any{"service": "shop/db", "to": "16"}, "shop/db")
	var ue *actions.UserError
	if !errors.As(stale, &ue) || ue.Code != "version_changed" || !errors.Is(stale, actions.ErrConflict) {
		t.Fatal(stale)
	}
	out, err := undo()
	if err != nil {
		t.Fatal(err)
	}
	snap := g.queued()
	if snap.Switch.Reason != deploy.SwitchUndo || snap.Switch.ToVersion != "17" || snap.Switch.ToPart != "" || snap.ImageRef != old || snap.ImageID == "" ||
		snap.Mounts[0].Target != "/var/lib/postgresql/data" || !strings.Contains(out.Note, "since 2026-01-03") ||
		out.Note != strings.Join(deploy.SwitchNotes("postgres", "2026-01-03", "18", "17"), " ") {
		t.Fatalf("%+v %+v %q", snap, snap.Switch, out.Note)
	}
	// The hook before the start sets the password in the old volume, with its version.
	dd.Snapshot, dd.ImageID = snap, snap.ImageID
	if err := g.deps.BeforeStart(context.Background(), dd); err != nil {
		t.Fatal(err)
	}
	// An undo keeps what was found in the volume it goes back to.
	g.exec(`UPDATE databases SET reader_kept = 1`)
	if err := g.st.WriteTx(context.Background(), func(tx *sql.Tx) error {
		if err := g.deps.CommitUpgrade(context.Background(), tx, dd); err != nil {
			return err
		}
		var kept string
		if err := tx.QueryRow(`SELECT reader_kept FROM databases`).Scan(&kept); err != nil || kept != "1" {
			t.Error("after the undo's commit:", kept, err)
		}
		return errors.New("only looked")
	}); err == nil {
		t.Fatal("committed")
	}
	if len(ops.passwords) != 1 || ops.passwords[0].Version != "17" || !strings.HasSuffix(ops.passwords[0].Volume, "-s1-data") || ops.passwords[0].Image != snap.ImageID {
		t.Fatalf("%+v", ops.passwords)
	}
	ops.fail = "password"
	if err := g.deps.BeforeStart(context.Background(), dd); err == nil || ops.calls[len(ops.calls)-1] != "gone" {
		t.Fatal(err, ops.calls)
	}
	reset := func() {
		g.exec(`UPDATE jobs SET state = 'failed' WHERE kind = 'data_deploy'`)
		g.exec(`UPDATE deploys SET status = 'failed' WHERE status = 'queued'`)
	}
	reset()
	// Old deploys are pruned: the exact tag is pulled then, as an upgrade does.
	g.exec(`DELETE FROM deploys WHERE id = 7`)
	if _, err := undo(); err != nil {
		t.Fatal(err)
	}
	if snap := g.queued(); snap.ImageRef != old || snap.ImageID != "" {
		t.Fatalf("%+v", snap)
	}
	reset()
	// A volume that is being removed is no way back.
	g.exec(`UPDATE spare_volumes SET error = 'being removed'`)
	if _, err := undo(); err == nil || !strings.Contains(err.Error(), "no way back") {
		t.Fatal(err)
	}
	g.exec(`DELETE FROM spare_volumes`)
	if _, err := undo(); err == nil || !strings.Contains(err.Error(), "no way back") {
		t.Fatal(err)
	}
}
