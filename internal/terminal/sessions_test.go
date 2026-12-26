package terminal_test

import (
	"bufio"
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"log/slog"
	"maps"
	"net"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/actions"
	"github.com/Docker-Hunterpedia/serverdock/internal/agent"
	"github.com/Docker-Hunterpedia/serverdock/internal/agent/dockerapi"
	"github.com/Docker-Hunterpedia/serverdock/internal/agentops"
	"github.com/Docker-Hunterpedia/serverdock/internal/audit"
	"github.com/Docker-Hunterpedia/serverdock/internal/auth"
	"github.com/Docker-Hunterpedia/serverdock/internal/hub"
	"github.com/Docker-Hunterpedia/serverdock/internal/localops"
	"github.com/Docker-Hunterpedia/serverdock/internal/policy"
	"github.com/Docker-Hunterpedia/serverdock/internal/store"
	"github.com/Docker-Hunterpedia/serverdock/internal/store/storetest"
	"github.com/Docker-Hunterpedia/serverdock/internal/terminal"
)

// The panel's side of the terminal (plan 0047 A3), through the real hub, agent protocol and
// exec_tty handler; Docker is a fake whose shell echoes what it is given, and the browser is
// a fake of the WebSocket.

var (
	container = strings.Repeat("c", 64)
	execID    = strings.Repeat("e", 64)
)

// docker is the fake Docker: one running container of service 1.
type docker struct {
	mu        sync.Mutex
	stopped   bool
	noShell   bool
	marker    int // the exit code of the marker script
	marked    int // how often it ran
	shell     *shell
	sizes     []string
	deafShell bool // prints a prompt and takes no input
	slowMark  time.Duration
	labels    map[string]string // laid over the container's own
	noAttach  bool
	hang      bool          // the probe for a shell does not return
	gate      chan struct{} // the probe for a shell returns when this is closed
	typed     []string      // what the shell was given
	probeErr  error         // Docker's answer to the probe
	restarted bool          // the container is another run than when the shell started
}

func (d *docker) ContainerInspect(context.Context, string) (dockerapi.ContainerInfo, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	info := dockerapi.ContainerInfo{ID: container, Labels: map[string]string{policy.LabelManaged: "1", policy.LabelInstance: "me", policy.LabelService: "1", policy.LabelDeploy: "1"}}
	info.State.Running = !d.stopped
	info.State.StartedAt = time.Unix(1_700_000_000, 0)
	if d.restarted {
		info.State.StartedAt = info.State.StartedAt.Add(time.Hour)
	}
	maps.Copy(info.Labels, d.labels)
	return info, nil
}

func (d *docker) ExecCreate(_ context.Context, _ string, argv, _ []string) (string, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if len(argv) == 6 { // the marker script
		d.marked++
		return strings.Repeat("a", 64), nil
	}
	return strings.Repeat("b", 64), nil
}

func (d *docker) ExecStart(ctx context.Context, id string, _, _ io.Writer) (int, error) {
	if id[0] == 'b' {
		d.mu.Lock()
		hang, failed, gate := d.hang, d.probeErr, d.gate
		d.mu.Unlock()
		if gate != nil {
			select {
			case <-gate:
			case <-ctx.Done():
				return -1, ctx.Err()
			}
		}
		if hang {
			<-ctx.Done()
			return -1, ctx.Err()
		}
		if failed != nil {
			return -1, failed
		}
	}
	if id[0] == 'a' {
		d.mu.Lock()
		wait := d.slowMark
		d.mu.Unlock()
		time.Sleep(wait)
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	if id[0] == 'a' {
		return d.marker, nil
	}
	if d.noShell {
		return 127, nil
	}
	return 0, nil
}

func (d *docker) ExecExitCode(context.Context, string) (int, error) { return 0, nil }
func (d *docker) ExecCreateTTY(context.Context, string, []string, []string) (string, error) {
	return execID, nil
}

func (d *docker) ExecAttachTTY(context.Context, string) (io.ReadWriteCloser, error) {
	if d.noAttach {
		return nil, errors.New("docker: no")
	}
	pr, pw := io.Pipe()
	s := &shell{PipeReader: pr, out: pw, in: make(chan []byte, 64), closed: make(chan struct{})}
	d.mu.Lock()
	deaf := d.deafShell
	d.mu.Unlock()
	if deaf {
		s.in = nil
		go func() { _, _ = pw.Write([]byte("$ ")) }()
	} else {
		s.heard = func(p string) {
			d.mu.Lock()
			defer d.mu.Unlock()
			d.typed = append(d.typed, p)
		}
		go s.run()
	}
	d.mu.Lock()
	d.shell = s
	d.mu.Unlock()
	return s, nil
}

func (d *docker) ExecResize(_ context.Context, _ string, cols, rows int) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.sizes = append(d.sizes, string(agentops.TTYSize{Cols: cols, Rows: rows}.Payload()))
	return nil
}

// shell echoes its input; "exit" ends it and "flood" makes it print without end.
type shell struct {
	*io.PipeReader
	out    *io.PipeWriter
	in     chan []byte
	once   sync.Once
	closed chan struct{}
	heard  func(string) // told what the shell reads
}

func (s *shell) run() {
	for {
		select {
		case p := <-s.in:
			switch string(p) {
			case "exit\r":
				_ = s.out.Close()
				return
			case "flood\r":
				chunk := bytes.Repeat([]byte("y"), 8<<10)
				for {
					if _, err := s.out.Write(chunk); err != nil {
						return
					}
				}
			}
			if _, err := s.out.Write(p); err != nil {
				return
			}
		case <-s.closed:
			return
		}
	}
}

func (s *shell) Write(p []byte) (int, error) {
	if s.heard != nil {
		s.heard(string(p))
	}
	select {
	case s.in <- bytes.Clone(p):
		return len(p), nil
	case <-s.closed:
		return 0, io.ErrClosedPipe
	}
}

func (s *shell) Close() error {
	s.once.Do(func() { close(s.closed); _ = s.PipeReader.Close(); _ = s.out.Close() })
	return nil
}

// browser is the fake WebSocket.
type browser struct {
	deaf             atomic.Bool // a ping is not answered
	late             atomic.Bool // a ping fails after a while
	slow             atomic.Bool // a ping is answered only after a long time
	toServer, toPage chan []byte
	gone             chan struct{}
	once             sync.Once
}

func newBrowser() *browser {
	return &browser{toServer: make(chan []byte, 64), toPage: make(chan []byte, 1024), gone: make(chan struct{})}
}

