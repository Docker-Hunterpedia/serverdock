package deploy

import (
	"cmp"
	"context"
	"crypto/x509"
	"database/sql"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"

	"github.com/Docker-Hunterpedia/serverdock/internal/actions"
	"github.com/Docker-Hunterpedia/serverdock/internal/agent"
	"github.com/Docker-Hunterpedia/serverdock/internal/agentops"
	"github.com/Docker-Hunterpedia/serverdock/internal/alerts"
	"github.com/Docker-Hunterpedia/serverdock/internal/domains"
	"github.com/Docker-Hunterpedia/serverdock/internal/domainstore"
	"github.com/Docker-Hunterpedia/serverdock/internal/internalca"
)

// Plan 0046 G: the panel's authority for private names. It signs on the panel, for keys made
// on the servers (the two ops of D). The issuer key is sealed, is opened only to sign, and is
// in no answer, log line or error.

// InternalRenewReason is why the daily run may sign a certificate again unattended.
const InternalRenewReason = "a certificate of the internal CA ends soon or its server lost it: the daily run signs a new one for the same name"

// InternalCAOut is one authority. There is nothing secret in it.
type InternalCAOut struct {
	Name        string   `json:"name"`
	Zones       []string `json:"zones"`
	State       string   `json:"state" doc:"active: it signs; retired: replaced, its root is still to be removed from the devices; lost: its key cannot be opened any more"`
	RootPEM     string   `json:"root_pem" doc:"the root certificate to install on devices"`
	Fingerprint string   `json:"fingerprint" doc:"SHA-256 of the root certificate"`
	NotAfter    string   `json:"not_after" doc:"when the root ends"`
	CreatedAt   string   `json:"created_at"`
	Names       []string `json:"names,omitempty" doc:"the domains served with a certificate of it"`
	Unconfirmed bool     `json:"unconfirmed,omitempty" doc:"ServerDock was restored from a backup: nothing is signed until an admin confirms with internal_ca.confirm that devices still trust this authority"`
}

// InternalCAsOut is the output of internal_ca.get.
type InternalCAsOut struct {
	CAs []InternalCAOut `json:"cas" doc:"the newest first; empty while none was made"`
	// Plan 0046 G: see internal_ca.confirm_server.
	Unconfirmed []InternalCAHeldOut `json:"unconfirmed_servers,omitempty" doc:"servers that wait for a confirmation (enrolled again, or known from a restored state): nothing is signed for them until an admin confirms each with internal_ca.confirm_server"`
}

// InternalCAHeldOut is what an admin judges a confirmation by.
type InternalCAHeldOut struct {
	Server       string `json:"server"`
	EnrolledAt   string `json:"enrolled_at" doc:"send it with the confirmation"`
	EnrolledFrom string `json:"enrolled_from,omitempty" doc:"the address the enrollment came from"`
}

// InternalCAIn makes an authority.
type InternalCAIn struct {
	Name  string   `json:"name" doc:"1 to 64 characters; devices show it"`
	Zones []string `json:"zones" doc:"one to ten domains, such as corp.internal: no name outside them can be signed"`
}

// Validate implements actions.Validator.
func (in InternalCAIn) Validate() error {
	n := strings.TrimSpace(in.Name)
	// 57: "<name> issuer" must fit a common name.
	if n == "" || n != in.Name || len(n) > 57 || strings.ContainsFunc(n, func(r rune) bool { return !unicode.IsPrint(r) }) {
		return errors.New("the name is 1 to 57 printable characters with no space at its ends")
	}
	if len(in.Zones) == 0 || len(in.Zones) > internalca.MaxZones {
		return errors.New("give one to ten zones")
	}
	for _, z := range in.Zones {
		if len(z) > domains.MaxNameLen+1 {
			return errors.New("a zone is too long")
		}
	}
	return nil
}

// InternalCARemoveIn removes a root from the list, once it is gone from the devices.
type InternalCARemoveIn struct {
	Name              string `json:"name" doc:"the authority"`
	Fingerprint       string `json:"fingerprint" doc:"of its root, as internal_ca.get shows it"`
	RemovedEverywhere bool   `json:"removed_everywhere" doc:"the root was removed from every device that had it"`
}

