package deploy

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/Docker-Hunterpedia/serverdock/internal/actions"
	"github.com/Docker-Hunterpedia/serverdock/internal/agentops"
)

// Plan 0006 step 8: acme.get and acme.set.

// withACME gives the rig the production reader: the contact e-mail from meta, plus the
// console flags.
func (g *domRig) withACME(flags agentops.ACMESpec) {
	g.routes.dom.cfg.ACME = func(ctx context.Context) (agentops.ACMESpec, error) {
		var v sql.NullString
		_ = g.st.R.QueryRowContext(ctx, `SELECT value FROM meta WHERE key = 'acme_email'`).Scan(&v)
		s := flags
		s.Email = v.String
		return s, nil
	}
}

func (g *domRig) metaEmail() (string, bool) {
	var v string
	err := g.st.R.QueryRow(`SELECT value FROM meta WHERE key = 'acme_email'`).Scan(&v)
	return v, err == nil
}

// loads counts the config loads the fake agent makes (its own rule: a new port set or
// part), and remembers the e-mail of the last call.
func (g *domRig) countLoads() *int {
	n := new(int)
	g.px.loadsFn = func(_ agentops.ApplyArgs, natural int) int { *n += natural; return natural }
	return n
}

func (g *domRig) lastACME() agentops.ACMESpec {
	cs := g.px.calls()
	if len(cs) == 0 || cs[len(cs)-1].ACME == nil {
		return agentops.ACMESpec{}
	}
	return *cs[len(cs)-1].ACME
}

func TestAcmeEmailChangeIsOneLoad(t *testing.T) {
	g := newDomRig(t)
	g.withACME(agentops.ACMESpec{})
	g.add("app.example.com")
	loads := g.countLoads()

	out := g.must(domAdmin, "acme.set", ACMESetIn{Email: "ops@example.org"}).(ACMESetOut)
	if *loads != 1 || !out.Set || !out.Applied || g.lastACME().Email != "ops@example.org" {
		t.Fatalf("set: %d loads, %+v, sent %+v", *loads, out, g.lastACME())
	}
	if v, ok := g.metaEmail(); !ok || v != "ops@example.org" {
		t.Errorf("stored %q", v)
	}
	// The same address again: the apply is made, nothing is loaded.
	g.must(domAdmin, "acme.set", ACMESetIn{Email: "ops@example.org"})
	if *loads != 1 {
		t.Errorf("the same e-mail loaded again: %d loads", *loads)
	}
	// The domain of the address is lowercased and stored in that form.
	g.must(domAdmin, "acme.set", ACMESetIn{Email: "Ops@Example.ORG"})
	if v, _ := g.metaEmail(); v != "Ops@example.org" || *loads != 2 {
		t.Errorf("stored %q after %d loads", v, *loads)
	}
	// Clearing is one load, removes the row and says what clearing does not do.
	out = g.must(domAdmin, "acme.set", ACMESetIn{}).(ACMESetOut)
	if *loads != 3 || out.Set || g.lastACME().Email != "" || !strings.Contains(out.Notice, "doesn't remove it from the existing Let's Encrypt account") {
		t.Errorf("clear: %d loads, %+v, sent %+v", *loads, out, g.lastACME())
	}
	if _, ok := g.metaEmail(); ok {
		t.Error("the row is still there after clearing")
	}
}

func TestAcmeFlagsReachTheProxyWithTheEmail(t *testing.T) {
	g := newDomRig(t)
	g.withACME(agentops.ACMESpec{Directory: "https://ca.example/dir", CARootFile: "/etc/ca.pem"})
	g.add("app.example.com")
	g.must(domAdmin, "acme.set", ACMESetIn{Email: "ops@example.org"})
	if a := g.lastACME(); a.Directory != "https://ca.example/dir" || a.CARootFile != "/etc/ca.pem" || a.Email != "ops@example.org" {
		t.Errorf("%+v", a)
	}
	if o := g.must(domAdmin, "acme.get", actions.None{}).(ACMEOut); o.CA != "custom" {
		t.Errorf("%+v", o)
	}
}

