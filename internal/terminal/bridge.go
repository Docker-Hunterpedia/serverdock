package terminal

import (
	"bufio"
	"bytes"
	"context"
	"database/sql"
	"encoding/binary"
	"encoding/json"
	"errors"
	"io"
	"regexp"
	"sync"
	"sync/atomic"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/actions"
	"github.com/Docker-Hunterpedia/serverdock/internal/agent"
	"github.com/Docker-Hunterpedia/serverdock/internal/agentops"
	"github.com/Docker-Hunterpedia/serverdock/internal/auth"
)

// The path of the bytes of an open terminal: the browser's messages to the agent's frames and
// back. Everything here lives only while the terminal is open: its goroutines and its
// timer end with it.

// Browser is the terminal's WebSocket: binary messages whose first byte is a frame type of
// agentops. Write and Ping may be called while Read blocks.
type Browser interface {
	Read(ctx context.Context) ([]byte, error)
	Write(ctx context.Context, msg []byte) error
	Ping(ctx context.Context) error
	// Close says goodbye and drops the connection; a blocked Read returns.
	Close()
}

const (
	// window is how much output the browser may have not yet acknowledged; then the panel
	// stops reading and the shell waits.
	window = 256 << 10
	// inputFrames bounds what was typed or pasted and the program has not taken.
	inputFrames = 64
	// browserWait bounds one write to the browser, and one ping of it.
	browserWait = 30 * time.Second
	pingWait    = 10 * time.Second
	// agentWait is how long an ending terminal waits for the agent to have ended the shell
	// (systems A2): the end frame is sent and the stream is read to the result.
	agentWait = 15 * time.Second
	// Rate limits, per second.
	resizeRate = 10
	answerRate = 20
	maxAnswer  = 32
)

// The only answers to a program's queries that are passed on: cursor position, status and
// primary device attributes, which full-screen programs need.
var answerForm = sync.OnceValue(func() *regexp.Regexp {
	return regexp.MustCompile(`^\x1b\[(?:[0-9]{1,4};[0-9]{1,4}R|0n|\?[0-9;]{1,16}c)$`)
})

// rate allows n events in each second.
type rate struct {
	n, used int
	from    time.Time
}

func (r *rate) take(now time.Time) bool {
	if now.Sub(r.from) >= time.Second {
		r.from, r.used = now, 0
	}
	r.used++
	return r.used <= r.n
}

// Warning names what a TTYNotice says is near.
const (
	WarnIdle  = "idle"
	WarnLimit = "limit"
	// WarnDropped: the program did not take what was typed or pasted, and some is gone.
	WarnDropped = "input_dropped"
	// WarnAlive warns of nothing: it is sent at each check, so that a page that hears
	// nothing for long knows its connection is lost (systems L3).
	WarnAlive = "alive"
)

// Notice is the payload of a TTYNotice message.
type Notice struct {
	Warning string `json:"warning"`
	Seconds int    `json:"seconds"`
}

// End is the payload of the TTYEnd message.
type End struct {
	Reason      Reason `json:"reason"`
	Message     string `json:"message,omitempty"`
	MayStillRun bool   `json:"may_still_run"`
}

type inFrame struct {
	typ byte
	p   []byte
}

type bridge struct {
	t    *Terminals
	id   string
	b    Browser
	stop context.CancelFunc // cuts the agent's stream

	typed   atomic.Int64 // when something was typed last, unix nanoseconds
	unacked atomic.Int64
	acked   chan struct{} // cap 1
	input   chan inFrame
	output  chan []byte   // messages of output, to the browser's writer
	notes   chan []byte   // notices, to the browser's writer; one too many is left out
	ending  chan struct{} // closed: output is dropped from here on
	why     chan Reason   // cap 1: the first reason to end that is not the agent's
	heard   atomic.Int64  // messages of the browser
	// closing is closed when ServerDock stops.
	closing <-chan struct{}
	limits  Limits
	onHost  bool
	started atomic.Bool
	told    atomic.Bool   // a reason to end has been said: nothing more is typed into the shell
	up      chan struct{} // closed once the shell has started
	flowing atomic.Bool   // what waited for the shell has been written
	execID  atomic.Value  // string
}

