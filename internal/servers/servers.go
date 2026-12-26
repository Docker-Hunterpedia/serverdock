// Package servers is the registry of servers enrolled as remote agents (plan 0028,
// ADR 0027): one row per name, a one-time enrollment token stored as a hash, and the
// serial and fingerprint of the one client certificate the hub accepts for it. The
// registry, not a CRL, decides whether a certificate is still good.
package servers

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/audit"
	"github.com/Docker-Hunterpedia/serverdock/internal/pki"
	"github.com/Docker-Hunterpedia/serverdock/internal/store"
)

// Token format: "sde_" + 32 random bytes as base64url (43 characters).
const (
	TokenPrefix = "sde_"
	tokenChars  = 43
	// DefaultTTL and MaxTTL bound an enrollment token's life.
	DefaultTTL = time.Hour
	MaxTTL     = 24 * time.Hour
	MinTTL     = 5 * time.Minute
)

// States of a server.
const (
	StatePending  = "pending"
	StateEnrolled = "enrolled"
	StateRevoked  = "revoked"
)

// Errors. None of them carries a token.
var (
	ErrBadName     = errors.New("servers: a name is 1 to 64 letters, digits, '_', '.' or '-', starting with a letter or digit, and not \"local\"")
	ErrNotFound    = errors.New("servers: no such server")
	ErrEnrolled    = errors.New("servers: this server is enrolled; issuing a token for it lets whoever uses the token replace it (re-enroll)")
	ErrBadToken    = errors.New("servers: the enrollment token is wrong, expired or already used")
	ErrBadTTL      = errors.New("servers: a token lasts 5 minutes to 24 hours")
	ErrNoAuthority = errors.New("servers: the hub CA is not loaded (start the server with --agent-listen)")
)

// Signer issues an agent certificate; *pki.Manager implements it.
type Signer interface {
	SignAgent(csrDER []byte, name string) (pki.AgentCert, error)
}

// Registry reads and writes the servers table.
type Registry struct {
	DB  *store.Store
	Now func() time.Time
	// Audit receives the enrollment row (the hub path has no action around it). Nil skips it.
	Audit audit.Appender
	// Signer is the hub CA; nil refuses enrollment (ErrNoAuthority).
	Signer Signer
	// Log receives a failed enrollment audit write. Nil uses slog.Default.
	Log *slog.Logger
}

func (r *Registry) now() time.Time {
	if r.Now != nil {
		return r.Now().UTC()
	}
	return time.Now().UTC()
}

func stamp(t time.Time) string { return t.UTC().Format(time.RFC3339) }

// ValidName reports whether name is a valid server name.
func ValidName(name string) bool { return pki.ValidAgentName(name) }

// ValidTokenFormat checks the shape of an enrollment token without hashing it.
func ValidTokenFormat(tok string) bool {
	rest, ok := strings.CutPrefix(tok, TokenPrefix)
	if !ok || len(rest) != tokenChars {
		return false
	}
	for i := 0; i < len(rest); i++ {
		c := rest[i]
		if !(c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '-' || c == '_') {
			return false
		}
	}
	return true
}

func hashToken(tok string) []byte {
	h := sha256.Sum256([]byte(tok))
	return h[:]
}

func newToken() (string, error) {
	var b [32]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", err
	}
	return TokenPrefix + base64.RawURLEncoding.EncodeToString(b[:]), nil
}

// Added is the result of Add. Token is shown once and never stored.
type Added struct {
	Name      string
	Token     string
	ExpiresAt time.Time
	Reenroll  bool
}

