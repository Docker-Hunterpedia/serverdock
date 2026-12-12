package deploy

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/actions"
	"github.com/Docker-Hunterpedia/serverdock/internal/agentops"
	"github.com/Docker-Hunterpedia/serverdock/internal/domainstore"
	"github.com/Docker-Hunterpedia/serverdock/internal/jobs"
)

// ---- review fix 1: a config-error result never drops what the committed part lists ----

func TestUseAutomaticConfigErrorKeepsUpload(t *testing.T) {
	g := newDomRig(t)
	g.add("up.example.com", func(in *DomainAddIn) { in.Source = "upload" })
	if _, err := g.upload(g.user(true), "up.example.com", 90*24*time.Hour); err != nil {
		t.Fatal(err)
	}
	g.px.configErr = func(agentops.ApplyArgs) string { return "Caddy refused the configuration" }
	out := g.must(g.user(true), "domains.use_automatic", DomainRefIn{Name: "up.example.com"}).(DomainChangeOut)
	if out.Applied || !strings.Contains(out.Notice, "previous configuration kept") {
		t.Errorf("%+v", out)
	}
	if _, ok := g.certs.serving("up.example.com"); !ok {
		t.Fatal("the upload was dropped although the load failed and the committed config still lists it")
	}
	// Later changes with the same standing error still keep it; the first one that loads
	// (no error) drops it.
	g.add("other.example.com")
	if _, ok := g.certs.serving("up.example.com"); !ok {
		t.Error("a later apply with a config error dropped the upload")
	}
	g.px.configErr = nil
	g.add("third.example.com")
	if g.certs.has("up.example.com") {
		t.Error("the entry was not dropped once the committed part stopped listing it")
	}
}

