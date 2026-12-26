package hub

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"sync/atomic"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/agent"
)

// ErrAgentProtocol marks an op that failed because the agent broke the v1
// protocol (an over-long or malformed line, a second or missing result, too
// many lines or bytes). The stream is closed and the op fails.
var ErrAgentProtocol = errors.New("agent_protocol")

func protoErr(format string, a ...any) error {
	return fmt.Errorf("%w: %s", ErrAgentProtocol, fmt.Sprintf(format, a...))
}

// postResultWait is how long the hub waits for the stream to end after the
// result line; a byte that arrives first is a violation.
const postResultWait = 2 * time.Second

// Call runs a v1 op: one request line, then progress and event lines to onLine
// (may be nil; each line's payload is raw, untrusted JSON), then the result.
// It returns the result payload, or an *agent.OpError for a failed result, or
// an error wrapping ErrAgentProtocol if the agent broke the protocol.
//
// The op must be in the op table and, on a remote session, RemoteOK (checked by
// open, independent of the negotiated version). A v1 op other than `hello`
// needs a session that negotiated v1.
func (s *Session) Call(ctx context.Context, op string, args any, onLine func(agent.Line)) (json.RawMessage, error) {
	if op == agent.OpHello {
		return nil, errors.New("hub: hello is run once by the session itself")
	}
	return s.call(ctx, op, args, onLine, false, nil, nil, nil)
}

// DataFunc reads the raw data an op sends before its result line, from data, exactly up to its
// end, and then takes the result. It calls result once: the payload, or why the op failed.
type DataFunc = func(data *bufio.Reader, result func() (json.RawMessage, error)) error

// CallData runs a data op (OpSpec.Data). Nothing the data says counts before result answered
// without an error. When read returns early with an error the stream is closed, which ends the
// op on the agent.
func (s *Session) CallData(ctx context.Context, op string, args any, read DataFunc) error {
	if spec, ok := s.specFor(op); !ok || !spec.Data || read == nil {
		return ErrUnknownOp
	}
	_, err := s.call(ctx, op, args, nil, false, read, nil, nil)
	return err
}

// InputFunc writes an input op's data to w. An error ends the op; the function marks the data
// as incomplete itself (agentops.FrameWriter.Abort) or leaves the end unsent.
type InputFunc = func(w io.Writer) error

// CallInput runs an input op (OpSpec.Input): write sends the data after the request line, and
// the result follows. A result that arrives early (a refusal) makes write's next write fail.
func (s *Session) CallInput(ctx context.Context, op string, args any, write InputFunc) (json.RawMessage, error) {
	if spec, ok := s.specFor(op); !ok || !spec.Input || write == nil {
		return nil, ErrUnknownOp
	}
	return s.call(ctx, op, args, nil, false, nil, write, nil)
}

// DuplexFunc runs a duplex op's two directions: w is what the agent reads after the request
// line, r is what it sends before its result line, which result reads; it is called once, at
// the end of r's data. Writes must come from one goroutine at a time, and the function
// returns only after its own goroutines are done with w and r.
type DuplexFunc = func(w io.Writer, r *bufio.Reader, result func() (json.RawMessage, error)) error

// CallDuplex runs a duplex op (OpSpec.Duplex, plan 0047). run must call result before it
// returns without an error; when it returns early with an error the stream is closed, which
// ends the op on the agent. ctx or the op's timeout ends a read that hangs.
func (s *Session) CallDuplex(ctx context.Context, op string, args any, run DuplexFunc) error {
	if spec, ok := s.specFor(op); !ok || !spec.Duplex || run == nil {
		return ErrUnknownOp
	}
	_, err := s.call(ctx, op, args, nil, false, nil, nil, run)
	return err
}

// ErrOpTimeout is returned when an op ran past its own timeout (as opposed to
// the caller's context ending).
var ErrOpTimeout = errors.New("hub: the operation timed out")

