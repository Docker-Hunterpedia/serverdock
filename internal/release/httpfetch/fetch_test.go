package httpfetch

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Docker-Hunterpedia/serverdock/internal/release"
)

// TestUpgradeDownloadBehaviourUnchanged pins the behaviour moved out of cmd/serverdock/upgrade.go
// (plan 0032 D4): capped reads, a hash check while writing, no redirect from https to http,
// the base URL rules. cmd/serverdock's own upgrade tests still run over the same code.
func TestUpgradeDownloadBehaviourUnchanged(t *testing.T) {
	body := strings.Repeat("x", 1000)
	sum := sha256.Sum256([]byte(body))
	good := release.File{Name: "serverdock-linux-amd64", Size: int64(len(body)), SHA256: hex.EncodeToString(sum[:])}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/ok":
			w.Write([]byte(body))
		case "/long":
			w.Write([]byte(body + "extra"))
		case "/short":
			w.Write([]byte(body[:10]))
		case "/404":
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	f := Fetcher{}
	ctx := context.Background()
	dir := t.TempDir()
	if err := f.FetchBinary(ctx, srv.URL+"/ok", filepath.Join(dir, "a"), good); err != nil {
		t.Fatal(err)
	}
	if st, _ := os.Stat(filepath.Join(dir, "a")); st.Mode().Perm() != 0o700 {
		t.Errorf("mode %v", st.Mode())
	}
	for path, want := range map[string]string{"/long": "larger", "/short": "cut off", "/404": "404"} {
		err := f.FetchBinary(ctx, srv.URL+path, filepath.Join(dir, "b"+path[1:]), good)
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: %v", path, err)
		}
	}
	bad := good
	bad.SHA256 = strings.Repeat("0", 64)
	if err := f.FetchBinary(ctx, srv.URL+"/ok", filepath.Join(dir, "c"), bad); err == nil || !strings.Contains(err.Error(), "SHA-256") {
		t.Errorf("hash: %v", err)
	}
	// Never through a link.
	if err := os.Symlink("/etc/passwd", filepath.Join(dir, "link")); err != nil {
		t.Fatal(err)
	}
	if err := f.FetchBinary(ctx, srv.URL+"/ok", filepath.Join(dir, "link"), good); err == nil {
		t.Error("wrote through a link")
	}
	if b, err := f.FetchSmall(ctx, srv.URL+"/ok", 1000); err != nil || len(b) != 1000 {
		t.Errorf("small: %d %v", len(b), err)
	}
	if _, err := f.FetchSmall(ctx, srv.URL+"/ok", 999); err == nil {
		t.Error("a body over the limit was read")
	}

	// https -> http is refused, whatever the client.
	plain := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.Write([]byte("hi")) }))
	defer plain.Close()
	tls := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, plain.URL, http.StatusFound)
	}))
	defer tls.Close()
	if _, err := (Fetcher{HTTP: tls.Client()}).Get(ctx, tls.URL); err == nil || !strings.Contains(err.Error(), "refused a redirect") {
		t.Errorf("https to http redirect: %v", err)
	}

	for _, s := range []string{"http://example.com", "ftp://x", "https://u:p@x/", "https://x/?q=1", "https://x/#f", "https://", "file:///etc"} {
		if _, err := release.ValidateBaseURL(s, "https://d.example/r"); err == nil {
			t.Errorf("%q accepted", s)
		}
	}
	for s, want := range map[string]string{"": "https://d.example/r", "https://x.example/r/": "https://x.example/r", "http://127.0.0.1:9/r": "http://127.0.0.1:9/r"} {
		if got, err := release.ValidateBaseURL(s, "https://d.example/r/"); err != nil || got != want {
			t.Errorf("%q: %q %v", s, got, err)
		}
	}
	if release.DownloadURL("https://b", "", "f") != "https://b/latest/download/f" || release.DownloadURL("https://b", "1.2.3", "f") != "https://b/download/v1.2.3/f" {
		t.Error("download URL layout changed")
	}
}
