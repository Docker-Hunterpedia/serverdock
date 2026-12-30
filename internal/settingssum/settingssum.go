// Package settingssum is settings.summary (plan 0027, D5): one session-only read that gives
// the Settings home its live status lines. It is computed on request: no cache, no goroutine,
// no polling. It makes no network call, no Docker call and no agent call, opens no secret
// (counts and public facts only), and computes each section on its own, so one failing query
// gives {"unavailable": true} for that section while the rest answers.
package settingssum

import (
	"context"
	"database/sql"
	"errors"
	"log/slog"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/actions"
	"github.com/Docker-Hunterpedia/serverdock/internal/housekeeping"
	"github.com/Docker-Hunterpedia/serverdock/internal/store"
)

// timeLayout is the layout of the timestamps stored as text (the one domainstore uses).
const timeLayout = "2006-01-02T15:04:05.000Z"

// Deps are what the summary reads. DB is the store; Maintenance gives the backup and update
// status from stored values (nil: those two sections are unavailable); Disk reads the data
// directory's size and free bytes with one statfs (nil: housekeeping omits disk_pct).
type Deps struct {
	DB          *store.Store
	Now         func() time.Time
	Log         *slog.Logger
	Maintenance func(ctx context.Context) (housekeeping.MaintenanceOut, error)
	Disk        func() (total, free uint64, ok bool)
}

// Section marks a section that could not be computed.
type Section struct {
	Unavailable bool `json:"unavailable,omitempty" doc:"this part could not be read; the other sections are still right"`
}

// SecurityOut is the Security card.
type SecurityOut struct {
	Section
	TOTPOn            bool `json:"totp_on"`
	Passkeys          int  `json:"passkeys"`
	RecoveryCodesLeft int  `json:"recovery_codes_left"`
}

// SessionsOut is the Sessions card.
type SessionsOut struct {
	Section
	Count  int `json:"count" doc:"signed-in sessions that have not expired"`
	Others int `json:"others" doc:"all but the one asking"`
}

// TokensOut is the API tokens card.
type TokensOut struct {
	Section
	Active       int `json:"active"`
	ExpiringSoon int `json:"expiring_soon" doc:"active tokens that expire in 14 days or fewer"`
	SoonestDays  int `json:"soonest_days,omitempty" doc:"days until the soonest active token expires, 0 when there is none"`
}

// PanelOut is the Panel address card.
type PanelOut struct {
	Section
	Domain  string `json:"domain,omitempty"`
	Trusted bool   `json:"trusted" doc:"a certificate was obtained for the panel domain and the last attempt did not fail"`
}

// HTTPSOut is the HTTPS card.
type HTTPSOut struct {
	Section
	Domains     int `json:"domains"`
	NeedsAction int `json:"needs_action"`
}

// CertificatesOut is the Certificates card.
type CertificatesOut struct {
	Section
	Count       int `json:"count"`
	Expiring    int `json:"expiring" doc:"30 days or fewer left"`
	Expired     int `json:"expired"`
	Unused      int `json:"unused"`
	SoonestDays int `json:"soonest_days,omitempty" doc:"days left on the certificate that ends first, among the ones not expired; 0 when none"`
}

// NotificationsOut is the Notifications card.
type NotificationsOut struct {
	Section
	Channels   int    `json:"channels"`
	Failing    int    `json:"failing" doc:"channels whose last send failed"`
	LastSentAt string `json:"last_sent_at,omitempty" doc:"RFC 3339, UTC"`
}

// RegistriesOut is the Registries card.
type RegistriesOut struct {
	Section
	Count int `json:"count"`
}

// BuildsOut is the Builds card.
type BuildsOut struct {
	Section
	GitHubApp bool `json:"github_app"`
	GitTokens int  `json:"git_tokens"`
}

