package deploy

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/x509"
	"crypto/x509/pkix"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"math/big"
	"sort"
	"sync"
	"testing"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/actions"
	"github.com/Docker-Hunterpedia/serverdock/internal/agent"
	"github.com/Docker-Hunterpedia/serverdock/internal/agent/proxy"
	"github.com/Docker-Hunterpedia/serverdock/internal/agentops"
	"github.com/Docker-Hunterpedia/serverdock/internal/audit"
	"github.com/Docker-Hunterpedia/serverdock/internal/domaincheck"
	"github.com/Docker-Hunterpedia/serverdock/internal/domainstore"
	"github.com/Docker-Hunterpedia/serverdock/internal/jobs"
	"github.com/Docker-Hunterpedia/serverdock/internal/secretbox"
	"github.com/Docker-Hunterpedia/serverdock/internal/store"
)

// ---- a fake agent: the proxy_apply with domains, and the upload map with its stale marks ----

type fakeEntry struct {
	sha   string
	stale bool
}

// fakeAgentCerts models the agent's upload map the way uploads.go does: a put clears
// the stale mark, an apply marks every entry whose name its part does not list (and
// keeps an old mark), a drop removes. serving() is what a handshake would get.
type fakeAgentCerts struct {
	mu        sync.Mutex
	m         map[string]fakeEntry
	failDrop  bool
	failList  bool
	failPut   bool
	putRefuse bool // the put is refused by the agent (code invalid), not just unreachable
	puts      []string
	lists     int                        // CertList calls
	everServe map[string]map[string]bool // name -> sha -> served at some apply boundary
}

func newFakeCerts() *fakeAgentCerts {
	return &fakeAgentCerts{m: map[string]fakeEntry{}, everServe: map[string]map[string]bool{}}
}

func (f *fakeAgentCerts) CertPut(_ context.Context, host, chainPEM, keyPEM string) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.putRefuse {
		return "", &agent.OpError{Code: agent.CodeInvalid, Msg: "refused"}
	}
	if f.failPut {
		return "", errors.New("agent unreachable")
	}
	if _, ok := f.m[host]; !ok && len(f.m) >= proxy.MaxUploaded {
		return "", errors.New("too many uploaded certificates")
	}
	// The agent's answer is the SHA-256 of the leaf's DER.
	blk, _ := pem.Decode([]byte(chainPEM))
	if blk == nil {
		return "", errors.New("no certificate")
	}
	sum := sha256.Sum256(blk.Bytes)
	f.m[host] = fakeEntry{sha: hex.EncodeToString(sum[:])}
	f.puts = append(f.puts, host)
	return f.m[host].sha, nil
}

func (f *fakeAgentCerts) CertDrop(_ context.Context, host string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.failDrop {
		return errors.New("drop failed")
	}
	delete(f.m, host)
	return nil
}

func (f *fakeAgentCerts) CertList(context.Context) ([]agentops.CertListed, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.lists++
	if f.failList {
		return nil, errors.New("list failed")
	}
	var out []agentops.CertListed
	for h, e := range f.m {
		out = append(out, agentops.CertListed{Host: h, SHA256: e.sha, Stale: e.stale})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Host < out[j].Host })
	return out, nil
}

// applied is what a committed part does to the map.
func (f *fakeAgentCerts) applied(uploaded []string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	in := setOf(uploaded)
	for h, e := range f.m {
		if !in[h] {
			e.stale = true
			f.m[h] = e
		}
	}
}

func (f *fakeAgentCerts) serving(host string) (string, bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	e, ok := f.m[host]
	if !ok || e.stale {
		return "", false
	}
	return e.sha, true
}

func (f *fakeAgentCerts) has(host string) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	_, ok := f.m[host]
	return ok
}

// fakeDomProxy is the proxy client of the domain tests. It decides how many loads a
// call made with the agent's rule (a new port set or part, or a retry of something that
// failed), unless loadsFn says otherwise, and keeps every call.
type fakeDomProxy struct {
	fakeProxy
	certs *fakeAgentCerts
	st    *store.Store

	mu2        sync.Mutex
	args       []agentops.ApplyArgs
	lastPorts  string
	lastTLS    string
	loadsFn    func(a agentops.ApplyArgs, natural int) int
	configErr  func(a agentops.ApplyArgs) string
	enterHook  func(a agentops.ApplyArgs)
	probeWrite bool // try a write transaction inside every call (no write tx may be held across it)
	probeErr   error
	failWith   error
}

