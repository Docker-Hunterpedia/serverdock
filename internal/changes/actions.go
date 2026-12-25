package changes

import (
	"context"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"

	"github.com/Docker-Hunterpedia/serverdock/internal/actions"
	"github.com/Docker-Hunterpedia/serverdock/internal/auth"
)

// ListIn is the input of changes.list.
type ListIn struct {
	Brief bool `json:"brief,omitempty" doc:"only how many wait for a decision"`
}

// Validate implements actions.Validator.
func (ListIn) Validate() error { return nil }

// RequestOut is one request.
type RequestOut struct {
	ID        int64  `json:"id"`
	Token     string `json:"token" doc:"the name of the API token that asked, chosen by its owner"`
	Owner     string `json:"owner,omitempty" doc:"the person whose token asked; absent once the token is gone"`
	OwnerRole string `json:"owner_role,omitempty" doc:"admin or member"`
	ReadsLogs bool   `json:"reads_logs,omitempty" doc:"the token that asked may also read logs, which strangers can write to"`
	Action    string `json:"action"`
	Target    string `json:"target"`
	Risk      string `json:"risk" doc:"mutate or destructive"`
	Input     string `json:"input" doc:"the exact input that would run, as JSON text"`
	Reason    string `json:"reason" doc:"text from the AI client, not checked by anyone"`
	State     string `json:"state" doc:"pending, running, done, failed, rejected or expired"`
	CreatedAt string `json:"created_at"`
	ExpiresAt string `json:"expires_at"`
	DecidedAt string `json:"decided_at,omitempty"`
	Job       int64  `json:"job,omitempty"`
	Result    string `json:"result,omitempty"`
	// Only for a pending one:
	Plan    *Plan  `json:"plan,omitempty"`
	Digest  string `json:"digest,omitempty" doc:"stands for what is shown here; changes.approve needs it"`
	Blocked string `json:"blocked,omitempty" doc:"why it can't be approved any more"`
	Confirm string `json:"confirm,omitempty" doc:"what the person has to type to approve it (a destructive action)"`
}

// ListOut is the output of changes.list.
type ListOut struct {
	Pending  int          `json:"pending" doc:"how many wait for a decision"`
	Requests []RequestOut `json:"requests" doc:"the waiting ones, then the newest 20 decided or expired ones"`
}

// ApproveIn is the input of changes.approve.
type ApproveIn struct {
	ID      int64  `json:"id"`
	Digest  string `json:"digest" doc:"from changes.list: what the person saw"`
	Confirm string `json:"confirm,omitempty" doc:"the exact target, for a destructive action"`
}

// Validate implements actions.Validator.
func (in ApproveIn) Validate() error {
	if b, err := hex.DecodeString(in.Digest); err != nil || len(b) != 32 {
		return errors.New("digest must be the one changes.list gave")
	}
	return RejectIn{in.ID}.Validate()
}

// RejectIn is the input of changes.reject.
type RejectIn struct {
	ID int64 `json:"id"`
}

// Validate implements actions.Validator.
func (in RejectIn) Validate() error {
	if in.ID < 1 {
		return errors.New("id must be a request's id")
	}
	return nil
}

// DecisionOut is the output of changes.approve and changes.reject.
type DecisionOut struct {
	ID     int64  `json:"id"`
	State  string `json:"state" doc:"done (it ran; result says what that means), failed or rejected"`
	Result string `json:"result,omitempty"`
	Job    int64  `json:"job,omitempty"`
}

