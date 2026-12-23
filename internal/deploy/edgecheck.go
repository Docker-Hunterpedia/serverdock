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
func CheckEdgeChange(_ context.Context, _ *sql.Tx, _ /*service*/ int64, _ /*host*/ string, _ /*to*/ EdgeKind) error {
	return nil
}
