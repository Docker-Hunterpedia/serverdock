package deploy

import (
	"context"
	"database/sql"
	"errors"
	"github.com/Docker-Hunterpedia/serverdock/internal/agent"
	"github.com/Docker-Hunterpedia/serverdock/internal/alerts"
	"strconv"
	"strings"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/actions"
	"github.com/Docker-Hunterpedia/serverdock/internal/domains"
	"github.com/Docker-Hunterpedia/serverdock/internal/domainstore"
)

// The stored-certificate actions (plan 0027, D9). A stored certificate has a name, is
// uploaded once and is chosen by any app domain its names cover. Public data only: no
// output carries the key, and no audit row holds PEM (the chain and key are sd:"secret";
// AuditExtra adds the leaf's fingerprint, issuer and names).

// CertificateOut is one stored certificate as the API shows it.
type CertificateOut struct {
	ID               int64    `json:"id"`
	Name             string   `json:"name"`
	Issuer           string   `json:"issuer"`
	SANs             []string `json:"sans"`
	NotBefore        string   `json:"not_before"`
	NotAfter         string   `json:"not_after"`
	SHA256           string   `json:"sha256"`
	CloudflareOrigin bool     `json:"cloudflare_origin,omitempty"`
	UploadedAt       string   `json:"uploaded_at"`
	MovedFrom        string   `json:"moved_from,omitempty" doc:"the domain a certificate uploaded before stored certificates came from"`
	State            string   `json:"state" doc:"valid, expiring (30 days or fewer left), expired, or unknown (the stored end date could not be read)"`
	DaysLeft         int      `json:"days_left" doc:"whole days left; negative when expired"`
	UsedBy           []string `json:"used_by" doc:"the domains that use it"`
	Covers           []string `json:"covers" doc:"the app domains of this server whose names the certificate covers"`
}

// CertificatesOut is the output of certificates.list.
type CertificatesOut struct {
	Certificates []CertificateOut `json:"certificates" doc:"at most 200, by name"`
}

// CertificateRefIn names a stored certificate.
type CertificateRefIn struct {
	Name string `json:"name"`
}

// Validate implements actions.Validator.
func (in CertificateRefIn) Validate() error {
	if !domainstore.ValidCertName(in.Name) {
		return errors.New("the certificate name isn't valid")
	}
	return nil
}

// CertificateUseOut is a domain that uses a certificate, with its state.
type CertificateUseOut struct {
	Domain DomainOut `json:"domain"`
}

// CertificateGetOut is the output of certificates.get.
type CertificateGetOut struct {
	Certificate CertificateOut      `json:"certificate"`
	Domains     []CertificateUseOut `json:"domains" doc:"the domains that use it, with their states"`
}

// CertificateInspectIn is the input of certificates.inspect: the chain only.
type CertificateInspectIn struct {
	ChainPEM string `json:"chain_pem" doc:"the certificate and any intermediates, PEM, no private key"`
}

// Validate implements actions.Validator.
func (in CertificateInspectIn) Validate() error {
	if in.ChainPEM == "" {
		return errors.New("a certificate chain is needed")
	}
	if len(in.ChainPEM) > domains.MaxChainPEM {
		return errors.New("the certificate is too large")
	}
	return nil
}

// CertificateInspectOut is what a chain says about itself, before anything is stored.
type CertificateInspectOut struct {
	Issuer           string   `json:"issuer"`
	SANs             []string `json:"sans"`
	NotBefore        string   `json:"not_before"`
	NotAfter         string   `json:"not_after"`
	SHA256           string   `json:"sha256"`
	CloudflareOrigin bool     `json:"cloudflare_origin,omitempty"`
	Expired          bool     `json:"expired,omitempty"`
	Covers           []string `json:"covers" doc:"the app domains of this server the certificate covers"`
}

// CertificateAddIn is the input of certificates.add and certificates.replace. Both PEM
// fields are secret as far as the audit trail is concerned: neither is ever recorded.
type CertificateAddIn struct {
	Name     string `json:"name" doc:"lowercase letters, digits, dots and dashes, starting with a letter or digit; at most 253 characters"`
	ChainPEM string `json:"chain_pem" sd:"secret" doc:"the certificate and any intermediates, PEM, no private key"`
	KeyPEM   string `json:"key_pem" sd:"secret" doc:"the private key, PEM, without a passphrase; stored encrypted and never shown again"`
}

