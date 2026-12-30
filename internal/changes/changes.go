// Package changes keeps the change requests of AI clients (plan 0038, ADR 0006): an MCP client
// with a token that may ask describes a change; an admin sees exactly what would run and
// approves or rejects it in the panel. Asking never runs anything: the request holds data, and
// only an approval, with the approving person's own rights and confirmation, invokes the action.
package changes

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/Docker-Hunterpedia/serverdock/internal/actions"
	"github.com/Docker-Hunterpedia/serverdock/internal/agent"
	"github.com/Docker-Hunterpedia/serverdock/internal/audit"
	"github.com/Docker-Hunterpedia/serverdock/internal/auth"
	"github.com/Docker-Hunterpedia/serverdock/internal/bundle"
	"github.com/Docker-Hunterpedia/serverdock/internal/deploy"
	"github.com/Docker-Hunterpedia/serverdock/internal/store"
)

// Limits.
const (
	maxPending  = 20
	maxPerOwner = 5 // one person's, however many tokens he makes
	keepFor     = time.Hour
	keepSettled = 200
	listSettled = 20
	maxReason   = 1000
	maxInput    = 16 << 10
)

// States of a request.
const (
	Pending  = "pending"
	Running  = "running"
	Done     = "done"
	Failed   = "failed"
	Rejected = "rejected"
	Expired  = "expired"
)

// Askable are the actions a client may ask for. Each is about one service, and none has a
// secret in its input: the input is stored and shown (a test holds both).
var Askable = []string{
	"backups.run", "builds.cancel", "builds.start", "cron.run", "cron.stop", "deploys.cancel", "services.delete", "services.deploy",
	"services.redeploy", "services.restart", "services.rollback", "services.set_maintenance", "services.set_resources",
	"services.start", "services.stop",
}

func askable(name string) bool {
	for _, a := range Askable {
		if a == name {
			return true
		}
	}
	return false
}

// Registry is what this package needs of the action registry.
type Registry interface {
	Check(name string, raw json.RawMessage) (actions.Checked, error)
	Authorize(ctx context.Context, actor actions.Actor, name string, raw json.RawMessage, opts actions.Options) error
	Invoke(ctx context.Context, actor actions.Actor, name string, raw json.RawMessage, opts actions.Options) (actions.Result, error)
	Lookup(name string) (actions.Info, bool)
	WritesClosed() bool
}

// Service keeps the requests.
type Service struct {
	DB  *store.Store
	Reg Registry
	Log *slog.Logger
	Now func() time.Time

	rd *bundle.Redactor
}

// New returns the service and settles what a stopped process left running.
func New(ctx context.Context, db *store.Store, reg Registry, log *slog.Logger, now func() time.Time) (*Service, error) {
	if now == nil {
		now = time.Now
	}
	s := &Service{DB: db, Reg: reg, Log: log, Now: now, rd: bundle.NewRedactor(nil)}
	var left int
	if err := db.R.QueryRowContext(ctx, `SELECT COUNT(*) FROM change_requests WHERE state = 'running'`).Scan(&left); err != nil || left == 0 {
		return s, err
	}
	return s, db.WriteTx(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `UPDATE change_requests SET state = 'failed', result = 'ServerDock stopped while it ran this; check the service' WHERE state = 'running'`)
		return err
	})
}

// request is a row.
type request struct {
	id                                           int64
	token                                        sql.NullInt64
	tokenName, action, target, risk, input, note string
	service                                      int64
	state                                        string
	created, expires                             int64
	decided, job                                 sql.NullInt64
	result                                       string
	readsLogs                                    bool // as the asking token was when it asked
}

const cols = `id, token_id, token_name, action, target, service_id, risk, input_json, reason, state, created_at, expires_at, decided_at, job_id, result, reads_logs`

type scanner interface{ Scan(...any) error }

