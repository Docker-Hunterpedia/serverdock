package previews

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"strings"

	"golang.org/x/net/publicsuffix"

	"github.com/Docker-Hunterpedia/serverdock/internal/actions"
	"github.com/Docker-Hunterpedia/serverdock/internal/agent"
)

// Where previews may stand: the cookies their addresses can reach, and the server they run
// on (plan 0045, "Addresses" and "Own branches and forks").

// querier is what both the database and a transaction give.
type querier interface {
	QueryContext(context.Context, string, ...any) (*sql.Rows, error)
	QueryRowContext(context.Context, string, ...any) *sql.Row
}

// SharedSite is the name of the panel's or an app's domain that shares its registrable
// domain with baseDomain, so that code of a preview there can read and set its cookies; ""
// when there is none. Previews' own names and the wildcard that serves them do not count.
// 45-B asks it again at each approval of a fork.
func SharedSite(ctx context.Context, q querier, baseDomain string) (string, error) {
	site, err := publicsuffix.EffectiveTLDPlusOne(baseDomain)
	if err != nil {
		return "", actions.InvalidInput("%s is not a name under a domain of your own", baseDomain)
	}
	rows, err := q.QueryContext(ctx, `SELECT d.name FROM domains d LEFT JOIN services s ON s.id = d.service_id
		WHERE d.service_id IS NULL OR s.project_id NOT IN (SELECT project_id FROM previews WHERE project_id IS NOT NULL)
		ORDER BY d.kind DESC, d.name`)
	if err != nil {
		return "", err
	}
	defer rows.Close()
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			return "", err
		}
		if name == "*."+baseDomain {
			continue
		}
		if theirs, err := publicsuffix.EffectiveTLDPlusOne(strings.TrimPrefix(name, "*.")); err == nil && theirs == site {
			return name, nil
		}
	}
	return "", rows.Err()
}

// serverInfo is the last facts an enrolled server's agent reported (zero when none).
func serverInfo(raw sql.NullString) agent.ServerInfoResult {
	var info agent.ServerInfoResult
	if raw.Valid && json.Unmarshal([]byte(raw.String), &info) != nil {
		return agent.ServerInfoResult{}
	}
	return info
}

// checkServer refuses a server previews cannot run on. For forks it has to be a builder
// that holds nothing else and is no other machine of this installation. It answers the
// server's name as stored.
func checkServer(ctx context.Context, q querier, name, panelDockerID string, forks bool) (string, error) {
	var stored, state string
	var raw sql.NullString
	err := q.QueryRowContext(ctx, `SELECT name, state, info_json FROM servers WHERE name = ?`, name).Scan(&stored, &state, &raw)
	if errors.Is(err, sql.ErrNoRows) {
		return "", actions.NotFound("no server %s", name)
	}
	if err != nil {
		return "", err
	}
	if state != "enrolled" {
		return "", actions.Conflict("server %s is not enrolled", stored)
	}
	if !forks {
		return stored, nil
	}
	info := serverInfo(raw)
	for _, c := range []struct{ capability, what string }{
		{agent.CapBuild, "is not a builder (run serverdock-agent builder on there)"},
		{agent.CapImage, "cannot take an image (update its agent)"},
		{agent.CapProxy, "has no proxy, so a preview there would have no address"},
	} {
		if !info.HasCap(c.capability) {
			return "", actions.Conflict("server %s cannot be the server for forks: it %s", stored, c.what)
		}
	}
	var other string
	err = q.QueryRowContext(ctx, `SELECT name FROM projects WHERE server_name = ? AND id NOT IN (SELECT project_id FROM previews WHERE project_id IS NOT NULL) ORDER BY name`, stored).Scan(&other)
	if err == nil {
		return "", actions.Conflict("server %s cannot be the server for forks: it holds project %s", stored, other)
	} else if !errors.Is(err, sql.ErrNoRows) {
		return "", err
	}
	var builder bool
	if err := q.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM meta WHERE key IN ('build.server.amd64', 'build.server.arm64') AND value = ? COLLATE NOCASE)`, stored).Scan(&builder); err != nil {
		return "", err
	}
	if builder {
		return "", actions.Conflict("server %s cannot be the server for forks: it is a default builder", stored)
	}
	// Equal ids refuse; without an id nothing shows that it is another machine.
	id := info.DockerID
	if id == "" || panelDockerID == "" {
		return "", actions.Conflict("server %s cannot be the server for forks: whether it is a machine of its own cannot be told (update its agent and wait for it to report)", stored)
	}
	const same = " (a cloned machine shares Docker's id: delete /var/lib/docker/engine-id on the clone and restart Docker)"
	if id == panelDockerID {
		return "", actions.Conflict("server %s cannot be the server for forks: it is the machine of the panel%s", stored, same)
	}
	rows, err := q.QueryContext(ctx, `SELECT name, info_json FROM servers WHERE name <> ? AND state = 'enrolled' ORDER BY name`, stored)
	if err != nil {
		return "", err
	}
	defer rows.Close()
	for rows.Next() {
		var n string
		var r sql.NullString
		if err := rows.Scan(&n, &r); err != nil {
			return "", err
		}
		if serverInfo(r).DockerID == id {
			return "", actions.Conflict("server %s cannot be the server for forks: it is the same machine as %s%s", stored, n, same)
		}
	}
	return stored, rows.Err()
}
