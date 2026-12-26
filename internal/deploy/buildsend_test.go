package deploy

import (
	"archive/tar"
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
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
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/actions"
	"github.com/Docker-Hunterpedia/serverdock/internal/agent"
	"github.com/Docker-Hunterpedia/serverdock/internal/agent/dockerapi"
	"github.com/Docker-Hunterpedia/serverdock/internal/agentops"
	"github.com/Docker-Hunterpedia/serverdock/internal/build"
	"github.com/Docker-Hunterpedia/serverdock/internal/hub"
	"github.com/Docker-Hunterpedia/serverdock/internal/jobs"
	"github.com/Docker-Hunterpedia/serverdock/internal/policy"
)

const sendInstance = "0123456789abcdef0123456789abcdef"

// sendDaemon is a Docker daemon that keeps the names of loaded images.
type sendDaemon struct {
	mu    sync.Mutex
	root  string // DockerRootDir
	names map[string]string
}

func (f *sendDaemon) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path == "/_ping" {
		w.Header().Set("API-Version", "1.45")
		return
	}
	_, p, _ := strings.Cut(strings.TrimPrefix(r.URL.Path, "/v"), "/")
	// A load is read without the lock: Docker answers other calls meanwhile.
	if !strings.HasSuffix(p, "images/load") {
		f.mu.Lock()
		defer f.mu.Unlock()
	}
	reply := func(v any) { _ = json.NewEncoder(w).Encode(v) }
	name, isImage := strings.CutPrefix(p, "images/")
	switch {
	case strings.HasSuffix(r.URL.Path, "/version"):
		reply(map[string]any{"ApiVersion": "1.45", "Version": "29.0.0"})
	case p == "info":
		reply(map[string]any{"DockerRootDir": f.root, "MemTotal": 1 << 30, "NCPU": 1})
	case p == "containers/json":
		reply([]any{})
	case p == "images/load":
		ref, id := "", ""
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
				ref, id = ix.Manifests[0].Annotations["io.containerd.image.name"], ix.Manifests[0].Digest
			}
		}
		if ref == "" {
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		f.mu.Lock()
		f.names[ref] = id
		f.mu.Unlock()
		reply(map[string]string{"stream": "Loaded image: " + ref + "\n"})
	case isImage && r.Method == http.MethodGet:
		id, ok := f.names[strings.TrimSuffix(name, "/json")]
		if !ok {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		reply(map[string]any{"Id": id, "Os": "linux", "Architecture": runtime.GOARCH})
	case isImage && r.Method == http.MethodDelete:
		if _, ok := f.names[name]; !ok {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		delete(f.names, name)
		reply([]any{map[string]string{"Untagged": name}})
	default:
		w.WriteHeader(http.StatusNotImplemented)
	}
}

func (f *sendDaemon) named() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Sorted(maps.Keys(f.names))
}

func newSendDaemon(t *testing.T, root string) (*sendDaemon, *dockerapi.Client) {
	t.Helper()
	f := &sendDaemon{root: root, names: map[string]string{}}
	dir, err := os.MkdirTemp("", "snd")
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
	return f, docker
}

// pipeAgent is a hub and an agent with these ops over a pipe.
func pipeAgent(t *testing.T, ops map[string]agent.Handler) (s *hub.Session, cut func()) {
	t.Helper()
	quiet := slog.New(slog.DiscardHandler)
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
			return s, func() { _ = a.Close() }
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("no session")
	return nil, nil
}

func roomyDisk(string) (free, total uint64, err error) { return 100 << 30, 200 << 30, nil }

// sendTarget is an enrolled server with the real agent handlers over a fake Docker.
type sendTarget struct {
	d      *sendDaemon
	s      *hub.Session
	leased atomic.Int32 // leases taken and not released
	took   []string
}

func (s *sendTarget) For(_ context.Context, srv Server, caps ...string) (*Lease, error) {
	s.leased.Add(1)
	s.took = append(s.took, srv.Name+" "+strings.Join(caps, ","))
	return &Lease{Ops: agentops.NewClient(s.s), release: func() { s.leased.Add(-1) }}, nil
}

func newSendTarget(t *testing.T, root string, set ...func(map[string]agent.Handler)) *sendTarget {
	t.Helper()
	d, docker := newSendDaemon(t, root)
	ops, err := agentops.Handlers(agentops.Deps{Docker: docker, Instance: sendInstance, CheckCreate: policy.CheckCreateAgent,
		Log: slog.New(slog.DiscardHandler), Remote: true, PulledFile: filepath.Join(t.TempDir(), "pulled.json"), DiskFree: roomyDisk})
	if err != nil {
		t.Fatal(err)
	}
	// server_info answers with the same roomy disk, when the daemon's root is there at all.
	info := ops[agent.OpServerInfo]
	ops[agent.OpServerInfo] = func(ctx context.Context, raw json.RawMessage, out *agent.Out) (any, error) {
		v, err := info(ctx, raw, out)
		if r, ok := v.(agent.ServerInfoResult); ok && r.DockerRootFreeBytes != agent.FreeUnknown {
			r.DockerRootFreeBytes, r.DockerRootTotalBytes = 100<<30, 200<<30
			return r, err
		}
		return v, err
	}
	for _, f := range set {
		f(ops)
	}
	s, _ := pipeAgent(t, ops)
	return &sendTarget{d: d, s: s}
}

func shaOf(s string) string {
	h := sha256.Sum256([]byte(s))
	return hex.EncodeToString(h[:])
}

// sendArchive is a docker archive of one image with this layer, named ref in its index and
// named in manifest.json.
func sendArchive(ref, named, label, layer string) []byte {
	config := `{"architecture":"` + runtime.GOARCH + `","os":"linux","config":{"Labels":{` + label + `}},"rootfs":{"type":"layers","diff_ids":["sha256:` + shaOf(layer) + `"]}}`
	desc := func(mediaType, body string) string {
		return fmt.Sprintf(`{"mediaType":%q,"digest":"sha256:%s","size":%d`, mediaType, shaOf(body), len(body))
	}
	manifest := `{"schemaVersion":2,"config":` + desc("application/vnd.oci.image.config.v1+json", config) +
		`},"layers":[` + desc("application/vnd.oci.image.layer.v1.tar", layer) + `}]}`
	index := `{"schemaVersion":2,"manifests":[` + desc("application/vnd.oci.image.manifest.v1+json", manifest) +
		`,"annotations":{"io.containerd.image.name":"` + ref + `"}}]}`
	blob := func(body string) string { return "blobs/sha256/" + shaOf(body) }
	list := `[{"Config":"` + blob(config) + `","RepoTags":["` + named + `"],"Layers":["` + blob(layer) + `"]}]`
	var b bytes.Buffer
	tw := tar.NewWriter(&b)
	for _, f := range [][2]string{{blob(layer), layer}, {blob(config), config}, {blob(manifest), manifest}, {"index.json", index}, {"manifest.json", list}, {"oci-layout", "{}"}} {
		_ = tw.WriteHeader(&tar.Header{Name: f[0], Mode: 0o644, Size: int64(len(f[1])), Typeflag: tar.TypeReg})
		_, _ = tw.Write([]byte(f[1]))
	}
	_ = tw.Close()
	return b.Bytes()
}

// sparseLayer is a few KiB that Docker would write as 1 TB.
func sparseLayer(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	f, err := os.Create(filepath.Join(dir, "big"))
	if err != nil {
		t.Fatal(err)
	}
	if err := errors.Join(f.Truncate(1<<40), f.Close()); err != nil {
		t.Fatal(err)
	}
	raw, err := exec.Command("tar", "-C", dir, "-S", "--format=posix", "-cf", "-", "big").Output()
	if err != nil {
		t.Skip("tar cannot write a sparse file here")
	}
	return string(raw)
}

// hugeEntry begins an archive whose first blob is said to be 11 GB.
func hugeEntry() []byte {
	var b bytes.Buffer
	_ = tar.NewWriter(&b).WriteHeader(&tar.Header{Name: "blobs/sha256/" + shaOf("x"), Mode: 0o644, Size: 11 << 30, Typeflag: tar.TypeReg})
	return append(b.Bytes(), make([]byte, 4096)...)
}

// layerTar is a layer of one file of n bytes.
func layerTar(n int64) string {
	var b bytes.Buffer
	tw := tar.NewWriter(&b)
	_ = tw.WriteHeader(&tar.Header{Name: "f", Mode: 0o644, Size: n, Typeflag: tar.TypeReg})
	_, _ = tw.Write(make([]byte, n))
	_ = tw.Close()
	return b.String()
}