// scan reads a row. A pending request past its hour is expired, whether or not it was written.
func (s *Service) scan(row scanner) (request, error) {
	var r request
	err := row.Scan(&r.id, &r.token, &r.tokenName, &r.action, &r.target, &r.service, &r.risk, &r.input, &r.note, &r.state, &r.created, &r.expires, &r.decided, &r.job, &r.result, &r.readsLogs)
	if r.state == Pending && s.Now().Unix() >= r.expires {
		r.state = Expired
	}
	return r, err
}

func (s *Service) get(ctx context.Context, id int64) (request, error) {
	r, err := s.scan(s.DB.R.QueryRowContext(ctx, `SELECT `+cols+` FROM change_requests WHERE id = ?`, id))
	if errors.Is(err, sql.ErrNoRows) {
		return r, actions.NotFound("no such request")
	}
	return r, err
}

// ---- asking ----

// CanPropose reports whether a token may ask for changes, as the database says now.
func (s *Service) CanPropose(ctx context.Context, token int64) (bool, error) {
	a, err := s.mayAsk(ctx, s.DB.R, token)
	return err == nil && a.why == "", err
}

type querier interface {
	QueryRowContext(ctx context.Context, q string, args ...any) *sql.Row
}

// asking is a token that wants to ask: its name, its owner and, when it may not (any more), why.
type asking struct {
	name, why string
	owner     int64
	role      actions.Role // the owner's, as it is now
	logs      bool         // it may also read logs
}

func (s *Service) mayAsk(ctx context.Context, q querier, token int64) (a asking, err error) {
	var scope, userScope string
	var can bool
	var expires int64
	var revoked sql.NullInt64
	var canSignIn bool // as VerifyToken asks: a token is worth nothing while its owner cannot sign in
	err = q.QueryRowContext(ctx, `SELECT t.name, t.scope, t.can_propose, t.can_read_logs, t.expires_at, t.revoked_at, t.user_id, COALESCE(u.scope, ''),
		u.password_hash IS NOT NULL AND u.totp_confirmed_at IS NOT NULL FROM api_tokens t JOIN users u ON u.id = t.user_id WHERE t.id = ?`, token).
		Scan(&a.name, &scope, &can, &a.logs, &expires, &revoked, &a.owner, &userScope, &canSignIn)
	a.role = auth.RoleOf(userScope)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		a.why, err = "its token no longer exists", nil
	case err != nil:
	case revoked.Valid:
		a.why = "its token was revoked"
	case s.Now().Unix() >= expires:
		a.why = "its token has expired"
	case !canSignIn || a.role == 0:
		a.why = "the owner of its token cannot sign in"
	case !can || scope != "read":
		a.why = "its token may not ask for changes"
	}
	return a, err
}

// member refuses what a member's token may not ask for, although a request may name it: a commit
// (builds.start refuses it to the member himself, and an admin's approval must not bring it in).
func member(action string, input json.RawMessage) error {
	var in struct {
		Commit string `json:"commit"`
	}
	if action != "builds.start" {
		return nil
	}
	if err := json.Unmarshal(input, &in); err != nil {
		return err
	}
	if in.Commit != "" {
		return &actions.DeniedError{Reason: deploy.MemberCommitMessage}
	}
	return nil
}

// fromLogs refuses what a token that reads logs may not ask for. Log text is written by
// strangers and can steer such a client: it gets to name no image to run, no commit to build
// (it can be a fork's) and nothing to delete (plan 0047). The branch's newest commit may be
// asked for.
func fromLogs(action string, input json.RawMessage) error {
	var in struct {
		ImageRef *string `json:"image_ref"`
		Commit   string  `json:"commit"`
	}
	switch action {
	case "services.delete":
	case "services.deploy", "builds.start":
		if err := json.Unmarshal(input, &in); err != nil {
			return err
		}
		if in.ImageRef == nil && in.Commit == "" {
			return nil
		}
	default:
		return nil
	}
	return &actions.DeniedError{Reason: "a token that reads logs cannot ask to delete a service, to deploy another image or to build a commit it names; a person does that in the panel"}
}