func TestRemoveAndServiceDeleteWithConfigErrorKeepTheUpload(t *testing.T) {
	g := newDomRig(t)
	g.add("up.example.com", func(in *DomainAddIn) { in.Source = "upload" })
	g.add("up2.example.com", func(in *DomainAddIn) { in.Source = "upload" })
	for _, n := range []string{"up.example.com", "up2.example.com"} {
		if _, err := g.upload(g.user(true), n, 90*24*time.Hour); err != nil {
			t.Fatal(err)
		}
	}
	g.px.configErr = func(agentops.ApplyArgs) string { return "Caddy refused the configuration" }
	g.must(g.user(true), "domains.remove", DomainRefIn{Name: "up.example.com"})
	if _, ok := g.certs.serving("up.example.com"); !ok {
		t.Error("remove with a config-error result dropped the upload the committed part lists")
	}
	err := g.routes.DeleteRoutes(context.Background(), g.svc, func() error {
		_, e := g.st.W.Exec(`DELETE FROM services WHERE id = ?`, g.svc)
		return e
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := g.certs.serving("up2.example.com"); !ok {
		t.Error("a service delete with a config-error result dropped an upload")
	}
	g.px.configErr = nil
	if err := g.routes.Refresh(context.Background()); err != nil {
		t.Fatal(err)
	}
	if g.certs.has("up.example.com") || g.certs.has("up2.example.com") {
		t.Error("the entries stayed after a load that no longer lists them")
	}
}

// After a failed proxy_apply (not a config-error result) in domains.remove, the key is
// gone from the database and the proxy could not be told: the entry is dropped (fail closed).
func TestRemoveAfterAFailedApplyDropsTheEntry(t *testing.T) {
	g := newDomRig(t)
	g.add("up.example.com", func(in *DomainAddIn) { in.Source = "upload" })
	if _, err := g.upload(g.user(true), "up.example.com", 90*24*time.Hour); err != nil {
		t.Fatal(err)
	}
	g.px.failWith = errors.New("the proxy did not answer")
	out := g.must(g.user(true), "domains.remove", DomainRefIn{Name: "up.example.com"}).(DomainChangeOut)
	if out.Applied || !strings.HasPrefix(out.Notice, "Saved, but") {
		t.Errorf("%+v", out)
	}
	if g.certs.has("up.example.com") {
		t.Error("the retired key is still in the proxy")
	}
}

// ---- review fix 2: failed puts fail closed and are not forgotten ----

func TestReplacedUploadFailedPutDropsTheOldKey(t *testing.T) {
	g := newDomRig(t)
	g.add("up.example.com", func(in *DomainAddIn) { in.Source = "upload" })
	if _, err := g.upload(g.user(true), "up.example.com", 90*24*time.Hour); err != nil {
		t.Fatal(err)
	}
	old, _ := g.certs.serving("up.example.com")
	g.certs.failPut = true
	out, err := g.upload(g.user(true), "up.example.com", 90*24*time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	if out.Applied || !strings.Contains(out.Notice, "the next time it updates the proxy") || !strings.Contains(out.Notice, "526") {
		t.Errorf("the notice must say what really happens: %q", out.Notice)
	}
	if sha, ok := g.certs.serving("up.example.com"); ok {
		t.Errorf("the retired certificate %s (old %s) is still served after a failed replacement", sha, old)
	}
	if len(g.routes.DomainStatus().Attention) == 0 {
		t.Error("a failed put is not shown")
	}
	g.deploySwitch()
	if _, ok := g.certs.serving("up.example.com"); ok {
		t.Error("a later deploy brought the old key back")
	}
}

func TestFailedFirstPutIsRetriedAtTheNextChange(t *testing.T) {
	g := newDomRig(t)
	g.add("up.example.com", func(in *DomainAddIn) { in.Source = "upload" })
	g.certs.failPut = true
	if _, err := g.upload(g.user(true), "up.example.com", 90*24*time.Hour); err != nil {
		t.Fatal(err)
	}
	g.certs.failPut = false
	g.deploySwitch() // a deploy sends a table change: the reconcile after every send puts it
	g.add("other.example.com")
	if _, ok := g.certs.serving("up.example.com"); !ok {
		t.Fatalf("the upload is still not in the proxy after later changes; attention=%v", g.routes.DomainStatus().Attention)
	}
	if len(g.routes.DomainStatus().Attention) != 0 {
		t.Errorf("%v", g.routes.DomainStatus().Attention)
	}
}

// A listed entry whose SHA differs and whose re-put fails is dropped and shown; a
// stored upload the agent lacks is put again after each apply.
func TestReconcileDropsAFailedReplacementAndPutsWhatIsMissing(t *testing.T) {
	g := newDomRig(t)
	g.add("up.example.com", func(in *DomainAddIn) { in.Source = "upload" })
	if _, err := g.upload(g.user(true), "up.example.com", 90*24*time.Hour); err != nil {
		t.Fatal(err)
	}
	g.certs.mu.Lock()
	g.certs.m["up.example.com"] = fakeEntry{sha: "differs"}
	g.certs.mu.Unlock()
	g.certs.failPut = true
	g.add("a.example.com")
	if g.certs.has("up.example.com") {
		t.Error("a stale-SHA entry whose re-put failed is still served")
	}
	if len(g.routes.DomainStatus().Attention) == 0 {
		t.Error("not shown")
	}
	g.certs.failPut = false
	g.add("b.example.com") // DB minus list: put
	if _, ok := g.certs.serving("up.example.com"); !ok {
		t.Error("the missing upload was not put again after an apply")
	}
}

// putUpload reconciles with the full set of upload domains: another upload's stale entry
// is put again, not dropped.
func TestUploadDoesNotDropAnotherUploadsStaleEntry(t *testing.T) {
	g := newDomRig(t)
	g.add("b.example.com", func(in *DomainAddIn) { in.Source = "upload" })
	if _, err := g.upload(g.user(true), "b.example.com", 90*24*time.Hour); err != nil {
		t.Fatal(err)
	}
	e := g.certs.m["b.example.com"]
	e.stale = true
	g.certs.m["b.example.com"] = e
	g.add("a.example.com", func(in *DomainAddIn) { in.Source = "upload" })
	if _, err := g.upload(g.user(true), "a.example.com", 90*24*time.Hour); err != nil {
		t.Fatal(err)
	}
	if _, ok := g.certs.serving("b.example.com"); !ok {
		t.Error("an upload for b was dropped instead of being put again")
	}
}

// ---- review fix 3 and 4: the pause job ----

func TestPauseJobStatusErrorPausesNothingAndRequeues(t *testing.T) {
	g := newDomRig(t)
	g.add("a.example.com")
	g.setStatus("a.example.com", agentops.HostCertStatus{Present: true, Trusted: true})
	g.event("obtained", "a.example.com", -24*time.Hour, "", "")
	g.fail("a.example.com", 0)
	g.fail("a.example.com", time.Minute)
	g.routes.dom.cfg.Status = func(context.Context, []string) ([]agentops.HostCertStatus, error) {
		return nil, errors.New("hub session reconnecting")
	}
	mustExec(t, g.st, `DELETE FROM jobs`)
	n := len(g.px.calls())
	if _, err := g.sys("domains.pause_acme"); err != nil {
		t.Fatal(err)
	}
	if g.domain("a.example.com").AcmePaused {
		t.Error("a name with a trusted certificate was paused because cert_status failed")
	}
	if got := len(g.px.calls()) - n; got != 0 {
		t.Errorf("%d proxy_apply calls", got)
	}
	at, ok := g.queuedJob(jobs.KindDomainsPause)
	if !ok || at.Sub(g.clock()) < 4*time.Minute || at.Sub(g.clock()) > 6*time.Minute {
		t.Errorf("the job did not queue itself a few minutes later: %v %v", at, ok)
	}
}

// A pause is committed with its resume row (and an event with its pause row): a failing
// enqueue fails the whole transaction.
func TestPauseAndItsResumeRowAreOneTransaction(t *testing.T) {
	g := newDomRig(t)
	g.add("a.example.com")
	g.advance(2 * time.Hour)
	g.fail("a.example.com", -2*time.Minute)
	g.fail("a.example.com", -time.Minute)
	g.ds.EnqueueSystem = func(context.Context, *sql.Tx, string, time.Time) error { return errors.New("jobs table unavailable") }
	if _, err := g.sys("domains.pause_acme"); err == nil {
		t.Error("the pause job reported success although its resume row could not be written")
	}
	if g.domain("a.example.com").AcmePaused {
		t.Error("the name is paused in the database with no resume row coming")
	}
	// The event that asks for a pause is atomic with its pause row too.
	raw, _ := json.Marshal(CertEventIn{Kind: "failed", Identifier: "a.example.com", ProblemType: pConn, Detail: "x"})
	if _, err := g.inv.Invoke(context.Background(), "domains.record_cert_event", raw, actions.Options{}); err == nil {
		t.Error("the event was recorded although the pause job row could not be written")
	}
}

func TestPauseJobSendFailureLeavesAResume(t *testing.T) {
	g := newDomRig(t)
	g.add("a.example.com")
	g.advance(2 * time.Hour)
	g.fail("a.example.com", -2*time.Minute)
	g.fail("a.example.com", -time.Minute)
	g.px.failWith = errors.New("the proxy did not answer")
	if _, err := g.sys("domains.pause_acme"); err == nil {
		t.Error("a failed send is not an error")
	}
	if !g.domain("a.example.com").AcmePaused {
		t.Fatal("not paused")
	}
	if _, ok := g.queuedJob(jobs.KindDomainsResume); !ok {
		t.Error("the name is paused in the database and no resume job is queued")
	}
}

// ---- review fix 5 and 10: boot ----

func TestBootBudgetSkipsNameWithStaleObtainedAt(t *testing.T) {
	g := newDomRig(t)
	// A test to production switch forgets the staging certificate's cert_obtained_at.
	g.add("t.example.com", func(in *DomainAddIn) { in.Test = true })
	g.event("obtained", "t.example.com", 0, "", "")
	g.must(g.user(true), "domains.set_test_certs", DomainTestIn{Name: "t.example.com", On: false})
	if g.domain("t.example.com").CertObtainedAt != "" {
		t.Error("the test to production switch kept the old cert_obtained_at")
	}
	// A certificate obtained BEFORE the name's newest restart is not "present" at boot: the
	// name had to be issued again since. (a: one restart at add, a certificate, one more
	// restart, then boot is the third.)
	g.add("a.example.com")
	g.event("obtained", "a.example.com", time.Second, "", "")
	g.advance(time.Minute)
	if _, err := g.ds.RunBudget(context.Background(), []string{"a.example.com"}); err != nil {
		t.Fatal(err)
	}
	res, err := g.routes.BootBudget(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, n := range append(append([]string{}, res.Recorded...), res.Paused...) {
		found = found || n == "a.example.com"
	}
	if !found {
		t.Errorf("the name with a restart newer than its certificate was not budgeted at boot: %+v", res)
	}
	// And one whose certificate is newer than every restart is skipped.
	g.event("obtained", "t.example.com", time.Hour, "", "")
	res, _ = g.routes.BootBudget(context.Background())
	for _, n := range append(append([]string{}, res.Recorded...), res.Paused...) {
		if n == "t.example.com" {
			t.Errorf("a name with a certificate newer than its restarts was budgeted: %+v", res)
		}
	}
}

func TestBootBudgetFailureLeavesCertlessNamesOutOfTheBasePartInMemory(t *testing.T) {
	g := newDomRig(t)
	g.add("a.example.com")
	g.add("b.example.com")
	mustExec(t, g.st, `DROP TABLE acme_restart_log`) // the restarts cannot be recorded
	if _, err := g.routes.BootBudget(context.Background()); err == nil {
		t.Fatal("expected a budget failure")
	}
	part, _, err := g.routes.BootPart(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	for _, d := range part.Domains {
		if !d.Paused {
			t.Errorf("%s is loaded unbudgeted in the base part", d.Host)
		}
	}
	if g.domain("a.example.com").AcmePaused {
		t.Error("the failure wrote a pause to the database (it must be in memory only)")
	}
}

func TestBootLoadedAppliesTheBasePartOnlyOnceStartWorked(t *testing.T) {
	g := newDomRig(t)
	g.add("a.example.com")
	g.add("b.example.com")
	g.add("c.example.com") // a paused
	if _, err := g.routes.BootBudget(context.Background()); err != nil {
		t.Fatal(err)
	}
	if _, _, err := g.routes.BootPart(context.Background()); err != nil {
		t.Fatal(err)
	}
	g.routes.dom.mu.Lock()
	g.routes.dom.applied, g.routes.dom.appliedPaused = map[string]bool{}, map[string]bool{}
	g.routes.dom.mu.Unlock()
	if st := g.routes.DomainStatus(); len(st.Applied) != 0 {
		t.Errorf("BootPart applied the part before Start loaded it: %v", st.Applied)
	}
	g.routes.BootLoaded(nil, "")
	if st := g.routes.DomainStatus(); !st.Applied["a.example.com"] || !st.Paused["a.example.com"] {
		t.Errorf("%+v", st)
	}
	g.routes.BootLoaded(errors.New("x"), "Caddy refused the configuration")
	if st := g.routes.DomainStatus(); len(st.Applied) != 0 || st.BootError == "" {
		t.Errorf("a Start that fell back to the panel alone must clear the applied set: %+v", st)
	}
}

// ---- review fix 7: the unpause token is never in an audit row ----

func TestPausedJWTNeverReachesAnAuditRowOrTheRow(t *testing.T) {
	g := newDomRig(t)
	g.add("app.example.com")
	in := CertEventIn{Kind: "failed", Identifier: "app.example.com", ProblemType: pRate,
		Detail: "Your account is temporarily prevented from requesting certificates for app.example.com and possibly others. Please visit: https://portal.letsencrypt.org/sfe/v1/unpause?jwt=eyJhbGciOiJIUzI1NiJ9.e30.SECRETSIG"}
	raw, _ := json.Marshal(in)
	if _, err := g.inv.Invoke(context.Background(), "domains.record_cert_event", raw, actions.Options{}); err != nil {
		t.Fatal(err)
	}
	if d := g.domain("app.example.com"); strings.Contains(d.CertErrorDetail, "SECRETSIG") || !d.AcmeLEPaused {
		t.Errorf("%+v", d)
	}
	if n := g.rowsOf(`SELECT count(*) FROM audit_log WHERE args_json LIKE '%SECRETSIG%' OR COALESCE(error, '') LIKE '%SECRETSIG%'`); n != 0 {
		t.Errorf("the unpause JWT is in %d audit row(s)", n)
	}
	// The writer strips it before the input exists, too.
	var got string
	w := DomainEventWriter(func(_ context.Context, _ string, raw json.RawMessage) error { got = string(raw); return nil })
	_ = w(context.Background(), "failed", "app.example.com", false, time.Time{}, "", pRate, in.Detail)
	if strings.Contains(got, "SECRETSIG") || !strings.Contains(got, "jwt=...") {
		t.Errorf("the writer's input: %s", got)
	}
	// A long names list before the link still classifies (the detail is cut after).
	long := "Your account is temporarily prevented from requesting certificates for " + strings.Repeat("n.example.com, ", 60) + "and possibly others. Please visit: https://portal.letsencrypt.org/sfe/v1/unpause?jwt=abc"
	raw, _ = json.Marshal(CertEventIn{Kind: "failed", Identifier: "app.example.com", ProblemType: pRate, Detail: long})
	if _, err := g.inv.Invoke(context.Background(), "domains.record_cert_event", raw, actions.Options{}); err != nil {
		t.Fatal(err)
	}
	if d := g.domain("app.example.com"); d.CertErrorCode != "acme_identifier_paused" || len(d.CertErrorDetail) > 300 {
		t.Errorf("%q %d", d.CertErrorCode, len(d.CertErrorDetail))
	}
}

// ---- review fix 11: a standing config error has a real retry ----

func TestStandingConfigErrorHasARetry(t *testing.T) {
	g := newDomRig(t)
	g.add("a.example.com")
	g.px.configErr = func(agentops.ApplyArgs) string { return "Caddy refused the configuration" }
	g.add("b.example.com")
	if g.routes.DomainStatus().ConfigError == "" {
		t.Fatal("no standing error")
	}
	g.px.configErr = nil
	retry := false
	g.px.enterHook = func(a agentops.ApplyArgs) { retry = retry || a.RetryFailed }
	g.advance(2 * time.Minute)
	out := g.must(domAdmin, "domains.retry", DomainRefIn{Name: "a.example.com"}).(DomainChangeOut)
	if !retry {
		t.Error("the retry did not ask the agent to retry the failed part")
	}
	if !out.Applied || g.routes.DomainStatus().ConfigError != "" {
		t.Errorf("%+v", out)
	}
}

// ---- review fix 14, 15: the store refuses what the gate did not pass ----

// With stored certificates (plan 0027) a domain's removal and its switch to automatic never delete a key, so neither
// needs the gate; the certificate stays for other domains. (A leftover row of the old table, which does need the gate, is
// covered in domainstore's own tests.)
func TestRemovingOrDetachingADomainKeepsItsStoredCertificate(t *testing.T) {
	g := newDomRig(t)
	g.add("up.example.com", func(in *DomainAddIn) { in.Source = "upload" })
	if _, err := g.upload(g.user(true), "up.example.com", 90*24*time.Hour); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	err := g.ds.DB.WriteTx(ctx, func(tx *sql.Tx) error { return g.ds.SwitchToAutomaticTx(ctx, tx, "up.example.com", false) })
	if err != nil {
		t.Errorf("SwitchToAutomaticTx: %v", err)
	}
	if n := g.rowsOf(`SELECT COUNT(*) FROM certificates`); n != 1 {
		t.Errorf("the stored certificate is gone after the switch: %d", n)
	}
	err = g.ds.DB.WriteTx(ctx, func(tx *sql.Tx) error { return g.ds.RemoveTx(ctx, tx, "up.example.com", false) })
	if err != nil {
		t.Errorf("RemoveTx: %v", err)
	}
	if n := g.rowsOf(`SELECT COUNT(*) FROM certificates`); n != 1 {
		t.Errorf("the stored certificate is gone after the removal: %d", n)
	}
}

func TestRemoveAndMoveNeverTouchThePanelDomain(t *testing.T) {
	g := newDomRig(t)
	mustExec(t, g.st, `INSERT INTO domains(name, kind, created_at) VALUES ('panel.example.com', 'panel', 'x')`)
	ctx := context.Background()
	if err := g.ds.DB.WriteTx(ctx, func(tx *sql.Tx) error { return g.ds.RemoveTx(ctx, tx, "panel.example.com", true) }); !errors.Is(err, domainstore.ErrNotFound) {
		t.Errorf("RemoveTx on the panel domain: %v", err)
	}
	if err := g.ds.Remove(ctx, "panel.example.com"); !errors.Is(err, domainstore.ErrNotFound) {
		t.Errorf("Remove on the panel domain: %v", err)
	}
	if err := g.ds.DB.WriteTx(ctx, func(tx *sql.Tx) error { return g.ds.MoveTx(ctx, tx, "panel.example.com", g.svc) }); !errors.Is(err, domainstore.ErrNotFound) {
		t.Errorf("MoveTx on the panel domain: %v", err)
	}
	if n := g.rowsOf(`SELECT COUNT(*) FROM domains WHERE kind = 'panel'`); n != 1 {
		t.Error("the panel domain is gone")
	}
}

// ---- review fix 16 and 17: honest outputs and refusals ----

func TestRetryIsNotAppliedWhileTheRoutesAreNotReady(t *testing.T) {
	g := newDomRig(t)
	g.add("a.example.com")
	g.add("b.example.com")
	g.add("c.example.com") // a paused
	g.advance(domainstore.RestartWindow + time.Minute)
	g.routes.state = StateMap{} // the first container list has not finished
	n := len(g.px.calls())
	out := g.must(domAdmin, "domains.retry", DomainRefIn{Name: "a.example.com"}).(DomainChangeOut)
	if out.Applied || !strings.Contains(out.Notice, "Saved, but") {
		t.Errorf("%+v", out)
	}
	if len(g.px.calls()) != n {
		t.Error("a call was made with the gate closed")
	}
	// The pause job says no load was made.
	if res, err := g.sys("domains.pause_acme"); err != nil || res.(jobRunOut).Load {
		t.Errorf("%+v %v", res, err)
	}
}

func TestRetryResetsTheStreak(t *testing.T) {
	g := newDomRig(t)
	g.add("a.example.com")
	g.add("b.example.com")
	g.add("c.example.com")
	mustExec(t, g.st, `UPDATE domains SET acme_pause_streak = 3 WHERE name = 'a.example.com'`)
	g.advance(domainstore.RestartWindow + time.Minute)
	g.must(domAdmin, "domains.retry", DomainRefIn{Name: "a.example.com"})
	if g.domain("a.example.com").AcmePauseStreak != 0 {
		t.Error("an accepted Try again now did not reset the streak")
	}
}

func TestACMEReadErrorStopsTheSend(t *testing.T) {
	g := newDomRig(t)
	n := len(g.px.calls())
	g.routes.dom.cfg.ACME = func(context.Context) (agentops.ACMESpec, error) {
		return agentops.ACMESpec{}, errors.New("database is locked")
	}
	out := g.add("a.example.com")
	if out.Applied {
		t.Error("claimed applied")
	}
	if got := len(g.px.calls()) - n; got != 0 {
		t.Errorf("%d proxy_apply calls with the ACME settings unknown", got)
	}
}

func TestTestCertsOnRefusedWhileTrustIsUnknown(t *testing.T) {
	g := newDomRig(t)
	g.add("a.example.com")
	g.routes.dom.cfg.Status = func(context.Context, []string) ([]agentops.HostCertStatus, error) { return nil, errors.New("down") }
	_, err := g.invoke(domAdmin, "domains.set_test_certs", DomainTestIn{Name: "a.example.com", On: true})
	if !errors.Is(err, actions.ErrUnavailable) {
		t.Fatalf("%v", err)
	}
	if g.domain("a.example.com").TestCerts {
		t.Error("turned on")
	}
}
