package netdata

import (
	"cmp"
	"encoding/binary"
	"errors"
	"fmt"
	"math"
	"net/netip"
	"slices"
	"sort"

	"github.com/Docker-Hunterpedia/serverdock/internal/netpolicy"
)

// Sorted, merged ranges. The release carries Google's crawler ranges (search.bin, written by
// build/netdata-gen, searched where it lies in the binary); the hub downloads the others.
//
// The format: "SDR1", the number of IPv4 and of IPv6 ranges, then the ranges as first and
// last key, 4 bytes each for IPv4 and 8 bytes (the /64) each for IPv6.
const (
	rangesMagic     = "SDR1"
	rangesHeaderLen = 4 + 4 + 4
)

var errRanges = errors.New("netdata: not a range list")

type span struct{ from, to uint64 }

// EncodeRanges sorts and merges the prefixes. An IPv6 prefix longer than /64 covers its
// whole /64.
func EncodeRanges(prefixes []netip.Prefix) ([]byte, error) {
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
	return encodeSpans(v4, v6), nil
}

// MergeRanges joins stored lists into one, checking each.
func MergeRanges(lists ...[]byte) ([]byte, error) {
	var v4, v6 []span
	for _, l := range lists {
		a, b, err := decodeSpans(string(l))
		if err != nil {
			return nil, err
		}
		v4, v6 = append(v4, a...), append(v6, b...)
	}
	return encodeSpans(v4, v6), nil
}

func encodeSpans(v4, v6 []span) []byte {
	merge := func(s []span) []span {
		slices.SortFunc(s, func(a, b span) int { return cmp.Compare(a.from, b.from) })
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
	return out
}

// decodeSpans reads a stored list again: in order, without overlaps, public addresses only.
func decodeSpans(list string) (v4, v6 []span, err error) {
	n4, n6, err := rangeCounts(list)
	if err != nil {
		return nil, nil, err
	}
	at := rangesHeaderLen
	// addr gives the first (low 0) or the last address of a key.
	read := func(n, w int, addr func(key, low uint64) netip.Addr) ([]span, error) {
		out := make([]span, n)
		for i := range out {
			out[i] = span{be(list[at : at+w]), be(list[at+w : at+2*w])}
			at += 2 * w
			if out[i].to < out[i].from || (i > 0 && out[i].from <= out[i-1].to) ||
				!netpolicy.PublicRange(addr(out[i].from, 0), addr(out[i].to, ^uint64(0))) {
				return nil, errRanges
			}
		}
		return out, nil
	}
	if v4, err = read(n4, 4, func(k, _ uint64) netip.Addr {
		return netip.AddrFrom4([4]byte{byte(k >> 24), byte(k >> 16), byte(k >> 8), byte(k)})
	}); err != nil {
		return nil, nil, err
	}
	v6, err = read(n6, 8, func(k, low uint64) netip.Addr {
		var b [16]byte
		binary.BigEndian.PutUint64(b[:8], k)
		binary.BigEndian.PutUint64(b[8:], low)
		return netip.AddrFrom16(b)
	})
	return v4, v6, err
}

// The downloaded file: "SDHL\x01", the length of the first list, the hosting networks, then
// Bing's crawlers. It carries no date, so that unchanged lists give an unchanged file.
const (
	// MaxHostingBytes caps the file (plan 0040: at most 150 KB of hosting networks).
	MaxHostingBytes = 150 << 10

	downloadedMagic     = "SDHL\x01"
	downloadedHeaderLen = 5 + 4
)

// EncodeDownloaded joins the two stored lists into the file a server keeps.
func EncodeDownloaded(hosting, bing []byte) ([]byte, error) {
	out := append(make([]byte, 0, downloadedHeaderLen+len(hosting)+len(bing)), downloadedMagic...)
	out = binary.BigEndian.AppendUint32(out, uint32(len(hosting)))
	out = append(append(out, hosting...), bing...)
	if len(out) > MaxHostingBytes {
		return nil, fmt.Errorf("netdata: the lists are larger than %d KiB", MaxHostingBytes>>10)
	}
	return out, nil
}

// downloadedSet is the file in memory; the lists are searched where they lie.
type downloadedSet struct{ hosting, bing string }

func parseDownloaded(b []byte) (*downloadedSet, error) {
	if len(b) < downloadedHeaderLen || len(b) > MaxHostingBytes || string(b[:5]) != downloadedMagic {
		return nil, errRanges
	}
	n := int(binary.BigEndian.Uint32(b[5:]))
	if n < 0 || n > len(b)-downloadedHeaderLen {
		return nil, errRanges
	}
	s := string(b[downloadedHeaderLen:])
	set := &downloadedSet{hosting: s[:n], bing: s[n:]}
	if _, err := hostingLimits().check(set.hosting); err != nil {
		return nil, err
	}
	if _, err := LimitsBing.check(set.bing); err != nil {
		return nil, err
	}
	return set, nil
}

// emptyList: the source of this list was never downloaded.
func emptyList(l string) bool { return len(l) <= rangesHeaderLen }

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
