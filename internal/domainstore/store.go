// Package domainstore is the control plane's database layer for domains and their
// uploaded certificates (plan 0006, steps 2 and 3). It validates names with
// internal/domains, enforces the caps of D16, and seals uploaded private keys with
// secretbox.AppColumns().
//
// BUILT, NOT REGISTERED: no action, route or boot code calls it yet (steps 6 and 7).
// Nothing here runs at package load, starts a goroutine or logs.
package domainstore

import (
	"context"
	"database/sql"
	"errors"
	"strings"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/domains"
	"github.com/Docker-Hunterpedia/serverdock/internal/secretbox"
	"github.com/Docker-Hunterpedia/serverdock/internal/store"
)

// TimeLayout is the layout of every timestamp stored here (the one the other tables use).
const TimeLayout = "2006-01-02T15:04:05.000Z"

// Kinds and certificate sources of a domain row.
const (
	KindApp   = "app"
	KindPanel = "panel"

	SourceACME   = "acme"
	SourceUpload = "upload"
)

// Errors. None carries user input, a certificate or a key.
var (
	ErrNotFound          = errors.New("domainstore: no such domain")
	ErrExists            = errors.New("domainstore: that domain already exists")
	ErrNoService         = errors.New("domainstore: no such service")
	ErrTooManyForService = errors.New("domainstore: this service already has the most domains it can have (10)")
	ErrTooMany           = errors.New("domainstore: this server already has the most domains it can have (200)")
	ErrNotUploadDomain   = errors.New("domainstore: this domain does not use an uploaded certificate")
	// ErrKeyUnavailable is returned when a key cannot be sealed or opened: no master
	// key box, a key that is not the one the ciphertext was sealed with, or a
	// ciphertext that belongs to another domain. It never says which.
	ErrKeyUnavailable = errors.New("domainstore: the stored private key cannot be opened with this server's master key")
)

// Store reads and writes the domains tables. Box may be nil in tools that never seal
// or open a key; sealing and opening then fail with ErrKeyUnavailable.
type Store struct {
	DB  *store.Store
	Box *secretbox.Box
	Now func() time.Time
}

// New returns a Store with the real clock.
func New(db *store.Store, box *secretbox.Box) *Store {
	return &Store{DB: db, Box: box, Now: time.Now}
}

func (s *Store) stamp() string { return s.Now().UTC().Format(TimeLayout) }

// Domain is one row of the domains table.
type Domain struct {
	ID              int64
	Name            string // ASCII form
	Kind            string
	ServiceID       int64 // 0 for the panel domain
	CertSource      string
	TestCerts       bool
	RouteError      string
	AcmeStartedAt   string
	CertErrorCode   string
	CertErrorDetail string
	CertErrorAt     string
	CertRetryAfter  string
	CertObtainedAt  string
	CertFailTimes   string // JSON array
	AcmePaused      bool
	AcmePauseStreak int
	AcmeLEPaused    bool
	PausedUntil     string
	CertKeyLost     bool
	CertPutRefused  bool
	DNSCheckJSON    string
	DNSCheckedAt    string
	CreatedAt       string
}

const domainCols = `id, name, kind, service_id, cert_source, test_certs, route_error, acme_started_at, cert_error_code, cert_error_detail,
	cert_error_at, cert_retry_after, cert_obtained_at, cert_fail_times, acme_paused, acme_pause_streak, acme_le_paused, paused_until,
	cert_key_lost, cert_put_refused, dns_check_json, dns_checked_at, created_at`

type rowScanner interface{ Scan(...any) error }

func scanDomain(r rowScanner) (Domain, error) {
	var d Domain
	var svc sql.NullInt64
	var routeErr, started, code, detail, errAt, retry, obtained, until, dns, dnsAt sql.NullString
	var test, paused, le, lost, refused int
	err := r.Scan(&d.ID, &d.Name, &d.Kind, &svc, &d.CertSource, &test, &routeErr, &started, &code, &detail, &errAt, &retry, &obtained,
		&d.CertFailTimes, &paused, &d.AcmePauseStreak, &le, &until, &lost, &refused, &dns, &dnsAt, &d.CreatedAt)
	if err != nil {
		return Domain{}, err
	}
	d.ServiceID = svc.Int64
	d.TestCerts, d.AcmePaused, d.AcmeLEPaused, d.CertKeyLost, d.CertPutRefused = test == 1, paused == 1, le == 1, lost == 1, refused == 1
	d.RouteError, d.AcmeStartedAt, d.CertErrorCode, d.CertErrorDetail = routeErr.String, started.String, code.String, detail.String
	d.CertErrorAt, d.CertRetryAfter, d.CertObtainedAt, d.PausedUntil = errAt.String, retry.String, obtained.String, until.String
	d.DNSCheckJSON, d.DNSCheckedAt = dns.String, dnsAt.String
	return d, nil
}

