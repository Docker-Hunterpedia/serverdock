package servers

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/actions"
	"github.com/Docker-Hunterpedia/serverdock/internal/audit"
	"github.com/Docker-Hunterpedia/serverdock/internal/pki"
)

func enrolledFixture(t *testing.T) (*fixture, Enrolled) {
	t.Helper()
	f := newFixture(t)
	a, err := f.reg.Add(ctx, "web-1", 0, false)
	if err != nil {
		t.Fatal(err)
	}
	e, err := f.reg.Enroll(ctx, a.Token, csr(t), "203.0.113.5")
	if err != nil {
		t.Fatal(err)
	}
	return f, e
}

func TestMigration0020(t *testing.T) {
	f, _ := enrolledFixture(t)
	// All next_* NULL or all set: a partial row is refused by the table's own check.
	if _, err := f.st.W.Exec(`UPDATE servers SET next_serial = 'ab' WHERE name = 'web-1'`); err == nil {
		t.Fatal("a next_serial without its siblings was accepted")
	}
	// Only while enrolled.
	if _, err := f.st.W.Exec(`UPDATE servers SET state = 'revoked', cert_serial = NULL, cert_sha256 = NULL,
		next_serial = 'ab', next_sha256 = 'sha256:ab', next_not_after = 'x', next_issued_at = 'y' WHERE name = 'web-1'`); err == nil {
		t.Fatal("a next certificate on a revoked row was accepted")
	}
	var n int
	if err := f.st.R.QueryRow(`SELECT count(*) FROM sqlite_master WHERE name = 'servers_next_serial'`).Scan(&n); err != nil || n != 1 {
		t.Fatalf("index: %d %v", n, err)
	}
}

func TestNextSerialAuthenticatesUntilPromoted(t *testing.T) {
	f, e := enrolledFixture(t)
	next, err := issue(f.reg, "WEB-1", csr(t), "system", "system")
	if err != nil {
		t.Fatal(err)
	}
	if a, _ := f.reg.AuthenticateCert(ctx, "web-1", next.Serial, next.SHA256); a.Kind != CertNext {
		t.Fatalf("next kind %d", a.Kind)
	}
	if a, _ := f.reg.AuthenticateCert(ctx, "web-1", e.Cert.Serial, e.Cert.SHA256); a.Kind != CertCurrent {
		t.Fatalf("current kind %d", a.Kind)
	}
	if _, ok, _ := f.reg.Authenticate(ctx, "web-1", next.Serial, "sha256:00"); ok {
		t.Fatal("next with a wrong fingerprint")
	}
	ok, err := f.reg.PromoteCAS(ctx, "web-1", e.Cert.Serial, next.Serial)
	if err != nil || !ok {
		t.Fatalf("promote: %v %v", ok, err)
	}
	if a, _ := f.reg.AuthenticateCert(ctx, "web-1", next.Serial, next.SHA256); a.Kind != CertCurrent {
		t.Fatalf("after promotion the next is %d", a.Kind)
	}
	if a, _ := f.reg.AuthenticateCert(ctx, "web-1", e.Cert.Serial, e.Cert.SHA256); a.Kind != CertNone {
		t.Fatalf("the replaced certificate still authenticates (%d)", a.Kind)
	}
	row, _ := f.reg.Get(ctx, "web-1")
	if row.ReplacedSerial != e.Cert.Serial || row.RenewedAt == "" || row.NextSerial != "" || row.CertSerial != next.Serial {
		t.Fatalf("row after promotion: %+v", row)
	}
}

func TestUnusedNextExpiresAfter7Days(t *testing.T) {
	f, e := enrolledFixture(t)
	next, _ := issue(f.reg, "web-1", csr(t), "system", "system")
	f.clk.Add(NextLifetime - time.Minute)
	if a, _ := f.reg.AuthenticateCert(ctx, "web-1", next.Serial, next.SHA256); a.Kind != CertNext {
		t.Fatal("next refused before 7 days")
	}
	f.clk.Add(2 * time.Minute)
	if a, _ := f.reg.AuthenticateCert(ctx, "web-1", next.Serial, next.SHA256); a.Kind != CertNone {
		t.Fatal("next accepted after 7 days")
	}
	if a, _ := f.reg.AuthenticateCert(ctx, "web-1", e.Cert.Serial, e.Cert.SHA256); a.Kind != CertCurrent {
		t.Fatal("the current certificate stopped working")
	}
	names, err := f.reg.ExpireNext(ctx)
	if err != nil || len(names) != 1 || names[0] != "web-1" {
		t.Fatalf("expire: %v %v", names, err)
	}
	row, _ := f.reg.Get(ctx, "web-1")
	if row.NextSerial != "" || row.NextIssuedAt != "" {
		t.Fatalf("not cleared: %+v", row)
	}
}

