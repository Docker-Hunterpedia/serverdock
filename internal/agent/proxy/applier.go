package proxy

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/pem"
	"errors"
	"fmt"
	"maps"
	"os"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
)

// Applier owns the embedded Caddy's config in server mode. Start loads the
// panel alone (as it always has); Apply then adds the app routes on top.
//
// Since plan 0004 step 6b the Caddy config depends only on the SET of public
// ports (the listen list of the one app server); what each port answers lives
// in the table the serverdock_app handler reads (app.go). So Apply loads only
// when the port set changes (or a retry of failed ports is asked), with bind
// failures isolated to the port that caused them, and otherwise swaps the table
// with no reload. One Apply runs at a time. The table is package-global:
// exactly one Applier may exist per process (see table in app.go).
type Applier struct {
	base Config
	load func(Config) error
	stop func() error

	mu      sync.Mutex
	started bool
	applied []AppRoute   // what Caddy is serving now (the last successful load); the table's routes
	failed  map[int]bool // ports of the last Apply that could not be bound

	// The TLS/domain part (plan 0006 D3). committed is the part of the last
	// successful load; attemptedHash is the hash of the part last tried and tlsFailed
	// says that try failed (and the committed part was kept): a part is never tried
	// again on a deploy, only when it changes or the retry path asks (never retry a
	// failed hash on a deploy). cur is the part the load in progress carries.
	committed     TLSPart
	committedHash string
	attemptedHash string
	tlsFailed     bool
	cfgErr        error // why the last attempted part failed
	cur           TLSPart
	desired       Desired // the last desired state; Apply keeps its TLS part
	bootErr       error   // why Start fell back to the panel-only base, if it did
	loads         int     // load calls of the Apply in progress

	// failedKey is the full key (port set and part hash) of the last apply whose loads
	// all failed: a deploy with the same key does not load again, only the retry path
	// or a changed key does (D3, review fix 3).
	failedKey string
	failedErr error // why the loads of failedKey failed
	// lastLoadFailed: the last Caddy load failed and nothing succeeded after it. Caddy
	// v2.11.9 leaves certmagic's shared cache options bound to the discarded tls app of
	// a failed load (tls.go:218-224, caddy.go:435,505-513, Cleanup tls.go:531). With an
	// internal issuer, certificate events (cert_obtained, cert_failed) are then dropped
	// until the next good load (measured; behaviour with ACME is not measured, and "renewals
	// run under the discarded app's configuration" is a reading of the source). ApplyDesired
	// therefore loads the committed config once more in the same call (the restore load).
	// restoreTried keeps a failing restore from repeating on every deploy.
	lastLoadFailed bool
	restoreTried   bool
	// sticky: a part with names was committed in this process, so every later config
	// keeps the catch-all policy and the deny permission (Config.KeepAutomation).
	sticky bool
	// pausedNow are the names the desired part pauses in the apply in progress: the
	// fallback and the restore load use the committed part with these merged in, so a
	// name the budget paused in a failing attempt is not put back (D3, D10a).
	pausedNow map[string]bool

	// The protection policies in force and their size (plan 0040), under tableMu.
	policies    policySet
	policyInUse int
}

// NewApplier returns an Applier over base. base.Apps is ignored: routes come
// from Apply only.
func NewApplier(base Config) *Applier {
	RegisterCertCheck()
	base.Apps = nil
	return &Applier{base: base, load: Load, stop: Stop, desired: Desired{TLS: base.TLS}}
}

