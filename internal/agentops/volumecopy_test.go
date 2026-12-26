package agentops_test

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"net"
	"net/http"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/agent"
	"github.com/Docker-Hunterpedia/serverdock/internal/agent/dockerapi"
	"github.com/Docker-Hunterpedia/serverdock/internal/agentops"
	"github.com/Docker-Hunterpedia/serverdock/internal/hub"
	"github.com/Docker-Hunterpedia/serverdock/internal/policy"
)

const vcInstance = "0123456789abcdef0123456789abcdef"

var (
	vcVolume = "sd-01234567-s7-data"
	vcApp    = strings.Repeat("a", 64)
	vcHelper = strings.Repeat("b", 64)
	vcImage  = "sha256:" + strings.Repeat("c", 64)
)

// volDocker is the little of Docker that a volume copy uses.
type volDocker struct {
	mu      sync.Mutex
	calls   []string
	running bool
	archive []byte
	stall   chan struct{} // when set, the archive hangs after its bytes until this closes
	left    []any         // the helpers a list by label finds
	// archives, when set, answers one reading after the other (the last one again and again).
	archives [][]byte
	put      []byte // the body of the last PUT of an archive
	// stopGate, when set, is a stop that Docker takes its time over: it ends when this closes,
	// whether or not the caller still waits.
	stopGate chan struct{}
	// failRemoves is how many removals of the helper Docker refuses.
	failRemoves int
	// says, when set, is Docker's answer to every archive request.
	says     string
	saysCode int
	// more is further containers of the same app, by id: whether each runs.
	more map[string]bool
	// stranger is a running container that is not the app's and mounts its volume.
	stranger       string
	strangerWrites bool
	// strangerBind, when set, makes the stranger's mount a bind of this host folder instead
	// of the volume, and strangerAfter the call from which on it runs ("" always).
	strangerBind, strangerAfter string
	// onArchive runs when the volume is read.
	onArchive func()
}

const vcFolder = "/var/lib/docker/volumes/sd-01234567-s7-data/_data"

func (f *volDocker) strangerRuns() bool {
	return f.stranger != "" && (f.strangerAfter == "" || slices.Contains(f.seen(), f.strangerAfter))
}

// sent is the last PUT's body: a handler of a cut upload may still be running.
func (f *volDocker) sent() []byte { f.mu.Lock(); defer f.mu.Unlock(); return f.put }

func (f *volDocker) log(s string) { f.mu.Lock(); f.calls = append(f.calls, s); f.mu.Unlock() }

func (f *volDocker) seen() []string { f.mu.Lock(); defer f.mu.Unlock(); return slices.Clone(f.calls) }

func (f *volDocker) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path == "/_ping" {
		w.Header().Set("API-Version", "1.45")
		return
	}
	_, p, _ := strings.Cut(strings.TrimPrefix(r.URL.Path, "/v"), "/")
	reply := func(v any) { _ = json.NewEncoder(w).Encode(v) }
	if f.another(w, p) {
		return
	}
	switch {
	case f.stranger != "" && p == "containers/"+f.stranger+"/json":
		mount := map[string]any{"Type": "volume", "Name": vcVolume, "Source": vcFolder, "Destination": "/d", "RW": f.strangerWrites}
		if f.strangerBind != "" {
			mount = map[string]any{"Type": "bind", "Source": f.strangerBind, "Destination": "/d", "RW": f.strangerWrites}
		}
		reply(map[string]any{"Id": f.stranger, "Name": "/theirs", "State": map[string]any{"Status": "running", "Running": true}, "Config": map[string]any{},
			"Mounts": []any{mount}})
	case p == "info":
		reply(map[string]any{"DockerRootDir": "/var/lib/docker"})
	case p == "volumes/"+vcVolume:
		reply(map[string]any{"Name": vcVolume, "Driver": "local", "Mountpoint": vcFolder, "Labels": map[string]string{agentops.LabelManaged: "1", agentops.LabelInstance: vcInstance, agentops.LabelService: "7"}})
	case p == "images/serverdock.local/volume-helper:1/json":
		reply(map[string]any{"Id": vcImage})
	case p == "containers/create":
		f.log("create")
		w.WriteHeader(http.StatusCreated)
		reply(map[string]any{"Id": vcHelper})
	case p == "containers/"+vcApp+"/json":
		f.mu.Lock()
		running := f.running
		f.mu.Unlock()
		reply(map[string]any{"Id": vcApp, "Name": "/app", "State": map[string]any{"Status": "running", "Running": running},
			"Config": map[string]any{"Labels": map[string]string{agentops.LabelManaged: "1", agentops.LabelInstance: vcInstance, agentops.LabelService: "7",
				agentops.LabelProject: "3", agentops.LabelDeploy: "1", agentops.LabelAttempt: "1"}},
			"Mounts": []any{map[string]any{"Type": "volume", "Name": vcVolume, "Destination": "/data"}}})
	case p == "containers/json":
		if strings.Contains(r.URL.Query().Get("filters"), policy.LabelVolumeCopy) {
			reply(f.left)
		} else {
			list := f.running2()
			if f.strangerRuns() {
				list = append(list, map[string]any{"Id": f.stranger, "State": "running"})
			}
			reply(list)
		}
	case p == "containers/"+vcApp+"/stop":
		f.log("stop")
		if f.stopGate != nil {
			<-f.stopGate
		}
		f.mu.Lock()
		f.running = false
		f.mu.Unlock()
		w.WriteHeader(http.StatusNoContent)
	case p == "containers/"+vcApp+"/start":
		f.log("start")
		f.mu.Lock()
		already := f.running
		f.running = true
		f.mu.Unlock()
		if already {
			w.WriteHeader(http.StatusNotModified)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	case p == "containers/"+vcHelper+"/archive" && f.says != "":
		w.WriteHeader(f.saysCode)
		reply(map[string]any{"message": f.says})
	case p == "containers/"+vcHelper+"/archive" && r.Method == http.MethodPut:
		f.log("put " + r.URL.Query().Get("path"))
		b, _ := io.ReadAll(r.Body)
		f.mu.Lock()
		f.put, f.archive = b, unprefixed(b)
		f.mu.Unlock()
	case p == "containers/"+vcHelper+"/archive":
		f.log("archive")
		if f.onArchive != nil {
			f.onArchive()
		}
		w.Header().Set("Content-Type", "application/x-tar")
		f.mu.Lock()
		if len(f.archives) > 0 {
			f.archive = f.archives[0]
			if len(f.archives) > 1 {
				f.archives = f.archives[1:]
			}
		}
		b := f.archive
		f.mu.Unlock()
		_, _ = w.Write(b)
		if f.stall != nil {
			w.(http.Flusher).Flush()
			select {
			case <-f.stall:
			case <-r.Context().Done():
			}
		}
	case p == "containers/"+vcHelper && r.Method == http.MethodDelete:
		f.log("remove")
		f.mu.Lock()
		fail := f.failRemoves > 0
		if fail {
			f.failRemoves--
		}
		f.mu.Unlock()
		if fail {
			w.WriteHeader(http.StatusInternalServerError)
			reply(map[string]any{"message": "device or resource busy"})
			return
		}
		w.WriteHeader(http.StatusNoContent)
	default:
		f.log("unexpected " + r.Method + " " + p)
		w.WriteHeader(http.StatusNotFound)
	}
}

