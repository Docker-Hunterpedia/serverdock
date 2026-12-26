package terminal_test

import (
	"context"
	"encoding/json"
	"errors"
	"github.com/Docker-Hunterpedia/serverdock/internal/auth"
	"io"
	"net"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/actions"
	"github.com/Docker-Hunterpedia/serverdock/internal/agentops"
	"github.com/Docker-Hunterpedia/serverdock/internal/terminal"
)

const hostCode = "123456"

// hostRig is a rig with a shell on the server, whose socket is answered here.
type hostRig struct {
	*rig
	mu      sync.Mutex
	codes   []string
	codeErr error
	on      bool
	canRoot bool
	name    string
	dials   int
	serve   func(net.Conn) // what the session process does
}

func (h *hostRig) UseCode(_ context.Context, session, code string) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.codes = append(h.codes, session+" "+code)
	return h.codeErr
}

func newHostRig(t *testing.T, change ...func(*terminal.Limits)) *hostRig {
	t.Helper()
	h := &hostRig{on: true, name: "box.example.com", serve: echoShell}
	l := terminal.DefaultHostLimits()
	for _, c := range change {
		c(&l)
	}
	host := &terminal.Host{Name: h.name,
		State: func() (string, bool, bool) { return "deploy", h.canRoot, h.on },
		Dial: func(context.Context) (io.ReadWriteCloser, error) {
			h.mu.Lock()
			defer h.mu.Unlock()
			h.dials++
			panel, process := net.Pipe()
			go h.serve(process)
			return panel, nil
		}}
	h.rig = newRig(t, func(c *terminal.Config) { c.Host, c.Codes, c.HostLimits = host, h, l })
	return h
}

// echoShell speaks as the session process does: started, what is typed back, end.
func echoShell(c net.Conn) {
	defer c.Close()
	_ = agentops.WriteTTYFrame(c, agentops.TTYStarted, nil)
	_ = agentops.WriteTTYFrame(c, agentops.TTYData, []byte("$ "))
	buf := make([]byte, agentops.TTYMaxPayload)
	for {
		typ, p, err := agentops.ReadTTYFrame(c, buf)
		if err != nil {
			return
		}
		switch typ {
		case agentops.TTYData:
			if string(p) == "exit\r" {
				_ = agentops.WriteTTYFrame(c, agentops.TTYEnd, nil)
				_, _ = io.Copy(io.Discard, c)
				return
			}
			if agentops.WriteTTYFrame(c, agentops.TTYData, p) != nil {
				return
			}
		case agentops.TTYEnd:
			_ = agentops.WriteTTYFrame(c, agentops.TTYEnd, nil)
			return
		}
	}
}

func (h *hostRig) openHost(a actions.Actor, confirm, code string) (string, error) {
	res, err := h.actions.Invoke(context.Background(), a, "terminal.open_host", []byte(`{"code":"`+code+`"}`), actions.Options{Confirm: confirm})
	if err != nil {
		return "", err
	}
	out := res.Out.(terminal.OpenOut)
	h.keys.Store(out.ID, out.AttachKey)
	return out.ID, nil
}

// someone is an admin with NO fresh code: the shell's own code is what counts.
func someone(user, session string) actions.Actor {
	return actions.UserSessionActor(user, session, actions.RoleAdmin, actions.ScopeAdmin, time.Time{})
}

func (h *hostRig) attachHost() *live {
	h.t.Helper()
	id, err := h.openHost(someone("1", "sess-1"), h.name, hostCode)
	if err != nil {
		h.t.Fatal(err)
	}
	p, err := h.claim(id, session(1, "sess-1"))
	if err != nil {
		h.t.Fatal(err)
	}
	l := &live{r: h.rig, id: id, b: newBrowser(), done: make(chan struct{})}
	go func() {
		defer close(l.done)
		p.Run(context.Background(), l.b)
	}()
	return l
}