func (f *fakeDomProxy) ProxyApplyArgs(ctx context.Context, a agentops.ApplyArgs) (agentops.ApplyResult, error) {
	if err := ctx.Err(); err != nil {
		return agentops.ApplyResult{}, err
	}
	if f.probeWrite {
		pctx, cancel := context.WithTimeout(context.Background(), 400*time.Millisecond)
		err := f.st.WriteTx(pctx, func(tx *sql.Tx) error {
			_, e := tx.ExecContext(pctx, `INSERT OR REPLACE INTO meta(key, value) VALUES ('probe', 'x')`)
			return e
		})
		cancel()
		if err != nil {
			f.mu2.Lock()
			f.probeErr = err
			f.mu2.Unlock()
		}
	}
	if f.enterHook != nil {
		f.enterHook(a) // outside the lock: a test may block here
	}
	f.mu2.Lock()
	defer f.mu2.Unlock()
	if f.failWith != nil {
		return agentops.ApplyResult{}, f.failWith
	}
	ports := portsKey(a.Routes)
	part := domainPart{specs: a.Domains, panel: a.Panel, acme: a.ACME, uploaded: a.Uploaded}.tlsKey()
	natural := 0
	if ports != f.lastPorts || part != f.lastTLS || a.RetryFailed {
		natural = 1
	}
	f.lastPorts, f.lastTLS = ports, part
	loads := natural
	if f.loadsFn != nil {
		loads = f.loadsFn(a, natural)
	}
	f.args = append(f.args, a)
	ce := ""
	if f.configErr != nil {
		ce = f.configErr(a)
	}
	if ce == "" {
		f.certs.applied(a.Uploaded)
	}
	return agentops.ApplyResult{Applied: true, FailedPorts: []int{}, Loads: loads, ConfigError: ce}, nil
}

func (f *fakeDomProxy) calls() []agentops.ApplyArgs {
	f.mu2.Lock()
	defer f.mu2.Unlock()
	return append([]agentops.ApplyArgs(nil), f.args...)
}

// ---- the rig ----

type domRig struct {
	t        *testing.T
	st       *store.Store
	ds       *domainstore.Store
	routes   *Routes
	px       *fakeDomProxy
	certs    *fakeAgentCerts
	reg      *actions.Registry
	inv      *actions.SystemInvoker
	js       *jobs.Store
	jobsEQ   *recordingJobs
	now      time.Time
	nowMu    sync.Mutex
	status   map[string]agentops.HostCertStatus
	stMu     sync.Mutex
	svc      int64
	svc2     int64
	deploys  int
	chk      *switchableCheck
	resMu    sync.Mutex
	resolved []string // alert keys the actions asked to resolve at once (plan 0027, D12)
}

// switchableCheck is the rig's DomainChecker: a test sets what it does.
type switchableCheck struct {
	mu sync.Mutex
	fn func(ctx context.Context, in domaincheck.Input) (domaincheck.Result, error)
}

func (s *switchableCheck) set(fn func(ctx context.Context, in domaincheck.Input) (domaincheck.Result, error)) {
	s.mu.Lock()
	s.fn = fn
	s.mu.Unlock()
}

func (s *switchableCheck) Check(ctx context.Context, in domaincheck.Input) (domaincheck.Result, error) {
	s.mu.Lock()
	fn := s.fn
	s.mu.Unlock()
	if fn == nil {
		return domaincheck.Result{}, actions.Unavailable("no checker in this test")
	}
	return fn(ctx, in)
}

// recordingJobs records the system jobs the control plane asks for, through the real
// jobs store (so the rows, their run_after and NextDue are real).
type recordingJobs struct{ js *jobs.Store }

func (r *recordingJobs) EnqueueSystem(ctx context.Context, kind string, at time.Time) (int64, bool, error) {
	return r.js.EnqueueSystem(ctx, kind, at)
}

func (g *domRig) clock() time.Time {
	g.nowMu.Lock()
	defer g.nowMu.Unlock()
	return g.now
}

func (g *domRig) advance(d time.Duration) {
	g.nowMu.Lock()
	g.now = g.now.Add(d)
	g.nowMu.Unlock()
}

var (
	domAdmin   = actions.TokenActor("9", actions.RoleAdmin, actions.ScopeAdmin)
	domWrite   = actions.TokenActor("8", actions.RoleAdmin, actions.ScopeWrite)
	domMCP     = actions.MCPActor("m", actions.RoleAdmin)
	domReadTok = actions.TokenActor("7", actions.RoleAdmin, actions.ScopeRead)
)

func (g *domRig) user(fresh bool) actions.Actor {
	until := g.clock().Add(-time.Minute)
	if fresh {
		until = g.clock().Add(5 * time.Minute)
	}
	return actions.UserSessionActor("1", "sess-1", actions.RoleAdmin, actions.ScopeAdmin, until).WithCode(until)
}