func TestPromoteIsCompareAndSet(t *testing.T) {
	f, e := enrolledFixture(t)
	next, _ := issue(f.reg, "web-1", csr(t), "system", "system")
	if ok, _ := f.reg.PromoteCAS(ctx, "web-1", "deadbeef", next.Serial); ok {
		t.Fatal("promoted against a wrong current serial")
	}
	if ok, _ := f.reg.PromoteCAS(ctx, "web-1", e.Cert.Serial, "deadbeef"); ok {
		t.Fatal("promoted a serial that was never issued")
	}
	if ok, err := f.reg.PromoteCAS(ctx, "web-1", e.Cert.Serial, next.Serial); !ok || err != nil {
		t.Fatalf("promote: %v %v", ok, err)
	}
	if ok, _ := f.reg.PromoteCAS(ctx, "web-1", e.Cert.Serial, next.Serial); ok {
		t.Fatal("a second promotion changed a row")
	}
}

func TestRevokeAndReenrollClearNext(t *testing.T) {
	f, e := enrolledFixture(t)
	next, _ := issue(f.reg, "web-1", csr(t), "system", "system")
	if _, err := f.reg.Revoke(ctx, "web-1"); err != nil {
		t.Fatal(err)
	}
	if a, _ := f.reg.AuthenticateCert(ctx, "web-1", next.Serial, next.SHA256); a.Kind != CertNone {
		t.Fatal("next works after revoke")
	}
	if ok, _ := f.reg.PromoteCAS(ctx, "web-1", e.Cert.Serial, next.Serial); ok {
		t.Fatal("promotion after revoke")
	}
	row, _ := f.reg.Get(ctx, "web-1")
	if row.NextSerial != "" || row.ReplacedSerial != "" || row.TakeoverAt != "" {
		t.Fatalf("revoke left renewal state: %+v", row)
	}
	// Re-enroll clears too.
	f2, e2 := enrolledFixture(t)
	n2, _ := issue(f2.reg, "web-1", csr(t), "system", "system")
	_ = f2.reg.NoteTakeover(ctx, "web-1")
	b, err := f2.reg.Add(ctx, "web-1", 0, true)
	if err != nil {
		t.Fatal(err)
	}
	e3, err := f2.reg.Enroll(ctx, b.Token, csr(t), "x")
	if err != nil {
		t.Fatal(err)
	}
	if a, _ := f2.reg.AuthenticateCert(ctx, "web-1", n2.Serial, n2.SHA256); a.Kind != CertNone {
		t.Fatal("next works after re-enroll")
	}
	if a, _ := f2.reg.AuthenticateCert(ctx, "web-1", e2.Cert.Serial, e2.Cert.SHA256); a.Kind != CertNone {
		t.Fatal("old certificate works after re-enroll")
	}
	row, _ = f2.reg.Get(ctx, "web-1")
	if row.NextSerial != "" || row.TakeoverAt != "" || row.CertSerial != e3.Cert.Serial {
		t.Fatalf("re-enroll left renewal state: %+v", row)
	}
}

func TestNewNextReplacesUnused(t *testing.T) {
	f, _ := enrolledFixture(t)
	first, err := issue(f.reg, "web-1", csr(t), "system", "system")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := issue(f.reg, "web-1", csr(t), "system", "system"); !errors.Is(err, ErrRenewalPending) {
		t.Fatalf("a second issue within 24 h: %v", err)
	}
	f.clk.Add(RenewalGap + time.Minute)
	second, err := issue(f.reg, "web-1", csr(t), "admin", "1")
	if err != nil {
		t.Fatal(err)
	}
	if a, _ := f.reg.AuthenticateCert(ctx, "web-1", first.Serial, first.SHA256); a.Kind != CertNone {
		t.Fatal("the replaced next still works")
	}
	if a, _ := f.reg.AuthenticateCert(ctx, "web-1", second.Serial, second.SHA256); a.Kind != CertNext {
		t.Fatal("the new next does not work")
	}
	// The audit rows name the serial, never a key.
	var n int
	if err := f.st.R.QueryRow(`SELECT count(*) FROM audit_log WHERE action = 'servers.renew'`).Scan(&n); err != nil || n != 4 {
		t.Fatalf("audit rows: %d %v", n, err)
	}
}