// running2 lists the further containers that run.
func (f *volDocker) running2() []any {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := []any{}
	for id, on := range f.more {
		if on {
			out = append(out, map[string]any{"Id": id, "State": "running"})
		}
	}
	return out
}

// another serves the further containers of the app.
func (f *volDocker) another(w http.ResponseWriter, p string) bool {
	rest, ok := strings.CutPrefix(p, "containers/")
	id, verb, _ := strings.Cut(rest, "/")
	f.mu.Lock()
	defer f.mu.Unlock()
	running, known := f.more[id]
	if !ok || !known {
		return false
	}
	short := id[:1]
	switch verb {
	case "json":
		_ = json.NewEncoder(w).Encode(map[string]any{"Id": id, "Name": "/app-" + short, "State": map[string]any{"Status": "running", "Running": running},
			"Config": map[string]any{"Labels": map[string]string{agentops.LabelManaged: "1", agentops.LabelInstance: vcInstance, agentops.LabelService: "7",
				agentops.LabelProject: "3", agentops.LabelDeploy: "1", agentops.LabelAttempt: "1"}},
			"Mounts": []any{map[string]any{"Type": "volume", "Name": vcVolume, "Destination": "/data", "RW": true}}})
		return true
	case "stop":
		f.more[id] = false
	case "start":
		f.more[id] = true
	}
	f.calls = append(f.calls, verb+" "+short)
	w.WriteHeader(http.StatusNoContent)
	return true
}

// volumeRig is a hub and a local agent with the real handlers, over a pipe.
func volumeRig(t *testing.T, f *volDocker, set ...func(*agentops.Deps)) *agentops.Client {
	t.Helper()
	return servedRig(t, f, set...)
}

// servedRig is volumeRig over any Docker.
func servedRig(t *testing.T, f http.Handler, set ...func(*agentops.Deps)) *agentops.Client {
	t.Helper()
	quiet := slog.New(slog.DiscardHandler)
	sock := filepath.Join(t.TempDir(), "d.sock")
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	srv := &http.Server{Handler: f}
	go func() { _ = srv.Serve(ln) }()
	t.Cleanup(func() { // Shutdown waits out a connection that the server closes slowly after a cut upload
		sctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = srv.Shutdown(sctx)
		_ = srv.Close()
	})
	docker := dockerapi.New(sock)
	t.Cleanup(docker.Close)
	deps := agentops.Deps{Docker: docker, Instance: vcInstance, CheckCreate: policy.CheckCreateAgent, PanelOps: agentops.PanelOps, Log: quiet}
	for _, s := range set {
		s(&deps)
	}
	ops, err := agentops.Handlers(deps)
	if err != nil {
		t.Fatal(err)
	}
	return hubClient(t, ops)
}

func hubClient(t *testing.T, ops map[string]agent.Handler) *agentops.Client {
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
			return agentops.NewClient(s)
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("no session")
	return nil
}