func TestEmailOptionalAndValidated(t *testing.T) {
	g := newDomRig(t)
	g.withACME(agentops.ACMESpec{})
	g.add("app.example.com")
	before := g.applyCount()
	for name, in := range map[string]string{
		"braces":         "{file./var/lib/serverdock/keys/master.key}@example.org",
		"env":            "a@{env.HOME}.example.org",
		"CR":             "a@example.org\r",
		"LF":             "a@example.org\nBcc: x@example.org",
		"over 254":       strings.Repeat("a", 250) + "@example.org",
		"several":        "a@example.org,b@example.org",
		"several spaced": "a@example.org b@example.org",
		"non-ASCII":      "ü@example.org",
		"display name":   "Ops <a@example.org>",
		"no domain":      "a@",
	} {
		_, err := g.invoke(domAdmin, "acme.set", ACMESetIn{Email: in})
		if !errors.Is(err, actions.ErrInvalidInput) {
			t.Errorf("%s: %v", name, err)
		} else if strings.ContainsAny(err.Error(), "{}") || strings.Contains(err.Error(), "master") {
			t.Errorf("%s: the refusal echoes the input: %v", name, err)
		}
	}
	if _, ok := g.metaEmail(); ok || g.applyCount() != before {
		t.Errorf("a refused e-mail stored something or reached the proxy (%d calls)", g.applyCount()-before)
	}
	// Optional: no e-mail at all is fine.
	if _, err := g.invoke(domAdmin, "acme.set", ACMESetIn{}); err != nil {
		t.Errorf("no e-mail: %v", err)
	}
}

// Only an admin changes it; only an admin reads it.
func TestAcmeEmailIsAdminOnlyAndNeverInAuditOrOutput(t *testing.T) {
	g := newDomRig(t)
	g.withACME(agentops.ACMESpec{})
	g.add("app.example.com")
	const email = "private.person@example.org"
	for name, a := range map[string]actions.Actor{"write token": domWrite, "read token": domReadTok, "mcp": domMCP} {
		if _, err := g.invoke(a, "acme.set", ACMESetIn{Email: email}); err == nil {
			t.Errorf("%s changed the e-mail", name)
		}
	}
	if _, ok := g.metaEmail(); ok {
		t.Fatal("a denied call stored the e-mail")
	}
	out, err := g.invoke(domAdmin, "acme.set", ACMESetIn{Email: email})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(strings.ToLower(jsonOf(t, out)), "private.person") {
		t.Errorf("acme.set repeated the address: %s", jsonOf(t, out))
	}
	if o := g.must(domAdmin, "acme.get", actions.None{}).(ACMEOut); o.Email != email || !o.Set || o.CA != "letsencrypt" {
		t.Errorf("admin: %+v", o)
	}
	for name, a := range map[string]actions.Actor{"read token": domReadTok, "write token": domWrite, "mcp": domMCP} {
		o := g.must(a, "acme.get", actions.None{}).(ACMEOut)
		if o.Email != "" || !o.Set || strings.Contains(jsonOf(t, o), "private.person") {
			t.Errorf("%s: %+v", name, o)
		}
	}
	rows, err := g.st.R.Query(`SELECT COALESCE(args_json, ''), COALESCE(error, '') FROM audit_log WHERE action LIKE 'acme.%'`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	n := 0
	for rows.Next() {
		var args, e string
		if err := rows.Scan(&args, &e); err != nil {
			t.Fatal(err)
		}
		n++
		if strings.Contains(args+e, "private.person") {
			t.Errorf("an audit row holds the e-mail: %s", args)
		}
	}
	if n == 0 {
		t.Error("no audit rows for acme.set")
	}
}

func TestAcmeSetNeedsTheDomainPart(t *testing.T) {
	g := newDomRig(t)
	g.routes.dom = nil // the domain part is off
	if _, err := g.invoke(domAdmin, "acme.set", ACMESetIn{Email: "ops@example.org"}); !errors.Is(err, actions.ErrUnavailable) {
		t.Errorf("%v", err)
	}
	if _, ok := g.metaEmail(); ok {
		t.Error("stored while unavailable")
	}
}

func jsonOf(t *testing.T, v any) string {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}
