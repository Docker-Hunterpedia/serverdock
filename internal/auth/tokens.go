package auth

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"github.com/Docker-Hunterpedia/serverdock/internal/agent"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/Docker-Hunterpedia/serverdock/internal/actions"
)

// API tokens (docs/plans/0003, "API tokens"): `sd_` + 43 base64url characters (256
// bits), stored as SHA-256 with a displayable prefix, scoped read < write < admin,
// with a REQUIRED expiry (default 90 days, at most 365). They are accepted only
// from the Authorization header (the api package never reads a cookie or a query
// string for them), and the action registry denies them every sensitive,
// destructive, session-only and console-only action.
const (
	TokenPrefix       = "sd_"
	tokenSecretLen    = 43
	prefixLen         = 8
	DefaultTokenDays  = 90
	MaxTokenDays      = 365
	maxTokenNameBytes = 64
)

// Errors of the token paths.
var (
	// ErrBadAPIToken: unknown, malformed or revoked (the caller cannot tell which).
	ErrBadAPIToken = errors.New("auth: invalid API token")
	// ErrAPITokenExpired: a known token past its expiry.
	ErrAPITokenExpired = errors.New("auth: API token expired")
	// ErrNoSuchToken: revoke of a token id that is not the user's.
	ErrNoSuchToken = errors.New("auth: no such API token")
	// ErrInvalidToken: bad name, scope or lifetime for a new token.
	ErrInvalidToken = errors.New("auth: invalid token request")
)

// APIToken is a token's public data (never its hash or its secret).
type APIToken struct {
	ID         int64
	Name       string
	Prefix     string
	Scope      string
	CreatedAt  time.Time
	ExpiresAt  time.Time
	LastUsedAt time.Time // zero when never used
	Revoked    bool
	CanPropose bool
	// LogProjects are the projects whose logs an AI client with this token may read (plan
	// 0047); empty: none.
	LogProjects []string
	// UploadService is "project/service" of a one-app upload token, "" for another token
	// and for one whose app is gone (UploadOnly stays).
	UploadOnly    bool
	UploadService string
}

// TokenCheck is what a verified token grants.
type TokenCheck struct {
	ID     int64
	UserID int64
	Scope  string       // never more than write for a member's token
	Role   actions.Role // the owner's, as it is now
	// UploadOnly: the token may only upload to the app UploadService (0: the app is gone).
	UploadOnly    bool
	UploadService int64
}

func validTokenScope(s string) bool { return s == "read" || s == "write" || s == "admin" }

// ValidateTokenRequest checks the inputs of a new token and returns the lifetime
// in days (0 means the default).
func ValidateTokenRequest(name, scope string, days int, canPropose bool) (int, error) {
	bad := func(msg string) (int, error) { return 0, errors.Join(ErrInvalidToken, errors.New(msg)) }
	if name == "" || len(name) > maxTokenNameBytes || !utf8.ValidString(name) {
		return bad("a token name has 1 to 64 characters")
	}
	for _, r := range name {
		if r < ' ' || r == 0x7f {
			return bad("a token name has no control characters")
		}
	}
	if !validTokenScope(scope) {
		return bad("the scope is read, write or admin")
	}
	if canPropose && scope != "read" {
		return bad("only a token with read scope can ask for changes")
	}
	if days < 0 || days > MaxTokenDays {
		return bad(fmt.Sprintf("a token lasts 1 to %d days (default %d)", MaxTokenDays, DefaultTokenDays))
	}
	if days == 0 {
		days = DefaultTokenDays
	}
	return days, nil
}

// CreateToken makes a token for the user and returns its secret ONCE. Only the
// hash is stored.
func (s *Store) CreateToken(ctx context.Context, userID int64, name, scope string, days int, canPropose bool) (string, APIToken, error) {
	return s.createToken(ctx, userID, "", name, scope, days, canPropose, "", nil)
}

