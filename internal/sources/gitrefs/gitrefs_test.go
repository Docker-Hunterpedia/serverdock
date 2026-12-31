package gitrefs

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"

	"github.com/Docker-Hunterpedia/serverdock/internal/build"
)

const (
	sha    = "1111111111111111111111111111111111111111"
	secret = "tok-SENTINEL-5512"
)

// host is a TLS server that every host name of a request reaches.
func host(t *testing.T, h http.HandlerFunc) *http.Client {
	t.Helper()
	srv := httptest.NewTLSServer(h)
	t.Cleanup(srv.Close)
	c := srv.Client()
	tr := c.Transport.(*http.Transport)
	tr.TLSClientConfig.InsecureSkipVerify = true //nolint:gosec // the test's own server, under other names
	tr.DialContext = func(ctx context.Context, network, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, network, srv.Listener.Addr().String())
	}
	return c
}

func lines(l ...string) []byte {
	var b bytes.Buffer
	for _, s := range l {
		pkt(&b, s+"\n")
	}
	b.WriteString("0000")
	return b.Bytes()
}

func repo(t *testing.T, raw string) build.Repo {
	t.Helper()
	r, err := build.ParseRepoURL(raw)
	if err != nil {
		t.Fatal(err)
	}
	return r
}

func TestRefsAsksForTheBranchesAndReadsOnlyThose(t *testing.T) {
	var got, auth, path, proto string
	hc := host(t, func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		got, auth, path, proto = string(b), r.Header.Get("Authorization"), r.URL.Path, r.Header.Get("Git-Protocol")
		_, _ = w.Write(lines(sha+" refs/heads/main", strings.Repeat("2", 40)+" refs/heads/maintenance", "ERRnot refs/tags/x"))
	})
	out, err := Refs(context.Background(), hc, repo(t, "https://git.example.com/o/r"), "u", secret, []string{"main", "gone", "bad..name"})
	if err != nil || len(out) != 1 || out["main"] != sha {
		t.Fatalf("%v %v", out, err)
	}
	want := "0014command=ls-refs\n0001001fref-prefix refs/heads/main\n001fref-prefix refs/heads/gone\n0000"
	if got != want || path != "/o/r.git/git-upload-pack" || proto != "version=2" || !strings.HasPrefix(auth, "Basic ") {
		t.Fatalf("asked %q at %s (%s, %s)", got, path, proto, auth)
	}
}

func TestRefsAnswersThatAreNoAnswer(t *testing.T) {
	good := lines(sha + " refs/heads/main")
	for name, c := range map[string]struct {
		status int
		header map[string]string
		body   []byte
		want   error
	}{
		"cut, no end mark": {200, nil, good[:len(good)-4], ErrBadAnswer},
		"cut in a line":    {200, nil, good[:20], ErrBadAnswer},
		"not packet lines": {200, nil, []byte("<html>" + secret), ErrBadAnswer},
		"too long":         {200, nil, append(bytes.Repeat([]byte("0009ab c\n"), maxAnswer/9+1), "0000"...), ErrBadAnswer},
		"large headers":    {200, map[string]string{"X-Big": strings.Repeat("a", maxAnswer)}, good, ErrBadAnswer},
		"an error line":    {200, nil, lines("ERR " + secret), ErrBadAnswer},
		"sha-256":          {200, nil, lines(strings.Repeat("a", 64) + " refs/heads/main"), ErrBadAnswer},
		"upper case":       {200, nil, lines(strings.Repeat("A", 40) + " refs/heads/main"), ErrBadAnswer},
		"moved":            {301, map[string]string{"Location": "https://evil.example/x"}, nil, ErrMoved},
		"temporary":        {307, map[string]string{"Location": "https://evil.example/x"}, nil, ErrMoved},
		"unauthorised":     {401, nil, []byte(secret), ErrRefused},
		"forbidden":        {403, nil, nil, ErrRefused},
		"forbidden, wait":  {403, map[string]string{"Retry-After": "60"}, nil, ErrBusy},
		"too many":         {429, nil, nil, ErrBusy},
		"not found":        {404, nil, []byte(secret), ErrNotFound},
		"the host's error": {503, nil, nil, ErrNoAnswer},
		"another 4xx":      {400, nil, nil, ErrBadAnswer},
	} {
		asked := 0
		hc := host(t, func(w http.ResponseWriter, r *http.Request) {
			asked++
			if r.URL.Path == "/elsewhere" {
				t.Error("a redirect was followed")
			}
			for k, v := range c.header {
				w.Header().Set(k, v)
			}
			w.WriteHeader(c.status)
			_, _ = w.Write(c.body)
		})
		out, err := Refs(context.Background(), hc, repo(t, "https://git.example.com/o/r.git"), "u", secret, []string{"main"})
		if !errors.Is(err, c.want) || out != nil || asked != 1 {
			t.Errorf("%s: %v %v after %d requests, want %v", name, out, err, asked, c.want)
		}
		if err != nil && strings.Contains(err.Error(), secret) {
			t.Errorf("%s: the error holds the secret", name)
		}
	}
	hc := host(t, func(http.ResponseWriter, *http.Request) {})
	hc.Transport.(*http.Transport).DialContext = func(context.Context, string, string) (net.Conn, error) { return nil, errors.New(secret) }
	if _, err := Refs(context.Background(), hc, repo(t, "https://git.example.com/o/r.git"), "", "", []string{"main"}); !errors.Is(err, ErrNoAnswer) || strings.Contains(err.Error(), secret) {
		t.Fatalf("no connection: %v", err)
	}
}

