package deploy

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/actions"
	"github.com/Docker-Hunterpedia/serverdock/internal/agent"
	"github.com/Docker-Hunterpedia/serverdock/internal/domains"
	"github.com/Docker-Hunterpedia/serverdock/internal/domainstore"
	"github.com/Docker-Hunterpedia/serverdock/internal/proxyspec"
)

// The site rule actions (plan 0037): maintenance mode, logins, path redirects and a domain
// that sends its visitors to another one. Each write is the mutate of a route apply, like a
// domain change: saved and applied under the route lock, and the answer says honestly
// whether the proxy has it. A password is hashed before the lock and never leaves this file.

// SiteLoginOut is one person who may open a protected app. The password is never shown.
type SiteLoginOut struct {
	Username  string `json:"username"`
	UpdatedAt string `json:"updated_at" doc:"when the password was last set (UTC)"`
}

// SiteRedirect is one path redirect.
type SiteRedirect struct {
	From      string `json:"from" doc:"the old path, such as /old-page; matched exactly, with or without a slash at the end"`
	To        string `json:"to" doc:"a path of the same site, or a whole address that starts with https://. The visitor's query is kept"`
	Permanent bool   `json:"permanent,omitempty" doc:"true answers 308: browsers and search engines remember it. false answers 307"`
}

// SiteOut is an app's site rules.
type SiteOut struct {
	Service     string         `json:"service"`
	Maintenance bool           `json:"maintenance" doc:"visitors see the maintenance page; the app keeps running behind it"`
	Message     string         `json:"message,omitempty" doc:"the maintenance page's own text; absent: ServerDock's"`
	Logins      []SiteLoginOut `json:"logins" doc:"who may open the app; empty: everyone"`
	Redirects   []SiteRedirect `json:"redirects"`
	// PlainHTTP: the app is also reachable on a public port, where a password travels unencrypted.
	PlainHTTP bool `json:"plain_http,omitempty" doc:"the app also has a public port: a login there travels without encryption"`
}

// SiteChangeOut is the output of the actions that change site rules.
type SiteChangeOut struct {
	Site    SiteOut `json:"site"`
	Applied bool    `json:"applied" doc:"the proxy serves this change now"`
	Notice  string  `json:"notice,omitempty"`
}

// SetMaintenanceIn is the input of services.set_maintenance.
type SetMaintenanceIn struct {
	Service string  `json:"service" doc:"<project>/<service>"`
	On      bool    `json:"on"`
	Message *string `json:"message,omitempty" doc:"the page's text, at most 500 characters, shown as plain text; empty goes back to ServerDock's; left out keeps the saved one"`
}

// Validate implements actions.Validator.
func (in SetMaintenanceIn) Validate() error {
	if _, _, err := splitRef(in.Service); err != nil {
		return err
	}
	if in.Message != nil {
		return proxyspec.ValidateMessage(*in.Message)
	}
	return nil
}

// SetLoginIn is the input of services.set_login.
type SetLoginIn struct {
	Service  string `json:"service" doc:"<project>/<service>"`
	Username string `json:"username" doc:"at most 64 characters, no colon"`
	Password string `json:"password" sd:"secret" doc:"8 to 256 characters. It is stored as a hash and never shown again"`
}

// Validate implements actions.Validator.
func (in SetLoginIn) Validate() error {
	if _, _, err := splitRef(in.Service); err != nil {
		return err
	}
	if err := proxyspec.ValidateLoginUser(in.Username); err != nil {
		return err
	}
	return proxyspec.ValidatePassword(in.Password)
}

// RemoveLoginIn is the input of services.remove_login.
type RemoveLoginIn struct {
	Service  string `json:"service" doc:"<project>/<service>"`
	Username string `json:"username"`
	// OpenSite is the caller saying that they know what removing the last login does.
	OpenSite bool `json:"open_site,omitempty" doc:"needed to remove the last login: the app is then open to everyone"`
}

// Validate implements actions.Validator.
func (in RemoveLoginIn) Validate() error {
	if _, _, err := splitRef(in.Service); err != nil {
		return err
	}
	return proxyspec.ValidateLoginUser(in.Username)
}

