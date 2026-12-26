package servers

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/actions"
	"github.com/Docker-Hunterpedia/serverdock/internal/audit"
)

type actEnv struct {
	*fixture
	reg          *actions.Registry
	disconnected []string
	sessions     []Session
}

func newActEnv(t *testing.T, fp string) *actEnv {
	t.Helper()
	f := newFixture(t)
	al, err := audit.New(f.st, nil, audit.WithClock(f.clk.Now))
	if err != nil {
		t.Fatal(err)
	}
	e := &actEnv{fixture: f, reg: actions.New(al, nil, actions.WithClock(f.clk.Now))}
	Register(e.reg, Deps{Registry: f.reg, CAFingerprint: fp, ServerURL: "wss://hub.example:7443/agent/connect",
		Disconnect: func(n string) bool { e.disconnected = append(e.disconnected, n); return true },
		Sessions:   func() []Session { return e.sessions }})
	return e
}

func (e *actEnv) fresh() actions.Actor {
	return actions.UserSessionActor("1", "s1", actions.RoleAdmin, actions.ScopeAdmin, e.clk.Now().Add(time.Minute))
}

func (e *actEnv) run(a actions.Actor, name, in string) (any, error) {
	r, err := e.reg.Invoke(ctx, a, name, json.RawMessage(in), actions.Options{})
	return r.Out, err
}

func TestServersAddIsSensitiveSessionOnly(t *testing.T) {
	e := newActEnv(t, "sha256:"+strings.Repeat("ab", 32))
	stale := actions.UserSessionActor("1", "s1", actions.RoleAdmin, actions.ScopeAdmin, e.clk.Now().Add(-time.Minute))
	low := actions.UserSessionActor("1", "s1", actions.RoleAdmin, actions.ScopeWrite, e.clk.Now().Add(time.Minute))
	for name, a := range map[string]actions.Actor{"stale 2FA": stale, "write scope": low, "admin token": actions.TokenActor("t", actions.RoleAdmin, actions.ScopeAdmin),
		"mcp": actions.MCPActor("m", actions.RoleAdmin), "webhook": actions.WebhookActor("h", "web-1")} {
		if _, err := e.run(a, "servers.add", `{"name":"web-1"}`); !errors.Is(err, actions.ErrDenied) {
			t.Errorf("%s: %v", name, err)
		}
	}
	if l, _ := e.fixture.reg.List(ctx); len(l) != 0 {
		t.Fatal("a refused call created a server")
	}
	out, err := e.run(e.fresh(), "servers.add", `{"name":"web-1","expires_minutes":30}`)
	if err != nil {
		t.Fatal(err)
	}
	a := out.(AddOut)
	if !ValidTokenFormat(a.Token) || !strings.Contains(a.Command, "--enroll-token-file") || !strings.Contains(a.Command, "wss://hub.example:7443") {
		t.Fatalf("%+v", a)
	}
	// The token is in a here-document, never on the enroll command line itself.
	for _, line := range strings.Split(a.Command, "\n") {
		if strings.Contains(line, "serverdock agent enroll") && strings.Contains(line, a.Token) {
			t.Fatal("the token is in argv")
		}
	}
	// Never in an audit row.
	var n int
	_ = e.st.R.QueryRowContext(ctx, `SELECT COUNT(*) FROM audit_log WHERE instr(args_json, ?) > 0 OR instr(error, ?) > 0`, a.Token[4:], a.Token[4:]).Scan(&n)
	if n != 0 {
		t.Fatal("the token is in the audit log")
	}
	if len(e.disconnected) != 1 || e.disconnected[0] != "web-1" {
		t.Fatalf("a token session under the new name was not closed: %v", e.disconnected)
	}
	if _, err := e.run(e.fresh(), "servers.add", `{"name":"web-1","expires_minutes":2}`); err == nil {
		t.Fatal("2 minutes accepted")
	}
}

func TestServersAddRefusedWithoutCA(t *testing.T) {
	e := newActEnv(t, "")
	if _, err := e.run(e.fresh(), "servers.add", `{"name":"web-1"}`); err == nil || !strings.Contains(err.Error(), "--agent-listen") {
		t.Fatalf("%v", err)
	}
}