func TestIssueNextRefusesAnUnenrolledServer(t *testing.T) {
	f := newFixture(t)
	if _, err := f.reg.Add(ctx, "web-2", 0, false); err != nil {
		t.Fatal(err)
	}
	if _, err := issue(f.reg, "web-2", csr(t), "system", "system"); !errors.Is(err, ErrNotEnrolled) {
		t.Fatalf("pending: %v", err)
	}
	if _, err := issue(f.reg, "nope", csr(t), "system", "system"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("unknown: %v", err)
	}
}

func TestOldCertSignalAfterGraceAndPause(t *testing.T) {
	f, e := enrolledFixture(t)
	next, _ := issue(f.reg, "web-1", csr(t), "system", "system")
	if ok, _ := f.reg.PromoteCAS(ctx, "web-1", e.Cert.Serial, next.Serial); !ok {
		t.Fatal("promote")
	}
	f.clk.Add(10 * time.Minute)
	if found, _ := f.reg.NoteOldCert(ctx, "web-1", e.Cert.Serial); found {
		t.Fatal("a signal within the 15 minute grace")
	}
	f.clk.Add(6 * time.Minute)
	if found, err := f.reg.NoteOldCert(ctx, "web-1", e.Cert.Serial); !found || err != nil {
		t.Fatalf("no signal after 15 minutes: %v %v", found, err)
	}
	row, _ := f.reg.Get(ctx, "web-1")
	if row.OldCertSeenAt == "" {
		t.Fatal("old_cert_seen_at not recorded")
	}
	if p, ok := f.reg.Paused(row); !ok || p.Text("web-1") == "" {
		t.Fatal("renewal not paused after the old-certificate signal")
	}
	if found, _ := f.reg.NoteOldCert(ctx, "web-1", "someotherserial"); found {
		t.Fatal("an unrelated serial counted")
	}
	f.clk.Add(PauseFor + time.Minute)
	row, _ = f.reg.Get(ctx, "web-1")
	if _, ok := f.reg.Paused(row); ok {
		t.Fatal("still paused after 24 h")
	}
}

func TestAddressChangeIsInformationOnly(t *testing.T) {
	f, _ := enrolledFixture(t)
	if prev, changed, err := f.reg.NoteAddr(ctx, "web-1", "198.51.100.1"); err != nil || changed || prev != "" {
		t.Fatalf("first: %q %v %v", prev, changed, err)
	}
	prev, changed, err := f.reg.NoteAddr(ctx, "web-1", "198.51.100.2")
	if err != nil || !changed || prev != "198.51.100.1" {
		t.Fatalf("second: %q %v %v", prev, changed, err)
	}
	row, _ := f.reg.Get(ctx, "web-1")
	if row.AddrChangedAt == "" || row.LastAddr != "198.51.100.2" {
		t.Fatalf("row: %+v", row)
	}
	if _, ok := f.reg.Paused(row); ok {
		t.Fatal("an address change paused renewal")
	}
}

// issue is IssueNext followed by the outcome row the caller writes once the agent has the certificate.
func issue(r *Registry, name string, der []byte, kind, id string) (pki.AgentCert, error) {
	var base string
	if row, gerr := r.Get(ctx, name); gerr == nil {
		base = row.CertSerial
	}
	is, err := r.IssueNext(ctx, name, der, base, kind, id)
	if err != nil {
		return pki.AgentCert{}, err
	}
	r.FinishRenew(ctx, name, kind, id, is.Intent, nil)
	return is.Cert, nil
}