// hostileBuilder is a builder that sends what it likes: these archive bytes, then the end of
// a good build, or with fail set the end of a failed one.
func hostileBuilder(t *testing.T, archive []byte, fail bool) *agentops.Client {
	t.Helper()
	s, _ := pipeAgent(t, map[string]agent.Handler{agent.OpBuildRun: func(ctx context.Context, _ json.RawMessage, out *agent.Out) (any, error) {
		w, release, err := out.Data(ctx)
		if err != nil {
			return nil, err
		}
		defer release()
		fw := agentops.NewFrameWriter(w)
		for p := archive; len(p) > 0; {
			n := min(len(p), 32<<10)
			if _, err := fw.Write(append([]byte{'a'}, p[:n]...)); err != nil {
				return nil, err
			}
			p = p[n:]
		}
		if fail {
			_, _ = fw.Write([]byte(`x{"code":"` + build.CodeBuild + `","msg":"it broke"}`))
			_ = fw.Abort()
			return nil, &agent.OpError{Code: agent.CodeDocker, Msg: "the build failed"}
		}
		return struct{}{}, fw.Close()
	}})
	return agentops.NewClient(s)
}

const sendRef = "serverdock.invalid/s7:b3"

func sendRequest(sink build.Sink) build.Request {
	return build.Request{Repo: build.Repo{Host: "github.com", Path: "acme/app", URL: "https://github.com/acme/app.git"},
		Ref: "main", Commit: strings.Repeat("a", 40), Dockerfile: "Dockerfile", Tag: sendRef, Sink: sink}
}

// A builder is believed in nothing, whether the app runs on an enrolled server or on this
// one: what does not pass leaves no image on the target (plan 0045).
func TestHostileBuilderLeavesNothing(t *testing.T) {
	good := sendArchive(sendRef, sendRef, "", layerTar(4096))
	cases := []struct {
		name    string
		archive []byte
		fail    bool
		ok      bool
	}{
		{name: "good", archive: good, ok: true},
		{name: "index names another app", archive: sendArchive("serverdock.invalid/s8:b1", sendRef, "", layerTar(4096))},
		{name: "list names another image", archive: sendArchive(sendRef, "nginx:latest", "", layerTar(4096))},
		{name: "reserved label", archive: sendArchive(sendRef, sendRef, `"serverdock.instance":"x"`, layerTar(4096))},
		{name: "layer of 1 TB when unpacked", archive: sendArchive(sendRef, sendRef, "", sparseLayer(t))},
		{name: "11 GB", archive: hugeEntry()},
		{name: "not an archive", archive: []byte(strings.Repeat("x", 4096))},
		{name: "build fails after the archive", archive: good[:len(good)/2], fail: true},
		{name: "cut short", archive: good[:len(good)/2]},
	}
	for _, c := range cases {
		for _, target := range []string{"enrolled", "panel"} {
			t.Run(target+"/"+c.name, func(t *testing.T) {
				log := build.NewLogBuffer(nil)
				var d *sendDaemon
				var sink build.Sink
				var lt *sendTarget
				if target == "enrolled" {
					lt = newSendTarget(t, t.TempDir())
					d, sink = lt.d, (&BuildEngine{Servers: lt}).sendSink(RemoteServer("box"), sendRef, log, nil)
				} else {
					var docker *dockerapi.Client
					d, docker = newSendDaemon(t, t.TempDir())
					sink = build.New(build.Config{Docker: docker, Instance: sendInstance, Unpack: build.UnpackLayer,
						Free: roomyDisk}).LoadSink(sendRef, log)
				}
				res, err := hostileBuilder(t, c.archive, c.fail).RunBuild(context.Background(), sendRequest(sink), log, nil)
				if c.ok {
					if err != nil || res.ImageID == "" || !slices.Equal(d.named(), []string{sendRef}) {
						t.Fatalf("%v %+v %v\n%s", err, res, d.named(), logText(log))
					}
				} else if err == nil || len(d.named()) != 0 {
					t.Fatalf("err %v, the target holds %v", err, d.named())
				}
				t.Log(err)
				if lt != nil && lt.leased.Load() != 0 {
					t.Fatalf("%d leases are still held", lt.leased.Load())
				}
			})
		}
	}
}

func TestCheckTargetRefusesWhatCannotBeSent(t *testing.T) {
	ctx := context.Background()
	lt := newSendTarget(t, t.TempDir())
	now := time.Now()
	e := &BuildEngine{Servers: lt, Now: func() time.Time { return now }}
	box := RemoteServer("box")
	if _, err := e.checkTarget(ctx, box); err != nil {
		t.Fatal(err)
	}
	e.setLate(box)
	if _, err := e.checkTarget(ctx, RemoteServer("BOX")); err == nil || !strings.Contains(err.Error(), "still be unpacking") {
		t.Fatalf("after a late stop: %v", err)
	}
	log := build.NewLogBuffer(nil)
	_, err := e.sendSink(box, sendRef, log, nil)(ctx, bytes.NewReader(sendArchive(sendRef, sendRef, "", layerTar(10))))
	if err == nil || !strings.Contains(err.Error(), "still be unpacking") || len(lt.d.named()) != 0 {
		t.Fatalf("after a late stop: %v %v", err, lt.d.named())
	}
	now = now.Add(lateWait + time.Second)
	if _, err := e.checkTarget(ctx, box); err != nil {
		t.Fatal(err)
	}

	noDisk := newSendTarget(t, filepath.Join(t.TempDir(), "gone"))
	if _, err := (&BuildEngine{Servers: noDisk}).checkTarget(ctx, box); err == nil || !strings.Contains(err.Error(), build.ErrNoRoomKnown.Error()[1:]) {
		t.Fatalf("unknown free space: %v", err)
	}
	other := newSendTarget(t, t.TempDir(), func(ops map[string]agent.Handler) {
		ops[agent.OpServerInfo] = func(context.Context, json.RawMessage, *agent.Out) (any, error) {
			r := agent.ServerInfoResult{DockerRootFreeBytes: 100 << 30}
			r.Instance, r.NowMS, r.Agent, r.Arch = sendInstance, time.Now().UnixMilli(), "test", "s390x"
			return r, nil
		}
	})
	if arch, err := (&BuildEngine{Servers: other}).checkTarget(ctx, box); err != nil || arch != "s390x" {
		t.Fatalf("another processor: %v", err)
	}
}

// What the daily job and a deploy take and keep, read together: a build that has not ended
// keeps every name from its number on, and what queued and running deploys name stays.
func TestBuiltRemovalAndDailyClean(t *testing.T) {
	ctx := context.Background()
	b := newBuildRig(t)
	b.createGit("web", m{"deploy": true})
	b.createGit("idle", m{"git": m{"repo_url": "https://github.com/acme/other.git", "branch": "main"}})
	mustExec(t, b.st, `UPDATE builds SET status = 'succeeded'`)
	var svc int64
	if err := b.st.R.QueryRow(`SELECT id FROM services WHERE name = 'web'`).Scan(&svc); err != nil {
		t.Fatal(err)
	}
	onServer(t, b, "box")

	lt := newSendTarget(t, t.TempDir())
	b.e.Servers = lt
	names := map[int]string{}
	ids := map[int]string{}
	for n := 1; n <= 4; n++ {
		names[n] = fmt.Sprintf("serverdock.invalid/s%d:b%d", svc, n)
		id, err := b.e.sendSink(RemoteServer("box"), names[n], build.NewLogBuffer(nil), nil)(ctx,
			bytes.NewReader(sendArchive(names[n], names[n], "", layerTar(int64(n*100)))))
		if err != nil {
			t.Fatal(err)
		}
		ids[n] = id
	}
	mustExec(t, b.st, `INSERT INTO builds(service_id, number, status, trigger, ref, actor_kind, actor_id, created_at)
		SELECT service_id, n.value, 'succeeded', trigger, ref, actor_kind, actor_id, created_at FROM builds, json_each('[2,3,4]') n WHERE service_id = ? AND number = 1`, svc)
	mustExec(t, b.st, `UPDATE builds SET status = 'running' WHERE service_id = ? AND number = 3`, svc)
	mustExec(t, b.st, `INSERT INTO deploys(service_id, number, kind, snapshot_json, status, image_id, actor_kind, actor_id, created_at)
		VALUES (?, 9, 'deploy', json_object('image_ref', ?, 'image_id', ?), 'queued', ?, 'user', 'u', 'x')`, svc, names[1], ids[1], ids[1])

	a, ok, err := builtRemoval(ctx, b.st, svc)
	if err != nil || !ok || a.Below != 3 || !slices.Contains(a.Keep, ids[1]) {
		t.Fatalf("%+v %v %v", a, ok, err)
	}
	b.e.CleanBuiltImages(ctx)
	// b1 is queued to be deployed, b3 is being built, b4 is newer than it.
	want := []string{names[1], names[3], names[4]}
	if got := lt.d.named(); !slices.Equal(got, want) || lt.leased.Load() != 0 {
		t.Fatalf("%v, want %v (leases %d)", got, want, lt.leased.Load())
	}
	// Once nothing names b1 and nothing builds, only the newest name's rules are left.
	mustExec(t, b.st, `DELETE FROM deploys`)
	mustExec(t, b.st, `UPDATE builds SET status = 'failed' WHERE number = 3 AND service_id = ?`, svc)
	lt.s.SetFacts(hub.Facts{HasInfo: true, Caps: []string{agent.CapImage}})
	r := &Runner{lease: &Lease{Ops: agentops.NewClient(lt.s), caller: &boundCaller{s: lt.s}}}
	r.cfg.DB, r.cfg.Log = b.st, slog.New(slog.DiscardHandler)
	r.removeOldBuilt(ctx, svc)
	if got := lt.d.named(); len(got) != 0 {
		t.Fatalf("%v", got)
	}
}

