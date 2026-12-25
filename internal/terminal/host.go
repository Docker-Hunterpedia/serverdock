package terminal

import (
	"bufio"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"io"
	"strconv"
	"strings"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/actions"
	"github.com/Docker-Hunterpedia/serverdock/internal/agent"
)

// The shell on the server (plan 0047, track B). Root turns it on at the server's console and
// systemd holds its socket; here is only the panel's side of one shell. Every shell takes the
// server's name and a one-time code of its own. Its bytes are untrusted like the browser's
// and are passed on with the same bounds; none is kept or logged.

// Host is the shell on the server.
type Host struct {
	// Name is what an admin types to confirm; "" refuses every shell.
	Name string
	// State is what root's permission file says: the account, and whether it could become root
	// without a password when the shell was turned on.
	State func() (account string, canRoot, on bool)
	// Dial connects to the socket that systemd holds.
	Dial func(ctx context.Context) (io.ReadWriteCloser, error)
}

// Coder checks a one-time code of a session and uses it up (auth.Store).
type Coder interface {
	UseCode(ctx context.Context, sessionPublicID, code string) error
}

// DefaultHostLimits are plan 0047's for the server's shell.
func DefaultHostLimits() Limits {
	return Limits{PerUser: 1, InAll: 1, AttachWithin: 30 * time.Second, Idle: 10 * time.Minute, IdleWarn: time.Minute,
		Max: 30 * time.Minute, MaxWarns: [2]time.Duration{5 * time.Minute, time.Minute}, Check: 30 * time.Second}
}

// hostStart bounds the wait for the session process: it checks the account first, which asks sudo.
const hostStart = 40 * time.Second

const hostOff = "the shell on the server is off; turn it on at the server itself: sudo serverdock host-shell enable --user NAME"

// ShellState is what the server's page shows of the shell on the server.
type ShellState struct {
	Enabled    bool   `json:"enabled"`
	Account    string `json:"account,omitempty"`
	CanRoot    bool   `json:"can_root,omitempty" doc:"the account could become root without a password when the shell was turned on"`
	ServerName string `json:"server_name,omitempty" doc:"what to type to open it"`
}

func (t *Terminals) shellState() ShellState {
	h := t.c.Host
	if h == nil {
		return ShellState{}
	}
	account, canRoot, on := h.State()
	if !on {
		return ShellState{}
	}
	return ShellState{Enabled: true, Account: account, CanRoot: canRoot, ServerName: h.Name}
}

// hostName is the target of terminal.open_host: what must be typed.
func (t *Terminals) hostName() string {
	if t.c.Host == nil {
		return ""
	}
	return t.c.Host.Name
}

