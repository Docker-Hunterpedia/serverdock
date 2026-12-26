package agent

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"strconv"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/hashicorp/yamux"
)

const (
	// WriteTimeout bounds every write to a stream.
	WriteTimeout  = 10 * time.Second
	opReadTimeout = 10 * time.Second
	// DefaultKeepAlive is the yamux keepalive interval.
	DefaultKeepAlive = 30 * time.Second
)

// Variables so that a test can shorten them: how long YamuxConfig keeps a half-closed stream,
// and the write limit of the result line of an op without raw data.
var (
	closeTimeout  = 10 * time.Second
	resultTimeout = WriteTimeout
)

// MaxAgentStreams bounds the log streams one agent serves at once; a stream
// opened beyond it is closed immediately.
const MaxAgentStreams = 32

// YamuxConfig is the session config both ends use: a small accept backlog and
// bounded open/close timeouts so a stuck peer cannot pin streams for minutes.
//
// MaxStreamWindowSize stays at yamux's default (256 KiB): yamux rejects any
// smaller value because every stream starts with a 256 KiB window, so the plan's
// 64 KiB bound is not expressible with this library. The memory a peer can pin
// is bounded instead by the stream caps (docs/security.md).
func YamuxConfig(keepAlive time.Duration) *yamux.Config {
	cfg := yamux.DefaultConfig()
	cfg.LogOutput = io.Discard
	cfg.AcceptBacklog = 8
	cfg.StreamOpenTimeout = 10 * time.Second
	cfg.StreamCloseTimeout = closeTimeout
	cfg.EnableKeepAlive = keepAlive > 0
	if keepAlive > 0 {
		cfg.KeepAliveInterval = keepAlive
	}
	return cfg
}

// LogSource streams container logs into w until ctx is cancelled or the
// stream ends.
type LogSource interface {
	Logs(ctx context.Context, container string, tail int, w io.Writer) error
}

// FollowLogSource is a LogSource that can end the stream at the tail. An agent
// asked for follow=false needs one; without it the request is refused.
type FollowLogSource interface {
	LogsFollow(ctx context.Context, container string, tail int, follow bool, w io.Writer) error
}

// WindowLogSource is a LogSource that can read about a past time (plan 0047), never
// following. An agent that announces logs/1 has one.
type WindowLogSource interface {
	LogsWindow(ctx context.Context, container string, tail int, win LogWindow, w io.Writer) error
}

// Mode says which ops a serving agent builds its handler table from.
type Mode int

const (
	// ModeRemote (the zero value, so forgetting it fails safe) serves only
	// RemoteOK ops: `serverdock agent`.
	ModeRemote Mode = iota
	// ModeLocal also serves local-only ops: the in-process local agent.
	ModeLocal
	// ModeEnrolled serves RemoteOK ops and EnrolledOK ops: `serverdock agent` with an
	// enrolled identity (plan 0031 D2). It never serves local-only ops.
	ModeEnrolled
)

// Handler runs one v1 op. It reports progress or events through out and
// returns the result value (marshalled into the result line) or an error; an
// *OpError keeps its code, anything else becomes code "docker" with a generic
// message (internal errors are not sent to the hub).
type Handler func(ctx context.Context, args json.RawMessage, out *Out) (any, error)

// Config is what an agent serves. Logs is required.
type Config struct {
	Logs LogSource
	// Version is reported by `hello` (cleaned, at most MaxAgentVersion bytes).
	Version string
	Mode    Mode
	// Ops are the handlers of the local-only v1 ops (internal/agentops). Only
	// ops in the op table are served, and a remote-mode agent serves none of
	// them (its table holds RemoteOK ops only), so passing Ops to a remote agent
	// is harmless. The built-in `hello` cannot be replaced.
	Ops map[string]Handler
	// OnHello, if set, is called after the built-in `hello` answered on an enrolled session (the
	// upgrade trial's "done"). It is never called in another mode.
	OnHello func()

	// specs and impls replace the op table and the v1 handlers; tests only.
	specs []OpSpec
	impls map[string]Handler
}

