package terminal

import (
	"context"
	"database/sql"
	"errors"
	"strings"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/actions"
	"github.com/Docker-Hunterpedia/serverdock/internal/agentops"
)

// The actions of the terminal: open (a waiting row; the socket is attached after it), list
// and end. All three are for a signed-in admin.

// OpenIn is the input of terminal.open. There is no field for a command, a user or a folder.
type OpenIn struct {
	Service  string `json:"service" doc:"<project>/<service>"`
	Instance string `json:"instance,omitempty" doc:"the container of an app that has several, like web.2 or worker.1; default: web.1"`
}

// Validate implements actions.Validator.
func (in OpenIn) Validate() error {
	if len(in.Service) == 0 || len(in.Service) > 200 || len(in.Instance) > 40 {
		return errors.New("service must look like <project>/<service>")
	}
	return nil
}

// OpenOut says where to attach: the WebSocket GET /api/v1/terminals/{id}/attach.
type OpenOut struct {
	ID          string `json:"id"`
	AttachKey   string `json:"attach_key" doc:"sent as the socket's first message, after the byte 8; works once; it is in no list and no log"`
	MaxSeconds  int    `json:"max_seconds" doc:"the longest the terminal lasts"`
	IdleSeconds int    `json:"idle_seconds" doc:"how long without typing ends it"`
}

// OpenHostIn is the input of terminal.open_host. The server's name, typed, is the
// confirmation every destructive action takes; there is no field for a command or an account.
type OpenHostIn struct {
	Code string `json:"code" sd:"secret" doc:"a one-time code from the authenticator, used up by this shell"`
}

// Validate implements actions.Validator.
func (in OpenHostIn) Validate() error {
	if len(in.Code) != 6 || strings.Trim(in.Code, "0123456789") != "" {
		return errors.New("code is the 6 digits of the authenticator")
	}
	return nil
}

// ListIn is the input of terminal.list.
type ListIn struct{}

// Validate implements actions.Validator.
func (ListIn) Validate() error { return nil }

// Row is one terminal in the list. Neither keys nor output are kept.
type Row struct {
	ID          string     `json:"id"`
	Kind        string     `json:"kind" doc:"container or host"`
	User        string     `json:"user"`
	Target      string     `json:"target"`
	Instance    string     `json:"instance,omitempty"`
	State       string     `json:"state" doc:"waiting, open or ended"`
	CreatedAt   time.Time  `json:"created_at"`
	EndedAt     *time.Time `json:"ended_at,omitempty"`
	Reason      string     `json:"reason,omitempty" doc:"why it ended"`
	MayStillRun bool       `json:"may_still_run" doc:"it could not be confirmed that the shell is gone; restart the app to be sure"`
}

// ListOut is the terminals: every one that is not over, and the newest of the others.
type ListOut struct {
	Terminals []Row      `json:"terminals"`
	Shell     ShellState `json:"shell" doc:"the shell on the server"`
}

// EndIn is the input of terminal.end.
type EndIn struct {
	ID string `json:"id"`
}

// Validate implements actions.Validator.
func (in EndIn) Validate() error {
	if !agentops.ValidMarkerID(in.ID) {
		return errors.New("that is not a terminal's id")
	}
	return nil
}

// EndOut answers terminal.end.
type EndOut struct {
	ID string `json:"id"`
}

// listed is how many ended terminals the list shows.
const listed = 50

