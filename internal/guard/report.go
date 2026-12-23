package guard

import (
	"cmp"
	"encoding/json"
	"maps"
	"net/netip"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/edgepolicy"
	"github.com/Docker-Hunterpedia/serverdock/internal/netdata"
)

// The bounds of one answer of guard_read, which is at most 256 KiB.
const (
	pageBans    = 1000
	pageBytes   = 128 << 10
	appsBytes   = 80 << 10
	maxRanges   = 64
	partlyFor   = 10 * 60
	rangeBans   = 4
	rangeWithin = 60 * 60
)

func counters(m *sync.Map) map[string]int64 {
	var out map[string]int64
	m.Range(func(k, v any) bool {
		if out == nil {
			out = map[string]int64{}
		}
		out[k.(string)] = v.(*atomic.Int64).Load()
		return true
	})
	return out
}

// recent: what was last seen then still holds.
func recent(at *atomic.Int64, now time.Time) bool {
	t := at.Load()
	return t != 0 && now.Unix()-t < partlyFor
}

// Apps are the counters and words of the apps.
func (s *State) Apps(now time.Time) []edgepolicy.AppGuard {
	found := map[int64]*app{}
	s.apps.Range(func(k, v any) bool {
		found[k.(int64)] = v.(*app)
		return true
	})
	var out []edgepolicy.AppGuard
	size := 0
	for _, id := range slices.Sorted(maps.Keys(found)) {
		a := found[id]
		g := edgepolicy.AppGuard{Service: id, Refused: counters(&a.refused), Watched: counters(&a.watched),
			Partly: recent(&a.partly, now), BansFull: recent(&a.full, now)}
		if until := a.signinUntil.Load(); until > now.Unix() {
			g.SigninUntil = until
		}
		for _, k := range []netdata.Kind{netdata.Country, netdata.Tor, netdata.Hosting} {
			if recent(&a.missing[k], now) {
				g.Missing = append(g.Missing, k.Name())
			}
		}
		if g.Refused == nil && g.Watched == nil && g.Missing == nil && !g.Partly && !g.BansFull && g.SigninUntil == 0 {
			continue
		}
		j, _ := json.Marshal(g)
		if size += len(j) + 1; size > appsBytes {
			break
		}
		out = append(out, g)
	}
	return out
}

// Bans is one page of the bans after the cursor, and the cursor of the next.
func (s *State) Bans(after edgepolicy.BanKey, now time.Time) (page []edgepolicy.Ban, next string) {
	all := s.bans.list(now.Unix())
	i, found := slices.BinarySearchFunc(all, after, func(b edgepolicy.Ban, k edgepolicy.BanKey) int { return b.Compare(k) })
	if found {
		i++
	}
	size := 0
	for _, b := range all[i:] {
		j, _ := json.Marshal(b)
		if len(page) == pageBans || size+len(j) > pageBytes {
			return page, page[len(page)-1].Cursor()
		}
		page, size = append(page, b), size+len(j)+1
	}
	return page, ""
}

// Ranges are the /24 and /48 networks with 4 bans of proven or tunnelled visitors within an
// hour. They are suggestions: nothing bans a range by itself.
func (s *State) Ranges(now time.Time) []edgepolicy.RangeSuggestion {
	type key struct {
		service int64
		net     netip.Prefix
	}
	n := map[key]int{}
	s.bans.mu.Lock()
	for k, b := range s.bans.m {
		if b.perMin != 0 || b.since < now.Unix()-rangeWithin { // slowed ones came from claims or a port
			continue
		}
		size := 24
		if k.net.Addr().Is6() {
			size = 48
		}
		p, _ := k.net.Addr().Prefix(size)
		n[key{k.service, p}]++
	}
	s.bans.mu.Unlock()
	var out []edgepolicy.RangeSuggestion
	for k, c := range n {
		if c >= rangeBans {
			out = append(out, edgepolicy.RangeSuggestion{Service: k.service, Range: k.net.String(), Bans: c})
		}
	}
	slices.SortFunc(out, func(a, b edgepolicy.RangeSuggestion) int {
		return cmp.Or(cmp.Compare(a.Service, b.Service), strings.Compare(a.Range, b.Range))
	})
	out = out[:min(len(out), maxRanges)]
	for i := range out {
		out[i].Search = s.hasEngine(netip.MustParsePrefix(out[i].Range))
	}
	return out
}

// hasEngine looks at every address of a /24. A /48 cannot be walked.
func (s *State) hasEngine(p netip.Prefix) bool {
	d := s.source()
	if d == nil || !p.Addr().Is4() {
		return false
	}
	for a := p.Addr(); p.Contains(a); a = a.Next() {
		if x, err := d.Lookup(netdata.Search, a); err == nil && x.Listed {
			return true
		}
	}
	return false
}