func logText(l *build.LogBuffer) string { s, _ := l.Text(); return s }

// onServer puts the rig's projects on a server, which the schema never does later.
func onServer(t *testing.T, b *buildRig, name string) {
	t.Helper()
	mustExec(t, b.st, `INSERT INTO servers(name, state, created_at, updated_at) VALUES (?, 'pending', '2026-01-01', '2026-01-01')`, name)
	mustExec(t, b.st, `DROP TRIGGER projects_server_fixed`)
	mustExec(t, b.st, `UPDATE projects SET server_name = ?`, name)
}

// noSource stands for an uploaded folder.
type noSource struct{ build.Source }

// A builder's lease is held for the build, the panel's time limit travels with it, and an
// uploaded folder is built here whatever the builder is.
func TestRunOnABuilder(t *testing.T) {
	ctx := context.Background()
	b := newBuildRig(t)
	got := make(chan build.RemoteArgs, 1)
	s, _ := pipeAgent(t, map[string]agent.Handler{agent.OpBuildRun: func(_ context.Context, raw json.RawMessage, _ *agent.Out) (any, error) {
		var a build.RemoteArgs
		_ = json.Unmarshal(raw, &a)
		got <- a
		return nil, &agent.OpError{Code: agent.CodeUnavailable, Msg: "not a builder"}
	}})
	lt := &sendTarget{s: s}
	b.e.Servers = lt
	log := build.NewLogBuffer(nil)
	req := sendRequest(func(context.Context, io.Reader) (string, error) { return "", nil })
	if _, err := b.e.runOn(ctx, RemoteServer("maker"), req, log, nil); err == nil || !strings.Contains(err.Error(), "not a builder") {
		t.Fatalf("%v", err)
	}
	set, err := build.LoadSettings(ctx, b.st.R)
	if err != nil {
		t.Fatal(err)
	}
	if a := <-got; a.TimeoutS != set.TimeoutS || lt.leased.Load() != 0 || !slices.Equal(lt.took, []string{"maker " + agent.CapBuild}) {
		t.Fatalf("timeout %d, leases %v %d", a.TimeoutS, lt.took, lt.leased.Load())
	}
	req.Source, req.Repo, req.Ref, req.Commit = noSource{}, build.Repo{}, "", ""
	if _, err := b.e.runOn(ctx, RemoteServer("maker"), req, log, func(string) {}); err != nil {
		t.Fatal(err)
	}
	if len(b.fb.reqs) != 1 || len(lt.took) != 1 || !strings.Contains(logText(log), "A folder you send is built on this server.") {
		t.Fatalf("%d %v %q", len(b.fb.reqs), lt.took, logText(log))
	}
}

// A build of an app on another server is checked before anything is built, hands its image
// to that server, and records nothing for this one.
func TestBuildForAnotherServer(t *testing.T) {
	b := newBuildRig(t)
	var jobs [2]int64
	for i, name := range []string{"web", "api"} {
		out := b.createGit(name, m{"deploy": true})
		if err := b.st.R.QueryRow(`SELECT b.job_id FROM builds b JOIN services s ON s.id = b.service_id WHERE s.name = ? AND b.number = ?`, name, out.Build.Build).Scan(&jobs[i]); err != nil {
			t.Fatal(err)
		}
	}
	onServer(t, b, "box")
	b.e.Servers = newSendTarget(t, filepath.Join(t.TempDir(), "gone"))
	_ = b.runJob(jobs[0])
	if len(b.fb.reqs) != 0 {
		t.Fatal("it was built although its image cannot be sent")
	}
	b.e.Servers = newSendTarget(t, t.TempDir())
	if err := b.runJob(jobs[1]); err != nil {
		t.Fatal(err)
	}
	var recorded int
	if err := b.st.R.QueryRow(`SELECT COUNT(*) FROM managed_images`).Scan(&recorded); err != nil {
		t.Fatal(err)
	}
	if len(b.fb.reqs) != 1 || b.fb.reqs[0].Sink == nil || recorded != 0 {
		t.Fatalf("%d builds, %d images recorded here", len(b.fb.reqs), recorded)
	}
}

func TestBuiltAppOnAnotherServerNeedsItsAgentToTakeImages(t *testing.T) {
	gate := errors.New("the agent on box is too old for this")
	b := newBuildRig(t)
	in := m{"project": "far", "server": "box", "name": "web", "container_port": 80,
		"git": m{"repo_url": "https://github.com/acme/app.git", "branch": "main"}}
	var asked []string
	d := &svcDeps{ServiceDeps: ServiceDeps{DB: b.st, Gate: gateFunc(func() error { asked = append(asked, "x"); return gate })}}
	if err := d.builtImageGate(context.Background(), "far", "box"); err == nil || !strings.Contains(err.Error(), "too old") {
		t.Fatalf("%v %v", err, in)
	}
	gate = nil
	if err := d.builtImageGate(context.Background(), "far", "box"); err != nil {
		t.Fatal(err)
	}
	if err := d.builtImageGate(context.Background(), "p", ""); err != nil || len(asked) != 2 {
		t.Fatalf("this server is asked nothing: %v %d", err, len(asked))
	}
}

// The target's lease is not held for a builder that only shows signs of life: the sending
// ends when the target answers, and after a silence (plan 0045, security S1).
func TestSendingEndsWithAQuietBuilder(t *testing.T) {
	quiet := func(t *testing.T) *agentops.Client {
		s, _ := pipeAgent(t, map[string]agent.Handler{agent.OpBuildRun: func(ctx context.Context, _ json.RawMessage, out *agent.Out) (any, error) {
			w, release, err := out.Data(ctx)
			if err != nil {
				return nil, err
			}
			defer release()
			fw := agentops.NewFrameWriter(w)
			_, _ = fw.Write([]byte("ax"))
			for {
				select {
				case <-ctx.Done():
					return nil, ctx.Err()
				case <-time.After(50 * time.Millisecond):
					_ = fw.Alive()
				}
			}
		}})
		return agentops.NewClient(s)
	}
	refusing := func(ops map[string]agent.Handler) {
		ops[agent.OpImageIn] = func(context.Context, json.RawMessage, *agent.Out) (any, error) {
			return nil, &agent.OpError{Code: agent.CodeStalled, Msg: "the target gave up"}
		}
	}
	for name, c := range map[string]struct {
		set     []func(map[string]agent.Handler)
		silence time.Duration
		want    string
	}{
		"the target answers":  {set: []func(map[string]agent.Handler){refusing}, silence: time.Hour, want: "the target gave up"},
		"the builder is mute": {silence: 300 * time.Millisecond, want: "stood still"},
	} {
		t.Run(name, func(t *testing.T) {
			lt := newSendTarget(t, t.TempDir(), c.set...)
			log := build.NewLogBuffer(nil)
			e := &BuildEngine{Servers: lt, sendSilence: c.silence}
			ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
			defer cancel()
			_, err := quiet(t).RunBuild(ctx, sendRequest(e.sendSink(RemoteServer("box"), sendRef, log, nil)), log, nil)
			if err == nil || !strings.Contains(err.Error(), c.want) || ctx.Err() != nil || lt.leased.Load() != 0 {
				t.Fatalf("%v (leases %d, %v)", err, lt.leased.Load(), ctx.Err())
			}
		})
	}
}

// Only fixed texts of a delivery or a builder reach a commit status.
func TestCommitStatusNamesNoServer(t *testing.T) {
	for _, code := range []string{build.CodeLoad, build.CodeBuilder} {
		if got := publicStatus(code, "box: only 3.2 GB are free there"); strings.Contains(got, "box") || strings.Contains(got, "GB") {
			t.Errorf("%s: %q", code, got)
		}
	}
	if got := publicStatus(build.CodeBuild, "the Dockerfile failed"); got != "the Dockerfile failed" {
		t.Errorf("%q", got)
	}
	// A builder's words never leave the panel, whatever it calls the failure.
	for _, code := range []string{build.CodePrecheck, build.CodeBuilder, build.CodeBuild, build.CodeOOM, build.CodeLoad, build.CodeTimeout, build.CodeCancelled, build.CodeConfig, build.CodeDiskFull, "new"} {
		if got := builderStatus(code); got == "" || strings.Contains(got, "box") {
			t.Errorf("%s: %q", code, got)
		}
	}
}

