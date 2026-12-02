package deploy

import (
	"context"
	"database/sql"
	"errors"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/domains"
	"github.com/Docker-Hunterpedia/serverdock/internal/domainstore"
)

// The panel domain's control-plane state (plan 0006 step 10, D14 and D15): what the
// proxy has committed, whether the domain is "trusted for redirects", the break-glass
// switch and the re-secure checklist. Nothing here is a timer: every answer is
// computed when it is asked for.

// Meta keys of the panel domain.
const (
	metaPanelKeepIP    = "panel_keep_ip"           // "1" when the Settings switch is on
	metaKeepIPFlagLast = "panel_keep_ip_flag_last" // "1" or "0": --panel-keep-ip at the last start
	metaReenrol        = "totp_reenrol"            // the re-secure checklist: pending, done or dismissed
)

// Checklist states (meta totp_reenrol; absent means never raised).
const (
	ChecklistPending   = "pending"
	ChecklistDone      = "done"
	ChecklistDismissed = "dismissed"
)

// Keep-IP sources.
const (
	KeepIPNone   = "none"
	KeepIPSwitch = "switch"
	KeepIPFlag   = "flag"
)

// PanelEval is one evaluation of the panel domain.
type PanelEval struct {
	// Configured is the panel domain in the database ("" none); Committed is the one in
	// the last successfully loaded proxy configuration. Nothing is trusted until they
	// are the same.
	Configured, Committed string
	Row                   domainstore.Domain
	// Known is false when the agent could not be asked.
	Known     bool
	Present   bool
	Trusted   bool
	NotBefore time.Time
	NoRoots   bool
	KeepIP    bool
	// KeepIPSource is KeepIPNone, KeepIPSwitch or KeepIPFlag.
	KeepIPSource string
	// Failure: a cert_failed of kind unauthorized, dns or connection is newer than the
	// later of the last cert_obtained and the served certificate's NotBefore.
	Failure bool
	// TrustedForRedirects is D14's condition: committed, trusted, no such failure, and
	// keep-IP off. The IP redirect and the IP sign-in refusal both follow it.
	TrustedForRedirects bool
}

// failureCode: the CA errors that mean the name no longer validates here (D14).
func failureCode(code string) bool {
	return code == domains.CodeUnauthorized || code == domains.CodeDNS || code == domains.CodeConnection
}