func volumeTarBytes(t *testing.T, size int) []byte {
	t.Helper()
	var b bytes.Buffer
	w := tar.NewWriter(&b)
	for _, h := range []*tar.Header{{Name: "./", Typeflag: tar.TypeDir, Mode: 0o700, Uid: 999}, {Name: "./f", Typeflag: tar.TypeReg, Mode: 0o4750, Size: int64(size)}, {Name: "./dev", Typeflag: tar.TypeChar}} {
		if err := w.WriteHeader(h); err != nil {
			t.Fatal(err)
		}
		if h.Size > 0 {
			if _, err := w.Write(bytes.Repeat([]byte("x"), size)); err != nil {
				t.Fatal(err)
			}
		}
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}

func readAll(into *[]string) func(io.Reader) error {
	return func(r io.Reader) error {
		vt := agentops.NewVolumeTar(r, agentops.TarOptions{})
		for {
			h, err := vt.Next()
			if errors.Is(err, io.EOF) {
				return nil
			}
			if err != nil {
				return err
			}
			*into = append(*into, h.Name)
		}
	}
}

func TestVolumeOutStopsCopiesAndStarts(t *testing.T) {
	f := &volDocker{running: true, archive: volumeTarBytes(t, 300<<10)}
	c := volumeRig(t, f)
	var names []string
	res, err := c.VolumeOut(context.Background(), agentops.VolumeOutArgs{Service: 7, Volume: vcVolume, Hold: vcApp, Grace: 1, MaxS: 60}, readAll(&names))
	if err != nil {
		t.Fatal(err, f.seen())
	}
	if res.Entries != 2 || res.Skipped != 1 || res.Bytes != 300<<10 || !slices.Equal(names, []string{"./", "./f"}) {
		t.Fatalf("%+v %v", res, names)
	}
	if got := f.seen(); !slices.Equal(got, []string{"create", "stop", "archive", "start", "remove"}) {
		t.Fatal(got)
	}
}

func TestVolumeOutFailuresStartTheAppAgain(t *testing.T) {
	whole := volumeTarBytes(t, 300<<10)
	args := agentops.VolumeOutArgs{Service: 7, Volume: vcVolume, Hold: vcApp, MaxS: 60}
	wantStarted := func(f *volDocker, name string) {
		t.Helper()
		// The app starts at once. The helper goes after the abort mark, which has WriteTimeout
		// to reach a caller that reads no more.
		for _, w := range []struct {
			call  string
			bound time.Duration
		}{{"start", 5 * time.Second}, {"remove", agent.WriteTimeout + 5*time.Second}} {
			for end := time.Now().Add(w.bound); !slices.Contains(f.seen(), w.call); time.Sleep(10 * time.Millisecond) {
				if time.Now().After(end) {
					t.Fatalf("%s: no %s within %s: %v", name, w.call, w.bound, f.seen())
				}
			}
		}
	}

	// A stream that Docker cut off: a file changed, or could not be read.
	f := &volDocker{running: true, archive: whole[:200<<10]}
	var names []string
	_, err := volumeRig(t, f).VolumeOut(context.Background(), args, readAll(&names))
	if err == nil || !strings.Contains(err.Error(), "could not be read to its end") {
		t.Fatal(err)
	}
	wantStarted(f, "cut")

	// The reader of the copy gives up.
	f = &volDocker{running: true, archive: volumeTarBytes(t, 4<<20)} // more than the stream holds unread
	boom := errors.New("the upload failed")
	if _, err = volumeRig(t, f).VolumeOut(context.Background(), args, func(io.Reader) error { return boom }); !errors.Is(err, boom) {
		t.Fatal(err)
	}
	wantStarted(f, "reader")

	// The caller cancels while Docker hangs.
	f = &volDocker{running: true, archive: whole[:100<<10], stall: make(chan struct{})}
	ctx, cancel := context.WithTimeout(context.Background(), 500*time.Millisecond)
	defer cancel()
	if _, err = volumeRig(t, f).VolumeOut(ctx, args, readAll(&names)); err == nil {
		t.Fatal("a cancelled copy succeeded")
	}
	wantStarted(f, "cancel")

	// The longest time is up.
	f = &volDocker{running: true, archive: whole[:100<<10], stall: make(chan struct{})}
	a := args
	a.MaxS = 1
	if _, err = volumeRig(t, f).VolumeOut(context.Background(), a, readAll(&names)); !agentops.IsCode(err, agent.CodeTimeout) {
		t.Fatal(err)
	}
	wantStarted(f, "limit")
}

func TestVolumeOutRefusals(t *testing.T) {
	f := &volDocker{running: true, archive: volumeTarBytes(t, 1)}
	c := volumeRig(t, f)
	ignore := func(io.Reader) error { t.Error("no data was expected"); return nil }
	// Another service's volume name, and a volume the container does not use.
	for _, a := range []agentops.VolumeOutArgs{
		{Service: 8, Volume: vcVolume, MaxS: 60},
		{Service: 7, Volume: "sd-ffffffff-s7-data", MaxS: 60},
		{Service: 7, Volume: vcVolume + "x", Hold: vcApp, MaxS: 60},
	} {
		if _, err := c.VolumeOut(context.Background(), a, ignore); err == nil {
			t.Error(a, "passed")
		}
	}
	if got := f.seen(); slices.Contains(got, "stop") || slices.Contains(got, "create") {
		t.Fatal(got)
	}
}

// An agent that ended during a copy starts the app it had stopped, and removes the helper,
// once: at the resync's first list.
func TestRecoverVolumeCopies(t *testing.T) {
	f := &volDocker{left: []any{map[string]any{"Id": vcHelper, "State": "created",
		"Labels": map[string]string{agentops.LabelInstance: vcInstance, policy.LabelVolumeCopy: vcApp}}}}
	c := volumeRig(t, f)
	for range 2 {
		if _, err := c.ContainerList(context.Background()); err != nil {
			t.Fatal(err)
		}
	}
	if got := f.seen(); !slices.Equal(got, []string{"start", "remove"}) {
		t.Fatal(got)
	}
}

// cutTar is a volume's tar whose file "m" lost its end: Docker's archive stops there. have < 0
// ends it right after m's header.
func cutTar(t *testing.T, have int) (whole, cut []byte) {
	t.Helper()
	var b bytes.Buffer
	w := tar.NewWriter(&b)
	at := 0
	for _, f := range []struct{ name, body string }{{"./a", "aa"}, {"./m", strings.Repeat("m", 4096)}, {"./n/x", "x"}, {"./z", "zz"}} {
		if f.name == "./m" {
			_ = w.Flush()
			at = b.Len() + 512
		}
		if f.name == "./n/x" {
			_ = w.WriteHeader(&tar.Header{Name: "./n/", Typeflag: tar.TypeDir, Mode: 0o755})
		}
		_ = w.WriteHeader(&tar.Header{Name: f.name, Typeflag: tar.TypeReg, Mode: 0o600, Size: int64(len(f.body))})
		_, _ = w.Write([]byte(f.body))
	}
	_ = w.Close()
	return b.Bytes(), b.Bytes()[:at+max(have, 0)]
}

// Beside a running app a file that shrinks while it is read is padded, or left out when
// nothing of it came, and the rest is read from a new archive. With Stop any cut fails.
func TestVolumeOutLiveGoesPastACut(t *testing.T) {
	args := agentops.VolumeOutArgs{Service: 7, Volume: vcVolume, Live: true, MaxS: 60}
	for have, want := range map[int][]string{1000: {"./a", "./m", "./n/", "./n/x", "./z"}, -1: {"./a", "./n/", "./n/x", "./z"}} {
		whole, cut := cutTar(t, have)
		f := &volDocker{archives: [][]byte{cut, whole}}
		var names []string
		res, err := volumeRig(t, f).VolumeOut(context.Background(), args, readAll(&names))
		if err != nil {
			t.Fatal(have, err)
		}
		if !slices.Equal(names, want) || res.Changed != 1 || !slices.Equal(res.ChangedNames, []string{"m"}) || res.Entries != int64(len(want)) {
			t.Fatalf("%d: %v %+v", have, names, res)
		}
	}

	// The same file cut in every reading is passed once; a cut that never moves on is given up.
	_, cut := cutTar(t, 1000)
	f := &volDocker{archives: [][]byte{cut}}
	var names []string
	_, err := volumeRig(t, f).VolumeOut(context.Background(), args, readAll(&names))
	if err == nil || !strings.Contains(err.Error(), "a file kept changing") || !strings.Contains(err.Error(), "Stop the app") {
		t.Fatal(err)
	}

	whole, cut := cutTar(t, 1000)
	stop := args
	stop.Live = false
	f = &volDocker{archives: [][]byte{cut, whole}}
	if _, err := volumeRig(t, f).VolumeOut(context.Background(), stop, readAll(&names)); err == nil {
		t.Fatal("a cut copy with Stop succeeded")
	}
}

// unprefixed is what a GET of the volume answers after a PUT at "/": the same entries without
// the mount's path.
func unprefixed(b []byte) []byte {
	var out bytes.Buffer
	w := tar.NewWriter(&out)
	r := tar.NewReader(bytes.NewReader(b))
	for {
		h, err := r.Next()
		if err != nil {
			break
		}
		_, rest, _ := strings.Cut(h.Name, "/")
		h.Name = "./" + rest
		if h.Typeflag == tar.TypeLink {
			_, rest, _ = strings.Cut(h.Linkname, "/")
			h.Linkname = "./" + rest
		}
		delete(h.PAXRecords, "path")
		delete(h.PAXRecords, "linkpath")
		_ = w.WriteHeader(h)
		_, _ = io.Copy(w, r)
	}
	_ = w.Close()
	return out.Bytes()
}

func tarOf(t *testing.T, headers ...*tar.Header) []byte {
	t.Helper()
	var b bytes.Buffer
	w := tar.NewWriter(&b)
	for _, h := range headers {
		if err := w.WriteHeader(h); err != nil {
			t.Fatal(err)
		}
		_, _ = w.Write(make([]byte, h.Size))
	}
	_ = w.Close()
	return b.Bytes()
}

// The rules for Docker's archive endpoint on a restore (plan 0042): only a plain tar that was
// checked and written again reaches Docker, under the mount's path, into an empty volume.
func TestVolumeInSendsOnlyACheckedPlainTar(t *testing.T) {
	long := strings.Repeat("d", 120)
	root := &tar.Header{Name: "./", Typeflag: tar.TypeDir, Mode: 0o750, Uid: 70, Gid: 70}
	good := tarOf(t, root,
		&tar.Header{Name: "./" + long, Typeflag: tar.TypeReg, Mode: 0o4755, Size: 3000, Format: tar.FormatPAX},
		&tar.Header{Name: "./hard", Typeflag: tar.TypeLink, Linkname: "./" + long},
		&tar.Header{Name: "./soft", Typeflag: tar.TypeSymlink, Linkname: "../../etc/passwd"})
	args := agentops.VolumeInArgs{Service: 7, Volume: vcVolume}
	send := func(f *volDocker, data []byte) (agentops.VolumeStreamResult, error) {
		return volumeRig(t, f).VolumeIn(context.Background(), args, func(w io.Writer) error {
			_, err := w.Write(data)
			return err
		})
	}
	empty := tarOf(t, root)
	f := &volDocker{archive: empty}
	res, err := send(f, good)
	if err != nil || res.Entries != 4 || res.Bytes != 3000 || res.TreeSHA256 == "" {
		t.Fatal(res, err)
	}
	sum, err := agentops.SumTree(agentops.NewVolumeTar(bytes.NewReader(good), agentops.TarOptions{}))
	if err != nil || sum.SHA256 != res.TreeSHA256 {
		t.Fatal("the restored volume does not compare equal to the copy: ", err)
	}
	if !slices.Contains(f.seen(), "put /") || !slices.Contains(f.seen(), "remove "+vcHelper) && !slices.ContainsFunc(f.seen(), func(c string) bool { return strings.HasPrefix(c, "remove") }) {
		t.Fatal(f.seen())
	}
	r := tar.NewReader(bytes.NewReader(f.sent()))
	for {
		h, err := r.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
		if !strings.HasPrefix(h.Name, "sd-volume-") || h.Typeflag == tar.TypeLink && !strings.HasPrefix(h.Linkname, "sd-volume-") ||
			h.Typeflag == tar.TypeSymlink && h.Linkname != "../../etc/passwd" {
			t.Fatalf("%q -> %q", h.Name, h.Linkname)
		}
	}

	// Nothing is written into a volume that holds something.
	f = &volDocker{archive: good}
	if _, err := send(f, good); err == nil || !strings.Contains(err.Error(), "not empty") || f.sent() != nil {
		t.Fatal(err)
	}

	// A refusal that comes while the data is still being sent is heard, and nothing hangs.
	f = &volDocker{archive: good}
	if _, err := send(f, make([]byte, 8<<20)); err == nil || !strings.Contains(err.Error(), "not empty") {
		t.Fatal(err)
	}

	var gz bytes.Buffer
	zw := gzip.NewWriter(&gz)
	_, _ = zw.Write(good)
	_ = zw.Close()
	for name, data := range map[string][]byte{
		"compressed": gz.Bytes(),
		"outside":    tarOf(t, root, &tar.Header{Name: "../x", Typeflag: tar.TypeReg}),
		"absolute":   tarOf(t, root, &tar.Header{Name: "/etc/x", Typeflag: tar.TypeReg}),
		"hard link":  tarOf(t, root, &tar.Header{Name: "./x", Typeflag: tar.TypeLink, Linkname: "../../etc/shadow"}),
		"device":     tarOf(t, root, &tar.Header{Name: "./x", Typeflag: tar.TypeChar}),
		"cut off":    good[:len(good)-2000],
	} {
		f = &volDocker{archive: empty}
		if _, err := send(f, data); err == nil {
			t.Error(name, "was accepted")
		}
		if bytes.Contains(f.sent(), []byte("etc/shadow")) || bytes.Contains(f.sent(), []byte("../x")) || bytes.HasPrefix(f.sent(), []byte{0x1f, 0x8b}) {
			t.Error(name, "reached Docker")
		}
	}

	// A sender that gives up leaves no success behind.
	f = &volDocker{archive: empty}
	stop := errors.New("the download failed")
	_, err = volumeRig(t, f).VolumeIn(context.Background(), args, func(w io.Writer) error {
		_, _ = w.Write(good[:1024])
		return stop
	})
	if !errors.Is(err, stop) {
		t.Fatal(err)
	}
}

// A copy that is cancelled during the stop grace must not start the app before Docker has
// finished stopping it: that start answers "already running", and the app stays down.
func TestVolumeOutCancelledDuringTheStopStartsTheAppAfterIt(t *testing.T) {
	f := &volDocker{running: true, archive: volumeTarBytes(t, 1), stopGate: make(chan struct{})}
	c := volumeRig(t, f)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() {
		var names []string
		_, err := c.VolumeOut(ctx, agentops.VolumeOutArgs{Service: 7, Volume: vcVolume, Hold: vcApp, Grace: 1, MaxS: 60}, readAll(&names))
		done <- err
	}()
	waitSeen := func(what string) {
		t.Helper()
		for range 500 {
			if slices.Contains(f.seen(), what) {
				return
			}
			time.Sleep(10 * time.Millisecond)
		}
		t.Fatal("never:", what, f.seen())
	}
	waitSeen("stop")
	cancel()
	time.Sleep(300 * time.Millisecond) // the agent hears of the cancel
	close(f.stopGate)
	if err := <-done; err == nil {
		t.Fatal("a cancelled copy succeeded")
	}
	waitSeen("remove")
	f.mu.Lock()
	defer f.mu.Unlock()
	if !f.running {
		t.Fatal("the app stayed down")
	}
}

// Going back to where a live copy was cut off sends nothing: the agent says that it is reading.
func TestVolumeOutLiveSaysItIsReading(t *testing.T) {
	agentops.SetAliveEvery(t, 0)
	whole, cut := cutTar(t, 1000)
	f := &volDocker{archives: [][]byte{cut, whole}}
	alive := 0
	_, err := volumeRig(t, f).VolumeOut(context.Background(), agentops.VolumeOutArgs{Service: 7, Volume: vcVolume, Live: true, MaxS: 60}, func(r io.Reader) error {
		r.(interface{ OnAlive(func()) }).OnAlive(func() { alive++ })
		_, err := io.Copy(io.Discard, r)
		return err
	})
	if err != nil || alive == 0 {
		t.Fatal(err, alive)
	}
}

func restoreArgs() agentops.VolumeInArgs {
	return agentops.VolumeInArgs{Service: 7, Volume: vcVolume, Bytes: 10, Entries: 3}
}

func put(b []byte) func(io.Writer) error {
	return func(w io.Writer) error { _, err := w.Write(b); return err }
}

// A restore is refused, and stopped on the way, for bytes and for inodes: millions of tiny
// files fill a disk that their bytes would fit on.
func TestVolumeInWatchesTheDisk(t *testing.T) {
	empty := tarOf(t, &tar.Header{Name: "./", Typeflag: tar.TypeDir, Mode: 0o755})
	full := tarOf(t, &tar.Header{Name: "./", Typeflag: tar.TypeDir, Mode: 0o755}, &tar.Header{Name: "./a", Typeflag: tar.TypeReg, Mode: 0o600, Size: 10})
	run := func(free func() uint64, inodes func() uint64, a agentops.VolumeInArgs) (*volDocker, error) {
		f := &volDocker{archive: empty}
		c := volumeRig(t, f, func(d *agentops.Deps) { agentops.SetDiskProbes(d, free, inodes) })
		_, err := c.VolumeIn(context.Background(), a, put(full))
		return f, err
	}
	much := func() uint64 { return 1 << 40 }
	entries := restoreArgs()
	entries.Entries = 1_000_000
	for name, c := range map[string]struct {
		free, inodes func() uint64
		a            agentops.VolumeInArgs
	}{
		"blocks of tiny files": {func() uint64 { return 2 << 30 }, much, entries},
		"inodes":               {much, func() uint64 { return 500_000 }, entries},
	} {
		if f, err := run(c.free, c.inodes, c.a); !agentops.IsCode(err, agent.CodeDiskFull) || len(f.sent()) != 0 {
			t.Error(name, err)
		}
	}
	// Room at the start, none while it is filled.
	for name, c := range map[string]struct{ free, inodes func() uint64 }{
		"bytes while filling":  {after(1, 1<<40, 1<<20), much},
		"inodes while filling": {much, after(1, 1<<40, 10)},
	} {
		if _, err := run(c.free, c.inodes, restoreArgs()); !agentops.IsCode(err, agent.CodeDiskFull) || !strings.Contains(err.Error(), "stopped") {
			t.Error(name, err)
		}
	}
}

// after answers first for n looks and then then.
func after(n int64, first, then uint64) func() uint64 {
	var looks atomic.Int64
	return func() uint64 {
		if looks.Add(1) <= n {
			return first
		}
		return then
	}
}

func TestVolumeInGivesUpAReadingThatStandsStill(t *testing.T) {
	agentops.SetReadStall(t, 200*time.Millisecond)
	f := &volDocker{archive: tarOf(t, &tar.Header{Name: "./", Typeflag: tar.TypeDir, Mode: 0o755})[:512], stall: make(chan struct{})}
	t.Cleanup(func() { close(f.stall) })
	_, err := volumeRig(t, f, func(d *agentops.Deps) {
		agentops.SetDiskProbes(d, func() uint64 { return 1 << 40 }, func() uint64 { return 1 << 30 })
	}).
		VolumeIn(context.Background(), restoreArgs(), put(nil))
	if !agentops.IsCode(err, agent.CodeTimeout) || !strings.Contains(err.Error(), "no progress") {
		t.Fatal(err)
	}
}

// A helper that Docker would not remove goes at a later container list, not only when
// ServerDock restarts: it keeps the volume from being removed.
func TestAHelperThatCouldNotBeRemovedIsTriedAgain(t *testing.T) {
	removes := func(f *volDocker) (n int) {
		for _, c := range f.seen() {
			if strings.HasPrefix(c, "remove") {
				n++
			}
		}
		return n
	}
	ctx := context.Background()
	for name, run := range map[string]func(*agentops.Client) error{
		"copy": func(c *agentops.Client) error {
			var names []string
			_, err := c.VolumeOut(ctx, agentops.VolumeOutArgs{Service: 7, Volume: vcVolume, MaxS: 60}, readAll(&names))
			return err
		},
		"restore": func(c *agentops.Client) error {
			_, _ = c.VolumeIn(ctx, restoreArgs(), put(nil))
			return nil
		},
	} {
		f := &volDocker{archive: volumeTarBytes(t, 1), failRemoves: 2}
		c := volumeRig(t, f, func(d *agentops.Deps) {
			agentops.SetDiskProbes(d, func() uint64 { return 1 << 40 }, func() uint64 { return 1 << 30 })
		})
		if err := run(c); err != nil {
			t.Fatal(name, err)
		}
		for range 500 { // the removal is after the answer's data
			if removes(f) > 0 {
				break
			}
			time.Sleep(10 * time.Millisecond)
		}
		for want := 2; want <= 3; want++ {
			if _, err := c.ContainerList(ctx); err != nil {
				t.Fatal(name, err)
			}
			if removes(f) != want {
				t.Fatal(name, want, f.seen())
			}
		}
		if _, err := c.ContainerList(ctx); err != nil || removes(f) != 3 {
			t.Fatal(name, "a removed helper is tried again:", f.seen(), err)
		}
	}
}

// What Docker says about a file of the volume stays in the agent: the answer is stored, alerted
// and read by anyone who may read.
func TestDockersWordsStayOutOfACopysAnswer(t *testing.T) {
	ctx := context.Background()
	for _, code := range []int{http.StatusInternalServerError, http.StatusConflict} {
		f := &volDocker{says: "open /data/customers.csv: permission denied", saysCode: code, archive: volumeTarBytes(t, 1)}
		c := volumeRig(t, f, func(d *agentops.Deps) {
			agentops.SetDiskProbes(d, func() uint64 { return 1 << 40 }, func() uint64 { return 1 << 30 })
		})
		var names []string
		_, out := c.VolumeOut(ctx, agentops.VolumeOutArgs{Service: 7, Volume: vcVolume, MaxS: 60}, readAll(&names))
		_, in := c.VolumeIn(ctx, restoreArgs(), put(nil))
		for _, err := range []error{out, in} {
			if err == nil || strings.Contains(err.Error(), "customers") || !strings.Contains(err.Error(), "see ServerDock's log") {
				t.Error(code, err)
			}
		}
	}
}

// Every container named for a copy is stopped, and each that ran runs again; a stopped one is
// left stopped.
func TestVolumeOutHoldsEveryContainer(t *testing.T) {
	d, e := strings.Repeat("d", 64), strings.Repeat("e", 64)
	f := &volDocker{running: true, archive: volumeTarBytes(t, 1), more: map[string]bool{d: true, e: false}}
	c := volumeRig(t, f)
	var names []string
	seen := func() []string {
		got := f.seen()
		slices.Sort(got)
		return got
	}
	if _, err := c.VolumeOut(context.Background(), agentops.VolumeOutArgs{Service: 7, Volume: vcVolume, Hold: vcApp, Also: []string{d, e}, Grace: 1, MaxS: 60}, readAll(&names)); err != nil {
		t.Fatal(err)
	}
	if got, want := seen(), []string{"archive", "create", "remove", "start", "start d", "stop", "stop d"}; !slices.Equal(got, want) {
		t.Fatalf("%q", got)
	}
}

// An agent that ended while several containers were stopped starts every one of them, also
// though the first one it starts mounts the same volume as the next, and no other.
func TestRecoverVolumeCopiesOfSeveralContainers(t *testing.T) {
	d, e, g := strings.Repeat("d", 64), strings.Repeat("e", 64), strings.Repeat("f", 64)
	f := &volDocker{more: map[string]bool{d: false, e: true, g: false}, left: []any{map[string]any{"Id": vcHelper, "State": "created",
		"Labels": map[string]string{agentops.LabelInstance: vcInstance, policy.LabelVolumeCopy: vcApp + "," + d + "," + e}}}}
	c := volumeRig(t, f)
	if _, err := c.ContainerList(context.Background()); err != nil {
		t.Fatal(err)
	}
	got := f.seen()
	slices.Sort(got)
	// e still ran (the stop had not reached it), f was stopped before the copy.
	if !slices.Equal(got, []string{"remove", "start", "start d"}) {
		t.Fatalf("%q", got)
	}
}

// The most containers one copy stops are all started again after the agent ended during it.
// A helper whose label cannot be read is not skipped in silence, and not removed.
func TestRecoverVolumeCopiesOfTheMostContainers(t *testing.T) {
	more, ids := map[string]bool{}, []string{}
	for i := range 20 {
		id := strings.Repeat("0", 62) + fmt.Sprintf("%02d", i)
		more[id], ids = false, append(ids, id)
	}
	helper := func(held string) *volDocker {
		labels := map[string]string{agentops.LabelInstance: vcInstance}
		if held != "" {
			labels[policy.LabelVolumeCopy] = held
		}
		return &volDocker{more: maps.Clone(more), left: []any{map[string]any{"Id": vcHelper, "State": "created", "Labels": labels}}}
	}
	f := helper(strings.Join(ids, ","))
	if _, err := volumeRig(t, f).ContainerList(context.Background()); err != nil {
		t.Fatal(err)
	}
	got := f.seen()
	if len(got) != 21 || !slices.Contains(got, "remove") {
		t.Fatalf("%d calls: %q", len(got), got)
	}
	for _, id := range ids {
		if !f.more[id] {
			t.Fatal("not started:", id)
		}
	}

	for _, held := range []string{"", "nonsense", ids[0] + ",x", strings.Repeat("y", 2000)} {
		f := helper(held)
		var log syncBuffer
		c := volumeRig(t, f, func(d *agentops.Deps) { d.Log = slog.New(slog.NewTextHandler(&log, nil)) })
		if _, err := c.ContainerList(context.Background()); err != nil {
			t.Fatal(err)
		}
		if got := f.seen(); len(got) != 0 || !strings.Contains(log.String(), "does not say which containers") {
			t.Errorf("%.20q: %q, log %q", held, got, log.String())
		}
	}
}

type syncBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (s *syncBuffer) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.Write(p)
}
func (s *syncBuffer) String() string { s.mu.Lock(); defer s.mu.Unlock(); return s.b.String() }

