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

// The parsers of the published lists, used by build/netdata-gen. One bad entry refuses the
// whole file.

// maxSource caps one published list.
const maxSource = 16 << 20

func decodeSource(r io.Reader, v any) error {
	limited := &io.LimitedReader{R: r, N: maxSource + 1}
	dec := json.NewDecoder(limited)
	if err := dec.Decode(v); err != nil {
		return fmt.Errorf("netdata: not the expected JSON: %w", err)
	}
	if _, err := dec.Token(); !errors.Is(err, io.EOF) || limited.N <= 0 {
		return errors.New("netdata: data after the list, or a list that is too large")
	}
	return nil
}

// prefixList collects prefixes; public addresses only.
type prefixList struct {
	out []netip.Prefix
	// skipPrivate leaves out what is not public address space instead of refusing the file.
	skipPrivate bool
	err         error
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
		if !l.skipPrivate {
			l.err = fmt.Errorf("netdata: %v is not public address space", p)
		}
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
func ParsePrefixList(r io.Reader, min int) ([]netip.Prefix, error) {
	var doc struct {
		Prefixes []struct {
			V4 string `json:"ipv4Prefix"`
			V6 string `json:"ipv6Prefix"`
		} `json:"prefixes"`
	}
	if err := decodeSource(r, &doc); err != nil {
		return nil, err
	}
	var l prefixList
	for _, e := range doc.Prefixes {
		switch {
		case e.V4 != "" && e.V6 == "":
			l.add(e.V4, false)
		case e.V6 != "" && e.V4 == "":
			l.add(e.V6, true)
		default:
			l.add("", false)
		}
	}
	return l.done(min)
}

// ParseAWS reads ip-ranges.json and keeps the service EC2: what customers rent.
func ParseAWS(r io.Reader, min int) ([]netip.Prefix, error) {
	var doc struct {
		V4 []struct {
			Prefix  string `json:"ip_prefix"`
			Service string `json:"service"`
		} `json:"prefixes"`
		V6 []struct {
			Prefix  string `json:"ipv6_prefix"`
			Service string `json:"service"`
		} `json:"ipv6_prefixes"`
	}
	if err := decodeSource(r, &doc); err != nil {
		return nil, err
	}
	var l prefixList
	for _, e := range doc.V4 {
		if e.Service == "EC2" {
			l.add(e.Prefix, false)
		}
	}
	for _, e := range doc.V6 {
		if e.Service == "EC2" {
			l.add(e.Prefix, true)
		}
	}
	return l.done(min)
}

// ParseOracle reads public_ip_ranges.json.
func ParseOracle(r io.Reader, min int) ([]netip.Prefix, error) {
	var doc struct {
		Regions []struct {
			CIDRs []struct {
				CIDR string `json:"cidr"`
			} `json:"cidrs"`
		} `json:"regions"`
	}
	if err := decodeSource(r, &doc); err != nil {
		return nil, err
	}
	var l prefixList
	for _, reg := range doc.Regions {
		for _, c := range reg.CIDRs {
			l.add(c.CIDR, strings.Contains(c.CIDR, ":"))
		}
	}
	return l.done(min)
}

// ParseAzure reads Microsoft's ServiceTags file and keeps the tag AzureCloud, and of it only
// public address space.
func ParseAzure(r io.Reader, min int) ([]netip.Prefix, error) {
	var doc struct {
		Values []struct {
			Name       string `json:"name"`
			Properties struct {
				Prefixes []string `json:"addressPrefixes"`
			} `json:"properties"`
		} `json:"values"`
	}
	if err := decodeSource(r, &doc); err != nil {
		return nil, err
	}
	l := prefixList{skipPrivate: true}
	for _, v := range doc.Values {
		if v.Name != "AzureCloud" {
			continue
		}
		for _, p := range v.Properties.Prefixes {
			l.add(p, strings.Contains(p, ":"))
		}
	}
	return l.done(min)
}
