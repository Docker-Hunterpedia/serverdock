package agentops_test

import (
	"archive/tar"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/agent"
	"github.com/Docker-Hunterpedia/serverdock/internal/agent/dockerapi"
	"github.com/Docker-Hunterpedia/serverdock/internal/agentops"
	"github.com/Docker-Hunterpedia/serverdock/internal/hub"
	"github.com/Docker-Hunterpedia/serverdock/internal/policy"
)

func digest(s string) string {
	h := sha256.Sum256([]byte(s))
	return "sha256:" + hex.EncodeToString(h[:])
}

func blobName(body string) string { return "blobs/sha256/" + digest(body)[7:] }

// builtArchive is a docker archive of one image named ref, and its manifest's digest.
// without names a part left out: "layer".
func builtArchive(ref, without string) (archive []byte, id string) {
	return builtArchiveOf(ref, strings.Repeat("this app's files ", 5000), without)
}

// builtArchiveOf is builtArchive with this layer.
func builtArchiveOf(ref, layer, without string) (archive []byte, id string) {
	config := `{"architecture":"` + runtime.GOARCH + `","os":"linux","rootfs":{"type":"layers","diff_ids":["` + digest(layer) + `"]}}`
	desc := func(mediaType, body string) string {
		return fmt.Sprintf(`{"mediaType":%q,"digest":%q,"size":%d`, mediaType, digest(body), len(body))
	}
	manifest := `{"schemaVersion":2,"config":` + desc("application/vnd.oci.image.config.v1+json", config) +
		`},"layers":[` + desc("application/vnd.oci.image.layer.v1.tar", layer) + `}]}`
	index := `{"schemaVersion":2,"manifests":[` + desc("application/vnd.oci.image.manifest.v1+json", manifest) +
		`,"annotations":{"io.containerd.image.name":"` + ref + `"}}]}`
	list := `[{"Config":"` + blobName(config) + `","RepoTags":["` + ref + `"],"Layers":["` + blobName(layer) + `"]}]`
	var b bytes.Buffer
	tw := tar.NewWriter(&b)
	files := [][2]string{{blobName(layer), layer}, {blobName(config), config}, {blobName(manifest), manifest}, {"index.json", index}, {"manifest.json", list}, {"oci-layout", "{}"}}
	if without == "layer" {
		files = files[1:]
	}
	for _, f := range files {
		_ = tw.WriteHeader(&tar.Header{Name: f[0], Mode: 0o644, Size: int64(len(f[1])), Typeflag: tar.TypeReg})
		_, _ = tw.Write([]byte(f[1]))
	}
	_ = tw.Close()
	return b.Bytes(), digest(manifest)
}

// imageDocker is a daemon that keeps names of images.
type imageDocker struct {
	mu       sync.Mutex
	names    map[string]string // name: id
	used     []string          // the image ids containers were made from
	loads    int
	manifest int // loads that brought an index.json
	hold     chan struct{}
	holding  chan struct{}
}