func TestServersAddOnEnrolledNeedsReenroll(t *testing.T) {
	e := newActEnv(t, "sha256:"+strings.Repeat("ab", 32))
	a, _ := e.fixture.reg.Add(ctx, "web-1", 0, false)
	if _, err := e.fixture.reg.Enroll(ctx, a.Token, csr(t), "x"); err != nil {
		t.Fatal(err)
	}
	if _, err := e.run(e.fresh(), "servers.add", `{"name":"WEB-1"}`); err == nil || !strings.Contains(err.Error(), "reenroll") {
		t.Fatalf("%v", err)
	}
	out, err := e.run(e.fresh(), "servers.add", `{"name":"WEB-1","reenroll":true}`)
	if err != nil || !out.(AddOut).Reenroll || !strings.Contains(out.(AddOut).Command, "--force") {
		t.Fatalf("%+v %v", out, err)
	}
}

func TestServersListConnectedOnlyWithCurrentCert(t *testing.T) {
	e := newActEnv(t, "sha256:"+strings.Repeat("ab", 32))
	a, _ := e.fixture.reg.Add(ctx, "web-1", 0, false)
	en, _ := e.fixture.reg.Enroll(ctx, a.Token, csr(t), "203.0.113.9")
	e.sessions = []Session{{Name: "WEB-1", Serial: "00", Since: e.clk.Now()}}
	out, err := e.run(actions.TokenActor("t", actions.RoleAdmin, actions.ScopeRead), "servers.list", `{}`)
	if err != nil {
		t.Fatal(err)
	}
	if l := out.(ListOut); len(l.Servers) != 2 || l.Servers[1].Connected || !l.Enabled {
		t.Fatalf("a session on another certificate shows as connected: %+v", l)
	}
	e.sessions[0].Serial = en.Cert.Serial
	out, _ = e.run(actions.TokenActor("t", actions.RoleAdmin, actions.ScopeRead), "servers.list", `{}`)
	if l := out.(ListOut); !l.Servers[1].Connected || l.Servers[1].EnrolledFrom != "203.0.113.9" {
		t.Fatalf("%+v", l)
	}
}

func TestServersRevokeRemovesAccess(t *testing.T) {
	e := newActEnv(t, "sha256:"+strings.Repeat("ab", 32))
	e.fixture.reg.Add(ctx, "web-1", 0, false)
	if _, err := e.run(actions.TokenActor("t", actions.RoleAdmin, actions.ScopeAdmin), "servers.revoke", `{"name":"web-1"}`); !errors.Is(err, actions.ErrDenied) {
		t.Fatalf("token revoke: %v", err)
	}
	out, err := e.run(e.fresh(), "servers.revoke", `{"name":"WEB-1"}`)
	if err != nil || out.(RevokeOut).Name != "web-1" || !out.(RevokeOut).Disconnected {
		t.Fatalf("%+v %v", out, err)
	}
	if _, err := e.run(e.fresh(), "servers.revoke", `{"name":"nope"}`); err == nil {
		t.Fatal("revoke of an unknown server succeeded")
	}
}

