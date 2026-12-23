package cfranges

import (
	"net/netip"
	"strings"
	"testing"
	"time"
)

// Every line of the file that is not a comment is a range, or the list would silently shrink.
func TestList(t *testing.T) {
	lines := 0
	for _, l := range strings.Split(source, "\n") {
		if l = strings.TrimSpace(l); l != "" && !strings.HasPrefix(l, "#") {
			lines++
		}
	}
	if n := len(parsed().prefixes); n != lines || n != 22 {
		t.Errorf("%d ranges from %d lines (15 IPv4 and 7 IPv6 are published)", n, lines)
	}
	if _, err := time.Parse("2006-01-02", Date()); err != nil {
		t.Errorf("date %q: %v", Date(), err)
	}
	for _, p := range parsed().prefixes {
		if !Contains(p.Addr()) || !Overlaps(p) {
			t.Errorf("%v is not in the list", p)
		}
	}
}

func TestContains(t *testing.T) {
	for a, want := range map[string]bool{
		"173.245.48.1": true, "::ffff:104.16.0.1": true, "2606:4700::1": true, "2a06:98c0:3600::103": true,
		"9.9.9.9": false, "127.0.0.1": false, "2001:4860::1": false,
	} {
		if Contains(netip.MustParseAddr(a)) != want {
			t.Errorf("%s: %v", a, !want)
		}
	}
	if Contains(netip.Addr{}) {
		t.Error("no address is in the list")
	}
	if !Overlaps(netip.MustParsePrefix("104.0.0.0/8")) || Overlaps(netip.MustParsePrefix("9.0.0.0/8")) {
		t.Error("overlap")
	}
}
