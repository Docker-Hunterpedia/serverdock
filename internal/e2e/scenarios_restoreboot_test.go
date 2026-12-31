package e2e

import (
	"encoding/json"
	"strings"
	"testing"
	"time"
)

// Plan 0054 S2, with the real systemd: a prepared state is placed by the next start; one on
// which ServerDock does not start is undone by itself.
func TestE2ERestoreAtStart(t *testing.T) {
	h := newHost(t)
	h.fresh("0.2.0")

	// What a running server leaves behind, written by hand. make says what goes into
	// DATA/restore/new/serverdock.db.
	stage := func(kept, make string) {
		h.t.Helper()
		h.must(h.sudo("systemctl", "stop", "serverdock"), "stopping")
		journal := `{"format":1,"id":"e2e","kind":"restore","phase":"staged","source":"e2e","kept":"` + kept +
			`","old":["keys","pki","serverdock.db"],"new":["keys","pki","serverdock.db"],"started":"2026-01-01T00:00:00Z"}`
		h.must(h.sudo("-u", "serverdock", "sh", "-c", "set -e; cd /var/lib/serverdock; umask 077; mkdir -p restore/new; "+
			"cp -a keys restore/new/keys; cp -a pki restore/new/pki; "+make+"; printf %s "+shq(journal)+" > restore/journal.json"), "staging")
	}
	phase := func() (string, string) {
		var j struct{ Phase, Error string }
		if err := json.Unmarshal([]byte(h.readRoot("/var/lib/serverdock/restore/journal.json")), &j); err != nil {
			h.t.Fatal(err)
		}
		return j.Phase, j.Error
	}

	stage("pre-restore-20260101T000000.000Z", "cp serverdock.db restore/new/serverdock.db")
	h.must(h.sudo("systemctl", "start", "serverdock"), "starting on the prepared state")
	h.waitReady(3 * time.Minute)
	if p, why := phase(); p != "done" {
		h.t.Fatalf("after a good restore the journal says %s (%s)", p, why)
	}
	if !h.exists("/var/lib/serverdock/backups/pre-restore-20260101T000000.000Z/serverdock.db") {
		h.t.Error("the replaced database was not kept")
	}

	good := h.sha("/var/lib/serverdock/keys/master.key")
	stage("pre-restore-20260102T000000.000Z", "head -c 8192 /dev/zero | tr '\\000' x > restore/new/serverdock.db")
	// The first two starts fail; systemd starts again each time, and the third returns.
	_ = h.sudo("systemctl", "start", "serverdock")
	h.waitReady(3 * time.Minute)
	if p, why := phase(); p != "returned" || why == "" {
		h.t.Fatalf("after a bad restore the journal says %s (%q)", p, why)
	}
	if h.sha("/var/lib/serverdock/keys/master.key") != good {
		h.t.Error("the keys are not those from before")
	}
	if n := strings.TrimSpace(h.systemctlShow("NRestarts")["NRestarts"]); n == "0" || n == "" {
		h.t.Errorf("the service was not restarted by systemd: %q", n)
	}
	if st, _ := h.status(); !st.DB.AdminSetUp && !st.DB.SetupPending {
		h.t.Errorf("status after the return: %+v", st.DB)
	}
}
