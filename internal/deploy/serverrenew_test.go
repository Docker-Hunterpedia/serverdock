package deploy

import (
	"context"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/agent"
	"github.com/Docker-Hunterpedia/serverdock/internal/alerts"
	"github.com/Docker-Hunterpedia/serverdock/internal/hub"
	"github.com/Docker-Hunterpedia/serverdock/internal/hub/hubtest"
	"github.com/Docker-Hunterpedia/serverdock/internal/pki"
	"github.com/Docker-Hunterpedia/serverdock/internal/servers"
)

// renewRig is the sync rig with a clock the test moves (after the agents have connected) and an
// agent that serves the renewal ops over its real identity files and dial loop.
type renewRig struct {
	*syncRig
	offset atomic.Int64 // nanoseconds the clock is ahead
}

func (g *renewRig) now() time.Time { return time.Now().Add(time.Duration(g.offset.Load())) }

func (g *renewRig) ahead(days int) { g.offset.Store(int64(days) * int64(24*time.Hour)) }

func newRenewRig(t *testing.T) *renewRig {
	t.Helper()
	g := &renewRig{syncRig: &syncRig{box: &fakeBox{}}}
	var ss atomic.Pointer[ServerSync]
	g.Env = hubtest.NewWithClock(t, g.now, hub.WithHooks(hub.Hooks{
		OnAttach: func(ctx context.Context, s *hub.Session) {
			if p := ss.Load(); p != nil {
				p.OnAttach(ctx, s)
			}
		},
		OnDetach: func(s *hub.Session) {
			if p := ss.Load(); p != nil {
				p.OnDetach(s)
			}
		},
	}))
	g.res = NewResolver(ResolverConfig{Hub: g.Hub, Servers: g.Reg, SyncWait: 5 * time.Second})
	g.ss = NewServerSync(SyncConfig{DB: g.DB, Servers: g.Reg, Resolver: g.res, Locks: &ServiceLocks{}, Slot: g.Hub.SyncSlot, Now: g.now,
		Raise:   func(a alerts.Alert) { g.mu.Lock(); g.raised = append(g.raised, a); g.mu.Unlock() },
		Resolve: func(k string) { g.mu.Lock(); g.resolved = append(g.resolved, k); g.mu.Unlock() },
		Renew:   g.Reg, CAPEM: g.PKI.CAPEM, Disconnect: g.Hub.CloseSession, RenewBound: 5 * time.Second,
		QueueOffline: func(context.Context, string) error { return nil }})
	ss.Store(g.ss)
	g.box.caps = []string{agent.CapDeploy, agent.CapProxy, agent.CapIdentity}
	return g
}

// startRenewing enrolls name and runs an agent with the renewal wiring of internal/agentcmd.
func (g *renewRig) startRenewing(t *testing.T, name string, withDial bool) *hub.Session {
	t.Helper()
	g.box.renewer = func() *agent.Renewer {
		return &agent.Renewer{Data: g.DataOf(name), Euid: os.Geteuid(), CAFingerprint: g.FP}
	}
	var mut func(*agent.ClientConfig)
	if withDial {
		mut = func(c *agent.ClientConfig) {
			data := func() string { return g.DataOf(name) }
			c.Reload = func() (*tls.Certificate, string, error) {
				return agent.LoadIdentity(data(), os.Geteuid(), time.Now())
			}
			c.ReloadNext = func() *tls.Certificate { return agent.LoadNext(data(), os.Geteuid(), time.Now(), name) }
			c.PromoteNext = func() error { return agent.PromoteNext(data(), os.Geteuid()) }
			c.DropNext = func() { agent.DropNext(data(), os.Geteuid()) }
		}
	}
	g.EnrolledAgent(t, name, g.box.handlers(), mut)
	s := g.WaitSession(t, name, 0)
	select {
	case <-s.Synced():
	case <-time.After(10 * time.Second):
		t.Fatal("the session did not sync")
	}
	// Synced is said before the sync gives the server's gate back, and a renewal needs the gate for itself.
	for end := time.Now().Add(10 * time.Second); ; time.Sleep(5 * time.Millisecond) {
		if release, ok := g.res.TryExclusive(name); ok {
			release()
			return s
		}
		if time.Now().After(end) {
			t.Fatal("the first sync did not give the server's gate back")
		}
	}
}

