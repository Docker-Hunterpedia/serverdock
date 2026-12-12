package registry

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"
)

// fakeNet routes every request of the client to an in-memory handler by host, and
// records which hosts the client built a connection rule for, with their allow_private.
type fakeNet struct {
	mu       sync.Mutex
	handlers map[string]http.Handler
	built    map[string]bool // host -> allowPrivate
	reqs     []string        // "host path?query" of every request
	auth     []string        // "host Authorization" of every request that had one
}

func newFakeNet() *fakeNet {
	return &fakeNet{handlers: map[string]http.Handler{}, built: map[string]bool{}}
}

type rtFunc func(*http.Request) (*http.Response, error)

func (f rtFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func (n *fakeNet) transport(host string, allowPrivate bool) http.RoundTripper {
	n.mu.Lock()
	n.built[host] = allowPrivate
	n.mu.Unlock()
	return rtFunc(func(r *http.Request) (*http.Response, error) {
		n.mu.Lock()
		h := n.handlers[strings.ToLower(r.URL.Host)]
		n.reqs = append(n.reqs, r.URL.Host+" "+r.URL.RequestURI())
		if a := r.Header.Get("Authorization"); a != "" {
			n.auth = append(n.auth, r.URL.Host+" "+a)
		}
		n.mu.Unlock()
		if h == nil {
			return nil, fmt.Errorf("no route to %s", r.URL.Host)
		}
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, r)
		return rec.Result(), nil
	})
}

type creds map[string]Cred

func (c creds) Credential(_ context.Context, key string) (Cred, error) { return c[key], nil }

func tagsBody(tags ...string) string {
	b, _ := json.Marshal(map[string]any{"name": "x", "tags": tags})
	return string(b)
}

func client(n *fakeNet, c creds) *Client {
	return &Client{Creds: c, Transport: n.transport, HostAddrs: func() ([]netip.Addr, error) { return nil, nil }}
}

func TestListTagsAnonymousFiltersAndStops(t *testing.T) {
	n := newFakeNet()
	n.handlers["reg.example.com"] = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v2/acme/api/tags/list" || r.URL.Query().Get("n") != "1000" || r.URL.Query().Get("last") != "1." {
			t.Errorf("request %s", r.URL.RequestURI())
		}
		fmt.Fprint(w, tagsBody("1.2.3", "1.2.4", "latest", "bad tag", "1.2.5-rc!", "2.0.0", "3.0.0"))
	})
	res, err := client(n, nil).ListTags(context.Background(), "reg.example.com/acme/api:1.2.3", ListOpts{
		Last: "1.", Keep: func(t string) bool { return t != "latest" }, Past: func(t string) bool { return strings.HasPrefix(t, "2.") || strings.HasPrefix(t, "3.") }})
	if err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(res.Tags, ","); got != "1.2.3,1.2.4" {
		t.Fatalf("tags %s", got)
	}
}

func TestBearerAndCredentialRules(t *testing.T) {
	registry := func(realm string) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Header.Get("Authorization") != "Bearer TOK" {
				w.Header().Set("Www-Authenticate", `Bearer realm="`+realm+`",service="reg",scope="repository:acme/api:pull"`)
				w.WriteHeader(401)
				return
			}
			fmt.Fprint(w, tagsBody("1.0.1"))
		})
	}
	realmHandler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("service") != "reg" || r.URL.Query().Get("scope") != "repository:acme/api:pull" {
			t.Errorf("realm query %s", r.URL.RawQuery)
		}
		fmt.Fprint(w, `{"token":"TOK"}`)
	})
	cred := creds{"reg.example.com": {Username: "u", Password: "secretpass1", AllowPrivate: true}, "auth.other.net": {Username: "o", Password: "otherpass1"}}

	// A realm on the registry's own host gets the credential.
	n := newFakeNet()
	n.handlers["reg.example.com"] = registry("https://reg.example.com/token")
	n.handlers["reg.example.com"] = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/token" {
			realmHandler(w, r)
			return
		}
		registry("https://reg.example.com/token").ServeHTTP(w, r)
	})
	if _, err := client(n, cred).ListTags(context.Background(), "reg.example.com/acme/api:1.0.0", ListOpts{}); err != nil {
		t.Fatal(err)
	}
	if !contains(n.auth, "reg.example.com Basic ") {
		t.Fatalf("the same-host realm got no credential: %v", n.auth)
	}

	// Another host's realm gets no credential of the registry, and is judged by its OWN
	// allow_private (false), not the registry's (true).
	n = newFakeNet()
	n.handlers["reg.example.com"] = registry("https://auth.other.net/token")
	n.handlers["auth.other.net"] = realmHandler
	if _, err := client(n, cred).ListTags(context.Background(), "reg.example.com/acme/api:1.0.0", ListOpts{}); err != nil {
		t.Fatal(err)
	}
	for _, a := range n.auth {
		if strings.HasPrefix(a, "auth.other.net ") {
			t.Fatalf("a foreign realm got an Authorization header: %v", n.auth)
		}
	}
	if allow, ok := n.built["auth.other.net"]; !ok || allow {
		t.Fatalf("realm connection rule: built %v allow %v (it must use its own row, false here)", ok, allow)
	}
	if !n.built["reg.example.com"] {
		t.Fatal("the registry's own row (allow_private) was not used for the registry")
	}
	// A realm that is not HTTPS is refused.
	n = newFakeNet()
	n.handlers["reg.example.com"] = registry("http://auth.other.net/token")
	if _, err := client(n, cred).ListTags(context.Background(), "reg.example.com/acme/api:1.0.0", ListOpts{}); err == nil || !strings.Contains(err.Error(), "not HTTPS") {
		t.Fatalf("an http realm: %v", err)
	}
}