func TestHostShellWhoMayAndEachCode(t *testing.T) {
	h := newHostRig(t)
	fresh := time.Now().Add(time.Hour)
	for what, c := range map[string]struct {
		a             actions.Actor
		confirm, code string
	}{
		"a member":            {actions.UserSessionActor("1", "sess-1", actions.RoleMember, actions.ScopeWrite, fresh), h.name, hostCode},
		"a token":             {actions.TokenActor("t", actions.RoleAdmin, actions.ScopeAdmin), h.name, hostCode},
		"an AI client":        {actions.MCPActor("t", actions.RoleAdmin), h.name, hostCode},
		"no session":          {actions.UserActor("1", actions.RoleAdmin, actions.ScopeAdmin, fresh), h.name, hostCode},
		"no name":             {someone("1", "sess-1"), "", hostCode},
		"another name":        {someone("1", "sess-1"), "box", hostCode},
		"a fresh window only": {admin("1", "sess-1"), h.name, ""},
		"not six digits":      {someone("1", "sess-1"), h.name, "12345a"},
	} {
		if _, err := h.openHost(c.a, c.confirm, c.code); err == nil {
			t.Errorf("%s: opened", what)
		}
	}
	if len(h.codes) != 0 || h.dials != 0 {
		t.Fatalf("a refused request used a code %v or dialled %d", h.codes, h.dials)
	}

	// A wrong or used code: no row, and nothing dialled.
	bad := errors.New("bad code")
	h.codeErr = bad
	if _, err := h.openHost(admin("1", "sess-1"), h.name, hostCode); !errors.Is(err, bad) {
		t.Fatalf("a refused code: %v", err)
	}
	var rows int
	if err := h.st.R.QueryRow(`SELECT count(*) FROM terminal_sessions`).Scan(&rows); err != nil || rows != 0 {
		t.Fatalf("rows %d %v", rows, err)
	}
	h.codeErr = nil

	id, err := h.openHost(someone("1", "sess-1"), h.name, hostCode)
	if err != nil {
		t.Fatal(err)
	}
	// One at a time for the whole server, and the refused one costs no code.
	used := len(h.codes)
	for _, who := range [][2]string{{"1", "sess-1"}, {"2", "sess-2"}} {
		if _, err := h.openHost(someone(who[0], who[1]), h.name, hostCode); !errors.Is(err, actions.ErrConflict) {
			t.Errorf("a second shell for %s: %v", who[0], err)
		}
	}
	if len(h.codes) != used {
		t.Errorf("a busy server used a code: %v", h.codes)
	}
	// The id is for the session that asked.
	if _, err := h.claim(id, session(2, "sess-2")); err == nil {
		t.Error("another session attached")
	}
	// The list shows the id to every admin: with their own session or the right one, the id
	// alone attaches nothing.
	res, err := h.invoke(admin("2", "sess-2"), "terminal.list", `{}`)
	if err != nil {
		t.Fatal(err)
	}
	listed, err := json.Marshal(res.Out)
	if err != nil || !strings.Contains(string(listed), id) || strings.Contains(string(listed), h.key(id)) {
		t.Errorf("list: %s %v", listed, err)
	}
	for _, s := range []*auth.Session{session(1, "sess-1"), session(2, "sess-2")} {
		if _, err := h.terms.Claim(context.Background(), id, id, s); err == nil {
			t.Error("attached with the id alone")
		}
	}
	// It does not count among the apps' terminals.
	if _, err := h.open("1", "sess-1"); err != nil {
		t.Errorf("an app's terminal beside it: %v", err)
	}
	var target, kind, container string
	if err := h.st.R.QueryRow(`SELECT target, kind, container_id FROM terminal_sessions WHERE public_id = ?`, id).Scan(&target, &kind, &container); err != nil ||
		target != "deploy" || kind != "host" || container != "" {
		t.Errorf("row %q %q %q %v", target, kind, container, err)
	}

	h.on = false
	if _, err := h.openHost(someone("2", "sess-2"), h.name, hostCode); !errors.Is(err, actions.ErrConflict) || !strings.Contains(err.Error(), "host-shell enable") {
		t.Errorf("off: %v", err)
	}
}