func (g *renewRig) row(t *testing.T, name string) servers.Server {
	t.Helper()
	r, err := g.Reg.Get(context.Background(), name)
	if err != nil {
		t.Fatal(err)
	}
	return r
}

func refusalOf(t *testing.T, err error) *servers.RenewRefusal {
	t.Helper()
	var ref *servers.RenewRefusal
	if !errors.As(err, &ref) {
		t.Fatalf("want a refusal, got %v", err)
	}
	return ref
}

// At the threshold the exchange runs, the session is closed (disconnected, not revoked), and the
// agent, dialling with the new certificate, is promoted after the hub's re-check.
func TestRenewalAtThreshold(t *testing.T) {
	g := newRenewRig(t)
	s := g.startRenewing(t, "web1", true)
	before := g.row(t, "web1")
	g.ahead(250)
	time.Sleep(1100 * time.Millisecond) // certificates carry whole seconds
	done, err := g.ss.RenewIfDue(context.Background(), s, SystemRenew)
	if err != nil || !done {
		t.Fatalf("renewal: %v %v", done, err)
	}
	select {
	case <-s.Closed():
	case <-time.After(5 * time.Second):
		t.Fatal("the session was not closed after the renewal")
	}
	if g.row(t, "web1").State != servers.StateEnrolled {
		t.Fatal("a renewal revoked the server")
	}
	s2 := g.WaitSession(t, "web1", s.Seq)
	if s2.Serial() == before.CertSerial {
		t.Fatal("the agent did not dial with the new certificate")
	}
	deadline := time.Now().Add(10 * time.Second)
	for g.row(t, "web1").RenewedAt == "" && time.Now().Before(deadline) {
		time.Sleep(20 * time.Millisecond)
	}
	after := g.row(t, "web1")
	if after.RenewedAt == "" || after.CertSerial == before.CertSerial || after.NextSerial != "" || after.ReplacedSerial != before.CertSerial {
		t.Fatalf("after the promotion: %+v", after)
	}
	if st, ok := g.ss.Renewal("web1"); !ok || !st.Done {
		t.Fatalf("renewal state %+v", st)
	}
}

func TestNoRenewalAbove120Days(t *testing.T) {
	g := newRenewRig(t)
	s := g.startRenewing(t, "web1", false)
	g.ahead(240) // 125 days left
	_, err := g.ss.RenewIfDue(context.Background(), s, SystemRenew)
	if ref := refusalOf(t, err); !ref.NotDue {
		t.Fatalf("refusal %+v", ref)
	}
	if g.box.indexOf("identity_csr") >= 0 {
		t.Fatal("the agent was asked for a key although the certificate is not due")
	}
}

func TestExpiredCertificateNeverRenews(t *testing.T) {
	g := newRenewRig(t)
	s := g.startRenewing(t, "web1", false)
	g.ahead(366)
	_, err := g.ss.RenewIfDue(context.Background(), s, SystemRenew)
	if ref := refusalOf(t, err); !strings.Contains(ref.Msg, "expired") || !strings.Contains(ref.Msg, "re-enroll") {
		t.Fatalf("refusal %q", ref.Msg)
	}
	if g.box.indexOf("identity_csr") >= 0 {
		t.Fatal("an expired certificate was renewed")
	}
}

func TestNoRenewalBefore10StableMinutes(t *testing.T) {
	g := newRenewRig(t)
	s := g.startRenewing(t, "web1", false)
	_, err := g.ss.RenewIfDue(context.Background(), s, RenewMode{ActorKind: "user", ActorID: "1", Waive: true})
	if ref := refusalOf(t, err); !strings.Contains(ref.Msg, "wait until it has been connected for 10 minutes") || !strings.Contains(ref.Msg, "connected 0 minutes ago") {
		t.Fatalf("refusal %q", ref.Msg)
	}
	if g.box.indexOf("identity_csr") >= 0 {
		t.Fatal("a young session was asked for a key")
	}
}

func TestNoRenewalWhenInstanceChanged(t *testing.T) {
	g := newRenewRig(t)
	s := g.startRenewing(t, "web1", false)
	g.ahead(250)
	if _, err := g.DB.W.Exec(`UPDATE servers SET instance_id = ? WHERE name = 'web1'`, strings.Repeat("b", 32)); err != nil {
		t.Fatal(err)
	}
	_, err := g.ss.RenewIfDue(context.Background(), s, SystemRenew)
	if ref := refusalOf(t, err); !strings.Contains(ref.Msg, "Docker identity changed") || !strings.Contains(ref.Msg, "revoke it, or re-enroll it if you reinstalled or moved it") {
		t.Fatalf("refusal %q", ref.Msg)
	}
	if g.box.indexOf("identity_csr") >= 0 {
		t.Fatal("a new certificate was prepared for a machine whose Docker identity changed")
	}
}

