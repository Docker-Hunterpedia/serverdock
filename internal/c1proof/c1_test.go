//go:build c1proof && linux

// Package c1proof measures the memory of plan 0045's build transfer, run by hand:
//
//	go test -tags c1proof -count=1 -v -timeout 60m ./internal/c1proof
//
// It needs a real Docker, root, git, the pinned BuildKit image and about 2 GB of free disk
// beyond the image size. It builds the slim and the full agent with the release's flags,
// enrolls them with a hub in this process, and drives the real build_run and image_in. The
// first six tests are the six measurements of the C2 footprint review, the seventh came with
// C3's; each runs alone with -run.
//
// Settings, all optional:
//
//	SD_C1_MB        image size in MB (500)
//	SD_C1_SOCKET    the Docker socket of the receiving agent, to measure the other image store
//	SD_C1_SETTLE_S  how long an agent rests before an idle reading (90)
//	SD_C1_AFTER_S   how long after a transfer it is read again (180)
//
// Differences from a release, the only ones: every agent keeps a margin of 1 GB on its disk
// instead of 5 % (up to 5 GB), so that a well filled development disk can be used, and the
// agent that builds has the tag testhooks, so that it fetches from the test's git server.
// Nothing sets the units' MemoryHigh (48M slim, 128M full): compare the peaks with it.
package c1proof

import (
	"archive/tar"
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/tls"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/cgi"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"runtime/debug"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/klauspost/compress/zstd"

	"github.com/Docker-Hunterpedia/serverdock/internal/agent"
	"github.com/Docker-Hunterpedia/serverdock/internal/agent/dockerapi"
	"github.com/Docker-Hunterpedia/serverdock/internal/agentops"
	"github.com/Docker-Hunterpedia/serverdock/internal/build"
	"github.com/Docker-Hunterpedia/serverdock/internal/hub"
	"github.com/Docker-Hunterpedia/serverdock/internal/pki"
	"github.com/Docker-Hunterpedia/serverdock/internal/servers"
	"github.com/Docker-Hunterpedia/serverdock/internal/store"
)

func run(t *testing.T, dir string, env []string, name string, args ...string) string {
	t.Helper()
	cmd := exec.Command(name, args...)
	cmd.Dir, cmd.Env = dir, append(os.Environ(), env...)
	b, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("%s %s: %v\n%s", name, strings.Join(args, " "), err, b)
	}
	return string(b)
}

func number(name string, otherwise int) int {
	if n, err := strconv.Atoi(os.Getenv(name)); err == nil && n > 0 {
		return n
	}
	return otherwise
}

