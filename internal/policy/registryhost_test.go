package policy

import (
	"strings"
	"testing"
)

func TestRegistryKeyIsTheHostParseRefProduces(t *testing.T) {
	good := map[string]string{
		"ghcr.io":                  "ghcr.io",
		"GHCR.IO":                  "ghcr.io",
		"reg.example.com:5000":     "reg.example.com:5000",
		"Reg.Example.com:5000":     "reg.example.com:5000",
		"localhost":                "localhost",
		"localhost:5000":           "localhost:5000",
		"10.0.0.5:5000":            "10.0.0.5:5000",
		"[2001:db8::1]:5000":       "[2001:db8::1]:5000",
		"docker.io":                HubKey,
		"index.docker.io":          HubKey,
		"registry-1.docker.io":     HubKey,
		"INDEX.DOCKER.IO":          HubKey,
		"registry.example.com:443": "registry.example.com:443", // the port is kept as written: the key matches a reference that writes it
	}
	for in, want := range good {
		got, err := RegistryKey(in)
		if err != nil || got != want {
			t.Errorf("%q: got %q, %v; want %q", in, got, err, want)
		}
		// The key is what ParseRef gives for a reference on that host (lowercased).
		if want != HubKey {
			r, err := ParseRef(in + "/app:1")
			if err != nil || toLowerASCII(r.Host) != got {
				t.Errorf("%q: ParseRef host %q is not the key %q", in, r.Host, got)
			}
		}
	}
	bad := []string{"", "myregistry", "A", "Myregistry", "HOST", "https://ghcr.io", "ghcr.io/", "ghcr.io/acme", "ghcr.io:", "ghcr.io:0", "ghcr.io:99999", "a b.io",
		"ghcr.io@sha256:" + hex64, "x.io:5000:1", "-a.io", "a..io", "169.254.43518", "[::1", "ghcr.io\x00", "ghcr.io\n", "名前.io"}
	for _, in := range bad {
		if got, err := RegistryKey(in); err == nil {
			t.Errorf("%q accepted as %q", in, got)
		}
	}
}

const hex64 = "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"

func toLowerASCII(s string) string {
	b := []byte(s)
	for i, c := range b {
		if c >= 'A' && c <= 'Z' {
			b[i] = c + 32
		}
	}
	return string(b)
}

func TestIsHubHost(t *testing.T) {
	for _, h := range []string{"", "docker.io", "Index.Docker.IO", "registry-1.docker.io"} {
		if !IsHubHost(h) {
			t.Errorf("%q is Docker Hub", h)
		}
	}
	for _, h := range []string{"ghcr.io", "docker.io:5000", "registry.hub.docker.com", "notdocker.io"} {
		if IsHubHost(h) {
			t.Errorf("%q is not a Docker Hub name", h)
		}
	}
}

func TestRegistryHostName(t *testing.T) {
	for in, want := range map[string]string{"ghcr.io": "ghcr.io", "reg:5000": "reg", "[::1]:5000": "::1", "[2001:db8::1]": "2001:db8::1", "10.0.0.5:1": "10.0.0.5"} {
		if got, ok := RegistryHostName(in); !ok || got != want {
			t.Errorf("%q: %q %v", in, got, ok)
		}
	}
	for _, in := range []string{"", "[::1", "reg:"} {
		if _, ok := RegistryHostName(in); ok {
			t.Errorf("%q parsed", in)
		}
	}
}

func FuzzRegistryKey(f *testing.F) {
	for _, s := range []string{"A", "ghcr.io", "Reg.Example:5000", "localhost:5000", "[::1]:5000", "10.0.0.5:5000", "docker.io", "INDEX.docker.io", "a/b", "https://x.io", "x.io:0", "", "名.io", "a..b", "x.io\x00", strings.Repeat("a", 300)} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, in string) {
		key, err := RegistryKey(in)
		if err != nil {
			return
		}
		// What is accepted is a host exactly as ParseRef reads it, lowercase, and a key is a fixed point.
		if key != strings.ToLower(key) || len(key) > 261 || strings.ContainsAny(key, "/@ \t\r\n\x00") {
			t.Fatalf("%q gave the key %q", in, key)
		}
		again, err := RegistryKey(key)
		if err != nil || again != key {
			t.Fatalf("%q: key %q is not a fixed point (%q, %v)", in, key, again, err)
		}
		if key != HubKey {
			r, err := ParseRef(key + "/app:1")
			if err != nil || strings.ToLower(r.Host) != key {
				t.Fatalf("%q: ParseRef reads %q for key %q (%v)", in, r.Host, key, err)
			}
		}
		if _, ok := RegistryHostName(key); !ok {
			t.Fatalf("%q: key %q has no host name", in, key)
		}
	})
}
