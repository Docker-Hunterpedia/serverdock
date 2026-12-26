package alerts

import (
	"strings"
	"testing"
)

func TestAnAlertIsDecidedFromEveryContainer(t *testing.T) {
	e, f, _, st := rig(t)
	seedService(t, st)
	open := func() (keys []string) {
		rows, err := st.R.Query(`SELECT key FROM alerts WHERE resolved_at IS NULL ORDER BY key`)
		if err != nil {
			t.Fatal(err)
		}
		defer rows.Close()
		for rows.Next() {
			var k string
			if err := rows.Scan(&k); err != nil {
				t.Fatal(err)
			}
			keys = append(keys, k)
		}
		return keys
	}
	tell := func(state string, l Live) {
		e.ContainerChanged(1, 1, state, l)
		e.Wait()
	}
	tell("exited", Live{Wanted: 3, Down: []string{"web.2"}, MainRunning: 1})
	if f.count() != 1 || f.sent[0].Title != "1 of 3 containers of shop/api stopped" || !strings.Contains(f.sent[0].Text, "web.2 is not running") {
		t.Fatalf("%+v", f.sent)
	}
	// A worker that runs says nothing about web.2.
	tell("running", Live{Wanted: 3, Down: []string{"web.2"}, MainRunning: 1})
	if got := open(); len(got) != 1 {
		t.Fatal("cleared while one is down:", got)
	}
	// The whole app stopping is told at once, not held back as a repeat of the first.
	tell("exited", Live{Wanted: 3, Down: []string{"web.1", "web.2"}})
	if f.count() != 2 || f.sent[1].Title != "Service stopped: shop/api" {
		t.Fatalf("%+v", f.sent)
	}
	tell("running", Live{Wanted: 3, MainRunning: 2})
	if got := open(); len(got) != 0 {
		t.Fatal("not cleared with all running:", got)
	}
}

func TestMemoryIsComparedWithTheSumOfTheLimits(t *testing.T) {
	e, f, _, st := rig(t)
	seedService(t, st)
	exec(t, st, `UPDATE services SET memory_mb = 100 WHERE id = 1`)
	exec(t, st, `INSERT INTO deploys(id, service_id, number, kind, snapshot_json, status, actor_kind, actor_id, created_at) VALUES (2, 1, 2, 'deploy', '{"replicas":3,"memory_mb":100}', 'succeeded', 'user', '1', 'x')`)
	exec(t, st, `UPDATE services SET active_deploy_id = 2 WHERE id = 1`)
	e.Rollup([]Usage{{Service: 1, Mem: 200 << 20}})
	e.Wait()
	if f.count() != 0 {
		t.Fatalf("200 of 300 MB alerted: %+v", f.sent)
	}
	e.Rollup([]Usage{{Service: 1, Mem: 295 << 20}})
	e.Wait()
	if f.count() != 1 || !strings.Contains(f.sent[0].Text, "its containers together") {
		t.Fatalf("%+v", f.sent)
	}
}

func TestVersionLimits(t *testing.T) {
	for snap, want := range map[string][3]int64{
		`{}`: {0, 0, 1},
		`{"memory_mb":64,"cpus_milli":100,"replicas":2}`:                            {128, 200, 2},
		`{"memory_mb":64,"replicas":2,"processes":[{"replicas":1,"memory_mb":32}]}`: {160, 0, 3},
		`{"memory_mb":64,"replicas":2,"processes":[{"replicas":1}]}`:                {0, 0, 3},
	} {
		m, c, n := VersionLimits(snap)
		if got := [3]int64{m, c, int64(n)}; got != want {
			t.Errorf("%s: %v, want %v", snap, got, want)
		}
	}
}
