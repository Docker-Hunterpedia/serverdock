package deploy

import (
	"context"
	"slices"
	"testing"
)

// The libraries of slow queries are those the live deploy was started with (plan 0064 A6):
// nothing else stores them, so every deploy made from the service's configuration takes them.
func TestTheLiveDeploySaysWhatTheNextOneLoads(t *testing.T) {
	c := newCfgRig(t)
	mustExec(t, c.st, `INSERT INTO databases(service_id, engine, db_name, db_user, created_at) VALUES (?, 'postgres', 'app', 'app', 'x')`, c.svc)
	c.addVolume("data", "/data", false)
	list := []string{"postgres", "-c", "shared_preload_libraries=a,pg_stat_statements", "-c", "pg_stat_statements.track_utility=off"}
	env := c.envVersion(1, envDocVar{Name: "POSTGRES_PASSWORD", Value: "fixture-only"})
	c.pointAt(env)
	without := snapWith(sv(env, 1))
	with := snapWith(func(s *Snapshot) {
		sv(env, 1)(s)
		s.Command = list
	})
	load := func() string {
		t.Helper()
		f, err := loadFrozen(context.Background(), c.st.R, c.svc)
		if err != nil {
			t.Fatal(err)
		}
		return f.preload
	}
	c.fixture(1, without, false)
	if got := load(); got != "" {
		t.Errorf("never deployed or moved away: %q", got)
	}
	c.fixture(2, with, true)
	if got := load(); got != "a,pg_stat_statements" {
		t.Fatalf("live: %q", got)
	}
	out := c.deployOut(c.invoke(adminTok, "services.rollback", m{"service": "p/web", "to": 1}))
	if s, _, _ := c.snapOf(c.deployID(out.Job)); !slices.Equal(s.Command, list) {
		t.Errorf("a rollback takes today's list: %q", s.Command)
	}
	// An upgrade, its undo and a restore start from this snapshot.
	f, err := loadFrozen(context.Background(), c.st.R, c.svc)
	if err != nil || len(f.mounts) != 1 {
		t.Fatal(f.mounts, err)
	}
	raw, _, err := SwitchSnapshot(context.Background(), c.st, c.box, c.svc, DataSwitch{Reason: SwitchRestore, Volume: f.mounts[0].Source, ToPart: "0a1b2c3d"})
	if err != nil {
		t.Fatal(err)
	}
	if s, err := ParseSnapshot(string(raw)); err != nil || !slices.Equal(s.Command, list) {
		t.Errorf("a data switch: %q %v", s.Command, err)
	}
	// The list alone is not a change that waits for a deploy.
	r, err := (&svcDeps{ServiceDeps: ServiceDeps{DB: c.st}}).loadID(context.Background(), c.svc)
	if err != nil || frozenOf(r, nil).preload != "a,pg_stat_statements" {
		t.Errorf("the service's row: %q %v", frozenOf(r, nil).preload, err)
	}
	mustExec(t, c.st, `UPDATE services SET active_deploy_id = NULL WHERE id = ?`, c.svc)
	if got := load(); got != "" {
		t.Errorf("no live deploy: %q", got)
	}
}
