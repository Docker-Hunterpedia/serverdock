// Package domainstore is the control plane's database layer for domains and their
// stored certificates (plan 0006, steps 2 and 3; plan 0027). It validates names with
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
	// KindStatus is the name of a status page (plan 0063): a certificate like any domain's,
	// no service, and changed by the status page's actions only.
	KindStatus = "status"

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
	// ErrWrongDomain: the upload was validated for another domain name.
	ErrWrongDomain     = errors.New("domainstore: this certificate was checked for a different domain")
	ErrNotUploadDomain = errors.New("domainstore: this domain does not use an uploaded certificate")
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
	// EnqueueSystem queues an install-wide domain job inside the caller's write
	// transaction (the scheduler's jobs table), so a pause and its resume row are one
	// commit (plan 0006 Revision 8, review fix 4). Nil in tools that run no jobs.
	EnqueueSystem func(ctx context.Context, tx *sql.Tx, kind string, at time.Time) error
	// Wake tells the scheduler a job row was written (called after the commit).
	Wake func()
}

// Job kinds EnqueueSystem is asked for (internal/jobs owns the names).
const (
	JobPause  = "domains_pause"
	JobResume = "domains_resume"
)

func (s *Store) enqueue(ctx context.Context, tx *sql.Tx, kind string, at time.Time) error {
	if s.EnqueueSystem == nil {
		return nil
	}
	return s.EnqueueSystem(ctx, tx, kind, at)
}

func (s *Store) wake() {
	if s.Wake != nil {
		s.Wake()
	}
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
	ServiceID       int64 // 0 for the panel domain and a status page's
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
	CertificateID   int64 // the stored certificate an upload domain uses; 0 for none (plan 0027)
	ServedByID      int64 // the stored wildcard whose certificate serves a preview's name; 0 for none (plan 0045)
	StatusPageID    int64 // kind status: the page it serves (plan 0063)
	DNSCheckJSON    string
	DNSCheckedAt    string
	CreatedAt       string
	Challenge       string // how the certificate is proved: "http" or "dns" (plan 0041)
	Via             string // "direct", "tunnel" or "moving"
}

const domainCols = `id, name, kind, service_id, cert_source, test_certs, route_error, acme_started_at, cert_error_code, cert_error_detail,
	cert_error_at, cert_retry_after, cert_obtained_at, cert_fail_times, acme_paused, acme_pause_streak, acme_le_paused, paused_until,
	cert_key_lost, cert_put_refused, dns_check_json, dns_checked_at, created_at, certificate_id, challenge, via, served_by_id, status_page_id`

type rowScanner interface{ Scan(...any) error }

func scanDomain(r rowScanner) (Domain, error) {
	var d Domain
	var svc, certID, servedBy, page sql.NullInt64
	var routeErr, started, code, detail, errAt, retry, obtained, until, dns, dnsAt sql.NullString
	var test, paused, le, lost, refused int
	err := r.Scan(&d.ID, &d.Name, &d.Kind, &svc, &d.CertSource, &test, &routeErr, &started, &code, &detail, &errAt, &retry, &obtained,
		&d.CertFailTimes, &paused, &d.AcmePauseStreak, &le, &until, &lost, &refused, &dns, &dnsAt, &d.CreatedAt, &certID, &d.Challenge, &d.Via, &servedBy, &page)
	if err != nil {
		return Domain{}, err
	}
	d.ServiceID, d.CertificateID, d.ServedByID = svc.Int64, certID.Int64, servedBy.Int64
	d.StatusPageID = page.Int64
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
	// Gated says the caller ran the two-factor gate, as RemoveTx's does. Without it a
	// wildcard, and a name that another server's DNS check covers, is refused (ErrNameNeedsGate).
	Gated bool
	// DNSZone, when set, is the stored Cloudflare zone the certificate is proved in by DNS-01
	// (plan 0041). A wildcard with an automatic certificate needs one.
	DNSZone int64
	// InTx, if set, runs in the transaction after the insert; its error undoes it.
	InTx func(ctx context.Context, tx *sql.Tx, d Domain) error
}

// Add validates the name (D16, including "not a --panel-host name"), enforces the caps
// and inserts an app domain in one write transaction. An automatic domain gets
// acme_started_at = now (D10's "Setting up" clock). A name already used, by an app
// domain or by the panel domain, is ErrExists.
func (s *Store) Add(ctx context.Context, in AddIn) (Domain, error) {
	var out Domain
	err := s.DB.WriteTx(ctx, func(tx *sql.Tx) (err error) {
		out, err = s.addTx(ctx, tx, in)
		return err
	})
	if err != nil {
		return Domain{}, err
	}
	return out, nil
}

