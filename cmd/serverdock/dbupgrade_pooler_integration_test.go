//go:build integration

package main

import (
	"fmt"
	"os/exec"
	"strings"
	"testing"
	"time"
)

// pooledLogin signs in through the database's pooler, as an app of the project would.
func (d *upDB) pooledLogin() error {
	d.g.t.Helper()
	out, err := exec.Command("docker", "exec", "-e", "PGPASSWORD="+d.password(), "-e", "PGCONNECT_TIMEOUT=10", d.container(),
		"psql", "-XAtq", "-h", d.name+"-pool", "-U", "app", "-d", "app", "-c", "SELECT 1").CombinedOutput()
	if err != nil {
		return fmt.Errorf("%w: %s", err, strings.TrimSpace(string(out)))
	}
	return nil
}

// A new volume, and a volume whose password is set again, hold a new SCRAM secret. The pooler
// keeps the one it copied: apps on the pooled address are cut off until it is updated, and the
// person is told so before the upgrade, the way back and a switch.
func TestIntegrationUpgradePooler(t *testing.T) {
	g := newUpRig(t, 208)
	d := g.create("postgres", "pg")
	g.must("databases.pooler_set", "", map[string]any{"service": d.ref})
	g.settled()
	var deployed string
	g.scan(`SELECT d.status || ' ' || ifnull(d.reason, '') FROM deploys d JOIN services s ON s.id = d.service_id WHERE s.name = 'pg-pool' ORDER BY d.number DESC LIMIT 1`, &deployed)
	if !strings.HasPrefix(deployed, "succeeded") {
		t.Fatalf("the pooler's deploy: %s\n%s", deployed, g.proc.Logs())
	}
	through := func(when string) {
		t.Helper()
		var err error
		for deadline := time.Now().Add(time.Minute); ; time.Sleep(time.Second) {
			if err = d.pooledLogin(); err == nil {
				return
			}
			if time.Now().After(deadline) {
				t.Fatalf("through the pooler %s: %v\n%s\n%s", when, err, dockerIn(t, "", "ps", "-a", "--filter", "label=serverdock.instance="+g.instance, "--format", "{{.Names}} {{.Status}} {{.Networks}}"), d.g.proc.Logs())
			}
		}
	}
	cutOff := func(when string) {
		t.Helper()
		d.ready()
		err := d.pooledLogin()
		if err == nil || !strings.Contains(err.Error(), "authentication") && !strings.Contains(err.Error(), "SASL") {
			t.Fatalf("%s: signing in through the pooler: %v", when, err)
		}
		t.Logf("%s: %v", when, err)
		if st := g.must("databases.pooler_get", "", map[string]any{"service": d.ref}); st["password_state"] != "old" {
			t.Errorf("%s: password_state is %v", when, st["password_state"])
		}
	}
	update := func(when string) {
		t.Helper()
		g.must("databases.pooler_set", "", map[string]any{"service": d.ref})
		g.settled()
		through(when)
	}
	said := func(where string, lines any) {
		t.Helper()
		const want = "Apps that use the connection pooler (up/pg-pool) cannot reach the database afterwards until you choose Update pooler."
		for _, l := range strs(lines) {
			if l == want {
				return
			}
		}
		t.Errorf("%s does not say what happens to the pooler: %q", where, strs(lines))
	}
	spareNotes := func() []any {
		var out []any
		for _, v := range g.must("volumes.list", "", map[string]any{"service": d.ref})["volumes"].([]any) {
			spares, _ := v.(map[string]any)["spares"].([]any)
			for _, s := range spares {
				if n, ok := s.(map[string]any)["switch_notes"].([]any); ok {
					out = append(out, n...)
				}
			}
		}
		return out
	}

	through("before anything")
	said("upgrade_check.facts", d.check()["facts"])
	d.mustUpgrade("upgrade")
	cutOff("after the upgrade")
	said("databases.list undo_notes", d.listed()["undo_notes"])
	said("volumes.list switch_notes", spareNotes())
	update("after Update pooler on the new version")
	d.mustUpgrade("upgrade_undo")
	cutOff("after the way back")
	update("after Update pooler on the old version")
}