// BackupsOut is the Backups card.
type BackupsOut struct {
	Section
	PassphraseSet bool   `json:"passphrase_set"`
	DailyOn       bool   `json:"daily_on"`
	LastAt        string `json:"last_at,omitempty" doc:"when the daily panel backup last ran, RFC 3339, UTC"`
	LastOutcome   string `json:"last_outcome,omitempty" doc:"ok, failed or skipped"`
	Stale         bool   `json:"stale"`
	Offsite       string `json:"offsite,omitempty" doc:"off-site copies: off, ok or failed; absent when the off-site copy is not part of this build"`
}

// UpdatesOut is the Updates card.
type UpdatesOut struct {
	Section
	Running     string `json:"running"`
	Newest      string `json:"newest,omitempty" doc:"the version the last daily check found, never a fresh check"`
	Newer       bool   `json:"newer"`
	LastOutcome string `json:"last_outcome,omitempty" doc:"succeeded or rolled_back"`
}

// HousekeepingOut is the Housekeeping card.
type HousekeepingOut struct {
	Section
	LastAt      string `json:"last_at,omitempty"`
	LastOutcome string `json:"last_outcome,omitempty"`
	DiskPct     int    `json:"disk_pct,omitempty" doc:"percent of the data directory's disk in use; omitted when it could not be read"`
}

// Out is the output of settings.summary.
type Out struct {
	Security      SecurityOut      `json:"security"`
	Sessions      SessionsOut      `json:"sessions"`
	Tokens        TokensOut        `json:"tokens"`
	Panel         PanelOut         `json:"panel"`
	HTTPS         HTTPSOut         `json:"https"`
	Certificates  CertificatesOut  `json:"certificates"`
	Notifications NotificationsOut `json:"notifications"`
	Registries    RegistriesOut    `json:"registries"`
	Builds        BuildsOut        `json:"builds"`
	Backups       BackupsOut       `json:"backups"`
	Updates       UpdatesOut       `json:"updates"`
	Housekeeping  HousekeepingOut  `json:"housekeeping"`
}

// Register adds settings.summary: read risk, read scope, session-only (tokens, MCP and
// webhooks are denied).
func Register(r *actions.Registry, d Deps) {
	actions.Register(r, actions.Def[actions.None, Out]{
		Name: "settings.summary", Summary: "The live status lines of the Settings home: counts and dates for each section, from stored values only. It makes no network, Docker or agent call and opens no secret. A section that could not be read says unavailable and the others still answer.",
		Risk: actions.RiskRead, Scope: actions.ScopeRead, SessionOnly: true,
		Execute: func(ctx context.Context, c actions.Call, _ actions.None) (Out, error) { return d.summary(ctx, c), nil },
	})
}

func (d Deps) summary(ctx context.Context, c actions.Call) Out {
	if d.Now == nil {
		d.Now = time.Now
	}
	if d.Log == nil {
		d.Log = slog.New(slog.DiscardHandler)
	}
	now := d.Now()
	var o Out
	d.run("security", &o.Security.Section, func() error { return d.security(ctx, c.Actor.ID(), &o.Security) })
	d.run("sessions", &o.Sessions.Section, func() error { return d.sessions(ctx, now, c.Actor.ID(), c.Actor.SessionID() != "", &o.Sessions) })
	d.run("tokens", &o.Tokens.Section, func() error { return d.tokens(ctx, now, c.Actor.ID(), &o.Tokens) })
	d.run("panel", &o.Panel.Section, func() error { return d.panel(ctx, &o.Panel) })
	d.run("https", &o.HTTPS.Section, func() error { return d.https(ctx, &o.HTTPS) })
	d.run("certificates", &o.Certificates.Section, func() error { return d.certs(ctx, now, &o.Certificates) })
	d.run("notifications", &o.Notifications.Section, func() error { return d.notifications(ctx, &o.Notifications) })
	d.run("registries", &o.Registries.Section, func() error { return d.one(ctx, `SELECT count(*) FROM registries`, &o.Registries.Count) })
	d.run("builds", &o.Builds.Section, func() error { return d.builds(ctx, &o.Builds) })
	var mt housekeeping.MaintenanceOut
	mtErr := errors.New("no maintenance status")
	if d.Maintenance != nil {
		mt, mtErr = d.Maintenance(ctx)
	}
	d.run("backups", &o.Backups.Section, func() error { return d.backups(ctx, mt, mtErr, &o.Backups) })
	d.run("updates", &o.Updates.Section, func() error { return d.updates(mt, mtErr, &o.Updates) })
	d.run("housekeeping", &o.Housekeeping.Section, func() error { return d.housekeeping(ctx, &o.Housekeeping) })
	return o
}

