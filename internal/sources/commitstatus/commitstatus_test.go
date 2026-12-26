package commitstatus

import (
	"cmp"
	"context"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/Docker-Hunterpedia/serverdock/internal/netpolicy"
)

const token = "STATUS-TOKEN-SENTINEL"

type seen struct {
	host, path string
	header     http.Header
	body       map[string]string
}

// fake is a host that answers code for every call, whatever name was dialled.
func fake(t *testing.T, code int, got *[]seen) *Client {
	t.Helper()
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		s := seen{host: r.Host, path: r.URL.EscapedPath(), header: r.Header.Clone()}
		b, _ := io.ReadAll(r.Body)
		_ = json.Unmarshal(b, &s.body)
		*got = append(*got, s)
		if code/100 == 3 {
			w.Header().Set("Location", "https://elsewhere.example.com/")
		}
		w.WriteHeader(code)
		_, _ = w.Write([]byte("echo " + r.Header.Get("Authorization") + r.Header.Get("PRIVATE-TOKEN")))
	}))
	t.Cleanup(srv.Close)
	addr := srv.Listener.Addr().String()
	trust := srv.Client().Transport.(*http.Transport).TLSClientConfig.Clone()
	trust.ServerName = "example.com" // the name in the test server's certificate
	return &Client{HTTP: &http.Client{Transport: &http.Transport{
		TLSClientConfig: trust,
		DialContext: func(ctx context.Context, network, _ string) (net.Conn, error) {
			return (&net.Dialer{}).DialContext(ctx, network, addr)
		},
	}}}
}

func status(provider, host, repo string) Status {
	return Status{Provider: provider, Host: host, Repo: repo, SHA: strings.Repeat("a", 40), Ref: "main", Token: token,
		State: Failure, Description: "no", URL: "https://panel.example.com/services/p/web/builds"}
}

func TestSendToEachHost(t *testing.T) {
	sha := strings.Repeat("a", 40)
	for _, c := range []struct {
		s                               Status
		host, path, header, value, word string
	}{
		{status("gitlab", "gitlab.example.com:8443", "group/sub/app"), "gitlab.example.com:8443", "/api/v4/projects/group%2Fsub%2Fapp/statuses/" + sha, "Private-Token", token, "failed"},
		{status("gitea", "git.example.com", "acme/app"), "git.example.com", "/api/v1/repos/acme/app/statuses/" + sha, "Authorization", "token " + token, "failure"},
		{status("bitbucket", "bitbucket.org", "acme/app"), "api.bitbucket.org", "/2.0/repositories/acme/app/commit/" + sha + "/statuses/build", "Authorization", "Bearer " + token, "FAILED"},
	} {
		var got []seen
		if err := fake(t, 201, &got).Send(context.Background(), c.s); err != nil {
			t.Fatal(err)
		}
		r := got[0]
		if r.host != c.host || r.path != c.path || r.header.Get(c.header) != c.value || r.body["state"] != c.word || r.body["description"] != "no" {
			t.Errorf("%s: %+v", c.s.Provider, r)
		}
		link := r.body["target_url"] + r.body["url"]
		if link != c.s.URL {
			t.Errorf("%s: link %q", c.s.Provider, link)
		}
	}
}

// A status has ServerDock's name unless it says another: a preview's is one of its own.
func TestStatusName(t *testing.T) {
	for _, provider := range []string{"gitlab", "gitea"} {
		key := map[string]string{"gitlab": "name", "gitea": "context"}[provider]
		for _, name := range []string{"", "ServerDock preview"} {
			s := status(provider, "git.example.com", "acme/app")
			s.Context = name
			_, _, _, body, err := request(s)
			if want := cmp.Or(name, "ServerDock"); err != nil || body[key] != want {
				t.Errorf("%s: %q, want %q (%v)", provider, body[key], want, err)
			}
		}
	}
}

// A redirect is not followed, and no error carries the token or the answer.
func TestNoRedirectAndNoSecretInErrors(t *testing.T) {
	for _, code := range []int{302, 307, 401, 500} {
		var got []seen
		err := fake(t, code, &got).Send(context.Background(), status("gitea", "git.example.com", "acme/app"))
		if err == nil || strings.Contains(err.Error(), token) || strings.Contains(err.Error(), "echo") {
			t.Errorf("%d: %v", code, err)
		}
		if len(got) != 1 {
			t.Errorf("%d: %d calls", code, len(got))
		}
	}
}

func TestRefusedBeforeSending(t *testing.T) {
	var got []seen
	c := fake(t, 201, &got)
	noLink := status("bitbucket", "bitbucket.org", "acme/app")
	noLink.URL = ""
	for name, s := range map[string]Status{
		"bitbucket without a link":  noLink,
		"bitbucket elsewhere":       status("bitbucket", "git.example.com", "acme/app"),
		"a private address":         status("gitea", "10.0.0.1", "acme/app"),
		"a host with a path":        status("gitea", "git.example.com/x", "acme/app"),
		"a repository with dots":    status("gitea", "git.example.com", "acme/.."),
		"gitea with three segments": status("gitea", "git.example.com", "a/b/c"),
		"unknown provider":          status("github", "github.com", "acme/app"),
	} {
		if err := c.Send(context.Background(), s); err == nil {
			t.Errorf("%s: sent", name)
		}
	}
	if len(got) != 0 {
		t.Fatalf("%d calls", len(got))
	}
	// Without a policy, or one that could not be read, nothing is dialled.
	for name, c := range map[string]*Client{
		"no policy":  {},
		"incomplete": {Policy: func(context.Context) (netpolicy.Policy, bool, error) { return netpolicy.Policy{}, false, nil }},
	} {
		if err := c.Send(context.Background(), status("gitea", "git.example.com", "acme/app")); err == nil {
			t.Errorf("%s: sent", name)
		}
	}
}
