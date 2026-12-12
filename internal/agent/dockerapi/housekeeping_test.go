package dockerapi

import (
	"context"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

// Plan 0011 (M8): the image list and removal, the build cache and the digest check.

func startHKDocker(t *testing.T, mux *http.ServeMux) *Client {
	t.Helper()
	dir, err := os.MkdirTemp("", "sd")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	sock := filepath.Join(dir, "d.sock")
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	fd := &fakeDocker{api: "1.45", prefixes: make(chan string, 64)}
	srv := &httptest.Server{Listener: ln, Config: &http.Server{Handler: fd.versioned(mux)}}
	srv.Start()
	t.Cleanup(srv.Close)
	c := New(sock)
	t.Cleanup(c.Close)
	return c
}

func TestImageRemoveNeverForcesAndMapsConflicts(t *testing.T) {
	var mu sync.Mutex
	var queries []string
	id := "sha256:" + strings.Repeat("a", 64)
	busy := "sha256:" + strings.Repeat("b", 64)
	mux := http.NewServeMux()
	mux.HandleFunc("DELETE /images/{id}", func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		queries = append(queries, r.URL.RawQuery)
		mu.Unlock()
		if r.PathValue("id") == busy {
			http.Error(w, `{"message":"conflict: unable to delete (image is being used by stopped container)"}`, http.StatusConflict)
			return
		}
		io.WriteString(w, `[{"Deleted":"`+id+`"}]`)
	})
	mux.HandleFunc("GET /images/json", func(w http.ResponseWriter, r *http.Request) {
		io.WriteString(w, `[{"Id":"`+id+`","RepoTags":["shop/api:v1"],"Size":1000,"Created":1700000000},{"Id":"not-an-id","Size":5}]`)
	})
	c := startHKDocker(t, mux)
	ctx := context.Background()
	if err := c.ImageRemove(ctx, id); err != nil {
		t.Fatal(err)
	}
	if err := c.ImageRemove(ctx, busy); err == nil || !strings.Contains(err.Error(), "conflict") {
		t.Fatalf("busy image: %v", err)
	}
	if err := c.ImageRemove(ctx, "nginx:latest"); err == nil {
		t.Fatal("a reference was accepted where an id is required")
	}
	for _, q := range queries {
		if !strings.Contains(q, "force=0") || strings.Contains(q, "force=1") {
			t.Fatalf("a removal forced: %q", q)
		}
	}
	imgs, truncated, err := c.ImageList(ctx)
	if err != nil || truncated || len(imgs) != 1 || imgs[0].RepoTags[0] != "shop/api:v1" {
		t.Fatalf("list %+v %v", imgs, err)
	}
}

// More than maxImages images: the list is cut and says so (plan 0019 round 2), so a
// caller never takes an image that is missing from a cut list for a removed one.
func TestImageListSaysWhenItIsCut(t *testing.T) {
	var body strings.Builder
	body.WriteString("[")
	for i := 0; i < maxImages+5; i++ {
		if i > 0 {
			body.WriteString(",")
		}
		body.WriteString(`{"Id":"sha256:` + strings.Repeat("a", 60) + fmt.Sprintf("%04d", i) + `","Size":1}`)
	}
	body.WriteString("]")
	mux := http.NewServeMux()
	mux.HandleFunc("GET /images/json", func(w http.ResponseWriter, r *http.Request) { io.WriteString(w, body.String()) })
	c := startHKDocker(t, mux)
	imgs, truncated, err := c.ImageList(context.Background())
	if err != nil || len(imgs) != maxImages || !truncated {
		t.Fatalf("%d images, truncated %v, %v", len(imgs), truncated, err)
	}
	mux2 := http.NewServeMux()
	mux2.HandleFunc("GET /images/json", func(w http.ResponseWriter, r *http.Request) { io.WriteString(w, "[]") })
	if _, truncated, err := startHKDocker(t, mux2).ImageList(context.Background()); err != nil || truncated {
		t.Fatalf("an empty list is truncated %v, %v", truncated, err)
	}
}

func TestDistributionSendsAuthAndNeverEchoesIt(t *testing.T) {
	auth := "eyJ1c2VybmFtZSI6InUiLCJwYXNzd29yZCI6IlNFQ1JFVC1QQVNTIn0"
	digest := "sha256:" + strings.Repeat("c", 64)
	var gotAuth string
	mux := http.NewServeMux()
	mux.HandleFunc("GET /distribution/", func(w http.ResponseWriter, r *http.Request) {
		gotAuth = r.Header.Get("X-Registry-Auth")
		if strings.Contains(r.URL.Path, "denied") {
			http.Error(w, `{"message":"unauthorized: credentials `+gotAuth+` refused"}`, http.StatusUnauthorized)
			return
		}
		io.WriteString(w, `{"Descriptor":{"mediaType":"x","digest":"`+digest+`","size":1}}`)
	})
	c := startHKDocker(t, mux)
	d, err := c.Distribution(context.Background(), "ghcr.io/shop/api:v1", auth)
	if err != nil || d != digest || gotAuth != auth {
		t.Fatalf("%q %v auth %q", d, err, gotAuth)
	}
	_, err = c.Distribution(context.Background(), "ghcr.io/shop/denied:v1", auth)
	if err == nil || strings.Contains(err.Error(), auth) {
		t.Fatalf("the auth value leaked: %v", err)
	}
	if _, err := c.Distribution(context.Background(), "ghcr.io/shop/api", ""); err == nil {
		t.Fatal("a reference with no tag was accepted")
	}
}
