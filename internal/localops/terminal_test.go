package localops

import (
	"bufio"
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net"
	"sync"
	"testing"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/agent"
	"github.com/Docker-Hunterpedia/serverdock/internal/agentops"
	"github.com/Docker-Hunterpedia/serverdock/internal/hub"
)

// quietShell prints nothing and ends only when it is closed.
type quietShell struct {
	once   sync.Once
	closed chan struct{}
}

func (s *quietShell) Read([]byte) (int, error)    { <-s.closed; return 0, io.EOF }
func (s *quietShell) Write(p []byte) (int, error) { return len(p), nil }
func (s *quietShell) Close() error                { s.once.Do(func() { close(s.closed) }); return nil }

type quietTTY struct{ shell *quietShell }

func (quietTTY) ExecCreateTTY(context.Context, string, []string, []string) (string, error) {
	return testContainer, nil
}
func (q quietTTY) ExecAttachTTY(context.Context, string) (io.ReadWriteCloser, error) {
	return q.shell, nil
}
func (quietTTY) ExecResize(context.Context, string, int, int) error { return nil }

type silentLogs struct{}

func (silentLogs) Logs(context.Context, string, int, io.Writer) error { return nil }

// The op is cancelled while its stream is up and the program prints nothing (the op's time
// is over): the connection to the shell is closed, so the handler does not wait for output.
func TestExecTTYCancelledWithAQuietShell(t *testing.T) {
	shell := &quietShell{closed: make(chan struct{})}
	handler := Handlers(Deps{Docker: newFake(), TTY: quietTTY{shell}, Instance: "me"})[agent.OpExecTTY]
	cancels := make(chan context.CancelFunc, 1)
	ops := map[string]agent.Handler{agent.OpExecTTY: func(ctx context.Context, raw json.RawMessage, o *agent.Out) (any, error) {
		ctx, cancel := context.WithCancel(ctx)
		cancels <- cancel
		return handler(ctx, raw, o)
	}}

	ctx, stop := context.WithTimeout(context.Background(), 30*time.Second)
	quiet := slog.New(slog.DiscardHandler)
	h := hub.New(ctx, quiet)
	a, b := net.Pipe()
	var wg sync.WaitGroup
	wg.Go(func() { _ = h.Attach(ctx, hub.LocalID, a, 0) })
	wg.Go(func() {
		_ = agent.Serve(ctx, b, agent.Config{Logs: silentLogs{}, Mode: agent.ModeLocal, Ops: ops}, 0, quiet)
	})
	defer func() { stop(); wg.Wait() }()
	s, ok := h.Get(hub.LocalID)
	for ; !ok && ctx.Err() == nil; s, ok = h.Get(hub.LocalID) {
		time.Sleep(5 * time.Millisecond)
	}
	if !ok {
		t.Fatal("no agent")
	}
	<-s.HelloDone()

	err := s.CallDuplex(ctx, agent.OpExecTTY, agentops.ExecTTYArgs{Container: testContainer, Service: 7, ID: testMarker},
		func(w io.Writer, r *bufio.Reader, _ func() (json.RawMessage, error)) error {
			typ, _, err := agentops.ReadTTYFrame(r, make([]byte, agentops.TTYMaxPayload))
			if err != nil || typ != agentops.TTYStarted {
				return err
			}
			(<-cancels)()
			select {
			case <-shell.closed:
			case <-time.After(5 * time.Second):
				t.Error("the shell's connection is still open")
				_ = shell.Close()
			}
			return io.EOF // the caller has seen what it came for
		})
	if err == nil {
		t.Error("no error")
	}
}