// Validate implements actions.Validator.
func (in InternalCARemoveIn) Validate() error {
	if in.Name == "" || len(in.Name) > 64 || len(in.Fingerprint) != 64 {
		return errors.New("give the authority's name and the fingerprint of its root")
	}
	return nil
}

// InternalCAServerIn names a server that waits for a confirmation.
type InternalCAServerIn struct {
	Server     string `json:"server"`
	EnrolledAt string `json:"enrolled_at" doc:"of the enrollment that is confirmed, as internal_ca.get shows it"`
}

// Validate implements actions.Validator.
func (in InternalCAServerIn) Validate() error {
	if in.Server == "" || len(in.Server) > 64 || in.EnrolledAt == "" || len(in.EnrolledAt) > 64 {
		return errors.New("give the server's name and the time of its enrollment")
	}
	return nil
}

// InternalCAConfirmIn names the authority that an admin confirms after a restore.
type InternalCAConfirmIn struct {
	Name        string `json:"name" doc:"the authority"`
	Fingerprint string `json:"fingerprint" doc:"of its root, as internal_ca.get shows it"`
}

// Validate implements actions.Validator.
func (in InternalCAConfirmIn) Validate() error {
	return (InternalCARemoveIn{Name: in.Name, Fingerprint: in.Fingerprint}).Validate()
}

// afterConfirmNote says what a confirmation does not do at once.
const afterConfirmNote = "A certificate that could not be signed now, or that a server turns out to have lost when it connects, is signed at the next daily run."

// InternalCAServerOut is what a confirmation signed at once.
type InternalCAServerOut struct {
	Signed []string `json:"signed" doc:"domains that got a new certificate now"`
	Failed []string `json:"failed,omitempty" doc:"domains where that did not work; the daily run tries them again"`
	Note   string   `json:"note"`
}

// UseInternalCAIn serves a domain with a certificate of the authority.
type UseInternalCAIn struct {
	Name    string `json:"name" doc:"the domain"`
	Replace bool   `json:"replace,omitempty" doc:"also when a signing request for your own authority is waiting: the certificate signed for it can then not be installed"`
	// Fingerprint is of the authority the caller was shown.
	Fingerprint string `json:"fingerprint,omitempty" doc:"of the root of the authority you were shown, as internal_ca.get shows it; when another one signs now, nothing is signed (409 ca_changed). Left out, the authority that signs when the call arrives is used"`
}

// Validate implements actions.Validator.
func (in UseInternalCAIn) Validate() error {
	if in.Fingerprint != "" && len(in.Fingerprint) != 64 {
		return errors.New("fingerprint: as internal_ca.get shows it")
	}
	return (DomainRefIn{Name: in.Name}).Validate()
}

// RenewInternalIn names one domain to sign again.
type RenewInternalIn struct {
	Name string `json:"name"`
}

// Validate implements actions.Validator.
func (in RenewInternalIn) Validate() error { return DomainRefIn(in).Validate() }

