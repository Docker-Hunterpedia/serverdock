package terminal

import (
	"bufio"
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"strconv"
	"sync"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/actions"
	"github.com/Docker-Hunterpedia/serverdock/internal/agent"
	"github.com/Docker-Hunterpedia/serverdock/internal/agentops"
	"github.com/Docker-Hunterpedia/serverdock/internal/auth"
	"github.com/Docker-Hunterpedia/serverdock/internal/store"
)

// One row of terminal_sessions is one terminal: waiting (made by terminal.open), open (its
// socket is attached) and ended. The row says who, where, when and how it ended; nothing
// that was typed or shown is stored or logged.

// Limits are the rules of a container's terminal.
type Limits struct {
	PerUser, InAll int
	// AttachWithin is how long a waiting terminal can be attached.
	AttachWithin time.Duration
	// Idle ends a terminal nothing was typed in; the page is warned IdleWarn before.
	Idle, IdleWarn time.Duration
	// Max ends any terminal; the page is warned at each of MaxWarns before.
	Max      time.Duration
	MaxWarns [2]time.Duration
	// Check is how often the session and the role are looked at again.
	Check time.Duration
}

// DefaultLimits are plan 0047's.
func DefaultLimits() Limits {
	return Limits{PerUser: 2, InAll: 4, AttachWithin: 30 * time.Second, Idle: 15 * time.Minute, IdleWarn: time.Minute,
		Max: time.Hour, MaxWarns: [2]time.Duration{5 * time.Minute, time.Minute}, Check: 30 * time.Second}
}

// Agent is the local agent's duplex call.
type Agent interface {
	CallDuplex(ctx context.Context, op string, args any, run func(w io.Writer, r *bufio.Reader, result func() (json.RawMessage, error)) error) error
}

// Peeker reads a session without extending it.
type Peeker interface {
	PeekSession(ctx context.Context, publicID string) (*auth.Session, error)
}

// Ender ends what a terminal left behind (exec_end).
type Ender interface {
	ExecEnd(ctx context.Context, a agentops.ExecEndArgs) (agentops.ExecEndResult, error)
}

// Config is what Terminals needs.
type Config struct {
	DB       *store.Store
	Registry *Registry
	// Target is the running container a terminal of the app opens in.
	Target   func(ctx context.Context, ref, instance string) (service int64, container string, err error)
	Agent    Agent
	Sessions Peeker
	Ender    Ender
	// Host is the shell on the server (nil: none), Codes what its code is checked with.
	Host       *Host
	Codes      Coder
	HostLimits Limits
	Log        *slog.Logger
	Now        func() time.Time
	Limits     Limits
}

// Terminals opens, runs and ends the web terminals.
type Terminals struct {
	c         Config
	keys      attachKeys
	unwritten sync.Map // terminal id to unwritten
}

// New returns Terminals; a zero Now and Limits are the clock and DefaultLimits.
func New(c Config) *Terminals {
	if c.Now == nil {
		c.Now = time.Now
	}
	if c.Limits == (Limits{}) {
		c.Limits = DefaultLimits()
	}
	if c.HostLimits == (Limits{}) {
		c.HostLimits = DefaultHostLimits()
	}
	if c.Log == nil {
		c.Log = slog.New(slog.DiscardHandler)
	}
	if c.Registry == nil {
		c.Registry = &Registry{}
	}
	return &Terminals{c: c}
}

func newID() string {
	b := make([]byte, 18) // 24 characters of base64
	_, _ = rand.Read(b)
	return base64.RawURLEncoding.EncodeToString(b)
}