// A copy with Stop is refused, before anything is stopped, while a container that is not
// stopped for it can write to the volume, whoever made it. A read-only mount, and a copy
// beside the running app, are fine.
func TestVolumeOutRefusesAnotherWriter(t *testing.T) {
	other := strings.Repeat("9", 64)
	for _, c := range []struct {
		writable, live, refused bool
	}{{true, false, true}, {false, false, false}, {true, true, false}} {
		f := &volDocker{running: true, archive: volumeTarBytes(t, 1), stranger: other, strangerWrites: c.writable}
		a := agentops.VolumeOutArgs{Service: 7, Volume: vcVolume, Hold: vcApp, Grace: 1, MaxS: 60, Live: c.live}
		if c.live {
			a.Hold, a.Grace = "", 0
		}
		var names []string
		_, err := volumeRig(t, f).VolumeOut(context.Background(), a, readAll(&names))
		if c.refused {
			if !agentops.IsCode(err, agent.CodeConflict) || !strings.Contains(err.Error(), "can write to this volume") || strings.Contains(err.Error(), "999") {
				t.Errorf("%+v: %v", c, err)
			}
			if got := f.seen(); len(got) != 0 {
				t.Errorf("%+v: %q", c, got)
			}
		} else if err != nil {
			t.Errorf("%+v: %v", c, err)
		}
	}
}

