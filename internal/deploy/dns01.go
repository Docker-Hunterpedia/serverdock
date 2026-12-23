package deploy

import (
	"context"
	"database/sql"

	"github.com/Docker-Hunterpedia/serverdock/internal/housekeeping"
)

// The hub's side of DNS-01 and wildcard names (plan 0041, track 41-C). Until that track fills
// them, these do nothing.

// checkPanelName refuses a panel domain that the rules for wildcard names do not allow.
func checkPanelName(context.Context, *sql.Tx, string) error { return nil }

// syncDNS01 starts or stops the question asked to a server with DNS-01 names, after its sync.
func (ss *ServerSync) syncDNS01(string, *Lease) {}

// SiteCertsTask is the daily certificate state of each connected server.
func (h *Housekeeping) SiteCertsTask(context.Context) (string, error) {
	return "", housekeeping.ErrSkipped
}