// A folder that was sent is built here and may be for an app on another server, whose agent
// has to take built images. Its job, and every one whose image goes elsewhere, has the
// transfer's time on top.
func TestUploadForAnotherServerAndItsJobLimit(t *testing.T) {
	b := newBuildRig(t)
	b.createGit("web", nil)
	onServer(t, b, "box")
	gate := errors.New("the agent on box is too old")
	b.e.svc.Gate = gateFunc(func() error { return gate })
	if _, err := b.e.uploadTarget(context.Background(), actions.Call{}, "p/web"); err == nil || !strings.Contains(err.Error(), "too old") {
		t.Fatalf("%v", err)
	}
	gate = nil
	if _, err := b.e.uploadTarget(context.Background(), actions.Call{}, "p/web"); err != nil {
		t.Fatal(err)
	}
	set := build.Defaults()
	// The build, the load, the wait for a server that is away and the transfer, always: where
	// the build runs and where the image goes are known only when the job runs.
	want := set.TimeoutS + int((build.LoadMargin+targetWait+build.LoadMaxTime)/time.Second) + 120
	if got := BuildJobTimeout(set); got != want {
		t.Fatalf("%d, want %d", got, want)
	}
	set.TimeoutS = 7200
	if BuildJobTimeout(set) > jobs.MaxBuildTimeoutS {
		t.Fatal("over the queue's bound")
	}
}

// What the relay promises while it runs and after: the lease is held for the sending, another
// image than the one sent is not believed, and a load that may still be going on keeps the
// next one away.
func TestSendingKeepsItsPromises(t *testing.T) {
	ctx := context.Background()
	box := RemoteServer("box")
	archive := sendArchive(sendRef, sendRef, "", layerTar(10))
	var lt *sendTarget
	var inside atomic.Int32
	// after runs the real image_in and then answers with what change makes of it.
	after := func(change func(v any, err error) (any, error)) func(map[string]agent.Handler) {
		return func(ops map[string]agent.Handler) {
			real := ops[agent.OpImageIn]
			ops[agent.OpImageIn] = func(ctx context.Context, raw json.RawMessage, out *agent.Out) (any, error) {
				inside.Store(lt.leased.Load())
				return change(real(ctx, raw, out))
			}
		}
	}
	send := func(change func(v any, err error) (any, error)) (*BuildEngine, error) {
		lt = newSendTarget(t, t.TempDir(), after(change))
		e := &BuildEngine{Servers: lt}
		_, err := e.sendSink(box, sendRef, build.NewLogBuffer(nil), nil)(ctx, bytes.NewReader(archive))
		return e, err
	}
	if _, err := send(func(v any, err error) (any, error) { return v, err }); err != nil || inside.Load() != 1 {
		t.Fatalf("%v, leases inside image_in %d", err, inside.Load())
	}
	_, err := send(func(any, error) (any, error) {
		return agentops.ImageInResult{ID: "sha256:" + strings.Repeat("f", 64)}, nil
	})
	if err == nil || !strings.Contains(err.Error(), "another image") {
		t.Fatalf("another id: %v", err)
	}
	for _, code := range []string{agent.CodeCancelled, agent.CodeTimeout, agent.CodeDiskFull} {
		e, err := send(func(any, error) (any, error) { return nil, &agent.OpError{Code: code, Msg: "stopped late"} })
		if err == nil {
			t.Fatal(code)
		}
		if _, err := e.checkTarget(ctx, box); err == nil || !strings.Contains(err.Error(), "still be unpacking") {
			t.Errorf("after %s: %v", code, err)
		}
	}
}