// SetRedirectsIn is the input of services.set_redirects.
type SetRedirectsIn struct {
	Service   string         `json:"service" doc:"<project>/<service>"`
	Redirects []SiteRedirect `json:"redirects" doc:"the complete list, at most 50; an empty list removes them all"`
}

// Validate implements actions.Validator.
func (in SetRedirectsIn) Validate() error {
	if _, _, err := splitRef(in.Service); err != nil {
		return err
	}
	_, err := in.clean()
	return err
}

func (in SetRedirectsIn) clean() ([]proxyspec.Redirect, error) {
	out := make([]proxyspec.Redirect, 0, len(in.Redirects))
	for i, r := range in.Redirects {
		from, err := proxyspec.CleanFrom(r.From)
		if err != nil {
			return nil, fmt.Errorf("redirects[%d].from: %w", i, err)
		}
		if err := proxyspec.ValidateTo(r.To); err != nil {
			return nil, fmt.Errorf("redirects[%d].to: %w", i, err)
		}
		out = append(out, proxyspec.Redirect{From: from, To: r.To, Permanent: r.Permanent})
	}
	return out, proxyspec.ValidateRedirects(out)
}

// DomainRedirectIn is the input of domains.set_redirect.
type DomainRedirectIn struct {
	Name      string `json:"name" doc:"the domain that sends its visitors away"`
	To        string `json:"to" doc:"another domain of the same service; empty: the domain serves the app itself"`
	Permanent bool   `json:"permanent,omitempty" doc:"true answers 308: browsers and search engines remember it. false answers 307"`
}

// Validate implements actions.Validator.
func (in DomainRedirectIn) Validate() error {
	if err := (DomainRefIn{Name: in.Name}).Validate(); err != nil {
		return err
	}
	if in.To == "" {
		return nil
	}
	return DomainRefIn{Name: in.To}.Validate()
}

func (d *svcDeps) site(ctx context.Context, ref string) (SiteOut, error) {
	r, err := d.load(ctx, d.DB.R, ref)
	if err != nil {
		return SiteOut{}, err
	}
	out := SiteOut{Service: r.project + "/" + r.name, Maintenance: r.maintenance, Message: r.maintenanceMsg,
		Logins: []SiteLoginOut{}, Redirects: []SiteRedirect{}, PlainHTTP: r.publicPort.Valid}
	rows, err := d.DB.R.QueryContext(ctx, `SELECT username, updated_at FROM site_logins WHERE service_id = ? ORDER BY username`, r.id)
	if err != nil {
		return SiteOut{}, err
	}
	defer rows.Close()
	for rows.Next() {
		var l SiteLoginOut
		var at int64
		if err := rows.Scan(&l.Username, &at); err != nil {
			return SiteOut{}, err
		}
		l.UpdatedAt = unixText(at)
		out.Logins = append(out.Logins, l)
	}
	if err := rows.Err(); err != nil {
		return SiteOut{}, err
	}
	rows.Close()
	reds, err := d.DB.R.QueryContext(ctx, `SELECT path, target, permanent FROM path_redirects WHERE service_id = ? ORDER BY id`, r.id)
	if err != nil {
		return SiteOut{}, err
	}
	defer reds.Close()
	for reds.Next() {
		var x SiteRedirect
		var permanent int
		if err := reds.Scan(&x.From, &x.To, &permanent); err != nil {
			return SiteOut{}, err
		}
		x.Permanent = permanent == 1
		out.Redirects = append(out.Redirects, x)
	}
	return out, reds.Err()
}

func unixText(sec int64) string { return time.Unix(sec, 0).UTC().Format(timeLayout) }

// rulesTooLarge is why a change is refused when a server's rules no longer fit one request.
const rulesTooLarge = "the redirects, logins and messages of the apps on this server are too large together; remove some first"