// An "end" while the session process is still checking the account: the panel lets go of it
// at once, and what was typed before the shell started reaches no shell.
func TestHostShellEndedBeforeItStarted(t *testing.T) {
	h := newHostRig(t)
	got := make(chan string, 16)
	start := make(chan struct{})
	h.serve = func(c net.Conn) {
		defer close(got)
		defer c.Close()
		<-start
		if agentops.WriteTTYFrame(c, agentops.TTYStarted, nil) != nil {
			return
		}
		buf := make([]byte, agentops.TTYMaxPayload)
		for {
			typ, p, err := agentops.ReadTTYFrame(c, buf)
			if err != nil {
				return
			}
			if typ == agentops.TTYData {
				got <- string(p)
			}
		}
	}
	defer func() {
		close(start)
		for line := range got {
			t.Errorf("the shell was given %q", line)
		}
	}()
	l := h.attachHost()
	l.b.send(agentops.TTYData, "rm -rf work\r")
	l.b.send(agentops.TTYEnd, "")
	l.wantEnd(terminal.Closed, false)
}

// What is typed before the server's shell has started is dropped, also when it then starts.
func TestHostShellDropsWhatIsTypedBeforeItStarted(t *testing.T) {
	h := newHostRig(t)
	start := make(chan struct{})
	h.serve = func(c net.Conn) {
		<-start
		echoShell(c)
	}
	l := h.attachHost()
	l.b.send(agentops.TTYData, "too early\r")
	time.Sleep(100 * time.Millisecond)
	close(start)
	l.next(agentops.TTYData) // the prompt
	l.b.send(agentops.TTYData, "later")
	got := ""
	for !strings.Contains(got, "later") {
		_, p := l.next(agentops.TTYData)
		got += string(p)
	}
	if strings.Contains(got, "too early") {
		t.Errorf("the shell was given %q", got)
	}
	l.b.send(agentops.TTYEnd, "")
	l.wantEnd(terminal.Closed, false)
}

// A stop of ServerDock while the session process is still checking is heard at once.
func TestHostShellStoppedBeforeItStarted(t *testing.T) {
	h := newHostRig(t)
	release := make(chan struct{})
	defer close(release)
	h.serve = func(c net.Conn) {
		<-release
		_ = c.Close()
	}
	id, err := h.openHost(someone("1", "sess-1"), h.name, hostCode)
	if err != nil {
		t.Fatal(err)
	}
	p, err := h.claim(id, session(1, "sess-1"))
	if err != nil {
		t.Fatal(err)
	}
	l := &live{r: h.rig, id: id, b: newBrowser(), done: make(chan struct{})}
	ctx, stop := context.WithCancel(context.Background())
	go func() {
		defer close(l.done)
		p.Run(ctx, l.b)
	}()
	time.Sleep(100 * time.Millisecond)
	stop()
	_, payload := l.next(agentops.TTYEnd) // within the test's wait, far under the 40 s
	var end terminal.End
	if err := json.Unmarshal(payload, &end); err != nil || end.Reason != terminal.PanelRestarted || end.MayStillRun {
		t.Errorf("told %s", payload)
	}
	select {
	case <-l.done:
	case <-time.After(10 * time.Second):
		t.Fatal("the terminal did not return")
	}
}

func TestHostShellRuns(t *testing.T) {
	h := newHostRig(t)
	h.canRoot = true
	res, err := h.invoke(admin("1", "sess-1"), "terminal.list", `{}`)
	if err != nil {
		t.Fatal(err)
	}
	want := terminal.ShellState{Enabled: true, Account: "deploy", CanRoot: true, ServerName: "box.example.com"}
	if got := res.Out.(terminal.ListOut).Shell; got != want {
		t.Errorf("state %+v", got)
	}

	l := h.attachHost()
	l.next(agentops.TTYData) // the shell's prompt: what is typed before it started is dropped
	l.echo("secret typing")
	l.b.send(agentops.TTYData, "exit\r")
	l.wantEnd(terminal.Exited, false)
	h.log.mu.Lock()
	defer h.log.mu.Unlock()
	if strings.Contains(h.log.b.String(), "secret typing") {
		t.Error("what was typed is logged")
	}
}