// addTx is Add inside the caller's write transaction (step 6's services.create adds a
// service and its domain in one).
func (s *Store) addTx(ctx context.Context, tx *sql.Tx, in AddIn) (Domain, error) {
	n, err := domains.CheckAppDomainName(in.Raw, in.PanelHosts)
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
	if err := privateAllowed(ctx, tx, n.ASCII, src); err != nil {
		return Domain{}, err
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
	var svcExists bool
	if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM services WHERE id = ?)`, in.ServiceID).Scan(&svcExists); err != nil {
		return Domain{}, err
	}
	if !svcExists {
		return Domain{}, ErrNoService
	}
	if err := s.checkCaps(ctx, tx, in.ServiceID); err != nil {
		return Domain{}, err
	}
	if !in.Gated {
		if domains.IsWildcard(n.ASCII) {
			return Domain{}, ErrNameNeedsGate
		}
		if covered, err := coveredElsewhere(ctx, tx, n.ASCII, in.ServiceID); err != nil {
			return Domain{}, err
		} else if covered {
			return Domain{}, ErrNameNeedsGate
		}
	}
	challenge, zone := "http", sql.NullInt64{}
	if in.DNSZone != 0 {
		challenge, zone = "dns", sql.NullInt64{Int64: in.DNSZone, Valid: true}
	}
	res, err := tx.ExecContext(ctx, `INSERT INTO domains(name, kind, service_id, cert_source, test_certs, acme_started_at, created_at, challenge, zone_id)
		VALUES (?, 'app', ?, ?, ?, ?, ?, ?, ?)`, n.ASCII, in.ServiceID, src, test, started, stamp, challenge, zone)
	if err != nil {
		if isUnique(err) {
			return Domain{}, ErrExists
		}
		return Domain{}, err
	}
	id, err := res.LastInsertId()
	if err != nil {
		return Domain{}, err
	}
	d, err := scanDomain(tx.QueryRowContext(ctx, `SELECT `+domainCols+` FROM domains WHERE id = ?`, id))
	if err == nil && in.InTx != nil {
		err = in.InTx(ctx, tx, d)
	}
	return d, err
}

// coveredElsewhere reports whether a DNS-01 name on another server than serviceID's (no
// service: this one, for a status page's name) covers
// name: that server could get a certificate for it (plan 0041, "covered by B" is B or any name
// below it, with a star or not).
func coveredElsewhere(ctx context.Context, tx *sql.Tx, name string, serviceID int64) (bool, error) {
	var covered bool
	err := tx.QueryRowContext(ctx, `
		WITH b(base, server) AS (
			SELECT CASE WHEN substr(dm.name, 1, 2) = '*.' THEN substr(dm.name, 3) ELSE dm.name END, ifnull(p.server_name, '')
			FROM domains dm JOIN services s ON s.id = dm.service_id JOIN projects p ON p.id = s.project_id
			WHERE dm.challenge = 'dns')
		SELECT EXISTS(SELECT 1 FROM b
			WHERE (?1 = base OR substr(?1, -length(base) - 1) = '.' || base)
			AND server <> ifnull((SELECT p.server_name FROM services s JOIN projects p ON p.id = s.project_id WHERE s.id = ?2), '') COLLATE NOCASE)`,
		name, serviceID).Scan(&covered)
	return covered, err
}

// checkCaps refuses a new row for serviceID when the service has MaxPerService domains
// or the table has MaxTotal rows (the panel domain counts). The one place the caps are
// read: a later "move to another service" or "set the panel domain" calls it too.
// serviceID 0 checks the total only (the panel domain has no service).
func (s *Store) checkCaps(ctx context.Context, tx *sql.Tx, serviceID int64) error {
	var total, forService int
	if err := tx.QueryRowContext(ctx, `SELECT count(*), coalesce(sum(service_id = ?), 0) FROM domains`, serviceID).Scan(&total, &forService); err != nil {
		return err
	}
	if serviceID > 0 && forService >= domains.MaxPerService {
		return ErrTooManyForService
	}
	if total >= domains.MaxTotal {
		return ErrTooMany
	}
	return nil
}

// ErrNameNeedsGate is a name that only a caller who ran the two-factor gate may add.
var ErrNameNeedsGate = errors.New("domainstore: this name needs the two-factor gate")

// ErrNoZone refuses an automatic certificate for a wildcard with no usable Cloudflare zone.
var ErrNoZone = errors.New("a wildcard needs a stored Cloudflare zone for its name (Settings > DNS), or an uploaded certificate")

// dbName is the key of every database lookup: the ASCII form ParseDomainName gives. It does
// not strip a port or a bracket (that is NormaliseHost's job, for Host headers), so
// "a.example.com:8080" finds nothing, and a Unicode name finds its Punycode row.
func dbName(name string) (string, error) {
	n, err := domains.ParseDomainName(name)
	if err != nil {
		return "", ErrNotFound
	}
	return n.ASCII, nil
}

// Get returns the domain with that name, written in ASCII or Unicode, in any case, with
// at most one trailing dot (domains.ParseName). A port or anything else is not found.
func (s *Store) Get(ctx context.Context, name string) (Domain, error) {
	key, err := dbName(name)
	if err != nil {
		return Domain{}, err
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
// that an uploaded certificate needs a signed-in session is the action's (step 7).
func (s *Store) Remove(ctx context.Context, name string) error {
	key, err := dbName(name)
	if err != nil {
		return err
	}
	return s.DB.WriteTx(ctx, func(tx *sql.Tx) error {
		res, err := tx.ExecContext(ctx, `DELETE FROM domains WHERE name = ? AND kind = 'app'`, key)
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