// Validate implements actions.Validator. It checks the sizes only: the certificate checks
// need the clock.
func (in CertificateAddIn) Validate() error {
	if err := (CertificateRefIn{Name: in.Name}).Validate(); err != nil {
		return err
	}
	if in.ChainPEM == "" || in.KeyPEM == "" {
		return errors.New("a certificate chain and a private key are both needed")
	}
	if len(in.ChainPEM) > domains.MaxChainPEM || len(in.KeyPEM) > domains.MaxKeyPEM {
		return errors.New("the certificate or the key is too large")
	}
	return nil
}

// CertificateChangeOut is the output of add and replace.
type CertificateChangeOut struct {
	Certificate CertificateOut `json:"certificate"`
	Applied     bool           `json:"applied" doc:"every domain that uses it serves it now (true when none uses it)"`
	Notice      string         `json:"notice,omitempty"`
	Warnings    []string       `json:"warnings,omitempty"`
	Switched    int            `json:"switched,omitempty" doc:"replace: how many domains use the new certificate"`
}

// CertificateDeleteOut is the output of certificates.delete.
type CertificateDeleteOut struct {
	Name string `json:"name"`
}

// DomainUseCertIn is the input of domains.use_certificate.
type DomainUseCertIn struct {
	Name          string `json:"name" doc:"the domain"`
	CertificateID int64  `json:"certificate_id"`
}

// Validate implements actions.Validator.
func (in DomainUseCertIn) Validate() error {
	if err := (DomainRefIn{Name: in.Name}).Validate(); err != nil {
		return err
	}
	if in.CertificateID <= 0 {
		return errors.New("choose a certificate")
	}
	return nil
}

// CertExpiringDays is the "expires soon" mark of the Certificates list (30 days).
const CertExpiringDays = 30

// certAlertKey is the alert key of a stored certificate in use (plan 0027, D12).
func certAlertKey(id int64) string { return "cert_expiring:cert:" + strconv.FormatInt(id, 10) }

func (d *svcDeps) needCerts() error {
	if d.DomainStore == nil {
		return actions.Unavailable("certificates are not available on this server")
	}
	return nil
}

func (d *svcDeps) resolveAlert(key string) {
	if d.ResolveAlert != nil {
		d.ResolveAlert(key)
	}
}

// appDomainNames lists the names of the app domains (the ones a certificate can serve).
func (d *svcDeps) appDomainNames(ctx context.Context) ([]string, error) {
	rows, err := d.DomainStore.List(ctx)
	if err != nil {
		return nil, err
	}
	var out []string
	for _, r := range rows {
		if r.Kind == domainstore.KindApp {
			out = append(out, r.Name)
		}
	}
	return out, nil
}

func (d *svcDeps) certOut(si domainstore.StoredInfo, apps []string) CertificateOut {
	now := d.Now().UTC()
	left := si.NotAfter.Sub(now)
	days := int(left.Hours() / 24)
	if left < 0 {
		days = -int((-left).Hours() / 24)
	}
	state := "valid"
	switch {
	case si.DatesUnknown:
		state, days = "unknown", 0
	case !si.NotAfter.After(now):
		state = "expired"
	case left <= CertExpiringDays*24*time.Hour:
		state = "expiring"
	}
	used := si.UsedBy
	if used == nil {
		used = []string{}
	}
	sans := si.SANs
	if sans == nil {
		sans = []string{}
	}
	cov := domainstore.CoveredDomains(si.SANs, apps)
	if cov == nil {
		cov = []string{}
	}
	nb, na := si.NotBefore.Format(time.RFC3339), si.NotAfter.Format(time.RFC3339)
	if si.DatesUnknown {
		nb, na = "", ""
	}
	return CertificateOut{ID: si.ID, Name: si.Name, Issuer: si.Issuer, SANs: sans, NotBefore: nb, NotAfter: na,
		SHA256: si.SHA256, CloudflareOrigin: si.CloudflareOrigin, UploadedAt: si.UploadedAt, MovedFrom: si.MovedFrom, State: state, DaysLeft: days, UsedBy: used, Covers: cov}
}