// ProposeIn is the input of the MCP tool propose_change.
type ProposeIn struct {
	Action string          `json:"action" doc:"one of the actions that describe_change lists"`
	Input  json.RawMessage `json:"input" sd:"audit" doc:"the action's input, an object as describe_change shows it"`
	Reason string          `json:"reason" doc:"why, in one to three sentences, for the person who decides (at most 1000 characters)"`
}

// ProposeOut is what the client gets back.
type ProposeOut struct {
	Status    string `json:"status"`
	Request   int64  `json:"request"`
	ExpiresAt string `json:"expires_at"`
	Summary   Plan   `json:"summary"`
	Note      string `json:"note"`
}

const askedNote = "Nothing has changed. An admin has to approve this in the ServerDock panel, under Change requests. Ask describe_change with this request number for its state."

// Propose stores a request. It never runs the action, and has no way to.
func (s *Service) Propose(ctx context.Context, token int64, in ProposeIn) (ProposeOut, error) {
	if s.Reg.WritesClosed() {
		return ProposeOut{}, actions.Unavailable(actions.ErrWritesClosed)
	}
	if !askable(in.Action) {
		return ProposeOut{}, actions.InvalidInput("this action can't be asked for; describe_change lists the ones that can")
	}
	if len(in.Input) > maxInput {
		return ProposeOut{}, actions.InvalidInput("the input is too large")
	}
	c, err := s.Reg.Check(in.Action, in.Input)
	if err != nil {
		return ProposeOut{}, err
	}
	if len(c.Input) > maxInput {
		return ProposeOut{}, actions.InvalidInput("the input is too large")
	}
	if err := s.plainInput(c.Input); err != nil {
		return ProposeOut{}, err
	}
	reason := strings.TrimSpace(agent.CleanLogText(in.Reason, 4*maxReason))
	if reason == "" {
		return ProposeOut{}, actions.InvalidInput("reason is required: the person who decides needs to know why")
	}
	if utf8.RuneCountInString(reason) > maxReason {
		return ProposeOut{}, actions.InvalidInput("reason can have at most %d characters", maxReason)
	}
	if reason = s.rd.Text(reason); utf8.RuneCountInString(reason) > maxReason {
		reason = string([]rune(reason)[:maxReason])
	}
	// Read with the client's own rights: it gets nothing back that it could not read.
	asker, err := s.mayAsk(ctx, s.DB.R, token)
	if err != nil {
		return ProposeOut{}, err
	}
	if asker.why != "" {
		return ProposeOut{}, actions.Conflict("this token can't ask for changes: %s", asker.why)
	}
	if asker.logs {
		if err := fromLogs(in.Action, c.Input); err != nil {
			return ProposeOut{}, err
		}
	}
	if asker.role == actions.RoleMember {
		if err := member(in.Action, c.Input); err != nil {
			return ProposeOut{}, err
		}
	}
	service, plan, err := s.plan(ctx, actions.MCPActor(strconv.FormatInt(token, 10), asker.role), in.Action, c.Input)
	if err != nil {
		return ProposeOut{}, err
	}
	now := s.Now()
	out := ProposeOut{Status: "pending_approval", Summary: plan, Note: askedNote}
	expires := now.Add(keepFor).Unix()
	err = s.DB.WriteTx(ctx, func(tx *sql.Tx) error {
		a, err := s.mayAsk(ctx, tx, token)
		if err != nil {
			return err
		}
		if a.why != "" {
			return actions.Conflict("this token can't ask for changes: %s", a.why)
		}
		if _, err := tx.ExecContext(ctx, `UPDATE change_requests SET state = 'expired' WHERE state = 'pending' AND expires_at <= ?`, now.Unix()); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `DELETE FROM change_requests WHERE state NOT IN ('pending', 'running') AND id NOT IN
			(SELECT id FROM change_requests WHERE state NOT IN ('pending', 'running') ORDER BY id DESC LIMIT ?)`, keepSettled); err != nil {
			return err
		}
		// The same question again is the same request.
		err = tx.QueryRowContext(ctx, `SELECT id, expires_at FROM change_requests WHERE state = 'pending' AND token_id = ? AND service_id = ? AND action = ? AND input_json = ?`,
			token, service, in.Action, string(c.Input)).Scan(&out.Request, &expires)
		if !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		var all, mine int
		if err := tx.QueryRowContext(ctx, `SELECT COUNT(*), ifnull(SUM(token_id IN (SELECT id FROM api_tokens WHERE user_id = ?)), 0)
			FROM change_requests WHERE state = 'pending'`, a.owner).Scan(&all, &mine); err != nil {
			return err
		}
		if mine >= maxPerOwner || all >= maxPending {
			return actions.Conflict("too many requests are waiting for a decision (at most %d of one person, %d in all); wait until some are decided", maxPerOwner, maxPending)
		}
		res, err := tx.ExecContext(ctx, `INSERT INTO change_requests(token_id, token_name, action, target, service_id, risk, input_json, reason, state, created_at, expires_at, reads_logs)
			VALUES (?, ?, ?, ?, ?, ?, ?, ?, 'pending', ?, ?, ?)`, token, a.name, in.Action, c.Target, service, c.Info.Risk.String(), string(c.Input), reason, now.Unix(), expires, a.logs)
		if err != nil {
			return err
		}
		out.Request, err = res.LastInsertId()
		return err
	})
	out.ExpiresAt = unixText(expires)
	return out, err
}

