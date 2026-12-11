package agentops

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/agent"
	"github.com/Docker-Hunterpedia/serverdock/internal/agent/dockerapi"
)

// A recording daemon: objects are served from maps, and every DELETE and POST is recorded.
type rmFake struct {
	mu         sync.Mutex
	calls      []string
	containers map[string]string // id -> inspect JSON
	images     map[string]string
	volumes    map[string]string
	networks   map[string]string
	users      map[string]string // filter key:value -> the container list JSON
	deleteCode map[string]int    // path prefix -> status to answer (default: success)
	abort      map[string]bool   // path prefix -> drop the connection
}

func (f *rmFake) mux() *http.ServeMux {
	m := http.NewServeMux()
	rec := func(r *http.Request) string {
		s := r.Method + " " + r.URL.Path
		if r.URL.RawQuery != "" && r.Method != http.MethodGet {
			s += "?" + r.URL.RawQuery
		}
		f.mu.Lock()
		f.calls = append(f.calls, s)
		f.mu.Unlock()
		return s
	}
	serve := func(store *map[string]string, key func(r *http.Request) string) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			rec(r)
			body, ok := (*store)[key(r)]
			if !ok {
				w.WriteHeader(404)
				io.WriteString(w, `{"message":"no such object"}`)
				return
			}
			io.WriteString(w, body)
		}
	}
	m.HandleFunc("GET /containers/{id}/json", serve(&f.containers, func(r *http.Request) string { return r.PathValue("id") }))
	// An image by id, or by tag (a tag has slashes): an exact key wins, else the image that lists the tag.
	m.HandleFunc("GET /images/", func(w http.ResponseWriter, r *http.Request) {
		rec(r)
		key := strings.TrimSuffix(strings.TrimPrefix(r.URL.Path, "/images/"), "/json")
		f.mu.Lock()
		body, ok := f.images[key]
		if !ok {
			for _, b := range f.images {
				if strings.Contains(b, `"`+key+`"`) {
					body, ok = b, true
					break
				}
			}
		}
		f.mu.Unlock()
		if !ok {
			w.WriteHeader(404)
			io.WriteString(w, `{"message":"no such image"}`)
			return
		}
		io.WriteString(w, body)
	})
	m.HandleFunc("GET /volumes/{name}", serve(&f.volumes, func(r *http.Request) string { return r.PathValue("name") }))
	m.HandleFunc("GET /networks/{id}", serve(&f.networks, func(r *http.Request) string { return r.PathValue("id") }))
	m.HandleFunc("GET /containers/json", func(w http.ResponseWriter, r *http.Request) {
		rec(r)
		var fl map[string][]string
		json.Unmarshal([]byte(r.URL.Query().Get("filters")), &fl)
		for k, v := range fl {
			if b, ok := f.users[k+":"+v[0]]; ok {
				io.WriteString(w, b)
				return
			}
		}
		io.WriteString(w, "[]")
	})
	del := func(w http.ResponseWriter, r *http.Request, okCode int, okBody string) {
		s := rec(r)
		f.mu.Lock()
		abort, code := false, 0
		for p := range f.abort {
			if strings.Contains(s, p) {
				abort = true
			}
		}
		for p, c := range f.deleteCode {
			if strings.Contains(s, p) {
				code = c
			}
		}
		f.mu.Unlock()
		if abort {
			panic(http.ErrAbortHandler)
		}
		if code != 0 {
			w.WriteHeader(code)
			io.WriteString(w, `{"message":"conflict: unable to delete"}`)
			return
		}
		w.WriteHeader(okCode)
		io.WriteString(w, okBody)
	}
	m.HandleFunc("DELETE /containers/{id}", func(w http.ResponseWriter, r *http.Request) { del(w, r, 204, "") })
	m.HandleFunc("DELETE /images/{ref...}", func(w http.ResponseWriter, r *http.Request) { del(w, r, 200, "[]") })
	m.HandleFunc("DELETE /volumes/{name}", func(w http.ResponseWriter, r *http.Request) { del(w, r, 204, "") })
	m.HandleFunc("DELETE /networks/{id}", func(w http.ResponseWriter, r *http.Request) { del(w, r, 204, "") })
	m.HandleFunc("POST /build/prune", func(w http.ResponseWriter, r *http.Request) {
		rec(r)
		io.WriteString(w, `{"CachesDeleted":["a","b"],"SpaceReclaimed":5000}`)
	})
	return m
}

