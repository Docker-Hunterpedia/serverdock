package deploy

import (
	"context"
	"database/sql"
	"errors"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/actions"
	"github.com/Docker-Hunterpedia/serverdock/internal/agent"
	"github.com/Docker-Hunterpedia/serverdock/internal/alerts"
	"github.com/Docker-Hunterpedia/serverdock/internal/domains"
	"github.com/Docker-Hunterpedia/serverdock/internal/domainstore"
)

// Plan 0046 D: certificates whose key is made on the server that uses them. The panel
// passes a signing request to the admin and the signed chain back to the server; it has no
// key at any point.

// siteCertNames are the names of this server's routes whose certificate it holds itself
// (site_certificates, installed). An enrolled server is sent those as uploaded names.
func (r *Routes) siteCertNames(ctx context.Context) (map[string]bool, error) {
	if r.dom == nil || r.dom.cfg.Store == nil {
		return nil, nil
	}
	// An agent that was rolled back would refuse the whole list for such a name: the name is
	// then left out, as one with no certificate.
	if l, ok := ctx.Value(leaseKey{}).(*Lease); ok && r.server != "" && l != nil && !l.HasCap(agent.CapSiteCerts) {
		return nil, nil
	}
	return r.dom.cfg.Store.SiteCertNames(ctx, r.server)
}

// siteCertClient makes and takes certificates on one server: *agentops.Client.
type siteCertClient interface {
	SiteCertRequest(ctx context.Context, host string) (string, error)
	SiteCertInstall(ctx context.Context, host, chain string) error
}

// SiteCertRequestIn asks for a signing request.
type SiteCertRequestIn struct {
	Name    string `json:"name" doc:"the domain"`
	Replace bool   `json:"replace,omitempty" doc:"ask again although a request is waiting: the certificate signed for the earlier one can then not be installed"`
}

// Validate implements actions.Validator.
func (in SiteCertRequestIn) Validate() error { return (DomainRefIn{Name: in.Name}).Validate() }

// SiteCertRequestOut is what the admin's certificate authority signs.
type SiteCertRequestOut struct {
	Server string `json:"server,omitempty" doc:"the server that holds the key, empty for this one"`
	CSR    string `json:"csr" doc:"the signing request, PEM"`
	Name   string `json:"name" doc:"the one name ServerDock read out of the request: check that your authority signs this and no other"`
}

// SiteCertInstallIn is the signed chain for a domain.
type SiteCertInstallIn struct {
	Name     string `json:"name" doc:"the domain"`
	ChainPEM string `json:"chain_pem,omitempty" sd:"secret" doc:"the signed certificate and any intermediates, PEM, no private key"`
	Remove   bool   `json:"remove,omitempty" doc:"instead of a chain: remove the certificate and its key from the server, for a domain that no longer uses it. The key cannot be brought back"`
}

// Validate implements actions.Validator.
func (in SiteCertInstallIn) Validate() error {
	if len(in.ChainPEM) > domains.MaxChainPEM {
		return errors.New("the certificate chain is too large")
	}
	// Removing is asked for by name: an empty box is never taken for it.
	if in.Remove == (in.ChainPEM != "") {
		return errors.New("give the certificate chain, or remove to delete the certificate and its key")
	}
	return (DomainRefIn{Name: in.Name}).Validate()
}

// SiteCertOut is the certificate of a domain that was made on its server.
type SiteCertOut struct {
	State     string `json:"state" doc:"requested, installed or failed; waiting: it is on the server and not in use yet; not_served: the agent of the server cannot serve it"`
	Installed bool   `json:"installed,omitempty" doc:"the server holds a certificate for this name"`
	NotAfter  string `json:"not_after,omitempty" doc:"when the installed one ends"`
	// Names are read from the stored chain: all of them, not only the one asked for.
	Names       []string `json:"names,omitempty" doc:"the names in the installed certificate: at most 100, then how many more"`
	Reason      string   `json:"reason,omitempty" doc:"why the last one was not installed"`
	RequestedAt string   `json:"requested_at"`
	InternalCA  bool     `json:"internal_ca,omitempty" doc:"the installed or lost one was signed by the internal CA of this panel"`
}

func registerSiteCertActions(r *actions.Registry, d *svcDeps) {
	actions.Register(r, actions.Def[SiteCertRequestIn, SiteCertRequestOut]{
		Name: "certificates.site_request", Summary: "Use a certificate of your own authority for a domain: its server makes a new key, which never leaves it, and answers with a signing request. The present certificate serves until the signed one is installed. Needs fresh two-factor confirmation; API tokens are always denied.",
		Risk: actions.RiskMutate, Scope: actions.ScopeAdmin, Sensitive: true, SessionOnly: true, Target: func(in SiteCertRequestIn) string { return in.Name },
		Execute: func(ctx context.Context, _ actions.Call, in SiteCertRequestIn) (SiteCertRequestOut, error) {
			return d.siteRequest(ctx, in)
		},
	})
	actions.Register(r, actions.Def[SiteCertInstallIn, DomainChangeOut]{
		Name: "certificates.site_install", Summary: "Install the signed certificate on the domain's server and serve the domain with it. With remove instead: delete the certificate and its key from the server. Needs fresh two-factor confirmation; API tokens are always denied.",
		Risk: actions.RiskMutate, Scope: actions.ScopeAdmin, Sensitive: true, SessionOnly: true, Target: func(in SiteCertInstallIn) string { return in.Name },
		AuditExtra: func(in SiteCertInstallIn) map[string]any {
			if in.Remove {
				return map[string]any{"removed": true}
			}
			return certAuditExtra(in.ChainPEM)
		},
		Execute: func(ctx context.Context, _ actions.Call, in SiteCertInstallIn) (DomainChangeOut, error) {
			return d.siteInstall(ctx, in)
		},
	})
}