// plainInput refuses text that a person would not see as it is, and what looks like a secret:
// the input is stored, shown and later run as it stands.
func (s *Service) plainInput(raw json.RawMessage) error {
	var v any
	if err := json.Unmarshal(raw, &v); err != nil {
		return err
	}
	var walk func(any) error
	walk = func(v any) error {
		switch x := v.(type) {
		case string:
			if agent.CleanLogText(x, maxInput) != x || strings.ContainsAny(x, "\r\n") {
				return actions.InvalidInput("the input has characters that can't be shown")
			}
			if s.rd.Text(x) != x {
				return actions.InvalidInput("the input looks like it holds a password or a token; a request can't carry one")
			}
		case []any:
			for _, e := range x {
				if err := walk(e); err != nil {
					return err
				}
			}
		case map[string]any:
			for _, e := range x {
				if err := walk(e); err != nil {
					return err
				}
			}
		}
		return nil
	}
	return walk(v)
}

// DescribeIn is the input of the MCP tool describe_change.
type DescribeIn struct {
	Action  string `json:"action,omitempty" doc:"an action: what it does and its input. Leave both out for the list of actions that can be asked for"`
	Request int64  `json:"request,omitempty" doc:"a request of yours: its state"`
}

// AskableOut is an action a client may ask for.
type AskableOut struct {
	Action  string         `json:"action"`
	Summary string         `json:"summary"`
	Risk    string         `json:"risk"`
	Input   map[string]any `json:"input_schema,omitempty"`
}

// StateOut is the state of a client's own request.
type StateOut struct {
	Request int64  `json:"request"`
	Action  string `json:"action"`
	Target  string `json:"target"`
	State   string `json:"state"`
	Result  string `json:"result,omitempty"`
}

// DescribeOut is the output of describe_change: one of its fields is set.
type DescribeOut struct {
	Actions []AskableOut `json:"actions,omitempty"`
	Request *StateOut    `json:"request,omitempty"`
}

// Describe lists the actions a client may ask for, one with its input, or its own request.
func (s *Service) Describe(ctx context.Context, token int64, in DescribeIn) (DescribeOut, error) {
	if in.Request != 0 {
		r, err := s.get(ctx, in.Request)
		if err == nil && (!r.token.Valid || r.token.Int64 != token) {
			err = actions.NotFound("no such request")
		}
		if err != nil {
			return DescribeOut{}, err
		}
		o := &StateOut{Request: r.id, Action: r.action, Target: r.target, State: r.state}
		switch r.state { // an action's error can say more than a read token may know
		case Done:
			o.Result = r.result
		case Failed:
			o.Result = "it did not work; the person who approved it can see why"
		}
		return DescribeOut{Request: o}, nil
	}
	if in.Action != "" && !askable(in.Action) {
		return DescribeOut{}, actions.InvalidInput("this action can't be asked for; leave action out for the list")
	}
	var out DescribeOut
	for _, name := range Askable {
		if in.Action != "" && in.Action != name {
			continue
		}
		info, ok := s.Reg.Lookup(name)
		if !ok {
			continue
		}
		o := AskableOut{Action: name, Summary: info.Summary, Risk: info.Risk.String()}
		if in.Action != "" {
			schema, err := actions.SchemaOf(info.InputType)
			if err != nil {
				return DescribeOut{}, err
			}
			o.Input = schema
		}
		out.Actions = append(out.Actions, o)
	}
	return out, nil
}