// run computes one section; a failure is logged (without the error text of a query) and
// marks the section unavailable, never leaking it to the reader.
func (d Deps) run(name string, s *Section, f func() error) {
	if err := f(); err != nil {
		d.Log.Warn("settings.summary: a section could not be read", "section", name)
		*s = Section{Unavailable: true}
	}
}

func (d Deps) one(ctx context.Context, q string, dst *int) error {
	return d.DB.R.QueryRowContext(ctx, q).Scan(dst)
}

// security is about the person who asks (the action is for a session only), not about everyone.
func (d Deps) security(ctx context.Context, user string, o *SecurityOut) error {
	var on sql.NullInt64
	err := d.DB.R.QueryRowContext(ctx, `SELECT totp_confirmed_at FROM users WHERE id = CAST(? AS INTEGER)`, user).Scan(&on)
	if err != nil && err != sql.ErrNoRows {
		return err
	}
	o.TOTPOn = on.Valid
	if err := d.DB.R.QueryRowContext(ctx, `SELECT count(*) FROM passkeys WHERE user_id = CAST(? AS INTEGER)`, user).Scan(&o.Passkeys); err != nil {
		return err
	}
	return d.DB.R.QueryRowContext(ctx, `SELECT count(*) FROM recovery_codes WHERE used_at IS NULL AND user_id = CAST(? AS INTEGER)`, user).Scan(&o.RecoveryCodesLeft)
}

func (d Deps) sessions(ctx context.Context, now time.Time, user string, isSession bool, o *SessionsOut) error {
	if err := d.DB.R.QueryRowContext(ctx, `SELECT count(*) FROM sessions WHERE user_id = CAST(? AS INTEGER) AND idle_expires_at > ? AND abs_expires_at > ?`, user, now.Unix(), now.Unix()).Scan(&o.Count); err != nil {
		return err
	}
	o.Others = o.Count
	if isSession && o.Others > 0 {
		o.Others-- // the asking session is one of them
	}
	return nil
}

func (d Deps) tokens(ctx context.Context, now time.Time, user string, o *TokensOut) error {
	soon := now.Add(14 * 24 * time.Hour).Unix()
	var min sql.NullInt64
	if err := d.DB.R.QueryRowContext(ctx, `SELECT count(*), coalesce(sum(expires_at <= ?), 0), min(expires_at) FROM api_tokens WHERE user_id = CAST(? AS INTEGER) AND revoked_at IS NULL AND expires_at > ?`,
		soon, user, now.Unix()).Scan(&o.Active, &o.ExpiringSoon, &min); err != nil {
		return err
	}
	if min.Valid {
		o.SoonestDays = daysCeil(time.Unix(min.Int64, 0), now)
	}
	return nil
}

func (d Deps) panel(ctx context.Context, o *PanelOut) error {
	var name string
	var obtained, code sql.NullString
	err := d.DB.R.QueryRowContext(ctx, `SELECT name, cert_obtained_at, cert_error_code FROM domains WHERE kind = 'panel'`).Scan(&name, &obtained, &code)
	if err == sql.ErrNoRows {
		return nil
	}
	if err != nil {
		return err
	}
	o.Domain = name
	o.Trusted = obtained.String != "" && code.String == ""
	return nil
}

func (d Deps) https(ctx context.Context, o *HTTPSOut) error {
	return d.DB.R.QueryRowContext(ctx, `SELECT count(*), coalesce(sum(cert_error_code IS NOT NULL AND cert_error_code <> '' OR cert_key_lost = 1 OR cert_put_refused = 1
		OR route_error IS NOT NULL AND route_error <> '' OR cert_source = 'upload' AND certificate_id IS NULL), 0) FROM domains WHERE kind <> 'panel'`).Scan(&o.Domains, &o.NeedsAction)
}