// RegisterActions adds terminal.open, terminal.open_host, terminal.list and terminal.end.
func RegisterActions(r *actions.Registry, t *Terminals) {
	actions.Register(r, actions.Def[OpenIn, OpenOut]{
		Name: "terminal.open", Summary: "Open a shell in the running container of an app on this server. The answer's id is attached once, within 30 seconds, by the WebSocket GET /api/v1/terminals/{id}/attach. That a terminal was opened is recorded; what is typed or shown is not.",
		Risk: actions.RiskMutate, Scope: actions.ScopeAdmin, Sensitive: true, SessionOnly: true,
		Target: func(in OpenIn) string { return in.Service },
		Execute: func(ctx context.Context, c actions.Call, in OpenIn) (OpenOut, error) {
			id, err := t.open(ctx, c.Actor, in.Service, in.Instance)
			if err != nil {
				return OpenOut{}, err
			}
			l := t.c.Limits
			return OpenOut{ID: id, AttachKey: t.newKey(id), MaxSeconds: int(l.Max / time.Second), IdleSeconds: int(l.Idle / time.Second)}, nil
		},
	})
	actions.Register(r, actions.Def[OpenHostIn, OpenOut]{
		Name: "terminal.open_host", Summary: "Open a shell on the server ServerDock runs on, as the account root chose when turning it on at the server's console. Takes the server's name as the confirmation and a one-time code, each time. The answer's id is attached once, within 30 seconds, by the WebSocket GET /api/v1/terminals/{id}/attach. That a shell was opened is recorded; what is typed or shown is not.",
		Risk: actions.RiskDestructive, Scope: actions.ScopeAdmin, SessionOnly: true, OwnCode: true,
		Target: func(OpenHostIn) string { return t.hostName() },
		Execute: func(ctx context.Context, c actions.Call, in OpenHostIn) (OpenOut, error) {
			id, err := t.openHost(ctx, c.Actor, in.Code)
			if err != nil {
				return OpenOut{}, err
			}
			l := t.c.HostLimits
			return OpenOut{ID: id, AttachKey: t.newKey(id), MaxSeconds: int(l.Max / time.Second), IdleSeconds: int(l.Idle / time.Second)}, nil
		},
	})
	actions.Register(r, actions.Def[ListIn, ListOut]{
		Name: "terminal.list", Summary: "List the terminals that are open and the last ones that were: who opened them, on what, when, and how they ended.",
		Risk: actions.RiskRead, Scope: actions.ScopeAdmin, SessionOnly: true,
		Execute: func(ctx context.Context, _ actions.Call, _ ListIn) (ListOut, error) { return t.list(ctx) },
	})
	actions.Register(r, actions.Def[EndIn, EndOut]{
		Name: "terminal.end", Summary: "End a terminal, of anybody, and the programs that were started in it.",
		Risk: actions.RiskMutate, Scope: actions.ScopeAdmin, SessionOnly: true, RemovesAccess: true,
		Target: func(in EndIn) string { return in.ID },
		Execute: func(ctx context.Context, _ actions.Call, in EndIn) (EndOut, error) {
			return EndOut{ID: in.ID}, t.end(ctx, in.ID)
		},
	})
}

func (t *Terminals) list(ctx context.Context) (ListOut, error) {
	out := ListOut{Terminals: []Row{}, Shell: t.shellState()}
	rows, err := t.c.DB.R.QueryContext(ctx, `SELECT s.public_id, s.kind, u.username, s.target, s.instance, s.state, s.created_at, s.ended_at, ifnull(s.end_reason, ''), s.may_still_run
		FROM terminal_sessions s JOIN users u ON u.id = s.user_id
		WHERE s.state <> 'ended' OR s.id IN (SELECT id FROM terminal_sessions WHERE state = 'ended' ORDER BY id DESC LIMIT ?)
		ORDER BY s.id DESC`, listed)
	if err != nil {
		return out, err
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		var r Row
		var created int64
		var ended sql.NullInt64
		if err := rows.Scan(&r.ID, &r.Kind, &r.User, &r.Target, &r.Instance, &r.State, &created, &ended, &r.Reason, &r.MayStillRun); err != nil {
			return out, err
		}
		r.CreatedAt = time.Unix(created, 0).UTC()
		if ended.Valid {
			e := time.Unix(ended.Int64, 0).UTC()
			r.EndedAt = &e
		}
		out.Terminals = append(out.Terminals, r)
	}
	return out, rows.Err()
}

func (t *Terminals) end(ctx context.Context, id string) error {
	var state string
	err := t.c.DB.R.QueryRowContext(ctx, `SELECT state FROM terminal_sessions WHERE public_id = ?`, id).Scan(&state)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		return actions.NotFound("no such terminal")
	case err != nil:
		return err
	case state == "ended":
		return actions.Conflict("that terminal has ended already")
	}
	if state == "open" && t.c.Registry.EndFor(Of{ID: id}, EndedByAdmin) > 0 {
		return nil // its own goroutine records the end, once the shell is gone
	}
	// Waiting, or a row nothing serves: the sweep of the next start looks after an exec.
	t.finish(ctx, id, EndedByAdmin, state == "open")
	// It may have been attached meanwhile (security S2).
	t.c.Registry.EndFor(Of{ID: id}, EndedByAdmin)
	return nil
}
