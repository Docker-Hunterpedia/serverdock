package deploy

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/netip"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/agent"
	"github.com/Docker-Hunterpedia/serverdock/internal/agent/proxy"
	"github.com/Docker-Hunterpedia/serverdock/internal/agentops"
	"github.com/Docker-Hunterpedia/serverdock/internal/domainstore"
	"github.com/Docker-Hunterpedia/serverdock/internal/edgepolicy"
	"github.com/Docker-Hunterpedia/serverdock/internal/guardops"
)

// guardBox is a server's real guard handlers, with the order of what reaches it.
type guardBox struct {
	ops     map[string]agent.Handler
	applier *proxy.Applier

	mu   sync.Mutex
	log  []string
	fail map[int64]error // guard_put of this service fails
}

func newGuardBox(t *testing.T) *guardBox {
	a := proxy.NewApplier(proxy.Config{DataDir: t.TempDir()})
	return &guardBox{applier: a, ops: guardops.New(t.TempDir(), a, nil).Handlers(), fail: map[int64]error{}}
}

func (b *guardBox) note(s string) { b.mu.Lock(); b.log = append(b.log, s); b.mu.Unlock() }

func (b *guardBox) take() []string {
	b.mu.Lock()
	defer b.mu.Unlock()
	out := b.log
	b.log = nil
	return out
}

func (b *guardBox) handler(op string) agent.Handler {
	return func(ctx context.Context, raw json.RawMessage, out *agent.Out) (any, error) {
		if op != agent.OpGuardPut {
			b.note("read")
			return b.ops[op](ctx, raw, out)
		}
		var a edgepolicy.PutArgs
		if err := json.Unmarshal(raw, &a); err != nil {
			return nil, err
		}
		verb := "put"
		if a.Policy == nil {
			verb = "remove"
		}
		b.note(fmt.Sprintf("%s %d v%d", verb, a.Service, a.Version))
		b.mu.Lock()
		err := b.fail[a.Service]
		b.mu.Unlock()
		if err != nil {
			return nil, err
		}
		return b.ops[op](ctx, raw, out)
	}
}

// guardPx is this server's proxy client with a guard behind it.
type guardPx struct {
	*fakeDomProxy
	*guardBox
	missing bool   // the agent serves no guard op
	onPut   func() // called when a policy is put
}

func (p *guardPx) ProxyApplyArgs(ctx context.Context, a agentops.ApplyArgs) (agentops.ApplyResult, error) {
	p.note("apply")
	return p.fakeDomProxy.ProxyApplyArgs(ctx, a)
}

func (p *guardPx) GuardCall(ctx context.Context, op string, args, dst any) error {
	if p.missing {
		return &agent.OpError{Code: agent.CodeInvalid, Msg: `unknown op "` + op + `"`}
	}
	if op == agent.OpGuardPut && p.onPut != nil {
		p.onPut()
	}
	raw, err := json.Marshal(args)
	if err != nil {
		return err
	}
	res, err := p.handler(op)(ctx, raw, nil)
	if err != nil {
		return err
	}
	b, err := json.Marshal(res)
	if err != nil {
		return err
	}
	return agent.DecodeArgs(b, dst)
}

type guardRig struct {
	*domRig
	px *guardPx
}

func newGuardRig(t *testing.T) *guardRig {
	g := newSiteRig(t)
	px := &guardPx{fakeDomProxy: g.domRig().px, guardBox: newGuardBox(t)}
	g.routes.px, g.routes.dom.px = px, px
	return &guardRig{domRig: g, px: px}
}

func (g *domRig) domRig() *domRig { return g }

func (g *guardRig) send() []string {
	g.t.Helper()
	g.px.take()
	if err := g.routes.Refresh(context.Background()); err != nil {
		g.t.Fatal(err)
	}
	return g.px.take()
}

// guarded is the guard and closed of the public port and of a domain in the last request.
func (g *guardRig) guarded() (int64, bool) {
	g.t.Helper()
	a := g.lastArgs()
	for _, d := range a.Domains {
		if d.Host == "app.example.org" {
			if len(a.Routes) != 1 || a.Routes[0].Guard != d.Guard || a.Routes[0].Closed != d.Closed {
				g.t.Errorf("the port and the domain differ: %+v %+v", a.Routes, d)
			}
			return d.Guard, d.Closed
		}
	}
	g.t.Fatal("no domain")
	return 0, false
}

