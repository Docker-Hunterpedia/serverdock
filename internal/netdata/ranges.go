package netdata

import (
	"encoding/binary"
	"errors"
	"fmt"
	"math"
	"net/netip"
	"slices"
	"sort"
)

// The lists that come with the release: sorted, merged ranges, searched where they lie in the
// binary, without a copy in memory. build/netdata-gen writes them; sources.txt names them.
//
// The format: "SDR1", the number of IPv4 and of IPv6 ranges, then the ranges as first and
// last key, 4 bytes each for IPv4 and 8 bytes (the /64) each for IPv6.
const (
	rangesMagic     = "SDR1"
	rangesHeaderLen = 4 + 4 + 4
)

var errRanges = errors.New("netdata: not a range list")

// EncodeRanges sorts and merges the prefixes. An IPv6 prefix longer than /64 covers its
// whole /64.
func EncodeRanges(prefixes []netip.Prefix) ([]byte, error) {
	type span struct{ from, to uint64 }
	var v4, v6 []span
	for _, p := range prefixes {
		if !p.IsValid() || p.Addr().Is4In6() {
			return nil, fmt.Errorf("netdata: %v is not a prefix", p)
		}
		p = p.Masked()
		if p.Addr().Is4() {
			b := p.Addr().As4()
			from := uint64(binary.BigEndian.Uint32(b[:]))
			v4 = append(v4, span{from, from + uint64(math.MaxUint32)>>p.Bits()})
			continue
		}
		b := p.Addr().As16()
		from := binary.BigEndian.Uint64(b[:8])
		v6 = append(v6, span{from, from | math.MaxUint64>>min(p.Bits(), 64)})
	}
	merge := func(s []span) []span {
		slices.SortFunc(s, func(a, b span) int {
			switch {
			case a.from < b.from:
				return -1
			case a.from > b.from:
				return 1
			}
			return 0
		})
		out := s[:0]
		for _, r := range s {
			if n := len(out); n > 0 && (out[n-1].to == math.MaxUint64 || r.from <= out[n-1].to+1) {
				out[n-1].to = max(out[n-1].to, r.to)
				continue
			}
			out = append(out, r)
		}
		return out
	}
	v4, v6 = merge(v4), merge(v6)
	out := append(make([]byte, 0, rangesHeaderLen+len(v4)*8+len(v6)*16), rangesMagic...)
	out = binary.BigEndian.AppendUint32(out, uint32(len(v4)))
	out = binary.BigEndian.AppendUint32(out, uint32(len(v6)))
	for _, r := range v4 {
		out = binary.BigEndian.AppendUint32(out, uint32(r.from))
		out = binary.BigEndian.AppendUint32(out, uint32(r.to))
	}
	for _, r := range v6 {
		out = binary.BigEndian.AppendUint64(out, r.from)
		out = binary.BigEndian.AppendUint64(out, r.to)
	}
	return out, nil
}

// rangeCounts checks the header and returns the number of ranges of each family.
func rangeCounts(list string) (n4, n6 int, err error) {
	if len(list) < rangesHeaderLen || list[:4] != rangesMagic {
		return 0, 0, errRanges
	}
	n4 = int(be(list[4:8]))
	n6 = int(be(list[8:12]))
	if len(list) != rangesHeaderLen+n4*8+n6*16 {
		return 0, 0, errRanges
	}
	return n4, n6, nil
}

// be reads a big-endian number of up to 8 bytes from a string without copying it.
func be(s string) (v uint64) {
	for i := range len(s) {
		v = v<<8 | uint64(s[i])
	}
	return v
}

// inRanges searches list where it lies. A list that is not one holds nothing.
func inRanges(list string, a netip.Addr) bool {
	n4, n6, err := rangeCounts(list)
	if err != nil {
		return false
	}
	var k uint64
	off, n, w := rangesHeaderLen, n4, 4
	if a.Is4() {
		b := a.As4()
		k = uint64(binary.BigEndian.Uint32(b[:]))
	} else {
		b := a.As16()
		k = binary.BigEndian.Uint64(b[:8])
		off, n, w = rangesHeaderLen+n4*8, n6, 8
	}
	i := sort.Search(n, func(i int) bool { at := off + i*2*w; return be(list[at:at+w]) > k }) - 1
	if i < 0 {
		return false
	}
	at := off + i*2*w + w
	return k <= be(list[at:at+w])
}
