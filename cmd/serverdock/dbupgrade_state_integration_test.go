//go:build integration

package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/auth"
	"github.com/Docker-Hunterpedia/serverdock/internal/statebackup"
)

// signIn is a second sign-in of the administrator: a state restore ends every session.
func (a *adminSession) signIn() {
	a.t.Helper()
	a.cookies, a.csrf = map[string]string{}, ""
	code, out := a.post("/api/v1/auth/login", map[string]string{"username": "admin", "password": a.pass})
	a.mustOK("auth/login", code, out)
	next := max(a.lastCtr+1, auth.TOTPCounter(time.Now()))
	for auth.TOTPCounter(time.Now()) < next-1 {
		time.Sleep(250 * time.Millisecond)
	}
	code, out = a.post("/api/v1/auth/2fa", map[string]string{"code": auth.TOTPCode(a.seed, next)})
	a.lastCtr = next
	a.mustOK("auth/2fa", code, out)
	time.Sleep(1100 * time.Millisecond) // a job queued in the second of a sign-in change is refused
}

// The state archive of before an upgrade is put back over an upgraded database: the records
// know only the old version, the server holds the new volume. It is found with its version,
// the old version never starts on it, the switch brings back what was written, and the way
// back reaches the old version.
func TestIntegrationUpgradeThenStateRestore(t *testing.T) {
	g := newUpRig(t, 207)
	d := g.create("mysql", "mysql")
	d.run("CREATE TABLE k (v int); INSERT INTO k VALUES (1);")
	oldVolume := d.volume()

	const pass = "a passphrase for the state archive of this test 0042"
	g.must("state.set_passphrase", "", map[string]any{"passphrase": pass})
	g.must("housekeeping.run_now", "", map[string]any{})
	var archive string
	g.wait("the state archive", 2*time.Minute, func() bool {
		found, _ := filepath.Glob(filepath.Join(g.data, statebackup.StateDir, "*"+statebackup.Ext))
		var running int
		g.scan(`SELECT COUNT(*) FROM jobs WHERE state = 'running' AND kind = 'housekeeping'`, &running)
		if len(found) > 0 && running == 0 {
			archive = found[0]
		}
		return archive != ""
	})

	d.mustUpgrade("upgrade")
	newVolume := d.volume()
	d.run("INSERT INTO k VALUES (2);")

	g.proc.Stop()
	var out, errOut bytes.Buffer
	if code := stateRestore([]string{"restore", "--data", g.data, "--yes", archive}, strings.NewReader(pass+"\n"), false, os.Geteuid(), &out, &errOut); code != 0 {
		t.Fatalf("state restore: %d %s", code, errOut.String())
	}
	since := strconv.FormatInt(time.Now().Unix(), 10)
	g.boot()
	g.admin.signIn()
	g.authed = time.Now()

	var version string
	g.wait("the new volume to be found", 3*time.Minute, func() bool {
		g.scan(`SELECT ifnull(max(engine_version), '') FROM spare_volumes WHERE service_id = ? AND state = 'found'`, &version, d.id)
		return version != ""
	})
	if version != "9.7" {
		t.Errorf("the found volume is of %q, not 9.7", version)
	}
	var spare int64
	g.scan(`SELECT id FROM spare_volumes WHERE service_id = ? AND state = 'found'`, &spare, d.id)
	g.settled()
	g.must("volumes.switch", d.ref, map[string]any{"service": d.ref, "volume": "data", "to": spare})
	g.settled()
	if st := d.lastDeploy(); !strings.HasPrefix(st, "succeeded") {
		t.Fatalf("the switch to the found volume: %s\n%s", st, g.proc.Logs())
	}
	if d.volume() != newVolume {
		t.Fatalf("the switch runs on %s, not %s", d.volume(), newVolume)
	}
	if got := d.run("SELECT @@version; SELECT group_concat(v ORDER BY v) FROM k;"); !strings.Contains(got, "9.7") || !strings.Contains(got, "1,2") {
		t.Fatalf("after the switch: %q", got)
	}
	// No container of the old version ever had the new volume.
	events := dockerIn(t, "", "events", "--since", since, "--until", strconv.FormatInt(time.Now().Unix()+1, 10),
		"--filter", "type=container", "--filter", "type=volume", "--filter", "event=create", "--filter", "event=mount", "--format", "{{.Type}} {{.Action}} {{.Actor.ID}} {{index .Actor.Attributes \"image\"}}{{index .Actor.Attributes \"container\"}}")
	image := map[string]string{}
	var mounted []string
	for _, line := range strings.Split(events, "\n") {
		switch f := strings.Fields(line); {
		case len(f) == 4 && f[0] == "container":
			image[f[2]] = f[3]
		case len(f) == 4 && f[0] == "volume" && f[2] == newVolume:
			mounted = append(mounted, f[3])
		}
	}
	for _, c := range mounted {
		if img := image[c]; strings.Contains(img, "8.4") {
			t.Errorf("a container of %s had the new volume", img)
		}
	}
	if len(mounted) == 0 {
		t.Error("the events show no mount of the new volume: the check above proves nothing")
	}

	d.mustUpgrade("upgrade_undo")
	if d.volume() != oldVolume {
		t.Errorf("the undo runs on %s, not on the old volume %s", d.volume(), oldVolume)
	}
	if got := d.run("SELECT @@version; SELECT group_concat(v ORDER BY v) FROM k;"); !strings.Contains(got, "8.4") || strings.Contains(got, "1,2") {
		t.Fatalf("after the undo: %q", got)
	}
}
