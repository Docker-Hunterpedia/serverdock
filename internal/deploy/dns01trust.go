package deploy

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/Docker-Hunterpedia/serverdock/internal/actions"
	"github.com/Docker-Hunterpedia/serverdock/internal/agent"
	"github.com/Docker-Hunterpedia/serverdock/internal/domainstore"
)

// DNS-01 on an enrolled server is a trust decision (plan 0041). The record name is the same
// for B and *.B and the hub sees only an opaque value, so a DNS-01 name with base B lets its
// server get certificates for B, *.B and, from some authorities, any name below B. "Covered by
// B" is B or any name below it.

func dnsBase(name string) string { return strings.TrimPrefix(name, "*.") }

func covers(base, name string) bool {
	name = dnsBase(name)
	return name == base || strings.HasSuffix(name, "."+base)
}

// panelNames are the panel's domain and the --panel-host names.
func panelNames(ctx context.Context, q interface {
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
}, hosts []string) ([]string, error) {
	out := slices.Clone(hosts)
	var domain string
	err := q.QueryRowContext(ctx, `SELECT name FROM domains WHERE kind = 'panel'`).Scan(&domain)
	if errors.Is(err, sql.ErrNoRows) {
		return out, nil
	}
	return append(out, domain), err
}

// coveredPanelName is a name of the panel that base covers, "" for none.
func coveredPanelName(base string, panel []string) string {
	for _, p := range panel {
		if covers(base, strings.ToLower(strings.TrimSuffix(p, "."))) {
			return p
		}
	}
	return ""
}

// checkPanelName refuses a panel domain that a DNS check of an enrolled server covers.
func checkPanelName(ctx context.Context, tx *sql.Tx, name string) error {
	names, err := domainstore.NamesByServer(ctx, tx)
	if err != nil {
		return err
	}
	name = strings.ToLower(strings.TrimSuffix(name, "."))
	for _, n := range names {
		if n.DNS && n.Server != "" && covers(dnsBase(n.Name), name) {
			return actions.Conflict("the DNS check of %s on %s would let that server get a certificate for %s: remove that domain first, or choose a panel name outside it",
				n.Name, agent.CleanText(n.Server, 64), agent.CleanText(name, 253))
		}
	}
	return nil
}

// trustNames are the names that adding name on server puts into another server's hands, or
// takes out of its own: what the caller is shown and sends back. With dns (name is proved by
// DNS-01) on an enrolled server: the names on other servers it covers. In every case: the DNS
// checks of other enrolled servers that cover name.
func trustNames(names []domainstore.NameOn, name, server string, dns bool) []string {
	var out []string
	for _, n := range names {
		if strings.EqualFold(n.Server, server) || n.Name == name {
			continue
		}
		if (dns && server != "" && covers(dnsBase(name), n.Name)) || (n.DNS && n.Server != "" && covers(dnsBase(n.Name), name)) {
			out = append(out, n.Name)
		}
	}
	slices.Sort(out)
	return slices.Compact(out)
}

// NamesCoveredMessage opens the refusal that lists what a DNS check covers.
const NamesCoveredMessage = "a DNS check lets its server get certificates for every name below it, also for these names of apps on other servers"

// checkTrustTx is the rules of a DNS check for a name just added to server, in the adding
// transaction: the panel's names are never covered, and the caller sent back the list of the
// names on other servers that are.
func checkTrustTx(ctx context.Context, tx *sql.Tx, name, server string, dns bool, hosts, accepted []string) error {
	if dns && server != "" {
		panel, err := panelNames(ctx, tx, hosts)
		if err != nil {
			return err
		}
		if p := coveredPanelName(dnsBase(name), panel); p != "" {
			return actions.Conflict("a DNS check for %s on %s would let that server get a certificate for the panel's name %s. Use a name of its own level, for example *.apps.%s",
				name, agent.CleanText(server, 64), agent.CleanText(p, 253), dnsBase(name))
		}
	}
	all, err := domainstore.NamesByServer(ctx, tx)
	if err != nil {
		return err
	}
	list := trustNames(all, name, server, dns)
	sent := slices.Clone(accepted)
	slices.Sort(sent)
	if !slices.Equal(list, slices.Compact(sent)) {
		return &actions.UserError{Kind: actions.ErrConflict, Code: "names_covered", Names: list,
			Msg: fmt.Sprintf("%s: %s. Confirm by sending exactly this list in accept_names", NamesCoveredMessage, agent.CleanText(strings.Join(list, ", "), 4000))}
	}
	return nil
}
