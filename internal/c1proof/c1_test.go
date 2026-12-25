//go:build c1proof && linux

// Package c1proof is the proof of plan 0045 step C1, run by hand:
//
//	SD_TEST_APP_IMAGE=... go test -tags c1proof -v -timeout 40m ./internal/c1proof
//
// It needs a real Docker, root, the pinned BuildKit image and about 3 GB of free disk. It builds
// the slim and the full agent twice (as shipped, and with the prototype handlers of
// testdata/proto.go.txt laid over internal/agentops), enrolls them with a hub in this process,
// sends a built image from one agent to another and reads their memory.
package c1proof

import (
	"archive/tar"
	"bufio"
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
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/agent"
	"github.com/Docker-Hunterpedia/serverdock/internal/agentops"
	"github.com/Docker-Hunterpedia/serverdock/internal/hub"
	"github.com/Docker-Hunterpedia/serverdock/internal/pki"
	"github.com/Docker-Hunterpedia/serverdock/internal/servers"
	"github.com/Docker-Hunterpedia/serverdock/internal/store"
)

const ref = "serverdock.invalid/s45:b1"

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

type binaries struct{ slim, slimProto, full, fullProto, filler string }

// overlay lays the prototype over internal/agentops and adds its one call to Handlers.
func overlay(t *testing.T, root, dir string) string {
	t.Helper()
	handlers := filepath.Join(root, "internal/agentops/handlers.go")
	src, err := os.ReadFile(handlers)
	if err != nil {
		t.Fatal(err)
	}
	const at = "\tif d.Remote {\n\t\tfor op, fn := range table {"
	if bytes.Count(src, []byte(at)) != 1 {
		t.Fatal("handlers.go changed: the proof does not know where to add its handlers")
	}
	patched := filepath.Join(dir, "handlers.go")
	if err := os.WriteFile(patched, bytes.Replace(src, []byte(at), []byte("\th.c1proof(table)\n"+at), 1), 0o600); err != nil {
		t.Fatal(err)
	}
	proto, err := filepath.Abs("testdata/proto.go.txt")
	if err != nil {
		t.Fatal(err)
	}
	// The real image_in keeps 5 % of the disk free. A developer's large, well filled disk
	// is not what is measured: the prototype binaries keep 1 GB.
	diskfree := filepath.Join(root, "internal/build/diskfree_unix.go")
	src, err = os.ReadFile(diskfree)
	if err != nil {
		t.Fatal(err)
	}
	small := filepath.Join(dir, "diskfree_unix.go")
	const total = "uint64(st.Blocks) * uint64(st.Bsize)"
	if bytes.Count(src, []byte(total)) != 1 {
		t.Fatal("diskfree_unix.go changed")
	}
	if err := os.WriteFile(small, bytes.Replace(src, []byte(total), []byte("uint64(st.Blocks) * 0"), 1), 0o600); err != nil {
		t.Fatal(err)
	}
	b, _ := json.Marshal(map[string]map[string]string{"Replace": {handlers: patched, diskfree: small,
		filepath.Join(root, "internal/agentops/zz_c1proof.go"): proto}})
	out := filepath.Join(dir, "overlay.json")
	if err := os.WriteFile(out, b, 0o600); err != nil {
		t.Fatal(err)
	}
	return out
}