// onServer points ctx at the server of a service and refuses a rule its agent cannot serve.
// tightens is false for a change that only takes a rule away: that is always allowed.
func (d *svcDeps) onServer(ctx context.Context, service int64, tightens bool) (context.Context, string, error) {
	server, err := d.serverOfServiceID(ctx, service)
	if err != nil || server == "" {
		return ctx, "", err
	}
	if d.Gate == nil {
		return ctx, "", actions.Conflict("the sites of services on %s are not available here", agent.CleanText(server, 64))
	}
	if err := d.proxyGate(ctx, server); err != nil {
		return ctx, "", err
	}
	if tightens {
		if err := d.Gate.Check(ctx, RemoteServer(server), agent.CapProxy, agent.CapRules); err != nil {
			if errors.Is(err, ErrAgentTooOld) {
				return ctx, "", actions.ConflictCode("server_agent_old", "the agent on %s is older than this feature: upgrade it on the Servers page, then try again", agent.CleanText(server, 64))
			}
			return ctx, "", gateConflict(err)
		}
	}
	return withDomainServer(ctx, server), server, nil
}

// changeSite runs one site rule change of a service. write runs in the transaction.
func (d *svcDeps) changeSite(ctx context.Context, ref string, tightens bool, write func(tx *sql.Tx, r svcRow) error) (SiteChangeOut, error) {
	r, err := d.load(ctx, d.DB.R, ref)
	if err != nil {
		return SiteChangeOut{}, err
	}
	if tightens && !hasWebPort(ctx, d.DB.R, r) {
		return SiteChangeOut{}, actions.InvalidInput("this service has no container port, so it has no site; set a port first, or deploy a version whose serverdock.toml names one")
	}
	ctx, server, err := d.onServer(ctx, r.id, tightens)
	if err != nil {
		return SiteChangeOut{}, err
	}
	applied, notice, err := d.applyDomainChange(ctx, func() error {
		return d.DB.WriteTx(ctx, func(tx *sql.Tx) error {
			cur, err := d.load(ctx, tx, ref) // again: the service may have gone while the lock was waited for
			if err != nil {
				return err
			}
			if err := write(tx, cur); err != nil {
				return err
			}
			if !tightens {
				return nil
			}
			rules, err := readRules(ctx, tx, server, false)
			if err != nil {
				return err
			}
			if rules.size() > proxyspec.MaxRulesBytes {
				return actions.Conflict("%s", rulesTooLarge)
			}
			return nil
		})
	}, "")
	if err != nil {
		return SiteChangeOut{}, err
	}
	out, err := d.site(ctx, ref)
	return SiteChangeOut{Site: out, Applied: applied, Notice: notice}, err
}

func (d *svcDeps) setMaintenance(ctx context.Context, in SetMaintenanceIn) (SiteChangeOut, error) {
	return d.changeSite(ctx, in.Service, in.On, func(tx *sql.Tx, r svcRow) error {
		msg := r.maintenanceMsg
		if in.Message != nil {
			msg = *in.Message
		}
		_, err := tx.ExecContext(ctx, `UPDATE services SET maintenance = ?, maintenance_message = ?, updated_at = ? WHERE id = ?`, in.On, msg, d.stamp(), r.id)
		return err
	})
}