func (f *rmFake) removals() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []string
	for _, c := range f.calls {
		if strings.HasPrefix(c, "DELETE") || strings.HasPrefix(c, "POST") {
			out = append(out, c)
		}
	}
	return out
}

func newRm(t *testing.T) (*rig, *rmFake) {
	r := newRig(t)
	f := &rmFake{containers: map[string]string{}, images: map[string]string{}, volumes: map[string]string{}, networks: map[string]string{},
		users: map[string]string{}, deleteCode: map[string]int{}, abort: map[string]bool{}}
	r.fd.extra = f.mux()
	return r, f
}

func (r *rig) remove(kind, ref, fp string) RemoveForeignResult {
	r.t.Helper()
	res, err := r.cl.RemoveForeign(r.t.Context(), RemoveForeignArgs{Kind: kind, Ref: ref, Fingerprint: fp, InstanceID: testInstance})
	if err != nil {
		r.t.Fatal(err)
	}
	return res
}

func ctrJSON(id, state, created string, labels string) string {
	return fmt.Sprintf(`{"Id":"%s","Name":"/x","Created":"%s","State":{"Status":"%s"},"Config":{"Labels":%s}}`, id, created, state, labels)
}

func TestRemoveContainerRechecksAndKeepsAnonymousVolumes(t *testing.T) {
	r, f := newRm(t)
	id := hexid(1)
	created := "2026-01-02T03:04:05.123456789Z"
	fp := "2026-01-02T03:04:05Z"
	cases := []struct {
		name, body, fp, want, reason string
	}{
		{"running now", ctrJSON(id, "running", created, "{}"), fp, "kept", "running now"},
		{"a different Created", ctrJSON(id, "exited", "2026-02-02T03:04:05Z", "{}"), fp, "kept", "changed since the preview"},
		{"a serverdock key", ctrJSON(id, "exited", created, `{"serverdock.managed":"1"}`), fp, "kept", "it is ServerDock's"},
		{"a case-variant key", ctrJSON(id, "exited", created, `{"ServerDock.x":"1"}`), fp, "kept", "it is ServerDock's"},
	}
	for _, c := range cases {
		f.containers[id] = c.body
		res := r.remove(KindContainers, id, c.fp)
		if res.Outcome != c.want || res.Reason != c.reason {
			t.Errorf("%s: %+v", c.name, res)
		}
	}
	if len(f.removals()) != 0 {
		t.Fatalf("a refused container was removed: %v", f.removals())
	}
	f.containers[id] = ctrJSON(id, "exited", created, "{}")
	if res := r.remove(KindContainers, id, fp); res.Outcome != OutcomeRemoved {
		t.Fatalf("%+v", res)
	}
	if got := f.removals(); len(got) != 1 || got[0] != "DELETE /containers/"+id+"?v=0&force=0" {
		t.Fatalf("%v", got)
	}
	// Gone, and a 409 that appears between the check and the removal.
	if res := r.remove(KindContainers, hexid(2), fp); res.Outcome != OutcomeGone {
		t.Fatalf("%+v", res)
	}
	f.deleteCode["/containers/"+id] = 409
	if res := r.remove(KindContainers, id, fp); res.Outcome != OutcomeKept {
		t.Fatalf("%+v", res)
	}
}

func imgJSON(id string, tags []string, labels string) string {
	b, _ := json.Marshal(tags)
	return fmt.Sprintf(`{"Id":"%s","RepoTags":%s,"Config":{"Labels":%s}}`, id, b, labels)
}

