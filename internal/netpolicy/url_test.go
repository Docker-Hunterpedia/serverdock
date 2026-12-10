package netpolicy

import (
	"context"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"net/url"
	"strings"
	"testing"
	"time"
)

func TestCheckHTTPSURL(t *testing.T) {
	ok := []string{
		"https://github.com/owner/repo.git",
		"https://gitlab.example.com:8443/group/sub/repo",
		"https://8.8.8.8/repo.git",
		"https://[2606:4700::1111]/r.git",
	}
	for _, s := range ok {
		if _, err := CheckHTTPSURL(s); err != nil {
			t.Errorf("%s: %v", s, err)
		}
	}
	bad := []string{
		"",
		"http://github.com/o/r",
		"git://github.com/o/r",
		"ssh://git@github.com/o/r",
		"git@github.com:o/r.git",
		"https://user:token@github.com/o/r",
		"https://token@github.com/o/r",
		"https://github.com/o/r?x=1",
		"https://github.com/o/r#main",
		"https://github.com/o/r#main:sub",
		"https://github.com/o/r ",
		"https://github.com/o\\r",
		"https://localhost/r",
		"https://intranet/r",
		"https://169.254.169.254/latest",
		"https://127.0.0.1/r",
		"https://10.0.0.1/r",
		"https://[::1]/r",
		"https://[fd00:ec2::254]/r",
		"https://metadata.google.internal/x",
		"https://git.local/r",
		"https://github.com:0/r",
		"https://github.com:99999/r",
		"https://github.com:+443/r",
		"https://gïthub.com/r",
		"--upload-pack=x",
		"-https://github.com/o/r",
		"https://" + strings.Repeat("a", 600) + ".com/",
	}
	for _, s := range bad {
		if _, err := CheckHTTPSURL(s); err == nil {
			t.Errorf("%q accepted", s)
		} else if strings.Contains(err.Error(), "token") || (s != "" && strings.Contains(err.Error(), s)) {
			t.Errorf("%q: the error echoes the URL: %v", s, err)
		}
	}
}

// A name that answers with one public and one refused address is refused (the
// fetcher may pick either); no answer is refused too.
func TestCheckAllRefusesAnyBlockedAnswer(t *testing.T) {
	p := Policy{Own: []netip.Addr{ip("203.0.113.200")}, Nets: []netip.Prefix{netip.MustParsePrefix("172.18.0.0/16")}}
	for _, c := range []struct {
		name  string
		addrs []string
		ok    bool
	}{
		{"public", []string{"140.82.112.3"}, true},
		{"public v6", []string{"2606:50c0:8000::153"}, true},
		{"none", nil, false},
		{"metadata", []string{"169.254.169.254"}, false},
		{"rebinding answer mixes public and loopback", []string{"140.82.112.3", "127.0.0.1"}, false},
		{"mapped loopback", []string{"::ffff:127.0.0.1"}, false},
		{"docker network", []string{"172.18.0.5"}, false},
		{"own address", []string{"203.0.113.200"}, false},
		{"azure wire server", []string{"168.63.129.16"}, false},
	} {
		var as []netip.Addr
		for _, a := range c.addrs {
			as = append(as, ip(a))
		}
		err := p.CheckAll(as)
		if (err == nil) != c.ok {
			t.Errorf("%s: err = %v", c.name, err)
		}
	}
}

// The client never reaches a loopback address, neither directly nor through a redirect
// from a URL that looked fine, and never follows a redirect to http.
func TestHTTPClientRefusesRedirectToLoopback(t *testing.T) {
	hit := make(chan struct{}, 4)
	inner := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { hit <- struct{}{} }))
	defer inner.Close()
	c := Policy{}.HTTPClient(5 * time.Second)
	// Direct: the dialer refuses 127.0.0.1 whatever the URL check said.
	_, err := c.Get(inner.URL)
	if err == nil {
		t.Fatal("a loopback address was reached")
	}
	if !errors.Is(err, ErrNotPublic) && !strings.Contains(err.Error(), "not a public address") {
		t.Fatalf("unexpected error: %v", err)
	}
	// Through a redirect: the redirect check refuses an http target and a loopback
	// literal before any dial.
	req := &http.Request{URL: mustURL(t, "https://127.0.0.1/x")}
	if err := c.CheckRedirect(req, []*http.Request{{}}); err == nil {
		t.Fatal("a redirect to a loopback literal was allowed")
	}
	req = &http.Request{URL: mustURL(t, "http://example.com/x")}
	if err := c.CheckRedirect(req, []*http.Request{{}}); err == nil {
		t.Fatal("a redirect to http was allowed")
	}
	select {
	case <-hit:
		t.Fatal("the loopback server was reached")
	default:
	}
}

// DNS rebinding: whatever a name resolved to when it was checked, the dial is judged
// on the address actually dialled.
func TestDialerJudgesTheDialledAddress(t *testing.T) {
	d := Policy{}.Dialer(time.Second)
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	for _, a := range []string{"127.0.0.1:443", "[::1]:443", "169.254.169.254:80", "10.1.2.3:443", "[::ffff:127.0.0.1]:443"} {
		_, err := d.DialContext(ctx, "tcp", a)
		if err == nil || !errors.Is(err, ErrNotPublic) {
			var oe *net.OpError
			if !errors.As(err, &oe) || !errors.Is(oe.Err, ErrNotPublic) {
				t.Errorf("%s: err = %v, want the policy refusal", a, err)
			}
		}
	}
}

func mustURL(t *testing.T, s string) *url.URL {
	t.Helper()
	u, err := url.Parse(s)
	if err != nil {
		t.Fatal(err)
	}
	return u
}
