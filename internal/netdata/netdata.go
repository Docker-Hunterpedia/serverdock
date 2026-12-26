// Package netdata is what ServerDock knows about an address: its country, and whether it is a
// Tor exit, a hosting network or a search engine (plan 0040, section E; track 40-E). The
// worker agent does not link it.
package netdata

import (
	"errors"
	"fmt"
	"net/netip"
)

// Kind names one set of data.
type Kind uint8

// The kinds.
const (
	Country Kind = iota + 1
	Tor
	Hosting
	Search
)

// Answer is what one set says about an address. The zero value is "unknown" or "not listed".
type Answer struct {
	Listed  bool   // Tor, Hosting, Search: the address is in the set
	Country string // Country: two letters, "" when unknown
}

// ErrUnavailable: the lookup itself failed (no data, too many at once, a slow disk). That
// passes, unlike an unknown country.
var ErrUnavailable = errors.New("netdata: the lookup is not available now")

// ErrNotDownloaded: the list that would answer was never downloaded. It is an
// ErrUnavailable, and never "not listed".
var ErrNotDownloaded = fmt.Errorf("%w: not downloaded", ErrUnavailable)

// Source looks addresses up. It is safe for concurrent use.
type Source interface {
	Lookup(kind Kind, addr netip.Addr) (Answer, error)
}

// Fake is a Source for tests. A kind with no map is unavailable; an address that is not in a
// kind's map is unknown.
type Fake map[Kind]map[netip.Addr]Answer

// Lookup implements Source.
func (f Fake) Lookup(kind Kind, addr netip.Addr) (Answer, error) {
	set, ok := f[kind]
	if !ok {
		return Answer{}, ErrUnavailable
	}
	return set[addr.Unmap()], nil
}