// open writes the waiting row of a new terminal.
func (t *Terminals) open(ctx context.Context, actor actions.Actor, ref, instance string) (string, error) {
	user, err := strconv.ParseInt(actor.ID(), 10, 64)
	if err != nil || actor.Kind() != actions.KindUser || !actor.Admin() || actor.SessionID() == "" {
		return "", &actions.DeniedError{Reason: "a terminal is for a signed-in admin"}
	}
	service, container, err := t.c.Target(ctx, ref, instance)
	if err != nil {
		return "", err
	}
	id, now, l := newID(), t.c.Now(), t.c.Limits
	err = t.c.DB.WriteTx(ctx, func(tx *sql.Tx) error {
		if err := t.settle(ctx, tx); err != nil {
			return err
		}
		// What was never attached holds no place.
		if _, err := tx.ExecContext(ctx, `UPDATE terminal_sessions SET state = 'ended', ended_at = ?, end_reason = ? WHERE state = 'waiting' AND created_at < ?`,
			now.Unix(), NotOpened, now.Add(-l.AttachWithin).Unix()); err != nil {
			return err
		}
		var all, mine int
		if err := tx.QueryRowContext(ctx, `SELECT count(*), ifnull(sum(user_id = ?), 0) FROM terminal_sessions WHERE state <> 'ended' AND kind = 'container'`, user).Scan(&all, &mine); err != nil {
			return err
		}
		switch {
		case mine >= l.PerUser:
			return actions.Conflict("you have %d terminals open already, which is the most for one person: end one first", mine)
		case all >= l.InAll:
			return actions.Conflict("%d terminals are open already, which is the most at once: end one first", all)
		}
		_, err := tx.ExecContext(ctx, `INSERT INTO terminal_sessions(public_id, kind, user_id, session_ref, service_id, target, instance, container_id, created_at)
			VALUES (?, 'container', ?, ?, ?, ?, ?, ?, ?)`, id, user, actor.SessionID(), service, ref, instance, container, now.Unix())
		return err
	})
	if err != nil {
		return "", err
	}
	return id, nil
}

// ErrGone is a terminal that cannot be attached: unknown, used, too old or another session's.
var ErrGone = errors.New("terminal: there is no such terminal to open")

// Pending is a claimed terminal whose socket is not yet served. Call Run once.
type Pending struct {
	t         *Terminals
	info      Info
	container string
	host      bool // the shell on the server
	opened    time.Time
}

// Claim takes a waiting terminal of this session, once, for who has its attach key.
func (t *Terminals) Claim(ctx context.Context, id, key string, s *auth.Session) (*Pending, error) {
	if s == nil || s.Role != actions.RoleAdmin || !agentops.ValidMarkerID(id) || !t.keyFits(id, key) {
		return nil, ErrGone
	}
	now := t.c.Now()
	p := &Pending{t: t, info: Info{ID: id, Session: s.PublicID, User: s.UserID}, opened: now}
	err := t.c.DB.WriteTx(ctx, func(tx *sql.Tx) error {
		var service sql.NullInt64
		err := tx.QueryRowContext(ctx, `UPDATE terminal_sessions SET state = 'open', opened_at = ?
			WHERE public_id = ? AND state = 'waiting' AND session_ref = ? AND user_id = ? AND created_at >= ?
			RETURNING service_id, container_id, kind = 'host'`, now.Unix(), id, s.PublicID, s.UserID, now.Add(-t.c.Limits.AttachWithin).Unix()).Scan(&service, &p.container, &p.host)
		p.info.Service = service.Int64
		return err
	})
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrGone
	}
	if err != nil {
		return nil, err
	}
	t.forgetKey(id)
	return p, nil
}

// unwritten is an end that could not be recorded, as with a full disk.
type unwritten struct {
	why         Reason
	mayStillRun bool
	at          time.Time
}

// settle records the ends that could not be written, in the transaction that is about to
// count what is open: such a row would else hold its place until the next start.
func (t *Terminals) settle(ctx context.Context, tx *sql.Tx) (err error) {
	t.unwritten.Range(func(id, v any) bool {
		u := v.(unwritten)
		var res sql.Result
		res, err = tx.ExecContext(ctx, `UPDATE terminal_sessions SET state = 'ended', ended_at = ?, end_reason = ?, may_still_run = (? AND kind = 'container') WHERE public_id = ? AND state <> 'ended'`,
			u.at.Unix(), u.why, u.mayStillRun, id)
		if err != nil {
			return false
		}
		// Forgotten once a later look finds it written: this transaction may still fail.
		if n, _ := res.RowsAffected(); n == 0 {
			t.unwritten.Delete(id)
		}
		return true
	})
	return err
}

