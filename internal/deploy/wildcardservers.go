package deploy

import (
	"context"
	"errors"
	"strings"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/agent"
)

// A wildcard on one server covers names that apps on other servers have: that server's list
// holds a block row for each (plan 0041), so it has to be sent again when such a name changes.

// errTooManyNames is a server's list that has no room for the block rows its wildcard needs.
// Sending it without them would hand those names to the wildcard's app.
var errTooManyNames = errors.New("this server has a wildcard and too many other names to keep from it in one list: remove the wildcard or some domains")

// neighbourTimeout bounds the applies of the other servers inside one request.
const neighbourTimeout = 15 * time.Second

// otherServersNames are the app domains of the other servers than server.
func (r *Routes) otherServersNames(ctx context.Context, server string) ([]string, error) {
	return queryStrings(ctx, r, `SELECT dm.name FROM domains dm JOIN services s ON s.id = dm.service_id JOIN projects p ON p.id = s.project_id
		WHERE dm.kind = 'app' AND ifnull(p.server_name, '') <> ? COLLATE NOCASE ORDER BY dm.id`, server)
}

func queryStrings(ctx context.Context, r *Routes, q string, args ...any) ([]string, error) {
	rows, err := r.db.R.QueryContext(ctx, q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var s string
		if err := rows.Scan(&s); err != nil {
			return nil, err
		}
		out = append(out, s)
	}
	return out, rows.Err()
}

// applyWildcardServers sends the list of every server with a wildcard, but for done (which the
// caller has just applied), after a change of domains. It is one query when there is no wildcard,
// and no proxy_apply where nothing differs. A server that does not take it gets it at its next
// sync; the returned sentence says so.
func (d *svcDeps) applyWildcardServers(ctx context.Context, done string) string {
	servers, err := queryStrings(ctx, d.Routes, `SELECT DISTINCT ifnull(p.server_name, '') FROM domains dm
		JOIN services s ON s.id = dm.service_id JOIN projects p ON p.id = s.project_id WHERE dm.kind = 'app' AND dm.name LIKE '*.%'`)
	if err != nil {
		d.Log.Warn("reading the servers with a wildcard failed", "err", err.Error())
		return ""
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), neighbourTimeout)
	defer cancel()
	var behind []string
	for _, server := range servers {
		if strings.EqualFold(server, done) {
			continue
		}
		name, err := server, error(nil)
		switch {
		case server == "":
			name = "this server"
			d.ensureRoutes(ctx)
			err = d.Routes.RefreshNoRetry(ctx)
		case d.Servers == nil:
			err = errors.New("servers are not available")
		default:
			var routes *Routes
			var lease *Lease
			if routes, lease, err = d.Servers.DomainRoutes(ctx, server); err == nil {
				err = routes.RefreshNoRetry(WithLease(ctx, lease))
				lease.Release()
			}
		}
		if err != nil {
			d.Log.Warn("a server with a wildcard did not take a domain change", "server", server, "err", agent.CleanText(err.Error(), 200))
			behind = append(behind, agent.CleanText(name, 64))
		}
	}
	if len(behind) == 0 {
		return ""
	}
	return "A wildcard on " + strings.Join(behind, ", ") + " was not updated yet. Until it is, it may answer for this name."
}
