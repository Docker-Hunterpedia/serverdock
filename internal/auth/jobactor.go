package auth

import (
	"context"
	"database/sql"
	"errors"
	"strconv"
	"strings"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/actions"
)

func scopeOf(s string) actions.Scope {
	switch s {
	case "read":
		return actions.ScopeRead
	case "write":
		return actions.ScopeWrite
	case "admin":
		return actions.ScopeAdmin
	}
	return 0
}

func minScope(a, b actions.Scope) actions.Scope {
	if a < b {
		return a
	}
	return b
}

// refreshFailed logs a database failure and returns a fixed message: the text
// ends up in the job's error column, which users can read.
func (s *Store) refreshFailed(err error) error {
	s.log.Error("job actor refresh failed", "err", err.Error())
	return errors.New("could not check the job's actor")
}

func jobDenied(reason string) error { return &actions.DeniedError{Reason: reason} }

// RefreshJobActor re-checks, at run time, the actor that queued a job (rebuilt
// with SystemInvoker.ActorFromJob) against the database, and returns the actor to
// run it as. Every refusal is an *actions.DeniedError, so the job fails "denied"
// and nothing runs.
//
//   - Token: it must still exist, not be revoked or expired, and its user must
//     still be able to sign in. The scope is read from the database (never wider than
//     the one stored when the job was queued), so a narrowed scope takes effect, and
//     so is the owner's role.
//   - User: the user must still be able to sign in (a password and a confirmed
//     authenticator), and neither the password nor the authenticator may have
//     changed since the job was queued (a change, a re-enrolment or `admin reset`
//     stops work queued before it). Signing out or letting the session expire does
//     not: an explicit revoke cancels the session's jobs at the moment it happens
//     (auth.sessions_revoke). How long the two-factor sign-in counts is what
//     the job was queued with (the session's end), so a destructive job that waited
//     past it is refused by the registry. A job never carries a recent code.
//   - Webhook (plan 0007): a generic webhook ("hook:<public id>") must still exist and
//     belong to the service it is bound to, as must a CI deploy hook ("imagehook:<public id>"); GitHub ("github:<app id>") needs that app
//     to still be connected and the bound service to still build from GitHub. A
//     webhook that was deleted or replaced stops the work it queued.
//   - Any other kind (system, MCP) cannot own a job.
func (s *Store) RefreshJobActor(ctx context.Context, a actions.Actor, enqueuedAt time.Time) (actions.Actor, error) {
	if a.Kind() == actions.KindWebhook {
		return s.refreshWebhook(ctx, a)
	}
	id, err := strconv.ParseInt(a.ID(), 10, 64)
	if err != nil || id <= 0 {
		return actions.Actor{}, jobDenied("the job's actor is not valid")
	}
	switch a.Kind() {
	case actions.KindToken:
		var (
			scope, userScope string
			expires          int64
			revoked          sql.NullInt64
			canSignIn        bool
			uploadOnly       bool
			uploadService    sql.NullInt64
		)
		err := s.st.R.QueryRowContext(ctx, `SELECT t.scope, t.expires_at, t.revoked_at, t.upload_only, t.upload_service_id,
			EXISTS (SELECT 1 FROM users u WHERE u.id = t.user_id AND u.password_hash IS NOT NULL AND u.totp_confirmed_at IS NOT NULL),
			COALESCE((SELECT scope FROM users WHERE id = t.user_id), '')
			FROM api_tokens t WHERE t.id = ?`, id).Scan(&scope, &expires, &revoked, &uploadOnly, &uploadService, &canSignIn, &userScope)
		if errors.Is(err, sql.ErrNoRows) {
			return actions.Actor{}, jobDenied("the API token that queued this job no longer exists")
		}
		if err != nil {
			return actions.Actor{}, s.refreshFailed(err)
		}
		if revoked.Valid || s.now().Unix() >= expires || !canSignIn {
			return actions.Actor{}, jobDenied("the API token that queued this job was revoked or has expired")
		}
		role := RoleOf(userScope)
		sc := minScope(a.Scope(), scopeOf(tokenScope(scope, role)))
		if sc == 0 || role == 0 {
			return actions.Actor{}, jobDenied("the API token's scope is not valid")
		}
		actor := actions.TokenActor(a.ID(), role, sc)
		if uploadOnly {
			actor = actor.WithUploadOnly(uploadService.Int64)
		}
		return actor, nil
	case actions.KindUser:
		var (
			scope              string
			canSignIn          bool
			passwordAt, totpAt int64
		)
		err := s.st.R.QueryRowContext(ctx, `SELECT scope, password_hash IS NOT NULL AND totp_confirmed_at IS NOT NULL,
			COALESCE(password_changed_at, 0), COALESCE(totp_confirmed_at, 0) FROM users WHERE id = ?`, id).Scan(&scope, &canSignIn, &passwordAt, &totpAt)
		if errors.Is(err, sql.ErrNoRows) {
			return actions.Actor{}, jobDenied("the user that queued this job no longer exists")
		}
		if err != nil {
			return actions.Actor{}, s.refreshFailed(err)
		}
		if !canSignIn {
			return actions.Actor{}, jobDenied("the user that queued this job can no longer sign in")
		}
		// Fail closed on a tie: a change in the same second as the enqueue stops the job.
		if max(passwordAt, totpAt) >= enqueuedAt.Unix() {
			return actions.Actor{}, jobDenied("the password or authenticator changed after this job was queued")
		}
		sc := minScope(a.Scope(), scopeOf(scope))
		role := RoleOf(scope)
		if sc == 0 || role == 0 {
			return actions.Actor{}, jobDenied("the user's scope is not valid")
		}
		return actions.UserSessionActor(a.ID(), a.SessionID(), role, sc, a.TwoFactorUntil()).WithHostKind(a.HostKind()), nil
	}
	return actions.Actor{}, jobDenied("this kind of caller cannot own a job")
}

