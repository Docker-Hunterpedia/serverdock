package forward

import (
	"net/netip"
	"testing"
)

// A sender's address is all of a visitor that this package reads. However it is written, a
// refused range keeps it out and only a listed one lets it in.
func FuzzAllowed(f *testing.F) {
	f.Add([]byte{127, 0, 0, 1}, false)
	f.Add([]byte{192, 0, 2, 9}, true)
	f.Add([]byte{0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0xff, 0xff, 172, 18, 0, 2}, false)
	m := New(Options{})
	m.refuse = []netip.Prefix{netip.MustParsePrefix("172.16.0.0/12"), netip.MustParsePrefix("fd00::/8")}
	m.own = []netip.Addr{netip.MustParseAddr("127.0.0.1"), netip.MustParseAddr("192.0.2.1")}
	listed := []netip.Prefix{netip.MustParsePrefix("192.0.2.0/24"), netip.MustParsePrefix("172.18.0.0/16"), netip.MustParsePrefix("2001:db8::/32")}
	f.Fuzz(func(t *testing.T, raw []byte, isUDP bool) {
		a, ok := netip.AddrFromSlice(raw)
		if !ok {
			return
		}
		peer := a.Unmap() // as admit and datagram do
		p := &port{f: Forward{Proto: TCP, Allow: listed}}
		if isUDP {
			p.f.Proto = UDP
		}
		got := m.allowed(p, peer)
		in := func(l []netip.Prefix) bool {
			for _, x := range l {
				if x.Contains(peer) {
					return true
				}
			}
			return false
		}
		want := in(listed) && !in(m.refuse) && !(isUDP && (peer.IsLoopback() || peer == m.own[1]))
		if got != want {
			t.Errorf("%s udp=%t: %t", peer, isUDP, got)
		}
	})
}
