package edgepolicy

import (
	"net/netip"
	"slices"
	"strings"
	"testing"
)

func TestBanAddress(t *testing.T) {
	for in, want := range map[string]string{"192.0.2.7": "192.0.2.7/32", "::ffff:192.0.2.7": "192.0.2.7/32",
		"2001:db8:1:2:3:4:5:6": "2001:db8:1:2::/64", "fe80::1%eth0": "fe80::/64"} {
		if got := BanAddress(netip.MustParseAddr(in)); got != want {
			t.Errorf("%s: %s", in, got)
		}
	}
	if BanAddress(netip.Addr{}) != "" {
		t.Error("no address")
	}
	ok := BanKey{Service: 3, Domain: "a.example.com", Address: "192.0.2.7/32"}
	if err := ok.Validate(); err != nil {
		t.Fatal(err)
	}
	for _, bad := range []BanKey{{Address: "192.0.2.7/32"}, {Service: 1, Address: "192.0.2.7"}, {Service: 1, Address: "192.0.2.0/24"},
		{Service: 1, Address: "2001:db8::1/64"}, {Service: 1, Domain: "a|b", Address: "192.0.2.7/32"}} {
		if bad.Validate() == nil {
			t.Errorf("%+v", bad)
		}
	}
}

// A page continues after a key, so bans that come and go neither repeat nor hide one.
func TestCursorSurvivesChanges(t *testing.T) {
	key := func(s int64, a string) BanKey { return BanKey{Service: s, Address: a} }
	list := []BanKey{key(1, "192.0.2.1/32"), key(1, "192.0.2.5/32"), key(2, "192.0.2.3/32")}
	after, err := ParseCursor(list[1].Cursor())
	if err != nil || after != list[1] {
		t.Fatalf("%+v %v", after, err)
	}
	list = []BanKey{key(1, "192.0.2.2/32"), key(2, "192.0.2.3/32")} // the first two ended, one came
	i := slices.IndexFunc(list, func(k BanKey) bool { return k.Compare(after) > 0 })
	if i != 1 {
		t.Errorf("the next page starts at %d", i)
	}
	for _, bad := range []string{"x", "1|a", "0||192.0.2.1/32", "1||nonsense"} {
		if _, err := ParseCursor(bad); err == nil {
			t.Error(bad)
		}
	}
	if k, err := ParseCursor(""); err != nil || k != (BanKey{}) {
		t.Error("the start")
	}
}

func TestVisitorText(t *testing.T) {
	got := VisitorText("a\x1b[31m\r\n" + strings.Repeat("x", 400))
	if len(got) > 200 || strings.ContainsAny(got, "\x1b\r\n") {
		t.Errorf("%q", got)
	}
}