// JobCanceller cancels the jobs that revoked sessions queued, inside the revoke's
// own write transaction. The returned function runs after the commit (it closes
// the in-memory cancel of running jobs). *jobs.Scheduler implements it.
type JobCanceller interface {
	CancelSessionJobsTx(ctx context.Context, tx *sql.Tx, sessions []string, reason string) (afterCommit func(), err error)
}

// SessionRevokedJobReason is the cancel reason of a job whose session was revoked.
const SessionRevokedJobReason = "the session that queued this job was revoked"

// refreshWebhook re-checks a webhook actor's binding against the database.
func (s *Store) refreshWebhook(ctx context.Context, a actions.Actor) (actions.Actor, error) {
	bound := a.BoundTarget()
	project, service, ok := strings.Cut(bound, "/")
	if !ok || project == "" || service == "" {
		return actions.Actor{}, jobDenied("the job's webhook is not bound to a service")
	}
	var live bool
	var err error
	switch {
	case strings.HasPrefix(a.ID(), "hook:"):
		err = s.st.R.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM webhooks w JOIN services sv ON sv.id = w.service_id JOIN projects p ON p.id = sv.project_id
			WHERE w.public_id = ? AND p.name = ? AND sv.name = ?)`, strings.TrimPrefix(a.ID(), "hook:"), project, service).Scan(&live)
	case strings.HasPrefix(a.ID(), "imagehook:"): // services.deploy_image (plan 0045)
		err = s.st.R.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM image_hooks h JOIN services sv ON sv.id = h.service_id JOIN projects p ON p.id = sv.project_id
			WHERE h.public_id = ? AND p.name = ? AND sv.name = ?)`, strings.TrimPrefix(a.ID(), "imagehook:"), project, service).Scan(&live)
	case strings.HasPrefix(a.ID(), "github:"):
		app, perr := strconv.ParseInt(strings.TrimPrefix(a.ID(), "github:"), 10, 64)
		if perr != nil || app <= 0 {
			return actions.Actor{}, jobDenied("the job's actor is not valid")
		}
		err = s.st.R.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM github_app WHERE app_id = ?) AND EXISTS (SELECT 1 FROM git_sources g
			JOIN services sv ON sv.id = g.service_id JOIN projects p ON p.id = sv.project_id WHERE g.kind = 'github' AND p.name = ? AND sv.name = ?)`, app, project, service).Scan(&live)
	default:
		return actions.Actor{}, jobDenied("the job's actor is not valid")
	}
	if err != nil {
		return actions.Actor{}, s.refreshFailed(err)
	}
	if !live {
		return actions.Actor{}, jobDenied("the webhook that queued this job was deleted or replaced, or the service no longer builds from it")
	}
	return actions.WebhookActor(a.ID(), bound), nil
}