// finish writes how a terminal ended; one that has ended keeps its first reason.
func (t *Terminals) finish(ctx context.Context, id string, why Reason, mayStillRun bool) {
	ctx = context.WithoutCancel(ctx) // a client that hung up must not leave the row open
	err := t.c.DB.WriteTx(ctx, func(tx *sql.Tx) error {
		// Only a shell in a container can be said to outlive its end: the server's is systemd's to end.
		_, err := tx.ExecContext(ctx, `UPDATE terminal_sessions SET state = 'ended', ended_at = ?, end_reason = ?, may_still_run = (? AND kind = 'container') WHERE public_id = ? AND state <> 'ended'`,
			t.c.Now().Unix(), why, mayStillRun, id)
		return err
	})
	if err != nil {
		t.c.Log.Error("the end of a terminal was not recorded", "terminal", id, "err", err)
		t.unwritten.Store(id, unwritten{why, mayStillRun, t.c.Now()})
	}
}

func (t *Terminals) setExec(ctx context.Context, id, execID string) {
	ctx = context.WithoutCancel(ctx)
	err := t.c.DB.WriteTx(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `UPDATE terminal_sessions SET exec_id = ? WHERE public_id = ?`, execID, id)
		return err
	})
	if err != nil {
		t.c.Log.Error("a terminal's exec was not recorded", "terminal", id, "err", err)
	}
}

// endTimeout bounds one exec_end.
const endTimeout = 15 * time.Second

// endLeft asks the agent to end what is left of a terminal opened at opened; false: it may
// still run.
func (t *Terminals) endLeft(ctx context.Context, id, container, execID string, service int64, opened time.Time) bool {
	// The app is gone, and its containers with it.
	if service == 0 || container == "" {
		return true
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), endTimeout)
	defer cancel()
	age := max(int64(t.c.Now().Sub(opened)/time.Second), 1)
	r, err := t.c.Ender.ExecEnd(ctx, agentops.ExecEndArgs{Container: container, Service: service, ID: id, ExecID: execID, AgeSeconds: age})
	if err != nil {
		t.c.Log.Warn("a terminal's processes could not be ended", "terminal", id, "err", agent.CleanText(err.Error(), 200))
		return false
	}
	return r.Ended
}

// CloseOpen runs when the panel starts, before it serves a request: every row that a stop
// or a crash left waiting or open is closed. Shells that were open may still run.
func (t *Terminals) CloseOpen(ctx context.Context) error {
	return t.c.DB.WriteTx(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `UPDATE terminal_sessions SET state = 'ended', ended_at = ?, end_reason = ?,
			may_still_run = (kind = 'container' AND state = 'open') WHERE state <> 'ended'`, t.c.Now().Unix(), PanelRestarted)
		return err
	})
}

// Sweep runs once after a start: it ends the shells of ended terminals that may still run,
// one after another. One that cannot be confirmed waits for the next start.
func (t *Terminals) Sweep(ctx context.Context) {
	type left struct {
		id, container, exec string
		service, opened     int64
	}
	rows, err := t.c.DB.R.QueryContext(ctx, `SELECT public_id, container_id, exec_id, ifnull(service_id, 0), ifnull(opened_at, created_at) FROM terminal_sessions WHERE state = 'ended' AND may_still_run = 1`)
	if err != nil {
		t.c.Log.Error("the left-over terminals cannot be read", "err", err)
		return
	}
	defer func() { _ = rows.Close() }()
	var all []left
	for rows.Next() {
		var l left
		if err := rows.Scan(&l.id, &l.container, &l.exec, &l.service, &l.opened); err != nil {
			t.c.Log.Error("the left-over terminals cannot be read", "err", err)
			return
		}
		all = append(all, l)
	}
	for _, l := range all {
		if ctx.Err() != nil || !t.endLeft(ctx, l.id, l.container, l.exec, l.service, time.Unix(l.opened, 0)) {
			continue
		}
		if err := t.c.DB.WriteTx(ctx, func(tx *sql.Tx) error {
			_, err := tx.ExecContext(ctx, `UPDATE terminal_sessions SET may_still_run = 0 WHERE public_id = ?`, l.id)
			return err
		}); err != nil {
			t.c.Log.Error("an ended terminal was not recorded", "terminal", l.id, "err", err)
		}
	}
}
