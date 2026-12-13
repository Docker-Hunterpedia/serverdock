package main

import (
	"context"
	"io"
	"log/slog"
	"testing"
	"time"
)

func TestRunLocalAgentWithoutProxy(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	started := make(chan struct{})
	done := make(chan error, 1)
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	go func() {
		done <- runLocalAgent(ctx, localAgentOptions{DataDir: t.TempDir()}, log, func() { close(started) })
	}()
	select {
	case <-started:
	case <-time.After(2 * time.Second):
		t.Fatal("not started")
	}
	cancel()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
}

func TestRunLocalAgentBadProxyConfig(t *testing.T) {
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	err := runLocalAgent(context.Background(), localAgentOptions{DataDir: t.TempDir(), Listen: "bad", Upstream: "127.0.0.1:1", Proxy: true}, log, nil)
	if err == nil {
		t.Fatal("expected error")
	}
}
