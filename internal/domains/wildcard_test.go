package domains

import (
	"strings"
	"testing"
)

// Plan 0041: one star as the whole first label, and nowhere else.
func TestParseDomainName(t *testing.T) {
	for in, want := range map[string]string{
		"*.example.com": "*.example.com", " *.Example.COM. ": "*.example.com", "*.apps.example.com": "*.apps.example.com",
		"*.bücher.de": "*.xn--bcher-kva.de", "app.example.com": "app.example.com",
	} {
		n, err := ParseDomainName(in)
		if err != nil || n.ASCII != want {
			t.Errorf("%q: %q %v, want %q", in, n.ASCII, err, want)
		}
	}
	long := strings.Repeat("a", 63)
	for _, in := range []string{"*", "*.", "*.com", "a.*.example.com", "*a.example.com", "a*.example.com", "*.*.example.com",
		"*..example.com", "*. example.com", "＊.example.com", "*。example.com", "**.example.com", "*.localhost", "*.home.arpa",
		"*.printer.local", "*.203.0.113.9", "*.[::1]", "example.com.*", "*." + long + "." + long + "." + long + "." + strings.Repeat("b", 58) + ".co"} {
		if n, err := ParseDomainName(in); err == nil {
			t.Errorf("%q accepted as %q", in, n.ASCII)
		}
	}
	// The strict rules stay strict: the panel domain, a redirect target and a Host header.
	if _, err := ParseName("*.example.com"); err == nil {
		t.Error("ParseName takes a star")
	}
	if _, err := CheckAppDomain("*.example.com", nil); err == nil {
		t.Error("CheckAppDomain takes a star")
	}
	if _, ok := NormaliseHost("*.example.com"); ok {
		t.Error("a Host header with a star")
	}
	if n, err := CheckAppDomainName("*.example.com", []string{"panel.example.com"}); err != nil || n.ASCII != "*.example.com" {
		t.Errorf("%+v %v", n, err)
	}
	if _, err := CheckAppDomainName("panel.example.com", []string{"panel.example.com"}); err == nil {
		t.Error("the panel's name")
	}
}

func TestLookupName(t *testing.T) {
	if got := LookupName("app.example.com"); got != "app.example.com" {
		t.Error(got)
	}
	a, b := LookupName("*.example.com"), LookupName("*.example.com")
	n, err := ParseName(a)
	if err != nil || n.ASCII != a || !strings.HasSuffix(a, ".example.com") || strings.Count(a, ".") != 2 || a == b {
		t.Errorf("%q %q %v", a, b, err)
	}
}

func FuzzParseDomainName(f *testing.F) {
	for _, s := range []string{"*.example.com", "example.com", "*.bücher.de", "*.*.a.b", "*.", "a.*.com", "*.xn--zca.de", "*.a.com:80"} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, raw string) {
		n, err := ParseDomainName(raw)
		if err != nil {
			return
		}
		if again, err := ParseDomainName(n.ASCII); err != nil || again != n {
			t.Fatalf("%q -> %+v, again %+v %v", raw, n, again, err)
		}
		if i := strings.LastIndexByte(n.ASCII, '*'); i > 0 || len(n.ASCII) > MaxNameLen {
			t.Fatalf("%q -> %q", raw, n.ASCII)
		}
	})
}