// PanelDomain is the panel domain of the last successfully loaded configuration
// ("" none). The control plane's Host allowlist follows it (api.PanelGuard).
func (r *Routes) PanelDomain() string {
	d := r.dom
	if d == nil {
		return ""
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.appliedPanel
}

// RefuseSignIn is api.PanelGuard: the IP sign-in is refused while the panel domain is
// trusted for redirects. Evaluating it raises the re-secure checklist (EvalPanel).
func (r *Routes) RefuseSignIn(ctx context.Context) (string, bool) {
	e := r.EvalPanel(ctx)
	return e.Committed, e.TrustedForRedirects
}

// KeepIPState is whether the panel keeps working on the IP address, and why.
func (r *Routes) KeepIPState(ctx context.Context) (bool, string) {
	if r.dom != nil && r.dom.cfg.KeepIPFlag {
		return true, KeepIPFlag
	}
	var v sql.NullString
	if err := r.db.R.QueryRowContext(ctx, `SELECT value FROM meta WHERE key = ?`, metaPanelKeepIP).Scan(&v); err == nil && v.String == "1" {
		return true, KeepIPSwitch
	}
	return false, KeepIPNone
}

// EvalPanel evaluates the panel domain. Any evaluation that finds a trusted panel
// certificate raises the re-secure checklist, whatever keep-IP says: a lost
// cert_obtained event cannot delay it (D14, Revision 5).
func (r *Routes) EvalPanel(ctx context.Context) PanelEval {
	var e PanelEval
	d := r.dom
	if d == nil {
		return e
	}
	d.mu.Lock()
	e.Committed = d.appliedPanel
	d.mu.Unlock()
	row, ok, err := d.cfg.Store.GetPanel(ctx)
	e.KeepIP, e.KeepIPSource = r.KeepIPState(ctx)
	if err != nil || !ok {
		return e
	}
	e.Configured, e.Row = row.Name, row
	if d.cfg.NoRoots != nil {
		e.NoRoots = d.cfg.NoRoots()
	} else {
		e.NoRoots = noSystemRoots()
	}
	if e.Committed == "" || e.Committed != row.Name || d.cfg.Status == nil {
		return e
	}
	cctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	sts, err := d.cfg.Status(cctx, []string{row.Name})
	cancel()
	if err != nil {
		return e
	}
	for _, st := range sts {
		if st.Host != row.Name {
			continue
		}
		e.Known, e.Present, e.Trusted = true, st.Present, st.Trusted
		if t, perr := time.Parse(time.RFC3339, st.NotBefore); perr == nil {
			e.NotBefore = t
		}
	}
	if e.Trusted {
		r.raiseChecklist(ctx)
		basis := row.ObtainedAt()
		if e.NotBefore.After(basis) {
			basis = e.NotBefore
		}
		e.Failure = failureCode(row.CertErrorCode) && row.ErrAt().After(basis)
	}
	e.TrustedForRedirects = e.Trusted && !e.KeepIP && !e.Failure
	return e
}

// ChecklistState reads meta totp_reenrol ("" never raised).
func (r *Routes) ChecklistState(ctx context.Context) string {
	var v sql.NullString
	if err := r.db.R.QueryRowContext(ctx, `SELECT value FROM meta WHERE key = ?`, metaReenrol).Scan(&v); err != nil && !errors.Is(err, sql.ErrNoRows) {
		return ""
	}
	return v.String
}

// raiseChecklist sets pending once; a checklist that was done or dismissed is not
// raised again until the panel domain changes.
func (r *Routes) raiseChecklist(ctx context.Context) {
	if r.ChecklistState(ctx) != "" {
		return
	}
	if err := r.db.WriteTx(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `INSERT INTO meta(key, value) VALUES (?, ?) ON CONFLICT(key) DO NOTHING`, metaReenrol, ChecklistPending)
		return err
	}); err != nil {
		r.log.Warn("the re-secure checklist could not be raised", "err", err.Error())
	}
}

// resetChecklistTx forgets the checklist (the panel domain changed or was cleared).
func resetChecklistTx(ctx context.Context, tx *sql.Tx) error {
	_, err := tx.ExecContext(ctx, `DELETE FROM meta WHERE key = ?`, metaReenrol)
	return err
}

func (r *Routes) setChecklist(ctx context.Context, from, to string) (bool, error) {
	changed := false
	err := r.db.WriteTx(ctx, func(tx *sql.Tx) error {
		res, err := tx.ExecContext(ctx, `UPDATE meta SET value = ? WHERE key = ? AND value = ?`, to, metaReenrol, from)
		if err != nil {
			return err
		}
		n, _ := res.RowsAffected()
		changed = n > 0
		return nil
	})
	return changed, err
}

// ReenrolledOn is called after auth.totp_reenroll_confirm succeeded, with the request's
// normalised Host. The checklist clears only when that Host is the panel domain and its
// certificate is trusted now (D14): setting the authenticator up again on the IP
// address proves nothing about a connection that was watched.
func (r *Routes) ReenrolledOn(ctx context.Context, host string) {
	if r.dom == nil || host == "" {
		return
	}
	e := r.EvalPanel(ctx)
	if e.Committed == "" || host != e.Committed || !e.Trusted {
		return
	}
	if _, err := r.setChecklist(ctx, ChecklistPending, ChecklistDone); err != nil {
		r.log.Warn("the re-secure checklist could not be marked done", "err", err.Error())
	}
}

// DismissChecklist clears a pending checklist without the work being done (audited by
// the action).
func (r *Routes) DismissChecklist(ctx context.Context) (bool, error) {
	return r.setChecklist(ctx, ChecklistPending, ChecklistDismissed)
}
