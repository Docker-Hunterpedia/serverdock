package domains

import "testing"

// A private name is an app domain (served with the internal CA's certificate) and nothing else.
func TestPrivateNames(t *testing.T) {
	for _, name := range []string{"wiki.corp.internal", "nas.lan", "printer.local", "tv.home.arpa"} {
		if n, err := ParseDomainName(name); err != nil || n.ASCII != name || !Private(n.ASCII) {
			t.Errorf("%s: %v %v", name, n, err)
		}
	}
	// ParseName guards the panel domain, redirect targets and Host headers: it stays as it was.
	for _, name := range []string{"wiki.corp.internal", "printer.local", "tv.home.arpa"} {
		if _, err := ParseName(name); err == nil {
			t.Errorf("ParseName takes %s", name)
		}
	}
	for _, name := range []string{"*.corp.internal", "internal", "home.arpa", "a.localhost", "a.test", "a.example", "a.invalid", "a.onion"} {
		if _, err := ParseDomainName(name); err == nil {
			t.Errorf("%s is taken", name)
		}
	}
	if Private("example.com") || Private("internal.example.com") || Private("lan") {
		t.Error("a public name counts as private")
	}
}
