package domains

import (
	"strings"
	"testing"
	"unicode/utf8"
)

func TestNameRulesTable(t *testing.T) {
	long63 := strings.Repeat("a", 63)
	long64 := strings.Repeat("a", 64)
	// 4 labels of 61 + dots = 247; one more label makes it too long.
	l61 := strings.Repeat("b", 61)
	ok253 := l61 + "." + l61 + "." + l61 + "." + strings.Repeat("c", 61) + ".co" // 61*4+3+3 = 250
	tooLong := ok253 + ".abcd"                                                   // 255
	good := []struct{ in, ascii string }{
		{"example.com", "example.com"},
		{"  Example.COM  ", "example.com"},
		{"example.com.", "example.com"},
		{"app.example.com", "app.example.com"},
		{"a-b.example.com", "a-b.example.com"},
		{"1.example.com", "1.example.com"},
		{"bücher.de", "xn--bcher-kva.de"},
		{"BÜCHER.de", "xn--bcher-kva.de"},
		{"faß.de", "xn--fa-hia.de"},
		{"例え.jp", "xn--r8jz45g.jp"},
		{long63 + ".com", long63 + ".com"},
		{ok253, ok253},
		{"my.example.org", "my.example.org"},
		{"localhost.example.com", "localhost.example.com"}, // only the SUFFIX is reserved
		{"testing.com", "testing.com"},
		{"mylocal.com", "mylocal.com"},
		{"xn--zca.de", "xn--zca.de"},
		{"example.com\n", "example.com"},     // trimmed
		{"example.com\u200b", "example.com"}, // UTS 46 drops a zero-width space; the ASCII form is what is kept
		{"xn--zzz.com", "xn--zzz.com"},       // valid Punycode for a letter is a valid name
	}
	for _, c := range good {
		n, err := ParseName(c.in)
		if c.ascii == "" {
			if err == nil {
				t.Errorf("%q accepted as %q", c.in, n.ASCII)
			}
			continue
		}
		if err != nil {
			t.Errorf("%q refused: %v", c.in, err)
			continue
		}
		if n.ASCII != c.ascii {
			t.Errorf("%q -> %q, want %q", c.in, n.ASCII, c.ascii)
		}
		// Idempotent: the ASCII form parses to itself.
		if m, err := ParseName(n.ASCII); err != nil || m != n {
			t.Errorf("%q: ASCII form %q parses to %+v %v, want %+v", c.in, n.ASCII, m, err, n)
		}
	}
	bad := []string{
		"", " ", ".", "..", "com", "example", "example.com..", ".example.com", "a..b.com", "exa mple.com",
		"example.com/path", "example.com:443", "user@example.com", "http://example.com", "exa_mple.com", "-a.example.com",
		"a-.example.com", "a.-b.com", "*.example.com", "foo.*.example.com", "*", "1.2.3.4", "01.02.03.04", "[::1]", "::1",
		"2001:db8::1", "example.123", "a.b.5", "ab--cd.example.com", "{env.HOME}.example.com", "a{b}.example.com",
		"localhost", "a.localhost", "x.local", "nas.local", "app.internal", "a.test", "a.example", "a.invalid", "x.onion",
		"router.home.arpa", "home.arpa", long64 + ".com", tooLong, "exa\x00mple.com", "exa\tmple.com",
		"\u202eexample.com", "xn--.com", "xn--a.com", "ex ample.com", "xn--bcher-kva.example",
		strings.Repeat("a", MaxRawName+1) + ".com",
	}
	for _, in := range bad {
		if n, err := ParseName(in); err == nil {
			t.Errorf("%q accepted as %q", in, n.ASCII)
		} else if !IsNameError(err) {
			t.Errorf("%q: error %v is not a NameError", in, err)
		}
	}
}

// Refusal text is fixed wording: it never contains the input.
func TestNameRefusalsNeverEchoTheInput(t *testing.T) {
	for _, in := range []string{"{file./etc/shadow}.com", "secret-token-123", "a b c", "ZZZ-unique-marker-9\u0000.com"} {
		_, err := ParseName(in)
		if err == nil {
			continue
		}
		if strings.Contains(err.Error(), "unique-marker") || strings.Contains(err.Error(), "shadow") || strings.Contains(err.Error(), "secret-token") {
			t.Errorf("the refusal echoes the input: %q", err)
		}
	}
}

