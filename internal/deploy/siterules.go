package deploy

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"strconv"

	"github.com/Docker-Hunterpedia/serverdock/internal/agentops"
	"github.com/Docker-Hunterpedia/serverdock/internal/proxyspec"
)

// Site rules (plan 0037): the maintenance page, the logins and the path redirects of an app,
// on their way from the database to a server's proxy. They are values of the proxy's own
// table, so changing one never loads a configuration.

// ruleSet is the rules of one server's apps: each app that has any is in list once, and at
// holds its 1-based place there (a service that is not in at has none).
type ruleSet struct {
	list []proxyspec.SiteRules
	at   map[int64]int
}

// hash is "" for no rules, so an install that uses none sends exactly what it sent before.
func (s ruleSet) hash() string {
	if len(s.list) == 0 {
		return ""
	}
	raw, _ := json.Marshal(s.list) // plain structs of strings and bools: never fails
	sum := sha256.Sum256(raw)
	return "|" + hex.EncodeToString(sum[:])
}

// size is what the rules take in a request to the agent.
func (s ruleSet) size() int {
	raw, _ := json.Marshal(s.list)
	return len(raw)
}

// StoppedPageMessage is what a visitor of a stopped service is told (with status 503).
const StoppedPageMessage = "This service is stopped"

// loadRules reads the rules of every app on one server ("" is this one), in a fixed order.
func loadRules(ctx context.Context, q queryer, server string) (ruleSet, error) {
	return readRules(ctx, q, server, true)
}

// readRules is loadRules; with stops false it is the rules as they are while every app runs,
// which is what the size limit is measured on: a stopped app's short 503 rule would let rules
// be saved that no longer fit once it is started.
func readRules(ctx context.Context, q queryer, server string, stops bool) (ruleSet, error) {
	by := map[int64]*proxyspec.SiteRules{}
	var order []int64
	get := func(id int64) *proxyspec.SiteRules {
		if by[id] == nil {
			by[id] = &proxyspec.SiteRules{}
			order = append(order, id)
		}
		return by[id]
	}
	const on = ` JOIN projects p ON p.id = s.project_id WHERE ifnull(p.server_name, '') = ? COLLATE NOCASE`
	each := func(query string, scan func(*sql.Rows) error) error {
		rows, err := q.QueryContext(ctx, query, server)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			if err := scan(rows); err != nil {
				return err
			}
		}
		return rows.Err()
	}
	err := errors.Join(
		each(`SELECT s.id, s.maintenance_message FROM services s`+on+` AND s.maintenance = 1 ORDER BY s.id`, func(rows *sql.Rows) error {
			var id int64
			var msg string
			if err := rows.Scan(&id, &msg); err != nil {
				return err
			}
			r := get(id)
			r.Maintenance, r.Message = true, msg
			return nil
		}),
		each(`SELECT l.service_id, l.username, l.password_hash FROM site_logins l JOIN services s ON s.id = l.service_id`+on+` ORDER BY l.service_id, l.username`, func(rows *sql.Rows) error {
			var id int64
			var l proxyspec.Login
			if err := rows.Scan(&id, &l.User, &l.Hash); err != nil {
				return err
			}
			get(id).Logins = append(get(id).Logins, l)
			return nil
		}),
		each(`SELECT x.service_id, x.path, x.target, x.permanent FROM path_redirects x JOIN services s ON s.id = x.service_id`+on+` ORDER BY x.service_id, x.id`, func(rows *sql.Rows) error {
			var id int64
			var r proxyspec.Redirect
			var permanent int
			if err := rows.Scan(&id, &r.From, &r.To, &permanent); err != nil {
				return err
			}
			r.Permanent = permanent == 1
			get(id).Redirects = append(get(id).Redirects, r)
			return nil
		}),
	)
	// Plan 0052: a stopped service answers 503, sent as the maintenance rule that every
	// agent knows. It wins over the app's own text, login and redirects. While the Stop job
	// still waits (a backup runs) the app runs, so its own rules hold until the job starts.
	stopped := each(`SELECT s.id FROM services s`+on+` AND s.stopped_at IS NOT NULL AND `+strconv.FormatBool(stops)+`
		AND NOT `+restoredStop+`
		AND NOT EXISTS (SELECT 1 FROM jobs j WHERE j.lock_key = 'service:' || s.id AND j.kind = 'service_stop' AND j.state = 'queued') ORDER BY s.id`,
		func(rows *sql.Rows) error {
			var id int64
			if err := rows.Scan(&id); err != nil {
				return err
			}
			*get(id) = proxyspec.SiteRules{Maintenance: true, Message: StoppedPageMessage}
			return nil
		})
	if err = errors.Join(err, stopped); err != nil {
		return ruleSet{}, err
	}
	out := ruleSet{at: map[int64]int{}}
	for _, id := range order {
		out.list = append(out.list, *by[id])
		out.at[id] = len(out.list)
	}
	return out, nil
}

// withoutRules is a for an agent that does not know site rules (it refuses a request with
// them). It fails closed: an app that is protected or closed for maintenance is not served
// there at all until the agent is upgraded; its redirects are left out.
func withoutRules(a agentops.ApplyArgs) agentops.ApplyArgs {
	page := func(rules int) string {
		if rules < 1 || rules > len(a.Rules) {
			return ""
		}
		switch r := a.Rules[rules-1]; {
		case len(r.Logins) > 0:
			return agentops.PageNotRunning
		case r.Maintenance:
			return agentops.PageMaintenance
		}
		return ""
	}
	routes := append([]agentops.Route(nil), a.Routes...)
	for i := range routes {
		if p := page(routes[i].Rules); p != "" {
			routes[i].Upstream, routes[i].Page = "", p
		}
		routes[i].Rules = 0
	}
	domains := append([]agentops.DomainSpec(nil), a.Domains...)
	for i := range domains {
		if p := page(domains[i].Rules); p != "" {
			domains[i].Upstream, domains[i].Page = "", p
		}
		domains[i].Rules, domains[i].Redirect = 0, nil
	}
	a.Routes, a.Domains, a.Rules = routes, domains, nil
	return a
}