// handlerTable builds the v1 handlers this mode serves. A handler whose spec is
// not RemoteOK is left out of a remote table, and an EnrolledOK one is served
// only in ModeEnrolled or ModeLocal, so the agent process itself refuses it
// (two-sided scope; the hub refuses it first).
func (c Config) handlerTable() map[string]opEntry {
	specs := c.specs
	if specs == nil {
		specs = opSpecs
	}
	impls := c.impls
	if impls == nil {
		impls = map[string]Handler{}
		for name, h := range c.Ops {
			impls[name] = h
		}
		impls[OpHello] = c.hello
	}
	table := map[string]opEntry{}
	for _, sp := range specs {
		h, ok := impls[sp.Name]
		if !ok || sp.Name == OpLogs {
			continue
		}
		switch {
		case sp.RemoteOK, c.Mode == ModeLocal:
		case sp.EnrolledOK && c.Mode == ModeEnrolled:
		default:
			continue
		}
		table[sp.Name] = opEntry{spec: sp, h: h}
	}
	return table
}

// opEntry is what this agent process serves for one op: the single source of
// truth for both request parsing and dispatch.
type opEntry struct {
	spec OpSpec
	h    Handler
}

func (t opTable) lookup(name string) (OpSpec, bool) {
	e, ok := t[name]
	return e.spec, ok
}

type opTable map[string]opEntry

// requestLimit is the limit of a v1 request line that starts with start.
func (t opTable) requestLimit(start []byte) int {
	for name, e := range t {
		if e.spec.MaxRequest == 0 {
			continue
		}
		for v := 1; v <= ProtocolVersion; v++ {
			if bytes.HasPrefix(start, []byte(requestPrefix+strconv.Itoa(v)+`,"op":"`+name+`",`)) {
				return e.spec.MaxRequest
			}
		}
	}
	return MaxRequestLine
}

func (c Config) hello(ctx context.Context, args json.RawMessage, o *Out) (any, error) {
	r, err := c.helloResult(ctx, args, o)
	if err == nil && c.Mode == ModeEnrolled && c.OnHello != nil {
		c.OnHello()
	}
	return r, err
}

func (c Config) helloResult(_ context.Context, args json.RawMessage, _ *Out) (any, error) {
	var a HelloArgs
	if err := DecodeArgs(args, &a); err != nil {
		return nil, &OpError{Code: CodeInvalid, Msg: err.Error()}
	}
	if a.HubMaxV < 1 || a.HubMaxV > 1000 {
		return nil, &OpError{Code: CodeInvalid, Msg: "hub_max_v out of range"}
	}
	// JSON escaping can grow the version string (< becomes \u003c): shorten it
	// until the whole result fits MaxHelloResult.
	r := HelloResult{V: min(a.HubMaxV, ProtocolVersion), Agent: CleanText(c.Version, MaxAgentVersion)}
	for {
		b, err := json.Marshal(r)
		if err != nil || len(b) <= MaxHelloResult || r.Agent == "" {
			return r, err
		}
		r.Agent = cutRune(r.Agent, len(r.Agent)/2)
	}
}

// Serve runs the agent side of a connection: a yamux server that accepts
// streams from the control plane. keepAlive <= 0 disables keepalives (used for
// the in-memory local pipe). It returns when the session ends.
func Serve(ctx context.Context, conn net.Conn, cfg Config, keepAlive time.Duration, log *slog.Logger) error {
	yc := YamuxConfig(keepAlive)
	// The agent closes a stream right after its result. After raw data the hub may still have
	// all of it to read while it sends a part to a slow target, and a shorter limit would
	// reset the stream under it. The hub's end keeps YamuxConfig's own.
	yc.StreamCloseTimeout = DataWriteTimeout
	sess, err := yamux.Server(GuardPings(conn), yc)
	if err != nil {
		return fmt.Errorf("yamux server: %w", err)
	}
	defer sess.Close()
	stop := context.AfterFunc(ctx, func() { sess.Close() })
	defer stop()
	table := opTable(cfg.handlerTable())
	sem := make(chan struct{}, MaxAgentStreams)
	// Every stream's handler is joined before Serve returns: in the server's local
	// agent a handler can read the store (proxy_apply asks for the app subnet), and
	// one still running when the server closes the store would hold a connection
	// past that close (the last close could then not merge the write-ahead log).
	// Closing the session first ends every stream (and with it each handler's
	// context, through its watcher), so the handlers end soon.
	var handlers sync.WaitGroup
	defer func() { sess.Close(); handlers.Wait() }()
	for {
		st, err := sess.AcceptStream()
		if err != nil {
			if ctx.Err() != nil || errors.Is(err, io.EOF) || errors.Is(err, yamux.ErrSessionShutdown) {
				return nil
			}
			return err
		}
		select {
		case sem <- struct{}{}:
		default:
			// Over the per-session stream cap. The only peer is the hub, which
			// reads: say why in one short frame (1 s write bound, so a stuck
			// peer cannot stall the accept loop), then close.
			_ = st.SetWriteDeadline(time.Now().Add(time.Second))
			_, _ = st.Write([]byte("serverdock-agent: too many open streams\n"))
			st.Close()
			continue
		}
		handlers.Go(func() {
			defer func() { <-sem }()
			handleStream(ctx, st, cfg, table, log)
		})
	}
}