// A server whose agent has no identity/1 is told so, with the expiry.
func TestAgentWithoutIdentityCannotRenew(t *testing.T) {
	g := newRenewRig(t)
	g.box.caps = []string{agent.CapDeploy, agent.CapProxy}
	s := g.startRenewing(t, "web1", false)
	g.ahead(250)
	_, err := g.ss.RenewIfDue(context.Background(), s, SystemRenew)
	if ref := refusalOf(t, err); !strings.Contains(ref.Msg, "cannot renew; upgrade it") {
		t.Fatalf("refusal %q", ref.Msg)
	}
}

// A busy server is skipped and recorded; the end of its next job tries again, and renews.
func TestDailyRenewalSkipsBusyServer(t *testing.T) {
	g := newRenewRig(t)
	g.startRenewing(t, "web1", true)
	g.ahead(250)
	time.Sleep(1100 * time.Millisecond)
	lease, err := g.res.For(context.Background(), RemoteServer("web1"), agent.CapDeploy) // a job holds the gate
	if err != nil {
		t.Fatal(err)
	}
	summary := g.ss.DailyServerCerts(context.Background())
	if !strings.Contains(summary, "web1") || !strings.Contains(summary, "a deploy or another operation is running on web1") {
		t.Fatalf("summary %q", summary)
	}
	if st, _ := g.ss.Renewal("web1"); st.Skipped == "" || st.Done {
		t.Fatalf("state %+v", st)
	}
	if g.box.indexOf("identity_csr") >= 0 {
		t.Fatal("a busy server was asked for a key")
	}
	lease.Release()
	// The job ended: the post-job step tries the skipped renewal once.
	g.ss.RenewAfterJob(context.Background(), "web1")
	if st, _ := g.ss.Renewal("web1"); !st.Done {
		t.Fatalf("the post-job step did not renew: %+v", st)
	}
}

func TestPostJobResyncTriesSkippedRenewal(t *testing.T) {
	g := newRenewRig(t)
	svc := g.service(t, "web1", "shop", "api")
	g.box.list = []fakeCtr{{id: ctrID(1), svc: svc, dep: 1, att: 1, state: "running"}}
	g.startRenewing(t, "web1", true)
	g.ahead(250)
	time.Sleep(1100 * time.Millisecond)
	lease, _ := g.res.For(context.Background(), RemoteServer("web1"), agent.CapDeploy)
	_ = g.ss.DailyServerCerts(context.Background())
	lease.Release()
	g.ss.AfterJob(context.Background(), "web1", svc)
	if st, _ := g.ss.Renewal("web1"); !st.Done {
		t.Fatalf("the resync at the end of the job did not renew: %+v", st)
	}
}

// The renewal is not a sync: no container is listed, no route applied.
func TestDailyRenewalIsNotAFullSync(t *testing.T) {
	g := newRenewRig(t)
	g.startRenewing(t, "web1", true)
	g.ahead(250)
	time.Sleep(1100 * time.Millisecond)
	n := len(g.box.ops())
	summary := g.ss.DailyServerCerts(context.Background())
	if !strings.Contains(summary, "renewed: web1") {
		t.Fatalf("summary %q", summary)
	}
	for _, op := range g.box.ops()[n:] {
		if op != "server_info" && op != "identity_csr" && op != "identity_install" {
			// The agent reconnects after the renewal and its new session syncs once: those are not ours.
			if op == "network_ensure" || op == "list" || op == "proxy_apply" {
				break
			}
			t.Fatalf("op %q during the renewal", op)
		}
	}
	renewOps := g.box.ops()[n:]
	if len(renewOps) < 3 || renewOps[0] != "server_info" || renewOps[1] != "identity_csr" || renewOps[2] != "identity_install" {
		t.Fatalf("ops of the renewal: %v", renewOps)
	}
}