func TestServersSyncAction(t *testing.T) {
	e := newActEnv(t, "sha256:"+strings.Repeat("ab", 32))
	var asked []string
	var answer, gate error
	applied := true
	// Re-register with a Sync: newActEnv has none.
	e.reg = actions.New(mustAudit(t, e), nil, actions.WithClock(e.clk.Now))
	Register(e.reg, Deps{Registry: e.fixture.reg, CAFingerprint: "x",
		Sync: func(_ context.Context, name string) (SyncResult, error) {
			asked = append(asked, name)
			return SyncResult{Applied: applied}, answer
		}, Gate: func() error { return gate }})
	a, _ := e.fixture.reg.Add(ctx, "web-1", 0, false)
	if _, err := e.fixture.reg.Enroll(ctx, a.Token, csr(t), "x"); err != nil {
		t.Fatal(err)
	}
	w := actions.TokenActor("t", actions.RoleAdmin, actions.ScopeWrite)
	if _, err := e.run(actions.TokenActor("t", actions.RoleAdmin, actions.ScopeRead), "servers.sync", `{"name":"web-1"}`); err == nil || len(asked) != 0 {
		t.Fatalf("a read token ran the sync: %v", err)
	}
	out, err := e.run(w, "servers.sync", `{"name":"WEB-1"}`)
	if err != nil || !out.(SyncOut).Synced || out.(SyncOut).Name != "web-1" || len(asked) != 1 || asked[0] != "web-1" {
		t.Fatalf("%+v %v %v", out, err, asked)
	}
	for _, c := range []struct {
		err  error
		want string
	}{{ErrSyncOffline, "not connected"}, {ErrSyncRunning, "already running"}} {
		answer = c.err
		_, err := e.run(w, "servers.sync", `{"name":"web-1"}`)
		var ue *actions.UserError
		if !errors.As(err, &ue) || ue.Kind != actions.ErrConflict || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%v: %v", c.err, err)
		}
	}
	// R-8: a check that failed answers with its reason, never a server error.
	answer = errors.New("asking the server for its facts: the session closed")
	out, err = e.run(w, "servers.sync", `{"name":"web-1"}`)
	if o, _ := out.(SyncOut); err != nil || o.Synced || o.Applied || o.Name != "web-1" || !strings.Contains(o.Reason, "session closed") {
		t.Fatalf("a failed check: %+v %v", out, err)
	}
	answer = nil
	// Y-4: "synced" only when the routes were applied.
	applied = false
	out, err = e.run(w, "servers.sync", `{"name":"web-1"}`)
	if err != nil || out.(SyncOut).Synced || out.(SyncOut).Applied {
		t.Fatalf("a check that applied nothing reads as settled: %+v %v", out, err)
	}
	applied = true
	// Y-2: no check during an update trial.
	gate = errors.New("an update trial is running")
	n := len(asked)
	if _, err := e.run(w, "servers.sync", `{"name":"web-1"}`); err == nil || len(asked) != n || !strings.Contains(err.Error(), "trial") {
		t.Fatalf("a check ran during a trial: %v", err)
	}
	gate = nil
	if _, err := e.run(w, "servers.sync", `{"name":"nope"}`); err == nil {
		t.Fatal("an unknown server")
	}
	// Without a sync (agent listener off): unavailable, not a panic.
	e.reg = actions.New(mustAudit(t, e), nil, actions.WithClock(e.clk.Now))
	Register(e.reg, Deps{Registry: e.fixture.reg})
	if _, err := e.run(w, "servers.sync", `{"name":"web-1"}`); err == nil || !strings.Contains(err.Error(), "--agent-listen") {
		t.Fatalf("%v", err)
	}
}

func mustAudit(t *testing.T, e *actEnv) *audit.Logger {
	t.Helper()
	al, err := audit.New(e.st, nil, audit.WithClock(e.clk.Now))
	if err != nil {
		t.Fatal(err)
	}
	return al
}

func TestServersListHasLocalRowAndGetShowsFacts(t *testing.T) {
	e := newActEnv(t, "sha256:"+strings.Repeat("ab", 32))
	a, _ := e.fixture.reg.Add(ctx, "web-1", 0, false)
	en, _ := e.fixture.reg.Enroll(ctx, a.Token, csr(t), "203.0.113.9")
	e.sessions = []Session{{Name: "web-1", Serial: en.Cert.Serial, Since: e.clk.Now(), AgentVersion: "1.2"}}
	if err := e.fixture.reg.RecordInfo(ctx, "web-1", `{"caps":["proxy/1"],"docker":{"engine":"27.0"},"docker_root_free_bytes":12345,"proxy_state":{"saved":true}}`); err != nil {
		t.Fatal(err)
	}
	tok := actions.TokenActor("t", actions.RoleAdmin, actions.ScopeRead)
	out, err := e.run(tok, "servers.list", `{}`)
	if err != nil {
		t.Fatal(err)
	}
	l := out.(ListOut)
	if len(l.Servers) != 2 || l.Servers[0].Kind != "local" || l.Servers[0].Name != "local" || l.Servers[0].Status != "connected" {
		t.Fatalf("the first row is not this server: %+v", l.Servers)
	}
	if r := l.Servers[1]; r.Kind != "remote" || r.Status != "syncing" || r.DockerVersion != "27.0" || r.DockerRootFreeBytes != 12345 || len(r.Caps) != 1 {
		t.Fatalf("remote row: %+v", r)
	}
	g, err := e.run(tok, "servers.get", `{"name":"WEB-1"}`)
	if err != nil {
		t.Fatal(err)
	}
	if o := g.(GetOut); o.Name != "web-1" || o.ProxyState != "saved" || o.Apps == nil {
		t.Fatalf("%+v", o)
	}
	if g, err = e.run(tok, "servers.get", `{"name":"local"}`); err != nil || g.(GetOut).Kind != "local" {
		t.Fatalf("local: %+v %v", g, err)
	}
	if _, err := e.run(tok, "servers.get", `{"name":"nobody"}`); !errors.Is(err, actions.ErrNotFound) {
		t.Fatalf("unknown: %v", err)
	}
	e.sessions = nil
	out, _ = e.run(tok, "servers.list", `{}`)
	if s := out.(ListOut).Servers[1].Status; s != "offline" {
		t.Fatalf("status %s", s)
	}
}

