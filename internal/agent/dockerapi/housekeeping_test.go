package dockerapi

import (
	"context"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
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
	imgs, err := c.ImageList(ctx)
	if err != nil || len(imgs) != 1 || imgs[0].RepoTags[0] != "shop/api:v1" {
		t.Fatalf("list %+v %v", imgs, err)
	}
}

func TestBuildCacheCountsOnlyUnusedEntriesAndPrunesWithUntil(t *testing.T) {
	old := time.Now().Add(-48 * time.Hour).UTC().Format(time.RFC3339)
	recent := time.Now().UTC().Format(time.RFC3339)
	var pruneQuery string
	mux := http.NewServeMux()
	mux.HandleFunc("GET /system/df", func(w http.ResponseWriter, r *http.Request) {
		io.WriteString(w, `{"BuildCache":[{"InUse":false,"Shared":false,"Size":100,"LastUsedAt":"`+old+`","CreatedAt":"`+old+`"},
			{"InUse":true,"Size":7,"LastUsedAt":"`+old+`","CreatedAt":"`+old+`"},
			{"InUse":false,"Size":9,"LastUsedAt":"`+recent+`","CreatedAt":"`+old+`"}]}`)
	})
	mux.HandleFunc("POST /build/prune", func(w http.ResponseWriter, r *http.Request) {
		pruneQuery = r.URL.Query().Get("filters")
		io.WriteString(w, `{"CachesDeleted":["x"],"SpaceReclaimed":100}`)
	})
	c := startHKDocker(t, mux)
	u, err := c.BuildCache(context.Background(), time.Now().Add(-24*time.Hour))
	if err != nil || u.Total != 116 || u.Reclaimable != 100 || u.Entries != 3 {
		t.Fatalf("%+v %v", u, err)
	}
	n, err := c.BuildCachePrune(context.Background(), 24*time.Hour)
	if err != nil || n != 100 || pruneQuery != `{"until":["24h"]}` {
		t.Fatalf("%d %v %q", n, err, pruneQuery)
	}
	if _, err := c.BuildCachePrune(context.Background(), time.Minute); err == nil {
		t.Fatal("a prune of everything was allowed")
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