func (s *Session) call(ctx context.Context, op string, args any, onLine func(agent.Line), quiet bool, read DataFunc, write InputFunc, duplex DuplexFunc) (json.RawMessage, error) {
	spec, ok := s.specFor(op)
	if !ok {
		return nil, ErrUnknownOp
	}
	if op == agent.OpLogs {
		return nil, errors.New("hub: logs is a v0 stream op (use Logs)")
	}
	if op != agent.OpHello {
		// A call right after attach waits for the handshake instead of
		// seeing a not-yet-negotiated v0.
		if err := s.waitHello(ctx); err != nil {
			return nil, err
		}
	}
	version := 1 // hello is frozen at v:1
	if op != agent.OpHello {
		version = s.Version()
	}
	if op != agent.OpHello && version < 1 {
		// open would let a RemoteOK v1 op through; the version gate is separate.
		if !spec.RemoteOK && (!spec.EnrolledOK || s.cred.serial == "") && s.ID != LocalID {
			return nil, ErrLocalOnly
		}
		return nil, ErrNeedsV1
	}
	req, err := agent.MarshalRequest(op, args, version)
	if err != nil {
		return nil, err
	}
	st, err := s.openStream(op, op != agent.OpHello)
	if err != nil {
		return nil, err
	}
	defer st.Close()
	if spec.Data && read == nil { // after openStream: what may not be called at all says that first
		return nil, errors.New("hub: this op sends data: use CallData")
	}
	if spec.Input && write == nil {
		return nil, errors.New("hub: this op takes data: use CallInput")
	}
	if spec.Duplex && duplex == nil {
		return nil, errors.New("hub: this op runs both ways: use CallDuplex")
	}
	if spec.Timeout > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeoutCause(ctx, spec.Timeout, ErrOpTimeout)
		defer cancel()
	}
	// Closing a yamux stream locally does not wake a blocked Read, so the
	// watcher also expires the read deadline.
	st.setStop(context.AfterFunc(ctx, func() {
		_ = st.SetReadDeadline(time.Unix(1, 0))
		st.shut()
	}))
	_ = st.SetWriteDeadline(time.Now().Add(agent.WriteTimeout))
	if _, err := st.Write(req); err != nil {
		return nil, ctxOr(ctx, err)
	}
	br := bufio.NewReaderSize(st, 4096)
	var raw json.RawMessage
	switch {
	case duplex != nil:
		var answered bool
		w := &inputWriter{st: st, ctx: ctx}
		err = duplex(w, br, func() (json.RawMessage, error) {
			answered = true
			raw, err := s.readResult(ctx, st, br, spec, nil)
			w.answered.Store(true)
			_ = st.SetWriteDeadline(time.Unix(1, 0)) // wakes a write that hangs
			return raw, err
		})
		if err == nil && !answered {
			err = protoErr("the data was not followed to its result")
		}
	case write != nil:
		raw, err = s.sendInput(ctx, st, br, spec, write)
	case read == nil:
		raw, err = s.readResult(ctx, st, br, spec, onLine)
	default:
		var answered bool
		err = read(br, func() (json.RawMessage, error) {
			answered = true
			return s.readResult(ctx, st, br, spec, onLine)
		})
		if err == nil && !answered {
			err = protoErr("the data was not followed to its result")
		}
	}
	if err != nil {
		if ctx.Err() != nil {
			return nil, context.Cause(ctx)
		}
		if errors.Is(err, ErrAgentProtocol) && !quiet && s.protoLogs.Take(op) {
			s.log.Warn("agent broke the op protocol; op failed", "agent", s.ID, "op", op, "err", err)
		}
		return nil, err
	}
	return raw, nil
}

// sendInput sends an input op's data while it listens for the result, which ends the sending.
func (s *Session) sendInput(ctx context.Context, st *stream, br *bufio.Reader, spec agent.OpSpec, write InputFunc) (json.RawMessage, error) {
	w := &inputWriter{st: st, ctx: ctx, ended: make(chan struct{})}
	var raw json.RawMessage
	var rerr error
	done := make(chan struct{})
	go func() {
		defer close(done)
		raw, rerr = s.readResult(ctx, st, br, spec, nil)
		w.answered.Store(true)
		close(w.ended)
		_ = st.SetWriteDeadline(time.Unix(1, 0)) // wakes a write that hangs
	}()
	werr := write(w)
	if werr != nil && w.answered.Load() {
		werr = nil // the result says why
	}
	if werr != nil {
		st.shut() // the agent sees the end of the data missing
	}
	<-done
	var oe *agent.OpError
	switch {
	case errors.As(rerr, &oe): // the agent's own reason says more
		return nil, rerr
	case werr != nil:
		return nil, werr
	}
	return raw, rerr
}

type inputWriter struct {
	st       *stream
	ctx      context.Context
	answered atomic.Bool
	ended    chan struct{} // closed once the agent has answered
}

// Answered is closed once the agent has answered: a sender that waits on a slow source can
// stop waiting (plan 0045).
func (w *inputWriter) Answered() <-chan struct{} { return w.ended }

func (w *inputWriter) Write(p []byte) (int, error) {
	_ = w.st.SetWriteDeadline(time.Now().Add(agent.DataWriteTimeout))
	if w.answered.Load() || w.ctx.Err() != nil { // checked after the deadline was set, so the watch is never undone
		_ = w.st.SetWriteDeadline(time.Now().Add(time.Second))
	}
	return w.st.Write(p)
}

func ctxOr(ctx context.Context, err error) error {
	if ctx.Err() != nil {
		return context.Cause(ctx)
	}
	return err
}

func (s *Session) readResult(ctx context.Context, st *stream, br *bufio.Reader, spec agent.OpSpec, onLine func(agent.Line)) (json.RawMessage, error) {
	limit := spec.MaxLineBytes()
	var total, progress int
	for {
		line, err := agent.ReadLine(br, limit)
		switch {
		case errors.Is(err, agent.ErrLineTooLong):
			return nil, protoErr("line over %d bytes", limit)
		case errors.Is(err, io.ErrUnexpectedEOF), errors.Is(err, io.EOF):
			return nil, protoErr("stream ended without a result")
		case err != nil:
			return nil, err
		}
		l, err := agent.ParseAgentLine(line, spec)
		if err != nil {
			return nil, protoErr("%v", err)
		}
		if l.T != agent.LineEvent { // events are unbounded by design (one op, bounded by its context)
			if total += len(line) + 1; total > agent.MaxOpBytes {
				return nil, protoErr("more than %d bytes", agent.MaxOpBytes)
			}
		}
		switch l.T {
		case agent.LineProgress:
			if progress++; progress > spec.MaxProgressLines {
				return nil, protoErr("more than %d progress lines", spec.MaxProgressLines)
			}
			if onLine != nil {
				onLine(l)
			}
		case agent.LineEvent:
			if onLine != nil {
				onLine(l)
			}
		case agent.LineResult:
			// Nothing may follow the result: the stream must end.
			// A cancel that fires meanwhile has expired the deadline already:
			// never push it back out (set, then re-check and re-expire).
			_ = st.SetReadDeadline(time.Now().Add(postResultWait))
			if ctx.Err() != nil {
				_ = st.SetReadDeadline(time.Unix(1, 0))
			}
			if _, err := br.ReadByte(); err == nil {
				return nil, protoErr("data after the result")
			}
			if !*l.OK {
				return nil, l.Err
			}
			return l.R, nil
		}
	}
}