func TestDockerHubPairAndBasic(t *testing.T) {
	n := newFakeNet()
	n.handlers["registry-1.docker.io"] = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v2/library/nginx/tags/list" {
			t.Errorf("hub path %s", r.URL.Path)
		}
		if r.Header.Get("Authorization") != "Bearer HUB" {
			w.Header().Set("Www-Authenticate", `Bearer realm="https://auth.docker.io/token",service="registry.docker.io"`)
			w.WriteHeader(401)
			return
		}
		fmt.Fprint(w, tagsBody("1.27.4"))
	})
	n.handlers["auth.docker.io"] = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { fmt.Fprint(w, `{"access_token":"HUB"}`) })
	res, err := client(n, creds{"docker.io": {Username: "hubuser", Password: "hubpassword"}}).ListTags(context.Background(), "nginx:1.27.3", ListOpts{})
	if err != nil || len(res.Tags) != 1 {
		t.Fatalf("%v %+v", err, res)
	}
	if !contains(n.auth, "auth.docker.io Basic ") {
		t.Fatalf("the Hub credential did not reach auth.docker.io: %v", n.auth)
	}

	// A Basic challenge: the credential goes to the registry's host.
	n = newFakeNet()
	n.handlers["reg.example.com"] = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if u, p, ok := r.BasicAuth(); !ok || u != "u" || p != "secretpass1" {
			w.Header().Set("Www-Authenticate", `Basic realm="r"`)
			w.WriteHeader(401)
			return
		}
		fmt.Fprint(w, tagsBody("1.0.1"))
	})
	if res, err := client(n, creds{"reg.example.com": {Username: "u", Password: "secretpass1"}}).ListTags(context.Background(), "reg.example.com/a/b:1.0.0", ListOpts{}); err != nil || len(res.Tags) != 1 {
		t.Fatalf("basic: %v %+v", err, res)
	}
	// The error text never carries the credential.
	if _, err := client(n, creds{"reg.example.com": {Username: "u", Password: "wrongpassw"}}).ListTags(context.Background(), "reg.example.com/a/b:1.0.0", ListOpts{}); err == nil || strings.Contains(err.Error(), "wrongpassw") {
		t.Fatalf("a refused credential: %v", err)
	}
}

func TestRedirectsAndLinks(t *testing.T) {
	n := newFakeNet()
	n.handlers["reg.example.com"] = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "https://evil.example.net/x", http.StatusFound)
	})
	if _, err := client(n, nil).ListTags(context.Background(), "reg.example.com/a/b:1.0.0", ListOpts{}); err == nil || !strings.Contains(err.Error(), "redirect") {
		t.Fatalf("a redirect: %v", err)
	}

	// Paging follows a same-host, same-path link only.
	for name, link := range map[string]string{
		"cross host": `<https://evil.example.net/v2/a/b/tags/list?n=1000&last=x>; rel="next"`,
		"other path": `</v2/other/tags/list?n=1000&last=x>; rel="next"`,
	} {
		n = newFakeNet()
		n.handlers["reg.example.com"] = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Link", link)
			fmt.Fprint(w, tagsBody("1.0.1"))
		})
		res, err := client(n, nil).ListTags(context.Background(), "reg.example.com/a/b:1.0.0", ListOpts{})
		if err != nil || res.Pages != 1 || len(n.reqs) != 1 {
			t.Fatalf("%s: %v pages %d requests %v", name, err, res.Pages, n.reqs)
		}
	}
	n = newFakeNet()
	n.handlers["reg.example.com"] = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("last") == "1.0.1" {
			fmt.Fprint(w, tagsBody("1.0.2"))
			return
		}
		w.Header().Set("Link", `</v2/a/b/tags/list?n=1000&last=1.0.1>; rel="next"`)
		fmt.Fprint(w, tagsBody("1.0.1"))
	})
	res, err := client(n, nil).ListTags(context.Background(), "reg.example.com/a/b:1.0.0", ListOpts{})
	if err != nil || strings.Join(res.Tags, ",") != "1.0.1,1.0.2" || res.Pages != 2 {
		t.Fatalf("paging: %v %+v", err, res)
	}
}