// Start loads the base config without any app route: the panel, and the domain
// part the database says (Config.TLS), every domain "not running" until the first
// route apply (D4). Boot order: the panel is up before an app route can exist. If
// the base config fails with a domain part, Start logs nothing itself but falls back
// to the panel alone, and BootError says why (D4).
func (a *Applier) Start() error {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.loads = 0
	a.cur = a.base.TLS
	a.attemptedHash = a.base.TLS.Hash()
	a.rememberPanelLeaf() // before the first load: the manager answers with it
	if a.base.TLS.ACME.Email == "" {
		healEmptyDefaultAccounts(a.base.DataDir) // F1: an empty users/default folder would be read as the contact "default"
	}
	hasPart := !a.base.TLS.Empty() || a.base.TLS.ACME != (ACME{})
	var err error
	if verr := a.validatePart(a.base.TLS); verr != nil {
		// The base part comes from the database: it is checked like proxy_apply's.
		err = verr
	} else {
		err = a.try(nil, a.base.TLS)
	}
	if err != nil && hasPart {
		a.bootErr = err
		a.cfgErr = err
		a.tlsFailed = true
		a.cur = TLSPart{}
		err = a.try(nil, TLSPart{})
	}
	if err != nil {
		return err
	}
	a.started = true
	a.commit(nil, nil)
	a.swapHosts(Desired{TLS: a.base.TLS, KeepIP: a.base.KeepIP, PanelFailedAt: a.base.TLS.PanelFailedAt})
	setCommittedUploaded(a.committed.UploadedNames(panelSet(a.panelHostList())))
	return nil
}

// panelHostList is the --panel-host names.
func (a *Applier) panelHostList() []string {
	if a.base.Panel == nil {
		return nil
	}
	return a.base.Panel.Hosts
}

// validatePart is TLSPart.Validate plus the rule that no name is a --panel-host name
// (the agent never routes an app domain to the control plane). No file is touched.
func (a *Applier) validatePart(p TLSPart) error {
	if err := p.Validate(); err != nil {
		return err
	}
	return p.CheckPanelHosts(a.panelHostList())
}

// BootError is why Start fell back to the panel-only base config, or nil.
func (a *Applier) BootError() error {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.bootErr
}

// rememberPanelLeaf records the file-loaded panel leaf so the certificate lookups
// of D6 leave it out. Best effort: without it the lookups still never match an app
// domain, because the leaf holds only localhost and IP addresses.
func (a *Applier) rememberPanelLeaf() {
	if a.base.Panel == nil {
		// The edge mode has no panel leaf: the manager must answer a handshake for an
		// unknown name with an error, never with a leaf an earlier config in this process
		// stored.
		panelLeaf.Store(nil)
		panelLeafDER.Store(nil)
		return
	}
	// The manager answers a listed name that has no upload with the panel leaf.
	if pair, err := tls.LoadX509KeyPair(a.base.Panel.CertFile, a.base.Panel.CertFile); err == nil {
		if leaf, err := x509.ParseCertificate(pair.Certificate[0]); err == nil {
			pair.Leaf = leaf
			panelLeaf.Store(&pair)
		}
	}
	data, err := os.ReadFile(a.base.Panel.CertFile)
	if err != nil {
		return
	}
	for {
		var b *pem.Block
		b, data = pem.Decode(data)
		if b == nil {
			return
		}
		if b.Type == "CERTIFICATE" {
			if _, err := x509.ParseCertificate(b.Bytes); err == nil {
				der := append([]byte(nil), b.Bytes...)
				panelLeafDER.Store(&der)
			}
			return
		}
	}
}