func registerInternalCAActions(r *actions.Registry, d *svcDeps) {
	actions.Register(r, actions.Def[actions.None, InternalCAsOut]{
		Name: "internal_ca.get", Summary: "The internal certificate authorities: names, zones, dates and the root certificate to install on devices.",
		Risk: actions.RiskRead, Scope: actions.ScopeAdmin,
		Execute: func(ctx context.Context, _ actions.Call, _ actions.None) (InternalCAsOut, error) {
			return d.internalCAs(ctx)
		},
	})
	for _, v := range []struct {
		name, summary string
		replace       bool
	}{
		{"internal_ca.create", "Make a certificate authority for private names: a root, whose key is thrown away, and an issuer that can sign only server certificates for names inside the zones. Needs fresh two-factor confirmation; API tokens are always denied.", false},
		{"internal_ca.replace", "Make a new certificate authority beside the present one, which then signs no more. Install the new root on the devices, switch the names, then remove the old root. Needs fresh two-factor confirmation; API tokens are always denied.", true},
	} {
		actions.Register(r, actions.Def[InternalCAIn, InternalCAOut]{
			Name: v.name, Summary: v.summary, Risk: actions.RiskMutate, Scope: actions.ScopeAdmin, Sensitive: true, SessionOnly: true,
			Target: func(in InternalCAIn) string { return in.Name },
			Execute: func(ctx context.Context, c actions.Call, in InternalCAIn) (InternalCAOut, error) {
				return d.newInternalCA(ctx, in, c.Actor.Host(), v.replace)
			},
		})
	}
	actions.Register(r, actions.Def[InternalCARemoveIn, InternalCAsOut]{
		Name: "internal_ca.remove", Summary: "Remove a certificate authority that no domain uses, after its root was removed from every device. The name is typed to confirm; API tokens are always denied.",
		Risk: actions.RiskDestructive, Scope: actions.ScopeAdmin, Sensitive: true, SessionOnly: true,
		Target: func(in InternalCARemoveIn) string { return in.Name },
		Execute: func(ctx context.Context, _ actions.Call, in InternalCARemoveIn) (InternalCAsOut, error) {
			return d.removeInternalCA(ctx, in)
		},
	})
	actions.Register(r, actions.Def[InternalCAServerIn, InternalCAServerOut]{
		Name: "internal_ca.confirm_server", Summary: "Accept a server for the internal CA after it was enrolled again or ServerDock was restored: its certificates are renewed again, and those that are due or lost are signed now. Confirm only if the machine that enrolled is yours. Needs fresh two-factor confirmation; API tokens are always denied.",
		Risk: actions.RiskMutate, Scope: actions.ScopeAdmin, Sensitive: true, SessionOnly: true,
		Target: func(in InternalCAServerIn) string { return in.Server },
		Execute: func(ctx context.Context, _ actions.Call, in InternalCAServerIn) (InternalCAServerOut, error) {
			return d.confirmServer(ctx, in.Server, in.EnrolledAt)
		},
	})
	actions.Register(r, actions.Def[InternalCAConfirmIn, InternalCAServerOut]{
		Name: "internal_ca.confirm", Summary: "After ServerDock was restored from a backup: confirm that the internal CA is still the authority your devices trust, and sign what is due or lost. Needs fresh two-factor confirmation; API tokens are always denied.",
		Risk: actions.RiskMutate, Scope: actions.ScopeAdmin, Sensitive: true, SessionOnly: true,
		Target: func(in InternalCAConfirmIn) string { return in.Name },
		Execute: func(ctx context.Context, _ actions.Call, in InternalCAConfirmIn) (InternalCAServerOut, error) {
			return d.confirmCA(ctx, in)
		},
	})
	actions.Register(r, actions.Def[UseInternalCAIn, DomainChangeOut]{
		Name: "domains.use_internal_ca", Summary: "Serve a domain with a certificate of the internal CA: its server makes a new key, which never leaves it, and ServerDock signs for that one name. Needs fresh two-factor confirmation; API tokens are always denied.",
		Risk: actions.RiskMutate, Scope: actions.ScopeAdmin, Sensitive: true, SessionOnly: true,
		Target: func(in UseInternalCAIn) string { return in.Name },
		Execute: func(ctx context.Context, _ actions.Call, in UseInternalCAIn) (DomainChangeOut, error) {
			return d.useInternalCA(ctx, in.Name, in.Replace, in.Fingerprint)
		},
	})
	actions.Register(r, actions.Def[RenewInternalIn, DomainChangeOut]{
		Name: "certificates.renew_internal", Summary: "Sign a domain's certificate of the internal CA again (the daily run).",
		Risk: actions.RiskMutate, Scope: actions.ScopeAdmin, System: InternalRenewReason, ConsoleOnly: true,
		Target: func(in RenewInternalIn) string { return in.Name },
		Execute: func(ctx context.Context, _ actions.Call, in RenewInternalIn) (DomainChangeOut, error) {
			return d.renewInternal(ctx, in.Name)
		},
	})
}

func (d *svcDeps) internalCAs(ctx context.Context) (InternalCAsOut, error) {
	out := InternalCAsOut{CAs: []InternalCAOut{}}
	if err := d.needDomains(); err != nil {
		return out, err
	}
	cas, err := d.DomainStore.CAs(ctx)
	if err != nil {
		return out, err
	}
	for _, c := range cas {
		o, err := d.internalCAOut(ctx, c)
		if err != nil {
			return out, err
		}
		out.CAs = append(out.CAs, o)
	}
	held, err := d.DomainStore.HeldServers(ctx)
	if err != nil {
		return out, err
	}
	for _, h := range held {
		out.Unconfirmed = append(out.Unconfirmed, InternalCAHeldOut{Server: h.Server, EnrolledAt: h.EnrolledAt, EnrolledFrom: agent.CleanText(h.EnrolledFrom, 64)})
	}
	return out, nil
}