// say proposes why the terminal ends; the first one counts.
func (br *bridge) say(r Reason) {
	br.told.Store(true)
	select {
	case br.why <- r:
	default:
	}
}

// Run serves the terminal until it ends, and records how. It returns after the shell has
// been ended, or could not be confirmed to be. ctx is ServerDock's own: its end ends the
// terminal, which is then recorded and said to the browser as any other end.
func (p *Pending) Run(ctx context.Context, b Browser) {
	t := p.t
	closing := ctx.Done()
	ctx, cancel := context.WithCancel(context.WithoutCancel(ctx))
	defer cancel()
	br := &bridge{t: t, id: p.info.ID, b: b, acked: make(chan struct{}, 1), input: make(chan inFrame, inputFrames),
		output: make(chan []byte), notes: make(chan []byte, 4), ending: make(chan struct{}), why: make(chan Reason, 1), up: make(chan struct{}), closing: closing, onHost: p.host, limits: t.c.Limits}
	if p.host {
		br.limits = t.c.HostLimits
	}
	br.typed.Store(t.c.Now().UnixNano())
	remove := t.c.Registry.Add(p.info, br.say)
	defer remove()

	// An "end" between the claim and the line above found nobody to end: it wrote the row
	// (security S2). No shell has started.
	if why := t.ended(ctx, p.info.ID); why != "" {
		br.tell(ctx, p.info.ID, End{Reason: why})
		b.Close()
		return
	}
	// Access that was taken away between the request and the Add was not heard of.
	if why := t.look(ctx, p.info.Session); why != "" {
		br.tell(ctx, p.info.ID, End{Reason: why})
		b.Close()
		return
	}
	reading := make(chan struct{})
	go func() {
		defer close(reading)
		br.fromBrowser(ctx)
	}()
	// One goroutine writes to the browser while the terminal runs, so that a browser that
	// stalls holds up neither the clock nor the reading of the agent's stream.
	written, over := make(chan struct{}), make(chan struct{})
	go func() {
		defer close(written)
		br.toBrowser(ctx, over)
	}()

	actx, acancel := context.WithCancel(context.WithoutCancel(ctx))
	br.stop = acancel
	defer acancel()
	var end End
	if p.host {
		end = br.host(ctx, actx, p)
	} else {
		end = br.container(ctx, actx, p)
	}
	close(over)
	br.tell(ctx, p.info.ID, end)
	b.Close()
	<-reading
	<-written
}

// container runs a shell in an app's container through the agent, and returns how it ended.
func (br *bridge) container(ctx, actx context.Context, p *Pending) End {
	t := br.t
	var (
		why     Reason
		res     agentops.ExecTTYResult
		reached bool
	)
	err := t.c.Agent.CallDuplex(actx, agent.OpExecTTY, agentops.ExecTTYArgs{Container: p.container, Service: p.info.Service, ID: p.info.ID},
		func(w io.Writer, r *bufio.Reader, result func() (json.RawMessage, error)) error {
			reached = true
			// A refusal is the result line, with no frame before it.
			if first, err := r.Peek(1); err == nil && first[0] == '{' {
				_, err := result()
				return err
			}
			var err error
			why, err = br.serve(ctx, actx, p.info.Session, w, r)
			if err != nil {
				return err
			}
			raw, err := result()
			if err != nil {
				return err
			}
			return json.Unmarshal(raw, &res)
		})

	end := End{Reason: why}
	var refused *agent.OpError
	switch {
	case err == nil:
		if end.Reason == "" || end.Reason == Exited {
			switch {
			case res.ContainerStopped:
				end.Reason = ContainerStopped
			case res.Interrupted:
				end.Reason = ConnectionLost
			default:
				end.Reason = Exited
			}
		}
		end.MayStillRun = !res.Ended
	case errors.As(err, &refused) && !br.started.Load():
		end.Reason, end.Message = Failed, refusal(refused)
		end.MayStillRun = refused.Msg == agentops.MsgShellLeft
		// An "end" that came while the agent looked for a shell is why it is over.
		select {
		case why := <-br.why:
			end.Reason, end.Message = why, ""
		default:
		}
	default:
		if end.Reason == "" || end.Reason == Exited {
			end.Reason = ConnectionLost
			if errors.As(err, &refused) {
				end.Reason = Failed
			}
		}
		if refused == nil {
			t.c.Log.Warn("a terminal's stream was lost", "terminal", p.info.ID, "err", agent.CleanText(err.Error(), 200))
		}
		// The agent did not say that the shell is gone: ask for it to be ended.
		if reached {
			execID, _ := br.execID.Load().(string)
			end.MayStillRun = !t.endLeft(ctx, p.info.ID, p.container, execID, p.info.Service, p.opened)
		}
	}
	return end
}