func buildBinaries(t *testing.T, dir string) binaries {
	t.Helper()
	root, err := filepath.Abs("../..")
	if err != nil {
		t.Fatal(err)
	}
	ov := overlay(t, root, dir)
	out := binaries{slim: filepath.Join(dir, "slim"), slimProto: filepath.Join(dir, "slim-proto"),
		full: filepath.Join(dir, "full"), fullProto: filepath.Join(dir, "full-proto"), filler: filepath.Join(dir, "filler")}
	// As the release builds them (release.yml): tags for the full binary, none for the slim one.
	gobuild := func(bin, pkg string, extra ...string) {
		run(t, root, []string{"CGO_ENABLED=0"}, "go", append(append([]string{"build", "-trimpath", "-ldflags=-s -w", "-o", bin}, extra...), pkg)...)
	}
	const tags = "-tags=spa,nobadger,nomysql,nopgx"
	gobuild(out.slim, "./cmd/serverdock-agent")
	gobuild(out.slimProto, "./cmd/serverdock-agent", "-overlay", ov)
	gobuild(out.full, "./cmd/serverdock", tags)
	gobuild(out.fullProto, "./cmd/serverdock", tags, "-overlay", ov)

	// The builder's RUN step: a static program that writes that many MB of random bytes.
	main := filepath.Join(dir, "filler.go")
	if err := os.WriteFile(main, []byte(`package main

import ("crypto/rand"; "io"; "os"; "strconv")

func main() {
	mb, _ := strconv.Atoi(os.Args[1])
	f, err := os.Create("/blob")
	if err != nil { panic(err) }
	if _, err := io.CopyN(f, rand.Reader, int64(mb)<<20); err != nil { panic(err) }
	if err := f.Close(); err != nil { panic(err) }
}
`), 0o600); err != nil {
		t.Fatal(err)
	}
	run(t, dir, []string{"CGO_ENABLED=0"}, "go", "build", "-o", out.filler, main)
	for _, b := range []string{out.slim, out.slimProto, out.full, out.fullProto} {
		st, err := os.Stat(b)
		if err != nil {
			t.Fatal(err)
		}
		z := exec.Command("sh", "-c", `gzip -9 -c "$1" | wc -c`, "sh", b)
		n, err := z.Output()
		if err != nil {
			t.Fatal(err)
		}
		t.Logf("binary %-10s %d bytes, gzip %s", filepath.Base(b), st.Size(), strings.TrimSpace(string(n)))
	}
	return out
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

// start enrolls and runs one agent. A full binary runs as `serverdock agent --proxy`.
func (p *panel) start(t *testing.T, name, bin string, full bool) *proc {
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
	args := append(sub, "--data", data, "--server", p.url, "--ca-fingerprint", p.fp)
	if full {
		args = append(args, "--proxy", "--http-listen", freePort(t), "--https-listen", freePort(t))
	}
	logf, err := os.Create(filepath.Join(data, "agent.log"))
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(bin, args...)
	cmd.Stdout, cmd.Stderr = logf, logf
	cmd.Env = append(os.Environ(), "GODEBUG=disablethp=1") // as the systemd unit sets it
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

type inResult struct {
	ID     string `json:"id"`
	Bytes  int64  `json:"-"` // of the archive, and until the answer: counted here
	SendMS int64  `json:"-"`
}

func transfer(t *testing.T, builder, target *hub.Session, filler string, mb int, rate float64) (inResult, error) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Minute)
	defer cancel()
	var raw json.RawMessage
	var sent slow
	err := builder.CallData(ctx, agent.OpBuildRun, map[string]any{"ref": ref, "filler": filler, "mb": mb}, func(br *bufio.Reader, result func() (json.RawMessage, error)) error {
		if first, err := br.Peek(1); err != nil {
			return err
		} else if first[0] == '{' {
			_, err := result()
			return err
		}
		fr := agentops.NewFrameReader(br)
		head := bufio.NewReaderSize(fr, 1) // the first byte of the archive: the build has ended
		if _, err := head.Peek(1); err != nil {
			_, rerr := result()
			return fmt.Errorf("no archive: %w (%v)", err, rerr)
		}
		var err error
		raw, err = target.CallInput(ctx, agent.OpImageIn, map[string]any{"ref": ref}, func(w io.Writer) error {
			fw := agentops.NewFrameWriter(w)
			sent = slow{w: fw, rate: rate, start: time.Now()}
			if _, err := io.CopyBuffer(&sent, struct{ io.Reader }{head}, make([]byte, agentops.MaxFrame)); err != nil {
				_ = fw.Abort()
				return err
			}
			return fw.Close()
		})
		if err != nil {
			return err
		}
		_, err = result()
		return err
	})
	var res inResult
	if err != nil {
		return res, err
	}
	res.Bytes, res.SendMS = int64(sent.n), time.Since(sent.start).Milliseconds()
	return res, json.Unmarshal(raw, &res)
}

// clean removes what a transfer left in Docker: the image and the builder with its cache.
func clean(t *testing.T) {
	t.Helper()
	_ = exec.Command("docker", "image", "rm", ref).Run()
	for _, kind := range [][2]string{{"ps", "-aq"}, {"volume", "-q"}, {"network", "-q"}} {
		args := []string{kind[0]}
		if kind[0] != "ps" {
			args = append(args, "ls")
		}
		args = append(args, kind[1], "--filter", "name=sd45c")
		out, err := exec.Command("docker", args...).Output()
		if err != nil {
			t.Logf("docker %v: %v", args, err)
			continue
		}
		for _, id := range strings.Fields(string(out)) {
			rm := []string{kind[0], "rm", id}
			if kind[0] == "ps" {
				rm = []string{"rm", "-f", "-v", id}
			}
			if b, err := exec.Command("docker", rm...).CombinedOutput(); err != nil {
				t.Logf("docker %v: %s", rm, b)
			}
		}
	}
}

