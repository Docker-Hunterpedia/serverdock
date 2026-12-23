package proxy

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/caddyserver/caddy/v2/modules/caddyhttp"

	"github.com/Docker-Hunterpedia/serverdock/internal/edgepolicy"
)

// The check page in a real browser, when E2E_CHROMIUM names one and web/node_modules is there.
func TestChallengeInABrowser(t *testing.T) {
	web, err := filepath.Abs("../../../web")
	if err != nil {
		t.Fatal(err)
	}
	if os.Getenv("E2E_CHROMIUM") == "" {
		t.Skip("set E2E_CHROMIUM to run the check page in a browser")
	}
	a := testApplier(t, Domain{Host: checkedHost, Upstream: "10.0.0.2:80", Guard: 3})
	if err := a.SetPolicy(3, &edgepolicy.Policy{Version: 1, BrowserCheck: true}); err != nil {
		t.Fatal(err)
	}
	resetCounts(t)
	var roamed atomic.Int64
	app := caddyhttp.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) error {
		_, _ = io.WriteString(w, `<!doctype html><title>app</title><p>the app`)
		return nil
	})
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		r = r.WithContext(context.WithValue(r.Context(), caddyhttp.VarsCtxKey, map[string]any{}))
		if c, err := r.Cookie("roam"); err == nil && c.Value == "1" && r.Method == http.MethodGet {
			// A visitor whose network changes between the check and the page.
			r.RemoteAddr = fmt.Sprintf("94.0.%d.1:9", roamed.Add(1)%200)
		}
		switch r.URL.Path {
		case "/favicon.ico":
			w.WriteHeader(http.StatusNotFound)
		case "/.well-known/serverdock/test-403": // stands for a rule with this path
			r.Method = http.MethodPost
			a.policies.bind(3, false).checkRule(w, r, Visitor(r, ClientEdge{}), true)
		default:
			if err := serveHost(w, r, app, false); err != nil {
				t.Error(err)
			}
		}
	}))
	defer srv.Close()
	origin := "https://a.example.com:" + srv.URL[strings.LastIndex(srv.URL, ":")+1:]
	out, err := exec.Command("node", "testdata/challenge_browser.cjs", web, origin).CombinedOutput()
	t.Log(string(out))
	if err != nil {
		t.Fatal(err)
	}
}