// createToken with a publicID writes only while that session still exists: a role change or a
// sign-out that lands while a request runs must not leave a token behind.
// uploadService, "project/service", makes a token that may only upload to that app.
// logProjects makes a read token that may read those projects' logs over MCP (plan 0047).
func (s *Store) createToken(ctx context.Context, userID int64, publicID, name, scope string, days int, canPropose bool, uploadService string, logProjects []string) (string, APIToken, error) {
	days, err := ValidateTokenRequest(name, scope, days, canPropose)
	if err != nil {
		return "", APIToken{}, err
	}
	raw, _, err := newSecret() // 43 base64url characters
	if err != nil {
		return "", APIToken{}, err
	}
	secret := TokenPrefix + raw
	now := s.now()
	t := APIToken{Name: name, Prefix: raw[:prefixLen], Scope: scope, CreatedAt: now, ExpiresAt: now.Add(time.Duration(days) * 24 * time.Hour), CanPropose: canPropose, LogProjects: logProjects}
	if err := validateLogProjects(scope, logProjects); err != nil {
		return "", APIToken{}, err
	}
	err = s.write(ctx, func(tx *sql.Tx) error {
		if publicID != "" {
			var live bool
			if err := tx.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM sessions WHERE public_id = ? AND user_id = ?)`, publicID, userID).Scan(&live); err != nil {
				return err
			}
			if !live {
				return &actions.DeniedError{Reason: "needs a session that is still signed in"}
			}
		}
		// Lazy cleanup, no timer: drop up to 100 tokens that were revoked or have
		// been expired for more than 30 days. Never the row with the highest id: the column is
		// not AUTOINCREMENT, so that id would be given again and records would name another
		// token (plan 0039).
		cutoff := now.Add(-30 * 24 * time.Hour).Unix()
		if _, err := tx.ExecContext(ctx, `DELETE FROM api_tokens WHERE id IN (SELECT id FROM api_tokens WHERE ((revoked_at IS NOT NULL AND revoked_at < ?) OR expires_at < ?) AND id < (SELECT MAX(id) FROM api_tokens) LIMIT 100)`, cutoff, cutoff); err != nil {
			return err
		}
		var app any
		if uploadService != "" {
			id, err := uploadApp(ctx, tx, uploadService, scope)
			if err != nil {
				return err
			}
			app, t.UploadOnly, t.UploadService = id, true, uploadService
		}
		res, err := tx.ExecContext(ctx, `INSERT INTO api_tokens (user_id, name, prefix, hash, scope, created_at, expires_at, can_propose, upload_only, upload_service_id, can_read_logs) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
			userID, name, t.Prefix, hashSecret(secret), scope, now.Unix(), t.ExpiresAt.Unix(), canPropose, t.UploadOnly, app, len(logProjects) > 0)
		if err != nil {
			return err
		}
		if t.ID, err = res.LastInsertId(); err != nil {
			return err
		}
		for _, p := range logProjects {
			res, err := tx.ExecContext(ctx, `INSERT INTO token_log_projects (token_id, project_id) SELECT ?, id FROM projects WHERE name = ?`, t.ID, p)
			if err != nil {
				return err
			}
			if n, err := res.RowsAffected(); err != nil || n != 1 {
				return errors.Join(actions.NotFound("no project %s", agent.CleanText(p, 64)), err)
			}
		}
		return nil
	})
	if err != nil {
		return "", APIToken{}, err
	}
	return secret, t, nil
}

// uploadApp is the id of the app a one-app token is for: it exists, runs on this server and
// is no database.
func uploadApp(ctx context.Context, tx *sql.Tx, ref, scope string) (int64, error) {
	if scope != "write" {
		return 0, errors.Join(ErrInvalidToken, errors.New("a token that only uploads has write scope"))
	}
	project, name, _ := strings.Cut(ref, "/")
	var id int64
	var remote, database bool
	err := tx.QueryRowContext(ctx, `SELECT s.id, p.server_name IS NOT NULL,
		EXISTS (SELECT 1 FROM databases WHERE service_id = s.id) OR EXISTS (SELECT 1 FROM db_poolers WHERE service_id = s.id)
		FROM services s JOIN projects p ON p.id = s.project_id WHERE p.name = ? AND s.name = ?`, project, name).Scan(&id, &remote, &database)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		return 0, actions.NotFound("no service %s/%s", project, name)
	case err != nil:
		return 0, err
	case remote:
		return 0, actions.Conflict("uploads work on this server only, and this service runs on another one")
	case database:
		return 0, actions.Conflict("this service is a database: it takes no upload")
	}
	return id, nil
}

// MaxLogProjects bounds the projects of one token whose logs it may read (plan 0047).
const MaxLogProjects = 20

func validateLogProjects(scope string, projects []string) error {
	bad := func(msg string) error { return errors.Join(ErrInvalidToken, errors.New(msg)) }
	switch {
	case len(projects) == 0:
		return nil
	case scope != "read":
		return bad("only a token with read scope can read logs")
	case len(projects) > MaxLogProjects:
		return bad(fmt.Sprintf("a token reads the logs of at most %d projects", MaxLogProjects))
	}
	for i, p := range projects {
		if p == "" || len(p) > 100 || slices.ContainsFunc(projects[:i], func(q string) bool { return strings.EqualFold(p, q) }) {
			return bad("name each project once")
		}
	}
	return nil
}

// LogProjects are the names of the projects whose logs a token may read, as the database says
// now (plan 0047): none unless the token has the switch and still works and its owner is an
// administrator who can sign in.
func (s *Store) LogProjects(ctx context.Context, tokenID int64) ([]string, error) {
	rows, err := s.st.R.QueryContext(ctx, `SELECT p.name, u.scope FROM api_tokens t JOIN users u ON u.id = t.user_id
		JOIN token_log_projects l ON l.token_id = t.id JOIN projects p ON p.id = l.project_id
		WHERE t.id = ? AND t.can_read_logs = 1 AND t.scope = 'read' AND t.revoked_at IS NULL AND t.expires_at > ?
		AND u.password_hash IS NOT NULL AND u.totp_confirmed_at IS NOT NULL ORDER BY p.name`, tokenID, s.now().Unix())
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []string
	for rows.Next() {
		var name, userScope string
		if err := rows.Scan(&name, &userScope); err != nil {
			return nil, err
		}
		if RoleOf(userScope) == actions.RoleAdmin {
			out = append(out, name)
		}
	}
	return out, rows.Err()
}