func TestRemoveImageHashFirstThenTagByTag(t *testing.T) {
	r, f := newRm(t)
	id := imgID
	tags := []string{"b/app:2", "a/app:1", "z/app:3"}
	fp := dockerapi.TagsHash(tags)
	f.images[id] = imgJSON(id, tags, "null")
	// A tag was added: no tag at all is removed.
	f.images[id] = imgJSON(id, append([]string{"extra/x:1"}, tags...), "null")
	res := r.remove(KindImages, id, fp)
	if res.Outcome != OutcomeKept || res.Reason != "its tags changed since the preview" || len(f.removals()) != 0 {
		t.Fatalf("%+v %v", res, f.removals())
	}
	// One removed and another added: the same count, a different list.
	f.images[id] = imgJSON(id, []string{"b/app:2", "a/app:1", "other:9"}, "null")
	if res := r.remove(KindImages, id, fp); res.Outcome != OutcomeKept || len(f.removals()) != 0 {
		t.Fatalf("%+v %v", res, f.removals())
	}
	// The list still matches: every tag, in sorted order, never by id, never forced.
	f.images[id] = imgJSON(id, tags, "null")
	if res := r.remove(KindImages, id, fp); res.Outcome != OutcomeRemoved {
		t.Fatalf("%+v", res)
	}
	got := f.removals()
	want := []string{"DELETE /images/a/app:1?force=0&noprune=0", "DELETE /images/b/app:2?force=0&noprune=0", "DELETE /images/z/app:3?force=0&noprune=0"}
	if strings.Join(got, "|") != strings.Join(want, "|") {
		t.Fatalf("%v", got)
	}
}

func TestRemoveImageSixTagsNoCap(t *testing.T) {
	r, f := newRm(t)
	tags := []string{"a:1", "a:2", "a:3", "a:4", "a:5", "a:6"}
	f.images[imgID] = imgJSON(imgID, tags, "null")
	if res := r.remove(KindImages, imgID, dockerapi.TagsHash(tags)); res.Outcome != OutcomeRemoved || len(f.removals()) != 6 {
		t.Fatalf("%+v %v", res, f.removals())
	}
}

func TestRemoveUntaggedImageGoesByID(t *testing.T) {
	r, f := newRm(t)
	f.images[imgID] = imgJSON(imgID, nil, "null")
	if res := r.remove(KindImages, imgID, dockerapi.TagsHash(nil)); res.Outcome != OutcomeRemoved {
		t.Fatalf("%+v", res)
	}
	if got := f.removals(); len(got) != 1 || got[0] != "DELETE /images/"+imgID+"?force=0&noprune=0" {
		t.Fatalf("%v", got)
	}
}

func TestRemoveImageRefusals(t *testing.T) {
	r, f := newRm(t)
	tags := []string{"redis:7"}
	fp := dockerapi.TagsHash(tags)
	// Used by a stopped container.
	f.images[imgID] = imgJSON(imgID, tags, "null")
	f.users["ancestor:"+imgID] = fmt.Sprintf(`[{"Id":"%s","Names":["/stopped"],"ImageID":"%s"}]`, hexid(1), imgID)
	if res := r.remove(KindImages, imgID, fp); res.Outcome != OutcomeKept || !strings.HasPrefix(res.Reason, "in use now (stopped") {
		t.Fatalf("%+v", res)
	}
	// A descendant's container matches `ancestor` but is not a user.
	f.users["ancestor:"+imgID] = fmt.Sprintf(`[{"Id":"%s","Names":["/child"],"ImageID":"%s"}]`, hexid(1), otherImgID)
	if res := r.remove(KindImages, imgID, fp); res.Outcome != OutcomeRemoved {
		t.Fatalf("%+v", res)
	}
	// ServerDock's: a label, a build tag.
	for _, body := range []string{imgJSON(imgID, tags, `{"serverdock.x":"1"}`), imgJSON(imgID, []string{"serverdock.invalid/shop/api:3"}, "null")} {
		f.images[imgID] = body
		before := len(f.removals())
		if res := r.remove(KindImages, imgID, fp); res.Outcome != OutcomeKept || res.Reason != "it is ServerDock's" || len(f.removals()) != before {
			t.Fatalf("%+v", res)
		}
	}
}

