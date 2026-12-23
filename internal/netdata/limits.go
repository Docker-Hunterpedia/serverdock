package netdata

import (
	"fmt"
	"net/netip"
)

// Limits are what one published list may be. A list that says more than its publisher rents
// out or crawls from would refuse, or exempt from bans, visitors it has nothing to do with.
// The measured numbers are those of the files read on 2026-12-23: merged ranges, IPv4
// addresses, IPv6 /64 networks, stored bytes.
type Limits struct {
	Download int64  // bytes of the published file
	Min      int    // merged ranges, at least
	List     int    // bytes of the stored list, at most
	V4       uint64 // IPv4 addresses covered, at most
	V6       uint64 // IPv6 /64 networks covered, at most
	// A list may not be more than twice the one in use, in ranges or addresses; up to these
	// floors it may grow as it likes, so that a small list is not held to its smallness.
	FloorRanges      int
	FloorV4, FloorV6 uint64
}

// The caps of each list. The stored lists of the four downloaded ones are together under
// MaxHostingBytes.
//
// The floors: Bing has 28 ranges and 4,752 addresses, so 10 may become 25 but not 500; the
// hosting publishers have 187 to 2,254 ranges and millions of addresses, far above theirs.
// Oracle has no IPv6 yet: its first networks, up to one /32, are not a doubling.
var (
	// AWS EC2, measured: 2,254 ranges, 80,353,341 addresses, 89,251,282,277 /64, 32,492 bytes, 2.8 MB.
	LimitsAWS = Limits{Download: 8 << 20, Min: 500, List: 96 << 10, V4: 1 << 28, V6: 1 << 39, FloorRanges: 64, FloorV4: 1 << 16, FloorV6: 1 << 32}
	// Google Cloud, measured: 187 ranges, 19,415,680 addresses, 97,845,248 /64, 1,644 bytes, 0.12 MB.
	LimitsGoogleCloud = Limits{Download: 2 << 20, Min: 50, List: 16 << 10, V4: 1 << 26, V6: 1 << 34, FloorRanges: 64, FloorV4: 1 << 16, FloorV6: 1 << 32}
	// Oracle, measured: 516 ranges, 4,914,634 addresses, no IPv6, 4,140 bytes, 0.25 MB.
	LimitsOracle = Limits{Download: 2 << 20, Min: 100, List: 24 << 10, V4: 1 << 24, V6: 1 << 34, FloorRanges: 64, FloorV4: 1 << 16, FloorV6: 1 << 32}
	// Bing, measured: 28 ranges, 4,752 addresses, no IPv6, 236 bytes, 2 KB. Tight: a crawler is
	// never banned.
	LimitsBing = Limits{Download: 512 << 10, Min: 10, List: 4 << 10, V4: 1 << 14, V6: 1 << 10, FloorRanges: 64, FloorV4: 1 << 13, FloorV6: 1 << 10}
	// Google's crawlers, measured: 36 ranges, 5,088 addresses, 147 /64, 364 bytes, 22 KB. Tight
	// for the same reason.
	LimitsGoogle = Limits{Download: 512 << 10, Min: 15, List: 4 << 10, V4: 1 << 15, V6: 1 << 12}
)

// hostingLimits bounds the joined hosting block of a server's file.
func hostingLimits() Limits {
	var l Limits
	for _, s := range []Limits{LimitsAWS, LimitsGoogleCloud, LimitsOracle} {
		l.List, l.V4, l.V6 = l.List+s.List, l.V4+s.V4, l.V6+s.V6
	}
	return l
}

// Check reads a stored list again and returns how many merged ranges it has. It refuses one
// that reaches into special address space, is too large or covers too much.
func (l Limits) Check(list []byte) (int, error) { return l.check(string(list)) }

func (l Limits) check(list string) (int, error) {
	if l.List > 0 && len(list) > l.List {
		return 0, fmt.Errorf("netdata: the list takes more than %d KiB", l.List>>10)
	}
	v4, v6, err := decodeSpans(list)
	if err != nil {
		return 0, err
	}
	cover := func(spans []span, max uint64, what string) error {
		var sum uint64
		for _, s := range spans {
			// A public span is inside 2000::/3 or IPv4, so neither step can overflow.
			n := s.to - s.from + 1
			if n > max || sum > max-n {
				return fmt.Errorf("netdata: the list covers more than %d %s", max, what)
			}
			sum += n
		}
		return nil
	}
	if err := cover(v4, l.V4, "IPv4 addresses"); err != nil {
		return 0, err
	}
	if err := cover(v6, l.V6, "IPv6 networks"); err != nil {
		return 0, err
	}
	return len(v4) + len(v6), nil
}

// Doubled reports whether next has more than twice the ranges or the addresses of prev,
// above the floors. A prev that cannot be read is no baseline.
func (l Limits) Doubled(prev, next []byte) bool {
	size := func(list []byte) (ranges int, v4, v6 uint64, ok bool) {
		a, b, err := decodeSpans(string(list))
		if err != nil {
			return 0, 0, 0, false
		}
		for _, s := range a {
			v4 += s.to - s.from + 1
		}
		for _, s := range b {
			v6 += s.to - s.from + 1
		}
		return len(a) + len(b), v4, v6, true
	}
	r0, a0, b0, ok0 := size(prev)
	r1, a1, b1, ok1 := size(next)
	return ok0 && ok1 && (r1 > max(2*r0, l.FloorRanges) || a1 > max(2*a0, l.FloorV4) || b1 > max(2*b0, l.FloorV6))
}

// Encode merges the prefixes into the stored form and holds it against the limits.
func (l Limits) Encode(prefixes []netip.Prefix) (list []byte, ranges int, err error) {
	list, err = EncodeRanges(prefixes)
	if err != nil {
		return nil, 0, err
	}
	ranges, err = l.Check(list)
	if err == nil && ranges < l.Min {
		err = fmt.Errorf("netdata: the list has %d ranges, fewer than %d", ranges, l.Min)
	}
	if err != nil {
		return nil, 0, err
	}
	return list, ranges, nil
}