// A hanging agent is skipped when its own 60 s (here shortened) are over; the servers the task's
// own bound did not reach are recorded as not reached.
func TestDailyRenewalPerServerAndTotalBounds(t *testing.T) {
	g := newRenewRig(t)
	g.ss.cfg.RenewBound = 200 * time.Millisecond
	g.box.csrBlock = make(chan struct{})
	t.Cleanup(func() { close(g.box.csrBlock) })
	g.startRenewing(t, "web1", false)
	g.ahead(250)
	start := time.Now()
	summary := g.ss.DailyServerCerts(context.Background())
	if d := time.Since(start); d > 5*time.Second {
		t.Fatalf("the daily renewal took %v", d)
	}
	if !strings.Contains(summary, "web1") || !strings.Contains(summary, "not renewed today") {
		t.Fatalf("summary %q", summary)
	}
	// Two servers, a task bound that ends while the first hangs: the second is not reached.
	g2 := newRenewRig(t)
	g2.ss.cfg.RenewBound = 5 * time.Second
	g2.box.csrBlock = make(chan struct{})
	t.Cleanup(func() { close(g2.box.csrBlock) })
	g2.startRenewing(t, "web1", false)
	g2.box.renewer = nil
	g2.EnrolledAgent(t, "web2", g2.box.handlers(), nil)
	s2 := g2.WaitSession(t, "web2", 0)
	<-s2.Synced()
	g2.ahead(340) // 25 days left: the 30-day warning is due
	ctx, cancel := context.WithTimeout(context.Background(), 300*time.Millisecond)
	defer cancel()
	summary = g2.ss.DailyServerCerts(ctx)
	if !strings.Contains(summary, "web2 (not reached before the daily task's time was up)") {
		t.Fatalf("summary %q", summary)
	}
	// The warning of the server the run did not reach is raised although the run's own time is up.
	g2.mu.Lock()
	var warned []string
	for _, a := range g2.raised {
		if a.Kind == alerts.KindServerCertExpiring {
			warned = append(warned, a.Key)
		}
	}
	g2.mu.Unlock()
	if !slices.Contains(warned, "server_cert_expiring:web2") {
		t.Fatalf("no expiry warning for web2 after the run's bound: %v", warned)
	}
}

// At most one issuance a day while it has not been used.
func TestAtMostOneIssuePer24h(t *testing.T) {
	g := newRenewRig(t)
	s := g.startRenewing(t, "web1", false) // an agent that never uses the next certificate
	g.ahead(250)
	time.Sleep(1100 * time.Millisecond)
	if done, err := g.ss.RenewIfDue(context.Background(), s, SystemRenew); err != nil || !done {
		t.Fatalf("first: %v %v", done, err)
	}
	s2 := g.WaitSession(t, "web1", s.Seq)
	// The agent reconnected with its current certificate: the unused next is still pending.
	time.Sleep(200 * time.Millisecond)
	_, err := g.ss.RenewIfDue(context.Background(), s2, RenewMode{ActorKind: "user", ActorID: "1", Waive: true})
	ref := refusalOf(t, err)
	if !strings.Contains(ref.Msg, "a renewal was issued at") || !strings.Contains(ref.Msg, "it completes when web1 reconnects") {
		// Within the first 10 minutes the stable rule answers first; either way no second issue.
		if !strings.Contains(ref.Msg, "wait until") {
			t.Fatalf("refusal %q", ref.Msg)
		}
	}
	if n := countOps(g.box.ops(), "identity_csr"); n != 1 {
		t.Fatalf("identity_csr was asked %d times", n)
	}
}

func countOps(ops []string, name string) int {
	n := 0
	for _, o := range ops {
		if o == name {
			n++
		}
	}
	return n
}

