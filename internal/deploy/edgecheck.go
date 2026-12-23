package deploy

import (
	"context"
	"database/sql"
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

// CheckEdgeChange refuses a way in that would get round what protects the service. It runs in
// the transaction that writes the change. It refuses nothing until plan 0040 builds the rule.
func CheckEdgeChange(ctx context.Context, tx *sql.Tx, service int64, host string, to EdgeKind) error {
	if edgeCheckTest != nil {
		return edgeCheckTest(ctx, tx, service, host, to)
	}
	return nil
}

// edgeCheckTest is set only by tests, to see the question asked and to refuse.
var edgeCheckTest func(context.Context, *sql.Tx, int64, string, EdgeKind) error