// swapHosts stores the host table. Which names exist, the panel domain and the test
// flag come from the COMMITTED part (what the running config serves: a failed
// domain change must keep the old names served, with no 421 and no HSTS on a name
// whose certificate was never loaded); the upstreams, the pages and keep-IP come
// from d, so a deploy switch lands whatever happened to the last domain change.
func (a *Applier) swapHosts(d Desired) {
	c := a.committed
	if len(c.Domains) == 0 && c.PanelDomain == "" {
		dropHosts()
		return
	}
	want := make(map[string]Domain, len(d.TLS.Domains))
	for _, x := range d.TLS.Domains {
		want[x.Host] = x
	}
	wildcard := false // the running config serves a wildcard
	ds := make([]Domain, 0, len(c.Domains))
	served := make(map[string]bool, len(c.Domains))
	for _, cd := range c.Domains {
		if cd.Block {
			continue // block rows come from the wanted state only, below
		}
		nd := Domain{Host: cd.Host, Test: cd.Test, Via: cd.Via}
		if dd, ok := want[cd.Host]; ok {
			nd.Block = dd.Block
			nd.Upstream, nd.Static, nd.Rules, nd.Redirect, nd.Proxied = dd.Upstream, dd.Static, dd.Rules, dd.Redirect, dd.Proxied
			nd.Pool = dd.Pool
			nd.Guard, nd.Closed = dd.Guard, dd.Closed
			nd.Site = dd.Site
		}
		ds = append(ds, nd)
		served[cd.Host] = true
		wildcard = wildcard || strings.HasPrefix(cd.Host, "*.")
	}
	// A block row is not configuration (it is in no hash), so it needs no load: it can only
	// answer "not running" where a wildcard would have answered. While a wildcard runs, every
	// wanted name that is not served gets one, or a failed load would hand its requests to the
	// wildcard's app; without one such a name is misdirected (421), as ever.
	for _, x := range d.TLS.Domains {
		if (x.Block || wildcard) && !served[x.Host] {
			ds = append(ds, Domain{Host: x.Host, Block: true})
		}
	}
	// A wanted panel domain that is not the committed one is not answered as the panel yet:
	// without a row, a wildcard over it would hand its visitors to an app.
	if p := d.TLS.PanelDomain; wildcard && p != "" && p != c.PanelDomain && !served[p] {
		ds = append(ds, Domain{Host: p, Block: true})
	}
	t := newHostTable(ds, c.PanelDomain, d.KeepIP)
	t.failedAt = d.PanelFailedAt
	if t.wild != nil {
		t.own = panelSet(a.panelHostList())
	}
	// What this process saw belongs to the panel domain it saw it for: another domain
	// (either direction) starts clean.
	if old := hosts.Load(); (old == nil && c.PanelDomain != "") || (old != nil && old.panelDomain != c.PanelDomain) {
		panelObtained.Store(0)
		panelFailed.Store(0)
	}
	a.storeHosts(t)
}

// Stop shuts Caddy down.
func (a *Applier) Stop() error {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.started = false
	dropHosts()
	committedUploaded.Store(nil)
	// The apps keep serving until Caddy has stopped, and a failed stop leaves the
	// table as it was instead of making every app answer "not running".
	if err := a.stop(); err != nil {
		return err
	}
	a.commit(nil, nil)
	return nil
}

// noteNames makes the catch-all sticky once a part with automated or uploaded names has
// been tried or committed in this process (Config.KeepAutomation).
func (a *Applier) noteNames(p TLSPart) {
	if a.sticky {
		return
	}
	skip := panelSet(a.panelHostList())
	prod, test, _ := p.Automated(skip)
	a.sticky = len(prod)+len(test)+len(p.UploadedNames(skip)) > 0
}

// commit records a successful load (or a table-only swap): what Caddy serves
// now and the ports that could not be bound, and stores the table for exactly
// those routes. It is the only place the table is written, so the table and the
// running config cannot diverge, whatever point a load sequence stops at.
func (a *Applier) commit(applied []AppRoute, failed []int) {
	a.committed, a.committedHash = a.cur, a.cur.Hash()
	a.noteNames(a.cur)
	a.applied = applied
	a.failed = map[int]bool{}
	for _, p := range failed {
		a.failed[p] = true
	}
	if len(applied) == 0 {
		dropPorts()
		return
	}
	a.storePorts(newTable(applied))
}