func TestTransferBetweenTwoAgents(t *testing.T) {
	mb, _ := strconv.Atoi(os.Getenv("SD_C1_MB"))
	if mb == 0 {
		mb = 500
	}
	dir := t.TempDir()
	bins := buildBinaries(t, dir)
	p := newPanel(t)
	t.Cleanup(func() { clean(t) })

	// Idle: the four agents at once, each its own process.
	agents := []*proc{
		p.start(t, "slim", bins.slim, false), p.start(t, "slim-proto", bins.slimProto, false),
		p.start(t, "full", bins.full, true), p.start(t, "full-proto", bins.fullProto, true),
	}
	for _, a := range agents {
		p.session(t, a.name)
	}
	settle, _ := strconv.Atoi(os.Getenv("SD_C1_SETTLE_S"))
	if settle == 0 {
		settle = 90
	}
	time.Sleep(time.Duration(settle) * time.Second)
	for range 3 {
		for _, a := range agents {
			rss, peak, anon := mem(t, a.pid)
			t.Logf("idle  %-11s VmRSS %.1f MiB (own %.1f, peak since start %.1f)", a.name, rss, anon, peak)
		}
		time.Sleep(10 * time.Second)
	}
	agents[0].stop()
	agents[2].stop()
	slim, full := agents[1], agents[3]

	// Busy: each of the two, in each of the two roles.
	for _, c := range []struct {
		builder, target *proc
		rate            float64
	}{
		{slim, full, 0},
		{full, slim, 6 << 20},
	} {
		clean(t) // one image and one build cache at a time
		for _, a := range []*proc{c.builder, c.target} {
			resetPeak(t, a.pid)
		}
		own := watchOwn(c.builder.pid, c.target.pid)
		start := time.Now()
		res, err := transfer(t, p.session(t, c.builder.name), p.session(t, c.target.name), bins.filler, mb, c.rate)
		if err != nil {
			t.Fatalf("transfer: %v", err)
		}
		t.Logf("%s -> %s: %d bytes, the whole run %s, sending and loading %d ms, id %s",
			c.builder.name, c.target.name, res.Bytes, time.Since(start).Round(time.Second), res.SendMS, res.ID)
		peaks := own()
		t.Logf("own memory (RssAnon) peak: builder %.1f MiB, target %.1f MiB", peaks[0], peaks[1])
		if res.Bytes < int64(mb)<<20 {
			t.Errorf("the archive holds %d bytes, less than the %d MB of random data", res.Bytes, mb)
		}
		got := strings.TrimSpace(run(t, dir, nil, "docker", "image", "inspect", "--format", "{{.Id}}", ref))
		if got != res.ID {
			t.Errorf("Docker has %s, the agent said %s", got, res.ID)
		}
		for role, a := range map[string]*proc{"builder": c.builder, "target": c.target} {
			_, peak, _ := mem(t, a.pid)
			t.Logf("busy  %-11s as %-7s peak VmRSS %.1f MiB", a.name, role, peak)
		}
		time.Sleep(30 * time.Second)
		for _, a := range []*proc{c.builder, c.target} {
			rss, _, _ := mem(t, a.pid)
			t.Logf("after %-11s VmRSS %.1f MiB, 30 s later", a.name, rss)
		}
	}
}