// servers.renew: admin scope, a refusal is a 409 with the condition's own text, and the view shows
// days left, the renewal state and the Needs attention entry of an expired certificate.
func TestServersRenewActionAndView(t *testing.T) {
	f, _ := enrolledFixture(t)
	al, err := audit.New(f.st, nil, audit.WithClock(f.clk.Now))
	if err != nil {
		t.Fatal(err)
	}
	e := &actEnv{fixture: f, reg: actions.New(al, nil, actions.WithClock(f.clk.Now))}
	calls := 0
	Register(e.reg, Deps{Registry: f.reg, Renew: func(_ context.Context, name, _, _ string) (RenewOut, error) {
		calls++
		if calls == 1 {
			return RenewOut{}, &RenewRefusal{Msg: name + " connected 3 minutes ago: wait until it has been connected for 10 minutes"}
		}
		return RenewOut{Name: name, Installed: true}, nil
	}})
	if _, err := e.run(actions.TokenActor("t", actions.RoleAdmin, actions.ScopeWrite), "servers.renew", `{"name":"web-1"}`); !errors.Is(err, actions.ErrDenied) {
		t.Fatalf("a write token: %v", err)
	}
	_, err = e.run(e.fresh(), "servers.renew", `{"name":"web-1"}`)
	if !errors.Is(err, actions.ErrConflict) || !strings.Contains(err.Error(), "connected 3 minutes ago") {
		t.Fatalf("refusal: %v", err)
	}
	out, err := e.run(e.fresh(), "servers.renew", `{"name":"WEB-1"}`)
	if err != nil || !out.(RenewOut).Installed || out.(RenewOut).Name != "web-1" {
		t.Fatalf("renew: %+v %v", out, err)
	}
	// The view: days left and no attention while the certificate is young; expired later.
	d := Deps{Registry: f.reg}
	row, _ := f.reg.Get(ctx, "web-1")
	var o ServerOut
	d.fillCert(row, &o)
	if o.CertDaysLeft == nil || *o.CertDaysLeft < 360 || o.Attention != "" || o.Renewal == nil || o.Renewal.State != "none" {
		t.Fatalf("young view: days %v attention %q renewal %+v", o.CertDaysLeft, o.Attention, o.Renewal)
	}
	f.clk.Add(366 * 24 * time.Hour)
	o = ServerOut{}
	d.fillCert(row, &o)
	if o.CertDaysLeft == nil || *o.CertDaysLeft >= 0 || !strings.Contains(o.Attention, "Certificate expired on") || !strings.Contains(o.Attention, "re-enroll") {
		t.Fatalf("expired view: %v attention %q", o.CertDaysLeft, o.Attention)
	}
	// A takeover signal is named, with the pause.
	f.clk.Add(-366 * 24 * time.Hour)
	if err := f.reg.NoteTakeover(ctx, "web-1"); err != nil {
		t.Fatal(err)
	}
	row, _ = f.reg.Get(ctx, "web-1")
	o = ServerOut{}
	d.fillCert(row, &o)
	if o.Renewal.State != "paused" || !strings.Contains(o.Attention, "a second connection for web-1") || !strings.Contains(o.Attention, "revoke web-1 and re-enroll") {
		t.Fatalf("paused view: %+v attention %q", o.Renewal, o.Attention)
	}
}

// A session renews over the serial it holds: a re-enrollment during the exchange leaves the row
// with another serial, and the issue is refused (nothing is stored).
func TestIssueNextRefusesWhenTheRowWasReenrolledMeanwhile(t *testing.T) {
	f, e := enrolledFixture(t)
	b, err := f.reg.Add(ctx, "web-1", 0, true)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.reg.Enroll(ctx, b.Token, csr(t), "x"); err != nil {
		t.Fatal(err)
	}
	if _, err := f.reg.IssueNext(ctx, "web-1", csr(t), e.Cert.Serial, "system", "system"); !errors.Is(err, ErrNotEnrolled) {
		t.Fatalf("issue over a replaced base serial: %v", err)
	}
	if _, err := f.reg.IssueNext(ctx, "web-1", csr(t), "", "system", "system"); !errors.Is(err, ErrNotEnrolled) {
		t.Fatalf("issue without a base serial: %v", err)
	}
	row, _ := f.reg.Get(ctx, "web-1")
	if row.NextSerial != "" {
		t.Fatalf("a next was stored: %+v", row)
	}
}