// siteDomain is the app domain of the two actions and the server its app is on.
func (d *svcDeps) siteDomain(ctx context.Context, name string) (domainstore.Domain, string, error) {
	if err := d.needDomains(); err != nil {
		return domainstore.Domain{}, "", err
	}
	cur, err := d.DomainStore.Get(ctx, name)
	if err != nil {
		return cur, "", mapDomainErr(err)
	}
	if cur.Kind != domainstore.KindApp {
		return cur, "", actions.Conflict("the panel address uses Let's Encrypt only; a certificate of your own authority is for an app domain")
	}
	server, err := d.serverOfDomain(ctx, cur.Name)
	return cur, server, err
}

// siteOps reaches the server of a domain, or refuses before anything changes.
func (d *svcDeps) siteOps(ctx context.Context, server string) (siteCertClient, func(), error) {
	if server == "" {
		if err := d.needProxy(); err != nil {
			return nil, nil, err
		}
		c, ok := d.Routes.dom.cfg.Certs.(siteCertClient)
		if !ok {
			return nil, nil, actions.Conflict("certificates of your own cannot be made on this server")
		}
		return c, func() {}, nil
	}
	name := agent.CleanText(server, 64)
	if d.Servers == nil {
		return nil, nil, actions.Conflict("domains of services on %s are not available here", name)
	}
	_, lease, err := d.Servers.DomainRoutes(ctx, server)
	if err != nil {
		return nil, nil, domainGateConflict(err, server)
	}
	if !lease.HasCap(agent.CapSiteCerts) {
		lease.Release()
		return nil, nil, actions.ConflictCode("server_agent_old", "the agent on %s cannot hold certificates of your own: upgrade it on the Servers page, then try again", name)
	}
	return lease.Ops, lease.Release, nil
}

// siteOpError words a server's refusal. Its text is that of a server that may be hostile.
func siteOpError(err error) error {
	var oe *agent.OpError
	if errors.As(err, &oe) && (oe.Code == agent.CodeInvalid || oe.Code == agent.CodeConflict) {
		return actions.Conflict("the server refused: %s", agent.CleanText(oe.Msg, 200))
	}
	return actions.Unavailable("the server did not answer; nothing was changed on this side, try again")
}

func (d *svcDeps) siteRequest(ctx context.Context, in SiteCertRequestIn) (SiteCertRequestOut, error) {
	var out SiteCertRequestOut
	cur, server, err := d.siteDomain(ctx, in.Name)
	if err != nil {
		return out, err
	}
	have, ok, err := d.DomainStore.GetSiteCert(ctx, cur.Name)
	if err != nil {
		return out, err
	}
	if ok && have.State == domainstore.SiteRequested && !in.Replace {
		return out, actions.ConflictCode("site_request_waiting", "a signing request for %s is already waiting for its certificate. A new one replaces its key, and a certificate signed for the old one cannot be installed: ask again with replace", cur.Name)
	}
	ops, release, err := d.siteOps(ctx, server)
	if err != nil {
		return out, err
	}
	defer release()
	csr, err := ops.SiteCertRequest(ctx, cur.Name)
	if err != nil {
		return out, siteOpError(err)
	}
	clean, err := checkSiteRequest(csr, cur.Name)
	if err != nil {
		return out, actions.Conflict("the server's signing request was refused: %v. Do not have it signed", err)
	}
	if err := d.DomainStore.RequestSiteCert(ctx, cur.ID, server); err != nil {
		return out, err
	}
	return SiteCertRequestOut{Server: server, CSR: clean, Name: cur.Name}, nil
}

// checkSiteRequest bounds a server's signing request and takes only the one a server makes
// (domains.CheckSiteCSR).
func checkSiteRequest(csr, host string) (string, error) {
	if len(csr) > agent.MaxSiteCertRequestResult {
		return "", errors.New("it is too large")
	}
	return domains.CheckSiteCSR(csr, host)
}