// The saved form of an address is tried once when the host refuses the one with ".git".
func TestRefsTriesTheSavedAddressOnce(t *testing.T) {
	for name, c := range map[string]struct {
		withGit, saved int
		want           error
	}{
		"only the saved form works":       {404, 200, nil},
		"saved form only adds .git":       {404, 301, ErrNotFound},
		"moved, the saved form too":       {301, 301, ErrMoved},
		"the host drops .git by redirect": {301, 200, nil},
		"neither is there":                {404, 404, ErrNotFound},
	} {
		asked := 0
		hc := host(t, func(w http.ResponseWriter, r *http.Request) {
			asked++
			status := c.saved
			if strings.Contains(r.URL.Path, ".git/") {
				status = c.withGit
			}
			w.Header().Set("Location", "https://git.example.com/x")
			w.WriteHeader(status)
			if status == 200 {
				_, _ = w.Write(lines(sha + " refs/heads/main"))
			}
		})
		out, err := Refs(context.Background(), hc, repo(t, "https://git.example.com/o/r"), "", "", []string{"main"})
		if !errors.Is(err, c.want) || (c.want == nil && out["main"] != sha) || asked != 2 {
			t.Errorf("%s: %v %v after %d, want %v", name, out, err, asked, c.want)
		}
	}
}

func TestLookupAsksEachHostsAPI(t *testing.T) {
	var at, auth string
	hc := host(t, func(w http.ResponseWriter, r *http.Request) {
		at = r.Host + r.URL.EscapedPath()
		auth = r.Header.Get("Authorization") + r.Header.Get("PRIVATE-TOKEN")
		switch {
		case strings.HasPrefix(r.URL.Path, "/api/v4/"):
			_, _ = w.Write([]byte(`{"id":7,"path_with_namespace":"group/sub/r"}`))
		case strings.HasPrefix(r.URL.Path, "/2.0/"):
			_, _ = w.Write([]byte(`{"uuid":"{u-1}","full_name":"o/r"}`))
		default:
			_, _ = w.Write([]byte(`{"id":9,"full_name":"o/r"}`))
		}
	})
	for _, c := range []struct {
		provider, url, token, at, auth string
		want                           Identity
	}{
		{"gitlab", "https://gitlab.example.com/group/sub/r.git", secret, "gitlab.example.com/api/v4/projects/group%2Fsub%2Fr", secret, Identity{"7", "group/sub/r"}},
		{"gitea", "https://git.example.com:8443/o/r", secret, "git.example.com:8443/api/v1/repos/o/r", "token " + secret, Identity{"9", "o/r"}},
		{"bitbucket", "https://bitbucket.org/o/r.git", secret, "api.bitbucket.org/2.0/repositories/o/r", "Bearer " + secret, Identity{"{u-1}", "o/r"}},
		{"gitea", "https://git.example.com/o/r", "", "git.example.com/api/v1/repos/o/r", "", Identity{"9", "o/r"}},
	} {
		got, err := Lookup(context.Background(), hc, c.provider, repo(t, c.url), c.token)
		if err != nil || got != c.want || at != c.at || auth != c.auth {
			t.Errorf("%s: %+v %v at %s with %q", c.provider, got, err, at, auth)
		}
	}
	at = ""
	if _, err := Lookup(context.Background(), hc, "bitbucket", repo(t, "https://git.example.com/o/r"), secret); err == nil || at != "" {
		t.Errorf("a Bitbucket token went to another host: %v %q", err, at)
	}
	moved := host(t, func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Location", "https://evil.example/x")
		w.WriteHeader(302)
	})
	if _, err := Lookup(context.Background(), moved, "gitea", repo(t, "https://git.example.com/o/r"), secret); !errors.Is(err, ErrMoved) {
		t.Errorf("redirect: %v", err)
	}
}

// Run by hand: reads one public repository of each of the four large hosts.
//
//	GITREFS_PUBLIC=1 go test -run Public -v ./internal/sources/gitrefs
func TestPublicHosts(t *testing.T) {
	if os.Getenv("GITREFS_PUBLIC") == "" {
		t.Skip("asks public hosts: set GITREFS_PUBLIC=1")
	}
	for _, c := range []struct{ provider, url, branch string }{
		{"github", "https://github.com/octocat/Hello-World", "master"},
		{"gitlab", "https://gitlab.com/gitlab-org/gitlab-test", "master"},
		{"gitea", "https://gitea.com/gitea/tea", "main"},
		{"bitbucket", "https://bitbucket.org/atlassian/aui", "master"},
	} {
		r := repo(t, c.url)
		refs, err := Refs(context.Background(), http.DefaultClient, r, "", "", []string{c.branch})
		id, ierr := Lookup(context.Background(), http.DefaultClient, c.provider, r, "")
		t.Logf("%s: refs %v %v; id %+v %v", c.provider, refs, err, id, ierr)
		if err != nil || refs[c.branch] == "" {
			t.Errorf("%s: no commit", c.provider)
		}
	}
}