// VerifyToken checks a bearer token: well-formed, known, not revoked, not expired,
// and its user can still sign in. The owner's role comes with it. last_used_at is written at most once a minute,
// best-effort and bounded (a busy writer never stalls a request).
func (s *Store) VerifyToken(ctx context.Context, token string) (TokenCheck, error) {
	var c TokenCheck
	if len(token) != len(TokenPrefix)+tokenSecretLen || token[:len(TokenPrefix)] != TokenPrefix {
		return c, ErrBadAPIToken
	}
	h := hashSecret(token)
	var (
		expires           int64
		lastUsed, revoked sql.NullInt64
		userScope         string
	)
	var uploadService sql.NullInt64
	err := s.st.R.QueryRowContext(ctx, `SELECT t.id, t.user_id, t.scope, t.expires_at, t.last_used_at, t.revoked_at, t.upload_only, t.upload_service_id,
		(SELECT scope FROM users WHERE id = t.user_id) FROM api_tokens t
		WHERE t.hash = ? AND t.user_id IN (SELECT id FROM users WHERE password_hash IS NOT NULL AND totp_confirmed_at IS NOT NULL)`, h).
		Scan(&c.ID, &c.UserID, &c.Scope, &expires, &lastUsed, &revoked, &c.UploadOnly, &uploadService, &userScope)
	if errors.Is(err, sql.ErrNoRows) {
		return TokenCheck{}, ErrBadAPIToken
	}
	if err != nil {
		return TokenCheck{}, err
	}
	if revoked.Valid {
		return TokenCheck{}, ErrBadAPIToken
	}
	c.Role, c.UploadService = RoleOf(userScope), uploadService.Int64
	c.Scope = tokenScope(c.Scope, c.Role)
	now := s.now()
	if now.Unix() >= expires {
		return TokenCheck{}, ErrAPITokenExpired
	}
	if !lastUsed.Valid || now.Unix()-lastUsed.Int64 >= int64(touchEvery/time.Second) {
		tctx, cancel := context.WithTimeout(ctx, bestEffortTimeout)
		defer cancel()
		if err := s.touchTx(tctx, func(tx *sql.Tx) error {
			_, err := tx.ExecContext(tctx, `UPDATE api_tokens SET last_used_at = ? WHERE id = ?`, now.Unix(), c.ID)
			return err
		}); err != nil {
			s.warnOncePerMinute("could not record API token use; continuing", "err", err.Error())
		}
	}
	return c, nil
}

// ListTokens returns the user's tokens, newest first. Never a hash.
func (s *Store) ListTokens(ctx context.Context, userID int64) ([]APIToken, error) {
	rows, err := s.st.R.QueryContext(ctx, `SELECT t.id, t.name, t.prefix, t.scope, t.created_at, t.expires_at, t.last_used_at, t.revoked_at, t.can_propose, t.upload_only,
		COALESCE((SELECT group_concat(p.name, ',') FROM token_log_projects l JOIN projects p ON p.id = l.project_id WHERE l.token_id = t.id AND t.can_read_logs = 1), ''),
		ifnull((SELECT p.name || '/' || s.name FROM services s JOIN projects p ON p.id = s.project_id WHERE s.id = t.upload_service_id), '')
		FROM api_tokens t WHERE t.user_id = ? ORDER BY t.id DESC`, userID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []APIToken
	for rows.Next() {
		var t APIToken
		var created, expires int64
		var last, rev sql.NullInt64
		var logs string
		if err := rows.Scan(&t.ID, &t.Name, &t.Prefix, &t.Scope, &created, &expires, &last, &rev, &t.CanPropose, &t.UploadOnly, &logs, &t.UploadService); err != nil {
			return nil, err
		}
		t.CreatedAt, t.ExpiresAt, t.Revoked = time.Unix(created, 0), time.Unix(expires, 0), rev.Valid
		if logs != "" {
			t.LogProjects = strings.Split(logs, ",")
			slices.Sort(t.LogProjects)
		}
		if last.Valid {
			t.LastUsedAt = time.Unix(last.Int64, 0)
		}
		out = append(out, t)
	}
	return out, rows.Err()
}

// RevokeToken revokes one of the user's tokens (revoking twice is not an error).
func (s *Store) RevokeToken(ctx context.Context, userID, id int64) error {
	return s.write(ctx, func(tx *sql.Tx) error {
		var n int
		if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM api_tokens WHERE id = ? AND user_id = ?`, id, userID).Scan(&n); err != nil {
			return err
		}
		if n == 0 {
			return ErrNoSuchToken
		}
		_, err := tx.ExecContext(ctx, `UPDATE api_tokens SET revoked_at = ? WHERE id = ? AND user_id = ? AND revoked_at IS NULL`, s.now().Unix(), id, userID)
		return err
	})
}