// A container that starts while the app stops, or one of the app's own that somebody starts
// while the volume is read, fails the copy, and the app is started again.
func TestVolumeOutLooksAgainBeforeTheCopyCounts(t *testing.T) {
	d, other := strings.Repeat("d", 64), strings.Repeat("9", 64)
	for name, set := range map[string]func(f *volDocker){
		"a stranger started during the stop": func(f *volDocker) { f.stranger, f.strangerWrites, f.strangerAfter = other, true, "stop" },
		"a held container started by hand": func(f *volDocker) {
			f.onArchive = func() {
				f.mu.Lock()
				f.more[d] = true
				f.mu.Unlock()
			}
		},
	} {
		f := &volDocker{running: true, archive: volumeTarBytes(t, 1), more: map[string]bool{d: true}}
		set(f)
		var names []string
		_, err := volumeRig(t, f).VolumeOut(context.Background(), agentops.VolumeOutArgs{Service: 7, Volume: vcVolume, Hold: vcApp, Also: []string{d}, Grace: 1, MaxS: 60}, readAll(&names))
		if !agentops.IsCode(err, agent.CodeConflict) || !strings.Contains(err.Error(), "can write to this volume") {
			t.Errorf("%s: %v", name, err)
		}
		for range 500 {
			if got := f.seen(); slices.Contains(got, "start") && slices.Contains(got, "start d") && slices.Contains(got, "remove") {
				break
			}
			time.Sleep(10 * time.Millisecond)
		}
		if got := f.seen(); !slices.Contains(got, "start") || !slices.Contains(got, "start d") {
			t.Errorf("%s: the app was not started again: %q", name, got)
		}
	}
}

// A writable bind of the volume's folder, or of one inside it, writes to the volume. A
// read-only one does not, and a bind of a folder above it (a backup or monitoring tool's) is
// not refused.
func TestVolumeOutRefusesAWritableBindOfTheFolder(t *testing.T) {
	other := strings.Repeat("9", 64)
	for _, c := range []struct {
		source           string
		writable, refuse bool
	}{
		{vcFolder, true, true},
		{vcFolder + "/", true, true},
		{vcFolder + "/sub/deeper", true, true},
		{vcFolder, false, false},
		{"/var/lib/docker/volumes", true, false},
		{"/", true, false},
		{vcFolder + "-other", true, false},
	} {
		f := &volDocker{running: true, archive: volumeTarBytes(t, 1), stranger: other, strangerBind: c.source, strangerWrites: c.writable}
		var names []string
		_, err := volumeRig(t, f).VolumeOut(context.Background(), agentops.VolumeOutArgs{Service: 7, Volume: vcVolume, Hold: vcApp, Grace: 1, MaxS: 60}, readAll(&names))
		if c.refuse != (err != nil) || c.refuse && !agentops.IsCode(err, agent.CodeConflict) {
			t.Errorf("%+v: %v", c, err)
		}
	}
}