// try loads routes' port set with the domain part tls. A successful load clears
// the trust cache of D6. A refusal before Caddy was called leaves everything as it
// was; any other failure marks the restore load due.
func (a *Applier) try(routes []AppRoute, tls TLSPart) error {
	// Sticky from the moment a part with names is TRIED, not only committed: a fallback
	// after a failed first load must carry the catch-all and the deny permission too, or a
	// name whose issuance the failed load started would meet Caddy's default policy.
	a.noteNames(tls)
	cfg := a.base
	cfg.Apps = routes
	cfg.TLS = tls
	cfg.KeepAutomation = a.sticky
	a.loads++
	err := a.load(cfg)
	var nl *notLoadedError
	switch {
	case err == nil:
		resetTrust()
		a.lastLoadFailed, a.restoreTried = false, false
	case !errors.As(err, &nl):
		a.lastLoadFailed = true
	}
	return err
}

// tryOrSkip is try with the current part, except that a port set and a part equal
// to the ones already loaded are the identical config: nothing is loaded and it
// counts as success (caddy.Load with force would reload the very config that is
// running).
func (a *Applier) tryOrSkip(routes []AppRoute) error {
	if samePorts(routes, a.applied) && a.cur.Hash() == a.committedHash {
		return nil
	}
	return a.try(routes, a.cur)
}

func samePorts(x, y []AppRoute) bool {
	if len(x) != len(y) {
		return false
	}
	set := make(map[int]bool, len(x))
	for _, r := range x {
		set[r.Port] = true
	}
	for _, r := range y {
		if !set[r.Port] {
			return false
		}
	}
	return true
}

func without(routes []AppRoute, drop ...int) []AppRoute {
	skip := map[int]bool{}
	for _, p := range drop {
		skip[p] = true
	}
	out := make([]AppRoute, 0, len(routes))
	for _, r := range routes {
		if !skip[r.Port] {
			out = append(out, r)
		}
	}
	return out
}