func (d *svcDeps) confirmServer(ctx context.Context, server, enrolledAt string) (InternalCAServerOut, error) {
	out := InternalCAServerOut{Signed: []string{}}
	if err := d.needDomains(); err != nil {
		return out, err
	}
	now, held, err := d.DomainStore.Enrollment(ctx, server)
	if err != nil {
		return out, err
	}
	if !held {
		return out, actions.Conflict("%s does not wait for a confirmation", agent.CleanText(server, 64))
	}
	changed := actions.Conflict("%s was enrolled again since you looked: look at it again, then confirm", agent.CleanText(server, 64))
	if now != enrolledAt {
		return out, changed
	}
	if err := d.DomainStore.ConfirmServer(ctx, server, enrolledAt); errors.Is(err, domainstore.ErrEnrollmentChanged) {
		return out, changed
	} else if err != nil {
		return out, mapDomainErr(err)
	}
	d.resolveAlert(alerts.KindInternalCAConfirm + ":" + strings.ToLower(server))
	return out, d.signDue(ctx, &out, func(row domainstore.InternalRow) bool { return strings.EqualFold(row.Server, server) })
}

// signDue signs at once what is due or lost among the rows that match: it does not wait for
// the daily run, those sites may be down.
func (d *svcDeps) signDue(ctx context.Context, out *InternalCAServerOut, match func(domainstore.InternalRow) bool) error {
	out.Note = afterConfirmNote
	rows, err := d.DomainStore.InternalRows(ctx, d.Now().Add(internalca.RenewBefore))
	if err != nil {
		return err
	}
	for _, row := range rows {
		if row.Held || !row.Due || !match(row) {
			continue
		}
		if _, err := d.renewInternal(ctx, row.Name); err != nil {
			out.Failed = append(out.Failed, row.Name)
		} else {
			out.Signed = append(out.Signed, row.Name)
		}
	}
	return nil
}

func (d *svcDeps) confirmCA(ctx context.Context, in InternalCAConfirmIn) (InternalCAServerOut, error) {
	out := InternalCAServerOut{Signed: []string{}}
	if err := d.needDomains(); err != nil {
		return out, err
	}
	ca, ok, err := d.DomainStore.ActiveCA(ctx)
	if err != nil {
		return out, err
	}
	if !ok || ca.Name != in.Name || internalca.Fingerprint(ca.RootPEM) != strings.ToLower(in.Fingerprint) {
		return out, actions.NotFound("no active internal CA of that name with that root")
	}
	if held, err := d.DomainStore.CAUnconfirmed(ctx, ca.ID); err != nil {
		return out, err
	} else if !held {
		return out, actions.Conflict("the internal CA does not wait for a confirmation")
	}
	if err := d.DomainStore.ConfirmCA(ctx, ca.ID); err != nil {
		return out, err
	}
	d.resolveAlert(alerts.InternalCARestored(ca.Name, "").Key)
	return out, d.signDue(ctx, &out, func(domainstore.InternalRow) bool { return true })
}

func (d *svcDeps) internalCAOut(ctx context.Context, c domainstore.CA) (InternalCAOut, error) {
	names, err := d.DomainStore.CANames(ctx, c.ID)
	if err != nil {
		return InternalCAOut{}, err
	}
	held, err := d.DomainStore.CAUnconfirmed(ctx, c.ID)
	return InternalCAOut{Unconfirmed: held && c.State == domainstore.CAActive, Name: c.Name, Zones: c.Zones, State: c.State, RootPEM: c.RootPEM,
		Fingerprint: internalca.Fingerprint(c.RootPEM), NotAfter: c.NotAfter, CreatedAt: c.CreatedAt, Names: names}, err
}

func caAAD(id int64) string { return "internal_ca/" + strconv.FormatInt(id, 10) + "/issuer_key" }

// panelNames are the names no zone may hold: the --panel-host names and the panel's domain.
func (d *svcDeps) panelNames(ctx context.Context) ([]string, error) {
	hosts := slices.Clone(d.Routes.dom.cfg.PanelHosts())
	row, ok, err := d.DomainStore.GetPanel(ctx)
	if ok {
		hosts = append(hosts, row.Name)
	}
	return hosts, err
}