func mapCertErr(err error) error {
	var inUse *domainstore.ErrCertInUse
	var unc *domainstore.ErrCertUncovered
	switch {
	case err == nil:
		return nil
	case errors.As(err, &unc):
		return actions.Conflict("the new certificate doesn't cover %s, which uses this certificate. Switch %s to another certificate first, or use a certificate that covers %s.",
			strings.Join(unc.Domains, ", "), pluralThem(len(unc.Domains)), pluralThem(len(unc.Domains)))
	case errors.As(err, &inUse):
		if len(inUse.Domains) == 0 {
			return actions.Conflict("this certificate is in use by a domain")
		}
		return actions.Conflict("this certificate is in use by %s. Switch %s to another certificate first.", strings.Join(inUse.Domains, ", "), pluralThem(len(inUse.Domains)))
	case errors.Is(err, domainstore.ErrCertNotFound):
		return actions.NotFound("no such certificate")
	case errors.Is(err, domainstore.ErrCertNameTaken):
		return actions.Conflict("a certificate with that name already exists")
	case errors.Is(err, domainstore.ErrCertName):
		return actions.InvalidInput("the certificate name must be lowercase letters, digits, dots and dashes, and start with a letter or digit")
	case errors.Is(err, domainstore.ErrKeyUnavailable):
		return actions.Unavailable("the master key isn't available, so the private key can't be stored")
	}
	return mapDomainErr(err)
}

func pluralThem(n int) string {
	if n == 1 {
		return "it"
	}
	return "them"
}

// validateStored validates a certificate that has no domain yet (plan 0027).
func (d *svcDeps) validateStored(in CertificateAddIn) (*domains.Validated, error) {
	v, err := domains.Validate(domains.Params{NoDomain: true, ChainPEM: []byte(in.ChainPEM), KeyPEM: []byte(in.KeyPEM), Now: d.Now()})
	if err != nil {
		if r, ok := domains.IsRefusal(err); ok {
			return nil, actions.InvalidInput("%s", r.Msg)
		}
		return nil, actions.InvalidInput("the certificate could not be read")
	}
	return v, nil
}

func certAuditExtra(chain string) map[string]any {
	if f, ok := domains.Describe([]byte(chain)); ok {
		return map[string]any{"certificate": f}
	}
	return nil
}