func newDomRig(t *testing.T) *domRig { return newDomRigCfg(t, nil) }

// newDomRigCfg is newDomRig with a change to the DomainConfig (a test of the panel
// domain sets --panel-host names and the keep-IP flag).
func newDomRigCfg(t *testing.T, mod func(*DomainConfig)) *domRig {
	t.Helper()
	st := openStore(t)
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	al, err := audit.New(st, log)
	if err != nil {
		t.Fatal(err)
	}
	box, err := secretbox.New(bytes.Repeat([]byte{3}, 32))
	if err != nil {
		t.Fatal(err)
	}
	g := &domRig{t: t, st: st, now: time.Date(2026, 12, 2, 12, 0, 0, 0, time.UTC), certs: newFakeCerts(), status: map[string]agentops.HostCertStatus{}}
	g.ds = domainstore.New(st, box)
	g.ds.Now = g.clock
	g.px = &fakeDomProxy{certs: g.certs, st: st}
	g.reg = actions.New(al, log, actions.WithClock(g.clock))
	g.inv = g.reg.SystemInvoker()
	g.js = jobs.NewStore(st, g.clock)
	g.jobsEQ = &recordingJobs{js: g.js}
	g.ds.EnqueueSystem = func(ctx context.Context, tx *sql.Tx, kind string, at time.Time) error {
		_, _, err := jobs.EnqueueSystemTx(ctx, tx, kind, at, g.clock())
		return err
	}
	g.routes = NewRoutes(st, g.px, log)
	cfg := DomainConfig{Store: g.ds, Certs: g.certs, Jobs: g.jobsEQ, Now: g.clock,
		PanelHosts: func() []string { return nil },
		Status: func(_ context.Context, names []string) ([]agentops.HostCertStatus, error) {
			g.stMu.Lock()
			defer g.stMu.Unlock()
			out := make([]agentops.HostCertStatus, 0, len(names))
			for _, n := range names {
				s, ok := g.status[n]
				if !ok {
					s = agentops.HostCertStatus{Host: n, Source: "none"}
				}
				s.Host = n
				out = append(out, s)
			}
			return out, nil
		},
		NoRoots: func() bool { return false }}
	if mod != nil {
		mod(&cfg)
	}
	if err := g.routes.SetDomains(cfg); err != nil {
		t.Fatal(err)
	}
	g.chk = &switchableCheck{}
	RegisterServiceActions(g.reg, ServiceDeps{DB: st, Box: box, Routes: g.routes, DomainStore: g.ds, Now: g.clock, Log: log, Check: g.chk,
		ResolveAlert: func(k string) { g.resMu.Lock(); g.resolved = append(g.resolved, k); g.resMu.Unlock() }})
	g.svc = addServiceTo(t, st, ensureProject(t, st), "web")
	g.svc2 = addServiceTo(t, st, ensureProject(t, st), "api")
	d := addDeploy(t, st, g.svc, 1, "succeeded", "10.250.0.2")
	mustExec(t, st, `UPDATE services SET active_deploy_id = ? WHERE id = ?`, d, g.svc)
	// The boot gate is open, with web's container running.
	if err := g.routes.ApplyRoutes(context.Background(), func() error {
		g.routes.state.replace([]Container{{ID: cid(1), Service: g.svc, Deploy: d, State: StateRunning, IP: "10.250.0.2"}})
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	return g
}

func ensureProject(t *testing.T, st *store.Store) int64 {
	t.Helper()
	mustExec(t, st, `INSERT OR IGNORE INTO projects(id, name, created_at) VALUES (1, 'p', 'x')`)
	return 1
}

func (g *domRig) invoke(a actions.Actor, name string, in any) (any, error) {
	g.t.Helper()
	raw, err := json.Marshal(in)
	if err != nil {
		g.t.Fatal(err)
	}
	res, err := g.reg.Invoke(context.Background(), a, name, raw, actions.Options{})
	return res.Out, err
}

func (g *domRig) must(a actions.Actor, name string, in any) any {
	g.t.Helper()
	out, err := g.invoke(a, name, in)
	if err != nil {
		g.t.Fatalf("%s: %v", name, err)
	}
	return out
}

func (g *domRig) sys(name string) (any, error) {
	res, err := g.inv.Invoke(context.Background(), name, json.RawMessage(`{}`), actions.Options{})
	return res.Out, err
}

func (g *domRig) add(name string, extra ...func(*DomainAddIn)) DomainChangeOut {
	g.t.Helper()
	in := DomainAddIn{Service: "p/web", Name: name}
	for _, f := range extra {
		f(&in)
	}
	return g.must(domAdmin, "domains.add", in).(DomainChangeOut)
}

func (g *domRig) domain(name string) domainstore.Domain {
	g.t.Helper()
	d, err := g.ds.Get(context.Background(), name)
	if err != nil {
		g.t.Fatal(err)
	}
	return d
}

func (g *domRig) setStatus(name string, st agentops.HostCertStatus) {
	g.stMu.Lock()
	g.status[name] = st
	g.stMu.Unlock()
	g.routes.dom.invalidatePanel() // the panel verdict is cached for a few seconds
}

// selfSigned makes a PEM chain and key for name, valid for the rig's now.
func (g *domRig) selfSigned(name string, valid time.Duration) (chain, key string) {
	return g.selfSignedFor([]string{name}, valid)
}

func (g *domRig) resolvedKeys() []string {
	g.resMu.Lock()
	defer g.resMu.Unlock()
	return append([]string(nil), g.resolved...)
}

// selfSignedFor makes a PEM chain and key naming every name in names.
func (g *domRig) selfSignedFor(names []string, valid time.Duration) (chain, key string) {
	name := "no-names.example"
	if len(names) > 0 {
		name = names[0]
	}
	g.t.Helper()
	k, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		g.t.Fatal(err)
	}
	tpl := &x509.Certificate{SerialNumber: big.NewInt(time.Now().UnixNano()), Subject: pkix.Name{CommonName: name, Organization: []string{"Test Org"}},
		NotBefore: g.clock().Add(-time.Hour), NotAfter: g.clock().Add(valid), DNSNames: names, KeyUsage: x509.KeyUsageDigitalSignature, BasicConstraintsValid: true}
	der, err := x509.CreateCertificate(rand.Reader, tpl, tpl, &k.PublicKey, k)
	if err != nil {
		g.t.Fatal(err)
	}
	kb, _ := x509.MarshalPKCS8PrivateKey(k)
	return string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})), string(pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: kb}))
}