// The Renew now refusals name the condition (the 409 texts of plan D1).
func TestRenewNowRefusalsName409Reason(t *testing.T) {
	g := newRenewRig(t)
	ctx := context.Background()
	if _, err := g.Reg.Add(ctx, "web9", 0, false); err != nil {
		t.Fatal(err)
	}
	if _, err := g.ss.RenewNow(ctx, "web9", "user", "1"); err == nil || !strings.Contains(refusalOf(t, err).Msg, "web9 is offline") {
		t.Fatalf("offline: %v", err)
	}
	s := g.startRenewing(t, "web1", false)
	_ = s
	// Connected for less than 10 minutes.
	if _, err := g.ss.RenewNow(ctx, "web1", "user", "1"); err == nil || !strings.Contains(refusalOf(t, err).Msg, "web1 connected") {
		t.Fatalf("young: %v", err)
	}
	g.ahead(250)
	// A job holds the gate.
	lease, _ := g.res.For(ctx, RemoteServer("web1"), agent.CapDeploy)
	_, err := g.ss.RenewNow(ctx, "web1", "user", "1")
	lease.Release()
	if err == nil || refusalOf(t, err).Msg != "a deploy or another operation is running on web1" {
		t.Fatalf("busy: %v", err)
	}
	// A confirmed takeover pauses it.
	if err := g.Reg.NoteTakeover(ctx, "web1"); err != nil {
		t.Fatal(err)
	}
	_, err = g.ss.RenewNow(ctx, "web1", "user", "1")
	if err == nil || !strings.Contains(refusalOf(t, err).Msg, "renewal is paused: a second connection for web1 was seen at") || !strings.Contains(err.Error(), "(see Needs attention)") {
		t.Fatalf("paused: %v", err)
	}
}

// The 30- and 7-day warnings name an active pause, its reason and when it ends.
func TestExpiryWarningNamesActivePause(t *testing.T) {
	g := newRenewRig(t)
	g.startRenewing(t, "web1", false)
	g.ahead(340) // 25 days left
	if err := g.Reg.NoteTakeover(context.Background(), "web1"); err != nil {
		t.Fatal(err)
	}
	_ = g.ss.DailyServerCerts(context.Background())
	g.mu.Lock()
	defer g.mu.Unlock()
	var found *alerts.Alert
	for i := range g.raised {
		if g.raised[i].Kind == alerts.KindServerCertExpiring {
			found = &g.raised[i]
		}
	}
	if found == nil {
		t.Fatalf("no expiry alert: %v", g.raised)
	}
	for _, want := range []string{"Renewal is paused since", "a second connection for web1", "revoke it and re-enroll", "wait until"} {
		if !strings.Contains(found.Detail, want) && !strings.Contains(found.Detail, strings.ReplaceAll(want, "revoke it and re-enroll", "Revoke and re-enroll")) {
			t.Errorf("detail %q lacks %q", found.Detail, want)
		}
	}
}

// Each failure row of D6 leaves the stated state.
func TestEachD6RowLeavesTheStatedState(t *testing.T) {
	t.Run("install fails: current files untouched, next kept, failed shown", func(t *testing.T) {
		g := newRenewRig(t)
		s := g.startRenewing(t, "web1", false)
		g.box.installErr = errors.New("no space left on device")
		g.ahead(250)
		before, _ := os.ReadFile(g.DataOf("web1") + "/identity/agent.crt")
		_, err := g.ss.RenewIfDue(context.Background(), s, SystemRenew)
		if err == nil {
			t.Fatal("the failed install reported success")
		}
		var ref *servers.RenewRefusal
		if errors.As(err, &ref) {
			t.Fatalf("a failure was shown as a refusal: %v", err)
		}
		after, _ := os.ReadFile(g.DataOf("web1") + "/identity/agent.crt")
		if string(before) != string(after) {
			t.Fatal("the current certificate changed")
		}
		select {
		case <-s.Closed():
		case <-time.After(5 * time.Second):
			t.Fatal("the session was not closed after an issue whose install failed")
		}
		row := g.row(t, "web1")
		if row.NextSerial == "" {
			t.Fatal("the issued next was not kept (it expires after 7 days)")
		}
		if st, _ := g.ss.Renewal("web1"); !strings.Contains(st.Failed, "did not take the new certificate") || st.Done {
			t.Fatalf("state %+v", st)
		}
	})
	t.Run("install times out: the session is closed and the text says it may not have taken", func(t *testing.T) {
		g := newRenewRig(t)
		g.ss.cfg.RenewBound = 500 * time.Millisecond
		g.box.installBlock = make(chan struct{})
		t.Cleanup(func() { close(g.box.installBlock) })
		s := g.startRenewing(t, "web1", false)
		g.ahead(250)
		_, err := g.ss.RenewIfDue(context.Background(), s, SystemRenew)
		if err == nil || !strings.Contains(err.Error(), "may not have taken the new certificate") {
			t.Fatalf("err %v", err)
		}
		select {
		case <-s.Closed():
		case <-time.After(5 * time.Second):
			t.Fatal("the session was not closed after an install that timed out")
		}
		if st, _ := g.ss.Renewal("web1"); !strings.Contains(st.Failed, "may not have taken") {
			t.Fatalf("state %+v", st)
		}
	})
	t.Run("revoked during the renewal: nothing promoted", func(t *testing.T) {
		g := newRenewRig(t)
		g.startRenewing(t, "web1", false)
		g.ahead(250)
		if _, err := g.Reg.Revoke(context.Background(), "web1"); err != nil {
			t.Fatal(err)
		}
		row := g.row(t, "web1")
		if row.State != servers.StateRevoked || row.NextSerial != "" || row.RenewedAt != "" {
			t.Fatalf("row %+v", row)
		}
	})
}