// sayRestarting tells the browser at once that ServerDock stops: its socket goes through
// Caddy, which stops before the shell is confirmed gone, so this end can only say that
// something may still run. The row is written when the end is known.
func (br *bridge) sayRestarting(ctx context.Context) {
	// The server's shell is systemd's to end, which it does when this process goes.
	payload, _ := json.Marshal(End{Reason: PanelRestarted, MayStillRun: !br.onHost})
	wctx, cancel := context.WithTimeout(ctx, time.Second)
	defer cancel()
	_ = br.b.Write(wctx, append([]byte{agentops.TTYEnd}, payload...))
}

// tell records the end and says it to the browser, if it still listens.
func (br *bridge) tell(ctx context.Context, id string, end End) {
	br.t.finish(ctx, id, end.Reason, end.MayStillRun)
	payload, _ := json.Marshal(end)
	wctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), pingWait)
	defer cancel()
	_ = br.b.Write(wctx, append([]byte{agentops.TTYEnd}, payload...))
}

// toBrowser writes output and notices until the terminal is ending, or over is closed.
func (br *bridge) toBrowser(ctx context.Context, over <-chan struct{}) {
	for {
		var msg []byte
		select {
		case msg = <-br.notes:
		case msg = <-br.output:
		case <-br.ending:
			return
		case <-over:
			return
		}
		wctx, cancel := context.WithTimeout(ctx, browserWait)
		err := br.b.Write(wctx, msg)
		cancel()
		if err != nil {
			br.say(ConnectionLost)
		}
	}
}

// refusal is what the page is told of an agent that would not open a shell.
func refusal(e *agent.OpError) string {
	switch {
	case e.Msg == agentops.MsgNoShell:
		return "This image has no shell"
	case e.Msg == agentops.MsgShellLeft:
		return "The shell could not be opened, although it may have been started"
	case e.Code == agent.CodeConflict:
		return "The container is not running"
	case e.Code == agent.CodeNotFound, e.Code == agent.CodeRefusedUnowned:
		return "The container is gone; a new deploy may have replaced it"
	}
	return "The shell could not be started"
}

// ended is why a claimed terminal's row is no longer open; "" while it is. No shell was
// started for it, so none may still run.
func (t *Terminals) ended(ctx context.Context, id string) Reason {
	// An end that could not be written still counts: the row may say otherwise (security).
	if u, ok := t.unwritten.Load(id); ok {
		return u.(unwritten).why
	}
	var state, why string
	if err := t.c.DB.R.QueryRowContext(ctx, `SELECT state, ifnull(end_reason, '') FROM terminal_sessions WHERE public_id = ?`, id).Scan(&state, &why); err != nil {
		return Failed
	}
	if state == "open" {
		return ""
	}
	ctx = context.WithoutCancel(ctx)
	if err := t.c.DB.WriteTx(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `UPDATE terminal_sessions SET may_still_run = 0 WHERE public_id = ?`, id)
		return err
	}); err != nil {
		t.c.Log.Error("an ended terminal was not recorded", "terminal", id, "err", err)
	}
	return Reason(why)
}

// look is why the terminal has to end because of who holds it; "" to go on. A session that
// cannot be read ends it.
func (t *Terminals) look(ctx context.Context, session string) Reason {
	s, err := t.c.Sessions.PeekSession(ctx, session)
	var se *auth.SessionError
	switch {
	case errors.As(err, &se), err == nil && s.Role != actions.RoleAdmin:
		return SignedOut
	case err != nil:
		return Failed
	}
	return ""
}