// openHost writes the waiting row of a shell on the server, after the code.
func (t *Terminals) openHost(ctx context.Context, actor actions.Actor, code string) (string, error) {
	user, err := strconv.ParseInt(actor.ID(), 10, 64)
	if err != nil || actor.Kind() != actions.KindUser || !actor.Admin() || actor.SessionID() == "" {
		return "", &actions.DeniedError{Reason: "a shell on the server is for a signed-in admin"}
	}
	st := t.shellState()
	if !st.Enabled {
		return "", actions.Conflict("%s", hostOff)
	}
	if st.ServerName == "" {
		return "", actions.Conflict("this server's host name cannot be typed to confirm, so no shell can be opened: give it a name of letters, digits, dots and dashes")
	}
	busy := actions.Conflict("a shell on the server is open already: end it first")
	now, l := t.c.Now(), t.c.HostLimits
	free := func(tx *sql.Tx) error {
		if err := t.settle(ctx, tx); err != nil {
			return err
		}
		// What was never attached holds no place.
		if _, err := tx.ExecContext(ctx, `UPDATE terminal_sessions SET state = 'ended', ended_at = ?, end_reason = ? WHERE state = 'waiting' AND created_at < ?`,
			now.Unix(), NotOpened, now.Add(-l.AttachWithin).Unix()); err != nil {
			return err
		}
		var n int
		if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM terminal_sessions WHERE state <> 'ended' AND kind = 'host'`).Scan(&n); err != nil {
			return err
		}
		if n >= l.InAll {
			return busy
		}
		return nil
	}
	// Before the code is used up, so that a busy server does not cost one.
	if err := t.c.DB.WriteTx(ctx, free); err != nil {
		return "", err
	}
	if err := t.c.Codes.UseCode(ctx, actor.SessionID(), code); err != nil {
		return "", err
	}
	id := newID()
	err = t.c.DB.WriteTx(ctx, func(tx *sql.Tx) error {
		if err := free(tx); err != nil {
			return err
		}
		_, err := tx.ExecContext(ctx, `INSERT INTO terminal_sessions(public_id, kind, user_id, session_ref, target, created_at)
			VALUES (?, 'host', ?, ?, ?, ?)`, id, user, actor.SessionID(), st.Account, now.Unix())
		return err
	})
	if err != nil {
		return "", err
	}
	return id, nil
}

// The messages of the session process's refusals, by its word.
var hostRefusals = map[string]string{
	"not_enabled":             "The shell on the server is off.",
	"account_not_usable":      "The server refused to start a shell: its account cannot be used any more.",
	"account_can_become_root": "The server refused to start a shell: its account can become root without a password, and the shell was turned on without that.",
}

const hostNoStart = "The server did not start a shell. See journalctl -u 'serverdock-host-shell@*' on the server."

// host runs one shell on the server over the socket, and returns how it ended.
func (br *bridge) host(ctx, actx context.Context, p *Pending) End {
	failed := End{Reason: Failed, Message: hostNoStart}
	if br.t.c.Host == nil {
		return failed
	}
	conn, err := br.t.c.Host.Dial(actx)
	if err != nil {
		br.t.c.Log.Warn("the shell on the server could not be reached", "terminal", p.info.ID, "err", agent.CleanText(err.Error(), 200))
		return failed
	}
	defer func() { _ = conn.Close() }()
	cut := br.stop
	br.stop = func() { cut(); _ = conn.Close() }
	// A refusal is one line instead of frames.
	wait := time.AfterFunc(hostStart, func() { _ = conn.Close() })
	r := bufio.NewReader(conn)
	peeked := make(chan error, 1)
	go func() {
		_, err := r.Peek(1)
		peeked <- err
	}()
	// The wait for the process is up to 40 s: an end that comes meanwhile is heard at once,
	// and no shell is kept that nobody waits for.
	select {
	case err = <-peeked:
	case why := <-br.why:
		wait.Stop()
		_ = conn.Close()
		<-peeked
		return End{Reason: why}
	case <-br.closing:
		wait.Stop()
		br.sayRestarting(ctx)
		_ = conn.Close()
		<-peeked
		return End{Reason: PanelRestarted}
	}
	first, _ := r.Peek(min(r.Buffered(), 1))
	if err == nil && first[0] == '{' {
		line, err := r.ReadSlice('\n')
		var no struct{ Refused string }
		if err == nil && json.Unmarshal(line, &no) == nil {
			if msg := hostRefusals[strings.TrimSpace(no.Refused)]; msg != "" {
				failed.Message = msg
			}
		}
		wait.Stop()
		return failed
	}
	wait.Stop()
	if err != nil {
		return failed
	}
	why, err := br.serve(ctx, actx, p.info.Session, conn, r)
	switch {
	case err != nil && (why == "" || why == Exited):
		if !br.started.Load() {
			return failed
		}
		if !errors.Is(err, io.EOF) {
			br.t.c.Log.Warn("the shell on the server was lost", "terminal", p.info.ID, "err", agent.CleanText(err.Error(), 200))
		}
		return End{Reason: ConnectionLost}
	case why == "":
		why = Exited
	}
	// Closing the connection ends the process, and systemd what is left of it.
	return End{Reason: why}
}