// build builds one program as release.yml does, with the small margin laid over it. The full
// binary needs web/build to hold the built interface.
func goBuild(t *testing.T, dir, name, pkg string, tags ...string) string {
	t.Helper()
	root, err := filepath.Abs("../..")
	if err != nil {
		t.Fatal(err)
	}
	diskfree := filepath.Join(root, "internal/build/diskfree_unix.go")
	src, err := os.ReadFile(diskfree)
	if err != nil {
		t.Fatal(err)
	}
	const total = "uint64(st.Blocks) * uint64(st.Bsize)"
	if bytes.Count(src, []byte(total)) != 1 {
		t.Fatal("diskfree_unix.go changed: the proof does not know where to lower the margin")
	}
	small := filepath.Join(dir, "diskfree_unix.go")
	if err := os.WriteFile(small, bytes.Replace(src, []byte(total), []byte("uint64(st.Blocks) * 0 + 1"), 1), 0o600); err != nil {
		t.Fatal(err)
	}
	overlay := filepath.Join(dir, "overlay.json")
	raw, _ := json.Marshal(map[string]map[string]string{"Replace": {diskfree: small}})
	if err := os.WriteFile(overlay, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	bin := filepath.Join(dir, name)
	args := []string{"build", "-trimpath", "-ldflags=-s -w", "-overlay", overlay, "-o", bin}
	if len(tags) > 0 {
		args = append(args, "-tags="+strings.Join(tags, ","))
	}
	run(t, root, []string{"CGO_ENABLED=0"}, "go", append(args, pkg)...)
	return bin
}

func slimBinary(t *testing.T, dir string, tags ...string) string {
	return goBuild(t, dir, "slim"+strings.Join(tags, ""), "./cmd/serverdock-agent", tags...)
}

func fullBinary(t *testing.T, dir string) string {
	return goBuild(t, dir, "full", "./cmd/serverdock", "spa", "nobadger", "nomysql", "nopgx")
}

type panel struct {
	hub *hub.Hub
	reg *servers.Registry
	url string
	fp  string
}

func newPanel(t *testing.T) *panel {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	mgr, err := pki.Open(pki.Options{Dir: filepath.Join(t.TempDir(), "pki"), SANs: []string{"127.0.0.1"}})
	if err != nil {
		t.Fatal(err)
	}
	st, err := store.Open(ctx, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	reg := &servers.Registry{DB: st, Signer: mgr}
	p := &panel{reg: reg, fp: mgr.CAFingerprint(), hub: hub.New(ctx, slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: slog.LevelWarn})), hub.WithRegistry(reg, mgr))}
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	mux.Handle("GET "+agent.ConnectPath, p.hub)
	mux.Handle("POST "+hub.EnrollPath, p.hub.EnrollHandler())
	srv := &http.Server{Handler: mux}
	go func() { _ = srv.Serve(tls.NewListener(l, mgr.ServerTLSConfig())) }()
	p.url = "wss://" + l.Addr().String() + agent.ConnectPath
	t.Cleanup(func() { cancel(); srv.Close(); st.Close() })
	return p
}

type proc struct {
	name string
	pid  int
	data string
	stop func()
}

func freePort(t *testing.T) string {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	return l.Addr().String()
}

// options of one agent: its Docker, extra environment, and a list of built names it starts with.
type options struct {
	socket string
	env    []string
	listed int
}

// start enrolls and runs one agent. A full binary runs as `serverdock agent --proxy`.
func (p *panel) start(t *testing.T, name, bin string, full bool, o options) *proc {
	t.Helper()
	data := t.TempDir()
	added, err := p.reg.Add(context.Background(), name, 0, false)
	if err != nil {
		t.Fatal(err)
	}
	tok := filepath.Join(t.TempDir(), "token")
	if err := os.WriteFile(tok, []byte(added.Token), 0o600); err != nil {
		t.Fatal(err)
	}
	var sub []string
	if full {
		sub = []string{"agent"}
	}
	run(t, data, nil, bin, append(sub, "enroll", "--data", data, "--server", p.url, "--ca-fingerprint", p.fp, "--enroll-token-file", tok)...)
	if o.listed > 0 {
		writeBuiltList(t, data, o.listed)
	}
	args := append(sub, "--data", data, "--server", p.url, "--ca-fingerprint", p.fp)
	if o.socket != "" {
		args = append(args, "--docker-socket", o.socket)
	}
	if full {
		args = append(args, "--proxy", "--http-listen", freePort(t), "--https-listen", freePort(t))
	}
	logf, err := os.Create(filepath.Join(data, "agent.log"))
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(bin, args...)
	cmd.Stdout, cmd.Stderr = logf, logf
	cmd.Env = append(append(os.Environ(), "GODEBUG=disablethp=1"), o.env...) // GODEBUG as the systemd unit sets it
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	stopped := false
	a := &proc{name: name, pid: cmd.Process.Pid, data: data}
	a.stop = func() {
		if stopped {
			return
		}
		stopped = true
		_ = cmd.Process.Signal(os.Interrupt)
		_ = cmd.Wait()
		if t.Failed() {
			b, _ := os.ReadFile(logf.Name())
			t.Logf("log of %s:\n%s", name, b)
		}
	}
	t.Cleanup(a.stop)
	return a
}

