package deploy

import (
	"context"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/actions"
)

// accessGateMessage is why a change is refused while a database is open from outside.
const accessGateMessage = "database access from outside is open for this database: only a signed-in administrator with fresh two-factor confirmation may change what runs with its password; API tokens cannot (close the access first)"

// accessGate refuses, while the database of the service is open from outside, a change
// that runs something with its password, unless a person with a fresh code asks (plan
// 0043, "While access is open").
func accessGate(ctx context.Context, q queryer, c actions.Call, service int64, now time.Time) error {
	var open bool
	if err := q.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM port_forwards WHERE service_id = ? AND mode <> 'plain')`, service).Scan(&open); err != nil || !open {
		return err
	}
	if c.Actor.Kind() != actions.KindUser || !c.Actor.Admin() {
		return &actions.DeniedError{Reason: accessGateMessage}
	}
	if !c.Actor.MFAFreshUntil().After(now) {
		return &actions.DeniedError{Reason: "fresh two-factor confirmation required: " + accessGateMessage, Code: "mfa_required"}
	}
	return nil
}