func TestHostShellEnds(t *testing.T) {
	for name, c := range map[string]struct {
		change func(*terminal.Limits)
		end    func(h *hostRig, l *live)
		why    terminal.Reason
	}{
		"by the page":      {end: func(_ *hostRig, l *live) { l.b.send(agentops.TTYEnd, "") }, why: terminal.Closed},
		"with the role":    {change: func(l *terminal.Limits) { l.Check = 50 * time.Millisecond }, end: func(h *hostRig, _ *live) { h.sessions.set(actions.RoleMember, nil) }, why: terminal.SignedOut},
		"with the account": {end: func(h *hostRig, _ *live) { h.reg.EndFor(terminal.Of{User: 1}, terminal.SignedOut) }, why: terminal.SignedOut},
		"at its longest":   {change: func(l *terminal.Limits) { l.Max, l.MaxWarns = 100*time.Millisecond, [2]time.Duration{} }, end: func(*hostRig, *live) {}, why: terminal.TimeLimit},
		"left alone":       {change: func(l *terminal.Limits) { l.Idle, l.IdleWarn = 100*time.Millisecond, 0 }, end: func(*hostRig, *live) {}, why: terminal.Idle},
	} {
		t.Run(name, func(t *testing.T) {
			var changes []func(*terminal.Limits)
			if c.change != nil {
				changes = append(changes, c.change)
			}
			h := newHostRig(t, changes...)
			l := h.attachHost()
			l.next(agentops.TTYData)
			l.echo("a")
			c.end(h, l)
			l.wantEnd(c.why, false)
		})
	}
}

func TestHostShellRefusedByTheServer(t *testing.T) {
	for word, say := range map[string]string{
		`{"refused":"not_enabled"}`:             "is off",
		`{"refused":"account_not_usable"}`:      "cannot be used",
		`{"refused":"account_can_become_root"}`: "without a password",
		`{"refused":"<b>x</b>"}`:                "journalctl",
		`{not json`:                             "journalctl",
		"{" + strings.Repeat("a", 1<<16):        "journalctl",
		"":                                      "journalctl",
	} {
		h := newHostRig(t)
		h.serve = func(c net.Conn) {
			defer c.Close()
			if word != "" {
				_, _ = io.WriteString(c, word+"\n")
			}
		}
		l := h.attachHost()
		e := l.end()
		if e.Reason != terminal.Failed || !strings.Contains(e.Message, say) || strings.Contains(e.Message, "<b>") || e.MayStillRun {
			t.Errorf("%.40q: %+v", word, e)
		}
		if got := h.row(l.id); got != "ended failed 0" {
			t.Errorf("%.40q: row %q", word, got)
		}
	}
}

// An end that could not be written must not keep the next shell out for ever.
func TestHostShellAfterAnEndThatCouldNotBeWritten(t *testing.T) {
	h := newHostRig(t)
	l := h.attachHost()
	l.next(agentops.TTYData)
	if _, err := h.st.W.Exec(`CREATE TRIGGER full BEFORE UPDATE ON terminal_sessions WHEN NEW.state = 'ended' BEGIN SELECT RAISE(ABORT, 'full'); END`); err != nil {
		t.Fatal(err)
	}
	l.b.send(agentops.TTYEnd, "")
	l.end()
	if _, err := h.openHost(someone("1", "sess-1"), h.name, hostCode); err == nil {
		t.Fatal("opened while nothing can be written")
	}
	if _, err := h.st.W.Exec(`DROP TRIGGER full`); err != nil {
		t.Fatal(err)
	}
	if _, err := h.openHost(someone("1", "sess-1"), h.name, hostCode); err != nil {
		t.Errorf("after the disk is writable again: %v", err)
	}
	if got := h.row(l.id); got != "ended closed 0" {
		t.Errorf("row %q", got)
	}
}