func (g *domRig) upload(a actions.Actor, name string, valid time.Duration) (DomainChangeOut, error) {
	chain, key := g.selfSigned(name, valid)
	return g.setCert(a, name, chain, key)
}

// setCert is what the old per-domain upload did, in the two steps that replaced it (plan 0027):
// a stored certificate named after the domain (added, or replaced when it exists), then the
// domain chooses it.
func (g *domRig) setCert(a actions.Actor, domain, chain, key string) (DomainChangeOut, error) {
	in := CertificateAddIn{Name: domain, ChainPEM: chain, KeyPEM: key}
	if _, err := g.invoke(a, "certificates.add", in); err != nil {
		if !errors.Is(err, actions.ErrConflict) {
			return DomainChangeOut{}, err
		}
		if _, err := g.invoke(a, "certificates.replace", in); err != nil {
			return DomainChangeOut{}, err
		}
	}
	si, err := g.ds.GetStored(context.Background(), domain)
	if err != nil {
		return DomainChangeOut{}, err
	}
	out, err := g.invoke(a, "domains.use_certificate", DomainUseCertIn{Name: domain, CertificateID: si.ID})
	if err != nil {
		return DomainChangeOut{}, err
	}
	return out.(DomainChangeOut), nil
}

func (g *domRig) restarts(name string) int {
	g.t.Helper()
	rs, err := g.ds.Restarts(context.Background(), name)
	if err != nil {
		g.t.Fatal(err)
	}
	return len(rs)
}

// applyCount is how many proxy_apply calls were made.
func (g *domRig) applyCount() int { return len(g.px.calls()) }

// load forces a load by bumping the config: a deploy-like refresh never loads.
func (g *domRig) deploySwitch() {
	g.t.Helper()
	g.deploys++
	d := addDeploy(g.t, g.st, g.svc, g.deploys+1, "succeeded", fmt.Sprintf("10.250.0.%d", 3+g.deploys))
	ip := ""
	if err := g.st.R.QueryRow(`SELECT ip FROM deploys WHERE id = ?`, d).Scan(&ip); err != nil {
		g.t.Fatal(err)
	}
	mustExec(g.t, g.st, `UPDATE services SET active_deploy_id = ? WHERE id = ?`, d, g.svc)
	g.routes.state.set(Container{ID: cid(int(d) + 100), Service: g.svc, Deploy: d, State: StateRunning, IP: ip})
	if err := g.routes.Refresh(context.Background()); err != nil {
		g.t.Fatal(err)
	}
}
