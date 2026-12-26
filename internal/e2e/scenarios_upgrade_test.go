package e2e

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/e2e/relset"
)

// `serverdock upgrade` on an install with an administrator (TOTP), an image app with a domain on the internal issuer and
// a server.env the operator changed: everything the operator has is still there afterwards, and the numbers of the
// outage are reported. The app's container is not touched: it keeps its id and its start time and answers every request
// made straight to its address, while the public port and the domain (both served by the proxy inside the
// ServerDock process) are down for the seconds the service is stopped.
func TestE2EUpgradeKeepsEverything(t *testing.T) {
	h := newHost(t)
	h.prepareApp()
	h.fresh(relset.Old) // schema base; New adds one migration, so the upgrade backs the database up first
	h.setServerEnv(appFlags)
	h.restartAndWait()
	p, acc := h.firstAdmin()
	const domain = "app.example.com"
	h.appWithDomain(p, "web", portOld, domain)
	h.waitServing("the app on its public port (served by ServerDock)", time.Minute, publicPortGet(portOld))
	viaDomain := h.domainGet(domain)
	h.waitServing("the app through the proxy on :443 (Host: "+domain+", the certificate verified)", time.Minute, viaDomain)
	// Docker publishes no port for the app: its container answers on its own address on the app network.
	app := h.onlyManagedContainer()
	appIP := h.containerIP(app.ID)
	startedBefore := h.inspect(app.ID, "{{.State.StartedAt}}")
	h.waitServing("the container itself ("+appIP+":8080)", time.Minute, containerGet(appIP))
	if h.exists(dataDir + "/setup-token") {
		t.Fatal("the setup token file is still there after the first sign-up")
	}

	// What must come through unchanged.
	keysBefore := h.treeHash("keys", "pki")
	if strings.TrimSpace(keysBefore) == "" {
		t.Fatal("nothing under keys/ and pki/ to compare")
	}
	envBefore := h.sha(serverEnv)
	envText := h.readRoot(serverEnv)
	schemaBefore := h.schemaNumber()
	if schemaBefore != h.set.Base {
		t.Fatalf("schema %d before the upgrade, want %d", schemaBefore, h.set.Base)
	}

	// Requests are counted from before the upgrade until after it.
	direct := startWatcher("the container's own address", containerGet(appIP))
	viaProxy := startWatcher("proxy on :443", viaDomain)
	time.Sleep(2 * time.Second)

	h.srv.SetLatest(relset.New)
	start := time.Now()
	r := h.upgrade("--yes")
	took := time.Since(start)
	h.must(r, "serverdock upgrade --yes")
	h.expectText(r, "the upgrade", "is upgraded from "+relset.Old+" to "+relset.New+" and running")
	h.waitReady(3 * time.Minute)
	h.waitServing("the app through the proxy again", 2*time.Minute, viaDomain)
	time.Sleep(3 * time.Second)
	dOK, dBad, dWorst := direct.finish()
	pOK, pBad, pWorst := viaProxy.finish()

	// The app kept running: its container is the same one, started at the same time, and it answered every request made
	// to it directly. One request that timed out (a 2 s limit on a shared runner) is tolerated and reported.
	if again := h.onlyManagedContainer(); again.ID != app.ID {
		t.Errorf("the app's container changed from %s to %s", app.ID, again.ID)
	}
	if got := h.inspect(app.ID, "{{.State.StartedAt}}"); got != startedBefore {
		t.Errorf("the app's container was restarted: started %s, now %s", startedBefore, got)
	}
	if dBad > 1 || dOK == 0 {
		t.Errorf("the app at its own address: %d answered, %d failed (longest outage %s); it must not notice the upgrade", dOK, dBad, dWorst.Round(time.Millisecond))
	}
	// Through ServerDock's own proxy the service is down while it stops and migrates: seconds, not minutes.
	if pOK == 0 || pWorst > 90*time.Second {
		t.Errorf("the app through the proxy: %d answered, %d failed, longest outage %s", pOK, pBad, pWorst.Round(time.Millisecond))
	}
	h.summary("upgrade %s to %s took %s; the container's own address: %d ok, %d failed; through the proxy: %d ok, %d failed, longest outage %s",
		relset.Old, relset.New, took.Round(time.Second), dOK, dBad, pOK, pBad, pWorst.Round(10*time.Millisecond))

	// The same TOTP seed signs in; the sessions of before may be gone, a new sign-in works.
	if err := newPanel(acc).login(); err != nil {
		t.Errorf("the same password and TOTP seed no longer sign in: %v", err)
	}
	if got := h.treeHash("keys", "pki"); got != keysBefore {
		t.Errorf("keys/ or pki/ changed:\nbefore:\n%s\nafter:\n%s", keysBefore, got)
	}
	if got := h.sha(serverEnv); got != envBefore || h.readRoot(serverEnv) != envText {
		t.Error("/etc/serverdock/server.env changed")
	}
	// The running server was started with the changed flags (they are on its command line).
	if cl := h.readRoot("/proc/" + h.systemctlShow("MainPID")["MainPID"] + "/cmdline"); !strings.Contains(cl, "--tls-issuer") {
		t.Error("the running server does not use the flags of the changed server.env")
	}
	// The schema moved, so a backup of the old database exists.
	if got := h.schemaNumber(); got != h.set.Base+1 {
		t.Errorf("schema %d after the upgrade, want %d", got, h.set.Base+1)
	}
	pattern := fmt.Sprintf("pre-migrate-*-v%04d-v%04d.db", h.set.Base, h.set.Base+1)
	if r := h.rootSh("ls " + dataDir + "/backups/" + pattern); r.Code != 0 {
		t.Errorf("no pre-migrate backup %s in DATA/backups: %s", pattern, r.All())
	}
	// No setup token is written for an upgrade (an administrator exists).
	if h.exists(dataDir + "/setup-token") {
		t.Error("an upgrade wrote a setup token")
	}
	// Exactly one row for the upgrade in the audit log.
	if n := h.lifecycleRows(relset.New, relset.Old); n != 1 {
		t.Errorf("%d system.lifecycle_recorded rows for %s to %s, want 1", n, relset.Old, relset.New)
	}
	// The app and its domain are still configured.
	var l struct {
		Domains []struct{ Name, Issuer string } `json:"domains"`
	}
	p2 := newPanel(acc)
	if err := p2.login(); err != nil {
		t.Fatal(err)
	}
	if err := p2.action("domains.list", nil, &l); err != nil {
		t.Fatal(err)
	}
	found := false
	for _, d := range l.Domains {
		if d.Name == domain && d.Issuer != "" {
			found = true
		}
	}
	if !found {
		t.Errorf("the domain %s is not in domains.list after the upgrade: %+v", domain, l.Domains)
	}
	h.expectCode(h.sd("doctor"), 0, "doctor after the upgrade")
}
