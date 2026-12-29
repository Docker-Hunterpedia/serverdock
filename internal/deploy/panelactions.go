package deploy

import (
	"context"
	"database/sql"
	"errors"
	"slices"
	"strings"

	"github.com/Docker-Hunterpedia/serverdock/internal/actions"
	"github.com/Docker-Hunterpedia/serverdock/internal/agent"
	"github.com/Docker-Hunterpedia/serverdock/internal/agent/proxy"
	"github.com/Docker-Hunterpedia/serverdock/internal/auth"
	"github.com/Docker-Hunterpedia/serverdock/internal/domains"
	"github.com/Docker-Hunterpedia/serverdock/internal/domainstore"
)

// The panel actions of plan 0006 step 10: panel.status, panel.set_domain,
// panel.set_keep_ip, auth.totp_reenrol_dismiss and the system action that records
// --panel-keep-ip at start.

// ChecklistItem is one line of the re-secure checklist: the M2 action it links to.
type ChecklistItem struct {
	Action string `json:"action" doc:"the action that does it"`
	Label  string `json:"label"`
}

// ChecklistOut is the re-secure checklist (G5, D14).
type ChecklistOut struct {
	State   string          `json:"state" doc:"pending, done or dismissed"`
	Pending bool            `json:"pending"`
	Domain  string          `json:"domain,omitempty" doc:"where to do it"`
	Message string          `json:"message,omitempty"`
	Items   []ChecklistItem `json:"items,omitempty"`
}

// PanelStatusOut is the output of panel.status.
type PanelStatusOut struct {
	Domain  string `json:"domain,omitempty" doc:"the panel domain, if one is set"`
	Unicode string `json:"unicode,omitempty"`
	// Applied: the proxy has the domain in the configuration it last loaded.
	Applied bool             `json:"applied"`
	State   string           `json:"state,omitempty" doc:"the certificate state of the panel domain"`
	Code    string           `json:"code,omitempty"`
	Message *domains.Message `json:"message,omitempty"`
	// NotAfter is the end date of the panel domain's certificate, as the domain list gives it.
	NotAfter string `json:"not_after,omitempty" doc:"when the panel domain's certificate ends (RFC 3339); left out when the proxy does not know the date or no panel domain is set"`
	Trusted  bool   `json:"trusted" doc:"the certificate is trusted by this server's system roots"`
	// TrustedForRedirects: the IP address redirects to the domain and sign-in on the IP
	// address is refused (D14).
	TrustedForRedirects bool          `json:"trusted_for_redirects"`
	KeepIP              bool          `json:"keep_ip" doc:"the panel keeps working on the IP address"`
	KeepIPSource        string        `json:"keep_ip_source" doc:"none, switch or flag"`
	Checklist           *ChecklistOut `json:"checklist,omitempty"`
	NoRoots             bool          `json:"no_roots,omitempty" doc:"this server has no system CA certificates, so trust cannot be confirmed"`
	DroppedEvents       int64         `json:"dropped_events" doc:"certificate events ServerDock received and could not write; events Caddy drops are not counted"`
	ConfigError         string        `json:"config_error,omitempty"`
	// Records are ServerDock's DNS records of the panel domain; changing or clearing the
	// domain deletes them.
	Records []DomainRecordOut `json:"records,omitempty" doc:"ServerDock's DNS records of the panel domain, deleted when the domain is changed or cleared"`
}

// PanelDomainIn is the input of panel.set_domain.
type PanelDomainIn struct {
	Domain string `json:"domain,omitempty" doc:"the panel's own DNS name; omit or leave empty to clear it"`
}

// Validate implements actions.Validator.
func (in PanelDomainIn) Validate() error {
	if len(in.Domain) > 300 {
		return errors.New("the name is too long")
	}
	return nil
}

// PanelDomainOut is the output of panel.set_domain.
type PanelDomainOut struct {
	Domain  string `json:"domain,omitempty"`
	Changed bool   `json:"changed"`
	Applied bool   `json:"applied" doc:"the proxy uses the new setting now"`
	Notice  string `json:"notice,omitempty"`
	// RecordResult says what happened to the DNS record of the domain that was replaced.
	RecordResult *DNSResultOut `json:"record_result,omitempty" doc:"what happened to the DNS records of the domain that was changed or cleared"`
}