func registerCertificateActions(r *actions.Registry, d *svcDeps) {
	registerSiteCertActions(r, d)   // plan 0046 D
	registerInternalCAActions(r, d) // plan 0046 G
	nameTarget := func(in CertificateRefIn) string { return in.Name }
	actions.Register(r, actions.Def[actions.None, CertificatesOut]{
		Name: "certificates.list", Summary: "List the stored certificates: name, names covered, issuer, dates, state and the domains that use each. Public data only: never a key.",
		Risk: actions.RiskRead, Scope: actions.ScopeRead,
		Execute: func(ctx context.Context, _ actions.Call, _ actions.None) (CertificatesOut, error) {
			if d.DomainStore == nil {
				return CertificatesOut{Certificates: []CertificateOut{}}, nil // like domains.list: nothing to show
			}
			list, err := d.DomainStore.ListStored(ctx)
			if err != nil {
				return CertificatesOut{}, err
			}
			apps, err := d.appDomainNames(ctx)
			if err != nil {
				return CertificatesOut{}, err
			}
			out := CertificatesOut{Certificates: make([]CertificateOut, 0, len(list))}
			for _, si := range list {
				out.Certificates = append(out.Certificates, d.certOut(si, apps))
			}
			return out, nil
		},
	})
	actions.Register(r, actions.Def[CertificateRefIn, CertificateGetOut]{
		Name: "certificates.get", Summary: "One stored certificate, with the domains that use it and each one's state. Public data only: never a key.",
		Risk: actions.RiskRead, Scope: actions.ScopeRead,
		Execute: func(ctx context.Context, _ actions.Call, in CertificateRefIn) (CertificateGetOut, error) {
			if err := d.needCerts(); err != nil {
				return CertificateGetOut{}, err
			}
			si, err := d.DomainStore.GetStored(ctx, in.Name)
			if err != nil {
				return CertificateGetOut{}, mapCertErr(err)
			}
			apps, err := d.appDomainNames(ctx)
			if err != nil {
				return CertificateGetOut{}, err
			}
			out := CertificateGetOut{Certificate: d.certOut(si, apps), Domains: []CertificateUseOut{}}
			for _, n := range si.UsedBy {
				o, err := d.oneDomainOut(ctx, n)
				if err != nil {
					return CertificateGetOut{}, err // a domain left out would hide a user of the certificate
				}
				out.Domains = append(out.Domains, CertificateUseOut{Domain: o})
			}
			return out, nil
		},
	})
	actions.Register(r, actions.Def[CertificateInspectIn, CertificateInspectOut]{
		Name: "certificates.inspect", Summary: "Read a certificate chain before saving it: the names, issuer and dates, and which of your domains it covers. It takes the chain only (never a key), stores nothing and is not recorded.",
		Risk: actions.RiskRead, Scope: actions.ScopeRead, SessionOnly: true,
		Execute: func(ctx context.Context, _ actions.Call, in CertificateInspectIn) (CertificateInspectOut, error) {
			f, err := domains.Inspect([]byte(in.ChainPEM), nil)
			if err != nil {
				if r, ok := domains.IsRefusal(err); ok {
					return CertificateInspectOut{}, actions.InvalidInput("%s", r.Msg)
				}
				return CertificateInspectOut{}, actions.InvalidInput("the certificate could not be read")
			}
			var cov []string
			if d.DomainStore != nil {
				apps, err := d.appDomainNames(ctx)
				if err != nil {
					return CertificateInspectOut{}, err
				}
				cov = domainstore.CoveredDomains(f.SANs, apps)
			}
			if cov == nil {
				cov = []string{}
			}
			sans := f.SANs
			if sans == nil {
				sans = []string{}
			}
			return CertificateInspectOut{Issuer: f.Issuer, SANs: sans, NotBefore: f.NotBefore.Format(time.RFC3339), NotAfter: f.NotAfter.Format(time.RFC3339),
				SHA256: f.SHA256, CloudflareOrigin: f.CloudflareOrigin, Expired: !f.NotAfter.After(d.Now()), Covers: cov}, nil
		},
	})
	actions.Register(r, actions.Def[CertificateAddIn, CertificateChangeOut]{
		Name: "certificates.add", Summary: "Store a certificate and its private key under a name, to be chosen by the domains it covers. The key is stored encrypted and never shown again. Needs fresh two-factor confirmation; API tokens are always denied.",
		Risk: actions.RiskMutate, Scope: actions.ScopeAdmin, Sensitive: true, Target: func(in CertificateAddIn) string { return in.Name },
		AuditExtra: func(in CertificateAddIn) map[string]any { return certAuditExtra(in.ChainPEM) },
		Execute: func(ctx context.Context, c actions.Call, in CertificateAddIn) (CertificateChangeOut, error) {
			if err := d.needCerts(); err != nil {
				return CertificateChangeOut{}, err
			}
			v, err := d.validateStored(in)
			if err != nil {
				return CertificateChangeOut{}, err
			}
			who := domainstore.Actor{Kind: string(c.Actor.Kind()), ID: c.Actor.ID()}
			var id int64
			if err := d.DomainStore.DB.WriteTx(ctx, func(tx *sql.Tx) (err error) {
				id, err = d.DomainStore.PutStoredTx(ctx, tx, in.Name, v, who)
				return err
			}); err != nil {
				return CertificateChangeOut{}, mapCertErr(err)
			}
			si, err := d.DomainStore.GetStoredByID(ctx, id)
			if err != nil {
				return CertificateChangeOut{}, err
			}
			apps, err := d.appDomainNames(ctx)
			if err != nil {
				return CertificateChangeOut{}, err
			}
			out := CertificateChangeOut{Certificate: d.certOut(si, apps), Applied: true}
			for _, w := range v.Warnings {
				out.Warnings = append(out.Warnings, w.Msg)
			}
			return out, nil
		},
	})
	actions.Register(r, actions.Def[CertificateAddIn, CertificateChangeOut]{
		Name: "certificates.replace", Summary: "Replace a stored certificate and its key with a new one that covers every domain using it. Every domain that uses it switches to the new one. Needs fresh two-factor confirmation; API tokens are always denied.",
		Risk: actions.RiskMutate, Scope: actions.ScopeAdmin, Sensitive: true, Target: func(in CertificateAddIn) string { return in.Name },
		AuditExtra: func(in CertificateAddIn) map[string]any { return certAuditExtra(in.ChainPEM) },
		Execute: func(ctx context.Context, c actions.Call, in CertificateAddIn) (CertificateChangeOut, error) {
			return d.replaceCertificate(ctx, c, in)
		},
	})
	actions.Register(r, actions.Def[CertificateRefIn, CertificateDeleteOut]{
		Name: "certificates.delete", Summary: "Delete a stored certificate and its key. Refused while a domain uses it. Needs the certificate's name as confirmation and fresh two-factor confirmation; API tokens are always denied.",
		Risk: actions.RiskDestructive, Scope: actions.ScopeAdmin, Sensitive: true, Target: nameTarget,
		Execute: func(ctx context.Context, _ actions.Call, in CertificateRefIn) (CertificateDeleteOut, error) {
			if err := d.needCerts(); err != nil {
				return CertificateDeleteOut{}, err
			}
			si, err := d.DomainStore.GetStored(ctx, in.Name)
			if err != nil {
				return CertificateDeleteOut{}, mapCertErr(err)
			}
			if err := d.DomainStore.DB.WriteTx(ctx, func(tx *sql.Tx) error { return d.DomainStore.DeleteStoredTx(ctx, tx, si.ID) }); err != nil {
				return CertificateDeleteOut{}, mapCertErr(err)
			}
			d.resolveAlert(certAlertKey(si.ID))
			return CertificateDeleteOut{Name: si.Name}, nil
		},
	})
	actions.Register(r, actions.Def[DomainUseCertIn, DomainChangeOut]{
		Name: "domains.use_certificate", Summary: "Make a domain use a stored certificate that covers it. The proxy loads it before the change is reported as applied. Needs fresh two-factor confirmation; API tokens are always denied. The panel domain stays on Let's Encrypt.",
		Risk: actions.RiskMutate, Scope: actions.ScopeAdmin, Sensitive: true, Target: func(in DomainUseCertIn) string { return in.Name },
		Execute: func(ctx context.Context, _ actions.Call, in DomainUseCertIn) (DomainChangeOut, error) {
			return d.useCertificate(ctx, in)
		},
	})
}