func (d *svcDeps) setLogin(ctx context.Context, in SetLoginIn) (SiteChangeOut, error) {
	hash, err := proxyspec.HashPassword(in.Password) // before any lock: it takes a noticeable part of a second
	if err != nil {
		return SiteChangeOut{}, errors.New("the password could not be stored")
	}
	return d.changeSite(ctx, in.Service, true, func(tx *sql.Tx, r svcRow) error {
		now := d.Now().Unix()
		if _, err := tx.ExecContext(ctx, `INSERT INTO site_logins(service_id, username, password_hash, created_at, updated_at) VALUES (?, ?, ?, ?, ?)
			ON CONFLICT(service_id, username) DO UPDATE SET password_hash = excluded.password_hash, updated_at = excluded.updated_at`, r.id, in.Username, hash, now, now); err != nil {
			return err
		}
		var n int
		if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM site_logins WHERE service_id = ?`, r.id).Scan(&n); err != nil {
			return err
		}
		if n > proxyspec.MaxLogins {
			return actions.Conflict("an app has at most %d logins", proxyspec.MaxLogins)
		}
		return nil
	})
}

func (d *svcDeps) removeLogin(ctx context.Context, in RemoveLoginIn) (SiteChangeOut, error) {
	return d.changeSite(ctx, in.Service, false, func(tx *sql.Tx, r svcRow) error {
		res, err := tx.ExecContext(ctx, `DELETE FROM site_logins WHERE service_id = ? AND username = ?`, r.id, in.Username)
		if err != nil {
			return err
		}
		if n, _ := res.RowsAffected(); n == 0 {
			return actions.NotFound("no such login")
		}
		if err := keptShut(ctx, tx, r.id); err != nil {
			return err
		}
		var left bool
		if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM site_logins WHERE service_id = ?)`, r.id).Scan(&left); err != nil {
			return err
		}
		if !left {
			// Counted here too: two removals may each have passed the guard (plan 0045).
			var seeded bool
			if err := tx.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM previews v JOIN services s ON s.project_id = v.project_id WHERE s.id = ? AND (v.seeded_at IS NOT NULL OR v.seed_started_at IS NOT NULL))`, r.id).Scan(&seeded); err != nil {
				return err
			}
			if seeded {
				return actions.Conflict("%s", lastPreviewLoginMessage)
			}
		}
		if !left && !in.OpenSite {
			return actions.ConflictCode("last_login", "this is the last login: without it %s is open to everyone. Send open_site to remove it anyway", in.Service)
		}
		return nil
	})
}

func (d *svcDeps) setRedirects(ctx context.Context, in SetRedirectsIn) (SiteChangeOut, error) {
	list, err := in.clean()
	if err != nil {
		return SiteChangeOut{}, actions.InvalidInput("%v", err)
	}
	return d.changeSite(ctx, in.Service, len(list) > 0, func(tx *sql.Tx, r svcRow) error {
		if _, err := tx.ExecContext(ctx, `DELETE FROM path_redirects WHERE service_id = ?`, r.id); err != nil {
			return err
		}
		for _, x := range list {
			if _, err := tx.ExecContext(ctx, `INSERT INTO path_redirects(service_id, path, target, permanent, created_at) VALUES (?, ?, ?, ?, ?)`,
				r.id, x.From, x.To, x.Permanent, d.Now().Unix()); err != nil {
				return err
			}
		}
		return nil
	})
}

func (d *svcDeps) setDomainRedirect(ctx context.Context, in DomainRedirectIn) (DomainChangeOut, error) {
	if err := d.needDomains(); err != nil {
		return DomainChangeOut{}, err
	}
	cur, err := d.DomainStore.Get(ctx, in.Name)
	if err != nil {
		return DomainChangeOut{}, mapDomainErr(err)
	}
	if cur.Kind != domainstore.KindApp {
		return DomainChangeOut{}, actions.Conflict("the panel's own domain can't be redirected")
	}
	to := ""
	if in.To != "" {
		n, err := domains.ParseName(in.To)
		if err != nil {
			return DomainChangeOut{}, actions.InvalidInput("the domain to redirect to isn't valid")
		}
		if to = n.ASCII; to == cur.Name {
			return DomainChangeOut{}, actions.InvalidInput("a domain can't redirect to itself")
		}
	}
	ctx, _, err = d.onServer(ctx, cur.ServiceID, to != "")
	if err != nil {
		return DomainChangeOut{}, err
	}
	applied, notice, err := d.applyDomainChange(ctx, func() error {
		return d.DB.WriteTx(ctx, func(tx *sql.Tx) error {
			var target sql.NullInt64
			if to != "" {
				var away sql.NullInt64
				err := tx.QueryRowContext(ctx, `SELECT t.id, t.redirect_to_id FROM domains t JOIN domains f ON f.service_id = t.service_id WHERE t.name = ? AND f.name = ? AND t.kind = 'app'`, to, cur.Name).Scan(&target, &away)
				if errors.Is(err, sql.ErrNoRows) {
					return actions.InvalidInput("%s is not a domain of this service; add it first", to)
				} else if err != nil {
					return err
				}
				if away.Valid {
					return actions.Conflict("%s is itself redirected to another domain; choose that one", to)
				}
				var used bool
				if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM domains x JOIN domains f ON x.redirect_to_id = f.id WHERE f.name = ?)`, cur.Name).Scan(&used); err != nil {
					return err
				}
				if used {
					return actions.Conflict("other domains redirect to %s; change those first", cur.Name)
				}
			}
			_, err := tx.ExecContext(ctx, `UPDATE domains SET redirect_to_id = ?, redirect_permanent = ? WHERE name = ? AND kind = 'app'`, target, in.Permanent && to != "", cur.Name)
			return err
		})
	}, "")
	if err != nil {
		return DomainChangeOut{}, err
	}
	out, err := d.oneDomainOut(ctx, cur.Name)
	return DomainChangeOut{Domain: out, Applied: applied, Notice: notice}, err
}