// AddIn is the input of Add: an app domain of one service.
type AddIn struct {
	Raw        string // the name as typed; validated with domains.CheckAppDomain
	ServiceID  int64
	Source     string // SourceACME (default) or SourceUpload
	TestCerts  bool   // only with SourceACME
	PanelHosts []string
}

// Add validates the name (D16, including "not a --panel-host name"), enforces the caps
// (10 per service, 200 rows in total) and inserts an app domain in one write
// transaction. An automatic domain gets acme_started_at = now (D10's "Setting up"
// clock). A name already used, by an app domain or by the panel domain, is ErrExists.
func (s *Store) Add(ctx context.Context, in AddIn) (Domain, error) {
	n, err := domains.CheckAppDomain(in.Raw, in.PanelHosts)
	if err != nil {
		return Domain{}, err
	}
	src := in.Source
	if src == "" {
		src = SourceACME
	}
	if src != SourceACME && src != SourceUpload {
		return Domain{}, errors.New("domainstore: unknown certificate source")
	}
	if src == SourceUpload && in.TestCerts {
		return Domain{}, errors.New("domainstore: test certificates apply to automatic certificates only")
	}
	if in.ServiceID <= 0 {
		return Domain{}, ErrNoService
	}
	stamp := s.stamp()
	var started any
	if src == SourceACME {
		started = stamp
	}
	test := 0
	if in.TestCerts {
		test = 1
	}
	var out Domain
	err = s.DB.WriteTx(ctx, func(tx *sql.Tx) error {
		var svcExists bool
		if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM services WHERE id = ?)`, in.ServiceID).Scan(&svcExists); err != nil {
			return err
		}
		if !svcExists {
			return ErrNoService
		}
		var total, forService int
		if err := tx.QueryRowContext(ctx, `SELECT count(*), coalesce(sum(service_id = ?), 0) FROM domains`, in.ServiceID).Scan(&total, &forService); err != nil {
			return err
		}
		if forService >= domains.MaxPerService {
			return ErrTooManyForService
		}
		if total >= domains.MaxTotal {
			return ErrTooMany
		}
		res, err := tx.ExecContext(ctx, `INSERT INTO domains(name, kind, service_id, cert_source, test_certs, acme_started_at, created_at)
			VALUES (?, 'app', ?, ?, ?, ?, ?)`, n.ASCII, in.ServiceID, src, test, started, stamp)
		if err != nil {
			if isUnique(err) {
				return ErrExists
			}
			return err
		}
		id, err := res.LastInsertId()
		if err != nil {
			return err
		}
		out, err = scanDomain(tx.QueryRowContext(ctx, `SELECT `+domainCols+` FROM domains WHERE id = ?`, id))
		return err
	})
	if err != nil {
		return Domain{}, err
	}
	return out, nil
}

// Get returns the domain with that ASCII name. The name is normalised with the shared
// Host function first, so a trailing dot or capitals find the same row.
func (s *Store) Get(ctx context.Context, name string) (Domain, error) {
	key, ok := domains.NormaliseHost(name)
	if !ok {
		return Domain{}, ErrNotFound
	}
	d, err := scanDomain(s.DB.R.QueryRowContext(ctx, `SELECT `+domainCols+` FROM domains WHERE name = ?`, key))
	if errors.Is(err, sql.ErrNoRows) {
		return Domain{}, ErrNotFound
	}
	return d, err
}

// List returns every domain, the panel domain first, then by name.
func (s *Store) List(ctx context.Context) ([]Domain, error) {
	return s.list(ctx, `SELECT `+domainCols+` FROM domains ORDER BY kind = 'app', name`)
}

// ListByService returns one service's domains, oldest first (the oldest is the primary
// domain, D20).
func (s *Store) ListByService(ctx context.Context, serviceID int64) ([]Domain, error) {
	return s.list(ctx, `SELECT `+domainCols+` FROM domains WHERE service_id = ? ORDER BY id`, serviceID)
}

func (s *Store) list(ctx context.Context, q string, args ...any) ([]Domain, error) {
	rows, err := s.DB.R.QueryContext(ctx, q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Domain
	for rows.Next() {
		d, err := scanDomain(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, d)
	}
	return out, rows.Err()
}

// Remove deletes the domain row and, by cascade, its stored certificate. It never
// touches acme_restart_log: the restart budget is keyed by name (D10a). The check
// that an uploaded certificate needs fresh two-factor sign-in is the action's (step 7).
func (s *Store) Remove(ctx context.Context, name string) error {
	key, ok := domains.NormaliseHost(name)
	if !ok {
		return ErrNotFound
	}
	return s.DB.WriteTx(ctx, func(tx *sql.Tx) error {
		res, err := tx.ExecContext(ctx, `DELETE FROM domains WHERE name = ?`, key)
		if err != nil {
			return err
		}
		if n, _ := res.RowsAffected(); n == 0 {
			return ErrNotFound
		}
		return nil
	})
}

func isUnique(err error) bool {
	return err != nil && strings.Contains(err.Error(), "UNIQUE constraint failed")
}
