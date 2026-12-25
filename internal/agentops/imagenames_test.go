package agentops

import (
	"encoding/json"
	"io"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/Docker-Hunterpedia/serverdock/internal/agent"
)

// namesEngine holds one image as Docker does (measured on 29, containerd store): removing
// an id with two names answers 409, and so does removing the last name of an image a
// container uses. The last name removed takes the image with it.
type namesEngine struct {
	mu      sync.Mutex
	gone    bool
	tags    []string
	digests []string
	used    bool   // a container (in any state) uses the image
	onUntag func() // runs once, before the first untag is answered
	deletes []string
}

func (e *namesEngine) mux() *http.ServeMux {
	m := http.NewServeMux()
	m.HandleFunc("GET /images/", func(w http.ResponseWriter, r *http.Request) {
		e.mu.Lock()
		defer e.mu.Unlock()
		ref := strings.TrimSuffix(strings.TrimPrefix(r.URL.Path, "/images/"), "/json")
		if e.gone || (ref != imgID && !slices.Contains(e.tags, ref)) {
			w.WriteHeader(404)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"Id": imgID, "RepoTags": e.tags, "RepoDigests": e.digests})
	})
	m.HandleFunc("GET /containers/json", func(w http.ResponseWriter, _ *http.Request) {
		e.mu.Lock()
		defer e.mu.Unlock()
		if e.used {
			_, _ = io.WriteString(w, `[{"Id":"`+hexid(7)+`","Names":["/x"],"ImageID":"`+imgID+`"}]`)
			return
		}
		_, _ = io.WriteString(w, "[]")
	})
	m.HandleFunc("DELETE /images/{ref...}", func(w http.ResponseWriter, r *http.Request) {
		e.mu.Lock()
		defer e.mu.Unlock()
		ref := r.PathValue("ref")
		if r.URL.Query().Get("force") != "0" {
			w.WriteHeader(500) // never forced
			return
		}
		e.deletes = append(e.deletes, ref)
		byID := ref == imgID
		if !byID && e.onUntag != nil {
			e.onUntag()
			e.onUntag = nil
		}
		i := slices.Index(e.tags, ref)
		switch {
		case e.gone || (!byID && i < 0):
			w.WriteHeader(404)
		case byID && len(e.tags) > 1, e.used && (byID || len(e.tags) == 1):
			w.WriteHeader(409)
			_, _ = io.WriteString(w, `{"message":"conflict: unable to delete"}`)
		default:
			if !byID {
				e.tags = slices.Delete(e.tags, i, i+1)
			}
			e.gone = byID || len(e.tags) == 0
			_, _ = io.WriteString(w, "[]")
		}
	})
	return m
}

func TestImageRemoveByBuildNames(t *testing.T) {
	const b1, b2 = "serverdock.invalid/s1:b1", "serverdock.invalid/s2:b2"
	digest := "serverdock.invalid/s1@" + imgID
	cases := []struct {
		name     string
		e        namesEngine
		onUntag  func(e *namesEngine)
		conflict bool
		left     []string // names afterwards; nil when the image is gone
		untags   int
	}{
		{name: "one name", e: namesEngine{tags: []string{b1}}},
		{name: "two build names", e: namesEngine{tags: []string{b1, b2}, digests: []string{digest}}, untags: 2},
		{name: "a person's tag", e: namesEngine{tags: []string{b1, b2, "me/app:1"}}, conflict: true, left: []string{b1, b2, "me/app:1"}},
		{name: "a pulled reference", e: namesEngine{tags: []string{b1, b2}, digests: []string{"nginx@" + imgID}}, conflict: true, left: []string{b1, b2}},
		{name: "a look-alike name", e: namesEngine{tags: []string{b1, "serverdock.invalid/s1:latest"}}, conflict: true, left: []string{b1, "serverdock.invalid/s1:latest"}},
		{name: "a container uses it", e: namesEngine{tags: []string{b1, b2}, used: true}, conflict: true, left: []string{b1, b2}},
		{name: "a container starts after the check", e: namesEngine{tags: []string{b1, b2}},
			onUntag: func(e *namesEngine) { e.used = true }, conflict: true, left: []string{b2}, untags: 2},
		{name: "a person tags it meanwhile", e: namesEngine{tags: []string{b1, b2}},
			onUntag: func(e *namesEngine) { e.tags = append(e.tags, "me/app:1") }, conflict: true, left: []string{"me/app:1"}, untags: 2},
	}
	for i := range cases {
		c := &cases[i]
		t.Run(c.name, func(t *testing.T) {
			r := newRig(t)
			e := &c.e
			if c.onUntag != nil {
				e.onUntag = func() { c.onUntag(e) }
			}
			r.fd.extra = e.mux()
			err := r.cl.ImageRemove(t.Context(), imgID)
			e.mu.Lock()
			defer e.mu.Unlock()
			if c.conflict != IsCode(err, agent.CodeConflict) || (!c.conflict && err != nil) {
				t.Fatalf("conflict wanted %v, got %v", c.conflict, err)
			}
			if c.left == nil && !e.gone {
				t.Fatalf("the image stayed: %v (%v)", e.tags, e.deletes)
			}
			if c.left != nil && !slices.Equal(e.tags, c.left) {
				t.Fatalf("names left %v, want %v", e.tags, c.left)
			}
			untags := 0
			for _, d := range e.deletes {
				if d != imgID {
					untags++
				}
			}
			if untags != c.untags {
				t.Fatalf("%d untags, want %d: %v", untags, c.untags, e.deletes)
			}
		})
	}
}
