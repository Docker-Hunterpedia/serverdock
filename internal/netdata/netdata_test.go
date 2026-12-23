package netdata

import (
	"errors"
	"net/netip"
	"testing"
)

func TestFake(t *testing.T) {
	a := netip.MustParseAddr("192.0.2.7")
	var s Source = Fake{Country: {a: {Country: "DE"}}}
	if got, err := s.Lookup(Country, netip.MustParseAddr("::ffff:192.0.2.7")); err != nil || got.Country != "DE" {
		t.Errorf("%+v %v", got, err)
	}
	if got, err := s.Lookup(Country, netip.MustParseAddr("192.0.2.8")); err != nil || got != (Answer{}) {
		t.Errorf("unknown: %+v %v", got, err)
	}
	if _, err := s.Lookup(Tor, a); !errors.Is(err, ErrUnavailable) {
		t.Errorf("no data: %v", err)
	}
}