// R-2: a server's status uses only the sync of its CURRENT session (its Seq); an older session's
// finished sync never makes a new one "connected", and a failed check is sync_failed with its reason.
func TestServerStatusUsesTheCurrentSessionsSync(t *testing.T) {
	e := newActEnv(t, "sha256:"+strings.Repeat("ab", 32))
	a, _ := e.fixture.reg.Add(ctx, "web-1", 0, false)
	en, _ := e.fixture.reg.Enroll(ctx, a.Token, csr(t), "203.0.113.9")
	e.sessions = []Session{{Name: "web-1", Serial: en.Cert.Serial, Since: e.clk.Now(), Seq: 2}}
	status := map[uint64]Live{1: {Synced: true}} // session 1 synced earlier; session 2 has no status yet
	e.reg = actions.New(mustAudit(t, e), nil, actions.WithClock(e.clk.Now))
	Register(e.reg, Deps{Registry: e.fixture.reg, Sessions: func() []Session { return e.sessions },
		Live: func(_ string, seq uint64) (Live, bool) { l, ok := status[seq]; return l, ok }})
	tok := actions.TokenActor("t", actions.RoleAdmin, actions.ScopeRead)
	row := func() ServerOut {
		t.Helper()
		out, err := e.run(tok, "servers.list", `{}`)
		if err != nil {
			t.Fatal(err)
		}
		return out.(ListOut).Servers[1]
	}
	if r := row(); r.Status != "syncing" {
		t.Fatalf("an older session's sync counted: %+v", r)
	}
	status[2] = Live{Failed: true, Err: "asking the server for its facts: timed out"}
	if r := row(); r.Status != "sync_failed" || !strings.Contains(r.Attention, "timed out") {
		t.Fatalf("a failed check: %+v", r)
	}
	status[2] = Live{Synced: true}
	if r := row(); r.Status != "connected" || r.Attention != "" {
		t.Fatalf("a finished check: %+v", r)
	}
}

// A session that synced stays connected when a later Check now fails: deploys still run, so the
// row says so and carries the reason in attention; a session that never synced is sync_failed.
func TestSyncedSessionStaysConnectedAfterAFailedCheck(t *testing.T) {
	e := newActEnv(t, "sha256:"+strings.Repeat("ab", 32))
	a, _ := e.fixture.reg.Add(ctx, "web-1", 0, false)
	en, _ := e.fixture.reg.Enroll(ctx, a.Token, csr(t), "203.0.113.9")
	e.sessions = []Session{{Name: "web-1", Serial: en.Cert.Serial, Since: e.clk.Now(), Seq: 3, Synced: true}}
	failed := Live{Failed: true, Err: "asking the server for its facts: timed out"}
	e.reg = actions.New(mustAudit(t, e), nil, actions.WithClock(e.clk.Now))
	Register(e.reg, Deps{Registry: e.fixture.reg, Sessions: func() []Session { return e.sessions },
		Live: func(string, uint64) (Live, bool) { return failed, true }})
	tok := actions.TokenActor("t", actions.RoleAdmin, actions.ScopeRead)
	out, err := e.run(tok, "servers.list", `{}`)
	if err != nil {
		t.Fatal(err)
	}
	if r := out.(ListOut).Servers[1]; r.Status != "connected" || !strings.Contains(r.Attention, "the last check did not finish: asking the server") {
		t.Fatalf("synced, then a failed check: %+v", r)
	}
	e.sessions[0].Synced = false
	out, _ = e.run(tok, "servers.list", `{}`)
	if r := out.(ListOut).Servers[1]; r.Status != "sync_failed" {
		t.Fatalf("never synced: %+v", r)
	}
}

func TestRevokeSaysWhatItsTunnelStillDoes(t *testing.T) {
	e := newActEnv(t, "sha256:"+strings.Repeat("ab", 32))
	al, err := audit.New(e.st, nil, audit.WithClock(e.clk.Now))
	if err != nil {
		t.Fatal(err)
	}
	e.reg = actions.New(al, nil, actions.WithClock(e.clk.Now))
	var asked string
	Register(e.reg, Deps{Registry: e.fixture.reg, Tunnel: func(_ context.Context, name string) string {
		asked = name
		return "the tunnel is still there"
	}})
	_, _ = e.fixture.reg.Add(ctx, "web-9", 0, false)
	out, err := e.run(e.fresh(), "servers.revoke", `{"name":"web-9"}`)
	if err != nil || asked != "web-9" || out.(RevokeOut).Tunnel != "the tunnel is still there" {
		t.Errorf("%v %q %+v", err, asked, out)
	}
}