// A next is bound to the current serial it was issued over: if the row's current serial is another
// one (however it got there), the next neither authenticates nor promotes.
func TestStaleNextIsNeverUsedOverADifferentCurrent(t *testing.T) {
	f, e := enrolledFixture(t)
	next, err := issue(f.reg, "web-1", csr(t), "system", "system")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.st.W.Exec(`UPDATE servers SET cert_serial = 'other', cert_sha256 = 'sha256:other' WHERE name = 'web-1'`); err != nil {
		t.Fatal(err)
	}
	if a, _ := f.reg.AuthenticateCert(ctx, "web-1", next.Serial, next.SHA256); a.Kind != CertNone {
		t.Fatalf("a stale next authenticated: kind %d", a.Kind)
	}
	if ok, _ := f.reg.PromoteCAS(ctx, "web-1", "other", next.Serial); ok {
		t.Fatal("a stale next was promoted over a different current")
	}
	// The binding itself is all-or-none with the other next_* columns.
	if _, err := f.st.W.Exec(`UPDATE servers SET next_base_serial = NULL WHERE name = 'web-1'`); err == nil {
		t.Fatal("a next without its base serial was accepted")
	}
	_ = e
}

// A confirmed takeover signal that arrives while the exchange runs pauses the renewal: the issue
// inside the transaction sees it and refuses.
func TestIssueNextRefusesAPausedServer(t *testing.T) {
	f, e := enrolledFixture(t)
	if err := f.reg.NoteTakeover(ctx, "web-1"); err != nil {
		t.Fatal(err)
	}
	if _, err := f.reg.IssueNext(ctx, "web-1", csr(t), e.Cert.Serial, "system", "system"); !errors.Is(err, ErrRenewalPaused) {
		t.Fatalf("issue while paused: %v", err)
	}
	row, _ := f.reg.Get(ctx, "web-1")
	if row.NextSerial != "" {
		t.Fatalf("a next was stored while paused: %+v", row)
	}
	// The pause ends after PauseFor.
	f.clk.Add(PauseFor + time.Minute)
	if _, err := f.reg.IssueNext(ctx, "web-1", csr(t), e.Cert.Serial, "system", "system"); err != nil {
		t.Fatalf("issue after the pause: %v", err)
	}
}

// A signer stub that records a takeover signal after the pre-sign check passed and before the
// transaction: only the check inside the transaction can still refuse.
type signalingSigner struct {
	Signer
	onSign func()
}

func (s signalingSigner) SignAgent(csr []byte, name string) (pki.AgentCert, error) {
	c, err := s.Signer.SignAgent(csr, name)
	s.onSign()
	return c, err
}

func TestIssueNextChecksThePauseInsideTheTransaction(t *testing.T) {
	f, e := enrolledFixture(t)
	f.reg.Signer = signalingSigner{Signer: f.reg.Signer, onSign: func() {
		if err := f.reg.NoteTakeover(ctx, "web-1"); err != nil {
			t.Error(err)
		}
	}}
	if _, err := f.reg.IssueNext(ctx, "web-1", csr(t), e.Cert.Serial, "system", "system"); !errors.Is(err, ErrRenewalPaused) {
		t.Fatalf("issue after a takeover recorded during the signing: %v", err)
	}
	row, _ := f.reg.Get(ctx, "web-1")
	if row.NextSerial != "" {
		t.Fatalf("a next was stored: %+v", row)
	}
}

// The current certificate counts only before its cert_not_after; a time that cannot be read refuses.
func TestExpiredCurrentCertificateDoesNotAuthenticate(t *testing.T) {
	f, e := enrolledFixture(t)
	kind := func() CertKind {
		a, err := f.reg.AuthenticateCert(ctx, "web-1", e.Cert.Serial, e.Cert.SHA256)
		if err != nil {
			t.Fatal(err)
		}
		return a.Kind
	}
	for _, c := range []struct {
		at   time.Time
		want CertKind
	}{{e.Cert.NotAfter.Add(-time.Second), CertCurrent}, {e.Cert.NotAfter, CertNone}, {e.Cert.NotAfter.Add(time.Hour), CertNone}} {
		f.reg.Now = func() time.Time { return c.at }
		if got := kind(); got != c.want {
			t.Errorf("at %s: kind %d, want %d", c.at.Format(time.RFC3339), got, c.want)
		}
	}
	f.reg.Now = nil
	for _, bad := range []any{"soon", nil} {
		if _, err := f.st.W.Exec(`UPDATE servers SET cert_not_after = ? WHERE name = 'web-1'`, bad); err != nil {
			continue // the table's own check refuses it
		}
		if got := kind(); got != CertNone {
			t.Errorf("cert_not_after %v: kind %d, want none", bad, got)
		}
	}
}
