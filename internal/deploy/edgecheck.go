package deploy

import (
	"context"
	"database/sql"

	"github.com/Docker-Hunterpedia/serverdock/internal/actions"
	"github.com/Docker-Hunterpedia/serverdock/internal/agent"
)

// The one question asked before a name of an app becomes reachable through somebody else's
// network (plan 0041 section D, plan 0040). The two plans share the signature.

// EdgeKind is the way in being opened.
type EdgeKind int

// The kinds.
const (
	EdgeProxied EdgeKind = iota + 1 // behind Cloudflare
	EdgeTunnel                      // through the server's tunnel
)

// claimRules are the rules of one app that need an address which proves itself: "only
// these", and "always allow" by address (plan 0040, "Address allowlists and proxied names").
// Rules for all apps do not count.
const claimRules = `SELECT count(*) FROM guard_rules WHERE service_id = ? AND state <> 'off' AND
	(action = 'only' OR action = 'allow' AND json_array_length(match_json, '$.cidrs') > 0)`

// CheckEdgeChange refuses a way in that would get round what protects the service: behind
// Cloudflare or a tunnel a visitor's address is only claimed. It runs in the transaction
// that writes the change.
func CheckEdgeChange(ctx context.Context, tx *sql.Tx, service int64, host string, to EdgeKind) error {
	if edgeCheckTest != nil {
		return edgeCheckTest(ctx, tx, service, host, to)
	}
	var n int
	if err := tx.QueryRowContext(ctx, claimRules, service).Scan(&n); err != nil || n == 0 {
		return err
	}
	return actions.ConflictCode("guard_edge_claims", "%s would be reached through Cloudflare, where ServerDock cannot prove who a visitor is, and the app has a rule that lets people in by address. Remove that rule and use an access rule in Cloudflare, or put the private name on a second app", agent.CleanText(host, 253))
}

// edgeCheckTest is set only by tests, to see the question asked and to refuse.
var edgeCheckTest func(context.Context, *sql.Tx, int64, string, EdgeKind) error