func (d *svcDeps) siteInstall(ctx context.Context, in SiteCertInstallIn) (DomainChangeOut, error) {
	var none DomainChangeOut
	cur, server, err := d.siteDomain(ctx, in.Name)
	if err != nil {
		return none, err
	}
	have, ok, err := d.DomainStore.GetSiteCert(ctx, cur.Name)
	if err != nil {
		return none, err
	}
	if !ok {
		return none, actions.Conflict("there is no signing request for %s; make one first", cur.Name)
	}
	var chain *domains.SiteChain
	if in.ChainPEM != "" {
		// Before the server is asked: an expired or wrong certificate is said here.
		if chain, err = domains.CheckSiteChain(cur.Name, []byte(in.ChainPEM), d.Now()); err != nil {
			if r, isRefusal := domains.IsRefusal(err); isRefusal {
				return none, actions.InvalidInput("%s", r.Msg)
			}
			return none, err
		}
	} else if cur.CertSource == domainstore.SourceUpload && cur.CertificateID == 0 && have.Chain != "" {
		return none, actions.Conflict("%s is served with this certificate; switch it to another one first", cur.Name)
	}
	ops, release, err := d.siteOps(ctx, server)
	if err != nil {
		return none, err
	}
	defer release()
	var pemText string
	if chain != nil {
		pemText = string(chain.PEM)
	}
	if err := ops.SiteCertInstall(ctx, cur.Name, pemText); err != nil {
		refused := siteOpError(err)
		var oe *agent.OpError
		if chain != nil && errors.As(err, &oe) {
			if werr := d.DomainStore.FailSiteCert(ctx, cur.ID, server, agent.CleanText(oe.Msg, 300)); werr != nil {
				return none, werr
			}
		}
		return none, refused
	}
	if chain == nil {
		if err := d.DomainStore.DeleteSiteCert(ctx, cur.ID, server); err != nil {
			return none, err
		}
		out, err := d.oneDomainOut(ctx, cur.Name)
		return DomainChangeOut{Domain: out, Applied: true}, err
	}
	return d.useInstalled(ctx, cur, server, func(tx *sql.Tx) error { return d.DomainStore.UseSiteCertTx(ctx, tx, cur, server, chain) })
}

// useInstalled records a certificate its server holds now and has the proxy serve it.
func (d *svcDeps) useInstalled(ctx context.Context, cur domainstore.Domain, server string, record func(*sql.Tx) error) (DomainChangeOut, error) {
	var none DomainChangeOut
	if server != "" {
		ctx = withDomainServer(ctx, server)
	}
	// The server holds it now: record that first, so that the next update of its proxy sends it
	// even when the one below does not happen.
	if err := d.DomainStore.DB.WriteTx(ctx, record); err != nil {
		if errors.Is(err, domainstore.ErrDomainChanged) {
			return none, actions.Conflict("%s was changed or removed meanwhile, so the new certificate is not used", cur.Name)
		}
		return none, actions.Unavailable(siteNotInUse + " ServerDock could not record it. Install the same chain again.")
	}
	d.resolveAlert("cert_expiring:" + cur.Name)
	d.resolveAlert(alerts.InternalCAServedDiffers(cur.Name).Key)
	d.resolveIfUnused(ctx, cur.CertificateID)
	applied, notice, err := d.applyDomainChange(ctx, func() error { return nil }, "")
	if err != nil {
		applied, notice = false, agent.CleanText(err.Error(), 200)
	}
	if !applied {
		if notice != "" {
			notice = " " + notice
		}
		notice = siteNotInUse + notice + " ServerDock sends it at the next update of the proxy; installing the same chain again tries now."
	}
	out, err := d.oneDomainOut(ctx, cur.Name)
	return DomainChangeOut{Domain: out, Applied: applied, Notice: notice}, err
}

// siteCertProblem says why a domain's certificate, which its server holds, is not in use:
// "" when it is, and while the server is away, which cannot be known.
func (d *svcDeps) siteCertProblem(ctx context.Context, server string, listed bool) (state, reason string) {
	if server != "" {
		if d.Gate == nil || d.Servers == nil {
			return "", ""
		}
		err := d.Gate.Check(ctx, RemoteServer(server), agent.CapSiteCerts)
		if errors.Is(err, ErrAgentTooOld) {
			return "not_served", "The agent on " + agent.CleanText(server, 64) + " cannot serve this certificate, so the name is left out of its routes. Upgrade the agent on the Servers page (it needs its proxy on)."
		}
		if err != nil {
			return "", ""
		}
	}
	if listed {
		return "", ""
	}
	return "waiting", siteNotInUse + " ServerDock sends it at the next update of the proxy; installing the same chain again tries now."
}

const siteNotInUse = "The certificate is on the server, but it is not in use yet."

// siteCertOut is the row of a domain, for the pages; nil with none.
func (d *svcDeps) siteCertOut(ctx context.Context, name string) (*SiteCertOut, error) {
	c, ok, err := d.DomainStore.GetSiteCert(ctx, name)
	if err != nil || !ok {
		return nil, err
	}
	out := &SiteCertOut{State: c.State, Installed: c.Chain != "", Reason: c.Reason, RequestedAt: c.Requested, Names: domains.LeafNames([]byte(c.Chain)), InternalCA: c.Source == domainstore.SiteInternal && (c.Chain != "" || c.State == "failed")}
	if t, err := time.Parse(time.RFC3339Nano, c.NotAfter); err == nil {
		out.NotAfter = t.UTC().Format(time.RFC3339)
	}
	return out, nil
}
