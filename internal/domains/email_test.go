package domains

import (
	"strings"
	"testing"
)

func TestCheckEmailAccepts(t *testing.T) {
	for in, want := range map[string]string{
		"admin@example.org":        "admin@example.org",
		"a.b+tag_x-y@Example.ORG":  "a.b+tag_x-y@example.org",
		"ops@mail.sub.example.com": "ops@mail.sub.example.com",
		"X@a-b.example.org":        "X@a-b.example.org",
	} {
		got, err := CheckEmail(in)
		if err != nil || got != want {
			t.Errorf("%q: %q, %v (want %q)", in, got, err, want)
		}
	}
}

// Everything the plan names as refused (D9 (a)): braces, CR and LF, over 254
// characters, several addresses, non-ASCII; and the other shapes that smuggle meaning
// into a mailto: URL or a Caddy placeholder.
func TestCheckEmailRefuses(t *testing.T) {
	long := strings.Repeat("a", 60) + "@" + strings.Repeat("b", 63) + "." + strings.Repeat("c", 63) + "." + strings.Repeat("d", 63) + "." + strings.Repeat("e", 63) + ".com"
	for name, in := range map[string]string{
		"empty":                 "",
		"brace in local":        "{file.x}@example.org",
		"brace in domain":       "a@{env.X}.example.org",
		"placeholder whole":     "{file./var/lib/serverdock/keys/master.key}",
		"close brace only":      "a}@example.org",
		"CR":                    "a@example.org\r",
		"LF":                    "a@example.org\n",
		"CRLF inside":           "a@example.org\r\nBcc: x@example.org",
		"LF in local":           "a\nb@example.org",
		"over 254":              long,
		"two addresses comma":   "a@example.org,b@example.org",
		"two addresses space":   "a@example.org b@example.org",
		"two ats":               "a@b@example.org",
		"semicolon":             "a@example.org;b@example.org",
		"display name":          "Admin <a@example.org>",
		"angle brackets":        "<a@example.org>",
		"comment":               "a(comment)@example.org",
		"quoted local":          `"a b"@example.org`,
		"non-ASCII local":       "ü@example.org",
		"non-ASCII domain":      "a@exämple.org",
		"question mark":         "a?subject=x@example.org",
		"percent":               "a%40b@example.org",
		"no at":                 "example.org",
		"no local":              "@example.org",
		"no domain":             "a@",
		"one label":             "a@localhost",
		"IP literal":            "a@[127.0.0.1]",
		"bare IP":               "a@192.0.2.1",
		"reserved suffix":       "a@host.internal",
		"leading dot local":     ".a@example.org",
		"trailing dot local":    "a.@example.org",
		"double dot local":      "a..b@example.org",
		"leading dot domain":    "a@.example.org",
		"trailing dot domain":   "a@example.org.",
		"double dot domain":     "a@example..org",
		"leading space":         " a@example.org",
		"trailing space":        "a@example.org ",
		"tab":                   "a@example.org\t",
		"NUL":                   "a@example.org\x00",
		"local over 64":         strings.Repeat("a", 65) + "@example.org",
		"hyphen-leading domain": "a@-example.org",
		"underscore in domain":  "a@ex_ample.org",
		"mailto prefix":         "mailto:a@example.org",
		"slash":                 "a/b@example.org",
		"backslash":             `a\b@example.org`,
		"pipe":                  "a|b@example.org",
	} {
		if got, err := CheckEmail(in); err == nil {
			t.Errorf("%s: %q accepted as %q", name, in, got)
		}
	}
}

func TestCheckEmailRefusalNeverEchoesTheInput(t *testing.T) {
	secret := "{file./var/lib/serverdock/keys/master.key}"
	_, err := CheckEmail(secret)
	if err == nil || strings.Contains(err.Error(), "master") || strings.ContainsAny(err.Error(), "{}") {
		t.Fatalf("%v", err)
	}
}

// FuzzEmail: whatever CheckEmail accepts holds none of the characters that mean
// something to Caddy or to a mailto: URL, fits the limit, is stable, and parses back to
// itself.
func FuzzEmail(f *testing.F) {
	for _, s := range []string{"admin@example.org", "{file.x}@example.org", "a@b.c\r\n", "a@example.org,b@example.org", "ü@example.org", "a@EXAMPLE.org", strings.Repeat("a", 300)} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, s string) {
		got, err := CheckEmail(s)
		if err != nil {
			return
		}
		if len(got) > MaxEmail || strings.ContainsAny(got, "{}\r\n\x00 \t,;<>()\"?%/\\|[]:") {
			t.Fatalf("%q accepted as %q", s, got)
		}
		for i := 0; i < len(got); i++ {
			if got[i] >= 0x7f || got[i] < 0x20 {
				t.Fatalf("%q accepted as %q", s, got)
			}
		}
		if again, err := CheckEmail(got); err != nil || again != got {
			t.Fatalf("not stable: %q -> %q -> %q, %v", s, got, again, err)
		}
	})
}