func (p *panel) session(t *testing.T, name string) *hub.Session {
	t.Helper()
	for range 1000 {
		if s, ok := p.hub.Get(name); ok {
			<-s.HelloDone()
			return s
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatalf("no session for %s", name)
	return nil
}

// mem reads VmRSS, VmHWM and RssAnon (the process's own memory, without its file) in MiB.
func mem(t *testing.T, pid int) (rss, peak, anon float64) {
	t.Helper()
	b, err := os.ReadFile(fmt.Sprintf("/proc/%d/status", pid))
	if err != nil {
		t.Fatal(err)
	}
	for line := range strings.Lines(string(b)) {
		if f := strings.Fields(line); len(f) > 1 {
			kb, _ := strconv.ParseFloat(f[1], 64)
			switch f[0] {
			case "VmRSS:":
				rss = kb / 1024
			case "VmHWM:":
				peak = kb / 1024
			case "RssAnon:":
				anon = kb / 1024
			}
		}
	}
	return rss, peak, anon
}

func resetPeak(t *testing.T, pid int) {
	t.Helper()
	if err := os.WriteFile(fmt.Sprintf("/proc/%d/clear_refs", pid), []byte("5"), 0); err != nil {
		t.Fatal(err)
	}
}

// watchOwn samples the processes' own memory until the returned function is called.
func watchOwn(pids ...int) (end func() []float64) {
	stop, done := make(chan struct{}), make(chan struct{})
	peaks := make([]float64, len(pids))
	go func() {
		defer close(done)
		for {
			for i, pid := range pids {
				b, _ := os.ReadFile(fmt.Sprintf("/proc/%d/status", pid))
				_, after, _ := strings.Cut(string(b), "RssAnon:")
				if f := strings.Fields(after); len(f) > 0 {
					kb, _ := strconv.ParseFloat(f[0], 64)
					peaks[i] = max(peaks[i], kb/1024)
				}
			}
			select {
			case <-stop:
				return
			case <-time.After(200 * time.Millisecond):
			}
		}
	}()
	return func() []float64 { close(stop); <-done; return peaks }
}

// slow holds the panel's copy to a rate, so that the sending alone takes longer than a minute.
type slow struct {
	w     io.Writer
	rate  float64 // bytes a second; 0: no limit
	start time.Time
	n     int64
}

func (s *slow) Write(p []byte) (int, error) {
	n, err := s.w.Write(p)
	s.n += int64(n)
	if s.rate > 0 {
		time.Sleep(time.Until(s.start.Add(time.Duration(float64(s.n) / s.rate * float64(time.Second)))))
	}
	return n, err
}

// writeBuiltList gives an agent a list of n built names, as after many deploys.
func writeBuiltList(t *testing.T, data string, n int) {
	t.Helper()
	var list []map[string]any
	for i := range n {
		sum := sha256.Sum256([]byte(strconv.Itoa(i)))
		list = append(list, map[string]any{"ref": fmt.Sprintf("serverdock.invalid/s%d:b%d", i+1000, i+1), "id": "sha256:" + hex.EncodeToString(sum[:])})
	}
	raw, _ := json.Marshal(list)
	if err := os.WriteFile(filepath.Join(data, "built.json"), raw, 0o600); err != nil {
		t.Fatal(err)
	}
}

func imageRef(n int) string { return fmt.Sprintf("serverdock.invalid/s45:b%d", n) }

// docker runs the docker CLI against the receiving daemon.
func docker(socket string, args ...string) ([]byte, error) {
	if socket != "" {
		args = append([]string{"-H", "unix://" + socket}, args...)
	}
	return exec.Command("docker", args...).CombinedOutput()
}

func dropImage(t *testing.T, socket, ref string) {
	t.Helper()
	t.Cleanup(func() { _, _ = docker(socket, "image", "rm", ref) })
	_, _ = docker(socket, "image", "rm", ref)
}

func logStore(t *testing.T, socket string) {
	t.Helper()
	b, err := docker(socket, "info", "-f", "{{.ServerVersion}} {{.Driver}} {{.DriverStatus}}")
	if err != nil {
		t.Fatalf("docker info: %v: %s", err, b)
	}
	t.Logf("receiving daemon: %s", strings.TrimSpace(string(b)))
}

type blob struct {
	name, digest, raw string // file in the scratch folder, its digest, the unpacked digest
	size              int64
}

// putBlob writes one blob of an archive into dir, compressed as asked.
func putBlob(t *testing.T, dir, compression string, write func(io.Writer) error) blob {
	t.Helper()
	f, err := os.CreateTemp(dir, "blob-*")
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	packed, plain := sha256.New(), sha256.New()
	var out io.Writer = io.MultiWriter(f, packed)
	var z *zstd.Encoder
	if compression == "zstd" {
		if z, err = zstd.NewWriter(out, zstd.WithWindowSize(8<<20), zstd.WithEncoderConcurrency(1)); err != nil {
			t.Fatal(err)
		}
		out = z
	}
	if err := write(io.MultiWriter(out, plain)); err != nil {
		t.Fatal(err)
	}
	if z != nil {
		if err := z.Close(); err != nil {
			t.Fatal(err)
		}
	}
	st, err := f.Stat()
	if err != nil {
		t.Fatal(err)
	}
	return blob{name: f.Name(), digest: hex.EncodeToString(packed.Sum(nil)), raw: hex.EncodeToString(plain.Sum(nil)), size: st.Size()}
}

// layer is a tar of one file of n bytes that do not compress to nothing: half are random.
func layer(t *testing.T, dir, compression string, i int, n int64) blob {
	return putBlob(t, dir, compression, func(w io.Writer) error {
		tw := tar.NewWriter(w)
		if err := tw.WriteHeader(&tar.Header{Name: "f" + strconv.Itoa(i), Mode: 0o644, Size: n, Typeflag: tar.TypeReg}); err != nil {
			return err
		}
		chunk := make([]byte, 64<<10)
		for left := n; left > 0; {
			c := chunk[:min(int64(len(chunk)), left)]
			_, _ = rand.Read(c[:len(c)/2])
			if _, err := tw.Write(c); err != nil {
				return err
			}
			left -= int64(len(c))
		}
		return tw.Close()
	})
}

// archive writes a docker archive named ref, in BuildKit's order, to a file and returns its
// path. pad makes the three metadata files that long; extra blobs are carried and named by
// nothing.
func archive(t *testing.T, dir, ref, compression string, layers []blob, pad int, extra []blob) string {
	t.Helper()
	media := "application/vnd.oci.image.layer.v1.tar"
	if compression == "zstd" {
		media += "+zstd"
	}
	text := func(s string) blob {
		return putBlob(t, dir, "", func(w io.Writer) error { _, err := io.WriteString(w, s); return err })
	}
	var diffs, descs, names []string
	for _, l := range layers {
		diffs = append(diffs, `"sha256:`+l.raw+`"`)
		descs = append(descs, fmt.Sprintf(`{"mediaType":%q,"digest":"sha256:%s","size":%d}`, media, l.digest, l.size))
		names = append(names, `"blobs/sha256/`+l.digest+`"`)
	}
	config := text(`{"architecture":"` + runtime.GOARCH + `","os":"linux","config":{},"rootfs":{"type":"layers","diff_ids":[` + strings.Join(diffs, ",") + `]}}`)
	manifest := text(fmt.Sprintf(`{"schemaVersion":2,"mediaType":"application/vnd.oci.image.manifest.v1+json","config":{"mediaType":"application/vnd.oci.image.config.v1+json","digest":"sha256:%s","size":%d},"layers":[%s]}`,
		config.digest, config.size, strings.Join(descs, ",")))
	padded := func(s string) string { return s + strings.Repeat(" ", max(pad-len(s), 0)) }
	meta := [][2]string{
		{"index.json", padded(fmt.Sprintf(`{"schemaVersion":2,"manifests":[{"mediaType":"application/vnd.oci.image.manifest.v1+json","digest":"sha256:%s","size":%d,"annotations":{"io.containerd.image.name":%q}}]}`, manifest.digest, manifest.size, ref))},
		{"manifest.json", padded(`[{"Config":"blobs/sha256/` + config.digest + `","RepoTags":["` + ref + `"],"Layers":[` + strings.Join(names, ",") + `]}]`)},
		{"oci-layout", padded(`{"imageLayoutVersion":"1.0.0"}`)},
	}
	blobs := append(append([]blob{config, manifest}, layers...), extra...)
	slices.SortFunc(blobs, func(a, b blob) int { return strings.Compare(a.digest, b.digest) })
	blobs = slices.CompactFunc(blobs, func(a, b blob) bool { return a.digest == b.digest })
	f, err := os.CreateTemp(dir, "archive-*.tar")
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	tw := tar.NewWriter(f)
	entry := func(name string, size int64, r io.Reader) {
		if err := tw.WriteHeader(&tar.Header{Name: name, Mode: 0o644, Size: size, Typeflag: tar.TypeReg}); err != nil {
			t.Fatal(err)
		}
		if _, err := io.Copy(tw, r); err != nil {
			t.Fatal(err)
		}
	}
	for _, b := range blobs {
		in, err := os.Open(b.name)
		if err != nil {
			t.Fatal(err)
		}
		entry("blobs/sha256/"+b.digest, b.size, in)
		_ = in.Close()
	}
	for _, m := range meta {
		entry(m[0], int64(len(m[1])), strings.NewReader(m[1]))
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	return f.Name()
}

// layered is an archive of mb MB of files in n layers.
func layered(t *testing.T, ref, compression string, n, mb int) string {
	t.Helper()
	dir := t.TempDir()
	var layers []blob
	for i := range n {
		layers = append(layers, layer(t, dir, compression, i, int64(mb)<<20/int64(n)))
	}
	return archive(t, dir, ref, compression, layers, 0, nil)
}

// send is one image_in of the archive in path, at rate bytes a second (0: as fast as it goes).
func send(t *testing.T, target *hub.Session, ref, path string, rate float64) (string, error) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Minute)
	defer cancel()
	f, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	return agentops.NewClient(target).ImageIn(ctx, ref, func(w io.Writer) error {
		_, err := io.CopyBuffer(&slow{w: w, rate: rate, start: time.Now()}, struct{ io.Reader }{f}, make([]byte, agentops.MaxFrame))
		return err
	})
}

// measured runs work and logs what each agent's memory did during it and 30 s after.
func measured(t *testing.T, what string, work func(), agents ...*proc) {
	t.Helper()
	pids := make([]int, len(agents))
	for i, a := range agents {
		pids[i] = a.pid
		resetPeak(t, a.pid)
	}
	end := watchOwn(pids...)
	began := time.Now()
	work()
	own := end()
	took := time.Since(began).Round(time.Second)
	for i, a := range agents {
		_, peak, _ := mem(t, a.pid)
		t.Logf("%s (%s): %-6s peak VmRSS %.1f MiB, peak RssAnon %.1f MiB", what, took, a.name, peak, own[i])
	}
	time.Sleep(30 * time.Second)
	for _, a := range agents {
		rss, _, anon := mem(t, a.pid)
		t.Logf("%s, 30 s after: %-6s VmRSS %.1f MiB (RssAnon %.1f)", what, a.name, rss, anon)
	}
}

// idle logs the median of three readings ten seconds apart.
func idle(t *testing.T, what string, a *proc) {
	t.Helper()
	var rss, anon []float64
	for i := range 3 {
		if i > 0 {
			time.Sleep(10 * time.Second)
		}
		r, _, n := mem(t, a.pid)
		rss, anon = append(rss, r), append(anon, n)
	}
	slices.Sort(rss)
	slices.Sort(anon)
	t.Logf("idle %s: %-11s VmRSS %.1f MiB (RssAnon %.1f)", what, a.name, rss[1], anon[1])
}

// receive is measurements 1 and 2: one agent takes and loads an image through image_in.
func receive(t *testing.T, name, bin string, full bool) {
	socket := os.Getenv("SD_C1_SOCKET")
	mb := number("SD_C1_MB", 500)
	logStore(t, socket)
	p := newPanel(t)
	a := p.start(t, name, bin, full, options{socket: socket})
	s := p.session(t, name)
	ref := imageRef(1)
	path := layered(t, ref, "", 4, mb)
	dropImage(t, socket, ref)
	time.Sleep(5 * time.Second)
	measured(t, fmt.Sprintf("receiving and loading %d MB", mb), func() {
		if _, err := send(t, s, ref, path, 0); err != nil {
			t.Fatal(err)
		}
	}, a)
}

// 1. The slim agent receiving and loading. Run it once for each image store (SD_C1_SOCKET).
func TestReceivingSlim(t *testing.T) { receive(t, "slim", slimBinary(t, t.TempDir()), false) }

// 2. The full agent with its proxy, receiving.
func TestReceivingFull(t *testing.T) { receive(t, "full", fullBinary(t, t.TempDir()), true) }

// 3. The slim agent idle, with an empty list of built names and with a full one, and again
// some minutes after a transfer.
func TestIdleSlim(t *testing.T) {
	socket := os.Getenv("SD_C1_SOCKET")
	bin := slimBinary(t, t.TempDir())
	p := newPanel(t)
	empty := p.start(t, "empty-list", bin, false, options{socket: socket})
	listed := p.start(t, "512-names", bin, false, options{socket: socket, listed: 512})
	sessions := []*hub.Session{p.session(t, empty.name), p.session(t, listed.name)}
	time.Sleep(time.Duration(number("SD_C1_SETTLE_S", 90)) * time.Second)
	idle(t, "enrolled", empty)
	idle(t, "enrolled", listed)
	// The full list has no room for another name: only the empty one takes an image.
	ref := imageRef(2)
	path := layered(t, ref, "", 2, 20)
	dropImage(t, socket, ref)
	if _, err := send(t, sessions[0], ref, path, 0); err != nil {
		t.Fatal(err)
	}
	time.Sleep(time.Duration(number("SD_C1_AFTER_S", 180)) * time.Second)
	idle(t, "after a transfer", empty)
}

// gitServer serves files as one repository on every address of this machine, and returns
// its URL at the gateway of Docker's default network, which the builder reaches.
func gitServer(t *testing.T, files map[string][]byte) string {
	t.Helper()
	root := t.TempDir()
	work := filepath.Join(root, "work")
	if err := os.Mkdir(work, 0o755); err != nil {
		t.Fatal(err)
	}
	for name, body := range files {
		if err := os.WriteFile(filepath.Join(work, name), body, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	env := []string{"GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_SYSTEM=/dev/null"}
	for _, args := range [][]string{{"init", "-q", "-b", "main"}, {"add", "-A"}, {"commit", "-q", "-m", "one"}, {"clone", "-q", "--bare", ".", filepath.Join(root, "repo.git")}} {
		run(t, work, env, "git", append([]string{"-c", "user.name=t", "-c", "user.email=t@example.invalid", "-c", "commit.gpgsign=false"}, args...)...)
	}
	backend := filepath.Join(strings.TrimSpace(run(t, root, nil, "git", "--exec-path")), "git-http-backend")
	gw := strings.TrimSpace(run(t, root, nil, "docker", "network", "inspect", "bridge", "-f", "{{(index .IPAM.Config 0).Gateway}}"))
	l, err := net.Listen("tcp", net.JoinHostPort(gw, "0"))
	if err != nil {
		t.Fatal(err)
	}
	srv := &http.Server{ReadHeaderTimeout: 10 * time.Second, Handler: &cgi.Handler{Path: backend,
		Env: []string{"GIT_PROJECT_ROOT=" + root, "GIT_HTTP_EXPORT_ALL=1", "GIT_CONFIG_COUNT=1", "GIT_CONFIG_KEY_0=safe.directory", "GIT_CONFIG_VALUE_0=*"}}}
	go func() { _ = srv.Serve(l) }()
	t.Cleanup(func() { _ = srv.Close() })
	return "http://" + l.Addr().String() + "/repo.git"
}

// The builder's RUN step: a static program that writes that many MB of random bytes.
func filler(t *testing.T, dir string) []byte {
	t.Helper()
	main := filepath.Join(dir, "filler.go")
	if err := os.WriteFile(main, []byte(`package main

import ("crypto/rand"; "io"; "os"; "strconv")

func main() {
	mb, _ := strconv.Atoi(os.Args[1])
	f, err := os.Create("/blob" + os.Args[2])
	if err != nil { panic(err) }
	if _, err := io.CopyN(f, rand.Reader, int64(mb)<<20); err != nil { panic(err) }
	if err := f.Close(); err != nil { panic(err) }
}
`), 0o600); err != nil {
		t.Fatal(err)
	}
	bin := filepath.Join(dir, "filler")
	run(t, dir, []string{"CGO_ENABLED=0"}, "go", "build", "-o", bin, main)
	b, err := os.ReadFile(bin)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// 4. The slim agent building and sending: the real build_run with the builder on, through
// the panel's relay to the full agent.
func TestBuildingSlim(t *testing.T) { buildAndSend(t, false) }

// 7. Builder and target are one slim agent: build_run and image_in run in it at once.
func TestBuildingAndReceivingOnOneSlim(t *testing.T) { buildAndSend(t, true) }

func buildAndSend(t *testing.T, one bool) {
	mb := number("SD_C1_MB", 500)
	dir := t.TempDir()
	builderBin := slimBinary(t, dir, "testhooks")
	nonce := make([]byte, 8)
	_, _ = rand.Read(nonce)
	df := "FROM scratch\nCOPY filler /filler\n"
	for i := range 4 {
		df += fmt.Sprintf("RUN [\"/filler\", \"%d\", \"%d-%x\"]\n", mb/4, i, nonce)
	}
	url := gitServer(t, map[string][]byte{"Dockerfile": []byte(df), "filler": filler(t, dir)})
	p := newPanel(t)
	builder := p.start(t, "slim", builderBin, false, options{env: []string{"SERVERDOCK_TESTHOOK_GIT_URL=" + url}})
	target := builder // one agent has one Docker: SD_C1_SOCKET has no part in this case
	socket := ""
	if !one {
		socket = os.Getenv("SD_C1_SOCKET")
		target = p.start(t, "full", fullBinary(t, dir), true, options{socket: socket})
	}
	bs, ts := p.session(t, builder.name), p.session(t, target.name)
	logStore(t, socket)
	run(t, dir, nil, builderBin, "builder", "on", "--data", builder.data)
	t.Cleanup(func() { run(t, dir, nil, builderBin, "builder", "off", "--data", builder.data) })
	ref := imageRef(3)
	dropImage(t, socket, ref)
	time.Sleep(5 * time.Second)
	agents := []*proc{builder}
	if !one {
		agents = append(agents, target)
	}
	measured(t, fmt.Sprintf("building and sending %d MB", mb), func() {
		log := build.NewLogBuffer(nil)
		req := build.Request{Repo: build.Repo{Host: "github.com", Path: "acme/app", URL: "https://github.com/acme/app.git"},
			Ref: "main", Dockerfile: "Dockerfile", Tag: ref, TimeoutS: 1800}
		// As the panel does it: deploy's sink is this, with its checks before it.
		req.Sink = func(ctx context.Context, src io.Reader) (string, error) {
			return agentops.NewClient(ts).ImageIn(ctx, ref, func(w io.Writer) error {
				_, err := build.Relay(ctx, w, src, ref, runtime.GOARCH, 20<<30)
				return err
			})
		}
		if _, err := agentops.NewClient(bs).RunBuild(context.Background(), req, log, nil); err != nil {
			text, _ := log.Text()
			t.Fatalf("%v\n%s", err, text)
		}
	}, agents...)
}

// 5. The panel with a build's archive passing through it, unpacked: into its own Docker, and
// on to a slow agent. Several zstd layers, each unpacked by a decoder of its own. The panel
// here is this test process, with its hub: what counts is what it grows by.
func TestPanelUnpacking(t *testing.T) {
	mb := number("SD_C1_MB", 500)
	bin := slimBinary(t, t.TempDir())
	p := newPanel(t)
	a := p.start(t, "slim", bin, false, options{socket: os.Getenv("SD_C1_SOCKET")})
	s := p.session(t, a.name)
	logStore(t, os.Getenv("SD_C1_SOCKET"))
	local, remote := imageRef(4), imageRef(5)
	localPath, remotePath := layered(t, local, "zstd", 8, mb), layered(t, remote, "zstd", 8, mb)
	dropImage(t, "", local)
	dropImage(t, os.Getenv("SD_C1_SOCKET"), remote)
	self := &proc{name: "panel", pid: os.Getpid()}
	grown := func(what string, work func(src io.Reader) error, path string) {
		debug.FreeOSMemory()
		time.Sleep(2 * time.Second)
		rss, _, anon := mem(t, self.pid)
		t.Logf("%s, before: VmRSS %.1f MiB (RssAnon %.1f)", what, rss, anon)
		f, err := os.Open(path)
		if err != nil {
			t.Fatal(err)
		}
		defer f.Close()
		measured(t, what, func() {
			if err := work(f); err != nil {
				t.Fatal(err)
			}
		}, self)
	}
	grown("panel, local load", func(src io.Reader) error {
		d := dockerapi.New(dockerapi.DefaultSocket)
		defer d.Close()
		_, err := build.Load(context.Background(), d, src, build.LoadOptions{Ref: local, Arch: runtime.GOARCH, Unpack: build.UnpackLayer,
			Free: func(string) (uint64, uint64, error) { return 100 << 30, 200 << 30, nil }})
		return err
	}, localPath)
	grown("panel, relay to a slow server", func(src io.Reader) error {
		ctx := context.Background()
		_, err := agentops.NewClient(s).ImageIn(ctx, remote, func(w io.Writer) error {
			_, err := build.Relay(ctx, &slow{w: w, rate: 8 << 20, start: time.Now()}, src, remote, runtime.GOARCH, 20<<30)
			return err
		})
		return err
	}, remotePath)
}

// 6. A hostile archive on the slim agent: 4096 entries, 4 MiB of JSON blobs and three
// metadata files of 1 MiB, which it holds and parses. Nearly all its blobs are named by
// nothing, which no rule refuses: what counts is the memory, not the answer.
func TestHostileSlim(t *testing.T) {
	socket := os.Getenv("SD_C1_SOCKET")
	bin := slimBinary(t, t.TempDir())
	p := newPanel(t)
	a := p.start(t, "slim", bin, false, options{socket: socket})
	s := p.session(t, a.name)
	dir := t.TempDir()
	ref := imageRef(6)
	text := func(s string) blob {
		return putBlob(t, dir, "", func(w io.Writer) error { _, err := io.WriteString(w, s); return err })
	}
	var extra []blob
	for i := range 4 { // just under 4 MiB of JSON in all, with the image's own two
		extra = append(extra, text(fmt.Sprintf(`{"n":%d,"x":[%s1]}`, i, strings.Repeat("1,", (1<<20-4096)/2))))
	}
	for i := range 4096 - 4 - 3 - 3 {
		extra = append(extra, text("entry "+strconv.Itoa(i)))
	}
	path := archive(t, dir, ref, "", []blob{layer(t, dir, "", 0, 1<<20)}, 1<<20, extra)
	dropImage(t, socket, ref)
	time.Sleep(5 * time.Second)
	measured(t, "hostile archive", func() {
		_, err := send(t, s, ref, path, 0)
		t.Logf("the agent answered: %v", err)
	}, a)
}
