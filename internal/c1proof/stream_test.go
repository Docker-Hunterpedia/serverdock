//go:build c1proof && linux

package c1proof

import (
	"bufio"
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net"
	"testing"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/agent"
	"github.com/Docker-Hunterpedia/serverdock/internal/agentops"
	"github.com/Docker-Hunterpedia/serverdock/internal/hub"
)

// TestDataStreamAndABusyPanel: a data op whose agent ends its stream while the panel still has
// something to read is reset by yamux after StreamCloseTimeout (10 s), and the panel loses what
// it had not read, the result line included. It needs no Docker.
func TestDataStreamAndABusyPanel(t *testing.T) {
	for _, c := range []struct {
		name string
		wait bool // the agent keeps the stream until the panel closes it
	}{{"the agent closes at once", false}, {"the agent waits for the panel", true}} {
		t.Run(c.name, func(t *testing.T) {
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			quiet := slog.New(slog.DiscardHandler)
			h := hub.New(ctx, quiet)
			a, b := net.Pipe()
			op := func(ctx context.Context, _ json.RawMessage, out *agent.Out) (any, error) {
				w, release, err := out.Data(ctx)
				if err != nil {
					return nil, err
				}
				defer release()
				fw := agentops.NewFrameWriter(w)
				if _, err := fw.Write(make([]byte, 100<<10)); err != nil {
					return nil, err
				}
				if err := fw.Close(); err != nil {
					return nil, err
				}
				if !c.wait {
					return agentops.Empty{}, nil
				}
				return agent.WithAfter{Value: agentops.Empty{}, After: func() { <-ctx.Done() }}, nil
			}
			ended := make(chan struct{}, 2)
			go func() { _ = h.Attach(ctx, hub.LocalID, a, 0); ended <- struct{}{} }()
			go func() {
				_ = agent.Serve(ctx, b, agent.Config{Version: "1.0.0", Mode: agent.ModeLocal, Ops: map[string]agent.Handler{agent.OpBuildRun: op}}, 0, quiet)
				ended <- struct{}{}
			}()
			defer func() { cancel(); <-ended; <-ended }()
			var s *hub.Session
			for ok := false; !ok; time.Sleep(10 * time.Millisecond) {
				s, ok = h.Get(hub.LocalID)
			}
			err := s.CallData(ctx, agent.OpBuildRun, struct{}{}, func(br *bufio.Reader, result func() (json.RawMessage, error)) error {
				time.Sleep(12 * time.Second) // the other side of the pipe is busy
				if _, err := io.Copy(io.Discard, agentops.NewFrameReader(br)); err != nil {
					return err
				}
				_, err := result()
				return err
			})
			t.Logf("the panel got: %v", err)
			if c.wait != (err == nil) {
				t.Errorf("agent waits %v: error %v", c.wait, err)
			}
		})
	}
}