func TestAppDomainCannotBeAPanelHost(t *testing.T) {
	panel := []string{"Panel.Example.com", "203.0.113.7", "[2001:db8::1]:8443", "host.example.net.", "bad host", "Büro.Example.de"}
	for _, in := range []string{"panel.example.com", "PANEL.example.COM.", "host.example.net", "büro.example.de", "xn--bro-kka.example.de"} {
		if _, err := CheckAppDomain(in, panel); err == nil {
			t.Errorf("%q accepted although it is a --panel-host name", in)
		}
	}
	if n, err := CheckAppDomain("app.example.com", panel); err != nil || n.ASCII != "app.example.com" {
		t.Errorf("app.example.com: %v %v", n, err)
	}
	// With no panel hosts nothing is refused for that reason.
	if _, err := CheckAppDomain("panel.example.com", nil); err != nil {
		t.Error(err)
	}
}

func TestUnicodeAndASCIIFormsShownWhenTheyDiffer(t *testing.T) {
	n, err := ParseName("Bücher.Example.de")
	if err != nil {
		t.Fatal(err)
	}
	if !n.Differs() || n.Unicode != "bücher.example.de" || n.ASCII != "xn--bcher-kva.example.de" {
		t.Fatalf("%+v", n)
	}
	if got := n.Display(); got != "bücher.example.de (xn--bcher-kva.example.de)" {
		t.Errorf("display %q", got)
	}
	a, err := ParseName("Example.com")
	if err != nil {
		t.Fatal(err)
	}
	if a.Differs() || a.Display() != "example.com" || a.Unicode != "example.com" {
		t.Errorf("ASCII name: %+v %q", a, a.Display())
	}
}

func FuzzDomainName(f *testing.F) {
	for _, s := range []string{"example.com", "Example.COM.", "bücher.de", "xn--zca.de", "*.example.com", "1.2.3.4", "[::1]", "a..b", "-a.com",
		"exa mple.com", "xn--a.com", "例え.jp", "ab--cd.com", "{env.X}.com", "a.b.5", "example.com\n", strings.Repeat("a.", 200) + "com",
		"。example.com", "example。com", "ＥＸＡＭＰＬＥ．ＣＯＭ", "faß.de", "xn--fa-hia.de", "ǆ.com", "ä.com"} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, in string) {
		n, err := ParseName(in)
		if err != nil {
			if !IsNameError(err) {
				t.Fatalf("%q: error %v is not a NameError", in, err)
			}
			if n != (Name{}) {
				t.Fatalf("%q: a refusal returned a name %+v", in, n)
			}
			return
		}
		// Accepted: the ASCII form meets every rule on its own.
		if msg := checkASCIIName(n.ASCII, false); msg != "" {
			t.Fatalf("%q accepted as %q, which fails its own rules: %s", in, n.ASCII, msg)
		}
		if n.ASCII != strings.ToLower(n.ASCII) || strings.HasSuffix(n.ASCII, ".") || len(n.ASCII) > MaxNameLen {
			t.Fatalf("%q -> %q", in, n.ASCII)
		}
		for i := 0; i < len(n.ASCII); i++ {
			if c := n.ASCII[i]; c >= 0x80 || c == '{' || c == '}' || c == '*' || c == ' ' {
				t.Fatalf("%q -> %q has byte %q", in, n.ASCII, c)
			}
		}
		if !utf8.ValidString(n.Unicode) {
			t.Fatalf("%q: Unicode form is not UTF-8", in)
		}
		// Idempotent, and the Host normaliser agrees with it.
		if m, err := ParseName(n.ASCII); err != nil || m != n {
			t.Fatalf("%q -> %+v but its ASCII form parses to %+v %v", in, n, m, err)
		}
		if k, ok := NormaliseHost(n.ASCII); !ok || k != n.ASCII {
			t.Fatalf("%q -> %q but NormaliseHost gives %q %v", in, n.ASCII, k, ok)
		}
	})
}