func (b *browser) Read(ctx context.Context) ([]byte, error) {
	select {
	case m := <-b.toServer:
		return m, nil
	case <-b.gone:
		return nil, io.EOF
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

func (b *browser) Write(ctx context.Context, msg []byte) error {
	select {
	case <-b.gone:
		return io.ErrClosedPipe
	default:
	}
	select {
	case b.toPage <- bytes.Clone(msg):
		return nil
	case <-b.gone:
		return io.ErrClosedPipe
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (b *browser) Ping(ctx context.Context) error {
	if b.slow.Load() {
		select {
		case <-ctx.Done():
		case <-time.After(8 * time.Second):
		}
	}
	if b.late.Load() {
		time.Sleep(100 * time.Millisecond)
		return io.ErrClosedPipe
	}
	if b.deaf.Load() {
		return io.ErrClosedPipe
	}
	return nil
}
func (b *browser) Close() { b.once.Do(func() { close(b.gone) }) }

func (b *browser) send(typ byte, p string) { b.toServer <- append([]byte{typ}, p...) }

// sessions is what PeekSession answers.
type sessions struct {
	mu   sync.Mutex
	role actions.Role
	err  error
}

func (s *sessions) PeekSession(context.Context, string) (*auth.Session, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.err != nil {
		return nil, s.err
	}
	return &auth.Session{Role: s.role}, nil
}

func (s *sessions) set(role actions.Role, err error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.role, s.err = role, err
}

type lockedBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (l *lockedBuffer) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.Write(p)
}

type rig struct {
	t         *testing.T
	st        *store.Store
	dir       string
	docker    *docker
	sessions  *sessions
	terms     *terminal.Terminals
	reg       *terminal.Registry
	actions   *actions.Registry
	log       *lockedBuffer
	killAgent context.CancelFunc
	now       func() time.Time
	ended     []agentops.ExecEndArgs
	endResult bool
	keys      sync.Map // the attach key of each terminal opened
}

type ender struct{ r *rig }

func (e ender) ExecEnd(_ context.Context, a agentops.ExecEndArgs) (agentops.ExecEndResult, error) {
	e.r.ended = append(e.r.ended, a)
	return agentops.ExecEndResult{Ended: e.r.endResult}, nil
}

type duplex struct{ h *hub.Hub }

func (d duplex) CallDuplex(ctx context.Context, op string, args any, run func(io.Writer, *bufio.Reader, func() (json.RawMessage, error)) error) error {
	s, ok := d.h.Get(hub.LocalID)
	if !ok {
		return errors.New("no agent")
	}
	return s.CallDuplex(ctx, op, args, run)
}

type noLogs struct{}

func (noLogs) Logs(context.Context, string, int, io.Writer) error { return nil }

func newRig(t *testing.T, change ...any) *rig {
	t.Helper()
	dir := t.TempDir()
	r := &rig{t: t, dir: dir, st: storetest.OpenIn(t, dir), docker: &docker{}, sessions: &sessions{role: actions.RoleAdmin},
		reg: &terminal.Registry{}, log: &lockedBuffer{}, now: time.Now}
	for _, q := range []string{
		`INSERT INTO users(id, username, password_hash, totp_confirmed_at, created_at) VALUES (1, 'ada', 'x', 1, 1), (2, 'ben', 'x', 1, 1), (3, 'cy', 'x', 1, 1)`,
		`INSERT INTO projects(id, name, created_at) VALUES (1, 'shop', 'x')`,
		`INSERT INTO services(id, project_id, name, image_ref, container_port, health_kind, health_timeout_s, health_passes, strategy, drain_s, stop_grace_s, created_at, updated_at)
			VALUES (1, 1, 'web', 'i', 80, 'tcp', 1, 1, 'blue-green', 1, 1, 'x', 'x')`,
	} {
		if _, err := r.st.W.Exec(q); err != nil {
			t.Fatal(err)
		}
	}
	quiet := slog.New(slog.NewTextHandler(r.log, &slog.HandlerOptions{Level: slog.LevelDebug}))
	ctx, cancel := context.WithCancel(context.Background())
	actx, akill := context.WithCancel(ctx)
	r.killAgent = akill
	h := hub.New(ctx, quiet)
	a, b := net.Pipe()
	var wg sync.WaitGroup
	wg.Go(func() { _ = h.Attach(ctx, hub.LocalID, a, 0) })
	wg.Go(func() {
		_ = agent.Serve(actx, b, agent.Config{Logs: noLogs{}, Mode: agent.ModeLocal, Ops: localops.Handlers(localops.Deps{Docker: r.docker, TTY: r.docker, Instance: "me"})}, 0, quiet)
	})
	t.Cleanup(func() { cancel(); wg.Wait() })
	for deadline := time.Now().Add(10 * time.Second); ; time.Sleep(5 * time.Millisecond) {
		if s, ok := h.Get(hub.LocalID); ok {
			<-s.HelloDone()
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("no agent")
		}
	}
	l := terminal.DefaultLimits()
	var config []func(*terminal.Config)
	for _, c := range change {
		switch c := c.(type) {
		case func(*terminal.Limits):
			c(&l)
		case func(*terminal.Config):
			config = append(config, c)
		}
	}
	c := terminal.Config{DB: r.st, Registry: r.reg, Agent: duplex{h}, Sessions: r.sessions, Ender: ender{r}, Log: quiet, Limits: l,
		Now:    func() time.Time { return r.now() },
		Target: func(context.Context, string, string) (int64, string, error) { return 1, container, nil }}
	for _, change := range config {
		change(&c)
	}
	r.terms = terminal.New(c)
	sink, err := audit.New(r.st, quiet)
	if err != nil {
		t.Fatal(err)
	}
	r.actions = actions.New(sink, quiet)
	terminal.RegisterActions(r.actions, r.terms)
	return r
}

func admin(user, session string) actions.Actor {
	return actions.UserSessionActor(user, session, actions.RoleAdmin, actions.ScopeAdmin, time.Now().Add(time.Hour))
}

func session(user int64, id string) *auth.Session {
	return &auth.Session{PublicID: id, UserID: user, Role: actions.RoleAdmin}
}

func (r *rig) invoke(a actions.Actor, name, in string) (actions.Result, error) {
	return r.actions.Invoke(context.Background(), a, name, json.RawMessage(in), actions.Options{})
}

func (r *rig) open(user, sess string) (string, error) {
	res, err := r.invoke(admin(user, sess), "terminal.open", `{"service":"shop/web"}`)
	if err != nil {
		return "", err
	}
	out := res.Out.(terminal.OpenOut)
	r.keys.Store(out.ID, out.AttachKey)
	return out.ID, nil
}

func (r *rig) key(id string) string {
	k, _ := r.keys.Load(id)
	s, _ := k.(string)
	return s
}

// claim attaches with the key that opening id returned.
func (r *rig) claim(id string, s *auth.Session) (*terminal.Pending, error) {
	return r.terms.Claim(context.Background(), id, r.key(id), s)
}

// row is "state reason may_still_run" of a terminal.
func (r *rig) row(id string) (s string) {
	r.t.Helper()
	if err := r.st.R.QueryRow(`SELECT state || ' ' || ifnull(end_reason, '-') || ' ' || may_still_run FROM terminal_sessions WHERE public_id = ?`, id).Scan(&s); err != nil {
		r.t.Fatal(err)
	}
	return s
}

// live is one attached terminal of user 1.
type live struct {
	r    *rig
	id   string
	b    *browser
	done chan struct{}
}

func (r *rig) attach() *live {
	r.t.Helper()
	id, err := r.open("1", "sess-1")
	if err != nil {
		r.t.Fatal(err)
	}
	p, err := r.claim(id, session(1, "sess-1"))
	if err != nil {
		r.t.Fatal(err)
	}
	l := &live{r: r, id: id, b: newBrowser(), done: make(chan struct{})}
	go func() {
		defer close(l.done)
		p.Run(context.Background(), l.b)
	}()
	return l
}

// next is the next message to the page of one of the types.
func (l *live) next(types ...byte) (byte, []byte) {
	l.r.t.Helper()
	for {
		select {
		case m := <-l.b.toPage:
			if bytes.IndexByte(types, m[0]) >= 0 {
				return m[0], m[1:]
			}
		case <-time.After(10 * time.Second):
			l.r.t.Fatalf("no message; the log: %s", l.r.log.b.String())
		}
	}
}

// echo types text and waits until the shell has printed it back.
func (l *live) echo(text string) {
	l.r.t.Helper()
	l.b.send(agentops.TTYData, text)
	got := ""
	for !strings.Contains(got, text) {
		_, p := l.next(agentops.TTYData)
		got += string(p)
	}
}

func (l *live) end() terminal.End {
	l.r.t.Helper()
	_, p := l.next(agentops.TTYEnd)
	var e terminal.End
	if err := json.Unmarshal(p, &e); err != nil {
		l.r.t.Fatal(err)
	}
	select {
	case <-l.done:
	case <-time.After(10 * time.Second):
		l.r.t.Fatal("the terminal did not return")
	}
	return e
}

func (l *live) wantEnd(why terminal.Reason, may bool) {
	l.r.t.Helper()
	e := l.end()
	m := "0"
	if may {
		m = "1"
	}
	if e.Reason != why || e.MayStillRun != may || l.r.row(l.id) != "ended "+string(why)+" "+m {
		l.r.t.Errorf("ended %+v, row %q; want %s", e, l.r.row(l.id), why)
	}
}

func (d *docker) marks() int {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.marked
}

func TestTerminalTypingResizeAndClose(t *testing.T) {
	r := newRig(t)
	l := r.attach()
	l.echo("ls\r")
	l.b.send(agentops.TTYResize, string(agentops.TTYSize{Cols: 132, Rows: 43}.Payload()))
	l.b.send(agentops.TTYResize, "junk")
	l.echo("pwd\r")
	var exec string
	if err := r.st.R.QueryRow(`SELECT exec_id FROM terminal_sessions WHERE public_id = ?`, l.id).Scan(&exec); err != nil || exec != execID {
		t.Error("the exec id is not recorded:", exec, err)
	}
	l.b.send(agentops.TTYEnd, "")
	l.wantEnd(terminal.Closed, false)
	if r.docker.marks() != 1 || len(r.docker.sizes) != 1 || len(r.ended) != 0 {
		t.Errorf("markers %d, resizes %d, exec_end %d", r.docker.marks(), len(r.docker.sizes), len(r.ended))
	}
}

// Every way a terminal ends, with what the row says and that the marker script ran.
func TestEndReasons(t *testing.T) {
	short := func(l *terminal.Limits) { l.Check = 20 * time.Millisecond }
	for name, c := range map[string]struct {
		limits func(*terminal.Limits)
		do     func(r *rig, l *live)
		why    terminal.Reason
		may    bool
	}{
		"the shell exits": {do: func(_ *rig, l *live) { l.b.send(agentops.TTYData, "exit\r") }, why: terminal.Exited},
		"the container stops": {do: func(r *rig, l *live) {
			r.docker.mu.Lock()
			r.docker.stopped = true
			r.docker.mu.Unlock()
			l.b.send(agentops.TTYData, "exit\r")
		}, why: terminal.ContainerStopped},
		"the browser goes":      {do: func(_ *rig, l *live) { l.b.Close() }, why: terminal.ConnectionLost},
		"revoked":               {do: func(r *rig, _ *live) { r.reg.EndFor(terminal.Of{Session: "sess-1"}, terminal.SignedOut) }, why: terminal.SignedOut},
		"the person removed":    {do: func(r *rig, _ *live) { r.reg.EndFor(terminal.Of{User: 1}, terminal.SignedOut) }, why: terminal.SignedOut},
		"the app deleted":       {do: func(r *rig, _ *live) { r.reg.EndFor(terminal.Of{Service: 1}, terminal.ContainerStopped) }, why: terminal.ContainerStopped},
		"the session ended":     {limits: short, do: func(r *rig, _ *live) { r.sessions.set(0, &auth.SessionError{Reason: "idle_expired"}) }, why: terminal.SignedOut},
		"no longer an admin":    {limits: short, do: func(r *rig, _ *live) { r.sessions.set(actions.RoleMember, nil) }, why: terminal.SignedOut},
		"an unreadable session": {limits: short, do: func(r *rig, _ *live) { r.sessions.set(0, errors.New("disk")) }, why: terminal.Failed},
		"no ping comes back":    {limits: short, do: func(_ *rig, l *live) { l.b.deaf.Store(true) }, why: terminal.ConnectionLost},
		"an admin ends it": {do: func(r *rig, l *live) {
			if _, err := r.invoke(admin("2", "other"), "terminal.end", `{"id":"`+l.id+`"}`); err != nil {
				r.t.Error(err)
			}
		}, why: terminal.EndedByAdmin},
		"a process stays": {do: func(r *rig, l *live) {
			r.docker.mu.Lock()
			r.docker.marker = 5
			r.docker.mu.Unlock()
			l.b.send(agentops.TTYEnd, "")
		}, why: terminal.Closed, may: true},
		"too much at once":  {do: func(_ *rig, l *live) { l.b.send(99, "") }, why: terminal.Failed},
		"nothing is typed":  {limits: func(l *terminal.Limits) { l.Idle = 300 * time.Millisecond }, do: func(*rig, *live) {}, why: terminal.Idle},
		"the longest it is": {limits: func(l *terminal.Limits) { l.Max = 300 * time.Millisecond }, do: func(*rig, *live) {}, why: terminal.TimeLimit},
	} {
		t.Run(name, func(t *testing.T) {
			var change []any
			if c.limits != nil {
				change = append(change, c.limits)
			}
			r := newRig(t, change...)
			l := r.attach()
			l.echo("a")
			start := time.Now()
			c.do(r, l)
			if name == "the browser goes" { // nobody to tell
				<-l.done
				if got := r.row(l.id); got != "ended connection_lost 0" {
					t.Error(got)
				}
			} else {
				l.wantEnd(c.why, c.may)
			}
			want := 1
			if name == "the container stops" { // a stopped container has no process left
				want = 0
			}
			if r.docker.marks() != want {
				t.Error("the marker script ran", r.docker.marks(), "times")
			}
			if d := time.Since(start); d > 2*time.Second {
				t.Error("it took", d)
			}
		})
	}
}

func TestImageWithoutShell(t *testing.T) {
	r := newRig(t)
	r.docker.noShell = true
	l := r.attach()
	e := l.end()
	if e.Reason != terminal.Failed || e.Message != "This image has no shell" || e.MayStillRun || r.row(l.id) != "ended failed 0" || r.docker.marks() != 0 {
		t.Errorf("%+v, row %q", e, r.row(l.id))
	}
}

// The agent stops under a terminal: it ends the shell itself; the panel cannot know that, so
// it asks once, and says "may still run" when that is not confirmed.
func TestAgentStops(t *testing.T) {
	for _, confirmed := range []bool{true, false} {
		r := newRig(t)
		r.endResult = confirmed
		if !confirmed {
			r.docker.marker = 4
		}
		l := r.attach()
		l.echo("a")
		r.killAgent()
		l.wantEnd(terminal.ConnectionLost, !confirmed)
		// The connection to the shell is closed, also when the shell says nothing more.
		select {
		case <-r.docker.shell.closed:
		case <-time.After(5 * time.Second):
			t.Error("the shell's connection is still open")
		}
		// The panel asks only when the stream broke before the agent could answer.
		if len(r.ended) > 1 || len(r.ended) == 1 && (r.ended[0].ExecID != execID || r.ended[0].AgeSeconds < 1) {
			t.Errorf("exec_end: %+v", r.ended)
		}
		for deadline := time.Now().Add(5 * time.Second); r.docker.marks() != 1; time.Sleep(10 * time.Millisecond) {
			if time.Now().After(deadline) {
				t.Fatal("the agent did not end the shell")
			}
		}
	}
}

// The id works once, for the session that made it, within 30 seconds, for an admin.
func TestClaim(t *testing.T) {
	r := newRig(t)
	id, err := r.open("1", "sess-1")
	if err != nil {
		t.Fatal(err)
	}
	member := session(1, "sess-1")
	member.Role = actions.RoleMember
	for name, s := range map[string]*auth.Session{"another session": session(1, "sess-2"), "another person": session(2, "sess-1"), "a member": member, "nobody": nil} {
		if _, err := r.claim(id, s); !errors.Is(err, terminal.ErrGone) {
			t.Errorf("%s: %v", name, err)
		}
	}
	if _, err := r.claim(id, session(1, "sess-1")); err != nil {
		t.Fatal(err)
	}
	if _, err := r.claim(id, session(1, "sess-1")); !errors.Is(err, terminal.ErrGone) {
		t.Error("a second use:", err)
	}
	late, _ := r.open("1", "sess-1")
	r.now = func() time.Time { return time.Now().Add(31 * time.Second) }
	if _, err := r.claim(late, session(1, "sess-1")); !errors.Is(err, terminal.ErrGone) {
		t.Error("after 31 seconds:", err)
	}
}

// Access taken away between the claim and the start of the shell is not missed.
func TestRevokedBeforeItRuns(t *testing.T) {
	r := newRig(t)
	id, _ := r.open("1", "sess-1")
	p, err := r.claim(id, session(1, "sess-1"))
	if err != nil {
		t.Fatal(err)
	}
	r.sessions.set(0, &auth.SessionError{Reason: "revoked"})
	b := newBrowser()
	p.Run(context.Background(), b)
	if m := <-b.toPage; m[0] != agentops.TTYEnd || r.row(id) != "ended signed_out 0" || r.docker.shell != nil {
		t.Errorf("row %q", r.row(id))
	}
}

func TestOpenLimitsAndWhoMay(t *testing.T) {
	r := newRig(t)
	for i := range 2 {
		if _, err := r.open("1", "s"); err != nil {
			t.Fatal(i, err)
		}
	}
	if _, err := r.open("1", "s"); err == nil || !strings.Contains(err.Error(), "for one person") {
		t.Error("a third of one person:", err)
	}
	for range 2 {
		if _, err := r.open("2", "s2"); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := r.open("3", "s3"); err == nil || !strings.Contains(err.Error(), "at once") {
		t.Error("a fifth:", err)
	}
	// Four that were never attached hold no place after 30 seconds.
	r.now = func() time.Time { return time.Now().Add(31 * time.Second) }
	if _, err := r.open("3", "s3"); err != nil {
		t.Error("expired waiting rows block:", err)
	}
	var n int
	if err := r.st.R.QueryRow(`SELECT count(*) FROM terminal_sessions WHERE end_reason = 'not_opened'`).Scan(&n); err != nil || n != 4 {
		t.Error(n, err)
	}
	for who, a := range map[string]actions.Actor{
		"a token":                     actions.TokenActor("t", actions.RoleAdmin, actions.ScopeAdmin),
		"an AI client":                actions.MCPActor("t", actions.RoleAdmin),
		"a member":                    actions.UserSessionActor("1", "s", actions.RoleMember, actions.ScopeWrite, time.Now().Add(time.Hour)),
		"an admin without a new code": actions.UserSessionActor("1", "s", actions.RoleAdmin, actions.ScopeAdmin, time.Time{}),
	} {
		for _, name := range []string{"terminal.open", "terminal.list", "terminal.end"} {
			if who == "an admin without a new code" && name != "terminal.open" {
				continue
			}
			in := map[string]string{"terminal.open": `{"service":"shop/web"}`, "terminal.list": `{}`, "terminal.end": `{"id":"abcdefghijklmnopqrstuvwx"}`}[name]
			if _, err := r.invoke(a, name, in); !errors.Is(err, actions.ErrDenied) {
				t.Errorf("%s, %s: %v", who, name, err)
			}
		}
	}
	res, err := r.invoke(admin("1", "s"), "terminal.list", `{}`)
	if err != nil {
		t.Fatal(err)
	}
	list := res.Out.(terminal.ListOut).Terminals
	if len(list) != 5 || list[0].User != "cy" || list[0].State != "waiting" || list[0].Target != "shop/web" || list[4].Reason != "not_opened" {
		t.Errorf("%+v", list)
	}
}

// A program that asks the terminal questions does not keep it open: an answer is no typing,
// only the three answers are passed on, and the idle end is warned and comes.
func TestAnswersAndIdle(t *testing.T) {
	r := newRig(t, func(l *terminal.Limits) { l.Idle, l.IdleWarn = 600*time.Millisecond, 300*time.Millisecond })
	l := r.attach()
	for _, a := range []string{"\x1b[12;40R", "\x1b[0n", "\x1b[?1;2c"} {
		l.b.send(agentops.TTYAnswer, a)
		got := ""
		for got != a {
			_, p := l.next(agentops.TTYData)
			got += string(p)
		}
	}
	for _, bad := range []string{"rm -rf /\r", "\x1b[12;40R\r", "\x1b]52;c;aGk=\a", "\x1b[?" + strings.Repeat("1;", 20) + "c"} {
		l.b.send(agentops.TTYAnswer, bad)
	}
	stop := make(chan struct{})
	go func() {
		for {
			select {
			case <-stop:
				return
			case l.b.toServer <- append([]byte{agentops.TTYAnswer}, "\x1b[0n"...):
				time.Sleep(50 * time.Millisecond)
			}
		}
	}()
	defer close(stop)
	var warned bool
	for {
		typ, p := l.next(agentops.TTYData, agentops.TTYNotice, agentops.TTYEnd)
		switch typ {
		case agentops.TTYData:
			if strings.ContainsAny(string(p), "\r\a") {
				t.Errorf("passed on: %q", p)
			}
		case agentops.TTYNotice:
			var n terminal.Notice
			_ = json.Unmarshal(p, &n)
			warned = warned || n.Warning == terminal.WarnIdle
		case agentops.TTYEnd:
			if !warned || r.row(l.id) != "ended idle 0" {
				t.Errorf("warned %v, row %q", warned, r.row(l.id))
			}
			<-l.done
			return
		}
	}
}

func TestLimitWarnings(t *testing.T) {
	r := newRig(t, func(l *terminal.Limits) {
		l.Max, l.MaxWarns = 900*time.Millisecond, [2]time.Duration{600 * time.Millisecond, 300 * time.Millisecond}
	})
	l := r.attach()
	for i := range 2 {
		_, p := l.next(agentops.TTYNotice)
		var n terminal.Notice
		if err := json.Unmarshal(p, &n); err != nil || n.Warning != terminal.WarnLimit {
			t.Errorf("warning %d: %s", i, p)
		}
	}
	l.wantEnd(terminal.TimeLimit, false)
}

// Output the page does not acknowledge stops at the window: the shell waits, nothing is
// dropped, and an acknowledgement lets it go on.
func TestOutputWaitsForTheBrowser(t *testing.T) {
	r := newRig(t)
	l := r.attach()
	l.b.send(agentops.TTYData, "flood\r")
	read := func() (total int) {
		for {
			select {
			case m := <-l.b.toPage:
				total += len(m) - 1
			case <-time.After(500 * time.Millisecond):
				return total
			}
		}
	}
	first := read()
	if first > 256<<10 || first < 256<<10-agentops.TTYMaxPayload {
		t.Fatalf("%d bytes without an acknowledgement", first)
	}
	l.b.send(agentops.TTYAck, string(binary.BigEndian.AppendUint32(nil, uint32(first))))
	if again := read(); again < 256<<10-agentops.TTYMaxPayload || again > 256<<10 {
		t.Errorf("%d bytes after it", again)
	}
	l.b.send(agentops.TTYEnd, "")
	l.wantEnd(terminal.Closed, false)
}

// A shell that takes no input: the paste is dropped and said so, and "end" is still heard
// (systems A1).
func TestPasteIntoAProgramThatDoesNotRead(t *testing.T) {
	r := newRig(t)
	r.docker.deafShell = true
	l := r.attach()
	l.next(agentops.TTYData) // the prompt
	for range 12 {           // 192 KiB
		l.b.send(agentops.TTYData, strings.Repeat("x", agentops.TTYMaxPayload))
	}
	_, p := l.next(agentops.TTYNotice)
	var n terminal.Notice
	if err := json.Unmarshal(p, &n); err != nil || n.Warning != terminal.WarnDropped {
		t.Errorf("%s", p)
	}
	start := time.Now()
	l.b.send(agentops.TTYEnd, "")
	l.wantEnd(terminal.Closed, false)
	if d := time.Since(start); d > 5*time.Second || r.docker.marks() != 1 {
		t.Error(d, r.docker.marks())
	}
}

// "End" between the claim and the attach: the row says so, and no shell starts (security S2).
func TestEndedBeforeItRuns(t *testing.T) {
	r := newRig(t)
	id, _ := r.open("1", "sess-1")
	p, err := r.claim(id, session(1, "sess-1"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := r.invoke(admin("2", "other"), "terminal.end", `{"id":"`+id+`"}`); err != nil {
		t.Fatal(err)
	}
	b := newBrowser()
	p.Run(context.Background(), b)
	var e terminal.End
	if m := <-b.toPage; m[0] != agentops.TTYEnd || json.Unmarshal(m[1:], &e) != nil || e.Reason != terminal.EndedByAdmin || e.MayStillRun {
		t.Errorf("%+v", e)
	}
	if got := r.row(id); got != "ended ended_by_admin 0" || r.docker.shell != nil {
		t.Errorf("row %q", got)
	}
}

// A browser that answers a ping slowly does not delay an end (security S3).
func TestSlowPong(t *testing.T) {
	r := newRig(t, func(l *terminal.Limits) { l.Check = 20 * time.Millisecond })
	l := r.attach()
	l.echo("a")
	l.b.slow.Store(true)
	time.Sleep(200 * time.Millisecond) // a ping is waiting by now
	start := time.Now()
	r.reg.EndFor(terminal.Of{User: 1}, terminal.SignedOut)
	l.wantEnd(terminal.SignedOut, false)
	if d := time.Since(start); d > 2*time.Second {
		t.Error("it took", d)
	}
}

// An "end" while the shell is still ending finds the terminal and leaves its record to it.
func TestEndWhileEnding(t *testing.T) {
	r := newRig(t)
	l := r.attach()
	l.echo("a")
	r.docker.mu.Lock()
	r.docker.slowMark = 500 * time.Millisecond
	r.docker.mu.Unlock()
	r.reg.EndFor(terminal.Of{User: 1}, terminal.SignedOut)
	for range 2 {
		if _, err := r.invoke(admin("2", "other"), "terminal.end", `{"id":"`+l.id+`"}`); err != nil {
			t.Fatal(err)
		}
	}
	if got := r.row(l.id); got != "open - 0" {
		t.Errorf("the row while it ends: %q", got)
	}
	l.wantEnd(terminal.SignedOut, false)
}

// A ping that fails behind a lot of output does not mean the browser is gone (code S2).
func TestLatePingWhileHeard(t *testing.T) {
	r := newRig(t, func(l *terminal.Limits) { l.Check = 20 * time.Millisecond })
	l := r.attach()
	l.echo("a")
	l.b.late.Store(true)
	for range 40 { // 800 ms of acknowledgements
		l.b.send(agentops.TTYAck, "\x00\x00\x00\x01")
		time.Sleep(20 * time.Millisecond)
	}
	l.echo("still here")
	l.wantEnd(terminal.ConnectionLost, false) // and silence does end it
}

// ServerDock stops: the terminal ends, and says why (code L4).
func TestServerStops(t *testing.T) {
	r := newRig(t)
	id, _ := r.open("1", "sess-1")
	p, err := r.claim(id, session(1, "sess-1"))
	if err != nil {
		t.Fatal(err)
	}
	ctx, stop := context.WithCancel(context.Background())
	l := &live{r: r, id: id, b: newBrowser(), done: make(chan struct{})}
	go func() {
		defer close(l.done)
		p.Run(ctx, l.b)
	}()
	l.echo("a")
	stop()
	// Said at once, before anything is confirmed; the row has the end as it turned out.
	_, m := l.next(agentops.TTYEnd)
	if string(m) != `{"reason":"panel_restarted","may_still_run":true}` {
		t.Errorf("told %s", m)
	}
	<-l.done
	if got := r.row(id); got != "ended panel_restarted 0" {
		t.Errorf("row %q", got)
	}
}

// The agent opens a shell in the app's own running container only, and ends what it made
// when Docker refuses to attach (code S3, L2).
func TestTheAgentRefuses(t *testing.T) {
	for name, c := range map[string]struct {
		change  func(*docker)
		message string
		marks   int
	}{
		"another service's": {func(d *docker) { d.labels = map[string]string{policy.LabelService: "2"} }, "The container is gone; a new deploy may have replaced it", 0},
		"a task container":  {func(d *docker) { d.labels = map[string]string{policy.LabelTask: "cron"} }, "The container is gone; a new deploy may have replaced it", 0},
		"stopped":           {func(d *docker) { d.stopped = true }, "The container is not running", 0},
		"no attach":         {func(d *docker) { d.noAttach = true }, "The shell could not be started", 1},
	} {
		t.Run(name, func(t *testing.T) {
			r := newRig(t)
			c.change(r.docker)
			l := r.attach()
			e := l.end()
			if e.Reason != terminal.Failed || e.Message != c.message || e.MayStillRun || r.row(l.id) != "ended failed 0" {
				t.Errorf("%+v, row %q", e, r.row(l.id))
			}
			if r.docker.shell != nil || r.docker.marks() != c.marks {
				t.Error("marks", r.docker.marks())
			}
			if n := r.reg.EndFor(terminal.Of{ID: l.id}, terminal.Closed); n != 0 {
				t.Error("still in the registry")
			}
		})
	}
}

// What the browser may send is bounded in size and in rate.
func TestBrowserBounds(t *testing.T) {
	r := newRig(t)
	l := r.attach()
	l.echo("a")
	const answer = "\x1b[1;1R"
	for range 40 {
		l.b.send(agentops.TTYAnswer, answer)
		l.b.send(agentops.TTYResize, string(agentops.TTYSize{Cols: 80, Rows: 24}.Payload()))
	}
	l.b.send(agentops.TTYData, "done")
	got := ""
	for !strings.Contains(got, "done") {
		_, p := l.next(agentops.TTYData)
		got += string(p)
	}
	r.docker.mu.Lock()
	sizes := len(r.docker.sizes)
	r.docker.mu.Unlock()
	// A second may turn over in the middle.
	if n := strings.Count(got, answer); n < 20 || n > 40-1 || sizes < 10 || sizes > 20 {
		t.Errorf("%d answers and %d sizes of 40 passed", n, sizes)
	}
	l.b.send(agentops.TTYData, strings.Repeat("x", agentops.TTYMaxPayload+1))
	l.wantEnd(terminal.Failed, false)
}

// "End" also reaches a terminal that was attached while its row was written (security S2).
func TestEndTellsTheRegistryAfterItWrote(t *testing.T) {
	r := newRig(t)
	id, _ := r.open("1", "sess-1")
	var told []terminal.Reason
	defer r.reg.Add(terminal.Info{ID: id}, func(why terminal.Reason) { told = append(told, why) })()
	if _, err := r.invoke(admin("2", "other"), "terminal.end", `{"id":"`+id+`"}`); err != nil {
		t.Fatal(err)
	}
	if len(told) != 1 || r.row(id) != "ended ended_by_admin 0" {
		t.Error(told, r.row(id))
	}
}

// Neither what was typed nor what was shown is in the database, the audit log or the log.
func TestNothingTypedIsKept(t *testing.T) {
	const secret = "Sd47-typed-sentinel-9q"
	r := newRig(t)
	l := r.attach()
	l.echo(secret + "\r")
	l.b.send(agentops.TTYEnd, "")
	l.wantEnd(terminal.Closed, false)
	if _, err := r.st.W.Exec(`PRAGMA wal_checkpoint(TRUNCATE)`); err != nil {
		t.Fatal(err)
	}
	seen := 0
	_ = filepath.WalkDir(r.dir, func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		b, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		seen++
		if bytes.Contains(b, []byte(secret)) {
			t.Error("kept in", path)
		}
		return nil
	})
	r.log.mu.Lock()
	defer r.log.mu.Unlock()
	if seen == 0 || strings.Contains(r.log.b.String(), secret) {
		t.Error(seen, "files; the log:", r.log.b.String())
	}
}

// Nothing of a terminal runs on after it: no goroutine, no timer.
func TestNothingLeftRunning(t *testing.T) {
	r := newRig(t)
	warm := r.attach() // the first use starts what the connection needs once
	warm.echo("a")
	warm.b.send(agentops.TTYEnd, "")
	warm.end()
	time.Sleep(200 * time.Millisecond)
	before := runtime.NumGoroutine()
	for range 3 {
		l := r.attach()
		l.echo("a")
		l.b.Close()
		<-l.done
	}
	for deadline := time.Now().Add(10 * time.Second); runtime.NumGoroutine() > before; time.Sleep(20 * time.Millisecond) {
		if time.Now().After(deadline) {
			buf := make([]byte, 1<<20)
			t.Fatalf("%d goroutines, %d before:\n%s", runtime.NumGoroutine(), before, buf[:runtime.Stack(buf, true)])
		}
	}
}

// At the start: what was left open is closed before anything is served; afterwards the
// shells that may still run are ended, and no terminal made since is touched.
func TestCloseOpenAndSweep(t *testing.T) {
	r := newRig(t)
	ctx := context.Background()
	old := time.Now().Add(-time.Hour).Unix()
	add := func(id, state string, service any, exec string, may int) {
		t.Helper()
		var opened, ended, reason any
		if state != "waiting" {
			opened = old
		}
		if state == "ended" {
			ended, reason = old, "connection_lost"
		}
		if _, err := r.st.W.Exec(`INSERT INTO terminal_sessions(public_id, kind, user_id, session_ref, service_id, target, container_id, exec_id, state, created_at, opened_at, ended_at, end_reason, may_still_run)
			VALUES (?, 'container', 1, 's', ?, 'shop/web', ?, ?, ?, ?, ?, ?, ?, ?)`, id, service, container, exec, state, old, opened, ended, reason, may); err != nil {
			t.Fatal(err)
		}
	}
	add("aaaaaaaaaaaaaaaaaaaaaaaa", "open", 1, execID, 0)
	add("bbbbbbbbbbbbbbbbbbbbbbbb", "waiting", 1, "", 0)
	add("cccccccccccccccccccccccc", "ended", 1, "", 1)
	add("dddddddddddddddddddddddd", "open", nil, execID, 0) // the app is gone
	if err := r.terms.CloseOpen(ctx); err != nil {
		t.Fatal(err)
	}
	want := func(rows map[string]string) {
		t.Helper()
		for id, want := range rows {
			if got := r.row(id); got != want {
				t.Errorf("%s: %q, want %q", id[:1], got, want)
			}
		}
	}
	want(map[string]string{
		"aaaaaaaaaaaaaaaaaaaaaaaa": "ended panel_restarted 1",
		"bbbbbbbbbbbbbbbbbbbbbbbb": "ended panel_restarted 0",
		"cccccccccccccccccccccccc": "ended connection_lost 1",
		"dddddddddddddddddddddddd": "ended panel_restarted 1",
	})
	add("ffffffffffffffffffffffff", "open", 1, execID, 0) // made after the start
	r.endResult = true
	r.terms.Sweep(ctx)
	want(map[string]string{
		"aaaaaaaaaaaaaaaaaaaaaaaa": "ended panel_restarted 0",
		"cccccccccccccccccccccccc": "ended connection_lost 0",
		"dddddddddddddddddddddddd": "ended panel_restarted 0",
		"ffffffffffffffffffffffff": "open - 0",
	})
	if len(r.ended) != 2 || r.ended[0].AgeSeconds < 3500 || r.ended[0].ID[0] != 'a' || r.ended[1].ID[0] != 'c' || r.ended[1].ExecID != "" {
		t.Errorf("exec_end: %+v", r.ended)
	}
	// Not confirmed: it stays, and is tried once per start.
	r.endResult, r.ended = false, nil
	add("gggggggggggggggggggggggg", "ended", 1, execID, 1)
	r.terms.Sweep(ctx)
	if got := r.row("gggggggggggggggggggggggg"); got != "ended connection_lost 1" || len(r.ended) != 1 {
		t.Error(got, r.ended)
	}
}

// A terminal that a reset or a restart closed keeps that reason when its own end comes.
func TestAReasonOfOthersStays(t *testing.T) {
	r := newRig(t)
	l := r.attach()
	l.echo("a")
	if err := r.terms.CloseOpen(context.Background()); err != nil {
		t.Fatal(err)
	}
	l.b.send(agentops.TTYEnd, "")
	if e := l.end(); e.Reason != terminal.Closed || r.row(l.id) != "ended panel_restarted 1" {
		t.Errorf("%+v, row %q", e, r.row(l.id))
	}
}

// The id is in terminal.list, which a session without a code can read: it attaches nothing.
// The attach key does, once, and a wrong one costs nobody their terminal (security M1).
func TestOnlyTheAttachKeyAttaches(t *testing.T) {
	r := newRig(t)
	id, _ := r.open("1", "sess-1")
	key := r.key(id)
	ctx := context.Background()
	listed, err := r.invoke(admin("1", "sess-1"), "terminal.list", `{}`)
	if err != nil {
		t.Fatal(err)
	}
	shown, _ := json.Marshal(listed.Out)
	if len(key) != 43 || strings.Contains(string(shown), key) || !strings.Contains(string(shown), id) {
		t.Fatalf("key of %d; the list %s", len(key), shown)
	}
	for _, wrong := range []string{"", id, key[:42], key + "x", strings.Repeat("A", 43)} {
		if _, err := r.terms.Claim(ctx, id, wrong, session(1, "sess-1")); !errors.Is(err, terminal.ErrGone) {
			t.Errorf("claimed with %d letters: %v", len(wrong), err)
		}
	}
	// The key of another terminal is wrong too.
	other, _ := r.open("1", "sess-1")
	if _, err := r.terms.Claim(ctx, id, r.key(other), session(1, "sess-1")); !errors.Is(err, terminal.ErrGone) {
		t.Error("another terminal's key", err)
	}
	// The key without the session is not enough either.
	if _, err := r.terms.Claim(ctx, id, key, session(1, "sess-2")); !errors.Is(err, terminal.ErrGone) {
		t.Error("another session", err)
	}
	p, err := r.terms.Claim(ctx, id, key, session(1, "sess-1"))
	if err != nil {
		t.Fatal("the owner after the wrong ones", err)
	}
	if _, err := r.terms.Claim(ctx, id, key, session(1, "sess-1")); !errors.Is(err, terminal.ErrGone) {
		t.Error("twice", err)
	}
	l := &live{r: r, id: id, b: newBrowser(), done: make(chan struct{})}
	go func() {
		defer close(l.done)
		p.Run(ctx, l.b)
	}()
	l.echo("a")
	l.b.send(agentops.TTYEnd, "")
	l.wantEnd(terminal.Closed, false)
	var leaked int
	if err := r.st.R.QueryRow(`SELECT count(*) FROM audit_log WHERE instr(args_json, ?) > 0`, key).Scan(&leaked); err != nil || leaked != 0 {
		t.Error("in the audit log", leaked, err)
	}
	r.log.mu.Lock()
	defer r.log.mu.Unlock()
	if strings.Contains(r.log.b.String(), key) {
		t.Error("in the log")
	}
}

// An app that hangs: the search for a shell ends by itself, and an "end" that came while it
// ran is why the terminal is over (systems S1).
func TestEndWhileLookingForAShell(t *testing.T) {
	r := newRig(t)
	r.docker.hang = true
	l := r.attach()
	time.Sleep(200 * time.Millisecond)
	if _, err := r.invoke(admin("2", "other"), "terminal.end", `{"id":"`+l.id+`"}`); err != nil {
		t.Fatal(err)
	}
	select {
	case <-l.done:
	case <-time.After(20 * time.Second):
		t.Fatal("the terminal was not ended")
	}
	l.wantEnd(terminal.EndedByAdmin, false)
}

// What could not be attached to and is not confirmed gone may still run (systems S2).
func TestAStartWhoseAnswerIsLost(t *testing.T) {
	r := newRig(t)
	r.docker.noAttach, r.docker.marker = true, 4
	l := r.attach()
	e := l.end()
	if e.Reason != terminal.Failed || !e.MayStillRun || !strings.Contains(e.Message, "may have been started") || r.row(l.id) != "ended failed 1" {
		t.Errorf("%+v, row %q", e, r.row(l.id))
	}
}

// The app is restarted under the terminal: nothing of it is left, whatever the look into the
// new run says (systems S3).
func TestRestartedUnderTheTerminal(t *testing.T) {
	r := newRig(t)
	r.docker.marker = 4
	l := r.attach()
	l.echo("a")
	r.docker.mu.Lock()
	r.docker.restarted = true
	r.docker.mu.Unlock()
	l.b.send(agentops.TTYData, "exit\r")
	l.wantEnd(terminal.ContainerStopped, false)
}

// "No shell" is said of an image only when the probes ran (systems L1).
func TestDockerDoesNotAnswerTheProbe(t *testing.T) {
	r := newRig(t)
	r.docker.probeErr = errors.New("docker: busy")
	l := r.attach()
	if e := l.end(); e.Message != "The shell could not be started" {
		t.Errorf("%+v", e)
	}
}

// A page that hears nothing for long takes the connection as lost, so the server speaks at
// each check (systems L3).
func TestTheServerSpeaksWhileQuiet(t *testing.T) {
	r := newRig(t, func(l *terminal.Limits) { l.Check = 50 * time.Millisecond })
	l := r.attach()
	for range 2 {
		if _, p := l.next(agentops.TTYNotice); !strings.Contains(string(p), `"alive"`) {
			t.Fatalf("notice %s", p)
		}
	}
	l.b.send(agentops.TTYEnd, "")
	l.wantEnd(terminal.Closed, false)
}

// What was typed while a shell was looked for reaches it if the terminal goes on, and never
// if the end was said meanwhile (security T1).
func TestTypedBeforeTheShellStarted(t *testing.T) {
	for _, ended := range []bool{false, true} {
		for range 20 {
			r := newRig(t)
			gate := make(chan struct{})
			r.docker.gate = gate
			l := r.attach()
			l.b.send(agentops.TTYData, "rm -rf work\r")
			if ended {
				l.b.send(agentops.TTYEnd, "")
			}
			time.Sleep(20 * time.Millisecond)
			close(gate)
			if ended {
				l.wantEnd(terminal.Closed, false)
			} else {
				l.echo("rm -rf work")
				l.b.send(agentops.TTYEnd, "")
				l.wantEnd(terminal.Closed, false)
			}
			r.docker.mu.Lock()
			typed := strings.Join(r.docker.typed, "")
			r.docker.mu.Unlock()
			if got := strings.Contains(typed, "rm -rf"); got == ended {
				t.Fatalf("ended %v: the shell was given %q", ended, typed)
			}
		}
	}
}

// A key held down while a shell is looked for does not end the terminal (review L1).
func TestMuchTypedBeforeTheShellStarted(t *testing.T) {
	r := newRig(t)
	gate := make(chan struct{})
	r.docker.gate = gate
	l := r.attach()
	for range 80 {
		l.b.send(agentops.TTYData, "x")
	}
	_, p := l.next(agentops.TTYNotice)
	if !strings.Contains(string(p), "input_dropped") {
		t.Errorf("told %s", p)
	}
	close(gate)
	l.echo("x")
	time.Sleep(200 * time.Millisecond)
	l.echo("after")
	l.b.send(agentops.TTYEnd, "")
	l.wantEnd(terminal.Closed, false)
}

// A browser that takes nothing any more does not keep a terminal from ending (review S4).
func TestABrowserThatStalls(t *testing.T) {
	r := newRig(t)
	id, _ := r.open("1", "sess-1")
	p, err := r.claim(id, session(1, "sess-1"))
	if err != nil {
		t.Fatal(err)
	}
	b := newBrowser()
	b.toPage = make(chan []byte) // nobody reads it: every write waits
	done := make(chan struct{})
	go func() {
		defer close(done)
		p.Run(context.Background(), b)
	}()
	b.send(agentops.TTYData, "flood\r")
	time.Sleep(500 * time.Millisecond)
	if _, err := r.invoke(admin("2", "other"), "terminal.end", `{"id":"`+id+`"}`); err != nil {
		t.Fatal(err)
	}
	select {
	case <-done:
	case <-time.After(30 * time.Second):
		t.Fatal("the terminal did not end")
	}
	if got := r.row(id); got != "ended ended_by_admin 0" {
		t.Errorf("row %q", got)
	}
}

// A waiting terminal whose end could not be written is not opened after all (security).
func TestAnEndThatCouldNotBeWrittenStillCounts(t *testing.T) {
	r := newRig(t)
	id, _ := r.open("1", "sess-1")
	if _, err := r.st.W.Exec(`CREATE TRIGGER full BEFORE UPDATE ON terminal_sessions WHEN NEW.state = 'ended' BEGIN SELECT RAISE(ABORT, 'full'); END`); err != nil {
		t.Fatal(err)
	}
	if _, err := r.invoke(admin("2", "other"), "terminal.end", `{"id":"`+id+`"}`); err != nil {
		t.Fatal(err)
	}
	if _, err := r.st.W.Exec(`DROP TRIGGER full`); err != nil {
		t.Fatal(err)
	}
	p, err := r.claim(id, session(1, "sess-1"))
	if err != nil {
		return // not even claimed
	}
	b := newBrowser()
	done := make(chan struct{})
	go func() {
		defer close(done)
		p.Run(context.Background(), b)
	}()
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("the terminal is open")
	}
	if r.docker.shell != nil {
		t.Error("a shell was started")
	}
}