func (s *Service) list(ctx context.Context, actor actions.Actor, brief bool) (ListOut, error) {
	out := ListOut{Requests: []RequestOut{}}
	if brief {
		return out, s.DB.R.QueryRowContext(ctx, `SELECT COUNT(*) FROM change_requests WHERE state = 'pending' AND expires_at > ?`, s.Now().Unix()).Scan(&out.Pending)
	}
	rows, err := s.DB.R.QueryContext(ctx, `SELECT * FROM (SELECT `+cols+` FROM change_requests WHERE state IN ('pending', 'running') ORDER BY id DESC LIMIT ?)
		UNION ALL SELECT * FROM (SELECT `+cols+` FROM change_requests WHERE state NOT IN ('pending', 'running') ORDER BY id DESC LIMIT ?)`, maxPending*2, listSettled)
	if err != nil {
		return out, err
	}
	defer rows.Close()
	var rs, old []request
	for rows.Next() {
		r, err := s.scan(rows)
		if err != nil {
			return out, err
		}
		if r.state == Pending || r.state == Running {
			rs = append(rs, r)
		} else {
			old = append(old, r)
		}
	}
	if err := rows.Err(); err != nil {
		return out, err
	}
	rows.Close()
	for _, r := range append(rs, old...) {
		o := RequestOut{ID: r.id, Token: r.tokenName, Action: r.action, Target: r.target, Risk: r.risk, Input: r.input, Reason: r.note, State: r.state,
			CreatedAt: unixText(r.created), ExpiresAt: unixText(r.expires), Job: r.job.Int64, Result: r.result}
		if r.token.Valid {
			if o.Owner, o.OwnerRole, o.ReadsLogs, err = s.owner(ctx, r.token.Int64); err != nil {
				return out, err
			}
		}
		if r.decided.Valid {
			o.DecidedAt = unixText(r.decided.Int64)
		}
		if r.state == Pending {
			out.Pending++
			p, why, err := s.look(ctx, actor, r)
			if err != nil { // one that can't be read must not hide the others
				s.Log.Error("a change request could not be described", "request", r.id, "err", err.Error())
				p, why = Plan{Title: title(r.action, r.target)}, "its details could not be read; try again"
			}
			if p.Lines == nil {
				p.Lines = []Line{}
			}
			o.Plan, o.Blocked = &p, why
			if why == "" {
				o.Digest = digest(r, p)
			}
			if r.risk == actions.RiskDestructive.String() {
				o.Confirm = r.target
			}
		}
		out.Requests = append(out.Requests, o)
	}
	return out, nil
}

// owner is who a token belongs to, what he is, and whether the token may read logs.
func (s *Service) owner(ctx context.Context, token int64) (name, role string, logs bool, err error) {
	var scope string
	err = s.DB.R.QueryRowContext(ctx, `SELECT COALESCE(u.removed_name, u.username) || CASE WHEN u.removed_at IS NULL THEN '' ELSE ' (removed)' END, u.scope, t.can_read_logs
		FROM api_tokens t JOIN users u ON u.id = t.user_id WHERE t.id = ?`, token).Scan(&name, &scope, &logs)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		return "", "", false, nil
	case err != nil:
		return "", "", false, err
	}
	return name, auth.RoleName(auth.RoleOf(scope)), logs, nil
}

// Register adds the actions a person decides with. Asking is no action: it is a tool of the MCP
// server, for a token that may.
func Register(r *actions.Registry, s *Service) {
	target := func(id int64) string { return fmt.Sprintf("change request %d", id) }
	actions.Register(r, actions.Def[ListIn, ListOut]{
		Name: "changes.list", Summary: "The changes AI clients asked for: what would run, what it changes, and what became of the decided ones.",
		Risk: actions.RiskRead, Scope: actions.ScopeAdmin, SessionOnly: true,
		Execute: func(ctx context.Context, c actions.Call, in ListIn) (ListOut, error) {
			return s.list(ctx, c.Actor, in.Brief)
		},
	})
	actions.Register(r, actions.Def[ApproveIn, DecisionOut]{
		Name: "changes.approve", Summary: "Approve a change an AI client asked for, and run it with your own rights and confirmation. Refused when anything about it changed since changes.list showed it.",
		Risk: actions.RiskMutate, Scope: actions.ScopeAdmin, SessionOnly: true, Target: func(in ApproveIn) string { return target(in.ID) },
		Execute: func(ctx context.Context, c actions.Call, in ApproveIn) (DecisionOut, error) {
			return s.approve(ctx, c, in)
		},
	})
	actions.Register(r, actions.Def[RejectIn, DecisionOut]{
		Name: "changes.reject", Summary: "Reject a change an AI client asked for. Nothing runs.",
		Risk: actions.RiskMutate, Scope: actions.ScopeAdmin, SessionOnly: true, Target: func(in RejectIn) string { return target(in.ID) },
		Execute: func(ctx context.Context, c actions.Call, in RejectIn) (DecisionOut, error) {
			return s.reject(ctx, c, in.ID)
		},
	})
}