// A deleted app's images are asked for until the server has answered well and a late load can
// no longer give a name; a server that was busy loses nothing from the list.
func TestDeletedAppsImagesGo(t *testing.T) {
	ctx := context.Background()
	b := newBuildRig(t)
	b.createGit("web", m{"deploy": true})
	var svc int64
	if err := b.st.R.QueryRow(`SELECT id FROM services WHERE name = 'web'`).Scan(&svc); err != nil {
		t.Fatal(err)
	}
	onServer(t, b, "box")
	var busy atomic.Bool
	lt := newSendTarget(t, t.TempDir(), func(ops map[string]agent.Handler) {
		real := ops[agent.OpBuiltImagesRemove]
		ops[agent.OpBuiltImagesRemove] = func(ctx context.Context, raw json.RawMessage, out *agent.Out) (any, error) {
			if busy.Load() {
				return nil, &agent.OpError{Code: agent.CodeConflict, Msg: "busy"}
			}
			return real(ctx, raw, out)
		}
	})
	now := time.Now()
	b.e.Servers, b.e.Now = lt, func() time.Time { return now }
	name := fmt.Sprintf("serverdock.invalid/s%d:b1", svc)
	if _, err := b.e.sendSink(RemoteServer("box"), name, build.NewLogBuffer(nil), nil)(ctx, bytes.NewReader(sendArchive(name, name, "", layerTar(10)))); err != nil {
		t.Fatal(err)
	}
	if err := b.st.WriteTx(ctx, func(tx *sql.Tx) error {
		if err := noteBuiltGone(ctx, tx, svc, now); err != nil {
			return err
		}
		_, err := tx.Exec(`DELETE FROM builds WHERE service_id = ?`, svc)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	rows := func() int {
		g, err := goneBuilt(ctx, b.st)
		if err != nil {
			t.Fatal(err)
		}
		return len(g)
	}
	busy.Store(true)
	now = now.Add(3 * time.Hour)
	b.e.CleanBuiltImages(ctx)
	if rows() != 1 || len(lt.d.named()) != 1 {
		t.Fatalf("busy: %d rows, %v", rows(), lt.d.named())
	}
	busy.Store(false)
	now = now.Add(-3 * time.Hour)
	b.e.CleanBuiltImages(ctx)
	if rows() != 1 || len(lt.d.named()) != 0 {
		t.Fatalf("within the late window: %d rows, %v", rows(), lt.d.named())
	}
	now = now.Add(3 * time.Hour)
	b.e.CleanBuiltImages(ctx)
	if rows() != 0 {
		t.Fatal("the row stays after a good answer and the window")
	}
}

// The job of a build or an upload whose image goes elsewhere has the transfer's time, and an
// app for sent folders on another server can be sent to.
func TestJobLimitsAndUploadToAnotherServer(t *testing.T) {
	b := newBuildRig(t)
	limit := func(name string) int {
		var s int
		if err := b.st.R.QueryRow(`SELECT j.timeout_s FROM jobs j JOIN builds b ON b.job_id = j.id JOIN services s ON s.id = b.service_id WHERE s.name = ?`, name).Scan(&s); err != nil {
			t.Fatal(err)
		}
		return s
	}
	b.createGit("here", m{"deploy": true})
	b.createGit("there", nil)
	onServer(t, b, "box")
	b.e.svc.Gate = gateFunc(func() error { return nil })
	must[BuildStartOut](b.svcRig, "builds.start", m{"service": "p/there"})
	set := build.Defaults()
	if limit("there") != BuildJobTimeout(set) || limit("here") != BuildJobTimeout(set) {
		t.Fatalf("%d %d", limit("here"), limit("there"))
	}
}

// From create to a queued upload build for an app in a project on another server.
func TestAnAppForSentFoldersOnAnotherServer(t *testing.T) {
	u := newUploadRig(t)
	onServer(t, u.buildRig, "box")
	u.e.svc.Gate = gateFunc(func() error { return nil })
	must[ServiceChangeOut](u.svcRig, "services.create", m{"project": "p", "name": "laptop", "upload": true, "container_port": 80})
	id, sum := u.send(adminTok, "p/laptop")
	q, err := callAs[BuildStartOut](u.svcRig, adminTok, "builds.start_upload", m{"service": "p/laptop", "upload": id, "sha256": sum})
	if err != nil || q.Status != "queued" || u.builds() != 1 {
		t.Fatalf("%+v %v", q, err)
	}
	var s int
	if err := u.st.R.QueryRow(`SELECT timeout_s FROM jobs WHERE id = ?`, q.Job).Scan(&s); err != nil || s != BuildJobTimeout(build.Defaults()) {
		t.Fatalf("%d %v", s, err)
	}
}

// A builder that only shows signs of life is given up when the build's time limit has passed;
// and where a secret cannot be blanked, a builder's reason is not kept.
func TestABuilderThatDoesNotKeepTheLimit(t *testing.T) {
	builder := func(frames ...string) *sendTarget {
		lt := newSendTarget(t, t.TempDir(), func(ops map[string]agent.Handler) {
			ops[agent.OpBuildRun] = func(ctx context.Context, _ json.RawMessage, out *agent.Out) (any, error) {
				w, release, err := out.Data(ctx)
				if err != nil {
					return nil, err
				}
				defer release()
				fw := agentops.NewFrameWriter(w)
				for _, f := range frames {
					_, _ = fw.Write([]byte(f))
				}
				if len(frames) > 0 {
					_ = fw.Abort()
					return nil, &agent.OpError{Code: agent.CodeConflict, Msg: "the pin is hunter2"}
				}
				for {
					select {
					case <-ctx.Done():
						return nil, ctx.Err()
					case <-time.After(20 * time.Millisecond):
						_ = fw.Alive()
					}
				}
			}
		})
		return lt
	}
	run := func(lt *sendTarget, secret string) (string, error) {
		e := &BuildEngine{Servers: lt, builderLimit: 200 * time.Millisecond}
		req := sendRequest(func(_ context.Context, r io.Reader) (string, error) { _, err := io.Copy(io.Discard, r); return "", err })
		req.TimeoutS = 300
		req.BuildSecrets = []build.BuildSecret{{Name: "PIN", Value: secret}}
		log := build.NewLogBuffer(nil)
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		defer cancel()
		_, err := e.runOn(ctx, RemoteServer("box"), req, log, func(string) {})
		text, _ := log.Text()
		return text, err
	}
	_, err := run(builder(), "a long enough secret")
	var f *build.Failure
	if !errors.As(err, &f) || f.Code != build.CodeTimeout {
		t.Fatalf("%v", err)
	}
	for name, lt := range map[string]*sendTarget{
		"its own reason": builder("x" + `{"code":"build_failed","msg":"the pin is hunter2","left":"hunter2"}`),
		"a refusal":      builder("lx"),
	} {
		text, err := run(lt, "hunter2")
		if !errors.As(err, &f) || strings.Contains(f.Msg+f.Left+text, "hunter2") || !strings.Contains(f.Msg, "is not kept") {
			t.Errorf("%s: %v / %q", name, err, text)
		}
	}
}

// Both ways an app is deleted write down what it leaves on its server: the delete job's rows
// and "forget" for a server that was revoked.
func TestBothDeletesNoteTheImagesLeft(t *testing.T) {
	ctx := context.Background()
	b := newBuildRig(t)
	b.createGit("web", m{"deploy": true})
	b.createGit("api", m{"deploy": true})
	id := func(name string) (n int64) {
		if err := b.st.R.QueryRow(`SELECT id FROM services WHERE name = ?`, name).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	web, api := id("web"), id("api")
	onServer(t, b, "box")
	r := &Runner{cfg: RunnerConfig{DB: b.st}}
	if _, err := r.deleteRows(ctx, web); err != nil {
		t.Fatal(err)
	}
	if _, err := b.e.svc.forget(ctx, svcRow{id: api}, "p/api", ErrServerRevoked, false); err != nil {
		t.Fatal(err)
	}
	gone, err := goneBuilt(ctx, b.st)
	if err != nil || len(gone) != 2 || gone[web].Server != "box" || gone[web].Below != 2 || gone[api].Below != 2 {
		t.Fatalf("%+v %v", gone, err)
	}
}

// otherArch is a processor this server is not.
func otherArch() string {
	if runtime.GOARCH == "arm64" {
		return "amd64"
	}
	return "arm64"
}

// Where a build runs (plan 0045): the chosen builder of the processor, else this server when
// it has that processor, else nowhere; an upload here only; a fork's work on the forks'
// server only. A builder that cannot be used does not fall back to this server.
func TestWhereABuildRuns(t *testing.T) {
	ctx := context.Background()
	b := newBuildRig(t)
	lt := newSendTarget(t, t.TempDir())
	b.e.Servers = lt
	box, far := RemoteServer("box"), RemoteServer("far")
	place := func(target Server, arch string, upload bool, p *build.Preview) (string, string, string) {
		got, err := b.e.place(ctx, target, arch, upload, p)
		var f *build.Failure
		if errors.As(err, &f) {
			return "", f.Code, f.Msg
		} else if err != nil {
			t.Fatal(err)
		}
		return got.String(), "", ""
	}
	check := func(name string, target Server, arch string, upload bool, p *build.Preview, want, code, part string) {
		t.Helper()
		got, c, msg := place(target, arch, upload, p)
		if got != want || c != code || !strings.Contains(msg, part) {
			t.Errorf("%s: %q %q %q", name, got, c, msg)
		}
	}
	here, other := runtime.GOARCH, otherArch()
	check("no builder chosen", far, here, false, nil, LocalServer().String(), "", "")
	check("another processor, no builder", far, other, false, nil, "", build.CodeBuilder, "far needs an "+other+" build")
	check("a folder for another processor", far, other, true, nil, "", build.CodeBuilder, "is built on this server")
	fork := &build.Preview{Project: 1, Fork: true}
	check("a fork's work here", LocalServer(), here, false, fork, "", build.CodeBuilder, "kept for the previews of forks")
	check("a fork's work on an ordinary server", far, here, false, fork, "", build.CodeBuilder, "kept for the previews of forks")
	if err := b.st.WriteTx(ctx, func(tx *sql.Tx) error { return build.SaveDefaultBuilder(ctx, tx, here, "box") }); err != nil {
		t.Fatal(err)
	}
	// The test's server is no builder by its own word, which the fake lease does not ask:
	// what is asked here is its processor.
	check("the chosen builder", far, here, false, nil, box.String(), "", "")
	check("a folder, builder chosen", far, here, true, nil, LocalServer().String(), "", "")
	check("jobs have the transfer's time", box, here, false, nil, box.String(), "", "")
	if !slices.Contains(lt.took, "box "+agent.CapBuild) {
		t.Errorf("the builder was not asked whether it is one: %v", lt.took)
	}
	if err := b.st.WriteTx(ctx, func(tx *sql.Tx) error { return build.SaveDefaultBuilder(ctx, tx, other, "box") }); err != nil {
		t.Fatal(err)
	}
	check("a builder of the wrong processor", far, other, false, nil, "", build.CodeBuilder, "box is "+here)
	// A server kept for forks builds nothing else, however it came to be chosen.
	b.createGit("web", nil)
	mustExec(t, b.st, `INSERT INTO servers(name, state, created_at, updated_at) VALUES ('box', 'pending', '2026-01-01', '2026-01-01')`)
	mustExec(t, b.st, `INSERT INTO preview_settings(project_id, forks, server_name, provider, repo_url, base_domain, created_at, updated_at)
		SELECT id, 1, 'box', 'gitea', 'https://git.example.com/a/b', 'preview.example.com', 'x', 'x' FROM projects LIMIT 1`)
	check("a builder that is kept for forks", far, here, false, nil, "", build.CodeBuilder, "kept for the previews of forks")
	mustExec(t, b.st, `DELETE FROM preview_settings`)
	b.e.Servers = gone{}
	check("the builder is away", far, here, false, nil, "", build.CodeBuilderOffline, "The builder server box cannot be used. Build again when it is connected. Details: box is not connected.")
}

// gone is a Servers whose every server is away.
type gone struct{}

func (gone) For(_ context.Context, srv Server, _ ...string) (*Lease, error) {
	return nil, errors.New(srv.Name + " is not connected")
}

// The default builders have their own action, which only a signed-in administrator with a
// fresh code can run: only a connected builder of that processor that is not kept for forks;
// left out is unchanged, empty is none.
func TestChoosingTheDefaultBuilder(t *testing.T) {
	b := newBuildRig(t)
	mustExec(t, b.st, `INSERT INTO servers(name, state, created_at, updated_at) VALUES ('Box', 'pending', '2026-01-01', '2026-01-01')`)
	mustExec(t, b.st, `UPDATE servers SET state = 'enrolled', cert_serial = '1', cert_sha256 = 'x' WHERE name = 'Box'`)
	b.e.Servers = newSendTarget(t, t.TempDir())
	set := func(in m) (BuildSettingsOut, error) {
		if in == nil {
			in = m{}
		}
		return callAs[BuildSettingsOut](b.svcRig, adminActor(), "builds.set_builders", in)
	}
	stale := actions.UserSessionActor("1", "old", actions.RoleAdmin, actions.ScopeAdmin, time.Now().Add(-time.Minute))
	for name, actor := range map[string]actions.Actor{"an admin token": adminTok, "a session without a fresh code": stale} {
		if _, err := callAs[BuildSettingsOut](b.svcRig, actor, "builds.set_builders", m{"server_" + runtime.GOARCH: "box"}); !errors.Is(err, actions.ErrDenied) {
			t.Errorf("%s: %v", name, err)
		}
	}
	if _, err := callAs[BuildSettingsOut](b.svcRig, adminActor(), "builds.settings_set", m{"memory_mb": 1024, "cpus_milli": 1000, "cache_mb": 5120, "concurrency": 1, "timeout_s": 1800, "server_amd64": "box"}); err == nil {
		t.Error("the limits' action still takes a builder")
	}
	here, other := "server_"+runtime.GOARCH, "server_"+otherArch()
	for name, bad := range map[string]m{"unknown": {here: "nowhere"}, "another processor": {other: "box"}} {
		if _, err := set(bad); !errors.Is(err, actions.ErrConflict) {
			t.Errorf("%s: %v", name, err)
		}
	}
	chosen := func(o BuildSettingsOut) string { return o.ServerAMD64 + o.ServerARM64 }
	if o, err := set(m{here: "box"}); err != nil || chosen(o) != "Box" {
		t.Fatalf("%+v %v", o, err)
	}
	if o, err := set(nil); err != nil || chosen(o) != "Box" {
		t.Fatalf("left out: %+v %v", o, err)
	}
	// A saved builder that is away does not stop a save that names it again.
	ready := b.e.Servers
	b.e.Servers = gone{}
	if o, err := set(m{here: "BOX", other: ""}); err != nil || chosen(o) != "Box" {
		t.Fatalf("saved already: %+v %v", o, err)
	}
	b.e.Servers = ready
	if o, err := set(m{here: ""}); err != nil || chosen(o) != "" {
		t.Fatalf("none: %+v %v", o, err)
	}
	b.createGit("web", nil)
	mustExec(t, b.st, `INSERT INTO preview_settings(project_id, forks, server_name, provider, repo_url, base_domain, created_at, updated_at)
		SELECT id, 1, 'Box', 'gitea', 'https://git.example.com/a/b', 'preview.example.com', 'x', 'x' FROM projects LIMIT 1`)
	if _, err := set(m{here: "box"}); !errors.Is(err, actions.ErrConflict) || !strings.Contains(err.Error(), "forks") {
		t.Errorf("a forks' server: %v", err)
	}
}

// What stops a delivery or a builder has its own code, names the server, and reaches a commit
// status only as a fixed text.
func TestDeliveryAndBuilderCodes(t *testing.T) {
	for err, want := range map[error]string{
		fmt.Errorf("x: %w", build.ErrLoadDiskFull):  build.CodeDiskFull,
		&agent.OpError{Code: agent.CodeDiskFull}:    build.CodeDiskFull,
		&agent.OpError{Code: agent.CodeUnavailable}: build.CodeTransfer,
		errors.New("box is not connected"):          build.CodeTransfer,
	} {
		if f := deliveryFailure(err, "Not to box", "no"); f.Code != want || !strings.HasPrefix(f.Msg, "Not to box.") || !strings.HasSuffix(f.Msg, "Details: No.") && !strings.HasSuffix(f.Msg, "Details: no.") {
			t.Errorf("%v: %+v", err, f)
		}
	}
	for _, code := range []string{build.CodeTransfer, build.CodeDiskFull, build.CodeBuilderOffline} {
		if got := publicStatus(code, "box: no room"); strings.Contains(got, "box") {
			t.Errorf("%s: %q", code, got)
		}
	}
	b := newBuildRig(t)
	lt := newSendTarget(t, filepath.Join(t.TempDir(), "gone"))
	if _, err := (&BuildEngine{Servers: lt}).checkTarget(context.Background(), RemoteServer("box")); err == nil || !strings.Contains(err.Error(), "box") {
		t.Errorf("%v", err)
	}
	b.e.Servers = gone{}
	out := b.createGit("web", m{"deploy": true})
	onServer(t, b, "box")
	var job int64
	if err := b.st.R.QueryRow(`SELECT job_id FROM builds WHERE number = ?`, out.Build.Build).Scan(&job); err != nil {
		t.Fatal(err)
	}
	_ = b.runJob(job)
	var code, reason string
	if err := b.st.R.QueryRow(`SELECT reason_code, reason FROM builds WHERE job_id = ?`, job).Scan(&code, &reason); err != nil {
		t.Fatal(err)
	}
	if code != build.CodeTransfer || !strings.Contains(reason, "box is not connected") || len(b.fb.reqs) != 0 {
		t.Fatalf("%s %q", code, reason)
	}
}

// A recorded commit built under another app's name: what follows is queued once after a good
// build and never after another end, no commit status is owed, and a commit that may be gone
// is named.
func TestBuildRecorded(t *testing.T) {
	ctx := context.Background()
	b := newBuildRig(t)
	commit := strings.Repeat("c", 40)
	b.createGit("web", m{"deploy": true})
	b.createGit("moved", nil)
	id := func(name string) (n int64) {
		if err := b.st.R.QueryRow(`SELECT id FROM services WHERE name = ?`, name).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	web, moved := id("web"), id("moved")
	mustExec(t, b.st, `UPDATE builds SET status = 'succeeded', commit_sha = ? WHERE service_id = ?`, commit, web)
	call := actions.Call{Actor: adminActor()}
	var followed []Built
	b.e.FollowUps = map[string]FollowUp{"move": func(_ context.Context, _ *sql.Tx, next jobs.BuildNext, built Built) error {
		if next.ID != 5 {
			t.Errorf("next %+v", next)
		}
		followed = append(followed, built)
		return nil
	}}
	next := jobs.BuildNext{Kind: "move", ID: 5}
	refused := func(_ jobs.BuildEnqueued, err error) error { return err }
	for name, err := range map[string]error{
		"a commit never built": refused(b.e.BuildRecorded(ctx, call, web, strings.Repeat("d", 40), moved, next)),
		"no commit":            refused(b.e.BuildRecorded(ctx, call, web, "", moved, next)),
		"an unknown kind":      refused(b.e.BuildRecorded(ctx, call, web, commit, moved, jobs.BuildNext{Kind: "other"})),
	} {
		if err == nil {
			t.Errorf("%s was accepted", name)
		}
	}
	queue := func() (job int64) {
		q, err := b.e.BuildRecorded(ctx, call, web, commit, moved, next)
		if err != nil {
			t.Fatal(err)
		}
		var status sql.NullString
		var id int64
		var limit int
		if err := b.st.R.QueryRow(`SELECT b.id, b.job_id, b.status_repo, j.timeout_s FROM builds b JOIN jobs j ON j.id = b.job_id WHERE b.service_id = ? ORDER BY b.id DESC LIMIT 1`, moved).Scan(&id, &job, &status, &limit); err != nil || status.Valid {
			t.Fatalf("%v %v", status, err)
		}
		if q.BuildID != id || q.JobID != job || limit != BuildJobTimeout(build.Defaults()) {
			t.Fatalf("%+v: build %d, job %d, limit %d", q, id, job, limit)
		}
		return job
	}
	reason := func(job int64) (s string) {
		if err := b.st.R.QueryRow(`SELECT ifnull(reason, '') FROM builds WHERE job_id = ?`, job).Scan(&s); err != nil {
			t.Fatal(err)
		}
		return s
	}
	b.fb.err = &build.Failure{Code: build.CodeBuild, Msg: "not our ref"}
	job := queue()
	_ = b.runJob(job)
	if len(followed) != 0 || !strings.Contains(reason(job), "recorded commit "+commit[:12]) {
		t.Fatalf("after a failed build: %d, %q", len(followed), reason(job))
	}
	b.fb.err = nil
	job = queue()
	if err := b.runJob(job); err != nil {
		t.Fatal(err)
	}
	_ = b.runJob(job) // run again after a restart: the build has ended
	var deploys int
	if err := b.st.R.QueryRow(`SELECT count(*) FROM deploys WHERE service_id = ?`, moved).Scan(&deploys); err != nil {
		t.Fatal(err)
	}
	if len(followed) != 1 || followed[0].Service != moved || deploys != 0 {
		t.Fatalf("%+v, %d deploys", followed, deploys)
	}
	var stored int
	if err := b.st.R.QueryRow(`SELECT count(*) FROM build_logs l JOIN builds b ON b.id = l.build_id WHERE b.job_id = ?`, job).Scan(&stored); err != nil || stored != 1 {
		t.Fatalf("the log of a build that something followed: %d %v", stored, err)
	}
	// Nothing follows a build whose job was asked to stop meanwhile, or that has ended.
	job = queue()
	b.fb.during = func() { mustExec(t, b.st, `UPDATE jobs SET cancel_requested = 1 WHERE id = ?`, job) }
	_ = b.runJob(job)
	var status string
	if err := b.st.R.QueryRow(`SELECT status FROM builds WHERE job_id = ?`, job).Scan(&status); err != nil || status != "cancelled" || len(followed) != 1 {
		t.Fatalf("after a cancel: %s, %d followed (%v)", status, len(followed), err)
	}
	job = queue()
	b.fb.during = func() { mustExec(t, b.st, `UPDATE builds SET status = 'superseded' WHERE job_id = ?`, job) }
	_ = b.runJob(job)
	if len(followed) != 1 {
		t.Fatalf("followed a build that had ended: %d", len(followed))
	}
	b.fb.during = nil
	// No Git source to build from, or a server that cannot take the image: said at once.
	mustExec(t, b.st, `UPDATE builds SET status = 'succeeded', commit_sha = ? WHERE service_id = ?`, commit, web)
	onServer(t, b, "box")
	b.e.Servers = gone{}
	if _, err := b.e.BuildRecorded(ctx, call, web, commit, moved, next); err == nil || !strings.Contains(err.Error(), "cannot be sent to box") {
		t.Errorf("a target that is away: %v", err)
	}
	mustExec(t, b.st, `UPDATE projects SET server_name = NULL`)
	mustExec(t, b.st, `DELETE FROM git_sources WHERE service_id = ?`, moved)
	if _, err := b.e.BuildRecorded(ctx, call, web, commit, moved, next); err == nil || !strings.Contains(err.Error(), "no Git source") {
		t.Errorf("no source: %v", err)
	}
}

// A revoked server that never comes back is waited for 90 days, no other server's record ends.
func TestRevokedServersRecordsEnd(t *testing.T) {
	ctx := context.Background()
	b := newBuildRig(t)
	mustExec(t, b.st, `INSERT INTO servers(name, state, created_at, updated_at) VALUES ('lost', 'revoked', 'x', 'x'), ('away', 'pending', 'x', 'x')`)
	now := time.Now()
	old, fresh := now.Add(-revokedKeep-time.Hour).Unix(), now.Add(-time.Hour).Unix()
	mustExec(t, b.st, `INSERT INTO meta(key, value) VALUES (?, ?), (?, ?), (?, ?)`,
		"built_gone:1", fmt.Sprintf(`{"server":"LOST","below":2,"at":%d}`, old),
		"built_gone:2", fmt.Sprintf(`{"server":"lost","below":2,"at":%d}`, fresh),
		"built_gone:3", fmt.Sprintf(`{"server":"away","below":2,"at":%d}`, old))
	b.e.Servers, b.e.Now = gone{}, func() time.Time { return now }
	b.e.CleanBuiltImages(ctx)
	left, err := goneBuilt(ctx, b.st)
	if err != nil || len(left) != 2 || left[2].Server == "" || left[3].Server == "" {
		t.Fatalf("%+v %v", left, err)
	}
}

// The daily job leaves on a server what a rollback of a built app there needs: the images of
// its earlier versions. What never became a version goes.
func TestDailyCleanKeepsWhatARollbackNeedsThere(t *testing.T) {
	ctx := context.Background()
	b := newBuildRig(t)
	b.createGit("web", m{"deploy": true})
	mustExec(t, b.st, `UPDATE builds SET status = 'succeeded'`)
	var svc int64
	if err := b.st.R.QueryRow(`SELECT id FROM services WHERE name = 'web'`).Scan(&svc); err != nil {
		t.Fatal(err)
	}
	onServer(t, b, "box")
	lt := newSendTarget(t, t.TempDir())
	b.e.Servers = lt
	mustExec(t, b.st, `INSERT INTO builds(service_id, number, status, trigger, ref, actor_kind, actor_id, created_at)
		SELECT service_id, n.value, 'succeeded', trigger, ref, actor_kind, actor_id, created_at FROM builds, json_each('[2,3]') n WHERE service_id = ? AND number = 1`, svc)
	var names []string
	for n := 1; n <= 3; n++ {
		name := fmt.Sprintf("serverdock.invalid/s%d:b%d", svc, n)
		names = append(names, name)
		id, err := b.e.sendSink(RemoteServer("box"), name, build.NewLogBuffer(nil), nil)(ctx,
			bytes.NewReader(sendArchive(name, name, "", layerTar(int64(n*100)))))
		if err != nil {
			t.Fatal(err)
		}
		if n < 3 { // versions 1 and 2 ran; build 3 was never deployed
			mustExec(t, b.st, `INSERT INTO deploys(service_id, number, kind, snapshot_json, status, image_id, actor_kind, actor_id, created_at, committed_at)
				VALUES (?, ?, 'deploy', json_object('image_ref', ?, 'image_id', ?), 'succeeded', ?, 'user', 'u', 'x', 'x')`, svc, n, name, id, id)
		}
	}
	mustExec(t, b.st, `UPDATE services SET active_deploy_id = (SELECT id FROM deploys WHERE service_id = ?1 AND number = 2) WHERE id = ?1`, svc)
	b.e.CleanBuiltImages(ctx)
	if got := lt.d.named(); !slices.Equal(got, names[:2]) {
		t.Fatalf("%v, want %v", got, names[:2])
	}
}

// flaky refuses the first leases, as a server that is being upgraded does.
type flaky struct {
	*sendTarget
	refuse atomic.Int32
}

func (f *flaky) For(ctx context.Context, srv Server, caps ...string) (*Lease, error) {
	if f.refuse.Add(-1) >= 0 {
		return nil, &ServerError{Server: srv.Name, Err: ErrServerOffline}
	}
	return f.sendTarget.For(ctx, srv, caps...)
}

// A server that is away for a moment when the image arrives does not cost the build.
func TestSendingWaitsForAServerThatIsAway(t *testing.T) {
	b := newBuildRig(t)
	lt := &flaky{sendTarget: newSendTarget(t, t.TempDir())}
	b.e.Servers, b.e.targetWait, b.e.targetEvery = lt, time.Second, time.Millisecond
	name := "serverdock.invalid/s1:b1"
	send := func() (string, error) {
		log := build.NewLogBuffer(nil)
		_, err := b.e.sendSink(RemoteServer("box"), name, log, nil)(context.Background(), bytes.NewReader(sendArchive(name, name, "", layerTar(10))))
		return logText(log), err
	}
	lt.refuse.Store(3)
	if log, err := send(); err != nil || !strings.Contains(log, "waiting up to") || lt.leased.Load() != 0 {
		t.Fatalf("%v %d %q", err, lt.leased.Load(), log)
	}
	lt.refuse.Store(1 << 30)
	b.e.targetWait = 20 * time.Millisecond
	_, err := send()
	var f *build.Failure
	if !errors.As(err, &f) || f.Code != build.CodeTransfer || !strings.Contains(f.Msg, "not connected") {
		t.Fatalf("%v", err)
	}
}

// loads is a local builder whose Docker cannot take what a builder server sends.
type loads struct {
	*fakeBuilder
	err error
}

func (l loads) LoadSink(string, *build.LogBuffer) build.Sink {
	return func(_ context.Context, r io.Reader) (string, error) {
		if l.err != nil {
			return "", l.err
		}
		_, err := io.Copy(io.Discard, r)
		return "sha256:" + strings.Repeat("c", 64), err
	}
}

// builderThat answers build_run with the frames of send.
func builderThat(t *testing.T, send func(ctx context.Context, w *agentops.FrameWriter) error) *sendTarget {
	t.Helper()
	s, _ := pipeAgent(t, map[string]agent.Handler{agent.OpBuildRun: func(ctx context.Context, _ json.RawMessage, out *agent.Out) (any, error) {
		w, release, err := out.Data(ctx)
		if err != nil {
			return nil, err
		}
		defer release()
		fw := agentops.NewFrameWriter(w)
		if err := send(ctx, fw); err != nil {
			_ = fw.Abort()
			return nil, &agent.OpError{Code: agent.CodeDocker, Msg: "the build failed"}
		}
		if err := fw.Close(); err != nil {
			return nil, err
		}
		return struct{}{}, nil
	}})
	return &sendTarget{s: s}
}

// What goes wrong on a builder or here says whose it was; and the builder's time limit ends
// with the first byte of the image, so that a good long transfer is not cut.
func TestWhoseFaultABuilderBuildIs(t *testing.T) {
	ctx := context.Background()
	b := newBuildRig(t)
	whole := func(context.Context, *agentops.FrameWriter) error { return nil }
	sends := func(_ context.Context, w *agentops.FrameWriter) error {
		_, err := w.Write([]byte("abytes"))
		if err == nil {
			_, err = w.Write([]byte("w\x01"))
		}
		return err
	}
	run := func(lt *sendTarget, local error) *build.Failure {
		t.Helper()
		b.e.Servers, b.e.Builder = lt, loads{b.fb, local}
		_, err := b.e.runOn(ctx, RemoteServer("maker"), sendRequest(nil), build.NewLogBuffer(nil), func(string) {})
		var f *build.Failure
		if err != nil && !errors.As(err, &f) {
			t.Fatal(err)
		}
		return f
	}
	for name, c := range map[string]struct {
		send       func(context.Context, *agentops.FrameWriter) error
		local      error
		code, part string
	}{
		"this server's disk":   {sends, build.ErrLoadDiskFull, build.CodeDiskFull, "on this server: "},
		"this server's Docker": {sends, errors.New("docker answered 500"), build.CodeLoad, "on this server: "},
		"no image at all":      {whole, nil, build.CodeBuilderOffline, "The builder server maker was lost during the build. Build again when it is connected. Details: "},
		"the builder's disk": {func(_ context.Context, w *agentops.FrameWriter) error {
			_, _ = w.Write([]byte(`x{"code":"disk_full","msg":"no space"}`))
			return errors.New("failed")
		}, nil, build.CodeDiskFull, "maker: no space"},
		"a newer builder's code": {func(_ context.Context, w *agentops.FrameWriter) error {
			_, _ = w.Write([]byte("swarp"))
			_, _ = w.Write([]byte(`x{"code":"railpack_failed","msg":"the plan failed"}`))
			return errors.New("failed")
		}, nil, build.CodeBuild, "the plan failed"},
	} {
		f := run(builderThat(t, c.send), c.local)
		if f == nil || f.Code != c.code || !strings.Contains(f.Msg, c.part) || strings.HasPrefix(f.Msg, "maker: on this server") {
			t.Errorf("%s: %+v", name, f)
		}
	}
	b.e.builderLimit = 100 * time.Millisecond
	slow := func(ctx context.Context, w *agentops.FrameWriter) error {
		_, _ = w.Write([]byte("abytes"))
		time.Sleep(300 * time.Millisecond)
		_, err := w.Write([]byte("w\x01"))
		return err
	}
	if f := run(builderThat(t, slow), nil); f != nil {
		t.Errorf("a transfer longer than the builder's limit: %+v", f)
	}
}

// A server without the capability of a builder is said to be none, not to need an upgrade.
func TestAServerThatIsNoBuilderIsSaidSo(t *testing.T) {
	b := newBuildRig(t)
	b.e.Servers = tooOld{}
	_, err := b.e.usableBuilder(context.Background(), RemoteServer("maker"), runtime.GOARCH)
	var f *build.Failure
	if !errors.As(err, &f) || f.Code != build.CodeBuilder || !strings.Contains(f.Msg, "maker is not a builder") {
		t.Fatal(err)
	}
	// Turned off between the choice and the build.
	req := sendRequest(func(context.Context, io.Reader) (string, error) { return "", nil })
	_, err = b.e.runOn(context.Background(), RemoteServer("maker"), req, build.NewLogBuffer(nil), nil)
	if !errors.As(err, &f) || f.Code != build.CodeBuilder || !strings.Contains(f.Msg, "maker is not a builder") {
		t.Fatal(err)
	}
	if got := publicStatus(build.CodeDiskFull, "box: no room"); got != "The disk is full" || builderStatus(build.CodeDiskFull) != got {
		t.Fatal(got)
	}
}

type tooOld struct{}

func (tooOld) For(_ context.Context, srv Server, _ ...string) (*Lease, error) {
	return nil, &ServerError{Server: srv.Name, Err: ErrAgentTooOld}
}

// A build that the job's own limit stopped is not shown as cancelled by somebody.
func TestABuildPastItsJobsLimitSaysSo(t *testing.T) {
	b := newBuildRig(t)
	b.createGit("web", m{"deploy": true})
	ctx, cancel := context.WithCancelCause(context.Background())
	defer cancel(nil)
	b.fb.during = func() { cancel(jobs.ErrJobTimeout) }
	b.fb.err = &build.Failure{Code: build.CodeCancelled, Msg: "the build was stopped"}
	var id int64
	if err := b.st.R.QueryRow(`SELECT job_id FROM builds`).Scan(&id); err != nil {
		t.Fatal(err)
	}
	j, err := jobs.NewStore(b.st, nil).Get(context.Background(), id)
	if err != nil {
		t.Fatal(err)
	}
	_ = b.e.Run(ctx, j)
	var status, code, reason string
	if err := b.st.R.QueryRow(`SELECT status, reason_code, reason FROM builds`).Scan(&status, &code, &reason); err != nil || status != "failed" || code != build.CodeTimeout || !strings.Contains(reason, "time limit") {
		t.Fatalf("%s %s %q %v", status, code, reason, err)
	}
}

// What a refusal says of an image names the server the app is on.
func TestImageRefusalsNameTheAppsServer(t *testing.T) {
	g := newRRig(t)
	if _, err := g.st.W.Exec(`INSERT INTO servers(name, state, created_at, updated_at, info_json) VALUES ('box', 'pending', 'x', 'x', '{"arch":"arm64"}')`); err != nil {
		t.Fatal(err)
	}
	rn := &run{r: &Runner{cfg: RunnerConfig{DB: g.st, Ops: g.ops, Tracker: g.routes, Now: time.Now}, server: RemoteServer("box")}, imageID: testImageID}
	g.ops.arch = "mips64"
	_, _, f := rn.judgeImage(context.Background())
	if f == nil || f.code != CodeWrongArch || f.msg != "This image is for mips64; box is arm64. Deploy an image built for arm64." {
		t.Fatalf("%+v", f)
	}
	g.ops.imagesGone.Store(true)
	rn.snap = Snapshot{ImageRef: build.ImageHost + "/s1:b1", ImageID: testImageID}
	if f := rn.pull(context.Background()); f == nil || f.code != "image_gone" || !strings.Contains(f.msg, "no longer on box") {
		t.Fatalf("%+v", f)
	}
}

// Whoever waits behind a build is told which one: a build behind any, a deploy behind one
// of its own app.
func TestAQueuedJobNamesTheBuildItWaitsFor(t *testing.T) {
	ctx := context.Background()
	b := newBuildRig(t)
	b.createGit("web", m{"deploy": true})
	b.createGit("api", m{"deploy": true})
	get := func(name string) *BuildAhead {
		return must[BuildGetOut](b.svcRig, "builds.get", m{"service": "p/" + name, "number": 1}).Ahead
	}
	if a := get("api"); a != nil {
		t.Fatalf("nothing runs: %+v", a)
	}
	mustExec(t, b.st, `UPDATE jobs SET state = 'running' WHERE id = (SELECT job_id FROM builds WHERE service_id = (SELECT id FROM services WHERE name = 'web'))`)
	if a := get("api"); a == nil || *a != (BuildAhead{Service: "p/web", Build: 1}) || get("web") != nil {
		t.Fatalf("%+v", a)
	}
	var svc [2]int64
	for i, name := range []string{"web", "api"} {
		if err := b.st.R.QueryRow(`SELECT id FROM services WHERE name = ?`, name).Scan(&svc[i]); err != nil {
			t.Fatal(err)
		}
		mustExec(t, b.st, `INSERT INTO jobs(kind, lock_key, payload_json, state, actor_kind, actor_id, actor_blob, enqueued_at, run_after, created_at, timeout_s, max_attempts)
			SELECT 'deploy', 'service:' || ?, '{}', 'queued', actor_kind, actor_id, actor_blob, enqueued_at, run_after, created_at, 600, 1 FROM jobs LIMIT 1`, svc[i])
		mustExec(t, b.st, `INSERT INTO deploys(service_id, number, kind, snapshot_json, status, actor_kind, actor_id, created_at, job_id)
			VALUES (?, 1, 'deploy', '{}', 'queued', 'user', 'u', '2026-01-01T00:00:00.000Z', last_insert_rowid())`, svc[i])
	}
	for i, want := range []bool{true, false} {
		var id int64
		if err := b.st.R.QueryRow(`SELECT id FROM deploys WHERE service_id = ?`, svc[i]).Scan(&id); err != nil {
			t.Fatal(err)
		}
		if a, err := buildAhead(ctx, b.st.R, "deploys", id); err != nil || (a != nil) != want {
			t.Errorf("deploy %d: %+v %v", i, a, err)
		}
	}
}

// Nobody reads a builder's stream while the image waits for its server, so the wait ends
// before the builder's write is given up, also when the last lease asked for waits its full
// time for a sync.
func TestSendingWaitsLessThanABuildersWriteLimit(t *testing.T) {
	if longest := targetWait + targetEvery + DefaultSyncWait; longest >= agent.DataWriteTimeout {
		t.Fatalf("%s, the write limit is %s", longest, agent.DataWriteTimeout)
	}
}

// An agent that is too old stays too old: the sending is given up at once, with the advice.
func TestSendingDoesNotWaitForWhatWaitingCannotCure(t *testing.T) {
	b := newBuildRig(t)
	b.e.Servers, b.e.targetWait, b.e.targetEvery = tooOld{}, 200*time.Millisecond, time.Millisecond
	name := "serverdock.invalid/s1:b1"
	log := build.NewLogBuffer(nil)
	_, err := b.e.sendSink(RemoteServer("box"), name, log, nil)(context.Background(), bytes.NewReader(sendArchive(name, name, "", layerTar(10))))
	var f *build.Failure
	if !errors.As(err, &f) || f.Code != build.CodeTransfer || !strings.Contains(f.Msg, "Upgrade its agent, then build again.") {
		t.Fatalf("%v", err)
	}
	if said := logText(log); strings.Contains(said, "waiting up to") {
		t.Fatalf("it waited: %q", said)
	}
}
