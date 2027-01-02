package fetch

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"testing"
)

func TestToTemp(t *testing.T) {
	var sentETag string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		sentETag = r.Header.Get("If-None-Match")
		switch r.URL.Path {
		case "/ok":
			w.Header().Set("ETag", `"who-are-you"`)
			w.Header().Set("Last-Modified", "Mon, 28 Dec 2026 06:09:07 GMT")
			if r.Header.Get("If-Modified-Since") != "" {
				w.WriteHeader(http.StatusNotModified)
				return
			}
			_, _ = io.WriteString(w, "hello")
		case "/redirect":
			http.Redirect(w, r, "/ok", http.StatusFound)
		case "/cut":
			w.Header().Set("Content-Length", "100")
			_, _ = io.WriteString(w, "hel")
		case "/missing":
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()
	c := srv.Client()
	c.CheckRedirect = NoRedirect
	dir := t.TempDir()
	get := func(path, since string, max int64) (string, string, error) {
		return ToTemp(context.Background(), c, Request{URL: srv.URL + path, IfModifiedSince: since}, dir, max)
	}
	p, mod, err := get("/ok", "", 5)
	if err != nil || mod == "" {
		t.Fatal(err, mod)
	}
	if b, _ := os.ReadFile(p); string(b) != "hello" {
		t.Fatalf("%q", b)
	}
	if _, _, err := get("/ok", mod, 5); err != ErrNotModified {
		t.Fatal(err)
	}
	if sentETag != "" {
		t.Fatal("an ETag was sent back")
	}
	for path, want := range map[string]error{"/redirect": Error("refused: the source answered with a redirect"),
		"/cut": Error("the download broke off"), "/missing": ErrNotFound} {
		if _, _, err := get(path, "", 100); err != want {
			t.Errorf("%s: %v", path, err)
		}
	}
	if _, _, err := get("/ok", "", 4); err != ErrTooLarge {
		t.Fatal(err)
	}
	RemoveTemps(dir)
	if left, _ := os.ReadDir(dir); len(left) != 0 {
		t.Fatalf("%d files left", len(left))
	}
}

// The disk keeps its reserve: the download ends and leaves nothing.
func TestToTempLeavesTheReserve(t *testing.T) {
	defer func(f func(string) (uint64, bool)) { free = f }(free)
	free = func(string) (uint64, bool) { return 10 << 20, true }
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, "hello") }))
	defer srv.Close()
	dir := t.TempDir()
	if _, _, err := ToTemp(context.Background(), srv.Client(), Request{URL: srv.URL}, dir, 100); err != errFull {
		t.Fatal(err)
	}
	if left, _ := os.ReadDir(dir); len(left) != 0 {
		t.Fatal(left)
	}
}