func TestRemoveImageHalfDoneUntagIsReportedHonestly(t *testing.T) {
	r, f := newRm(t)
	tags := []string{"a:1", "b:2"}
	f.images[imgID] = imgJSON(imgID, tags, "null")
	f.deleteCode["/images/b:2"] = 409
	res := r.remove(KindImages, imgID, dockerapi.TagsHash(tags))
	if res.Outcome != OutcomeKept || !strings.HasPrefix(res.Reason, "1 of 2 tags removed, then Docker refused: ") || !strings.Contains(res.Reason, "not put back") {
		t.Fatalf("%+v", res)
	}
	// Docker stops answering at the second tag: the loop must stop, with the same count.
	delete(f.deleteCode, "/images/b:2")
	f.abort["/images/b:2"] = true
	res = r.remove(KindImages, imgID, dockerapi.TagsHash(tags))
	if res.Outcome != OutcomeStopped || !strings.Contains(res.Reason, "1 of 2 tags") {
		t.Fatalf("%+v", res)
	}
}

func volJSON(name, driver, created, labels string) string {
	return fmt.Sprintf(`{"Name":"%s","Driver":"%s","CreatedAt":"%s","Labels":%s}`, name, driver, created, labels)
}

func TestRemoveVolumeRechecks(t *testing.T) {
	r, f := newRm(t)
	const created = "2026-01-02T03:04:05Z"
	cases := []struct{ name, body, fp, want, reason string }{
		{"another driver", volJSON("v", "nfs", created, "null"), created, "kept", "not offered: driver nfs"},
		{"no creation time", volJSON("v", "local", "", "null"), created, "kept", "not offered: no creation time"},
		{"re-created", volJSON("v", "local", "2026-03-01T00:00:00Z", "null"), created, "kept", "changed since the preview"},
		{"serverdock label", volJSON("v", "local", created, `{"serverdock.x":"1"}`), created, "kept", "it is ServerDock's"},
	}
	for _, c := range cases {
		f.volumes["v"] = c.body
		if res := r.remove(KindVolumes, "v", c.fp); res.Outcome != c.want || res.Reason != c.reason {
			t.Errorf("%s: %+v", c.name, res)
		}
	}
	// The build cache volume and a service volume by name, even without labels.
	for _, n := range []string{"serverdock-buildkit-cache-" + testInstance[:12], "sd-" + testInstance[:8] + "-s7-data"} {
		f.volumes[n] = volJSON(n, "local", created, "null")
		if res := r.remove(KindVolumes, n, created); res.Outcome != OutcomeKept || res.Reason != "it is ServerDock's" {
			t.Errorf("%s: %+v", n, res)
		}
	}
	// Mounted by a stopped container.
	f.volumes["v"] = volJSON("v", "local", created, "null")
	f.users["volume:v"] = fmt.Sprintf(`[{"Id":"%s","Names":["/db"],"ImageID":"%s"}]`, hexid(1), imgID)
	if res := r.remove(KindVolumes, "v", created); res.Outcome != OutcomeKept || !strings.HasPrefix(res.Reason, "in use now (db") {
		t.Fatalf("%+v", res)
	}
	if len(f.removals()) != 0 {
		t.Fatalf("a refused volume was removed: %v", f.removals())
	}
	delete(f.users, "volume:v")
	if res := r.remove(KindVolumes, "v", created); res.Outcome != OutcomeRemoved {
		t.Fatalf("%+v", res)
	}
	if got := f.removals(); len(got) != 1 || got[0] != "DELETE /volumes/v?force=0" {
		t.Fatalf("%v", got)
	}
}

func netJSON(id, name, scope, created, labels string) string {
	return fmt.Sprintf(`{"Id":"%s","Name":"%s","Driver":"bridge","Scope":"%s","Created":"%s","Labels":%s}`, id, name, scope, created, labels)
}

