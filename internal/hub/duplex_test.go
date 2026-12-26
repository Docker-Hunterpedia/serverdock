package hub

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/agent"
	"github.com/hashicorp/yamux"
)

// localWith is the local session of a real agent that serves ops.
func localWith(t *testing.T, ops map[string]agent.Handler) *Session {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	h := New(ctx, quiet)
	a, b := net.Pipe()
	var wg sync.WaitGroup
	wg.Go(func() { _ = h.Attach(ctx, LocalID, a, 0) })
	wg.Go(func() {
		_ = agent.Serve(ctx, b, agent.Config{Logs: newFakeLogs(), Mode: agent.ModeLocal, Ops: ops}, 0, quiet)
	})
	t.Cleanup(func() { cancel(); wg.Wait() })
	s := waitSession(t, h, LocalID, 0)
	<-s.HelloDone()
	return s
}

// A duplex op (plan 0047): both ends write while the other one reads, and the result follows.
func TestCallDuplex(t *testing.T) {
	ended := make(chan error, 8)
	s := localWith(t, map[string]agent.Handler{agent.OpExecTTY: func(ctx context.Context, _ json.RawMessage, o *agent.Out) (any, error) {
		r, w, release, err := o.Duplex(ctx)
		if err != nil {
			return nil, err
		}
		defer release()
		br := bufio.NewReader(r)
		for n := 0; ; n++ {
			line, err := br.ReadString('\n')
			if err != nil {
				<-ctx.Done() // a stream that is gone also cancels the handler's context
				ended <- ctx.Err()
				return nil, &agent.OpError{Code: agent.CodeConflict, Msg: "gone"}
			}
			if line == "end\n" {
				return map[string]int{"lines": n}, nil
			}
			if _, err := io.WriteString(w, strings.ToUpper(line)); err != nil {
				return nil, err
			}
		}
	}})

	var got json.RawMessage
	err := s.CallDuplex(context.Background(), agent.OpExecTTY, struct{}{}, func(w io.Writer, r *bufio.Reader, result func() (json.RawMessage, error)) error {
		for _, say := range []string{"one\n", "two\n"} {
			if _, err := io.WriteString(w, say); err != nil {
				return err
			}
			if back, err := r.ReadString('\n'); err != nil || back != strings.ToUpper(say) {
				t.Errorf("echo %q %v", back, err)
			}
		}
		if _, err := io.WriteString(w, "end\n"); err != nil {
			return err
		}
		var err error
		got, err = result()
		return err
	})
	if err != nil || string(got) != `{"lines":2}` {
		t.Fatalf("%s %v", got, err)
	}

	// The hub's side gives up: the handler's context ends.
	gone := errors.New("the browser left")
	err = s.CallDuplex(context.Background(), agent.OpExecTTY, struct{}{}, func(io.Writer, *bufio.Reader, func() (json.RawMessage, error)) error {
		return gone
	})
	if !errors.Is(err, gone) {
		t.Fatalf("%v", err)
	}
	waitEnded := func() {
		t.Helper()
		select {
		case <-ended:
		case <-time.After(10 * time.Second):
			t.Fatal("the handler was not ended")
		}
	}
	waitEnded()

	// The caller's context wakes a read that waits.
	ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancel()
	err = s.CallDuplex(ctx, agent.OpExecTTY, struct{}{}, func(_ io.Writer, r *bufio.Reader, _ func() (json.RawMessage, error)) error {
		_, err := r.ReadString('\n')
		return err
	})
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("%v", err)
	}
	waitEnded()

	// Neither a plain call nor a duplex call of another kind of op is made.
	if _, err := s.Call(context.Background(), agent.OpExecTTY, struct{}{}, nil); err == nil {
		t.Error("exec_tty was called without its data")
	}
	if err := s.CallDuplex(context.Background(), agent.OpDBReady, struct{}{}, func(io.Writer, *bufio.Reader, func() (json.RawMessage, error)) error { return nil }); !errors.Is(err, ErrUnknownOp) {
		t.Errorf("%v", err)
	}
}

// An agent without logs/1 is never sent the fields of a past time.
func TestLogsWindowNeedsTheCapability(t *testing.T) {
	f := newFakeAgent(t, "web2", func(_ *fakeAgent, line []byte, st *yamux.Stream) { helloOK(line, st) })
	n := len(f.requests())
	win := agent.LogWindow{Until: 1000}
	// Before the agent has said what it can do, it is not called too old (systems L3).
	if _, err := f.s.LogsWindow(context.Background(), "c1", 5, win); !errors.Is(err, ErrAgentConnecting) {
		t.Fatalf("%v", err)
	}
	f.s.MarkSynced()
	if _, err := f.s.LogsWindow(context.Background(), "c1", 5, win); !errors.Is(err, ErrNoPastLogs) {
		t.Fatalf("%v", err)
	}
	if len(f.requests()) != n {
		t.Fatal("a request reached an agent without the capability")
	}
	f.s.SetFacts(Facts{Caps: []string{agent.CapLogs}})
	rc, err := f.s.LogsWindow(context.Background(), "c1", 5, win)
	if err != nil {
		t.Fatal(err)
	}
	defer rc.Close()
	deadline := time.Now().Add(5 * time.Second)
	for len(f.requests()) == n && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	if got := f.requests(); len(got) != n+1 || !strings.Contains(string(got[n]), `"follow":false,"until":1000}`) {
		t.Fatalf("requests %q", got[n:])
	}
}

// A write that hangs, because the agent answered and reads no more, is woken by the result
// (systems L1). Without that it would hang for agent.DataWriteTimeout.
func TestCallDuplexResultWakesAWrite(t *testing.T) {
	answer := make(chan struct{})
	over := make(chan struct{})
	defer close(over)
	f := newFakeAgent(t, LocalID, func(_ *fakeAgent, line []byte, st *yamux.Stream) {
		if strings.Contains(string(line), agent.OpHello) {
			io.WriteString(st, okLine(`{"v":1,"agent":"1.0"}`))
			return
		}
		<-answer
		io.WriteString(st, okLine(`{}`))
		<-over
	})
	wrote := make(chan error, 1)
	err := f.s.CallDuplex(context.Background(), agent.OpExecTTY, struct{}{}, func(w io.Writer, _ *bufio.Reader, result func() (json.RawMessage, error)) error {
		go func() {
			p := make([]byte, 64<<10)
			for {
				if _, err := w.Write(p); err != nil {
					wrote <- err
					return
				}
			}
		}()
		time.Sleep(300 * time.Millisecond) // the window is full by now
		close(answer)
		if _, err := result(); err != nil {
			return err
		}
		select {
		case <-wrote:
		case <-time.After(10 * time.Second):
			return errors.New("the write still hangs")
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}