func (d *svcDeps) newInternalCA(ctx context.Context, in InternalCAIn, host string, replace bool) (InternalCAOut, error) {
	var none InternalCAOut
	if err := d.needDomains(); err != nil {
		return none, err
	}
	if d.Box == nil {
		return none, actions.Unavailable("secrets cannot be sealed on this server")
	}
	hosts, err := d.panelNames(ctx)
	if err != nil {
		return none, err
	}
	// The address the admin is using is the panel's too, whether or not it is listed.
	if host != "" {
		hosts = append(hosts, host)
	}
	zones, err := internalca.Zones(in.Zones, hosts)
	if err != nil {
		return none, actions.InvalidInput("%v", err)
	}
	// A private name outside the new zones, or a public one that the authority serves now,
	// could never be signed again.
	rows, err := d.DomainStore.List(ctx)
	if err != nil {
		return none, err
	}
	signed, err := d.DomainStore.InternalRows(ctx, d.Now())
	if err != nil {
		return none, err
	}
	for _, row := range rows {
		if domains.Private(row.Name) && !internalca.InZones(zones, row.Name) {
			return none, actions.Conflict("%s is a private name outside these zones: add its zone, or remove the domain first", row.Name)
		}
	}
	for _, row := range signed {
		if !internalca.InZones(zones, row.Name) {
			return none, actions.Conflict("%s is served with the internal CA and is outside these zones: add its zone, or switch it to another certificate first", row.Name)
		}
	}
	made, err := internalca.New(in.Name, zones, d.Now())
	if err != nil {
		return none, err
	}
	c, err := d.DomainStore.AddCA(ctx, domainstore.CA{Name: in.Name, Zones: zones, RootPEM: made.RootPEM, IssuerPEM: made.IssuerPEM,
		NotAfter: made.NotAfter.Format(time.RFC3339)}, replace, func(id int64) ([]byte, error) { return d.Box.Seal(caAAD(id), made.IssuerKey) })
	switch {
	case errors.Is(err, domainstore.ErrCAExists) && !replace:
		return none, actions.Conflict("there is an internal CA already; use replace to make a new one beside it")
	case errors.Is(err, domainstore.ErrCAExists):
		return none, actions.Conflict("replace needs an active internal CA and no older one: remove the old root first")
	case err != nil:
		return none, err
	}
	if replace {
		// The replaced one is no longer what ends or what waits for a confirmation.
		cas, err := d.DomainStore.CAs(ctx)
		if err != nil {
			return none, err
		}
		for _, old := range cas {
			if old.ID != c.ID {
				d.resolveAlert(alerts.KindInternalCAEnding + ":" + strconv.FormatInt(old.ID, 10))
			}
		}
	}
	d.resolveAlert(alerts.InternalCARestored(c.Name, "").Key)
	return d.internalCAOut(ctx, c)
}

func (d *svcDeps) removeInternalCA(ctx context.Context, in InternalCARemoveIn) (InternalCAsOut, error) {
	var none InternalCAsOut
	if err := d.needDomains(); err != nil {
		return none, err
	}
	if !in.RemovedEverywhere {
		return none, actions.InvalidInput("remove the root from every device first, then tick \"Removed everywhere\"")
	}
	cas, err := d.DomainStore.CAs(ctx)
	if err != nil {
		return none, err
	}
	i := slices.IndexFunc(cas, func(c domainstore.CA) bool {
		return c.Name == in.Name && internalca.Fingerprint(c.RootPEM) == strings.ToLower(in.Fingerprint)
	})
	if i < 0 {
		return none, actions.NotFound("no internal CA of that name with that root")
	}
	if cas[i].State == domainstore.CAActive {
		rows, err := d.DomainStore.List(ctx)
		if err != nil {
			return none, err
		}
		for _, row := range rows {
			if domains.Private(row.Name) {
				return none, actions.Conflict("%s is a private name and may need this authority: remove the domain first, or replace the authority", row.Name)
			}
		}
	}
	if err := d.DomainStore.RemoveCA(ctx, cas[i].ID); err != nil {
		if errors.Is(err, domainstore.ErrCAInUse) {
			names, _ := d.DomainStore.CANames(ctx, cas[i].ID)
			return none, actions.Conflict("domains still use this authority: %s. Switch them to another certificate first", agent.CleanText(strings.Join(names, ", "), 300))
		}
		return none, mapDomainErr(err)
	}
	d.resolveAlert(alerts.KindInternalCAEnding + ":" + strconv.FormatInt(cas[i].ID, 10))
	if cas[i].State == domainstore.CAActive {
		d.resolveAlert(alerts.InternalCARestored(cas[i].Name, "").Key) // nothing is left to confirm
	}
	return d.internalCAs(ctx)
}