// handleStream implements the stream protocol with yamux half-close handling:
// stream.Close() from the server only sends FIN, so a reader goroutine watches
// for EOF/error and cancels the request; failed or timed-out writes cancel too.
func handleStream(ctx context.Context, st *yamux.Stream, cfg Config, table opTable, log *slog.Logger) {
	defer st.Close()
	_ = st.SetReadDeadline(time.Now().Add(opReadTimeout))
	br := bufio.NewReaderSize(st, 4096)
	// Only a line that starts as MarshalRequest writes an op with a larger limit is read past
	// MaxRequestLine, so nothing else a peer sends costs more memory than before.
	line, err := readLine(br, MaxRequestLine, table.requestLimit)
	if err != nil {
		if errors.Is(err, ErrLineTooLong) {
			// Too long for either protocol: a v1-style reply is the only
			// well-formed one, and a v0 hub ignores it.
			writeResult(st, nil, &OpError{Code: CodeInvalid, Msg: msgRequestTooLong})
		}
		return
	}
	_ = st.SetReadDeadline(time.Time{})
	cctx, cancel := context.WithCancel(ctx)
	defer cancel()
	startWatch := func() {
		go func() {
			_, _ = io.Copy(io.Discard, br) // returns on peer FIN/RST or local Close
			cancel()
		}()
	}
	if IsV1Request(line) {
		serveV1(cctx, st, br, line, table, startWatch, cancel, log)
		return
	}
	op, err := ParseOp(line)
	if err != nil {
		writeLine(st, "serverdock-agent: "+err.Error())
		return
	}
	startWatch()
	w := &deadlineWriter{st: st, cancel: cancel}
	var lerr error
	if win := op.Window(); win != (LogWindow{}) {
		wl, ok := cfg.Logs.(WindowLogSource)
		if !ok {
			writeLine(st, "serverdock-agent: a past time is not supported by this log source")
			return
		}
		lerr = wl.LogsWindow(cctx, op.Container, op.Tail, win, w)
	} else if !op.Following() {
		fl, ok := cfg.Logs.(FollowLogSource)
		if !ok {
			writeLine(st, "serverdock-agent: follow=false is not supported by this log source")
			return
		}
		lerr = fl.LogsFollow(cctx, op.Container, op.Tail, false, w)
	} else {
		lerr = cfg.Logs.Logs(cctx, op.Container, op.Tail, w)
	}
	if errors.Is(lerr, ErrRefusedUnowned) {
		writeLine(st, "serverdock-agent: refused_unowned: this container is not managed by this agent")
		return
	}
	if errors.Is(lerr, ErrLogWindowFull) {
		writeLine(st, LogWindowFullLine)
		return
	}
	if lerr != nil && cctx.Err() == nil {
		log.Warn("log stream failed", "container", op.Container, "err", lerr)
		writeLine(st, "serverdock-agent: log stream failed")
	}
}

// serveV1 answers one v1 request: strict parse, handler lookup in this mode's
// table, the op's timeout, and exactly one result line.
func serveV1(ctx context.Context, st *yamux.Stream, br *bufio.Reader, line []byte, table opTable, startWatch func(), cancel context.CancelFunc, log *slog.Logger) {
	// The table is what this process serves: a local-only op on a remote agent
	// is not in it, so it is refused exactly like an unknown op.
	req, err := parseV1Request(line, table.lookup)
	if err != nil {
		writeResult(st, nil, &OpError{Code: CodeInvalid, Msg: err.Error()})
		return
	}
	entry := table[req.Op]
	h, spec := entry.h, entry.spec
	// The result of a data op waits behind its data in the same window.
	limit := resultTimeout
	if spec.Data || spec.Duplex {
		limit = DataWriteTimeout
	}
	if !spec.Input && !spec.Duplex { // such an op's handler reads the stream itself
		startWatch()
	}
	if spec.Timeout > 0 {
		var c context.CancelFunc
		ctx, c = context.WithTimeout(ctx, spec.Timeout)
		defer c()
	}
	out := &Out{st: st, br: br, spec: spec, cancel: cancel, watch: startWatch}
	// What an input op did not read is drained after the result, so that the hub is never left
	// writing into a stream nobody reads and the result is not lost with it.
	defer func() {
		if (spec.Input || spec.Duplex) && !out.inputDone {
			_ = st.Close() // half close: the hub sees the end after the result
			_ = st.SetReadDeadline(time.Now().Add(WriteTimeout))
			_, _ = io.Copy(io.Discard, br)
		}
	}()
	res, err := h(ctx, req.Args, out)
	if err != nil {
		var oe *OpError
		if !errors.As(err, &oe) {
			log.Warn("op failed", "op", req.Op, "err", err)
			oe = &OpError{Code: CodeDocker, Msg: "operation failed"}
		}
		writeResultWithin(st, nil, oe, limit)
		return
	}
	after := func() {}
	if w, ok := res.(WithAfter); ok {
		res, after = w.Value, w.After
	}
	b, err := json.Marshal(res)
	if err != nil || len(b) > spec.maxResult() {
		log.Warn("op result unusable", "op", req.Op, "size", len(b))
		writeResultWithin(st, nil, &OpError{Code: CodeInvalid, Msg: "result too large"}, limit)
		return
	}
	writeResultWithin(st, b, nil, limit)
	after()
}

