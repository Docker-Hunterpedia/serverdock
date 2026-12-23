package guard

import (
	"hash/maphash"
	"net/netip"
	"sync"
	"sync/atomic"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/edgepolicy"
	"github.com/Docker-Hunterpedia/serverdock/internal/netdata"
)

// State is everything the guard holds between requests. A table is made at its first use and
// released when no app needs it.
type State struct {
	seed     maphash.Seed
	visitors atomic.Pointer[bucketTable] // per visitor, with the country looked up
	nets     atomic.Pointer[bucketTable] // per IPv6 /48
	strikes  atomic.Pointer[strikeTable]
	bans     banTable
	apps     sync.Map // int64 -> *app

	data atomic.Pointer[netdata.Source]

	mu    sync.Mutex
	needs map[int64]need // by service
}

type need struct{ buckets, strikes bool }

// New returns an empty state.
func New() *State {
	return &State{seed: maphash.MakeSeed(), needs: map[int64]need{}}
}

// SetData tells the state where addresses are looked up.
func (s *State) SetData(d netdata.Source) { s.data.Store(&d) }

// app is what one app has of its own: nothing a flood of addresses can push out.
type app struct {
	mu     sync.Mutex
	totals map[totalKey]*bucket // the shared bucket, the totals of its domains, the app's limit

	refused, watched sync.Map                         // reason -> *atomic.Int64
	missing          [netdata.Search + 1]atomic.Int64 // when a kind was last not to be had
	partly           atomic.Int64                     // unix seconds
	full             atomic.Int64                     // when a ban last found no room

	signin      [signinPaths]signin // by sensitive path
	signinUntil atomic.Int64
}

type totalKey struct {
	domain string
	limit  int64
	kind   uint8
}

// The kinds of a total.
const (
	totalShared  uint8 = iota + 1 // visitors without an address
	totalClaimed                  // claimed visitors of a domain without a pass
	totalHolders                  // pass holders of a domain who are counted on their number
	totalEngines                  // claimed search engines of a domain
	totalApp                      // the app's own limit
)

func (s *State) app(service int64) *app {
	if a, ok := s.apps.Load(service); ok {
		return a.(*app)
	}
	a, _ := s.apps.LoadOrStore(service, &app{totals: map[totalKey]*bucket{}})
	return a.(*app)
}

func (a *app) total(k totalKey, rate, burst int, keep float32, now int64) time.Duration {
	a.mu.Lock()
	defer a.mu.Unlock()
	b := a.totals[k]
	if b == nil {
		b = &bucket{}
		a.totals[k] = b
	}
	return b.take(rate, burst, keep, now)
}

func count(m *sync.Map, reason string) {
	v, ok := m.Load(reason)
	if !ok {
		v, _ = m.LoadOrStore(reason, new(atomic.Int64))
	}
	v.(*atomic.Int64).Add(1)
}

// Refused and Watched count what the guard did, or in watch would have done.
func (s *State) Refused(service int64, reason string) { count(&s.app(service).refused, reason) }

func (s *State) watched(service int64, reason string) { count(&s.app(service).watched, reason) }

func (s *State) visitorTable() *bucketTable {
	if t := s.visitors.Load(); t != nil {
		return t
	}
	s.visitors.CompareAndSwap(nil, newBuckets(visitorPlaces))
	return s.visitors.Load()
}

func (s *State) netTable() *bucketTable {
	if t := s.nets.Load(); t != nil {
		return t
	}
	s.nets.CompareAndSwap(nil, newBuckets(netPlaces))
	return s.nets.Load()
}

func (s *State) strikeTable() *strikeTable {
	if t := s.strikes.Load(); t != nil {
		return t
	}
	s.strikes.CompareAndSwap(nil, newStrikes())
	return s.strikes.Load()
}

// Changed is told of every change of a policy: what an app no longer asks for is dropped, and
// a table that no app needs is released. p nil: the policy is gone.
func (s *State) Changed(service int64, p *Set) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var n need
	bans := false
	if p != nil {
		o := p.p
		bans = o.Bans != nil
		n.strikes = bans
		// Countries are cached with the visitors; bans slow and limits count there.
		n.buckets = o.VisitorPerMin > 0 || o.AttackUntil > 0 || o.BrowserCheck || bans || p.country
		for _, r := range p.rules {
			n.buckets = n.buckets || r.action == edgepolicy.ActionLimit
		}
	}
	if n == (need{}) {
		delete(s.needs, service)
	} else {
		s.needs[service] = n
	}
	if !bans && service != 0 {
		s.bans.forget(service)
	}
	if p == nil {
		s.apps.Delete(service)
	}
	var all need
	for _, n := range s.needs {
		all.buckets, all.strikes = all.buckets || n.buckets, all.strikes || n.strikes
	}
	if !all.buckets {
		s.visitors.Store(nil)
		s.nets.Store(nil)
	}
	if !all.strikes {
		s.strikes.Store(nil)
	}
}

// Release drops the tables and the ended bans that no longer say anything: after an attack
// the guard holds no more than before it.
func (s *State) Release(now time.Time) {
	ms := now.UnixMilli()
	if t := s.visitors.Load(); t != nil && t.idle(ms) {
		s.visitors.CompareAndSwap(t, nil)
	}
	if t := s.nets.Load(); t != nil && t.idle(ms) {
		s.nets.CompareAndSwap(t, nil)
	}
	if t := s.strikes.Load(); t != nil && t.idle(uint32(now.Unix())) {
		s.strikes.CompareAndSwap(t, nil)
	}
	s.bans.sweep(now.Unix())
}

// key hashes what names a counter. It does not allocate.
func (s *State) key(kind uint8, service int64, domain string, limit int64, addr netip.Addr, pass [16]byte) uint64 {
	return maphash.Comparable(s.seed, struct {
		kind    uint8
		service int64
		domain  string
		limit   int64
		addr    netip.Addr
		pass    [16]byte
	}{kind, service, domain, limit, addr, pass})
}

// signinPaths is how many sensitive paths a policy can have.
const signinPaths = 16

var countryPairs = sync.OnceValue(func() string {
	var b []byte
	for x := byte('A'); x <= 'Z'; x++ {
		for y := byte('A'); y <= 'Z'; y++ {
			b = append(b, x, y)
		}
	}
	return string(b)
})

// Warm loads the data a policy needs with the policy, so that a slow disk does not fail the
// first lookups.
func (s *State) Warm(country, tor, hosting, search bool) {
	d := s.source()
	if d == nil {
		return
	}
	for kind, wanted := range map[netdata.Kind]bool{netdata.Country: country, netdata.Tor: tor, netdata.Hosting: hosting, netdata.Search: search} {
		if wanted {
			go func() { _, _ = d.Lookup(kind, netip.AddrFrom4([4]byte{1, 1, 1, 1})) }()
		}
	}
}