func (d *svcDeps) useInternalCA(ctx context.Context, name string, replace bool, seen string) (DomainChangeOut, error) {
	var none DomainChangeOut
	cur, server, err := d.siteDomain(ctx, name)
	if err != nil {
		return none, err
	}
	ca, ok, err := d.DomainStore.ActiveCA(ctx)
	if err != nil {
		return none, err
	}
	if !ok {
		return none, actions.Conflict("there is no internal CA that can sign; make one first")
	}
	if seen != "" && internalca.Fingerprint(ca.RootPEM) != strings.ToLower(seen) {
		return none, actions.ConflictCode("ca_changed", "another internal CA signs now, not the one you were shown: nothing was signed")
	}
	if !internalca.InZones(ca.Zones, cur.Name) {
		return none, actions.Conflict("%s is outside the zones of the internal CA (%s)", cur.Name, strings.Join(ca.Zones, ", "))
	}
	have, ok, err := d.DomainStore.GetSiteCert(ctx, cur.Name)
	if err != nil {
		return none, err
	}
	// Only an admin's request leaves a row waiting: what the panel signs is recorded in one step.
	if ok && !replace && have.State == domainstore.SiteRequested {
		return none, actions.ConflictCode("site_request_waiting", "a signing request for %s is waiting for its certificate. Switching replaces its key, and a certificate signed for it cannot be installed: ask again with replace", cur.Name)
	}
	return d.signInternal(ctx, cur, server, ca)
}

// renewInternal signs again for a domain that is served with the active authority.
func (d *svcDeps) renewInternal(ctx context.Context, name string) (DomainChangeOut, error) {
	var none DomainChangeOut
	cur, server, err := d.siteDomain(ctx, name)
	if err != nil {
		return none, err
	}
	ca, ok, err := d.DomainStore.ActiveCA(ctx)
	if err != nil {
		return none, err
	}
	have, has, err := d.DomainStore.GetSiteCert(ctx, cur.Name)
	if err != nil {
		return none, err
	}
	if !ok || !has || have.CAID != ca.ID || cur.CertSource != domainstore.SourceUpload || cur.CertificateID != 0 {
		return none, actions.Conflict("%s is not served with a certificate of the active internal CA", cur.Name)
	}
	// The daily list was read once: a request the admin made since keeps its key.
	if have.State == domainstore.SiteRequested {
		at, err := time.Parse(domainstore.TimeLayout, have.Requested)
		if err == nil && d.Now().Sub(at) < domainstore.RequestKeeps {
			return none, actions.ConflictCode("site_request_waiting", "a signing request for %s is waiting for its certificate: nothing is signed for it", cur.Name)
		}
	}
	if err := d.servedAsRecorded(ctx, cur.Name, server, have.SHA256); err != nil {
		return none, err
	}
	return d.signInternal(ctx, cur, server, ca)
}

// codeServedDiffers: the server serves a certificate the panel does not know of.
const codeServedDiffers = "served_differs"

// servedAsRecorded asks the server before ServerDock signs by itself. Another certificate
// than the recorded one, with more than the renewal time left, means that the record is the
// older one (a restored state): signing would replace a good certificate, perhaps with one of
// an authority the devices no longer trust.
func (d *svcDeps) servedAsRecorded(ctx context.Context, name, server, recorded string) error {
	var sts []agentops.HostCertStatus
	var err error
	cctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	switch dom := d.Routes.dom; {
	case server != "":
		if d.Servers == nil {
			return actions.Unavailable("the server cannot be asked")
		}
		sts, err = d.Servers.CertStatus(cctx, server, []string{name})
	case dom.cfg.Status != nil:
		sts, err = dom.cfg.Status(cctx, []string{name})
	}
	if err != nil {
		return actions.Unavailable("the server did not say which certificate it serves for %s", name)
	}
	for _, st := range sts {
		end, err := time.Parse(time.RFC3339, st.NotAfter)
		// A date that cannot be read protects the served one too.
		if st.Present && st.SHA256 != recorded && (err != nil || end.Sub(d.Now()) > internalca.RenewBefore) {
			return actions.ConflictCode(codeServedDiffers, "the server serves another certificate for %s than the one on record, and it does not end soon: nothing is signed by itself", name)
		}
	}
	return nil
}