// fromBrowser takes the browser's messages until it goes, says it is done or breaks a rule.
func (br *bridge) fromBrowser(ctx context.Context) {
	resizes, answers := rate{n: resizeRate}, rate{n: answerRate}
	forward := func(typ byte, p []byte) bool {
		// What is typed before the server's shell has started is for no shell: it must not
		// reach one that starts later, after an "end" of a person who gave up.
		if br.onHost && typ != agentops.TTYResize && !br.started.Load() {
			return true
		}
		select {
		case br.input <- inFrame{typ, p}:
			return true
		default:
		}
		// A key held down while the shell is still being looked for is no failure: what
		// does not fit is dropped and said so (review L1).
		if !br.flowing.Load() {
			br.notice(Notice{Warning: WarnDropped})
			return true
		}
		br.say(Failed) // more typed or pasted than the program takes
		return false
	}
	for {
		msg, err := br.b.Read(ctx)
		if err != nil {
			br.say(ConnectionLost)
			return
		}
		br.heard.Add(1)
		if len(msg) == 0 || len(msg)-1 > agentops.TTYMaxPayload {
			br.say(Failed)
			return
		}
		typ, p := msg[0], msg[1:]
		switch typ {
		case agentops.TTYData:
			br.typed.Store(br.t.c.Now().UnixNano())
			if !forward(typ, p) {
				return
			}
		case agentops.TTYAnswer: // never typing
			if len(p) <= maxAnswer && answerForm().Match(p) && answers.take(time.Now()) && !forward(typ, p) {
				return
			}
		case agentops.TTYResize:
			if _, err := agentops.ParseTTYSize(p); err == nil && resizes.take(time.Now()) && !forward(typ, p) {
				return
			}
		case agentops.TTYAck:
			if len(p) == 4 {
				n := int64(binary.BigEndian.Uint32(p))
				for {
					have := br.unacked.Load()
					if br.unacked.CompareAndSwap(have, max(have-n, 0)) {
						break
					}
				}
				select {
				case br.acked <- struct{}{}:
				default:
				}
			}
		case agentops.TTYEnd:
			br.say(Closed)
			return
		default:
			br.say(Failed)
			return
		}
	}
}

// serve moves the bytes of a running shell and watches the clock and the session. It returns
// once the agent's frames have ended, with why the panel ended it ("" or Exited: it did not).
func (br *bridge) serve(ctx, actx context.Context, session string, w io.Writer, r *bufio.Reader) (why Reason, err error) {
	output := make(chan error, 1)
	go func() { output <- br.fromAgent(actx, r) }()

	// One goroutine writes to the agent. The last frame it writes is TTYEnd.
	done := make(chan struct{})
	writing := make(chan struct{})
	go func() {
		defer close(writing)
		// Nothing is written before the shell has started: what was typed while it was
		// looked for waits, and is dropped when the end is said meanwhile (security T1).
		select {
		case <-br.up:
		case <-done:
			_ = agentops.WriteTTYFrame(w, agentops.TTYEnd, nil)
			return
		}
		for {
			select {
			case f := <-br.input:
				// When the end has been said, what was typed and not yet written is dropped.
				select {
				case <-done:
					_ = agentops.WriteTTYFrame(w, agentops.TTYEnd, nil)
					return
				default:
				}
				if len(br.input) == 0 {
					br.flowing.Store(true)
				}
				if br.told.Load() && f.typ != agentops.TTYResize {
					continue
				}
				if agentops.WriteTTYFrame(w, f.typ, f.p) != nil {
					br.say(ConnectionLost)
					<-done
					return
				}
			case <-done:
				_ = agentops.WriteTTYFrame(w, agentops.TTYEnd, nil)
				return
			}
		}
	}()

	why, err = br.watch(ctx, session, output)

	close(done) // TTYEnd: the agent ends the shell, or has and waits for this
	if why != "" && why != Exited {
		select {
		case err = <-output:
		case <-time.After(agentWait):
			br.stop()
			err = <-output
		}
	}
	select {
	case <-writing:
	case <-time.After(agentWait):
		br.stop()
		<-writing
	}
	return why, err
}