func (d *svcDeps) useCertificate(ctx context.Context, in DomainUseCertIn) (DomainChangeOut, error) {
	if err := d.needDomains(); err != nil {
		return DomainChangeOut{}, err
	}
	if server, err := d.serverOfDomain(ctx, in.Name); err != nil {
		return DomainChangeOut{}, err
	} else if server != "" {
		return DomainChangeOut{}, actions.Conflict("a stored certificate cannot be used for a domain on %s: its private key would have to be sent there", agent.CleanText(server, 64))
	}
	cur, err := d.DomainStore.Get(ctx, in.Name)
	if err != nil {
		return DomainChangeOut{}, mapDomainErr(err)
	}
	if cur.Kind != domainstore.KindApp {
		return DomainChangeOut{}, actions.Conflict("the panel address uses Let's Encrypt only; a stored certificate is for an app domain")
	}
	si, err := d.DomainStore.GetStoredByID(ctx, in.CertificateID)
	if err != nil {
		return DomainChangeOut{}, mapCertErr(err)
	}
	if !domains.Covers(si.SANs, cur.Name) {
		return DomainChangeOut{}, actions.Conflict("the certificate %s doesn't cover %s. It covers: %s.", si.Name, cur.Name, strings.Join(firstN(si.SANs, 5), ", "))
	}
	prev := cur.CertificateID
	var putErr error
	applied, notice, err := d.applyDomainChange(ctx, func() error {
		// One transaction: the source switch (when needed) and the choice. Then, still under the
		// route lock and right before the apply that lists the name, the put: no other apply can
		// fall between them (an apply that does not list the name would mark the fresh entry stale).
		if err := d.DomainStore.DB.WriteTx(ctx, func(tx *sql.Tx) error { return d.DomainStore.UseStoredTx(ctx, tx, cur.Name, si.ID) }); err != nil {
			return err
		}
		putErr = d.Routes.dom.putUpload(ctx, cur.Name)
		return nil
	}, "")
	var unc *domainstore.ErrCertUncovered
	if errors.As(err, &unc) {
		// Raised inside the transaction: the certificate was replaced after the check above.
		return DomainChangeOut{}, actions.Conflict("the certificate %s doesn't cover %s. It covers: %s.", si.Name, cur.Name, strings.Join(firstN(unc.SANs, 5), ", "))
	}
	if err != nil {
		return DomainChangeOut{}, mapCertErr(err)
	}
	if putErr != nil {
		applied = false
		notice = "Saved, but the proxy could not load the certificate. ServerDock tries again the next time it updates the proxy, and at start. Until then visitors get this server's own certificate: a browser warning, or Cloudflare error 526."
	}
	d.resolveAlert("cert_expiring:" + cur.Name)
	d.resolveAlert(alerts.InternalCAServedDiffers(cur.Name).Key)
	d.resolveIfUnused(ctx, prev)
	out, err := d.oneDomainOut(ctx, cur.Name)
	if err != nil {
		return DomainChangeOut{}, err
	}
	return DomainChangeOut{Domain: out, Applied: applied, Notice: notice}, nil
}

