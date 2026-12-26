package proxy

import (
	"encoding/json"
	"errors"
	"maps"
	"net/http"
	"net/netip"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/edgepolicy"
	"github.com/Docker-Hunterpedia/serverdock/internal/netpolicy"
)

// One app's protection in the proxy (plan 0040). The policies are held by the Applier and
// bound into the host and port tables: an entry holds a pointer to its appPolicy, nil for an
// app without one, so such a request pays that one check. A change is a swap of the tables,
// never a Caddy load.

// appPolicy is what one app's requests meet. It is never modified after it is bound; state
// that lasts across versions (buckets, bans, log buffers) belongs to the tracks, keyed by
// service.
type appPolicy struct {
	service int64 // 0: an app with no policy of its own, under the rules for all apps
	own     *edgepolicy.Policy
	all     *edgepolicy.Policy // the policy of all apps: the log size, and rules if it has any
	refuse  bool               // closed: nothing here can tell who may visit
	// What compileGuard made of own and all, once each: nil without the policy.
	ownState, allState any

	// The admin's own proxy, for Visitor: only for names that are neither proxied nor in a
	// tunnel.
	trusted []netip.Prefix
	header  string
}

// appResponse stands in for the response writer of one request that has to be seen to its
// end.
type appResponse interface {
	http.ResponseWriter
	Unwrap() http.ResponseWriter // WebSockets, streaming and Flush keep working
	// after runs deferred, with what the next handler returned; finished is false when it
	// panicked. It recovers nothing.
	after(err error, finished bool)
}

// before runs for each request of the app, ahead of the redirects and the site rules. A w2
// that is not nil replaces w, and the caller defers w2.after. done: the answer is written.
func (p *appPolicy) before(w http.ResponseWriter, r *http.Request, visit Visit) (w2 appResponse, done bool) {
	if w2 = p.record(w, r, visit); w2 != nil {
		w = w2
	}
	if p.refuse {
		w.Header().Set("Retry-After", "30")
		smallPage(w, r, http.StatusServiceUnavailable, "Temporarily unavailable", "This app is temporarily unavailable. Try again later.", bodyClosed)
		return w2, true
	}
	return w2, p.guard(w, r, visit)
}

const bodyClosed = "This app is temporarily unavailable. Try again later.\n"

// restrictionsEnforced says that guard() refuses whom "Only these" and "Only through
// Cloudflare" shut out. Until it did, an app whose policy restricts stayed closed.
const restrictionsEnforced = true

// policySet are the policies in force by service, 0 for all apps. It is never modified.
type policySet map[int64]heldPolicy

// heldPolicy is one policy in force: what was made of it once, and its size as JSON.
type heldPolicy struct {
	policy *edgepolicy.Policy
	state  any
	size   int
}

// bind is the appPolicy of an entry, nil for none. An entry is closed when the route says so
// or the policy restricts, and then it is served only by a policy that restricts too: an
// older version that does not, or none, leaves it closed.
func (s policySet) bind(service int64, closed bool) *appPolicy {
	var own heldPolicy
	if service > 0 {
		own = s[service]
	}
	all := s[0]
	restricts := closed || own.policy.Restricts()
	refuse := restricts && (!restrictionsEnforced || !own.policy.Restricts())
	// The policy of all apps alone switches nothing on unless it has rules.
	if !refuse && own.policy.Empty() && (all.policy == nil || len(all.policy.Rules) == 0) {
		return nil
	}
	p := &appPolicy{service: service, own: own.policy, all: all.policy, refuse: refuse, ownState: own.state, allState: all.state}
	if o := own.policy; o != nil && o.Proxy != nil {
		if t, err := o.Proxy.Prefixes(); err == nil {
			p.trusted, p.header = t, http.CanonicalHeaderKey(o.Proxy.Header)
		}
	}
	return p
}

// tableMu guards every store of the host and port tables, so that a new policy is never lost
// to a table built beside it. It is not the Applier's mu: a policy does not wait for a load.
var tableMu sync.Mutex

// guardRef is the protection of one entry of the host and port tables.
type guardRef struct {
	guard  int64 // the protected service, 0: none
	closed bool  // without its policy nobody is let in
	app    *appPolicy
	// seen is when (unix seconds) this entry last had a visitor whose country cannot be
	// known, for every app: saving a country rule asks. It outlives a swap of the tables.
	seen *atomic.Int64
}

func newGuardRef(guard int64, closed bool) guardRef {
	return guardRef{guard: guard, closed: closed, app: policySet(nil).bind(guard, closed), seen: new(atomic.Int64)}
}

// edge is what Visitor is told about the way to a name.
func (e *hostEntry) edge(tunnel bool) ClientEdge {
	edge := ClientEdge{Proxied: e.proxied, Tunnel: tunnel}
	if p := e.app; p != nil && p.header != "" && !e.proxied && e.via == "" && !tunnel {
		edge.Trusted, edge.Header = p.trusted, p.header
	}
	return edge
}

// noteCountry stamps a request of a visitor whose country cannot be known: an undeclared or
// unknown way in, or a peer of this machine or a private network.
func noteCountry(seen *atomic.Int64, v *Visit) {
	switch {
	case seen == nil || v.Via == ViaCloudflare || v.Via == ViaTunnel || v.Via == ViaProxy:
		return
	case v.Via == ViaDirect && (!v.Local || netpolicy.Public(v.Addr)):
		return
	}
	if now := time.Now().Unix(); seen.Load() != now {
		seen.Store(now)
	}
}