// applyPorts makes routes the apps' routes with the domain part tls (force: that part
// differs from the loaded one, so a load is needed even for the same ports). It returns the ports that could not be
// served (usually "address already in use"); every other route is live.
//
// If the set of ports is the one already served plus the ports that failed to
// bind last time, and retryFailed is false, only the table is swapped: no
// caddy.Load, so a deploy switch (same port set) never reloads, even while
// another service's port is taken. A change of the port set loads even without
// retryFailed, and a still-wanted failed port is part of that load (one failed
// load, then the isolating one). Otherwise (a different port set, or retryFailed) it loads;
// when caddy.Load fails, Caddy keeps the previous config running. While the
// bind error names a newly added port, applyPorts drops that port and loads again,
// so k ports held by other programs cost k failed loads plus one that works
// (none when what is left is already served). A bind error that names a port
// already served, or one already dropped, is returned at once with the previous
// routes still running. Only a load error that names no port at all makes Apply
// probe the new ports one at a time. A load whose port set equals the served one
// is skipped. Nothing is committed until a load works; then the table is stored
// for the ports served and the dropped ports become the failed set. If no load
// succeeds, the previous table, served routes and failed set are kept and the
// error is returned. A cancelled ctx stops the retries between loads.
//
// noLoad swaps the table for the ports the running config serves and loads nothing
// (the ports that are not served count as failed); force means tls is a new part, so
// an error that names no port is returned at once (the caller's fallback decides,
// plan 0006 review fix 5); with automate names the probing below stops after one
// successful load.
func (a *Applier) applyPorts(ctx context.Context, routes []AppRoute, retryFailed bool, tls TLSPart, force, noLoad bool) (failed []int, err error) {
	a.cur = tls
	// Validate before touching Caddy: a bad route list is the caller's bug.
	cfg := a.base
	cfg.Apps = routes
	cfg.TLS = tls
	cfg.KeepAutomation = a.sticky
	if err := cfg.validate(); err != nil {
		return nil, err
	}
	routes = append([]AppRoute(nil), routes...)
	sort.Slice(routes, func(i, j int) bool { return routes[i].Port < routes[j].Port })

	have := map[int]bool{}
	for _, r := range a.applied {
		have[r.Port] = true
	}
	// "Same ports": desired = applied + failed (a failed port is never in
	// a.applied, but the control plane keeps sending it).
	same := !force && !retryFailed && len(routes) == len(have)+len(a.failed)
	var added []int
	for _, r := range routes {
		if !have[r.Port] {
			added = append(added, r.Port)
			if !a.failed[r.Port] {
				same = false
			}
		}
	}
	if same || noLoad {
		var live []AppRoute
		if noLoad {
			// The running config is what it is: its ports stay, each with the new answer
			// if the control plane still sends the port, else the old one.
			want := map[int]AppRoute{}
			for _, r := range routes {
				want[r.Port] = r
			}
			for _, r := range a.applied {
				if n, ok := want[r.Port]; ok {
					r = n
				}
				live = append(live, r)
			}
		} else {
			for _, r := range routes {
				if have[r.Port] {
					live = append(live, r)
				}
			}
		}
		fl := a.failedList()
		if noLoad {
			for _, p := range added {
				if !a.failed[p] {
					fl = append(fl, p)
				}
			}
			sort.Ints(fl)
		}
		a.commit(live, fl)
		return fl, nil
	}
	loadErr := a.tryOrSkip(routes)
	if loadErr == nil {
		a.commit(routes, nil)
		return nil, nil
	}
	if _, named := bindErrorPort(loadErr); force && !named {
		return nil, loadErr
	}
	if len(added) == 0 {
		return nil, loadErr // nothing new to bind: not a bind failure
	}
	// Caddy's bind error names the port ("listen tcp :9001: bind: address already
	// in use"). While it names a NEW port, drop that port and load again: k taken
	// ports cost k failed loads and one that works. When what is left is exactly
	// what is served, there is nothing to load: the ports just stay failed (an
	// explicit retry of a still-taken port costs one failed load). Nothing is
	// committed until a load works, so a failure part-way keeps the previous state.
	cur := routes
	var dropped []int
	for {
		p, ok := bindErrorPort(loadErr)
		if !ok {
			break
		}
		if !slices.Contains(added, p) || slices.Contains(dropped, p) {
			// A bind conflict that dropping new ports cannot fix (a served port, or
			// a port already dropped): not isolated by probing, the error is returned
			// with the previous routes still running.
			return nil, loadErr
		}
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		dropped = append(dropped, p)
		cur = without(cur, p)
		if loadErr = a.tryOrSkip(cur); loadErr == nil {
			sort.Ints(dropped)
			a.commit(cur, dropped)
			return dropped, nil
		}
	}
	// The error names no port (not a bind conflict, so never reached for one):
	// find the culprit by probing the remaining new ports one at a time.
	var left []int
	for _, p := range added {
		if !slices.Contains(dropped, p) {
			left = append(left, p)
		}
	}
	if len(left) == 0 {
		return nil, loadErr
	}
	for _, p := range left {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		rest := without(cur, p)
		if a.try(rest, a.cur) == nil {
			sort.Ints(dropped)
			fl := append(append([]int(nil), dropped...), p)
			sort.Ints(fl)
			a.commit(rest, fl)
			return fl, nil
		}
	}
	if len(left) == 1 && len(dropped) == 0 {
		return nil, loadErr // the new port was not the problem
	}
	// Several failed (or the problem is elsewhere): the new ports one by one on
	// top of everything else. With automate names every load restarts the failing
	// names' attempts, so this path stops after one successful load: the rest is the
	// caller's error.
	if prod, test, _ := a.cur.Automated(nil); len(prod)+len(test) > 0 {
		return nil, loadErr
	}
	keep := without(cur, left...)
	if err := a.tryOrSkip(keep); err != nil {
		return nil, err
	}
	failed = append(failed, dropped...)
	a.commit(keep, failed)
	for _, p := range left {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		var route AppRoute
		for _, r := range routes {
			if r.Port == p {
				route = r
			}
		}
		cand := append(append([]AppRoute(nil), a.applied...), route)
		sort.Slice(cand, func(i, j int) bool { return cand[i].Port < cand[j].Port })
		if a.try(cand, a.cur) == nil {
			a.commit(cand, failed)
		} else {
			failed = append(failed, p)
			a.commit(a.applied, failed)
		}
	}
	sort.Ints(failed)
	return failed, nil
}