const protect = `INSERT INTO app_guard(service_id, request_id, created_at, updated_at) VALUES (?, 'separate', 1, 1)`

func want(t *testing.T, got []string, exact ...string) {
	t.Helper()
	if !slices.Equal(got, exact) {
		t.Errorf("got %q, want %q", got, exact)
	}
}

// The order: a new policy before the route, the one that lifts a restriction after it, a
// removal after it, and nothing twice.
func TestGuardOrderAndRoutes(t *testing.T) {
	g := newGuardRig(t)
	svc := fmt.Sprint(g.svc)
	g.routes.ForgetApplied(context.Background())
	// Nothing protected: policy 0 is there all the same, with the log size and no rule.
	want(t, g.send(), "read", "put 0 v1", "apply")
	if got := g.px.applier.Policies(); len(got) != 1 || got[0].Service != 0 {
		t.Fatalf("%v", got)
	}
	if n, _ := g.guarded(); n != 0 {
		t.Error("guarded without a row")
	}

	mustExec(t, g.st, protect, g.svc)
	want(t, g.send(), "put "+svc+" v1", "apply")
	if n, closed := g.guarded(); n != g.svc || closed {
		t.Error(n, closed)
	}
	if s, ok := g.routes.GuardState(g.svc); !ok || s.Confirmed != 1 || s.Reason != "" || s.At.IsZero() {
		t.Errorf("%+v", s)
	}
	want(t, g.send()) // nothing changed: nothing is sent

	// Tighter: the policy first, then the route that says closed.
	mustExec(t, g.st, `UPDATE app_guard SET cloudflare_only = 1, version = 2 WHERE service_id = ?`, g.svc)
	want(t, g.send(), "put "+svc+" v2", "apply")
	if _, closed := g.guarded(); !closed {
		t.Error("not closed")
	}
	// Loosened, with the lower version of a restored database: the route first.
	mustExec(t, g.st, `UPDATE app_guard SET cloudflare_only = 0, version = 1 WHERE service_id = ?`, g.svc)
	want(t, g.send(), "apply", "put "+svc+" v1")
	// The same after a restart of the hub, which learns it from the agent.
	mustExec(t, g.st, `UPDATE app_guard SET cloudflare_only = 1, version = 2 WHERE service_id = ?`, g.svc)
	g.send()
	mustExec(t, g.st, `UPDATE app_guard SET cloudflare_only = 0, version = 3 WHERE service_id = ?`, g.svc)
	g.routes.ForgetApplied(context.Background())
	want(t, g.send(), "read", "apply", "put "+svc+" v3")

	// Removed: the route first.
	mustExec(t, g.st, `DELETE FROM app_guard WHERE service_id = ?`, g.svc)
	want(t, g.send(), "apply", "remove "+svc+" v0")
	if _, ok := g.routes.GuardState(g.svc); ok {
		t.Error("a state for an app without protection")
	}
}

// One failed guard_put is recorded, never stops the routes and is tried again. A policy the
// database does not know (a restore) goes at a full send.
func TestGuardFailureAndLeftovers(t *testing.T) {
	g := newGuardRig(t)
	mustExec(t, g.st, protect, g.svc)
	mustExec(t, g.st, protect, g.svc2)
	if err := g.px.applier.SetPolicy(999, &edgepolicy.Policy{Version: 5, RequestID: edgepolicy.RequestIDSeparate}); err != nil {
		t.Fatal(err)
	}
	g.px.fail[g.svc] = &agent.OpError{Code: agent.CodeConflict, Msg: "no room"}
	g.routes.ForgetApplied(context.Background())
	got := g.send()
	want(t, got, "read", "put 0 v1", fmt.Sprintf("put %d v1", g.svc), fmt.Sprintf("put %d v1", g.svc2), "apply", "remove 999 v0")
	if s, _ := g.routes.GuardState(g.svc); s.Confirmed != 0 || !strings.Contains(s.Reason, "no room") {
		t.Errorf("%+v", s)
	}
	if s, _ := g.routes.GuardState(g.svc2); s.Confirmed != 1 {
		t.Errorf("%+v", s)
	}
	if _, ok := g.routes.GuardState(999); ok {
		t.Error("a state about an app that is not this server's")
	}
	delete(g.px.fail, g.svc)
	want(t, g.send(), fmt.Sprintf("put %d v1", g.svc))
	if s, _ := g.routes.GuardState(g.svc); s.Confirmed != 1 || s.Reason != "" {
		t.Errorf("%+v", s)
	}
	// Docker came back: everything is read again, and what differs is sent.
	g.px.take()
	if err := g.routes.Load(context.Background(), g.routes.state.snapshot(), false, nil); err != nil {
		t.Fatal(err)
	}
	if got := g.px.take(); len(got) == 0 || got[0] != "read" || slices.ContainsFunc(got, func(c string) bool { return strings.HasPrefix(c, "put") }) {
		t.Errorf("%q", got)
	}
}