func isClosed(c <-chan struct{}) bool {
	select {
	case <-c:
		return true
	default:
		return false
	}
}

// A pending next that is not used yet says so in the alert, and does not silence it.
func TestExpiryAlertNamesAPendingNext(t *testing.T) {
	g := newRenewRig(t)
	s := g.startRenewing(t, "web1", false) // an agent that never uses the next certificate
	g.ahead(340)
	time.Sleep(1100 * time.Millisecond)
	if done, err := g.ss.RenewIfDue(context.Background(), s, SystemRenew); err != nil || !done {
		t.Fatalf("renewal: %v %v", done, err)
	}
	_ = g.ss.DailyServerCerts(context.Background())
	g.mu.Lock()
	defer g.mu.Unlock()
	var found *alerts.Alert
	for i := range g.raised {
		if g.raised[i].Kind == alerts.KindServerCertExpiring {
			found = &g.raised[i]
		}
	}
	if found == nil || !strings.Contains(found.Detail, "A new certificate was issued on") || !strings.Contains(found.Detail, "is not in use yet") {
		t.Fatalf("alert %+v", found)
	}
}

// When the install is refused on every daily run, the daily run issues again each time, so a next
// is always pending: the expiry alert must be raised on every run, with the failure text while it
// is recorded.
func TestExpiryAlertGoesOnWhenInstallsFailEveryDay(t *testing.T) {
	g := newRenewRig(t)
	g.startRenewing(t, "web1", false)
	g.box.installErr = errors.New("no space left on device")
	g.ahead(340) // 25 days left
	time.Sleep(1100 * time.Millisecond)
	count := func() (n int, last string) {
		g.mu.Lock()
		defer g.mu.Unlock()
		for _, a := range g.raised {
			if a.Kind == alerts.KindServerCertExpiring {
				n, last = n+1, a.Detail
			}
		}
		return
	}
	_ = g.ss.DailyServerCerts(context.Background())
	if n, d := count(); n != 1 || !strings.Contains(d, "no space left on device") {
		t.Fatalf("first run: %d %q", n, d)
	}
	for day := 1; day <= 3; day++ {
		g.ahead(340 + day)
		_ = g.ss.DailyServerCerts(context.Background())
		if n, d := count(); n != 1+day || d == "" {
			t.Fatalf("run %d: %d alerts, last %q", day+1, n, d)
		}
	}
}

// A refusal after a failure does not overwrite the recorded failure.
func TestRefusalKeepsARecordedFailure(t *testing.T) {
	g := newRenewRig(t)
	s := g.startRenewing(t, "web1", false)
	g.box.installErr = errors.New("no space left on device")
	g.ahead(250)
	if _, err := g.ss.RenewIfDue(context.Background(), s, SystemRenew); err == nil || !strings.Contains(err.Error(), "did not take") {
		t.Fatalf("the failed install: %v", err)
	}
	s2 := g.WaitSession(t, "web1", s.Seq)
	if _, err := g.ss.RenewIfDue(context.Background(), s2, SystemRenew); err == nil {
		t.Fatal("a second attempt inside the gap was not refused")
	}
	if st, _ := g.ss.Renewal("web1"); st.Failed == "" || st.Skipped != "" {
		t.Fatalf("the failure was overwritten: %+v", st)
	}
	// A skip a day later replaces the old failure: it must not stick for months.
	g.ahead(251)
	if err := g.Reg.NoteTakeover(context.Background(), "web1"); err != nil {
		t.Fatal(err)
	}
	if _, err := g.ss.RenewIfDue(context.Background(), s2, SystemRenew); err == nil {
		t.Fatal("a paused renewal was not refused")
	}
	if st, _ := g.ss.Renewal("web1"); st.Failed != "" || !strings.Contains(st.Skipped, "paused") {
		t.Fatalf("an old failure stayed: %+v", st)
	}
}