// watch waits for the first reason to end. When the agent's frames ended first, the reason
// is Exited and err is what ended them; otherwise output is still to be read by the caller.
func (br *bridge) watch(ctx context.Context, session string, output <-chan error) (Reason, error) {
	l, now := br.limits, br.t.c.Now
	start := now()
	end := start.Add(l.Max)
	nextCheck := start.Add(l.Check)
	var warned [2]bool
	var idleWarned int64 // the last keystroke the idle warning was about
	// A browser that is slow to answer a ping must not hold up the loop that hears why to
	// end (security S3): one ping at a time, on its own.
	pinging := make(chan struct{}, 1)
	timer := time.NewTimer(0)
	defer timer.Stop()
	defer close(br.ending)
	for {
		select {
		case err := <-output:
			return Exited, err
		case why := <-br.why:
			return why, nil
		case <-br.closing:
			br.sayRestarting(ctx)
			return PanelRestarted, nil
		case <-timer.C:
		}
		at, typed := now(), br.typed.Load()
		idleEnd := time.Unix(0, typed).Add(l.Idle)
		switch {
		case !at.Before(end):
			return TimeLimit, nil
		case !at.Before(idleEnd):
			return Idle, nil
		}
		if !at.Before(nextCheck) {
			if why := br.t.look(ctx, session); why != "" {
				return why, nil
			}
			br.notice(Notice{Warning: WarnAlive})
			select {
			case pinging <- struct{}{}:
				// On a slow line a ping waits behind the output that is on its way: a
				// browser that was heard meanwhile is there (code review S2).
				heard := br.heard.Load()
				go func() {
					defer func() { <-pinging }()
					pctx, cancel := context.WithTimeout(ctx, pingWait)
					defer cancel()
					if br.b.Ping(pctx) != nil && br.heard.Load() == heard {
						br.say(ConnectionLost)
					}
				}()
			default:
			}
			nextCheck = at.Add(l.Check)
		}
		next := earliest(end, idleEnd, nextCheck)
		for i, before := range l.MaxWarns {
			if warned[i] {
				continue
			}
			if due := end.Add(-before); at.Before(due) {
				next = earliest(next, due)
			} else {
				warned[i] = true
				br.notice(Notice{WarnLimit, int(end.Sub(at).Round(time.Second) / time.Second)})
			}
		}
		if idleWarned != typed {
			if due := idleEnd.Add(-l.IdleWarn); at.Before(due) {
				next = earliest(next, due)
			} else {
				idleWarned = typed
				br.notice(Notice{WarnIdle, int(idleEnd.Sub(at).Round(time.Second) / time.Second)})
			}
		}
		timer.Reset(max(next.Sub(at), time.Millisecond))
	}
}

func earliest(t time.Time, more ...time.Time) time.Time {
	for _, m := range more {
		if m.Before(t) {
			t = m
		}
	}
	return t
}

func (br *bridge) notice(n Notice) {
	payload, _ := json.Marshal(n)
	select {
	case br.notes <- append([]byte{agentops.TTYNotice}, payload...):
	default:
	}
}

// fromAgent passes the shell's output on, at the pace the browser acknowledges it, until the
// agent's TTYEnd.
func (br *bridge) fromAgent(actx context.Context, r *bufio.Reader) error {
	buf := make([]byte, 1+agentops.TTYMaxPayload)
	buf[0] = agentops.TTYData // a payload lies right behind it
	for {
		typ, p, err := agentops.ReadTTYFrame(r, buf[1:])
		if err != nil {
			return err
		}
		switch typ {
		case agentops.TTYStarted:
			if !br.started.Swap(true) {
				close(br.up)
			}
			if !br.onHost {
				br.execID.Store(string(p))
				br.t.setExec(actx, br.id, string(p))
			}
		case agentops.TTYData:
			for br.unacked.Load()+int64(len(p)) > window && !br.isEnding() {
				select {
				case <-br.acked:
				case <-br.ending:
				case <-actx.Done():
					return context.Cause(actx)
				}
			}
			if br.isEnding() {
				continue
			}
			br.unacked.Add(int64(len(p)))
			select {
			case br.output <- bytes.Clone(buf[:1+len(p)]):
			case <-br.ending:
			}
		case agentops.TTYNotice: // the agent dropped input
			br.notice(Notice{Warning: WarnDropped})
		case agentops.TTYEnd:
			return nil
		}
	}
}

func (br *bridge) isEnding() bool {
	select {
	case <-br.ending:
		return true
	default:
		return false
	}
}