func TestRemoveNetworkRechecks(t *testing.T) {
	r, f := newRm(t)
	const created = "2026-01-02T03:04:05.5Z"
	id := hexid(9)
	for name, c := range map[string]struct{ body, reason string }{
		"predefined": {netJSON(id, "bridge", "local", created, "null"), "it is Docker's own"},
		"swarm":      {netJSON(id, "ov", "swarm", created, "null"), "it is Docker's own"},
		"ours":       {netJSON(id, "serverdock-"+testInstance[:8]+"-p3", "local", created, "null"), "it is ServerDock's"},
		"labelled":   {netJSON(id, "n", "local", created, `{"serverdock.x":"1"}`), "it is ServerDock's"},
		"re-created": {netJSON(id, "n", "local", "2026-02-02T00:00:00Z", "null"), "changed since the preview"},
	} {
		f.networks[id] = c.body
		if res := r.remove(KindNetworks, id, "2026-01-02T03:04:05.5Z"); res.Outcome != OutcomeKept || res.Reason != c.reason {
			t.Errorf("%s: %+v", name, res)
		}
	}
	f.networks[id] = netJSON(id, "n", "local", created, "null")
	f.users["network:"+id] = fmt.Sprintf(`[{"Id":"%s","Names":["/created-only"],"ImageID":"%s"}]`, hexid(1), imgID)
	if res := r.remove(KindNetworks, id, created); res.Outcome != OutcomeKept || !strings.HasPrefix(res.Reason, "in use now") {
		t.Fatalf("%+v", res)
	}
	if len(f.removals()) != 0 {
		t.Fatalf("%v", f.removals())
	}
	delete(f.users, "network:"+id)
	if res := r.remove(KindNetworks, id, created); res.Outcome != OutcomeRemoved || len(f.removals()) != 1 {
		t.Fatalf("%+v %v", res, f.removals())
	}
}

func TestRemoveBuildCacheSendsAllTrueAndUntilOnly(t *testing.T) {
	r, f := newRm(t)
	cutoff := time.Now().Add(-90 * time.Second).UTC().Format(time.RFC3339Nano)
	res, err := r.cl.RemoveForeign(t.Context(), RemoveForeignArgs{Kind: KindBuildCache, Ref: "build_cache", Fingerprint: cutoff, Cutoff: cutoff, InstanceID: testInstance})
	if err != nil || res.Outcome != OutcomeRemoved || res.Reclaimed != 5000 {
		t.Fatalf("%+v %v", res, err)
	}
	got := f.removals()
	if len(got) != 1 || !strings.Contains(got[0], "all=true") || !strings.Contains(got[0], "until") {
		t.Fatalf("%v", got)
	}
	for _, no := range []string{"shared", "private", "type", "inuse"} {
		if strings.Contains(got[0], no) {
			t.Fatalf("%v has %s", got, no)
		}
	}
	old := time.Now().Add(-2 * time.Hour).UTC().Format(time.RFC3339Nano)
	res, _ = r.cl.RemoveForeign(t.Context(), RemoveForeignArgs{Kind: KindBuildCache, Ref: "build_cache", Fingerprint: old, Cutoff: old, InstanceID: testInstance})
	if res.Outcome != OutcomeKept || len(f.removals()) != 1 {
		t.Fatalf("an old preview ran: %+v", res)
	}
	future := time.Now().Add(time.Hour).UTC().Format(time.RFC3339Nano)
	if _, err := r.cl.RemoveForeign(t.Context(), RemoveForeignArgs{Kind: KindBuildCache, Ref: "build_cache", Fingerprint: future, Cutoff: future, InstanceID: testInstance}); !IsCode(err, agent.CodeInvalid) {
		t.Fatalf("a future cutoff: %v", err)
	}
}