// signInternal has the domain's server make a key, signs for exactly the domain's name, and
// installs the chain there.
func (d *svcDeps) signInternal(ctx context.Context, cur domainstore.Domain, server string, ca domainstore.CA) (DomainChangeOut, error) {
	var none DomainChangeOut
	if held, err := d.DomainStore.CAUnconfirmed(ctx, ca.ID); err != nil {
		return none, err
	} else if held {
		return none, actions.ConflictCode("internal_ca_unconfirmed", "ServerDock was restored from a backup: confirm the internal CA under Settings > Certificates before it signs")
	}
	sealed, err := d.DomainStore.SealedCAKey(ctx, ca.ID)
	if err != nil {
		return none, mapDomainErr(err)
	}
	key, err := d.Box.Open(caAAD(ca.ID), sealed)
	if err != nil {
		return none, actions.Conflict("the key of the internal CA cannot be opened; use replace to make a new authority")
	}
	defer clear(key)
	ops, release, err := d.siteOps(ctx, server)
	if err != nil {
		return none, err
	}
	defer release()
	// Plan 0046 G: a server enrolled again gets nothing before an admin confirmed it, whoever
	// asks. Read with the session in hand; signedAt is taken first, see MarkSigned.
	signedAt := d.Now()
	enrolled, held, err := d.DomainStore.Enrollment(ctx, server)
	if err != nil {
		return none, err
	}
	if held {
		return none, d.unconfirmed(ctx, server)
	}
	csr, err := ops.SiteCertRequest(ctx, cur.Name)
	if err != nil {
		return none, siteOpError(err)
	}
	clean, err := checkSiteRequest(csr, cur.Name)
	if err != nil {
		return none, actions.Conflict("the server's signing request was refused: %v", err)
	}
	block, _ := pem.Decode([]byte(clean))
	if block == nil {
		return none, errors.New("internal CA: the checked request cannot be read")
	}
	req, err := x509.ParseCertificateRequest(block.Bytes)
	if err != nil {
		return none, err
	}
	signed, err := internalca.Sign(ca.IssuerPEM, key, req.PublicKey, cur.Name, d.Now())
	if err != nil {
		return none, actions.Conflict("the certificate could not be signed: %v", err)
	}
	chain, err := domains.CheckSiteChain(cur.Name, []byte(signed), d.Now())
	if err != nil {
		return none, err
	}
	if err := d.DomainStore.MarkSigned(ctx, server, enrolled, signedAt); errors.Is(err, domainstore.ErrEnrollmentChanged) {
		return none, d.unconfirmed(ctx, server)
	} else if err != nil {
		return none, err
	}
	if err := ops.SiteCertInstall(ctx, cur.Name, string(chain.PEM)); err != nil {
		return none, siteOpError(err)
	}
	out, err := d.useInstalled(ctx, cur, server, func(tx *sql.Tx) error {
		return d.DomainStore.UseInternalCertTx(ctx, tx, cur, server, enrolled, ca.ID, chain)
	})
	return out, err
}

// unconfirmed is the refusal to sign for a server that waits for its confirmation.
func (d *svcDeps) unconfirmed(ctx context.Context, server string) error {
	held, err := d.DomainStore.HeldServers(ctx)
	if err != nil {
		return err
	}
	var at, from string
	for _, h := range held {
		if strings.EqualFold(h.Server, server) {
			at, from = h.EnrolledAt, agent.CleanText(h.EnrolledFrom, 64)
		}
	}
	return actions.ConflictCode("server_unconfirmed", "%s Do that under Settings > Certificates: the internal CA signs nothing for it before", alerts.ConfirmSentence(agent.CleanText(server, 64), at, from))
}

// signBudget is how long the daily run spends on one server's certificates: a slow one must
// not use up the time of the task for all others.
const signBudget = time.Minute

