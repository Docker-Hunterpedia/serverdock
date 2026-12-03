package domains

import (
	"strings"
	"testing"
)

func TestHostNormalisationTable(t *testing.T) {
	ok := []struct{ in, want string }{
		{"example.com", "example.com"},
		{"Example.COM", "example.com"},
		{"example.com:443", "example.com"},
		{"EXAMPLE.com:8443", "example.com"},
		{"example.com.", "example.com"},
		{"example.com.:443", "example.com"},
		{"example.com:", "example.com"},
		{"example.com:0", "example.com"},
		{"example.com:65535", "example.com"},
		{"UP.example.com", "up.example.com"},
		{"a-b.c.example.com", "a-b.c.example.com"},
		{"localhost", "localhost"},
		{"localhost:8080", "localhost"},
		{"xn--bcher-kva.de", "xn--bcher-kva.de"},
		{"203.0.113.5", "203.0.113.5"},
		{"203.0.113.5:443", "203.0.113.5"},
		{"127.0.0.1:8080", "127.0.0.1"},
		{"[::1]", "[::1]"},
		{"[::1]:443", "[::1]"},
		{"[::1]:", "[::1]"},
		{"[2001:DB8::1]:8443", "[2001:db8::1]"},
		{"[2001:0db8:0000:0000:0000:0000:0000:0001]", "[2001:db8::1]"},
		{"[::ffff:1.2.3.4]", "[::ffff:1.2.3.4]"},
	}
	for _, c := range ok {
		got, good := NormaliseHost(c.in)
		if !good || got != c.want {
			t.Errorf("%q -> %q %v, want %q", c.in, got, good, c.want)
			continue
		}
		if again, good := NormaliseHost(got); !good || again != got {
			t.Errorf("%q: the key %q is not stable (%q %v)", c.in, got, again, good)
		}
	}
	bad := []string{
		"", " ", ".", "..", ":", ":443", "[", "[]", "[::1", "[::1]x", "[::1]:99999", "[::1]:abc", "[::1]:443:1", "::1", "2001:db8::1",
		"example.com:99999", "example.com:65536", "example.com:abc", "example.com:443:80", "example.com:-1", "example.com:1 2",
		"exa mple.com", "example.com ", " example.com", "example.com\n", "example.com\r\n", "example.com\x00", "example.com\t",
		"bücher.de", "例え.jp", "example.com\u200b", "example.com\x7f", "user@example.com", "example.com/path", "example.com?x",
		"example.com#x", "a..b.com", ".example.com", "example.com..", "exa_mple.com", "{env.X}", "a{b}.com", "*.example.com",
		"[fe80::1%25eth0]", "[fe80::1%eth0]", "[1.2.3.4]", "1.2.3", "1.2.3.4.5", "01.2.3.4", "0x7f.0.0.1", "300.1.1.1", "a.b.5",
		"1.2.3.04", "999999999", "[::1]:443/x", strings.Repeat("a", 64) + ".com", strings.Repeat("a.", 150) + "com",
		strings.Repeat("a", 400),
	}
	for _, in := range bad {
		if got, good := NormaliseHost(in); good {
			t.Errorf("%q accepted as %q", in, got)
		}
	}
	// The longest name still fits.
	l := strings.Repeat("a", 61)
	long := l + "." + l + "." + l + "." + strings.Repeat("c", 61) + ".co"
	if got, good := NormaliseHost(long + ":443"); !good || got != long {
		t.Errorf("the longest name: %v", good)
	}
}

func FuzzHostNormalise(f *testing.F) {
	for _, s := range []string{"example.com", "Example.COM:443", "example.com.", "[::1]:443", "[2001:DB8::1]", "::1", "1.2.3.4:80", "bücher.de",
		"a b", "example.com:abc", "[fe80::1%eth0]", "01.2.3.4", "[::ffff:1.2.3.4]:1", "exa\x00mple.com", "a..b", ".", "[", "]", ":",
		strings.Repeat("a", 300), "xn--zca.de.", "UP.example.com", "{file.x}", "a@b", "[1.2.3.4]"} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, in string) {
		key, ok := NormaliseHost(in)
		if !ok {
			if key != "" {
				t.Fatalf("%q: !ok returned %q", in, key)
			}
			return
		}
		if key == "" || len(key) > MaxNameLen+2 {
			t.Fatalf("%q -> %q", in, key)
		}
		for i := 0; i < len(key); i++ {
			c := key[i]
			if c >= 0x80 || c <= 0x20 || c == 0x7f || (c >= 'A' && c <= 'Z') || c == '{' || c == '}' || c == '@' || c == '/' {
				t.Fatalf("%q -> %q has byte %q", in, key, c)
			}
		}
		if strings.HasSuffix(key, ".") || strings.Contains(key, "..") {
			t.Fatalf("%q -> %q has a dot problem", in, key)
		}
		// No port: a colon is only inside an IPv6 literal.
		if strings.Contains(key, ":") && !(strings.HasPrefix(key, "[") && strings.HasSuffix(key, "]")) {
			t.Fatalf("%q -> %q keeps a port", in, key)
		}
		// Stable.
		if again, ok := NormaliseHost(key); !ok || again != key {
			t.Fatalf("%q -> %q, then %q %v", in, key, again, ok)
		}
		// The same key whatever the case or an added port or trailing dot (names only).
		if !strings.HasPrefix(key, "[") {
			for _, v := range []string{strings.ToUpper(key), key + ":443", key + ".", key + ".:8080"} {
				if got, ok := NormaliseHost(v); !ok || got != key {
					t.Fatalf("%q -> %q but %q -> %q %v", in, key, v, got, ok)
				}
			}
		}
	})
}