// Add creates a server with a one-time enrollment token, or issues a new token
// for an existing one. An enrolled server needs reenroll (whoever uses the token
// takes the name over; the old certificate works until then). A revoked one goes
// back to pending. The stored name keeps its first spelling.
func (r *Registry) Add(ctx context.Context, name string, ttl time.Duration, reenroll bool) (Added, error) {
	if !ValidName(name) {
		return Added{}, ErrBadName
	}
	if ttl == 0 {
		ttl = DefaultTTL
	}
	if ttl < MinTTL || ttl > MaxTTL {
		return Added{}, ErrBadTTL
	}
	tok, err := newToken()
	if err != nil {
		return Added{}, err
	}
	now := r.now()
	out := Added{Name: name, Token: tok, ExpiresAt: now.Add(ttl)}
	err = r.DB.WriteTx(ctx, func(tx *sql.Tx) error {
		var stored, state string
		switch err := tx.QueryRowContext(ctx, `SELECT name, state FROM servers WHERE name = ?`, name).Scan(&stored, &state); {
		case errors.Is(err, sql.ErrNoRows):
			_, err := tx.ExecContext(ctx, `INSERT INTO servers(name, state, enroll_hash, enroll_expires_at, created_at, updated_at) VALUES (?, 'pending', ?, ?, ?, ?)`,
				name, hashToken(tok), stamp(out.ExpiresAt), stamp(now), stamp(now))
			return err
		case err != nil:
			return err
		}
		out.Name = stored
		if state == StateEnrolled {
			if !reenroll {
				return ErrEnrolled
			}
			out.Reenroll = true
			_, err := tx.ExecContext(ctx, `UPDATE servers SET enroll_hash = ?, enroll_expires_at = ?, updated_at = ? WHERE name = ?`,
				hashToken(tok), stamp(out.ExpiresAt), stamp(now), stored)
			return err
		}
		_, err := tx.ExecContext(ctx, `UPDATE servers SET state = 'pending', enroll_hash = ?, enroll_expires_at = ?, updated_at = ? WHERE name = ?`,
			hashToken(tok), stamp(out.ExpiresAt), stamp(now), stored)
		return err
	})
	if err != nil {
		return Added{}, err
	}
	return out, nil
}

// Enrolled is the result of a successful Enroll.
type Enrolled struct {
	Name string
	Cert pki.AgentCert
}