// internalCADaily signs again what ends within 30 days or what a server lost, and says that
// an authority ends soon. A server that is away is tried again the next day; the expiry alert
// of its certificate is the usual one, 14 days before.
func (h *Housekeeping) internalCADaily(ctx context.Context) (signed int, err error) {
	if h.DB == nil {
		return 0, nil
	}
	st := &domainstore.Store{DB: h.DB, Now: h.now}
	// A server that was revoked or removed, or confirmed elsewhere, waits for nothing: its
	// alert ends here.
	held, err := st.HeldServers(ctx)
	if err != nil {
		return 0, err
	}
	all, err := st.SignedServers(ctx)
	if err != nil {
		return 0, err
	}
	for _, name := range all {
		if h.Resolve != nil && !slices.ContainsFunc(held, func(s domainstore.HeldServer) bool { return strings.EqualFold(s.Server, name) }) {
			h.Resolve(alerts.KindInternalCAConfirm + ":" + name)
		}
	}
	cas, err := st.CAs(ctx)
	if err != nil || len(cas) == 0 {
		return 0, err
	}
	now := h.now()
	for _, c := range cas {
		end, err := time.Parse(time.RFC3339, c.NotAfter)
		if err == nil && h.Notice != nil && c.State == domainstore.CAActive && end.Sub(now) <= internalca.EndWarning {
			a := alerts.InternalCAEnding(c.ID, c.Name, end)
			h.Notice(a.Kind, a.Key, a.Title, a.Detail)
		}
	}
	if h.Run == nil {
		return 0, nil
	}
	for _, s := range held {
		if h.Notice != nil {
			a := alerts.InternalCAConfirm(s.Server, s.EnrolledAt, agent.CleanText(s.EnrolledFrom, 64))
			h.Notice(a.Kind, a.Key, a.Title, a.Detail)
		}
	}
	for _, c := range cas {
		if c.State != domainstore.CAActive {
			continue
		}
		if waits, err := st.CAUnconfirmed(ctx, c.ID); err != nil {
			return 0, err
		} else if waits {
			if h.Notice != nil {
				a := alerts.InternalCARestored(c.Name, internalca.Fingerprint(c.RootPEM))
				h.Notice(a.Kind, a.Key, a.Title, a.Detail)
			}
			return 0, nil
		}
	}
	rows, err := st.InternalRows(ctx, now.Add(internalca.RenewBefore))
	if err != nil {
		return 0, err
	}
	failed := 0
	budget := cmp.Or(h.SignBudget, signBudget)
	spent := map[string]time.Duration{}
	for _, row := range rows {
		if row.Held || !row.Due {
			continue
		}
		server := strings.ToLower(row.Server)
		if server != "" && spent[server] >= budget {
			failed++ // the rows are in the order of their ends: tomorrow the rest comes first
			continue
		}
		name := row.Name
		raw, err := json.Marshal(RenewInternalIn{Name: name})
		if err != nil {
			return signed, err
		}
		// Each domain on its own: one server that is away or slow holds back no other. A failure is
		// audited and tried again the next day; the expiry alert tells the admin in time.
		started := time.Now()
		_, err = h.Run.Invoke(ctx, "certificates.renew_internal", raw, actions.Options{})
		spent[server] += time.Since(started)
		if err != nil {
			// A domain that an admin removed, switched or made a request for meanwhile is no
			// longer due: nothing is left to sign, so nothing failed.
			after, rerr := st.InternalRows(ctx, now.Add(internalca.RenewBefore))
			if rerr != nil {
				return signed, rerr
			}
			if !slices.ContainsFunc(after, func(r domainstore.InternalRow) bool { return r.Name == name && r.Due }) {
				continue
			}
			var ue *actions.UserError
			if h.Notice != nil && errors.As(err, &ue) && ue.Code == codeServedDiffers {
				a := alerts.InternalCAServedDiffers(name)
				h.Notice(a.Kind, a.Key, a.Title, a.Detail)
			}
			h.log().Warn("a certificate of the internal CA was not signed again", "domain", name, "err", agent.CleanText(err.Error(), 200))
			failed++
			continue
		}
		signed++
	}
	if failed > 0 {
		return signed, fmt.Errorf("%d certificate(s) of the internal CA were not signed again", failed)
	}
	return signed, nil
}