// Apply makes routes the apps' routes and keeps the last desired domain part and
// switch: it is ApplyDesired for callers that only know about public ports.
func (a *Applier) Apply(ctx context.Context, routes []AppRoute, retryFailed bool) (failed []int, err error) {
	a.mu.Lock()
	d := a.desired
	a.mu.Unlock()
	d.Routes = routes
	res, err := a.ApplyDesired(ctx, d, retryFailed)
	if err != nil {
		return nil, err
	}
	return res.Failed, nil
}

// blockUnserved adds, to a table with a wildcard, a block row for every name d wants that the
// table has no row for. It is for the ways out of ApplyDesired that leave the tables as they
// are: a wanted name must not reach a wildcard's app meanwhile (plan 0041).
func blockUnserved(d Desired) {
	tableMu.Lock()
	defer tableMu.Unlock()
	old := hosts.Load()
	if old == nil || old.wild == nil {
		return
	}
	t := *old
	t.apps, t.wild = maps.Clone(old.apps), maps.Clone(old.wild)
	names := []string{d.TLS.PanelDomain}
	for _, x := range d.TLS.Domains {
		names = append(names, x.Host)
	}
	for _, name := range names {
		base, wildcard := strings.CutPrefix(name, "*.")
		_, have := t.apps[name]
		if wildcard {
			_, have = t.wild[base]
		}
		if !have && name != "" && name != t.panelDomain {
			s := NotRunning()
			t.put(name, hostEntry{block: true, status: s.Status, body: []byte(s.Body)})
		}
	}
	hosts.Store(&t)
}

