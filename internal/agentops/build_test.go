package agentops_test

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/agent"
	"github.com/Docker-Hunterpedia/serverdock/internal/agent/dockerapi"
	"github.com/Docker-Hunterpedia/serverdock/internal/agentops"
	"github.com/Docker-Hunterpedia/serverdock/internal/build"
	"github.com/Docker-Hunterpedia/serverdock/internal/hub"
	"github.com/Docker-Hunterpedia/serverdock/internal/policy"
)

func buildClient(t *testing.T, ops map[string]agent.Handler) (*agentops.Client, func()) {
	t.Helper()
	s, cut := buildSession(t, ops)
	return agentops.NewClient(s), cut
}

func buildSession(t *testing.T, ops map[string]agent.Handler) (*hub.Session, func()) {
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

func buildRequest(sink build.Sink) build.Request {
	return build.Request{Repo: build.Repo{Host: "github.com", Path: "acme/app", URL: "https://github.com/acme/app.git"},
		Ref: "main", Commit: strings.Repeat("a", 40), Dockerfile: "Dockerfile", Tag: "serverdock.invalid/s7:b3", Sink: sink}
}

// A server builds only after its own console said so, and only a built name.
func TestBuildRunIsRefused(t *testing.T) {
	data := t.TempDir()
	docker := dockerapi.New(filepath.Join(t.TempDir(), "no.sock"))
	t.Cleanup(docker.Close)
	ops, err := agentops.Handlers(agentops.Deps{Docker: docker, Instance: vcInstance, CheckCreate: policy.CheckCreateAgent,
		Log: slog.New(slog.DiscardHandler), Remote: true, PulledFile: filepath.Join(t.TempDir(), "pulled.json"), Data: data,
		Builder: build.New(build.Config{Docker: docker, Instance: vcInstance})})
	if err != nil {
		t.Fatal(err)
	}
	c, _ := buildClient(t, ops)
	sink := func(_ context.Context, r io.Reader) (string, error) { _, err := io.Copy(io.Discard, r); return "", err }
	run := func(req build.Request) error {
		_, err := c.RunBuild(context.Background(), req, build.NewLogBuffer(nil), nil)
		return err
	}
	if err := run(buildRequest(sink)); err == nil || !strings.Contains(err.Error(), "not a builder") {
		t.Fatalf("not a builder: %v", err)
	}
	if err := agentops.WriteBuilder(data, agentops.BuilderLimits{MemoryMB: 512, CPUsMilli: 500, CacheMB: 1024}); err != nil {
		t.Fatal(err)
	}
	bad := buildRequest(sink)
	bad.Tag = "nginx:latest"
	if err := run(bad); err == nil || !strings.Contains(err.Error(), "not valid") {
		t.Fatalf("another name: %v", err)
	}
	if err := run(buildRequest(nil)); err == nil {
		t.Fatal("a build with no place for its image ran")
	}
}

func TestBuilderFile(t *testing.T) {
	data := t.TempDir()
	want := agentops.BuilderLimits{MemoryMB: 1024, CPUsMilli: 1500, CacheMB: 2048}
	if _, on, err := agentops.ReadBuilder(data); on || err != nil {
		t.Fatalf("off: %v %v", on, err)
	}
	if err := agentops.WriteBuilder(data, agentops.BuilderLimits{MemoryMB: 1}); err == nil {
		t.Fatal("limits out of range were written")
	}
	if err := agentops.WriteBuilder(data, want); err != nil {
		t.Fatal(err)
	}
	got, on, err := agentops.ReadBuilder(data)
	if !on || err != nil || got != want || got.Settings().CacheMB != 2048 {
		t.Fatalf("%+v %v %v", got, on, err)
	}
	for _, body := range []string{"{", `{"memory_mb":999999999}`} {
		if err := os.WriteFile(filepath.Join(data, "builder.json"), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, on, err := agentops.ReadBuilder(data); on || err == nil {
			t.Errorf("%q: %v %v", body, on, err)
		}
	}
	if err := errors.Join(agentops.DropBuilder(data), agentops.DropBuilder(data)); err != nil {
		t.Fatal(err)
	}
}

// The agent restarts, or the connection breaks, in a build: the panel's side ends with an
// error and its sink gets no end of the archive. (What the build left there, the agent's
// sweep at its next start removes.)
func TestBuildCutOff(t *testing.T) {
	started := make(chan struct{})
	c, cut := buildClient(t, map[string]agent.Handler{agent.OpBuildRun: func(ctx context.Context, _ json.RawMessage, out *agent.Out) (any, error) {
		w, release, err := out.Data(ctx)
		if err != nil {
			return nil, err
		}
		defer release()
		_, _ = agentops.NewFrameWriter(w).Write([]byte("ahalf an archive"))
		close(started)
		<-ctx.Done()
		return nil, ctx.Err()
	}})
	var sinkErr error
	sunk := make(chan struct{})
	req := buildRequest(func(_ context.Context, r io.Reader) (string, error) {
		defer close(sunk)
		_, sinkErr = io.Copy(io.Discard, r)
		return "", sinkErr
	})
	go func() { <-started; time.Sleep(100 * time.Millisecond); cut() }()
	_, err := c.RunBuild(context.Background(), req, build.NewLogBuffer(nil), nil)
	<-sunk
	if err == nil || sinkErr == nil {
		t.Fatalf("build %v, sink %v", err, sinkErr)
	}
}

// rawBuilder is a builder that sends these frames for every build_run, a read and a build.
func rawBuilder(t *testing.T, frames func(a build.RemoteArgs, fw *agentops.FrameWriter)) *agentops.Client {
	t.Helper()
	c, _ := buildClient(t, map[string]agent.Handler{agent.OpBuildRun: func(ctx context.Context, raw json.RawMessage, out *agent.Out) (any, error) {
		var a build.RemoteArgs
		_ = json.Unmarshal(raw, &a)
		w, release, err := out.Data(ctx)
		if err != nil {
			return nil, err
		}
		defer release()
		fw := agentops.NewFrameWriter(w)
		frames(a, fw)
		return struct{}{}, fw.Close()
	}})
	return c
}

// A build secret that cannot be blanked means no output is kept, on a builder as here: not
// what an honest builder prints and not what another one sends anyway.
func TestUnblankableSecretOnABuilder(t *testing.T) {
	for name, honest := range map[string]bool{"honest": true, "hostile": false} {
		t.Run(name, func(t *testing.T) {
			c := rawBuilder(t, func(a build.RemoteArgs, fw *agentops.FrameWriter) {
				if a.Read != "" {
					_, _ = fw.Write([]byte("fversion = 1\n"))
					return
				}
				text := "#9 0.1 the pin is s3cr3t!\n#9 0.2 SECONDLINEOFKEY\n"
				if honest {
					b := build.NewLogBuffer(a.Secrets())
					var values []string
					for _, s := range a.BuildSecrets {
						values = append(values, s.Value)
					}
					b.AddSecrets(values)
					b.Tap = func(l string) { _, _ = fw.Write([]byte("l" + l)) }
					_, _ = io.WriteString(b, text)
				} else {
					for l := range strings.Lines(text) {
						_, _ = fw.Write([]byte("l" + strings.TrimSuffix(l, "\n")))
					}
				}
				_, _ = fw.Write([]byte("ax"))
			})
			req := buildRequest(func(_ context.Context, r io.Reader) (string, error) { _, err := io.Copy(io.Discard, r); return "", err })
			req.Config = &build.ConfigStep{Path: "serverdock.toml", Use: func(_ []byte, _ bool, q *build.Request) error {
				q.BuildSecrets = []build.BuildSecret{{Name: "PIN", Value: "s3cr3t!"}, {Name: "KEY", Value: "first\nSECONDLINEOFKEY"}}
				return nil
			}}
			log := build.NewLogBuffer(nil)
			if _, err := c.RunBuild(context.Background(), req, log, nil); err != nil {
				t.Fatal(err)
			}
			text, _ := log.Text()
			if strings.Contains(text, "s3cr3t") || strings.Contains(text, "SECONDLINE") || !strings.Contains(text, "is not kept") {
				t.Fatalf("%q", text)
			}
		})
	}
}

// Each stage counts once: a builder cannot make the panel write without end.
func TestStagesCountOnce(t *testing.T) {
	c := rawBuilder(t, func(_ build.RemoteArgs, fw *agentops.FrameWriter) {
		for range 2000 {
			_, _ = fw.Write([]byte("sbuild"))
		}
		_, _ = fw.Write([]byte("sload"))
		_, _ = fw.Write([]byte("ax"))
	})
	var stages []string
	_, err := c.RunBuild(context.Background(), buildRequest(func(_ context.Context, r io.Reader) (string, error) { _, err := io.Copy(io.Discard, r); return "", err }),
		build.NewLogBuffer(nil), func(s string) { stages = append(stages, s) })
	if err != nil || !slices.Equal(stages, []string{"build", "load"}) {
		t.Fatalf("%v %v", stages, err)
	}
}

// failingBuilder prints a secret and fails with the end of its log, as the real one does.
type failingBuilder struct{ agentops.BuildKit }

func (failingBuilder) Run(_ context.Context, _ build.Request, log *build.LogBuffer, onStage func(string)) (build.Result, error) {
	onStage(build.StageBuild)
	_, _ = io.WriteString(log, "#9 0.1 the pin is hunter2\n")
	return build.Result{}, &build.Failure{Code: build.CodeBuild, Msg: "failed: " + strings.Join(log.Tail(3), " / ")}
}

// build_run itself, frame by frame: a secret that cannot be blanked is in no frame, not even in
// the failure's text, and no sign of life follows the end of the data, which would spoil the
// answer after it.
func TestBuildRunKeepsItsSecretAndItsEnd(t *testing.T) {
	data := t.TempDir()
	if err := agentops.WriteBuilder(data, agentops.BuilderLimits{MemoryMB: 512, CPUsMilli: 500, CacheMB: 1024}); err != nil {
		t.Fatal(err)
	}
	docker := dockerapi.New(filepath.Join(t.TempDir(), "no.sock"))
	t.Cleanup(docker.Close)
	deps := agentops.Deps{Docker: docker, Instance: vcInstance, CheckCreate: policy.CheckCreateAgent, Log: slog.New(slog.DiscardHandler),
		Remote: true, PulledFile: filepath.Join(t.TempDir(), "pulled.json"), Data: data, Builder: failingBuilder{}}
	agentops.SetBuildAlive(&deps, time.Millisecond)
	agentops.SetBuildEnded(&deps, func() { time.Sleep(10 * time.Millisecond) }) // room for a late heartbeat
	ops, err := agentops.Handlers(deps)
	if err != nil {
		t.Fatal(err)
	}
	s, _ := buildSession(t, ops)
	req := buildRequest(noImage)
	req.BuildSecrets = []build.BuildSecret{{Name: "PIN", Value: "hunter2"}}
	// Every part of a request has to pass the agent's strict reading of it.
	req.Preview = &build.Preview{Project: 7, Ref: "refs/heads/main"}
	args, err := build.Remote(req)
	if err != nil {
		t.Fatal(err)
	}
	for i := range 3 {
		var frames strings.Builder
		var ended, refused error
		err := s.CallData(context.Background(), agent.OpBuildRun, args, func(br *bufio.Reader, result func() (json.RawMessage, error)) error {
			if first, _ := br.Peek(1); string(first) == "{" {
				_, err := result()
				return err
			}
			fr := agentops.NewFrameReader(br)
			_, ended = io.Copy(&frames, fr)
			_, refused = result()
			return nil
		})
		var oe *agent.OpError
		if err != nil || !errors.Is(ended, agentops.ErrFrameAborted) || !errors.As(refused, &oe) || oe.Msg != "the build failed" {
			t.Fatalf("build %d: %v, data %v, answer %v", i, err, ended, refused)
		}
		if got := frames.String(); strings.Contains(got, "hunter2") || !strings.Contains(got, "is not kept") || !strings.Contains(got, `x{"code":"build_failed"`) {
			t.Fatalf("frames: %q", got)
		}
	}
}

func noImage(context.Context, io.Reader) (string, error) { return "", errors.New("unused") }

// trimming is a builder that goes on after the archive, as one that trims its cache does.
type trimming struct {
	agentops.BuildKit
	delivered chan struct{}
	trim      func() // runs after the panel has the image
}

func (b trimming) Run(ctx context.Context, req build.Request, _ *build.LogBuffer, _ func(string)) (build.Result, error) {
	if _, err := req.Sink(ctx, strings.NewReader("the image")); err != nil {
		return build.Result{}, err
	}
	select {
	case <-b.delivered:
	case <-time.After(5 * time.Second):
		return build.Result{}, &build.Failure{Code: build.CodeBuild, Msg: "the panel waited for the builder to finish"}
	}
	b.trim()
	return build.Result{}, nil
}

func (b trimming) Remove(context.Context) error { b.delivered <- struct{}{}; return nil }
func (b trimming) ReadRepoFile(context.Context, build.Request, string, *build.LogBuffer) ([]byte, bool, error) {
	return nil, false, nil
}

// The image is delivered when it is whole, whatever the builder still does: a long trim does
// not fail the build, losing the builder then does not either (before the delivery ended
// neither), `builder off` meanwhile removes what it left, and a builder that never ends is
// cut off, whether it is silent or only shows signs of life.
func TestABuildersTidyingDoesNotCostTheBuild(t *testing.T) {
	for name, c := range map[string]struct{ lose, early, off, silent, alive bool }{"a trim": {}, "the builder is lost in it": {lose: true}, "turned off in it": {off: true},
		"the builder is lost before the delivery ended": {early: true}, "silent for ever after it": {silent: true}, "signs of life for ever after it": {alive: true}} {
		t.Run(name, func(t *testing.T) {
			data := t.TempDir()
			if err := agentops.WriteBuilder(data, agentops.BuilderLimits{MemoryMB: 512, CPUsMilli: 500, CacheMB: 1024}); err != nil {
				t.Fatal(err)
			}
			docker := dockerapi.New(filepath.Join(t.TempDir(), "no.sock"))
			t.Cleanup(docker.Close)
			kit := trimming{delivered: make(chan struct{}, 1), trim: func() {}}
			var cut func()
			if c.lose {
				kit.trim = func() { cut(); time.Sleep(50 * time.Millisecond) }
			}
			removed := make(chan struct{}, 1)
			if c.off {
				kit.trim = func() {
					if err := agentops.DropBuilder(data); err != nil {
						t.Error(err)
					}
				}
			}
			release := make(chan struct{})
			if c.silent || c.alive {
				kit.trim = func() { <-release }
			}
			var builder agentops.BuildKit = kit
			if c.off {
				builder = removing{kit, removed}
			}
			deps := agentops.Deps{Docker: docker, Instance: vcInstance, CheckCreate: policy.CheckCreateAgent, Log: slog.New(slog.DiscardHandler),
				Remote: true, PulledFile: filepath.Join(t.TempDir(), "pulled.json"), Data: data, Builder: builder}
			if c.alive {
				agentops.SetBuildAlive(&deps, time.Millisecond)
			}
			ops, err := agentops.Handlers(deps)
			if err != nil {
				t.Fatal(err)
			}
			s, closeIt := buildSession(t, ops)
			cut = closeIt
			t.Cleanup(func() { close(release) })
			client := agentops.NewClient(s)
			if c.silent || c.alive {
				agentops.SetBuildIdle(client, 200*time.Millisecond)
			}
			ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
			defer cancel()
			var got []byte
			res, err := client.RunBuild(ctx, buildRequest(func(ctx context.Context, r io.Reader) (string, error) {
				var err error
				got, err = io.ReadAll(r)
				if c.early {
					cut()
					time.Sleep(100 * time.Millisecond) // the panel sees the loss
					if err := ctx.Err(); err != nil {
						return "", err
					}
				}
				kit.delivered <- struct{}{}
				return "sha256:x", err
			}), build.NewLogBuffer(nil), nil)
			if err != nil || res.ImageID != "sha256:x" || string(got) != "the image" {
				t.Fatalf("%+v %q %v", res, got, err)
			}
			if c.off {
				select {
				case <-removed:
				case <-time.After(time.Second):
					t.Error("what the builder left was not removed")
				}
			}
		})
	}
}

type removing struct {
	trimming
	removed chan struct{}
}

func (r removing) Remove(context.Context) error { r.removed <- struct{}{}; return nil }

// noImages is a Docker that takes whatever it is given and holds no image.
type noImages struct{ build.LoadDocker }

func (noImages) ImageInspect(context.Context, string) (dockerapi.ImageInfo, error) {
	return dockerapi.ImageInfo{}, dockerapi.ErrNotFound
}

func (noImages) ImageLoad(_ context.Context, r io.Reader) (dockerapi.LoadedImage, error) {
	_, err := io.Copy(io.Discard, r)
	return dockerapi.LoadedImage{}, err
}

func (noImages) ImageUntag(context.Context, string) error { return nil }

func (noImages) ImageStore(context.Context) (dockerapi.ImageStore, error) {
	return dockerapi.ImageStore{Root: "/"}, nil
}

// The check of the archive on its way here can quote the builder's bytes: with a build
// secret that cannot be blanked, its words are not kept either.
func TestARefusedArchiveWithAnUnblankableSecretIsNotQuoted(t *testing.T) {
	c := rawBuilder(t, func(a build.RemoteArgs, fw *agentops.FrameWriter) {
		if a.Read != "" {
			_, _ = fw.Write([]byte("fversion = 1\n"))
			return
		}
		_, _ = fw.Write([]byte("anot an image archive"))
		_, _ = fw.Write([]byte("ax"))
	})
	var refused error
	req := buildRequest(func(ctx context.Context, r io.Reader) (string, error) {
		_, refused = build.Load(ctx, noImages{}, r, build.LoadOptions{Ref: "serverdock.invalid/s7:b3",
			Free: func(string) (uint64, uint64, error) { return 1 << 40, 1 << 40, nil }})
		return "", refused
	})
	req.Config = &build.ConfigStep{Path: "serverdock.toml", Use: func(_ []byte, _ bool, q *build.Request) error {
		q.BuildSecrets = []build.BuildSecret{{Name: "KEY", Value: "first\nSECONDLINEOFKEY"}}
		return nil
	}}
	log := build.NewLogBuffer(nil)
	_, err := c.RunBuild(context.Background(), req, log, nil)
	var f *build.Failure
	if !build.Refused(refused) || !log.Withheld() || !errors.As(err, &f) || f.Code != build.CodeLoad || !strings.Contains(f.Msg, "is not kept") {
		t.Fatalf("%v %v %v", refused, log.Withheld(), err)
	}
}