func TestGuardOnAnAgentThatCannotProtect(t *testing.T) {
	g := newGuardRig(t)
	g.px.missing = true
	mustExec(t, g.st, protect, g.svc)
	mustExec(t, g.st, `UPDATE app_guard SET cloudflare_only = 1 WHERE service_id = ?`, g.svc)
	g.routes.ForgetApplied(context.Background())
	g.send()
	a := g.lastArgs()
	if a.Routes[0].Guard != 0 || a.Routes[0].Closed || a.Routes[0].Page != agentops.PageNotRunning || a.Routes[0].Upstream != "" {
		t.Errorf("%+v", a.Routes)
	}
	for _, d := range a.Domains {
		if d.Guard != 0 || d.Closed || d.Page != agentops.PageNotRunning {
			t.Errorf("%+v", d)
		}
	}
	if s, _ := g.routes.GuardState(g.svc); !s.Unsupported || !s.Closed || !strings.Contains(s.Reason, "closed there") {
		t.Errorf("%+v", s)
	}
	// The agent is updated.
	g.px.missing = false
	g.send()
	if n, closed := g.guarded(); n != g.svc || !closed {
		t.Errorf("%d %v", n, closed)
	}
}

func TestLoadGuards(t *testing.T) {
	g := newGuardRig(t)
	ctx, now := context.Background(), time.Unix(1000, 0)
	load := func() guardSet {
		t.Helper()
		s, err := loadGuards(ctx, g.st.R, "", g.routes.ProjectPool, now)
		if err != nil {
			t.Fatal(err)
		}
		return s
	}
	rule := func(id any, name, action, match string, until any) {
		mustExec(t, g.st, `INSERT INTO guard_rules(service_id, name, action, match_json, until, created_at, updated_at) VALUES (?, ?, ?, ?, ?, 1, 1)`, id, name, action, match, until)
	}
	mustExec(t, g.st, `INSERT INTO app_guard(service_id, request_id, log_mode, visitor_per_min, visitor_burst, probes, bans, headers_json, proxy_header, proxy_cidrs_json, created_at, updated_at)
		VALUES (?, 'replace', 'errors', 600, 100, 'watch', 'on', '{"nosniff":true,"referrer":"","frame":"","permissions":"","hsts_days":0}', 'X-Real-IP', '["203.0.113.0/24"]', 1, 1)`, g.svc)
	rule(nil, "all", "block", `{"countries":["DE"]}`, nil)
	rule(g.svc2, "office", "only", `{"cidrs":["192.0.2.0/24"]}`, nil)
	rule(g.svc2, "old", "block", `{"paths":["/x"]}`, 999)

	s := load()
	p := s.apps[g.svc].policy
	if p == nil || p.RequestID != "replace" || p.Log.Mode != "errors" || p.VisitorPerMin != 600 || p.Probes.Mode != "watch" || p.Bans.Mode != "on" ||
		len(p.Excluded) != 3 || !p.Headers.NoSniff || p.Proxy.Header != "X-Real-IP" || s.apps[g.svc].closed {
		t.Fatalf("%+v %+v", s.apps[g.svc], p)
	}
	if a := s.apps[g.svc2]; a.policy == nil || !a.closed || len(a.policy.Rules) != 1 || len(s.all.Rules) != 1 || s.all.LogMB != 200 {
		t.Fatalf("%+v %+v", a, s.all)
	}
	// `shield off` keeps what only watches the log and the way in, and refuses nobody.
	mustExec(t, g.st, `UPDATE app_guard SET enabled = 0, cloudflare_only = 1 WHERE service_id = ?`, g.svc)
	mustExec(t, g.st, `INSERT INTO app_guard(service_id, enabled, created_at, updated_at) VALUES (?, 0, 1, 1)`, g.svc2)
	s = load()
	if p := s.apps[g.svc].policy; p.CloudflareOnly || p.Probes != nil || p.VisitorPerMin != 0 || p.Log == nil || p.Proxy == nil || s.apps[g.svc].closed {
		t.Errorf("%+v", p)
	}
	if _, ok := s.apps[g.svc2]; ok {
		t.Error("an app with its protection off and no settings has a guard")
	}
	// A proxy inside the container networks is not used.
	mustExec(t, g.st, `UPDATE app_guard SET proxy_cidrs_json = '["10.250.3.0/24"]' WHERE service_id = ?`, g.svc)
	if a := load().apps[g.svc]; a.policy == nil || a.policy.Proxy != nil || !strings.Contains(a.warning, "overlaps") {
		t.Errorf("%+v", a)
	}
	// Nor one in a project's network, or in the pool new ones come from.
	mustExec(t, g.st, `UPDATE projects SET subnet = '172.30.1.0/25' WHERE id = (SELECT project_id FROM services WHERE id = ?)`, g.svc)
	g.routes.ProjectPool = netip.MustParsePrefix("192.168.200.0/24")
	for cidr, refused := range map[string]bool{"172.30.1.0/24": true, "192.168.200.8/29": true, "172.30.2.0/24": false} {
		mustExec(t, g.st, `UPDATE app_guard SET proxy_cidrs_json = ? WHERE service_id = ?`, `["`+cidr+`"]`, g.svc)
		if a := load().apps[g.svc]; (a.policy.Proxy == nil) != refused {
			t.Error(cidr, a.problem)
		}
	}
	// Unreadable conditions never open an app: it is closed, and no policy takes the old one's place.
	mustExec(t, g.st, `UPDATE app_guard SET enabled = 1 WHERE service_id = ?`, g.svc2)
	mustExec(t, g.st, `UPDATE guard_rules SET match_json = '{"nope":1}' WHERE name = 'office'`)
	if a := load().apps[g.svc2]; a.policy != nil || !a.closed || a.problem == "" {
		t.Errorf("%+v", a)
	}
	mustExec(t, g.st, `UPDATE guard_rules SET match_json = '{"nope":1}' WHERE name = 'all'`)
	if load().all != nil {
		t.Error("the rules for all apps were sent with one missing")
	}
}

