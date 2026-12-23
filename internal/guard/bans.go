package guard

import (
	"net/netip"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/edgepolicy"
)

// The bans: at most maxBans, half of them for one app.
const (
	maxBans       = 4096
	firstBan      = 15 * time.Minute
	longestBan    = 24 * time.Hour
	stillTrying   = 5 * 60 // seconds
	portDomain    = ":port"
	slowedPerMin  = 60 // on the Cloudflare path
	portBanPerMin = 10
)

// banNet is the network of a ban: as edgepolicy.BanAddress writes it.
func banNet(a netip.Addr) netip.Prefix {
	a = a.WithZone("").Unmap()
	bits := 32
	if a.Is6() {
		bits = 64
	}
	p, _ := a.Prefix(bits)
	return p
}

type banKey struct {
	service int64
	domain  string // "" the whole app
	net     netip.Prefix
}

type ban struct {
	reason              string
	perMin              int
	level               uint8
	first, since, until int64
	last, hits          int64
	strikes             int
}

// rebase moves a ban that begins in the future, which only a clock set back makes: it
// lasts its length from now, not until the clock has caught up.
func (b *ban) rebase(now int64) {
	if d := b.since - now; d >= late {
		b.first, b.since, b.until = min(b.first, now), now, b.until-d
		b.last = min(b.last, now)
	}
}

func (b *ban) trying(now int64) bool { return b.until > now && b.hits > 0 && now-b.last < stillTrying }

type banTable struct {
	n  atomic.Int64 // len(m), for a request to ask without the lock
	mu sync.Mutex
	m  map[banKey]*ban
	of map[int64]int // by service
}

// add bans k, or makes the ban of an address that had one before twice as long. It reports
// false when the table has no room.
func (t *banTable) add(k banKey, reason string, perMin, strikes int, now int64) bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.m == nil {
		t.m, t.of = map[banKey]*ban{}, map[int64]int{}
	}
	b := t.m[k]
	if b != nil {
		b.rebase(now)
	}
	if b != nil && b.until > now {
		return true // it stands
	}
	if b == nil {
		if (len(t.m) >= maxBans || t.of[k.service] >= maxBans/2) && !t.makeRoom(k.service, now) {
			return false
		}
		b = &ban{first: now}
		t.m[k] = b
		t.of[k.service]++
		t.n.Store(int64(len(t.m)))
	} else if now-b.until < int64(longestBan/time.Second) {
		b.level = min(b.level+1, 10)
	} else {
		b.level, b.first = 0, now
	}
	length := min(firstBan<<b.level, longestBan)
	b.reason, b.perMin, b.strikes, b.since, b.until, b.hits, b.last = reason, perMin, strikes, now, now+int64(length/time.Second), 0, 0
	return true
}

// samples is how many candidates are looked at, in the map's random order, so that a full
// table costs a flood no more than this.
const samples = 64

// makeRoom drops the ban nearest its end that is not "still trying", of this app when it is
// the app that is full. The caller holds mu.
func (t *banTable) makeRoom(service int64, now int64) bool {
	own := t.of[service] >= maxBans/2
	var victim banKey
	var least *ban
	seen := 0
	for k, b := range t.m {
		if own && k.service != service || b.trying(now) {
			continue
		}
		if least == nil || b.until < least.until {
			victim, least = k, b
		}
		if seen++; seen == samples {
			break
		}
	}
	if least == nil {
		return false
	}
	t.drop(victim)
	return true
}

func (t *banTable) drop(k banKey) {
	if _, ok := t.m[k]; !ok {
		return
	}
	delete(t.m, k)
	if t.of[k.service]--; t.of[k.service] <= 0 {
		delete(t.of, k.service)
	}
	t.n.Store(int64(len(t.m)))
}

// hit is the ban of k that is in force now, counted as tried; perMin 0 refuses.
func (t *banTable) hit(k banKey, now int64) (perMin int, left time.Duration, ok bool) {
	if t.n.Load() == 0 {
		return 0, 0, false
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	b := t.m[k]
	if b != nil {
		b.rebase(now)
	}
	if b == nil || b.until <= now {
		return 0, 0, false
	}
	b.hits++
	b.last = now
	return b.perMin, time.Duration(b.until-now) * time.Second, true
}

func (t *banTable) forget(service int64) {
	t.mu.Lock()
	defer t.mu.Unlock()
	for k := range t.m {
		if k.service == service {
			t.drop(k)
		}
	}
	if len(t.m) == 0 {
		t.m, t.of = nil, nil // a map keeps its size
	}
}

// sweep drops bans that ended long enough ago to be forgotten, and the empty map.
func (t *banTable) sweep(now int64) {
	t.mu.Lock()
	defer t.mu.Unlock()
	for k, b := range t.m {
		if now-b.until >= int64(longestBan/time.Second) {
			t.drop(k)
		}
	}
	if len(t.m) == 0 {
		t.m, t.of = nil, nil
	}
}

func (k banKey) wire() edgepolicy.BanKey {
	return edgepolicy.BanKey{Service: k.service, Domain: k.domain, Address: k.net.String()}
}

// list is the bans in force, in the order of their keys.
func (t *banTable) list(now int64) []edgepolicy.Ban {
	t.mu.Lock()
	defer t.mu.Unlock()
	var out []edgepolicy.Ban
	for k, b := range t.m {
		b.rebase(now)
		if b.until > now {
			out = append(out, edgepolicy.Ban{BanKey: k.wire(), Reason: b.reason, PerMin: b.perMin, First: b.first, Since: b.since,
				Until: b.until, Strikes: b.strikes, Hits: b.hits, Last: b.last})
		}
	}
	slices.SortFunc(out, func(a, b edgepolicy.Ban) int { return a.BanKey.Compare(b.BanKey) })
	return out
}