func registerSiteActions(r *actions.Registry, d *svcDeps) {
	actions.Register(r, actions.Def[ServiceRefIn, SiteOut]{
		Name: "services.site", Summary: "An app's site rules: maintenance mode, who may open it, and its path redirects. Passwords are never shown.",
		Risk: actions.RiskRead, Scope: actions.ScopeRead,
		Execute: func(ctx context.Context, _ actions.Call, in ServiceRefIn) (SiteOut, error) {
			return d.site(ctx, in.Service)
		},
	})
	actions.Register(r, actions.Def[SetMaintenanceIn, SiteChangeOut]{
		Name: "services.set_maintenance", Summary: "Turn maintenance mode on or off. While it is on, visitors see a page with your message (HTTP 503) and the app keeps running behind it. Applies now to new requests. A connection that is already open, such as a WebSocket, stays until it closes.",
		Risk: actions.RiskMutate, Scope: actions.ScopeWrite, Target: func(in SetMaintenanceIn) string { return in.Service },
		Execute: func(ctx context.Context, _ actions.Call, in SetMaintenanceIn) (SiteChangeOut, error) {
			return d.setMaintenance(ctx, in)
		},
	})
	actions.Register(r, actions.Def[SetLoginIn, SiteChangeOut]{
		Name: "services.set_login", Summary: "Add a person who may open the app, or set a new password for one. The first login closes the app to everyone else, on every domain and on its public port. Applies now to new requests. A connection that is already open, such as a WebSocket, stays until it closes.",
		Risk: actions.RiskMutate, Scope: actions.ScopeAdmin, Target: func(in SetLoginIn) string { return in.Service },
		Execute: func(ctx context.Context, _ actions.Call, in SetLoginIn) (SiteChangeOut, error) {
			return d.setLogin(ctx, in)
		},
	})
	actions.Register(r, actions.Def[RemoveLoginIn, SiteChangeOut]{
		Name: "services.remove_login", Summary: "Remove a person who may open the app. Removing the last one opens the app to everyone and needs open_site. Applies now to new requests. A connection that is already open, such as a WebSocket, stays until it closes.",
		Risk: actions.RiskMutate, Scope: actions.ScopeAdmin, Target: func(in RemoveLoginIn) string { return in.Service },
		Execute: func(ctx context.Context, _ actions.Call, in RemoveLoginIn) (SiteChangeOut, error) {
			return d.removeLogin(ctx, in)
		},
	})
	actions.Register(r, actions.Def[SetRedirectsIn, SiteChangeOut]{
		Name: "services.set_redirects", Summary: "Set the app's path redirects (the complete list). Each sends one exact path to another path or address. Applies now.",
		Risk: actions.RiskMutate, Scope: actions.ScopeAdmin, Target: func(in SetRedirectsIn) string { return in.Service },
		Execute: func(ctx context.Context, _ actions.Call, in SetRedirectsIn) (SiteChangeOut, error) {
			return d.setRedirects(ctx, in)
		},
	})
	actions.Register(r, actions.Def[DomainRedirectIn, DomainChangeOut]{
		Name: "domains.set_redirect", Summary: "Send a domain's visitors to another domain of the same service, such as www to the main one; the path is kept. An empty target makes the domain serve the app again. Applies now, with no proxy reload.",
		Risk: actions.RiskMutate, Scope: actions.ScopeAdmin, Target: func(in DomainRedirectIn) string { return in.Name },
		Execute: func(ctx context.Context, _ actions.Call, in DomainRedirectIn) (DomainChangeOut, error) {
			return d.setDomainRedirect(ctx, in)
		},
	})
}