// KeepIPIn is the input of panel.set_keep_ip.
type KeepIPIn struct {
	On bool `json:"on"`
}

// Validate implements actions.Validator.
func (KeepIPIn) Validate() error { return nil }

// KeepIPOut is the output of panel.set_keep_ip.
type KeepIPOut struct {
	KeepIP       bool   `json:"keep_ip" doc:"in effect now"`
	KeepIPSource string `json:"keep_ip_source"`
	Applied      bool   `json:"applied"`
	Notice       string `json:"notice,omitempty"`
}

// DismissOut is the output of auth.totp_reenrol_dismiss.
type DismissOut struct {
	Dismissed bool `json:"dismissed"`
}

// KeepIPFlagIn is the input of panel.record_keep_ip_flag (system only).
type KeepIPFlagIn struct {
	On bool `json:"on"`
}

// Validate implements actions.Validator.
func (KeepIPFlagIn) Validate() error { return nil }

// KeepIPFlagOut is its output.
type KeepIPFlagOut struct {
	On bool `json:"on"`
}

// SetupNotice is what an admin is told when a panel domain is saved.
const panelSetNotice = "Once the domain has a trusted certificate, this address redirects to it and signing in here is switched off, except over an SSH tunnel to localhost. Open the panel at the new address and sign in there; the first visit needs a new sign-in."

// checklistMessage is the copy of the re-secure checklist (D14).
func checklistMessage(domain string) string {
	return "Your sign-in was set up over a self-signed connection, which someone on the network could have watched. At https://" + domain +
		": 1. set up your authenticator again, 2. change your password, 3. make new recovery codes, 4. sign out other sessions."
}

func checklistItems() []ChecklistItem {
	return []ChecklistItem{
		{Action: "auth.totp_reenroll_begin", Label: "Set up your authenticator again"},
		{Action: "auth.password_change", Label: "Change your password"},
		{Action: "auth.recovery_regenerate", Label: "Make new recovery codes"},
		{Action: "auth.sessions_revoke", Label: "Sign out other sessions"},
	}
}

func (d *svcDeps) panelStatus(ctx context.Context) (PanelStatusOut, error) {
	var out PanelStatusOut
	e := d.Routes.EvalPanel(ctx)
	out.KeepIP, out.KeepIPSource = e.KeepIP, e.KeepIPSource
	out.Trusted, out.TrustedForRedirects, out.NoRoots = e.Trusted, e.TrustedForRedirects, e.NoRoots
	out.DroppedEvents = proxy.DroppedEvents()
	out.ConfigError = d.Routes.DomainStatus().ConfigError
	if e.Configured != "" {
		out.Domain = e.Configured
		out.Applied = e.Committed == e.Configured
		if n, err := domains.ParseName(e.Configured); err == nil && n.Differs() {
			out.Unicode = n.Unicode
		}
		if o, err := d.domainOuts(ctx, []domainstore.Domain{e.Row}); err == nil && len(o) == 1 {
			out.State, out.Code, out.Message, out.NotAfter = o[0].State, o[0].Code, o[0].Message, o[0].NotAfter
			out.Records = o[0].Records
		}
	}
	if st := d.Routes.ChecklistState(ctx); st != "" {
		cl := &ChecklistOut{State: st, Pending: st == ChecklistPending}
		if cl.Pending {
			dom := e.Configured
			cl.Domain, cl.Message, cl.Items = dom, checklistMessage(dom), checklistItems()
		}
		out.Checklist = cl
	}
	return out, nil
}

func (d *svcDeps) setMeta(ctx context.Context, tx *sql.Tx, key, value string) error {
	if value == "" {
		_, err := tx.ExecContext(ctx, `DELETE FROM meta WHERE key = ?`, key)
		return err
	}
	_, err := tx.ExecContext(ctx, `INSERT INTO meta(key, value) VALUES (?, ?) ON CONFLICT(key) DO UPDATE SET value = excluded.value`, key, value)
	return err
}