func TestCapsAndMalformedBodies(t *testing.T) {
	// A listing that never ends stops at MaxPages.
	n := newFakeNet()
	pages := 0
	n.handlers["reg.example.com"] = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		pages++
		w.Header().Set("Link", fmt.Sprintf(`</v2/a/b/tags/list?n=1000&last=1.%d>; rel="next"`, pages))
		fmt.Fprint(w, tagsBody(fmt.Sprintf("1.%d", pages)))
	})
	res, err := client(n, nil).ListTags(context.Background(), "reg.example.com/a/b:1.0.0", ListOpts{})
	if err != nil || res.Pages != MaxPages || res.Capped == "" {
		t.Fatalf("page cap: %v pages %d capped %q", err, res.Pages, res.Capped)
	}
	// More than MaxTags tags are cut.
	n = newFakeNet()
	n.handlers["reg.example.com"] = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var b strings.Builder
		b.WriteString(`{"tags":[`)
		for i := 0; i < MaxTags+10; i++ {
			if i > 0 {
				b.WriteByte(',')
			}
			fmt.Fprintf(&b, `"1.%d"`, i)
		}
		b.WriteString(`]}`)
		fmt.Fprint(w, b.String())
	})
	if res, err = client(n, nil).ListTags(context.Background(), "reg.example.com/a/b:1.0.0", ListOpts{}); err != nil || len(res.Tags) != MaxTags {
		t.Fatalf("tag cap: %v %d", err, len(res.Tags))
	}
	// A body past 1 MiB fails the listing; so do malformed ones.
	for name, body := range map[string]string{
		"big":       `{"tags":["1.0.1"` + strings.Repeat(` `, MaxBody) + `]}`,
		"not json":  `<html>`,
		"truncated": `{"tags":["1.0.1",`,
		"tags type": `{"tags":"1.0.1"}`,
		"array":     `["1.0.1"]`,
		"tag type":  `{"tags":[1]}`,
	} {
		n = newFakeNet()
		body := body
		n.handlers["reg.example.com"] = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { fmt.Fprint(w, body) })
		if _, err := client(n, nil).ListTags(context.Background(), "reg.example.com/a/b:1.0.0", ListOpts{}); err == nil {
			t.Errorf("%s: no error", name)
		}
	}
	// null tags: an empty repository, not an error.
	n = newFakeNet()
	n.handlers["reg.example.com"] = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { fmt.Fprint(w, `{"name":"a/b","tags":null}`) })
	if res, err := client(n, nil).ListTags(context.Background(), "reg.example.com/a/b:1.0.0", ListOpts{}); err != nil || len(res.Tags) != 0 {
		t.Fatalf("null tags: %v %+v", err, res)
	}
	// 404 and 401 give fixed texts.
	for code, want := range map[int]string{404: "does not list tags", 401: "sign-in", 500: "answered 500"} {
		n = newFakeNet()
		code := code
		n.handlers["reg.example.com"] = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(code) })
		if _, err := client(n, nil).ListTags(context.Background(), "reg.example.com/a/b:1.0.0", ListOpts{}); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("status %d: %v", code, err)
		}
	}
}