// ApplyDesired makes d the proxy's state (plan 0006 D3). It always swaps the tables
// (ports and hosts) and loads Caddy only when the config differs from the one that
// is running: a changed port set, a changed domain part, or the retry path. A deploy
// changes neither, so it never loads.
//
// The domain part is tried when its hash differs from the one last tried (or on the
// retry path while the last try failed). Only a try that really loads reads the file
// system (the CA root): an unreadable root is a failed try with no Caddy call. If the
// try fails, the one-level fallback loads the new ports with the last committed part
// (an empty one when the base failed at boot): working domains keep serving, a later
// port change still applies, and Result.ConfigError says the domain part is not
// loaded. If the fallback fails too, the tables are still swapped for what the running
// config serves and the full key (ports and part) is remembered: only the retry path
// or a changed key loads again, a deploy never does. After a failed Caddy load with
// nothing good after it, one restore load of the committed config follows, because
// Caddy leaves certmagic bound to the discarded config (Revision 7, review fix 2);
// Result.Loads counts it.
func (a *Applier) ApplyDesired(ctx context.Context, d Desired, retryFailed bool) (Result, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if !a.started {
		return Result{}, ErrNotStarted
	}
	if err := a.validatePart(d.TLS); err != nil {
		blockUnserved(d)
		return Result{}, errors.Join(ErrBadDesired, err)
	}
	a.loads = 0
	a.pausedNow = pausedSet(d.TLS)
	if retryFailed {
		a.restoreTried = false
	}
	renewalStopped := a.restoreIfDue(ctx) // a failure whose restore failed: stays shown, not repeated
	h := d.TLS.Hash()
	key := fullKey(d.Routes, h)
	attempt := h != a.attemptedHash || (retryFailed && a.tlsFailed)
	var cfgFail error
	var failed []int
	var err error
	sameFailedKey := !retryFailed && a.failedKey != "" && a.failedKey == key
	if attempt && !sameFailedKey && h != a.committedHash {
		// A new part that needs a load: only now is the file system looked at.
		if perr := checkCARoot(d.TLS.ACME.CARootFile); perr != nil {
			cfgFail = perr
		} else {
			failed, err = a.applyPorts(ctx, d.Routes, retryFailed, d.TLS, true, false)
			cfgFail = err
		}
		err = cfgFail
	} else {
		failed, err = a.applyPorts(ctx, d.Routes, retryFailed, a.committed, false, sameFailedKey)
	}
	if cfgFail != nil && ctx.Err() == nil {
		// D3's one-level fallback (a.committed was not touched by the failed load).
		// The committed part with this apply's pauses merged in; when that differs from
		// what runs (a pause), it is a new part that needs its load.
		merged := mergePaused(a.committed, a.pausedNow)
		failed, err = a.applyPorts(ctx, d.Routes, retryFailed, merged, merged.Hash() != a.committedHash, false)
		if err == nil {
			a.attemptedHash, a.tlsFailed, a.cfgErr = h, true, cfgFail
		}
	}
	if err != nil {
		if ctx.Err() != nil {
			// The restore never waits for a later apply, so "a route-table apply never loads"
			// stays literally true. The restore takes no context and is bounded by Caddy's
			// grace period (10 s), so shutdown can wait up to about 10 s longer. A failed
			// domain-part failure is recorded as the fallback path records it, so the next
			// apply of the same state loads nothing.
			if cfgFail != nil {
				a.attemptedHash, a.tlsFailed, a.cfgErr = h, true, cfgFail
			}
			a.restoreIfDue(ctx)
			blockUnserved(d)
			return Result{Loads: a.loads}, err
		}
		// Every load failed. The tables still follow the running config, and the same
		// key is not tried again.
		a.failedKey, a.failedErr = key, err
		first := err
		if cfgFail != nil {
			first = cfgFail
		}
		failed, _ = a.applyPorts(ctx, d.Routes, false, a.committed, false, true)
		a.desired = d
		a.swapHosts(d)
		stopped := a.restoreIfDue(ctx) || renewalStopped
		res := Result{Failed: failed, ConfigError: ConfigReason(first), Loads: a.loads}
		if stopped {
			res.ConfigError = msgRenewalStopped
		}
		return res, err
	}
	if cfgFail == nil {
		if a.loads > 0 || a.failedKey != key {
			a.failedKey, a.failedErr = "", nil
		}
		if attempt {
			a.attemptedHash, a.tlsFailed, a.cfgErr = h, false, nil
		}
	}
	a.desired = d
	a.swapHosts(d)
	if a.committedHash == h {
		markStaleUploads(d.TLS.Uploaded)
	}
	setCommittedUploaded(a.committed.UploadedNames(panelSet(a.panelHostList())))
	if a.restoreIfDue(ctx) {
		renewalStopped = true
	}
	res := Result{Failed: failed, Loads: a.loads}
	if a.tlsFailed {
		res.ConfigError = ConfigReason(a.cfgErr)
	}
	if a.failedKey != "" && a.failedKey == key {
		res.ConfigError = ConfigReason(a.failedErr) // the same key as the failed one: say so, load nothing
	}
	if renewalStopped || (a.lastLoadFailed && a.restoreTried) {
		res.ConfigError = msgRenewalStopped
	}
	return res, nil
}

// msgRenewalStopped is the ConfigError when the restore load failed too.
const msgRenewalStopped = "the proxy configuration could not be restored; certificate renewals and status updates may not work until it loads"