// The end of a job tries a skipped renewal once; a lasting refusal does not cost a server_info
// after every job.
func TestRenewAfterJobTriesOnlyOnce(t *testing.T) {
	g := newRenewRig(t)
	g.startRenewing(t, "web1", true)
	g.ahead(250)
	time.Sleep(1100 * time.Millisecond)
	lease, err := g.res.For(context.Background(), RemoteServer("web1"), agent.CapDeploy)
	if err != nil {
		t.Fatal(err)
	}
	defer lease.Release()
	_ = g.ss.DailyServerCerts(context.Background()) // skipped: busy
	// The job's own lease is still held (a second job): the retry is refused again.
	g.ss.RenewAfterJob(context.Background(), "web1")
	n := countOps(g.box.ops(), "server_info")
	g.ss.RenewAfterJob(context.Background(), "web1")
	g.ss.RenewAfterJob(context.Background(), "web1")
	if m := countOps(g.box.ops(), "server_info"); m != n {
		t.Fatalf("server_info was asked %d more times after the one retry", m-n)
	}
	if st, _ := g.ss.Renewal("web1"); st.Skipped == "" || !st.Retried {
		t.Fatalf("state %+v", st)
	}
}

// Two renewals of one server do not both run: the second says so, not "a deploy is running".
func TestConcurrentRenewalIsNamed(t *testing.T) {
	g := newRenewRig(t)
	stop, ok := g.ss.startRenewing("web1")
	if !ok {
		t.Fatal("first start refused")
	}
	defer stop()
	if _, ok := g.ss.startRenewing("WEB1"); ok {
		t.Fatal("a second renewal of the same server started")
	}
}

// A request for the key the server already has is refused: a renewal replaces the key.
func TestRenewalRefusesTheCurrentKey(t *testing.T) {
	g := newRenewRig(t)
	g.box.extra = map[string]agent.Handler{agent.OpIdentityCSR: func(context.Context, json.RawMessage, *agent.Out) (any, error) {
		raw, err := os.ReadFile(filepath.Join(g.DataOf("web1"), agent.IdentityDir, "agent.key"))
		if err != nil {
			return nil, err
		}
		blk, _ := pem.Decode(raw)
		key, err := x509.ParseECPrivateKey(blk.Bytes)
		if err != nil {
			return nil, err
		}
		der, err := x509.CreateCertificateRequest(rand.Reader, &x509.CertificateRequest{}, key)
		if err != nil {
			return nil, err
		}
		return agent.IdentityCSRResult{CSR: string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE REQUEST", Bytes: der}))}, nil
	}}
	s := g.startRenewing(t, "web1", false)
	g.ahead(250)
	done, err := g.ss.RenewIfDue(context.Background(), s, SystemRenew)
	if err == nil || !strings.Contains(err.Error(), "the key it already has") {
		t.Fatalf("renewal with the current key: %v %v", done, err)
	}
	if row := g.row(t, "web1"); row.NextSerial != "" || row.CertSerial != s.Serial() {
		t.Fatalf("something was issued: %+v", row)
	}
}

// The daily run takes the certificate that expires soonest first, so that servers that hang cannot
// starve the ones with least time left.
func TestDailyRenewalOrderIsByExpiry(t *testing.T) {
	g := newRenewRig(t)
	ctx := context.Background()
	for name, days := range map[string]int{"a-late": 100, "b-soon": 10, "c-middle": 50} {
		added, err := g.Reg.Add(ctx, name, 0, false)
		if err != nil {
			t.Fatal(err)
		}
		_, _, csr, err := pki.NewAgentKey(name)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := g.Reg.Enroll(ctx, added.Token, csr, "203.0.113.5"); err != nil {
			t.Fatal(err)
		}
		if _, err := g.DB.W.Exec(`UPDATE servers SET cert_not_after = ? WHERE name = ?`, time.Now().Add(time.Duration(days)*24*time.Hour).UTC().Format(time.RFC3339), name); err != nil {
			t.Fatal(err)
		}
	}
	got := g.ss.DailyServerCerts(ctx)
	b, c, a := strings.Index(got, "b-soon"), strings.Index(got, "c-middle"), strings.Index(got, "a-late")
	if b < 0 || c < b || a < c {
		t.Errorf("order: %q", got)
	}
}