// Enroll consumes a token: it finds the row by the token's hash, checks the expiry,
// signs a certificate for the CSR's key, and stores its serial in one
// compare-and-update, so a token works once even under concurrent use. from is
// the client address (stored, never the token). The CSR is checked by the signer
// before the token is spent.
func (r *Registry) Enroll(ctx context.Context, token string, csrDER []byte, from string) (Enrolled, error) {
	if r.Signer == nil {
		return Enrolled{}, ErrNoAuthority
	}
	if !ValidTokenFormat(token) {
		return Enrolled{}, ErrBadToken
	}
	if _, err := pki.CheckCSR(csrDER); err != nil {
		return Enrolled{}, err
	}
	h := hashToken(token)
	now := r.now()
	// A wrong token is answered from the read pool: only a token that names a row
	// takes the database's single write lock (the compare-and-update below still
	// makes it single use).
	var one int
	if err := r.DB.R.QueryRowContext(ctx, `SELECT 1 FROM servers WHERE enroll_hash = ?`, h).Scan(&one); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return Enrolled{}, ErrBadToken
		}
		return Enrolled{}, err
	}
	var out Enrolled
	err := r.DB.WriteTx(ctx, func(tx *sql.Tx) error {
		var name, exp string
		if err := tx.QueryRowContext(ctx, `SELECT name, enroll_expires_at FROM servers WHERE enroll_hash = ?`, h).Scan(&name, &exp); err != nil {
			if errors.Is(err, sql.ErrNoRows) {
				return ErrBadToken
			}
			return err
		}
		t, err := time.Parse(time.RFC3339, exp)
		if err != nil || !now.Before(t) {
			return ErrBadToken
		}
		cert, err := r.Signer.SignAgent(csrDER, name)
		if err != nil {
			return err
		}
		res, err := tx.ExecContext(ctx, `UPDATE servers SET state = 'enrolled', enroll_hash = NULL, enroll_expires_at = NULL,
			cert_serial = ?, cert_sha256 = ?, cert_not_after = ?, enrolled_at = ?, enrolled_from = ?, updated_at = ?,
			next_serial = NULL, next_sha256 = NULL, next_not_after = NULL, next_base_serial = NULL, next_issued_at = NULL, renewed_at = NULL,
			replaced_serial = NULL, replaced_at = NULL, takeover_at = NULL, old_cert_seen_at = NULL, addr_changed_at = NULL
			WHERE name = ? AND enroll_hash = ?`,
			cert.Serial, cert.SHA256, stamp(cert.NotAfter), stamp(now), from, stamp(now), name, h)
		if err != nil {
			return err
		}
		if n, err := res.RowsAffected(); err != nil || n != 1 {
			return ErrBadToken
		}
		// A consumed token starts this name over (plan 0031 D5, X0031-2): the instance and
		// app subnet the agent reported, its projects' subnets and the registry credentials it
		// was allowed. A new machine under an old name never inherits them, and on the same
		// machine the agent's kept instance id and existing networks give the same values back.
		// It is the transaction that records the new certificate, so there is no gap.
		for _, q := range []string{
			`UPDATE servers SET instance_id = NULL, app_subnet = NULL, info_json = NULL WHERE name = ?`,
			`UPDATE projects SET subnet = NULL WHERE server_name = ?`,
			`DELETE FROM registry_servers WHERE server_name = ?`,
			// Plan 0045: what deleted apps left on the old machine (meta rows built_gone:<id>).
			`DELETE FROM meta WHERE CASE WHEN substr(key, 1, 11) = 'built_gone:' THEN json_extract(value, '$.server') END = ? COLLATE NOCASE`,
			// Nor is it the builder that was chosen: who gets the code is chosen anew.
			`DELETE FROM meta WHERE key IN ('build.server.amd64', 'build.server.arm64') AND value = ? COLLATE NOCASE`,
			// Plan 0041: a new machine never gets the old address or tunnel credentials; the
			// lost row keeps the tunnel's id, so the page can say what to delete.
			`DELETE FROM server_addresses WHERE server_name = ?`,
			`UPDATE tunnels SET secret = NULL, state = 'lost', updated_at = strftime('%Y-%m-%dT%H:%M:%fZ', 'now') WHERE server_name = ? AND state <> 'lost'`,
		} {
			if _, err := tx.ExecContext(ctx, q, name); err != nil {
				return err
			}
		}
		out = Enrolled{Name: name, Cert: cert}
		return nil
	})
	if err != nil {
		return Enrolled{}, err
	}
	if r.Audit != nil {
		// The token is checked inside the transaction, so the row pair is written after it: the
		// intent names who enrolled and the outcome resolves it. Never the token or the CSR.
		// The certificate is issued whatever the client does now, so a dropped connection
		// (the request context cancelled) must not drop its audit rows.
		actx := context.WithoutCancel(ctx)
		args, _ := json.Marshal(map[string]string{"from": from, "serial": out.Cert.Serial, "sha256": out.Cert.SHA256})
		e := audit.Entry{ActorKind: "agent", ActorID: out.Name, Action: "servers.enroll", Target: out.Name,
			Risk: "mutate", Phase: audit.PhaseIntent, Result: audit.ResultPending, ArgsJSON: string(args)}
		id, err := r.Audit.Append(actx, e)
		if err == nil {
			e.Phase, e.Result, e.IntentID, e.ArgsJSON = audit.PhaseOutcome, audit.ResultOK, id, ""
			_, err = r.Audit.Append(actx, e)
		}
		if err != nil {
			log := r.Log
			if log == nil {
				log = slog.Default()
			}
			log.Error("server enrolled but its audit row could not be written", "server", out.Name, "serial", out.Cert.Serial, "err", err)
		}
	}
	return out, nil
}

// Authenticate reports whether name is enrolled with exactly this certificate
// (serial and fingerprint), and returns the stored spelling of the name. The current
// certificate and an unexpired next one (plan 0033) are both accepted.
func (r *Registry) Authenticate(ctx context.Context, name, serial, sha string) (string, bool, error) {
	a, err := r.AuthenticateCert(ctx, name, serial, sha)
	return a.Name, a.Kind != CertNone, err
}

// Known reports whether name (in any case) has a row in any state. The shared
// Phase 1 token is refused for a known name.
func (r *Registry) Known(ctx context.Context, name string) (bool, error) {
	var n int
	if err := r.DB.R.QueryRowContext(ctx, `SELECT COUNT(*) FROM servers WHERE name = ?`, name).Scan(&n); err != nil {
		return false, err
	}
	return n > 0, nil
}

