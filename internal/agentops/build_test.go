package agentops_test

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net"
	"os"
	"path/filepath"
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
			return agentops.NewClient(s), func() { _ = a.Close() }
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
