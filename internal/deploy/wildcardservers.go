package deploy

import (
	"context"
	"errors"
	"slices"
	"strings"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/agent"
)

// A wildcard on one server covers names that apps on other servers have: that server's list
// holds a block row for each (plan 0041), so it has to be sent again when such a name changes.

// routeErrWildcardFull is on a wildcard that is left out because its server's list has no room
// for the block rows it needs: served without them it would answer for those names.
const routeErrWildcardFull = "this wildcard is switched off: its server's list has no room to keep it from the names that other apps have; remove it or some domains"

// neighbourTimeout bounds the apply of one other server inside a request.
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

// domainPlaces is every domain and the server it is on ("" for this one and for the panel).
func (d *svcDeps) domainPlaces(ctx context.Context) map[string]string {
	rows, err := d.DB.R.QueryContext(ctx, `SELECT dm.name, ifnull(p.server_name, '') FROM domains dm
		LEFT JOIN services s ON s.id = dm.service_id LEFT JOIN projects p ON p.id = s.project_id`)
	if err != nil {
		d.Log.Warn("reading the domains failed", "err", err.Error())
		return nil
	}
	defer rows.Close()
	out := map[string]string{}
	for rows.Next() {
		var name, server string
		if rows.Scan(&name, &server) == nil {
			out[name] = server
		}
	}
	return out
}

// changedNames are the names that are new or on another server, and those that are gone.
func changedNames(before, after map[string]string) (added, removed []string) {
	for name, server := range after {
		if was, ok := before[name]; !ok || !strings.EqualFold(was, server) {
			added = append(added, name)
		}
	}
	for name := range before {
		if _, ok := after[name]; !ok {
			removed = append(removed, name)
		}
	}
	return added, removed
}

// applyWildcardServers sends the list again of each server whose wildcard covers a changed name,
// but for done (which the caller has just applied). Names are unique, so that is at most one
// server a name. The returned sentence is set when a new name's wildcard did not take it.
func (d *svcDeps) applyWildcardServers(ctx context.Context, done string, added, removed []string) string {
	covering := map[string]bool{} // server -> it covers a new name
	for i, name := range slices.Concat(added, removed) {
		_, parent, _ := strings.Cut(name, ".")
		servers, err := queryStrings(ctx, d.Routes, `SELECT ifnull(p.server_name, '') FROM domains dm
			JOIN services s ON s.id = dm.service_id JOIN projects p ON p.id = s.project_id WHERE dm.kind = 'app' AND dm.name = '*.' || ?`, parent)
		if err != nil {
			d.Log.Warn("reading the servers with a wildcard failed", "err", err.Error())
			continue
		}
		for _, server := range servers {
			if !strings.EqualFold(server, done) {
				covering[server] = covering[server] || i < len(added)
			}
		}
	}
	var notices []string
	for server, isNew := range covering {
		err := d.refreshServer(ctx, server)
		if err == nil {
			continue
		}
		d.Log.Warn("a server with a wildcard did not take a domain change", "server", server, "err", agent.CleanText(err.Error(), 200))
		switch {
		case !isNew:
		case server == "":
			notices = append(notices, "The wildcard on this server has not taken this change yet and may answer for the name until it does. Use Try again.")
		default:
			name := agent.CleanText(server, 64)
			notices = append(notices, "The wildcard on "+name+" has not taken this change yet and may answer for the name until it does. Use Check now on "+name+".")
		}
	}
	slices.Sort(notices)
	return strings.Join(notices, " ")
}

// refreshServer sends a server's list if it differs from what it holds.
func (d *svcDeps) refreshServer(ctx context.Context, server string) error {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), neighbourTimeout)
	defer cancel()
	if server == "" {
		d.ensureRoutes(ctx)
		return d.Routes.RefreshNoRetry(ctx)
	}
	if d.Servers == nil {
		return errors.New("servers are not available")
	}
	routes, lease, err := d.Servers.DomainRoutes(ctx, server)
	if err != nil {
		return err
	}
	defer lease.Release()
	return routes.RefreshNoRetry(WithLease(ctx, lease))
}