// ---- deciding ----

// digest binds an approval to what the person saw: the action, its input, which service it is
// about, the plan shown and the settings behind it. What changes by itself (Plan.State) is not part of it.
func digest(r request, p Plan) string {
	b, _ := json.Marshal(struct {
		Request int64
		Action  string
		Input   string
		Service int64
		Title   string
		Lines   []Line
		Config  string
	}{r.id, r.action, r.input, r.service, p.Title, p.Lines, p.config})
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

// look reads a pending request's plan as it is now, and why it can't be approved, if so.
func (s *Service) look(ctx context.Context, actor actions.Actor, r request) (Plan, string, error) {
	why := "its token no longer exists"
	if r.token.Valid {
		var err error
		a, err := s.mayAsk(ctx, s.DB.R, r.token.Int64)
		if err != nil {
			return Plan{}, "", err
		}
		why = a.why
	}
	service, p, err := s.plan(ctx, actor, r.action, json.RawMessage(r.input))
	switch {
	case errors.Is(err, actions.ErrNotFound):
		return Plan{Title: title(r.action, r.target)}, "what it is about no longer exists", nil
	case errors.Is(err, actions.ErrConflict):
		// The plan itself says why it can't be done any more.
		return Plan{Title: title(r.action, r.target)}, err.Error(), nil
	case err != nil:
		return Plan{}, "", err
	case service != r.service:
		return p, "that name means another app now than when this was asked", nil
	}
	return p, why, nil
}

// approve runs a request as the person who approves it.
func (s *Service) approve(ctx context.Context, c actions.Call, in ApproveIn) (DecisionOut, error) {
	r, err := s.get(ctx, in.ID)
	if err != nil {
		return DecisionOut{}, err
	}
	if r.state != Pending {
		return DecisionOut{}, actions.Conflict("this request is %s already", stateWord(r.state))
	}
	p, why, err := s.look(ctx, c.Actor, r)
	if err != nil {
		return DecisionOut{}, err
	}
	if why != "" {
		return DecisionOut{}, actions.Conflict("this can't be approved: %s", why)
	}
	if digest(r, p) != in.Digest {
		return DecisionOut{}, actions.ConflictCode("changed", "something changed since you opened this request. Look at it again before you approve it")
	}
	// The confirmation is what the person typed, never something the server fills in.
	raw, opts := json.RawMessage(r.input), actions.Options{Confirm: in.Confirm, RequestID: c.RequestID}
	if p.volumes != nil { // the volumes in the plan the digest covers, not ones the client named
		var fields map[string]any
		if err := json.Unmarshal(raw, &fields); err != nil {
			return DecisionOut{}, err
		}
		fields["volumes"] = p.volumes
		if raw, err = json.Marshal(fields); err != nil {
			return DecisionOut{}, err
		}
	}
	if err := s.Reg.Authorize(ctx, c.Actor, r.action, raw, opts); err != nil {
		return DecisionOut{}, err
	}
	if err := s.move(ctx, r.id, Pending, Running, c.Actor.ID(), "", 0); err != nil {
		return DecisionOut{}, err
	}
	res, err := s.Reg.Invoke(ctx, c.Actor, r.action, raw, opts)
	// Whatever happens to the caller now, the outcome is written.
	sctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
	defer cancel()
	var de *actions.DeniedError
	if errors.As(err, &de) && de.Code != "" { // a fresh code or the name is needed: nothing ran, so it can be tried again
		return DecisionOut{}, errors.Join(err, s.move(sctx, r.id, Running, Pending, "", "", 0))
	}
	out := DecisionOut{ID: r.id, State: Done}
	if err != nil && !(errors.Is(err, audit.ErrAuditOutcome) && res.Out != nil) {
		out.State, out.Result = Failed, s.errText(err, c.RequestID)
	} else {
		out.Result, out.Job = said(res.Out)
	}
	if err := s.move(sctx, r.id, Running, out.State, c.Actor.ID(), out.Result, out.Job); err != nil {
		// It ran. Say so, whatever the list will show.
		s.Log.Error("the result of an approved change could not be recorded", "request", r.id, "err", err.Error())
	}
	return out, nil
}

func (s *Service) reject(ctx context.Context, c actions.Call, id int64) (DecisionOut, error) {
	r, err := s.get(ctx, id)
	if err != nil {
		return DecisionOut{}, err
	}
	if r.state != Pending {
		return DecisionOut{}, actions.Conflict("this request is %s already", stateWord(r.state))
	}
	return DecisionOut{ID: id, State: Rejected}, s.move(ctx, id, Pending, Rejected, c.Actor.ID(), "", 0)
}

// move changes a request's state, only from the state the caller saw.
func (s *Service) move(ctx context.Context, id int64, from, to, by, result string, job int64) error {
	return s.DB.WriteTx(ctx, func(tx *sql.Tx) error {
		now := s.Now().Unix()
		q := `UPDATE change_requests SET state = ?, decided_at = ?, decided_by = ?, result = ?, job_id = ? WHERE id = ? AND state = ?`
		args := []any{to, now, by, result, sql.NullInt64{Int64: job, Valid: job > 0}, id, from}
		if to == Pending {
			args[1], args[2] = nil, nil
		}
		if from == Pending {
			q += ` AND expires_at > ?`
			args = append(args, now)
		}
		res, err := tx.ExecContext(ctx, q, args...)
		if err != nil {
			return err
		}
		if n, err := res.RowsAffected(); err != nil || n != 1 {
			return errors.Join(err, actions.Conflict("this request was decided or expired in the meantime"))
		}
		return nil
	})
}

func (s *Service) errText(err error, requestID string) string {
	var de *actions.DeniedError
	switch {
	case errors.As(err, &de):
		return "refused: " + de.Reason
	case errors.Is(err, actions.ErrInvalidInput), errors.Is(err, actions.ErrNotFound), errors.Is(err, actions.ErrConflict), errors.Is(err, actions.ErrUnavailable), errors.Is(err, actions.ErrRateLimited):
		return s.rd.Text(agent.CleanText(strings.TrimPrefix(err.Error(), "actions: "), 500))
	case errors.Is(err, audit.ErrAuditUnavailable):
		return "the audit log is not writable, so nothing was done"
	}
	s.Log.Error("an approved change failed", "request_id", requestID, "err", err.Error())
	return "it failed; see the server log (request id " + requestID + ")"
}

func stateWord(state string) string {
	switch state {
	case Running:
		return "being carried out"
	case Done, Failed:
		return "decided"
	}
	return state
}

func unixText(t int64) string { return time.Unix(t, 0).UTC().Format(time.RFC3339) }

func title(action, target string) string {
	verb := map[string]string{
		"backups.run": "Back up %s now", "builds.cancel": "Cancel a build of %s", "builds.start": "Build and deploy %s", "cron.run": "Run a scheduled job of %s now",
		"cron.stop": "Stop a scheduled job of %s", "deploys.cancel": "Cancel a deploy of %s", "services.delete": "Delete %s", "services.deploy": "Deploy %s",
		"services.redeploy": "Redeploy %s", "services.restart": "Restart %s", "services.rollback": "Roll back %s",
		"services.start": "Start %s", "services.stop": "Stop %s",
		"services.set_maintenance": "Change maintenance mode of %s", "services.set_resources": "Change the limits of %s",
	}[action]
	return fmt.Sprintf(verb, target)
}