// TestMissingBlobIsFilledByDocker shows why C2 must find every named blob in the archive itself:
// Docker (containerd image store) loads an image whose archive lacks a layer it already holds.
// It only reports what this Docker does; SD_C1_DOCKER names another one ("docker exec -i x docker").
func TestMissingBlobIsFilledByDocker(t *testing.T) {
	docker := strings.Fields(os.Getenv("SD_C1_DOCKER"))
	if len(docker) == 0 {
		docker = []string{"docker"}
	}
	cli := func(stdin []byte, args ...string) (string, error) {
		cmd := exec.Command(docker[0], append(docker[1:], args...)...)
		cmd.Stdin = bytes.NewReader(stdin)
		b, err := cmd.CombinedOutput()
		return strings.TrimSpace(string(b)), err
	}
	layer := func() []byte {
		data := make([]byte, 1<<20)
		_, _ = rand.Read(data)
		var b bytes.Buffer
		tw := tar.NewWriter(&b)
		_ = tw.WriteHeader(&tar.Header{Name: "secret", Mode: 0o600, Size: int64(len(data))})
		_, _ = tw.Write(data)
		_ = tw.Close()
		return b.Bytes()
	}
	digest := func(b []byte) string { s := sha256.Sum256(b); return hex.EncodeToString(s[:]) }
	// archive is a docker archive of one image with this layer; without leaves the blob out.
	archive := func(name string, l []byte, without bool) []byte {
		config := []byte(`{"architecture":"amd64","os":"linux","config":{},"rootfs":{"type":"layers","diff_ids":["sha256:` + digest(l) + `"]}}`)
		desc := func(kind string, b []byte) string {
			return `{"mediaType":"application/vnd.oci.image.` + kind + `","digest":"sha256:` + digest(b) + `","size":` + strconv.Itoa(len(b)) + `}`
		}
		manifest := []byte(`{"schemaVersion":2,"mediaType":"application/vnd.oci.image.manifest.v1+json","config":` + desc("config.v1+json", config) + `,"layers":[` + desc("layer.v1.tar", l) + `]}`)
		index := strings.TrimSuffix(desc("manifest.v1+json", manifest), "}") + `,"annotations":{"io.containerd.image.name":"` + name + `"}}`
		files := map[string][]byte{
			"oci-layout":                       []byte(`{"imageLayoutVersion":"1.0.0"}`),
			"index.json":                       []byte(`{"schemaVersion":2,"manifests":[` + index + `]}`),
			"manifest.json":                    []byte(`[{"Config":"blobs/sha256/` + digest(config) + `","RepoTags":["` + name + `"],"Layers":["blobs/sha256/` + digest(l) + `"]}]`),
			"blobs/sha256/" + digest(config):   config,
			"blobs/sha256/" + digest(manifest): manifest,
		}
		if !without {
			files["blobs/sha256/"+digest(l)] = l
		}
		var b bytes.Buffer
		tw := tar.NewWriter(&b)
		for n, body := range files {
			_ = tw.WriteHeader(&tar.Header{Name: n, Mode: 0o644, Size: int64(len(body))})
			_, _ = tw.Write(body)
		}
		_ = tw.Close()
		return b.Bytes()
	}
	const victim, taker, nowhere = "serverdock.invalid/s45:b10", "serverdock.invalid/s45:b11", "serverdock.invalid/s45:b12"
	t.Cleanup(func() { _, _ = cli(nil, "image", "rm", victim, taker, nowhere) })
	store, _ := cli(nil, "info", "--format", "{{.ServerVersion}} {{.Driver}} {{.DriverStatus}}")
	t.Logf("Docker: %s", store)
	secret := layer()
	out, err := cli(archive(victim, secret, false), "load")
	if err != nil {
		t.Fatalf("the complete archive did not load: %s", out)
	}
	// The API's own answer, as dockerapi.ImageLoad reads it (the CLI only prints it).
	api := func(body []byte) string {
		if len(docker) != 1 {
			return "(not asked)"
		}
		cmd := exec.Command("curl", "-sS", "--unix-socket", "/var/run/docker.sock", "-H", "Content-Type: application/x-tar", "--data-binary", "@-", "http://docker/images/load?quiet=1")
		cmd.Stdin = bytes.NewReader(body)
		b, err := cmd.CombinedOutput()
		return fmt.Sprintf("%v %s", err, strings.TrimSpace(string(b)))
	}
	present := func(name string) {
		out, err := cli(nil, "image", "inspect", "--format", "{{.Id}} {{.Size}}", name)
		t.Logf("that name afterwards: error %v: %s", err, out)
	}
	out, err = cli(archive(taker, secret, true), "load")
	t.Logf("a missing layer that another image holds: load error %v: %s", err, out)
	present(taker)
	if err == nil {
		out, err = cli(nil, "create", "--name", "sd-45c-missing", taker, "/none")
		t.Logf("a container of that image: error %v: %s", err, out)
		if err == nil {
			got, cerr := cli(nil, "cp", "sd-45c-missing:/secret", "-")
			t.Logf("the other image's file is in it: %v (%d bytes)", cerr == nil, len(got))
			_, _ = cli(nil, "rm", "sd-45c-missing")
		}
	}
	gone := archive(nowhere, layer(), true)
	out, err = cli(gone, "load")
	t.Logf("a missing layer that is nowhere: load error %v: %s", err, out)
	present(nowhere)
	_, _ = cli(nil, "image", "rm", nowhere)
	t.Logf("the same through the API: %s", api(gone))
	present(nowhere)
}