func TestRealDialRules(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { fmt.Fprint(w, tagsBody("1.0.1")) }))
	defer srv.Close()
	u, _ := url.Parse(srv.URL)
	ref := u.Host + "/a/b:1.0.0"
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	// Loopback without --allow-loopback-registry: https is tried and refused (no
	// listener speaks TLS, and the address is refused first).
	c := &Client{HostAddrs: func() ([]netip.Addr, error) { return nil, nil }}
	if _, err := c.ListTags(ctx, ref, ListOpts{}); err == nil {
		t.Fatal("a loopback registry was reached without the flag")
	}
	// With the flag, plain HTTP on loopback is allowed.
	c.AllowLoopback = true
	res, err := c.ListTags(ctx, ref, ListOpts{})
	if err != nil || len(res.Tags) != 1 {
		t.Fatalf("loopback with the flag: %v %+v", err, res)
	}
	// This host's own address is refused unless allow_private; loopback stays allowed by
	// the flag alone, so a HostAddrs entry that equals the loopback address is the test of
	// the "own address" rule only when private is false and loopback is not covered.
	c.HostAddrs = func() ([]netip.Addr, error) { return nil, fmt.Errorf("no interfaces") }
	if _, err := c.ListTags(ctx, ref, ListOpts{}); err == nil {
		t.Fatal("a failed read of this host's own addresses still dialled")
	}
	// Plain HTTP for a non-loopback registry is never used: the scheme is https.
	h, _ := resolveRef("reg.example.com/a/b", true)
	if !h.https {
		t.Fatal("a public registry resolved to plain http")
	}
}

func TestParseChallengeAndLinkFuzzish(t *testing.T) {
	s, p := parseChallenge(`Bearer realm="https://a/token", service="x,y" ,scope="repository:a/b:pull,push"`)
	if s != "Bearer" || p["realm"] != "https://a/token" || p["service"] != "x,y" || p["scope"] != "repository:a/b:pull,push" {
		t.Fatalf("%q %v", s, p)
	}
	for _, in := range []string{"", "Bearer", `Bearer realm=`, `Bearer realm="`, `Bearer ,,,=,"`, strings.Repeat(`a="b",`, 100)} {
		parseChallenge(in) // must not panic or loop
	}
	if _, ok := nextLink(`<//evil.net/v2/a/b/tags/list>; rel="next"`, hostRef{host: "reg.example.com", path: "a/b", https: true}); ok {
		t.Fatal("a scheme-relative link to another host was followed")
	}
	if _, ok := nextLink(`<http://reg.example.com/v2/a/b/tags/list?last=1>; rel="next"`, hostRef{host: "reg.example.com", path: "a/b", https: true}); ok {
		t.Fatal("a downgrade to http was followed")
	}
}

func FuzzTagList(f *testing.F) {
	f.Add(`{"name":"a","tags":["1.0.1","latest"]}`)
	f.Add(`{"tags":null}`)
	f.Add(`{"tags":[`)
	f.Add(`[]`)
	f.Fuzz(func(t *testing.T, body string) {
		tags, _, err := decodeTags(strings.NewReader(body), ListOpts{}, 100)
		if err != nil && tags != nil {
			t.Fatal("tags with an error")
		}
		for _, tag := range tags {
			if !validTag(tag) {
				t.Fatalf("invalid tag kept: %q", tag)
			}
		}
		if len(tags) > 100 {
			t.Fatal("room exceeded")
		}
	})
}

func contains(list []string, prefix string) bool {
	for _, s := range list {
		if strings.HasPrefix(s, prefix) {
			return true
		}
	}
	return false
}

// The service's time limit keeps the tags found so far and says the listing is incomplete.
func TestServiceTimeoutKeepsTheTagsSoFar(t *testing.T) {
	calls := 0
	c := &Client{HostAddrs: func() ([]netip.Addr, error) { return nil, nil }, Transport: func(string, bool) http.RoundTripper {
		return rtFunc(func(r *http.Request) (*http.Response, error) {
			calls++
			if calls == 1 {
				rec := httptest.NewRecorder()
				rec.Header().Set("Link", `</v2/a/b/tags/list?n=1000&last=1.1>; rel="next"`)
				fmt.Fprint(rec, tagsBody("1.1"))
				return rec.Result(), nil
			}
			<-r.Context().Done()
			return nil, r.Context().Err()
		})
	}}
	ctx, cancel := context.WithTimeout(context.Background(), 150*time.Millisecond)
	defer cancel()
	res, err := c.ListTags(ctx, "reg.example.com/a/b:1.0.0", ListOpts{})
	if err != nil || strings.Join(res.Tags, ",") != "1.1" || !strings.Contains(res.Capped, "time limit") {
		t.Fatalf("%v %v %q", err, res.Tags, res.Capped)
	}
	// With no tags yet it is a failure, not an empty answer.
	calls = 1
	ctx2, cancel2 := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel2()
	if _, err := c.ListTags(ctx2, "reg.example.com/a/b:1.0.0", ListOpts{}); err == nil {
		t.Fatal("a listing with no tags that timed out was not an error")
	}
}
