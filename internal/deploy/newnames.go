package deploy

import (
	"context"
	"database/sql"
	"errors"
	"strings"

	"github.com/Docker-Hunterpedia/serverdock/internal/actions"
	"github.com/Docker-Hunterpedia/serverdock/internal/agent"
	"github.com/Docker-Hunterpedia/serverdock/internal/agentops"
	"github.com/Docker-Hunterpedia/serverdock/internal/domains"
	"github.com/Docker-Hunterpedia/serverdock/internal/proxyspec"
)

// newNameGate is the one place that refuses what plan 0041 has not built yet: a wildcard
// (step 41-C2 opens it) and a DNS-01 certificate (step 41-C3).
func newNameGate(name string, dns01 bool) error {
	if strings.Contains(name, "*") { // anywhere: nothing with a star is a plain name
		return actions.InvalidInput("wildcard domains are not available yet")
	}
	if dns01 {
		return actions.InvalidInput("a certificate by DNS check is not available yet")
	}
	return nil
}

// checkEdgeTx asks CheckEdgeChange about the app domain name when its row is behind a proxy
// or a tunnel, as service's name, in the transaction that adds or moves it.
func checkEdgeTx(ctx context.Context, tx *sql.Tx, name string, service int64) error {
	n, err := domains.ParseDomainName(name)
	if err != nil {
		return nil // the store refuses the name itself
	}
	var proxied bool
	var via string
	err = tx.QueryRowContext(ctx, `SELECT proxied, via FROM domains WHERE name = ? AND kind = 'app'`, n.ASCII).Scan(&proxied, &via)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		return nil
	case err != nil:
		return err
	case via != "direct":
		return CheckEdgeChange(ctx, tx, service, n.ASCII, EdgeTunnel)
	case proxied:
		return CheckEdgeChange(ctx, tx, service, n.ASCII, EdgeProxied)
	}
	return nil
}

// withoutNewNames is a for an agent that lacks a capability of plan 0041 (nil has: none).
// Without dns01/1 it gets no DNS-01 name, wildcard or block row and no proxied mark; without
// tunnel/1 no tunnel name, and a name still moving is served directly. Where wildcards are
// possible (dns01/1), a tunnel name it cannot serve is sent as a block row instead: left out,
// its requests would reach the wildcard's app.
func withoutNewNames(a agentops.ApplyArgs, has func(string) bool) agentops.ApplyArgs {
	dns01, tunnel := has(agent.CapDNS01), has(agent.CapTunnel)
	if dns01 && tunnel {
		return a
	}
	if !tunnel {
		a.Tunnel = false
	}
	out := make([]agentops.DomainSpec, 0, len(a.Domains))
	for _, d := range a.Domains {
		if !dns01 {
			if d.Challenge != "" || d.Block || strings.HasPrefix(d.Host, "*.") {
				continue
			}
			d.Proxied = false
		}
		if !tunnel {
			switch d.Via {
			case proxyspec.ViaTunnel:
				if dns01 {
					out = append(out, agentops.DomainSpec{Host: d.Host, Block: true})
				}
				continue
			case proxyspec.ViaMoving:
				d.Via = ""
			}
		}
		out = append(out, d)
	}
	if len(a.Domains) > 0 {
		a.Domains = out
	}
	return a
}