// rebind gives every entry of m the appPolicy of s, in a copy. seen keeps the old stamps.
func rebind[K comparable, E any](m map[K]E, ref func(*E) *guardRef, s policySet, old map[K]E) map[K]E {
	if m == nil {
		return nil
	}
	out := make(map[K]E, len(m))
	for k, e := range m {
		g := ref(&e)
		g.app = s.bind(g.guard, g.closed)
		if o, ok := old[k]; ok {
			if seen := ref(&o).seen; seen != nil {
				g.seen = seen
			}
		}
		out[k] = e
	}
	return out
}

func hostRef(e *hostEntry) *guardRef { return &e.guardRef }
func portRef(e *appEntry) *guardRef  { return &e.guardRef }

// dropHosts and dropPorts take a table away under tableMu too: a policy set beside them would
// otherwise bring the old one back.
func dropHosts() {
	tableMu.Lock()
	defer tableMu.Unlock()
	hosts.Store(nil)
}

func dropPorts() {
	tableMu.Lock()
	defer tableMu.Unlock()
	table.Store(nil)
}

// storeHosts and storePorts are the only ways a table is stored: with the policies bound, and
// under tabMu, so a new policy is never lost to a table built beside it.
func (a *Applier) storeHosts(t *hostTable) {
	tableMu.Lock()
	defer tableMu.Unlock()
	a.bindHosts(t, hosts.Load())
}

func (a *Applier) bindHosts(t, old *hostTable) {
	if old == nil {
		old = &hostTable{}
	}
	c := *t
	c.apps, c.wild = rebind(t.apps, hostRef, a.policies, old.apps), rebind(t.wild, hostRef, a.policies, old.wild)
	hosts.Store(&c)
}

func (a *Applier) storePorts(t *appTable) {
	tableMu.Lock()
	defer tableMu.Unlock()
	a.bindPorts(t, table.Load())
}

func (a *Applier) bindPorts(t, old *appTable) {
	var was appTable
	if old != nil {
		was = *old
	}
	c := appTable(rebind(*t, portRef, a.policies, was))
	table.Store(&c)
}

// ErrTooManyPolicies refuses a policy past edgepolicy.MaxHeld or MaxHeldBytes.
var ErrTooManyPolicies = errors.New("proxy: too many protection policies")

// SetPolicy puts the policy of a service (0: all apps) in force at once, nil removes it. The
// caller has checked it and does not change it afterwards. compileGuard is told of every
// change and removal, once.
func (a *Applier) SetPolicy(service int64, p *edgepolicy.Policy) error {
	size := 0
	if p != nil {
		b, err := json.Marshal(p)
		if err != nil {
			return err
		}
		size = len(b)
	}
	tableMu.Lock()
	defer tableMu.Unlock()
	old, had := a.policies[service]
	if p == nil && !had {
		return nil
	}
	if p != nil && (!had && len(a.policies) >= edgepolicy.MaxHeld || a.policyInUse-old.size+size > edgepolicy.MaxHeldBytes) {
		return ErrTooManyPolicies
	}
	next := maps.Clone(a.policies)
	if next == nil {
		next = policySet{}
	}
	if p != nil {
		p.MarkReceived(time.Now())
	}
	useNetData(a.base.DataDir)
	state := compileGuard(service, p)
	if p == nil {
		delete(next, service)
	} else {
		next[service] = heldPolicy{policy: p, state: state, size: size}
	}
	a.policies, a.policyInUse = next, a.policyInUse-old.size+size
	if t := hosts.Load(); t != nil {
		a.bindHosts(t, t)
	}
	if t := table.Load(); t != nil {
		a.bindPorts(t, t)
	}
	return nil
}

// Policies are the policies in force, by service.
func (a *Applier) Policies() []edgepolicy.Held {
	tableMu.Lock()
	defer tableMu.Unlock()
	out := make([]edgepolicy.Held, 0, len(a.policies))
	for _, id := range slices.Sorted(maps.Keys(a.policies)) {
		p := a.policies[id].policy
		out = append(out, edgepolicy.Held{Service: id, Version: p.Version, Restricts: p.Restricts()})
	}
	return out
}

// NoCountry is an app that had a visitor whose country cannot be known. Host is "" for a
// public port and Port 0 for a name; Service is 0 for an app without a policy of its own.
type NoCountry struct {
	Service int64
	Host    string
	Port    int
	At      time.Time
}

// NoCountrySince lists the apps that had such a visitor since t.
func (a *Applier) NoCountrySince(t time.Time) []NoCountry {
	var out []NoCountry
	add := func(g guardRef, host string, port int) {
		if g.seen == nil {
			return
		}
		if at := g.seen.Load(); at >= t.Unix() {
			out = append(out, NoCountry{Service: g.guard, Host: host, Port: port, At: time.Unix(at, 0)})
		}
	}
	if h := hosts.Load(); h != nil {
		for name, e := range h.apps {
			add(e.guardRef, name, 0)
		}
		for base, e := range h.wild {
			add(e.guardRef, "*."+base, 0)
		}
	}
	if p := table.Load(); p != nil {
		for port, e := range *p {
			add(e.guardRef, "", port)
		}
	}
	return out
}