func registerPanelActions(r *actions.Registry, d *svcDeps) {
	actions.Register(r, actions.Def[actions.None, PanelStatusOut]{
		Name: "panel.status", Summary: "The panel domain: its certificate state, whether the IP address redirects to it, whether signing in on the IP address is switched off, the keep-IP switch and the re-secure checklist.",
		Risk: actions.RiskRead, Scope: actions.ScopeRead,
		Execute: func(ctx context.Context, _ actions.Call, _ actions.None) (PanelStatusOut, error) {
			if d.DomainStore == nil || !d.Routes.Domains() {
				return PanelStatusOut{KeepIPSource: KeepIPNone}, nil
			}
			return d.panelStatus(ctx)
		},
	})
	actions.Register(r, actions.Def[PanelDomainIn, PanelDomainOut]{
		Name: "panel.set_domain", Summary: "Set, change or clear the panel's own domain. The panel gets a Let's Encrypt certificate for it; once it is trusted, the IP address redirects to it and signing in on the IP address is switched off (except over an SSH tunnel). One proxy configuration load. Needs a two-factor code from the last 5 minutes; API tokens are always denied.",
		Risk: actions.RiskMutate, Scope: actions.ScopeAdmin, Sensitive: true, SessionOnly: true, RecentCode: true,
		Target: func(in PanelDomainIn) string { return "panel" },
		Execute: func(ctx context.Context, c actions.Call, in PanelDomainIn) (PanelDomainOut, error) {
			if err := d.needDomains(); err != nil {
				return PanelDomainOut{}, err
			}
			if in.Domain != "" && d.Routes.dom.cfg.Guest {
				return PanelDomainOut{}, actions.Conflict("the panel cannot have a domain while another panel on this server holds ports 80 and 443. Set it after the move")
			}
			if in.Domain != "" {
				// The internal CA may sign every name inside its zones, the panel's never.
				if ca, err := d.DomainStore.ZoneOverName(ctx, in.Domain); err != nil {
					return PanelDomainOut{}, err
				} else if ca != "" {
					return PanelDomainOut{}, actions.Conflict("that name is inside a zone of the internal CA %s: remove the authority first, or use another name", agent.CleanText(ca, 64))
				}
			}
			hosts := d.Routes.dom.cfg.PanelHosts()
			changed, signedOut, keep, old := false, false, "", ""
			var jc auth.JobCanceller
			if d.Routes != nil {
				jc = d.Routes.CancelJobs
			}
			afterEnd := func() {}
			applied, notice, err := d.applyDomainChange(ctx, func() error {
				return d.DB.WriteTx(ctx, func(tx *sql.Tx) error {
					old = ""
					err := tx.QueryRowContext(ctx, `SELECT name FROM domains WHERE kind = 'panel'`).Scan(&old)
					if err != nil && !errors.Is(err, sql.ErrNoRows) {
						return err
					}
					err = nil
					if in.Domain == "" {
						changed, err = d.DomainStore.ClearPanelTx(ctx, tx)
					} else if err = checkPanelName(ctx, tx, in.Domain); err == nil {
						var row domainstore.Domain
						row, changed, err = d.DomainStore.SetPanelTx(ctx, tx, in.Domain, hosts)
						if err == nil && d.DNS != nil {
							// A record of this name that waits to be deleted is needed again.
							err = domainstore.RetakeDNSRecordsTx(ctx, tx, row.Name, row.ID, "", d.Now())
						}
					}
					if err != nil {
						return err
					}
					signedOut, keep = changed && old != "", ""
					if signedOut {
						// The caller stays signed in only if the request is known not to have come
						// through the old name, nor the one the proxy still runs on.
						if h := c.Actor.Host(); h != "" && h != old && h != d.Routes.PanelDomain() {
							keep = c.Actor.SessionID()
						}
						if !slices.ContainsFunc(hosts, func(h string) bool { return strings.EqualFold(strings.TrimSuffix(h, "."), old) }) {
							if err := dropDevicesTx(ctx, tx, old); err != nil {
								return err
							}
						}
						if afterEnd, err = endSessionsTx(ctx, tx, keep, jc); err != nil {
							return err
						}
						if err := setMetaTx(ctx, tx, metaPanelLeft, keep); err != nil {
							return err
						}
					}
					if changed {
						return resetChecklistTx(ctx, tx)
					}
					return nil
				})
			}, "")
			if err != nil {
				return PanelDomainOut{}, err
			}
			if signedOut {
				afterEnd()
			}
			if signedOut && d.Routes != nil {
				d.Routes.sessionsEnded(keep)
			}
			out := PanelDomainOut{Changed: changed, Applied: applied, Notice: notice}
			if changed && old != "" && d.DNS != nil && d.DNS.DB != nil {
				rctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), recordBudget)
				out.RecordResult = d.DNS.removedName(rctx, old)
				cancel()
			}
			if row, ok, gerr := d.DomainStore.GetPanel(ctx); gerr == nil && ok {
				out.Domain = row.Name
				if changed {
					if out.Notice != "" {
						out.Notice += " "
					}
					out.Notice += panelSetNotice
				}
			}
			if signedOut {
				why := "Everyone else was signed out, because the old name may be given to an app later."
				if keep == "" {
					why = "Everyone was signed out, you too, because the old name may be given to an app later. Sign in again."
				}
				out.Notice = strings.TrimSpace(out.Notice + " " + why)
			}
			return out, nil
		},
	})
	actions.Register(r, actions.Def[KeepIPIn, KeepIPOut]{
		Name: "panel.set_keep_ip", Summary: "Turn the break-glass switch \"keep the panel working on the IP address\" on or off. While it is on, the IP address does not redirect to the panel domain and sign-in there stays open. A table change, no proxy load. Needs a signed-in session; API tokens are always denied.",
		Risk: actions.RiskMutate, Scope: actions.ScopeAdmin, Sensitive: true, SessionOnly: true,
		Target: func(KeepIPIn) string { return "panel" },
		Execute: func(ctx context.Context, _ actions.Call, in KeepIPIn) (KeepIPOut, error) {
			if err := d.needDomains(); err != nil {
				return KeepIPOut{}, err
			}
			applied, notice, err := d.applyDomainChange(ctx, func() error {
				return d.DB.WriteTx(ctx, func(tx *sql.Tx) error {
					v := ""
					if in.On {
						v = "1"
					}
					return d.setMeta(ctx, tx, metaPanelKeepIP, v)
				})
			}, "")
			if err != nil {
				return KeepIPOut{}, err
			}
			on, src := d.Routes.KeepIPState(ctx)
			if src == KeepIPFlag && !in.On {
				if notice != "" {
					notice += " "
				}
				notice += "The server flag --panel-keep-ip is set, so the panel keeps working on the IP address until the flag is removed."
			}
			return KeepIPOut{KeepIP: on, KeepIPSource: src, Applied: applied, Notice: notice}, nil
		},
	})
	actions.Register(r, actions.Def[actions.None, DismissOut]{
		Name: "auth.totp_reenrol_dismiss", Summary: "Dismiss the re-secure checklist without doing it. Audited; needs fresh two-factor confirmation.",
		Risk: actions.RiskMutate, Scope: actions.ScopeAdmin, Sensitive: true, SessionOnly: true, RecentCode: true,
		Target: func(actions.None) string { return "checklist" },
		Execute: func(ctx context.Context, _ actions.Call, _ actions.None) (DismissOut, error) {
			ok, err := d.Routes.DismissChecklist(ctx)
			if err != nil {
				return DismissOut{}, err
			}
			if !ok {
				return DismissOut{}, actions.Conflict("there is no checklist to dismiss")
			}
			return DismissOut{Dismissed: true}, nil
		},
	})
	actions.Register(r, actions.Def[KeepIPFlagIn, KeepIPFlagOut]{
		Name: "panel.record_keep_ip_flag", Summary: "Record that --panel-keep-ip changed at start.",
		Risk: actions.RiskMutate, Scope: actions.ScopeAdmin, ConsoleOnly: true,
		System: "record at start that the --panel-keep-ip flag changed (plan 0006, D14)",
		Target: func(KeepIPFlagIn) string { return "panel" },
		Execute: func(ctx context.Context, _ actions.Call, in KeepIPFlagIn) (KeepIPFlagOut, error) {
			v := "0"
			if in.On {
				v = "1"
			}
			err := d.DB.WriteTx(ctx, func(tx *sql.Tx) error { return d.setMeta(ctx, tx, metaKeepIPFlagLast, v) })
			return KeepIPFlagOut{On: in.On}, err
		},
	})
}
