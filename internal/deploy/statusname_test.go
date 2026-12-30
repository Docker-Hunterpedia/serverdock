package deploy

import (
	"context"
	"database/sql"
	"errors"
	"strings"
	"testing"

	"github.com/Docker-Hunterpedia/serverdock/internal/actions"
	"github.com/Docker-Hunterpedia/serverdock/internal/agentops"
	"github.com/Docker-Hunterpedia/serverdock/internal/domainstore"
)

// The name of a status page (plan 0063, S6): it gets its own route that serves the page's one
// file, this server's list only; the actions on domains show it and change nothing of it.
func TestStatusPageNameIsADomainAndNoApps(t *testing.T) {
	g := newDomRigCfg(t, func(c *DomainConfig) { c.PanelHosts = func() []string { return []string{"admin.example.com"} } })
	ctx := context.Background()
	g.add("app.example.com")
	mustExec(t, g.st, `INSERT INTO status_pages(id, title, created_at) VALUES (1, 'Shop', 0), (2, 'Other', 0)`)
	set := func(page int64, name string) error {
		return g.routes.ApplyRoutes(ctx, func() error {
			return g.st.WriteTx(ctx, func(tx *sql.Tx) error { return g.ds.SetStatusTx(ctx, tx, page, name, []string{"admin.example.com"}) })
		})
	}
	mustExec(t, g.st, `INSERT INTO domains(name, kind, created_at) VALUES ('panel.example.com', 'panel', 'x')`)
	for name, want := range map[string]error{
		"panel.example.com": domainstore.ErrExists, // the panel's name
		"app.example.com":   domainstore.ErrExists,
		"admin.example.com": nil, // one of --panel-host: a name error
		"*.example.org":     domainstore.ErrStatusName,
		"status.internal":   nil,
	} {
		err := set(1, name)
		if err == nil || want != nil && !errors.Is(err, want) {
			t.Errorf("%s: %v", name, err)
		}
	}
	if err := set(1, "status.example.net"); err != nil {
		t.Fatal(err)
	}
	if err := set(2, "status.example.net"); !errors.Is(err, domainstore.ErrExists) {
		t.Errorf("a name of another page: %v", err)
	}
	find := func(specs []agentops.DomainSpec, host string) *agentops.DomainSpec {
		for i := range specs {
			if specs[i].Host == host {
				return &specs[i]
			}
		}
		return nil
	}
	last := g.px.calls()[len(g.px.calls())-1]
	s := find(last.Domains, "status.example.net")
	if s == nil || s.Site == nil || s.Site.Page != 1 || s.Site.Service != 0 || s.Upstream != "" || s.Page != "" || s.Block {
		t.Fatalf("the route: %+v", s)
	}
	if last.Panel == nil || last.Panel.Domain != "panel.example.com" {
		t.Errorf("the panel route: %+v", last.Panel)
	}

	// An enrolled server is never sent the page.
	other := NewRoutes(g.st, g.px, g.routes.log)
	other.server = "web2"
	part, err := g.routes.dom.build(ctx, other, false)
	if err != nil {
		t.Fatal(err)
	}
	if x := find(part.specs, "status.example.net"); x != nil && !x.Block {
		t.Errorf("sent to another server: %+v", x)
	}

	// Listed, with its page and no service; the panel's is not.
	list := g.must(domAdmin, "domains.list", DomainListIn{}).(DomainsOut)
	var names []string
	for _, d := range list.Domains {
		names = append(names, d.Name)
		if d.Name == "status.example.net" && (d.StatusPage != 1 || d.Service != "" || d.Primary) {
			t.Errorf("in the list: %+v", d)
		}
	}
	if got := strings.Join(names, ","); got != "app.example.com,status.example.net" && got != "status.example.net,app.example.com" {
		t.Errorf("list: %s", got)
	}

	// Every action that changes a domain refuses it with one sentence.
	for action, in := range map[string]any{
		"domains.remove":            DomainRemoveIn{Name: "status.example.net"},
		"domains.move":              DomainMoveIn{Name: "STATUS.example.net", Service: "p/api"},
		"domains.set_test_certs":    DomainTestIn{Name: "status.example.net", On: true},
		"domains.use_automatic":     DomainRefIn{Name: "status.example.net"},
		"domains.use_certificate":   DomainUseCertIn{Name: "status.example.net", CertificateID: 1},
		"domains.set_redirect":      DomainRedirectIn{Name: "status.example.net", To: "app.example.com"},
		"certificates.site_request": SiteCertRequestIn{Name: "status.example.net"},
	} {
		_, err := g.invoke(g.user(true), action, in)
		if !errors.Is(err, actions.ErrConflict) || !strings.Contains(err.Error(), "change it on the status page") {
			t.Errorf("%s: %v", action, err)
		}
	}
	if _, err := g.invoke(g.user(true), "domains.add", DomainAddIn{Service: "p/web", Name: "status.example.net"}); !errors.Is(err, actions.ErrConflict) {
		t.Errorf("taking the name for an app: %v", err)
	}
	if name, err := g.ds.StatusName(ctx, 1); err != nil || name != "status.example.net" {
		t.Fatalf("still the page's: %q %v", name, err)
	}
	if err := set(1, ""); err != nil {
		t.Fatal(err)
	}
	last = g.px.calls()[len(g.px.calls())-1]
	if x := find(last.Domains, "status.example.net"); x != nil {
		t.Errorf("after its removal: %+v", x)
	}
}
