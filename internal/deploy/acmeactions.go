package deploy

import (
	"context"
	"database/sql"
	"errors"

	"github.com/Docker-Hunterpedia/serverdock/internal/actions"
	"github.com/Docker-Hunterpedia/serverdock/internal/agent/proxy"
	"github.com/Docker-Hunterpedia/serverdock/internal/domains"
)

// metaACMEEmail is the meta key of the ACME contact e-mail (plan 0006, D9).
const metaACMEEmail = "acme_email"

// ClearEmailNotice is shown when the contact e-mail is cleared: the CA keeps the
// contact it already has on the account.
const ClearEmailNotice = "Clearing the email doesn't remove it from the existing Let's Encrypt account; ServerDock keeps using that account."

// ACMEOut is the output of acme.get.
type ACMEOut struct {
	// Email is the contact e-mail. It is returned to an admin only (a read token or an
	// MCP client gets Set but never the address).
	Email string `json:"email,omitempty" doc:"the contact e-mail; shown to admins only"`
	Set   bool   `json:"email_set" doc:"a contact e-mail is saved"`
	// CA says which certificate authority issues: letsencrypt (production, the
	// default), custom (the --acme-directory flag) or internal (the hidden test issuer).
	CA string `json:"ca" doc:"letsencrypt, custom (--acme-directory) or internal"`
}

// ACMESetIn is the input of acme.set. The e-mail is not secret, but it is personal
// data: the audit row and the logs never hold it (sd:"secret" redacts it), and only
// acme.get shows it, to an admin. acme.set stays an admin action only while this is the
// whole input: it must become Sensitive if it ever gains a directory or issuer field (D9).
type ACMESetIn struct {
	Email string `json:"email,omitempty" sd:"secret" doc:"one plain e-mail address; omit or leave empty to clear it"`
}

// Validate implements actions.Validator: the strict e-mail of D9 (a), before anything
// else happens. An empty value clears the contact.
func (in ACMESetIn) Validate() error {
	if in.Email == "" {
		return nil
	}
	if _, err := domains.CheckEmail(in.Email); err != nil {
		return err
	}
	return nil
}

// ACMESetOut is the output of acme.set. It never repeats the address.
type ACMESetOut struct {
	Set     bool   `json:"email_set"`
	Applied bool   `json:"applied" doc:"the proxy uses the new contact now"`
	Notice  string `json:"notice,omitempty"`
}

func (d *svcDeps) acmeEmail(ctx context.Context) (string, error) {
	var v sql.NullString
	err := d.DB.R.QueryRowContext(ctx, `SELECT value FROM meta WHERE key = ?`, metaACMEEmail).Scan(&v)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return "", err
	}
	return v.String, nil
}

func registerACMEActions(r *actions.Registry, d *svcDeps) {
	actions.Register(r, actions.Def[actions.None, ACMEOut]{
		Name: "acme.get", Summary: "Read the certificate settings: whether a contact e-mail is saved (the address itself only for admins) and which certificate authority issues.",
		Risk: actions.RiskRead, Scope: actions.ScopeRead,
		Execute: func(ctx context.Context, c actions.Call, _ actions.None) (ACMEOut, error) {
			email, err := d.acmeEmail(ctx)
			if err != nil {
				return ACMEOut{}, err
			}
			out := ACMEOut{Set: email != "", CA: "letsencrypt"}
			if dom := d.Routes.dom; dom != nil && dom.cfg.ACME != nil {
				a, aerr := dom.cfg.ACME(ctx)
				if aerr != nil {
					return ACMEOut{}, aerr
				}
				switch {
				case a.Issuer == proxy.IssuerInternal:
					out.CA = "internal"
				case a.Directory != "":
					out.CA = "custom"
				}
			}
			if c.Actor.Scope() >= actions.ScopeAdmin {
				out.Email = email
			}
			return out, nil
		},
	})
	actions.Register(r, actions.Def[ACMESetIn, ACMESetOut]{
		Name: "acme.set", Summary: "Set or clear the contact e-mail for the certificate authority. It is optional: Let's Encrypt no longer sends expiry mail. One proxy configuration load when it changes. " + ClearEmailNotice,
		Risk: actions.RiskMutate, Scope: actions.ScopeAdmin, Target: func(ACMESetIn) string { return "acme" },
		Execute: func(ctx context.Context, _ actions.Call, in ACMESetIn) (ACMESetOut, error) {
			if err := d.needDomains(); err != nil {
				return ACMESetOut{}, err
			}
			email := ""
			if in.Email != "" {
				var err error
				if email, err = domains.CheckEmail(in.Email); err != nil { // Validate ran; the normal form is what is stored
					return ACMESetOut{}, actions.InvalidInput("%s", err.Error())
				}
			}
			applied, notice, err := d.applyDomainChange(ctx, func() error {
				return d.DB.WriteTx(ctx, func(tx *sql.Tx) error {
					if email == "" {
						_, err := tx.ExecContext(ctx, `DELETE FROM meta WHERE key = ?`, metaACMEEmail)
						return err
					}
					_, err := tx.ExecContext(ctx, `INSERT INTO meta(key, value) VALUES (?, ?) ON CONFLICT(key) DO UPDATE SET value = excluded.value`, metaACMEEmail, email)
					return err
				})
			}, "")
			if err != nil {
				return ACMESetOut{}, err
			}
			if email == "" {
				if notice != "" {
					notice += " "
				}
				notice += ClearEmailNotice
			}
			return ACMESetOut{Set: email != "", Applied: applied, Notice: notice}, nil
		},
	})
}