func TestNewAppsGetARequestID(t *testing.T) {
	g := newGuardRig(t)
	tx, err := g.st.W.BeginTx(context.Background(), nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := newAppGuard(context.Background(), tx, g.svc, time.Unix(5, 0)); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	s, err := loadGuards(context.Background(), g.st.R, "", netip.Prefix{}, time.Now())
	if err != nil || s.apps[g.svc].policy.RequestID != edgepolicy.RequestIDSeparate || s.apps[g.svc].closed {
		t.Errorf("%+v %v", s.apps, err)
	}
}

// An enrolled server, over the real protocol: with guard/1 the policy goes before the
// routes; without it no field of the guard is sent and a restricted app is closed.
func TestGuardOnAnEnrolledServer(t *testing.T) {
	for _, capable := range []bool{true, false} {
		t.Run(fmt.Sprint(capable), func(t *testing.T) {
			g := newSyncRig(t)
			svc := g.service(t, "web1", "shop", "api")
			mustExec(t, g.DB, `INSERT INTO domains(service_id, name, kind, created_at) VALUES (?, 'shop.example.org', 'app', 'x')`, svc)
			mustExec(t, g.DB, protect, svc)
			mustExec(t, g.DB, `UPDATE app_guard SET cloudflare_only = 1 WHERE service_id = ?`, svc)
			box := newGuardBox(t)
			g.box.caps = []string{agent.CapDeploy, agent.CapProxy}
			if capable {
				g.box.caps = append(g.box.caps, agent.CapGuard)
				g.box.extra = map[string]agent.Handler{agent.OpGuardPut: box.handler(agent.OpGuardPut), agent.OpGuardRead: box.handler(agent.OpGuardRead)}
			}
			g.box.list = []fakeCtr{{id: ctrID(1), svc: svc, dep: 1, att: 1, state: "running"}}
			g.ss.cfg.Domains = domainstore.New(g.DB, nil) // before the first sync builds the server's routes
			g.ss.cfg.PanelHosts = func() []string { return nil }
			g.start(t, "web1")
			g.box.mu.Lock()
			last := g.box.applies[len(g.box.applies)-1]
			g.box.mu.Unlock()
			if len(last.Domains) != 1 {
				t.Fatalf("%+v", last)
			}
			d := last.Domains[0]
			st, _ := g.ss.Routes("web1").GuardState(svc)
			if capable {
				want(t, box.take(), "read", "put 0 v1", fmt.Sprintf("put %d v1", svc))
				if d.Guard != svc || !d.Closed || st.Confirmed != 1 {
					t.Errorf("%+v %+v", d, st)
				}
				return
			}
			if d.Guard != 0 || d.Closed || d.Page != agentops.PageNotRunning || !st.Unsupported {
				t.Errorf("%+v %+v", d, st)
			}
		})
	}
}

// A policy the agent took is not "confirmed" while the route that names it was refused.
func TestNothingIsConfirmedWhileTheRouteIsRefused(t *testing.T) {
	g := newGuardRig(t)
	ctx := context.Background()
	confirmed := func(v int64) {
		t.Helper()
		if s, _ := g.routes.GuardState(g.svc); s.Confirmed != v || (s.Reason == "") != (v != 0) {
			t.Errorf("want %d: %+v", v, s)
		}
	}
	mustExec(t, g.st, protect, g.svc)
	g.px.failWith = errors.New("refused")
	if err := g.routes.Refresh(ctx); err == nil {
		t.Fatal("applied")
	}
	confirmed(0)
	g.px.failWith = nil
	g.px.take()
	got := g.send()
	for _, c := range got {
		if strings.HasPrefix(c, fmt.Sprintf("put %d ", g.svc)) {
			t.Errorf("sent again: %q", got)
		}
	}
	confirmed(1)
	// The list landed but its configuration did not: the same until a load works.
	g.px.configErr = func(agentops.ApplyArgs) string { return "no certificate" }
	mustExec(t, g.st, `UPDATE app_guard SET cloudflare_only = 1, version = 2 WHERE service_id = ?`, g.svc)
	g.send()
	confirmed(0)
	g.send() // nothing to send: still so
	confirmed(0)
	g.px.configErr = nil
	mustExec(t, g.st, `UPDATE app_guard SET cloudflare_only = 0, version = 3 WHERE service_id = ?`, g.svc)
	g.send()
	confirmed(3)
}

// After a restart of the hub, what the agent has saved is not sent again.
func TestEqualPoliciesAreNotSentAgain(t *testing.T) {
	g := newGuardRig(t)
	ctx := context.Background()
	mustExec(t, g.st, protect, g.svc)
	mustExec(t, g.st, `UPDATE app_guard SET log_mode = 'errors', headers_json = '{"nosniff":true,"referrer":"","frame":"","permissions":"","hsts_days":0}' WHERE service_id = ?`, g.svc)
	g.send()
	g.routes.ForgetApplied(ctx)
	g.routes.guardState = nil // a new hub
	want(t, g.send(), "read", "apply")
	if s, _ := g.routes.GuardState(g.svc); s.Confirmed != 1 || s.Reason != "" || s.At.IsZero() {
		t.Errorf("%+v", s)
	}
	// An agent that names no hash is sent everything.
	old := g.px.ops[agent.OpGuardRead]
	g.px.ops[agent.OpGuardRead] = func(ctx context.Context, raw json.RawMessage, out *agent.Out) (any, error) {
		res, err := old(ctx, raw, out)
		r := res.(edgepolicy.ReadResult)
		for i := range r.Policies {
			r.Policies[i].Hash = ""
		}
		return r, err
	}
	g.routes.ForgetApplied(ctx)
	want(t, g.send(), "read", "put 0 v1", fmt.Sprintf("put %d v1", g.svc), "apply")
}

// The rules for all apps (policy 0) have a state of their own, and what goes wrong with them
// is logged.
func TestTheRulesForAllAppsHaveAState(t *testing.T) {
	g := newGuardRig(t)
	var log bytes.Buffer
	g.routes.log = slog.New(slog.NewTextHandler(&log, nil))
	g.routes.ForgetApplied(context.Background())
	g.px.fail[0] = &agent.OpError{Code: agent.CodeConflict, Msg: "no room"}
	g.send()
	if s, _ := g.routes.GuardState(0); s.Confirmed != 0 || !strings.Contains(s.Reason, "no room") {
		t.Errorf("%+v", s)
	}
	delete(g.px.fail, 0)
	g.send()
	if s, ok := g.routes.GuardState(0); !ok || s.Confirmed != 1 || s.Reason != "" {
		t.Errorf("%+v", s)
	}
	// The agent went back to a version without protection, and forward again.
	for _, missing := range []bool{true, false} {
		g.px.missing = missing
		g.routes.ForgetApplied(context.Background())
		g.send()
		if s, _ := g.routes.GuardState(0); s.Unsupported != missing || (s.Confirmed == 1) == missing || (s.Reason == "") == missing {
			t.Errorf("missing %v: %+v", missing, s)
		}
	}
	// A stored rule that cannot be read: the last policy stays, and it says why.
	mustExec(t, g.st, `INSERT INTO guard_rules(name, action, match_json, created_at, updated_at) VALUES ('all', 'block', '{"nope":1}', 1, 1)`)
	log.Reset()
	want(t, g.send())
	if s, _ := g.routes.GuardState(0); !strings.Contains(s.Reason, "cannot be read") || !strings.Contains(log.String(), "rules for all apps") {
		t.Errorf("%+v %s", s, log.String())
	}
}

// A setting left out stays said after the policy is confirmed, and never stands in for a rule
// that cannot be read.
func TestAWarningIsNotAProblem(t *testing.T) {
	g := newGuardRig(t)
	mustExec(t, g.st, protect, g.svc)
	mustExec(t, g.st, `UPDATE app_guard SET proxy_header = 'X-Real-IP', proxy_cidrs_json = '["10.250.3.0/24"]' WHERE service_id = ?`, g.svc)
	g.routes.ForgetApplied(context.Background())
	for range 2 { // sent, then skipped as equal
		g.send()
		if s, _ := g.routes.GuardState(g.svc); s.Confirmed != 1 || !strings.Contains(s.Reason, "not used") {
			t.Fatalf("%+v", s)
		}
	}
	mustExec(t, g.st, `INSERT INTO guard_rules(service_id, name, action, match_json, created_at, updated_at) VALUES (?, 'b', 'block', '{"nope":1}', 1, 1)`, g.svc)
	mustExec(t, g.st, `UPDATE app_guard SET version = 2 WHERE service_id = ?`, g.svc)
	for _, c := range g.send() {
		if strings.HasPrefix(c, fmt.Sprintf("put %d ", g.svc)) {
			t.Errorf("sent without its block rule: %s", c)
		}
	}
	if s, _ := g.routes.GuardState(g.svc); s.Confirmed != 1 || !strings.Contains(s.Reason, "cannot be read") {
		t.Errorf("%+v", s)
	}
}

// An end time on the only "only these" rule never opens the app to everyone.
func TestAnOnlyRuleThatEndsKeepsTheAppClosed(t *testing.T) {
	g := newGuardRig(t)
	only := `INSERT INTO guard_rules(service_id, name, action, match_json, until, created_at, updated_at) VALUES (?, ?, 'only', '{"cidrs":["192.0.2.0/24"]}', ?, 1, 1)`
	load := func() (guardApp, bool) {
		t.Helper()
		s, err := loadGuards(context.Background(), g.st.R, "", netip.Prefix{}, time.Unix(1000, 0))
		if err != nil {
			t.Fatal(err)
		}
		a, ok := s.apps[g.svc]
		return a, ok
	}
	for name, until := range map[string]int{"running": 2000, "ended": 500} {
		mustExec(t, g.st, `DELETE FROM guard_rules`)
		mustExec(t, g.st, only, g.svc, name, until)
		if a, ok := load(); !ok || !a.closed || a.policy != nil || !strings.Contains(a.problem, "end time") {
			t.Errorf("%s: %v %+v", name, ok, a)
		}
	}
	mustExec(t, g.st, `DELETE FROM guard_rules`)
	mustExec(t, g.st, only, g.svc, "lasting", nil)
	if a, _ := load(); a.problem != "" || a.policy == nil || !a.closed || len(a.policy.Rules) != 1 {
		t.Errorf("%+v", a)
	}
}

// A damaged file of an app that is gone is removed.
func TestADamagedFileOfAGoneAppIsRemoved(t *testing.T) {
	g := newGuardRig(t)
	read := g.px.ops[agent.OpGuardRead]
	g.px.ops[agent.OpGuardRead] = func(ctx context.Context, raw json.RawMessage, out *agent.Out) (any, error) {
		res, err := read(ctx, raw, out)
		r := res.(edgepolicy.ReadResult)
		r.Unreadable = []edgepolicy.Unreadable{{Service: -1, Reason: "x"}, {Service: 999, Reason: "x"}}
		return r, err
	}
	g.routes.ForgetApplied(context.Background())
	want(t, g.send(), "read", "put 0 v1", "apply", "remove 999 v0")
}