// WithAfter is a result whose After runs once the result line has been written: the upgrade
// ends the process then, so the hub reads its answer first.
type WithAfter struct {
	Value any
	After func()
}

// Out lets a v1 handler send progress and event lines.
type Out struct {
	mu        sync.Mutex // handlers may report progress from several goroutines
	st        *yamux.Stream
	br        *bufio.Reader
	watch     func()
	inputDone bool
	spec      OpSpec
	cancel    context.CancelFunc
	progress  int
}

// ErrOutLimit is returned by Out when a line would break the protocol caps.
var ErrOutLimit = errors.New("agent: progress line over the op's limits")

// DataWriteTimeout is the write limit of an op's raw data: above the limit of one part of an
// upload (5 minutes), since the hub reads no faster than the target takes it.
const DataWriteTimeout = 6 * time.Minute

// Data is where the handler of a data op writes its frames; no progress line may be sent
// between them. Once ctx is done a write that hangs returns at once; release ends that watch.
func (o *Out) Data(ctx context.Context) (w io.Writer, release func(), err error) {
	if !o.spec.Data {
		return nil, nil, ErrOutLimit
	}
	stop := context.AfterFunc(ctx, func() { _ = o.st.SetWriteDeadline(time.Unix(1, 0)) })
	return dataWriter{o, ctx}, func() { stop() }, nil
}

type dataWriter struct {
	o   *Out
	ctx context.Context
}

func (d dataWriter) Write(p []byte) (int, error) {
	_ = d.o.st.SetWriteDeadline(time.Now().Add(DataWriteTimeout))
	if d.ctx.Err() != nil { // checked after the deadline was set, so the watch is never undone
		// What is left to say (the abort mark) gets a short limit, not the data's.
		_ = d.o.st.SetWriteDeadline(time.Now().Add(WriteTimeout))
	}
	n, err := d.o.st.Write(p)
	if err != nil {
		d.o.cancel()
	}
	return n, err
}

// InputIdle is how long an input op waits for the next piece of its data.
const InputIdle = 6 * time.Minute

// Input is what the hub sends after the request line, for an input op. Once ctx is done a read
// that hangs returns at once. The handler calls done when it has read its data to the end; the
// stream is watched for the hub's cancel from then on. release ends the ctx watch.
func (o *Out) Input(ctx context.Context) (r io.Reader, done, release func(), err error) {
	if !o.spec.Input {
		return nil, nil, nil, ErrOutLimit
	}
	stop := context.AfterFunc(ctx, func() { _ = o.st.SetReadDeadline(time.Unix(1, 0)) })
	done = func() {
		if !o.inputDone {
			o.inputDone = true
			stop()
			_ = o.st.SetReadDeadline(time.Time{})
			o.watch()
		}
	}
	return inputReader{o, ctx}, done, func() { stop() }, nil
}

type inputReader struct {
	o   *Out
	ctx context.Context
}

func (i inputReader) Read(p []byte) (int, error) {
	_ = i.o.st.SetReadDeadline(time.Now().Add(InputIdle))
	if err := i.ctx.Err(); err != nil { // checked after the deadline was set, so the watch is never undone
		return 0, err
	}
	n, err := i.o.br.Read(p)
	if err != nil {
		i.o.cancel()
	}
	return n, err
}

