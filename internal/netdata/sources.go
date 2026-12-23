package netdata

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/netip"
	"strings"

	"github.com/Docker-Hunterpedia/serverdock/internal/netpolicy"
)

// The parsers of the published lists, used by the hub's downloads and, for Google's, by
// build/netdata-gen. They read the JSON as a stream, one entry at a time. One bad entry
// refuses the whole file.

// eachEntry walks the top-level object and hands every element of the arrays named in want
// to decode them; everything else is read over. The list is at most max bytes.
func eachEntry(r io.Reader, max int64, want map[string]func(*json.Decoder) error) error {
	limited := &io.LimitedReader{R: r, N: max + 1}
	dec := json.NewDecoder(limited)
	delim := func(d json.Delim) error {
		t, err := dec.Token()
		if err == nil && t != d {
			err = errors.New("another shape")
		}
		return err
	}
	walk := func() error {
		if err := delim('{'); err != nil {
			return err
		}
		for dec.More() {
			t, err := dec.Token()
			if err != nil {
				return err
			}
			key, _ := t.(string)
			entry, ok := want[key]
			if !ok {
				var skip json.RawMessage
				if err := dec.Decode(&skip); err != nil {
					return err
				}
				continue
			}
			if err := delim('['); err != nil {
				return err
			}
			for dec.More() {
				if err := entry(dec); err != nil {
					return err
				}
			}
			if err := delim(']'); err != nil {
				return err
			}
		}
		if err := delim('}'); err != nil {
			return err
		}
		if _, err := dec.Token(); !errors.Is(err, io.EOF) {
			return errors.New("data after the list")
		}
		return nil
	}
	err := walk()
	if limited.N <= 0 {
		return fmt.Errorf("netdata: the list is larger than %d bytes", max)
	}
	if err != nil {
		return errors.New("netdata: not the expected JSON")
	}
	return nil
}

// The caps of the published lists (December 2026: AWS 2.8 MB, Oracle 0.25, Google Cloud 0.12,
// Googlebot 0.02, Bing 0.002).
const (
	MaxAWS         = 8 << 20
	MaxOracle      = 2 << 20
	MaxGoogleCloud = 2 << 20
	MaxCrawlers    = 512 << 10
)

const maxPrefixes = 100_000

// prefixList collects prefixes; public addresses only.
type prefixList struct {
	out []netip.Prefix
	err error
}

// add takes one entry of the wanted family (6: IPv6).
func (l *prefixList) add(s string, v6 bool) {
	if l.err != nil {
		return
	}
	p, err := netip.ParsePrefix(s)
	if err != nil || p.Addr().Is6() != v6 || p.Addr().Is4In6() || p.Addr().Zone() != "" || p.Bits() < 8 || p != p.Masked() {
		l.err = fmt.Errorf("netdata: entry %d is not a prefix", len(l.out)+1)
		return
	}
	if !netpolicy.Public(p.Addr()) || !netpolicy.Public(lastOf(p)) {
		l.err = fmt.Errorf("netdata: %v is not public address space", p)
		return
	}
	if len(l.out) == maxPrefixes {
		l.err = fmt.Errorf("netdata: the list has more than %d entries", maxPrefixes)
		return
	}
	l.out = append(l.out, p)
}

func (l *prefixList) done(min int) ([]netip.Prefix, error) {
	if l.err != nil {
		return nil, l.err
	}
	if len(l.out) < min {
		return nil, fmt.Errorf("netdata: the list has %d entries, fewer than %d", len(l.out), min)
	}
	return l.out, nil
}

func lastOf(p netip.Prefix) netip.Addr {
	b := p.Addr().AsSlice()
	for i := p.Bits(); i < len(b)*8; i++ {
		b[i/8] |= 0x80 >> (i % 8)
	}
	a, _ := netip.AddrFromSlice(b)
	return a
}

// ParsePrefixList reads the form Google Cloud, Googlebot and Bingbot publish:
// {"prefixes":[{"ipv4Prefix":"…"},{"ipv6Prefix":"…"}]}.
func ParsePrefixList(r io.Reader, max int64, min int) ([]netip.Prefix, error) {
	var l prefixList
	err := eachEntry(r, max, map[string]func(*json.Decoder) error{"prefixes": func(dec *json.Decoder) error {
		var e struct {
			V4 string `json:"ipv4Prefix"`
			V6 string `json:"ipv6Prefix"`
		}
		if err := dec.Decode(&e); err != nil {
			return err
		}
		switch {
		case e.V4 != "" && e.V6 == "":
			l.add(e.V4, false)
		case e.V6 != "" && e.V4 == "":
			l.add(e.V6, true)
		default:
			l.add("", false)
		}
		return nil
	}})
	if err != nil {
		return nil, err
	}
	return l.done(min)
}

// ParseAWS reads ip-ranges.json and keeps the service EC2: what customers rent.
func ParseAWS(r io.Reader, max int64, min int) ([]netip.Prefix, error) {
	var l prefixList
	entry := func(v6 bool) func(*json.Decoder) error {
		return func(dec *json.Decoder) error {
			var e struct {
				V4      string `json:"ip_prefix"`
				V6      string `json:"ipv6_prefix"`
				Service string `json:"service"`
			}
			if err := dec.Decode(&e); err != nil {
				return err
			}
			if e.Service != "EC2" {
				return nil
			}
			if v6 {
				l.add(e.V6, true)
			} else {
				l.add(e.V4, false)
			}
			return nil
		}
	}
	err := eachEntry(r, max, map[string]func(*json.Decoder) error{"prefixes": entry(false), "ipv6_prefixes": entry(true)})
	if err != nil {
		return nil, err
	}
	return l.done(min)
}

// ParseOracle reads public_ip_ranges.json.
func ParseOracle(r io.Reader, max int64, min int) ([]netip.Prefix, error) {
	var l prefixList
	err := eachEntry(r, max, map[string]func(*json.Decoder) error{"regions": func(dec *json.Decoder) error {
		var reg struct {
			CIDRs []struct {
				CIDR string `json:"cidr"`
			} `json:"cidrs"`
		}
		if err := dec.Decode(&reg); err != nil {
			return err
		}
		for _, c := range reg.CIDRs {
			l.add(c.CIDR, strings.Contains(c.CIDR, ":"))
		}
		return nil
	}})
	if err != nil {
		return nil, err
	}
	return l.done(min)
}