func (d Deps) certs(ctx context.Context, now time.Time, o *CertificatesOut) error {
	rows, err := d.DB.R.QueryContext(ctx, `SELECT c.not_after, EXISTS(SELECT 1 FROM domains d WHERE d.certificate_id = c.id) FROM certificates c LIMIT 200`)
	if err != nil {
		return err
	}
	defer rows.Close()
	var soonest time.Time
	for rows.Next() {
		var na string
		var used bool
		if err := rows.Scan(&na, &used); err != nil {
			return err
		}
		t, err := time.Parse(timeLayout, na)
		if err != nil {
			return err
		}
		o.Count++
		if !used {
			o.Unused++
		}
		switch left := t.Sub(now); {
		case left <= 0:
			o.Expired++
		default:
			if left <= 30*24*time.Hour {
				o.Expiring++
			}
			if soonest.IsZero() || t.Before(soonest) {
				soonest = t
			}
		}
	}
	if !soonest.IsZero() {
		o.SoonestDays = daysCeil(soonest, now)
	}
	return rows.Err()
}

func (d Deps) notifications(ctx context.Context, o *NotificationsOut) error {
	var last sql.NullInt64
	if err := d.DB.R.QueryRowContext(ctx, `SELECT count(*), coalesce(sum(last_error IS NOT NULL AND last_error <> ''), 0), max(last_sent_at) FROM notify_channels`).Scan(&o.Channels, &o.Failing, &last); err != nil {
		return err
	}
	if last.Valid {
		o.LastSentAt = time.Unix(last.Int64, 0).UTC().Format(time.RFC3339)
	}
	return nil
}

func (d Deps) builds(ctx context.Context, o *BuildsOut) error {
	var app int
	if err := d.one(ctx, `SELECT count(*) FROM github_app`, &app); err != nil {
		return err
	}
	o.GitHubApp = app > 0
	return d.one(ctx, `SELECT count(*) FROM git_credentials`, &o.GitTokens)
}

func (d Deps) backups(ctx context.Context, mt housekeeping.MaintenanceOut, mtErr error, o *BackupsOut) error {
	if mtErr != nil {
		return mtErr
	}
	b := mt.Backup
	o.PassphraseSet, o.DailyOn, o.Stale = b.PassphraseSet, b.DailyOn, b.Stale
	if b.Last != nil {
		o.LastAt, o.LastOutcome = b.Last.At.UTC().Format(time.RFC3339), b.Last.Outcome
	}
	if b.Remote != nil {
		switch {
		case !b.Remote.Enabled:
			o.Offsite = "off"
		case b.Remote.LastError != "":
			o.Offsite = "failed"
		default:
			o.Offsite = "ok"
		}
	}
	return nil
}

func (d Deps) updates(mt housekeeping.MaintenanceOut, mtErr error, o *UpdatesOut) error {
	if mtErr != nil {
		return mtErr
	}
	u := mt.Update
	o.Running, o.Newest, o.Newer = u.Current, u.Latest, u.Newer
	if u.Last != nil {
		o.LastOutcome = u.Last.Outcome
	}
	return nil
}

func (d Deps) housekeeping(ctx context.Context, o *HousekeepingOut) error {
	r, ok, err := housekeeping.Last(ctx, d.DB.R, housekeeping.TaskDiskCleanup)
	if err != nil {
		return err
	}
	if ok {
		o.LastAt, o.LastOutcome = r.At.UTC().Format(time.RFC3339), r.Outcome
	}
	if d.Disk != nil {
		if total, free, ok := d.Disk(); ok && total > 0 && free <= total {
			o.DiskPct = int((total - free) * 100 / total)
		}
	}
	return nil
}

func daysCeil(t, now time.Time) int {
	h := t.Sub(now).Hours()
	n := int(h / 24)
	if float64(n)*24 < h {
		n++
	}
	if n < 1 {
		n = 1
	}
	return n
}