func (f *imageDocker) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path == "/_ping" {
		w.Header().Set("API-Version", "1.45")
		return
	}
	_, p, _ := strings.Cut(strings.TrimPrefix(r.URL.Path, "/v"), "/")
	reply := func(v any) { _ = json.NewEncoder(w).Encode(v) }
	name, isImage := strings.CutPrefix(p, "images/")
	switch {
	case p == "info":
		reply(map[string]any{"DockerRootDir": "/var/lib/docker"})
	case p == "containers/json":
		f.mu.Lock()
		defer f.mu.Unlock()
		out := []any{}
		for i, id := range f.used {
			out = append(out, map[string]any{"Id": strings.Repeat(string(rune('a'+i)), 64), "ImageID": id, "State": "exited"})
		}
		reply(out)
	case p == "images/load":
		f.load(w, r)
	case isImage && r.Method == http.MethodGet:
		f.mu.Lock()
		defer f.mu.Unlock()
		id, ok := f.names[strings.TrimSuffix(name, "/json")]
		if !ok {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		reply(map[string]any{"Id": id, "Os": "linux", "Architecture": runtime.GOARCH})
	case isImage && r.Method == http.MethodDelete:
		f.mu.Lock()
		defer f.mu.Unlock()
		if _, ok := f.names[name]; !ok {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		if r.URL.Query().Get("force") != "0" {
			w.WriteHeader(http.StatusTeapot)
			return
		}
		delete(f.names, name)
		reply([]any{map[string]string{"Untagged": name}})
	default:
		w.WriteHeader(http.StatusNotImplemented)
	}
}

func (f *imageDocker) load(w http.ResponseWriter, r *http.Request) {
	var name, id string
	tr := tar.NewReader(r.Body)
	for {
		h, err := tr.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		if h.Name != "index.json" {
			continue
		}
		var ix struct {
			Manifests []struct {
				Digest      string
				Annotations map[string]string
			}
		}
		if json.NewDecoder(tr).Decode(&ix) == nil && len(ix.Manifests) == 1 {
			name, id = ix.Manifests[0].Annotations["io.containerd.image.name"], ix.Manifests[0].Digest
		}
	}
	if f.hold != nil {
		f.holding <- struct{}{}
		<-f.hold
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.loads++
	if name == "" {
		w.WriteHeader(http.StatusInternalServerError)
		return
	}
	f.manifest++
	f.names[name] = id
	_ = json.NewEncoder(w).Encode(map[string]string{"stream": "Loaded image: " + name + "\n"})
}

func (f *imageDocker) named() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Sorted(maps.Keys(f.names))
}

type imageRig struct {
	f      *imageDocker
	c      *agentops.Client
	pulled string
	cut    func() // the connection to the panel breaks
}

// newImageRig is a hub and a remote agent's handlers, over a pipe.
func newImageRig(t *testing.T, f *imageDocker, pulled string, set ...func(*agentops.Deps)) imageRig {
	t.Helper()
	quiet := slog.New(slog.DiscardHandler)
	if f.names == nil {
		f.names = map[string]string{}
	}
	if pulled == "" {
		pulled = filepath.Join(t.TempDir(), "pulled.json")
	}
	dir, err := os.MkdirTemp("", "img")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	ln, err := net.Listen("unix", filepath.Join(dir, "d.sock"))
	if err != nil {
		t.Fatal(err)
	}
	srv := &http.Server{Handler: f}
	go func() { _ = srv.Serve(ln) }()
	t.Cleanup(func() { _ = srv.Close() })
	docker := dockerapi.New(filepath.Join(dir, "d.sock"))
	t.Cleanup(docker.Close)
	deps := agentops.Deps{Docker: docker, Instance: vcInstance, CheckCreate: policy.CheckCreateAgent, Log: quiet, Remote: true, PulledFile: pulled}
	agentops.SetDiskFree(&deps, func(string) (uint64, uint64, error) { return 100 << 30, 200 << 30, nil })
	for _, s := range set {
		s(&deps)
	}
	ops, err := agentops.Handlers(deps)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	h := hub.New(ctx, quiet)
	a, b := net.Pipe()
	var wg sync.WaitGroup
	wg.Go(func() { _ = h.Attach(ctx, hub.LocalID, a, 0) })
	wg.Go(func() {
		_ = agent.Serve(ctx, b, agent.Config{Version: "1.0.0", Mode: agent.ModeLocal, Ops: ops}, 0, quiet)
	})
	t.Cleanup(func() { cancel(); wg.Wait() })
	for range 1000 {
		if s, ok := h.Get(hub.LocalID); ok {
			<-s.HelloDone()
			return imageRig{f: f, c: agentops.NewClient(s), pulled: pulled, cut: func() { _ = a.Close() }}
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("no session")
	return imageRig{}
}

func (r imageRig) send(ref string, archive []byte) (string, error) {
	return r.c.ImageIn(context.Background(), ref, func(w io.Writer) error {
		_, err := w.Write(archive)
		return err
	})
}

func code(err error) string {
	var oe *agent.OpError
	if errors.As(err, &oe) {
		return oe.Code
	}
	return ""
}

func TestImageIn(t *testing.T) {
	const ref = "serverdock.invalid/s7:b3"
	r := newImageRig(t, &imageDocker{}, "")
	archive, want := builtArchive(ref, "")
	id, err := r.send(ref, archive)
	if err != nil || id != want {
		t.Fatalf("%q %v, want %q", id, err, want)
	}
	if got := agentops.BuiltNames(r.pulled); !maps.Equal(got, map[string]string{ref: want}) {
		t.Errorf("list %v", got)
	}
	// Sent again, as after an answer that got lost: the name is this agent's own.
	if _, err := r.send(ref, archive); err != nil {
		t.Errorf("again: %v", err)
	}
}

func TestImageInRefuses(t *testing.T) {
	const ref = "serverdock.invalid/s7:b3"
	good, _ := builtArchive(ref, "")
	missing, _ := builtArchive(ref, "layer")
	other, _ := builtArchive("serverdock.invalid/s8:b3", "")
	nginx, _ := builtArchive("nginx:latest", "")
	full := func(d *agentops.Deps) {
		agentops.SetDiskFree(d, func(string) (uint64, uint64, error) { return 1 << 29, 200 << 30, nil })
	}
	for name, c := range map[string]struct {
		names   map[string]string
		archive []byte
		set     []func(*agentops.Deps)
		code    string
	}{
		"a name that is here and not ours": {map[string]string{ref: digest("theirs")}, good, nil, agent.CodeConflict},
		"a layer it does not carry":        {nil, missing, nil, agent.CodePolicy},
		"another service's image":          {nil, other, nil, agent.CodePolicy},
		"another image":                    {nil, nginx, nil, agent.CodePolicy},
		"not an archive":                   {nil, bytes.Repeat([]byte("x"), 4096), nil, agent.CodePolicy},
		"a full disk":                      {nil, good, []func(*agentops.Deps){full}, agent.CodeDiskFull},
	} {
		f := &imageDocker{names: maps.Clone(c.names)}
		r := newImageRig(t, f, "", c.set...)
		_, err := r.send(ref, c.archive)
		if code(err) != c.code {
			t.Errorf("%s: %v, want %s", name, err, c.code)
		}
		if f.manifest != 0 || !slices.Equal(f.named(), slices.Sorted(maps.Keys(c.names))) {
			t.Errorf("%s: names %q, %d loads with metadata", name, f.named(), f.manifest)
		}
		if got := agentops.BuiltNames(r.pulled); len(got) != 0 {
			t.Errorf("%s: list %v", name, got)
		}
	}
}

// Plan 0045 crash point 11: an image half received leaves no name and no entry.
func TestHalfTransferLeavesNoImage(t *testing.T) {
	const ref = "serverdock.invalid/s7:b3"
	archive, _ := builtArchive(ref, "")
	broke := errors.New("the builder broke")
	for name, sent := range map[string][]byte{"half of it": archive[:len(archive)/2], "all of it, then a failed build": archive} {
		f := &imageDocker{}
		r := newImageRig(t, f, "")
		_, err := r.c.ImageIn(context.Background(), ref, func(w io.Writer) error {
			_, _ = w.Write(sent)
			return broke
		})
		if !errors.Is(err, broke) {
			t.Errorf("%s: %v", name, err)
		}
		if f.manifest != 0 || len(f.named()) != 0 || len(agentops.BuiltNames(r.pulled)) != 0 {
			t.Errorf("%s: names %q, list %v", name, f.named(), agentops.BuiltNames(r.pulled))
		}
	}
}

// A cut link ends the load: what removing or revoking a server does to it (S4).
func TestImageInEndsWhenTheSessionDoes(t *testing.T) {
	const ref = "serverdock.invalid/s7:b3"
	archive, _ := builtArchive(ref, "")
	f := &imageDocker{}
	r := newImageRig(t, f, "")
	sent := make(chan struct{})
	ended := make(chan error, 1)
	gate := make(chan struct{})
	go func() {
		_, err := r.c.ImageIn(context.Background(), ref, func(w io.Writer) error {
			_, _ = w.Write(archive[:len(archive)/2])
			close(sent)
			<-gate
			return errors.New("cut")
		})
		ended <- err
	}()
	<-sent
	for range 500 {
		if len(agentops.BuiltNames(r.pulled)) == 1 {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	r.cut()
	close(gate)
	if err := <-ended; err == nil {
		t.Fatal("no error")
	}
	for range 500 {
		if len(agentops.BuiltNames(r.pulled)) == 0 {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if f.manifest != 0 || len(f.named()) != 0 || len(agentops.BuiltNames(r.pulled)) != 0 {
		t.Fatalf("names %q, list %v", f.named(), agentops.BuiltNames(r.pulled))
	}
}

// One image_in or built_images_remove at a time (D4).
func TestImageInIsAloneOnTheServer(t *testing.T) {
	const ref = "serverdock.invalid/s7:b3"
	archive, _ := builtArchive(ref, "")
	f := &imageDocker{hold: make(chan struct{}), holding: make(chan struct{}, 1)}
	r := newImageRig(t, f, "", func(d *agentops.Deps) { agentops.SetImageWait(d, 100*time.Millisecond) })
	first := make(chan error, 1)
	go func() {
		_, err := r.send(ref, archive)
		first <- err
	}()
	<-f.holding
	if _, err := r.send("serverdock.invalid/s7:b4", archive); code(err) != agent.CodeConflict {
		t.Errorf("a second load: %v", err)
	}
	if _, err := r.c.BuiltImagesRemove(context.Background(), agentops.BuiltImagesRemoveArgs{Service: 7, Below: 9}); code(err) != agent.CodeConflict {
		t.Errorf("a removal beside it: %v", err)
	}
	close(f.hold)
	if err := <-first; err != nil {
		t.Fatal(err)
	}
}

func writeBuilt(t *testing.T, pulled string, entries map[string]string) {
	t.Helper()
	list := []map[string]string{}
	for ref, id := range entries {
		list = append(list, map[string]string{"ref": ref, "id": id})
	}
	raw, _ := json.Marshal(list)
	if err := os.WriteFile(filepath.Join(filepath.Dir(pulled), "built.json"), raw, 0o600); err != nil {
		t.Fatal(err)
	}
}

// The list is bounded and drops no name Docker still has (M2).
func TestImageInWithAFullList(t *testing.T) {
	const ref = "serverdock.invalid/s7:b3"
	archive, _ := builtArchive(ref, "")
	entries, names := map[string]string{}, map[string]string{}
	for i := range agentops.MaxBuilt {
		n := fmt.Sprintf("serverdock.invalid/s9:b%d", i+1)
		entries[n], names[n] = digest(n), digest(n)
	}
	pulled := filepath.Join(t.TempDir(), "pulled.json")
	writeBuilt(t, pulled, entries)
	f := &imageDocker{names: names}
	r := newImageRig(t, f, pulled)
	if _, err := r.send(ref, archive); code(err) != agent.CodeConflict || f.loads != 0 {
		t.Fatalf("a full list: %v, %d loads", err, f.loads)
	}
	f.mu.Lock()
	delete(f.names, "serverdock.invalid/s9:b1") // removed by hand
	f.mu.Unlock()
	if _, err := r.send(ref, archive); err != nil {
		t.Fatal(err)
	}
	got := agentops.BuiltNames(pulled)
	if _, gone := got["serverdock.invalid/s9:b1"]; gone || got[ref] == "" || len(got) != agentops.MaxBuilt {
		t.Fatalf("%d entries", len(got))
	}
}

func TestBuiltImagesRemove(t *testing.T) {
	name := func(service, build int) string { return fmt.Sprintf("serverdock.invalid/s%d:b%d", service, build) }
	kept, inUse := digest("kept"), digest("in use")
	entries := map[string]string{
		name(1, 1):  digest("old"),
		name(1, 2):  kept,
		name(1, 3):  inUse,
		name(1, 4):  "",            // the panel died before it had the id
		name(1, 5):  digest("new"), // arrived after the panel read what to keep (D1)
		name(1, 6):  digest("gone"),
		name(12, 1): digest("another service"),
	}
	names := map[string]string{}
	for ref, id := range entries {
		names[ref] = id
	}
	names[name(1, 4)] = digest("half")
	delete(names, name(1, 6))
	names[name(1, 7)] = digest("not in the list")
	pulled := filepath.Join(t.TempDir(), "pulled.json")
	writeBuilt(t, pulled, entries)
	// A restarted agent reads its list again.
	f := &imageDocker{names: names, used: []string{inUse}}
	r := newImageRig(t, f, pulled)
	n, err := r.c.BuiltImagesRemove(context.Background(), agentops.BuiltImagesRemoveArgs{Service: 1, Below: 5, Keep: []string{kept}})
	if err != nil || n != 2 {
		t.Fatalf("%d %v", n, err)
	}
	if want := []string{name(12, 1), name(1, 2), name(1, 3), name(1, 5), name(1, 7)}; !slices.Equal(f.named(), slices.Sorted(slices.Values(want))) {
		t.Errorf("names %q", f.named())
	}
	left := slices.Sorted(maps.Keys(agentops.BuiltNames(pulled)))
	// b6 was below the bound and Docker had it no more: its entry is gone too.
	if want := []string{name(12, 1), name(1, 2), name(1, 3), name(1, 5), name(1, 6)}; !slices.Equal(left, slices.Sorted(slices.Values(want))) && !slices.Equal(left, slices.Sorted(slices.Values(want[:4]))) {
		t.Errorf("list %q", left)
	}
}

// Of a service's names for one image the newest stays, so that rebuilds from cache do not
// fill the list while that image is live.
func TestRebuiltNamesOfALiveImage(t *testing.T) {
	id := digest("same")
	entries, names := map[string]string{}, map[string]string{}
	for i := 1; i <= 4; i++ {
		n := fmt.Sprintf("serverdock.invalid/s1:b%d", i)
		entries[n], names[n] = id, id
	}
	entries["serverdock.invalid/s2:b1"], names["serverdock.invalid/s2:b1"] = id, id
	pulled := filepath.Join(t.TempDir(), "pulled.json")
	writeBuilt(t, pulled, entries)
	r := newImageRig(t, &imageDocker{names: names, used: []string{id}}, pulled)
	n, err := r.c.BuiltImagesRemove(context.Background(), agentops.BuiltImagesRemoveArgs{Service: 1, Below: 9, Keep: []string{id}})
	left := slices.Sorted(maps.Keys(agentops.BuiltNames(pulled)))
	if err != nil || n != 3 || len(left) != 2 || left[1] != "serverdock.invalid/s2:b1" {
		t.Fatalf("%d %v %q", n, err, left)
	}
}

func TestImageInFailsWhenTheIDCannotBeSaved(t *testing.T) {
	const ref = "serverdock.invalid/s7:b3"
	archive, _ := builtArchive(ref, "")
	f := &imageDocker{hold: make(chan struct{}), holding: make(chan struct{})}
	r := newImageRig(t, f, "")
	file := filepath.Join(filepath.Dir(r.pulled), "built.json")
	sent := make(chan error, 1)
	go func() {
		_, err := r.send(ref, archive)
		sent <- err
	}()
	<-f.holding
	// The name is saved by now; the id that follows has nowhere to go.
	if err := os.Remove(file); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(file, "x"), 0o700); err != nil {
		t.Fatal(err)
	}
	close(f.hold)
	if err := <-sent; code(err) != agent.CodeUnavailable {
		t.Fatalf("%v", err)
	}
}

// An image that arrives while another is being loaded or a clean-up runs waits its turn.
func TestImageInWaitsForTheImageLock(t *testing.T) {
	const ref, next = "serverdock.invalid/s7:b3", "serverdock.invalid/s7:b4"
	a, _ := builtArchive(ref, "")
	b, want := builtArchive(next, "")
	f := &imageDocker{hold: make(chan struct{}), holding: make(chan struct{}, 2)}
	r := newImageRig(t, f, "")
	first := make(chan error, 1)
	go func() { _, err := r.send(ref, a); first <- err }()
	<-f.holding
	second := make(chan error, 1)
	go func() {
		id, err := r.send(next, b)
		if err == nil && id != want {
			err = errors.New("another id: " + id)
		}
		second <- err
	}()
	select {
	case err := <-second:
		t.Fatalf("it did not wait: %v", err)
	case <-time.After(200 * time.Millisecond):
	}
	close(f.hold)
	if err := errors.Join(<-first, <-second); err != nil {
		t.Fatal(err)
	}
}