func TestRemoveForeignRefusesAnotherInstanceAndBadRefs(t *testing.T) {
	r, f := newRm(t)
	if _, err := r.cl.RemoveForeign(t.Context(), RemoveForeignArgs{Kind: KindContainers, Ref: hexid(1), Fingerprint: "x", InstanceID: "ffffffffffffffffffffffffffffffff"}); !IsCode(err, agent.CodeInvalid) {
		t.Fatalf("another instance: %v", err)
	}
	for kind, ref := range map[string]string{KindContainers: "web", KindImages: "nginx:1", KindNetworks: "bridge", KindVolumes: "../x"} {
		if _, err := r.cl.RemoveForeign(t.Context(), RemoveForeignArgs{Kind: kind, Ref: ref, Fingerprint: "x", InstanceID: testInstance}); !IsCode(err, agent.CodeInvalid) {
			t.Errorf("%s %q: %v", kind, ref, err)
		}
	}
	if _, err := r.cl.RemoveForeign(t.Context(), RemoveForeignArgs{Kind: "everything", Ref: hexid(1), InstanceID: testInstance}); !IsCode(err, agent.CodeInvalid) {
		t.Errorf("bad kind: %v", err)
	}
	if len(f.removals()) != 0 {
		t.Fatalf("%v", f.removals())
	}
	if s, ok := agent.SpecFor(agent.OpDockerRemove); !ok || s.RemoteOK || s.Timeout < 6*time.Minute {
		t.Fatalf("%+v", s)
	}
}

// Plan 0022 security review 3: a tag that moved to another image is not untagged, and a tag Docker
// would not take is "not offered", before any tag is removed.
func TestRemoveImageTagMovedAndUnusualTag(t *testing.T) {
	r, f := newRm(t)
	tags := []string{"a:1", "b:2"}
	fp := dockerapi.TagsHash(tags)
	f.images[imgID] = imgJSON(imgID, tags, "null")
	f.images["b:2"] = imgJSON(otherImgID, []string{"b:2"}, "null") // b:2 now names another image
	res := r.remove(KindImages, imgID, fp)
	if res.Outcome != OutcomeKept || !strings.Contains(res.Reason, "1 of 2 tags removed, then a tag changed") {
		t.Fatalf("%+v %v", res, f.removals())
	}
	if got := f.removals(); len(got) != 1 || !strings.Contains(got[0], "/images/a:1") {
		t.Fatalf("only the first tag may go: %v", got)
	}
	// An unusual tag: nothing is removed at all.
	r2, f2 := newRm(t)
	odd := []string{"ok:1", "bad tag!"}
	f2.images[imgID] = imgJSON(imgID, odd, "null")
	res = r2.remove(KindImages, imgID, dockerapi.TagsHash(odd))
	if res.Outcome != OutcomeKept || res.Reason != "not offered: unusual tag" || len(f2.removals()) != 0 {
		t.Fatalf("%+v %v", res, f2.removals())
	}
}

// Docker's refusal text can hold a path: only fixed words reach the answer.
func TestRefusalTextIsFixed(t *testing.T) {
	r, f := newRm(t)
	id := hexid(7)
	f.containers[id] = ctrJSON(id, "exited", "2026-01-02T03:04:05Z", "null")
	f.deleteCode["/containers/"+id] = 500
	res := r.remove(KindContainers, id, "2026-01-02T03:04:05Z")
	if res.Outcome != OutcomeKept || strings.Contains(res.Reason, "unable") || strings.Contains(res.Reason, "/") {
		t.Fatalf("%+v", res)
	}
}

// A network found only by name (an empty id on the container's entry) still counts as used.
func TestRemoveNetworkUsedByNameOnly(t *testing.T) {
	r, f := newRm(t)
	id := hexid(9)
	f.networks[id] = netJSON(id, "legacy-net", "local", "2026-01-02T03:04:05.5Z", "null")
	f.users["network:legacy-net"] = fmt.Sprintf(`[{"Id":"%s","Names":["/stopped"],"ImageID":"%s"}]`, hexid(1), imgID)
	res := r.remove(KindNetworks, id, "2026-01-02T03:04:05.5Z")
	if res.Outcome != OutcomeKept || !strings.HasPrefix(res.Reason, "in use now (stopped") || len(f.removals()) != 0 {
		t.Fatalf("%+v %v", res, f.removals())
	}
}