// Duplex is the stream of a duplex op, after the request line: r is what the hub sends, w is
// what it reads before the result line. A read has no idle limit (the op's own rules say when
// a silent stream ends); a write that the hub does not read ends the stream after
// DataWriteTimeout. The op's Timeout and a stream the hub closes end both, with ctx
// cancelled. A stream the hub closes is noticed only while r is being read, so ctx ends only
// then: the reader of r must never wait for anything but the stream. Writes must come from one goroutine at a time, and the handler returns only after
// its reader of r has. No progress line may be sent. release ends the watch of ctx.
func (o *Out) Duplex(ctx context.Context) (r io.Reader, w io.Writer, release func(), err error) {
	if !o.spec.Duplex {
		return nil, nil, nil, ErrOutLimit
	}
	// Once ctx is done a read returns at once; what is left to say gets a short limit.
	stop := context.AfterFunc(ctx, func() {
		_ = o.st.SetReadDeadline(time.Unix(1, 0))
		_ = o.st.SetWriteDeadline(time.Now().Add(WriteTimeout))
	})
	return duplexReader{o}, dataWriter{o, ctx}, func() { stop() }, nil
}

type duplexReader struct{ o *Out }

func (d duplexReader) Read(p []byte) (int, error) {
	n, err := d.o.br.Read(p)
	if err != nil {
		d.o.cancel()
	}
	return n, err
}

// Progress sends one progress line (at most MaxProgressLine bytes, at most the
// op's MaxProgressLines lines).
func (o *Out) Progress(p any) error {
	o.mu.Lock()
	defer o.mu.Unlock()
	if o.progress >= o.spec.MaxProgressLines {
		return ErrOutLimit
	}
	o.progress++
	return o.send(Line{T: LineProgress}, p, true)
}

// Event sends one event line (events op only).
func (o *Out) Event(e any) error {
	o.mu.Lock()
	defer o.mu.Unlock()
	if o.spec.Name != OpEvents {
		return ErrOutLimit
	}
	return o.send(Line{T: LineEvent}, e, false)
}

func (o *Out) send(l Line, v any, progress bool) error {
	b, err := json.Marshal(v)
	if err != nil {
		return err
	}
	if progress {
		l.P = b
	} else {
		l.E = b
	}
	lb, err := json.Marshal(l)
	if err != nil || len(lb) > MaxProgressLine {
		return ErrOutLimit
	}
	_ = o.st.SetWriteDeadline(time.Now().Add(WriteTimeout))
	if _, err := o.st.Write(append(lb, '\n')); err != nil {
		o.cancel()
		return err
	}
	return nil
}

// writeResult writes the result line: ok with payload r, or the error.
func writeResult(st *yamux.Stream, r json.RawMessage, e *OpError) {
	writeResultWithin(st, r, e, resultTimeout)
}

func writeResultWithin(st *yamux.Stream, r json.RawMessage, e *OpError, limit time.Duration) {
	l := Line{T: LineResult}
	ok := e == nil
	l.OK = &ok
	if ok {
		l.R = r
	} else {
		l.Err = &OpError{Code: e.Code, Msg: CleanText(e.Msg, MaxReasonText)}
		if !ValidErrorCode(l.Err.Code) {
			l.Err.Code = CodeDocker
		}
	}
	b, err := json.Marshal(l)
	// JSON escaping grows text (<, > and & become \u003c, quotes get a
	// backslash): shorten the message until the line fits MaxErrorLine.
	for err == nil && !ok && len(b) > MaxErrorLine && l.Err.Msg != "" {
		l.Err.Msg = cutRune(l.Err.Msg, len(l.Err.Msg)/2)
		b, err = json.Marshal(l)
	}
	if err != nil {
		return
	}
	writeLineWithin(st, string(b), limit)
}

// cutRune returns s cut to at most n bytes on a rune boundary.
func cutRune(s string, n int) string {
	if n >= len(s) {
		return s
	}
	for n > 0 && !utf8.RuneStart(s[n]) {
		n--
	}
	return s[:n]
}

func writeLine(st *yamux.Stream, s string) { writeLineWithin(st, s, WriteTimeout) }

func writeLineWithin(st *yamux.Stream, s string, limit time.Duration) {
	_ = st.SetWriteDeadline(time.Now().Add(limit))
	_, _ = st.Write([]byte(s + "\n"))
}

type deadlineWriter struct {
	st     *yamux.Stream
	cancel context.CancelFunc
}

func (d *deadlineWriter) Write(p []byte) (int, error) {
	_ = d.st.SetWriteDeadline(time.Now().Add(WriteTimeout))
	n, err := d.st.Write(p)
	if err != nil {
		d.cancel()
	}
	return n, err
}