// Revoke refuses the server's certificate and any unused token from now on. It
// returns the stored spelling of the name.
func (r *Registry) Revoke(ctx context.Context, name string) (string, error) {
	if !ValidName(name) {
		return "", ErrBadName
	}
	var stored string
	err := r.DB.WriteTx(ctx, func(tx *sql.Tx) error {
		if err := tx.QueryRowContext(ctx, `SELECT name FROM servers WHERE name = ?`, name).Scan(&stored); err != nil {
			if errors.Is(err, sql.ErrNoRows) {
				return ErrNotFound
			}
			return err
		}
		_, err := tx.ExecContext(ctx, `UPDATE servers SET state = 'revoked', enroll_hash = NULL, enroll_expires_at = NULL,
			cert_serial = NULL, cert_sha256 = NULL, updated_at = ?,
				next_serial = NULL, next_sha256 = NULL, next_not_after = NULL, next_base_serial = NULL, next_issued_at = NULL, renewed_at = NULL,
				replaced_serial = NULL, replaced_at = NULL, takeover_at = NULL, old_cert_seen_at = NULL, addr_changed_at = NULL
				WHERE name = ?`, stamp(r.now()), stored)
		if err != nil {
			return err
		}
		// Plan 0046 G: what an admin confirmed for the internal CA ends with the access.
		_, err = tx.ExecContext(ctx, `DELETE FROM meta WHERE key = 'internal_ca_confirmed:' || lower(?)`, stored)
		return err
	})
	return stored, err
}

// Server is one row as list shows it (never a token or its hash).
type Server struct {
	Name           string
	State          string
	TokenExpiresAt string // "" when no unused token
	CertSerial     string
	CertSHA256     string
	CertNotAfter   string
	EnrolledAt     string
	EnrolledFrom   string
	CreatedAt      string
	// InstanceID, AppSubnet and LastSeenAt are what the hub recorded from the agent (plan 0031):
	// "" until the first sync after (re-)enrollment.
	InstanceID string
	AppSubnet  string
	LastSeenAt string
	// The renewal columns (plan 0033, migration 0020); "" for none.
	NextSerial     string
	NextSHA256     string
	NextNotAfter   string
	NextIssuedAt   string
	RenewedAt      string
	ReplacedSerial string
	ReplacedAt     string
	LastAddr       string
	AddrChangedAt  string
	TakeoverAt     string
	OldCertSeenAt  string
}

// List returns every server, by name.
func (r *Registry) List(ctx context.Context) ([]Server, error) { return ListDB(ctx, r.DB.R) }

// CountEnrolled returns how many servers hold a certificate from the hub CA.
func CountEnrolled(ctx context.Context, db *sql.DB) (int, error) {
	var n int
	err := db.QueryRowContext(ctx, `SELECT count(*) FROM servers WHERE state = 'enrolled'`).Scan(&n)
	return n, err
}

// ListDB is List over any handle (the console reads a running server's database
// read-only).

func ListDB(ctx context.Context, db *sql.DB) ([]Server, error) {
	rows, err := db.QueryContext(ctx, `SELECT name, state, COALESCE(enroll_expires_at, ''), COALESCE(cert_serial, ''), COALESCE(cert_sha256, ''),
		COALESCE(cert_not_after, ''), COALESCE(enrolled_at, ''), COALESCE(enrolled_from, ''), created_at,
		COALESCE(instance_id, ''), COALESCE(app_subnet, ''), COALESCE(last_seen_at, ''),
		COALESCE(next_serial, ''), COALESCE(next_sha256, ''), COALESCE(next_not_after, ''), COALESCE(next_issued_at, ''), COALESCE(renewed_at, ''),
		COALESCE(replaced_serial, ''), COALESCE(replaced_at, ''), COALESCE(last_addr, ''), COALESCE(addr_changed_at, ''),
		COALESCE(takeover_at, ''), COALESCE(old_cert_seen_at, '') FROM servers ORDER BY name`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Server{}
	for rows.Next() {
		var s Server
		if err := rows.Scan(&s.Name, &s.State, &s.TokenExpiresAt, &s.CertSerial, &s.CertSHA256, &s.CertNotAfter, &s.EnrolledAt, &s.EnrolledFrom, &s.CreatedAt, &s.InstanceID, &s.AppSubnet, &s.LastSeenAt,
			&s.NextSerial, &s.NextSHA256, &s.NextNotAfter, &s.NextIssuedAt, &s.RenewedAt, &s.ReplacedSerial, &s.ReplacedAt,
			&s.LastAddr, &s.AddrChangedAt, &s.TakeoverAt, &s.OldCertSeenAt); err != nil {
			return nil, err
		}
		out = append(out, s)
	}
	return out, rows.Err()
}

// String keeps the token out of %v and log lines.
func (a Added) String() string {
	return fmt.Sprintf("servers.Added{Name:%q, ExpiresAt:%s}", a.Name, stamp(a.ExpiresAt))
}
