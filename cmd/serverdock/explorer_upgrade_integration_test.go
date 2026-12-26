//go:build integration

package main

import (
	"strings"
	"testing"
	"time"
)

// Plan 0047 C, step 6: the data explorer's account through plan 0042's upgrade, undo, forward
// again and a switch to a restored volume, through the built binary with the real images of
// both versions. The account goes with every old volume that is started; a new volume never
// has it; turning the explorer on works on each.
//
// Needs Docker and SD_TEST_UPGRADES=1, as the upgrade tests do.
func TestIntegrationExplorerThroughUpgradeUndoAndVolumeSwitch(t *testing.T) {
	g := newUpRig(t, 209)
	for _, u := range upData {
		t.Run(u.engine, func(t *testing.T) {
			g.t, g.admin.t = t, t
			d := g.create(u.engine, "ex"+u.engine)
			d.run(u.seed)
			want := d.run(u.content)
			e := explored{d}

			e.enable()
			e.read()
			e.accounts(true)
			// The upgrade's check does not take the account for one of the person's.
			if check := d.check(); strings.Contains(strings.Join(append(strs(check["problems"]), strs(check["losses"])...), "\n"), "serverdock_reader") {
				t.Errorf("the check names the account: %v", check)
			}

			// Upgraded: a new volume, loaded from a dump, which carries no accounts.
			d.backUpAndTry()
			d.mustUpgrade("upgrade")
			u.checkVersion(t, d, u.to)
			e.accounts(false)
			if u.engine == "redis" {
				// Redis forgets the account at every restart, and the same one is set again.
				e.read()
			} else {
				e.state(true, true)
				e.enable()
				e.read()
			}
			e.accounts(true)

			// Undo: the old volume, which had the account of before.
			d.mustUpgrade("upgrade_undo")
			u.checkVersion(t, d, u.from)
			e.back()
			if got := d.run(u.content); got != want {
				t.Fatalf("after the undo the data differs")
			}

			// Forward again: the new volume, which got an account after the upgrade.
			d.mustUpgrade("upgrade_undo")
			u.checkVersion(t, d, u.to)
			e.back()

			// A copy of the volume, taken with the account in it, put in use again.
			var volume string
			g.scan(`SELECT name FROM service_volumes WHERE service_id = ? AND kind = 'volume'`, &volume, d.id)
			g.must("volumes.backup", "", map[string]any{"service": d.ref, "volume": volume, "mode": "stop"})
			g.settled()
			var backup int64
			g.scan(`SELECT id FROM volume_backups WHERE service_id = ? AND state = 'verified' ORDER BY id DESC LIMIT 1`, &backup, d.id)
			g.must("volumes.restore", d.ref, map[string]any{"service": d.ref, "backup": backup})
			g.settled()
			var spare int64
			g.scan(`SELECT id FROM spare_volumes WHERE service_id = ? AND state = 'ready'`, &spare, d.id)
			before := d.volume()
			g.must("volumes.switch", d.ref, map[string]any{"service": d.ref, "volume": volume, "to": spare})
			g.settled()
			if st := d.lastDeploy(); !strings.HasPrefix(st, "succeeded") || d.volume() == before {
				t.Fatalf("the switch: %s", st)
			}
			e.back()

			g.must("explorer.disable", "", map[string]any{"service": d.ref})
			e.accounts(false)
			e.state(false, false)
		})
	}
}

// explored is a database as the explorer's page asks about it.
type explored struct{ *upDB }

func (e explored) enable() {
	e.g.t.Helper()
	e.g.must("explorer.enable", "", map[string]any{"service": e.ref})
}

func (e explored) state(enabled, missing bool) {
	e.g.t.Helper()
	out := e.g.must("explorer.tables", "", map[string]any{"service": e.ref})
	if got, gone := out["enabled"] == true, out["account_missing"] == true; got != enabled || gone != missing || out["old_account_kept"] == true {
		e.g.t.Fatalf("%s: enabled %v, missing %v, kept %v; want %v, %v", e.ref, got, gone, out["old_account_kept"], enabled, missing)
	}
}

// read reads rows of the first table, or the keys, and fails unless the database gave them.
func (e explored) read() {
	e.g.t.Helper()
	if e.engine == "redis" {
		out := e.g.must("explorer.keys", "", map[string]any{"service": e.ref})
		if keys, _ := out["keys"].([]any); out["account_missing"] == true || len(keys) == 0 {
			e.g.t.Fatalf("%s: keys: missing %v, %d keys", e.ref, out["account_missing"], len(keys))
		}
		return
	}
	e.state(true, false)
	tables, _ := e.g.must("explorer.tables", "", map[string]any{"service": e.ref})["tables"].([]any)
	for _, x := range tables {
		m, _ := x.(map[string]any)
		if m["openable"] != true || m["kind"] != "table" {
			continue
		}
		out := e.g.must("explorer.rows", "", map[string]any{"service": e.ref, "schema": m["schema"], "table": m["name"]})
		if rows, _ := out["rows"].([]any); out["account_missing"] != true && len(rows) > 0 {
			return
		}
	}
	e.g.t.Fatalf("%s: no table with rows could be read of %d", e.ref, len(tables))
}

// accounts checks what the running database itself has.
func (e explored) accounts(there bool) {
	e.g.t.Helper()
	got := e.run(map[string]string{
		"postgres": `SELECT count(*) FROM pg_roles WHERE rolname = 'serverdock_reader'`,
		"mysql":    `SELECT COUNT(*) FROM mysql.user WHERE user = 'serverdock_reader'`,
		"redis":    `ACL LIST`,
	}[e.engine])
	has := strings.TrimSpace(got) == "1"
	if e.engine == "redis" {
		has = strings.Contains(got, "serverdock_reader")
	}
	if has != there {
		e.g.t.Fatalf("%s: the account is there: %v, want %v (%s)", e.ref, has, there, time.Now().Format(time.TimeOnly))
	}
}

// back checks an old volume that was started: the helper took the account and the record, and
// the explorer can be turned on again. Redis takes no helper: its account is not stored, and
// the record stays.
func (e explored) back() {
	e.g.t.Helper()
	e.accounts(false)
	if e.engine == "redis" {
		e.read()
	} else {
		// The record stays, so the page says that the account is missing.
		e.state(true, true)
		e.enable()
		e.read()
	}
	e.accounts(true)
}