// restoreIfDue makes the restore load when the last Caddy load failed and nothing
// good came after it, at most once per failure. It reports whether renewal is still
// stopped (the failure stands and the restore did not fix it).
func (a *Applier) restoreIfDue(ctx context.Context) bool {
	if !a.lastLoadFailed {
		return false
	}
	// Only a committed part with managed names has certmagic work to lose: a config of
	// public ports alone (M3a) has none, and keeps M3a's load counts.
	if prod, test, _ := a.committed.Automated(nil); len(prod)+len(test) == 0 {
		a.lastLoadFailed = false
		return false
	}
	if a.restoreTried {
		return true
	}
	a.restoreTried = true
	part := mergePaused(a.committed, a.pausedNow)
	a.cur = part
	if err := a.try(a.applied, part); err != nil {
		return true
	}
	a.committed, a.committedHash = part, part.Hash() // what runs now: the committed part with this apply's pauses
	return false
}

// fullKey is the key of one desired state for the failed-key rule: the sorted ports
// and the part hash.
func fullKey(routes []AppRoute, partHash string) string {
	ports := make([]int, len(routes))
	for i, r := range routes {
		ports[i] = r.Port
	}
	sort.Ints(ports)
	return fmt.Sprint(ports) + "|" + partHash
}

// ConfigReason is a fixed sentence for a failed load: Caddy's own text can name
// paths, so it is never passed on.
func ConfigReason(err error) string {
	switch {
	case err == nil:
		return ""
	case errors.Is(err, errCARoot) || errors.Is(err, os.ErrNotExist) || regexpCARoot().MatchString(err.Error()):
		return "the CA root file could not be read"
	}
	if _, ok := bindErrorPort(err); ok {
		return "a listen address is already in use"
	}
	return "Caddy refused the configuration"
}

var regexpCARoot = sync.OnceValue(func() *regexp.Regexp {
	return regexp.MustCompile(`CA root file|trusted_roots`)
})

// failedList is the failed ports, sorted.
func (a *Applier) failedList() []int {
	out := make([]int, 0, len(a.failed))
	for p := range a.failed {
		out = append(out, p)
	}
	sort.Ints(out)
	return out
}

var bindErrRe = sync.OnceValue(func() *regexp.Regexp {
	return regexp.MustCompile(`listen tcp [^ ]*:([0-9]{1,5}): [^ ]*\s*(?:bind: )?address already in use`)
})

// bindErrorPort extracts the port from a Caddy "address already in use" error.
func bindErrorPort(err error) (int, bool) {
	m := bindErrRe().FindStringSubmatch(err.Error())
	if m == nil {
		return 0, false
	}
	p, err2 := strconv.Atoi(m[1])
	return p, err2 == nil
}

// Applied returns the ports Caddy is serving app routes on.
func (a *Applier) Applied() []int {
	a.mu.Lock()
	defer a.mu.Unlock()
	out := make([]int, len(a.applied))
	for i, r := range a.applied {
		out[i] = r.Port
	}
	return out
}

// mergePaused is the committed part with the names the desired part pauses marked
// paused. It only ever adds a pause: a name the desired part does not pause keeps what
// the committed part says.
func mergePaused(committed TLSPart, paused map[string]bool) TLSPart {
	if len(paused) == 0 {
		return committed
	}
	out := committed
	if committed.PanelDomain != "" && paused[committed.PanelDomain] {
		out.PanelPaused = true
	}
	out.Domains = append([]Domain(nil), committed.Domains...)
	for i := range out.Domains {
		if paused[out.Domains[i].Host] {
			out.Domains[i].Paused = true
		}
	}
	return out
}

func pausedSet(p TLSPart) map[string]bool {
	var out map[string]bool
	if p.PanelPaused && p.PanelDomain != "" {
		out = map[string]bool{p.PanelDomain: true}
	}
	for _, d := range p.Domains {
		if d.Paused {
			if out == nil {
				out = map[string]bool{}
			}
			out[d.Host] = true
		}
	}
	return out
}