func firstN(s []string, n int) []string {
	if len(s) > n {
		return s[:n]
	}
	return s
}

// resolveIfUnused resolves the alert of a stored certificate that no domain uses any more
// (D12). The daily check is the backstop when this one fails.
func (d *svcDeps) resolveIfUnused(ctx context.Context, id int64) {
	if id <= 0 {
		return
	}
	users, err := d.DomainStore.StoredUsers(ctx)
	if err != nil || users[id] > 0 {
		return
	}
	d.resolveAlert(certAlertKey(id))
}

func (d *svcDeps) replaceCertificate(ctx context.Context, c actions.Call, in CertificateAddIn) (CertificateChangeOut, error) {
	if err := d.needCerts(); err != nil {
		return CertificateChangeOut{}, err
	}
	si, err := d.DomainStore.GetStored(ctx, in.Name)
	if err != nil {
		return CertificateChangeOut{}, mapCertErr(err)
	}
	// Validate everything first: a replace that would be refused never reaches the store.
	v, err := d.validateStored(in)
	if err != nil {
		return CertificateChangeOut{}, err
	}
	who := domainstore.Actor{Kind: string(c.Actor.Kind()), ID: c.Actor.ID()}
	out := CertificateChangeOut{Applied: true}
	for _, w := range v.Warnings {
		out.Warnings = append(out.Warnings, w.Msg)
	}
	// The users and the coverage check are read inside the write transaction (ReplaceStoredTx),
	// so a domain that chose this certificate a moment ago is counted and a refusal changes nothing.
	var users []string
	save := func() error {
		return d.DomainStore.DB.WriteTx(ctx, func(tx *sql.Tx) (err error) {
			users, err = d.DomainStore.ReplaceStoredTx(ctx, tx, si.ID, v, who)
			return err
		})
	}
	if d.Routes != nil && d.Routes.Domains() {
		// D10: under the route lock, update the row, then put to the agent once for EACH domain
		// using the certificate (it holds one copy per host), in name order, with one
		// reconcile, then one apply that lists them all: no other apply falls between a put and
		// its apply. With no user the apply is a no-op the proxy accepts, and the lock still
		// serialises this with every other domain change.
		var failed []string
		applied, notice, err := d.applyDomainChange(ctx, func() error {
			if err := save(); err != nil {
				return err
			}
			failed = d.Routes.dom.putUploads(ctx, users)
			return nil
		}, "")
		if err != nil {
			return CertificateChangeOut{}, mapCertErr(err)
		}
		out.Applied, out.Notice = applied, notice
		if len(failed) > 0 {
			out.Applied = false
			out.Notice = "Saved, but the proxy could not load the certificate for " + strings.Join(failed, ", ") +
				". ServerDock tries again the next time it updates the proxy, and at start. Until then visitors get this server's own certificate: a browser warning, or Cloudflare error 526."
		}
	} else if err := save(); err != nil { // no proxy: nothing is served, only the row changes
		return CertificateChangeOut{}, mapCertErr(err)
	}
	out.Switched = len(users)
	now, err := d.DomainStore.GetStoredByID(ctx, si.ID)
	if err != nil {
		return CertificateChangeOut{}, err
	}
	apps, err := d.appDomainNames(ctx)
	if err != nil {
		return CertificateChangeOut{}, err
	}
	out.Certificate = d.certOut(now, apps)
	if out.Certificate.State == "valid" {
		d.resolveAlert(certAlertKey(si.ID)) // the new certificate is no longer near its end
	}
	return out, nil
}