// The clean-up of a revoked server's records never revokes: the name may have a new server.
func TestDNSOnlyNeverRevokes(t *testing.T) {
	e := newActEnv(t, "sha256:"+strings.Repeat("ab", 32))
	al, err := audit.New(e.st, nil, audit.WithClock(e.clk.Now))
	if err != nil {
		t.Fatal(err)
	}
	r := actions.New(al, nil, actions.WithClock(e.clk.Now))
	var asked []string
	Register(r, Deps{Registry: e.fixture.reg, Now: e.clk.Now, CAFingerprint: "x", Records: func(_ context.Context, name string, del bool) ([]string, string, error) {
		asked = append(asked, name)
		return []string{"A shop.example.com 93.184.216.34"}, "The records were deleted.", nil
	}})
	cleanUp := func() error {
		_, err := r.Invoke(ctx, e.fresh(), "servers.revoke", []byte(`{"name":"web-1","delete_dns":true,"dns_only":true}`), actions.Options{})
		return err
	}
	if _, err := e.fixture.reg.Add(ctx, "web-1", 0, false); err != nil {
		t.Fatal(err)
	}
	if _, err := e.fixture.reg.Revoke(ctx, "web-1"); err != nil {
		t.Fatal(err)
	}
	if err := cleanUp(); err != nil || len(asked) != 1 {
		t.Fatal(err, asked)
	}
	// Somebody adds the name again and enrolls it, while the old page is still open.
	a, err := e.fixture.reg.Add(ctx, "web-1", 0, false)
	if err != nil {
		t.Fatal(err)
	}
	refused := func(state string) {
		t.Helper()
		var ue *actions.UserError
		if err := cleanUp(); !errors.As(err, &ue) || ue.Code != "not_revoked" || len(asked) != 1 {
			t.Fatal(state, err, asked)
		}
		rows, err := e.fixture.reg.List(ctx)
		if err != nil || len(rows) != 1 || rows[0].State != state {
			t.Fatalf("%+v %v", rows, err)
		}
	}
	refused(StatePending)
	if _, err := e.fixture.reg.Enroll(ctx, a.Token, csr(t), "x"); err != nil {
		t.Fatal(err)
	}
	refused(StateEnrolled)
}

// Plan 0041: a revoke lists the DNS records that point at the server, deletes them when asked,
// and is a revoke whatever happens to them.
func TestServersRevokeAndItsDNSRecords(t *testing.T) {
	e := newActEnv(t, "sha256:"+strings.Repeat("ab", 32))
	e.fixture.reg.Add(ctx, "web-1", 0, false)
	var asked []bool
	var fail error
	al, err := audit.New(e.st, nil, audit.WithClock(e.clk.Now))
	if err != nil {
		t.Fatal(err)
	}
	r := actions.New(al, nil, actions.WithClock(e.clk.Now))
	Register(r, Deps{Registry: e.fixture.reg, Now: e.clk.Now, CAFingerprint: "x", Records: func(_ context.Context, name string, del bool) ([]string, string, error) {
		asked = append(asked, del)
		return []string{"A shop.example.com 93.184.216.34"}, "The records were deleted.", fail
	}})
	res, err := r.Invoke(ctx, e.fresh(), "servers.revoke", []byte(`{"name":"web-1","delete_dns":true}`), actions.Options{})
	if o, _ := res.Out.(RevokeOut); err != nil || len(o.DNSRecords) != 1 || o.DNSNotice == "" || len(asked) != 1 || !asked[0] {
		t.Fatalf("%+v %v %v", res.Out, asked, err)
	}
	stale := actions.UserSessionActor("1", "s1", actions.RoleAdmin, actions.ScopeAdmin, e.clk.Now().Add(-time.Minute))
	_, err = r.Invoke(ctx, stale, "servers.revoke", []byte(`{"name":"web-1","delete_dns":true}`), actions.Options{})
	var de *actions.DeniedError
	if !errors.As(err, &de) || de.Code != "mfa_required" || len(asked) != 1 {
		t.Fatal("delete_dns without a fresh second factor:", err, asked)
	}
	fail = errors.New("the database is busy")
	res, err = r.Invoke(ctx, e.fresh(), "servers.revoke", []byte(`{"name":"web-1"}`), actions.Options{})
	if o, _ := res.Out.(RevokeOut); err != nil || !strings.Contains(o.DNSNotice, "could not be handled") || asked[1] {
		t.Fatalf("%+v %v %v", res.Out, asked, err)
	}
}
