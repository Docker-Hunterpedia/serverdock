package deploy

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/Docker-Hunterpedia/serverdock/internal/actions"
	"github.com/Docker-Hunterpedia/serverdock/internal/agent"
)

// Plan 0046, "The way back", said before it is confirmed: the old app comes back as it was,
// so what was changed on the new one since is named. Names only, never a value.

// tickChanged is the tick for what differs between the two apps.
const tickChanged = "changed"

// tickNamesStay is the tick for going back without giving the projects their names back.
const tickNamesStay = "names_stay"

// GoBackPlanIn names one of the two apps of a switched move.
type GoBackPlanIn struct {
	Service string `json:"service" doc:"<project>/<service>: the moved app, or the one it was moved from"`
}

// Validate implements actions.Validator.
func (in GoBackPlanIn) Validate() error {
	_, _, err := splitRef(in.Service)
	return err
}

// GoBackPlanOut is what a way back would do.
type GoBackPlanOut struct {
	Move    int64      `json:"move,omitempty"`
	Service string     `json:"service,omitempty" doc:"the app that gets the traffic back"`
	Moved   string     `json:"moved,omitempty" doc:"the app that is left"`
	From    string     `json:"from,omitempty" doc:"the server that is left"`
	To      string     `json:"to,omitempty" doc:"the server it goes back to"`
	Ready   bool       `json:"ready" doc:"nothing blocks it"`
	Blocks  []string   `json:"blocks"`
	Ticks   []MoveTick `json:"ticks" doc:"what moves.go_back needs in accept, by key"`
	Notes   []string   `json:"notes" doc:"to be shown before the confirmation"`
	// Domains and Covered are as in moves.plan, for the server the app goes back to.
	Domains []MoveDomain `json:"domains" doc:"each domain that goes back: how the old server has its certificate and what happens to its DNS record"`
	Covered []string     `json:"covered_names" doc:"names of apps on other servers that the old server could then get certificates for: send them back in accept_names"`
	Plan    string       `json:"plan,omitempty" doc:"give it to moves.go_back: it is refused with plan_changed when the plan is another one by then"`
}

// planBack is moves.back_plan.
func (d *svcDeps) planBack(ctx context.Context, _ actions.Call, in GoBackPlanIn) (GoBackPlanOut, error) {
	out := GoBackPlanOut{Blocks: []string{}, Ticks: []MoveTick{}, Notes: []string{}, Domains: []MoveDomain{}, Covered: []string{}}
	app, err := d.load(ctx, d.DB.R, in.Service)
	if err != nil {
		return out, err
	}
	m, err := judgeBack(ctx, d.DB.R, app.id)
	var blocked *actions.UserError
	if errors.As(err, &blocked) {
		out.Blocks = append(out.Blocks, blocked.Msg)
		return out, nil
	}
	if err != nil {
		return out, err
	}
	var gate []string
	if err := d.serverGate(ctx, m.from); err != nil {
		if !errors.As(err, &blocked) {
			return out, err
		}
		gate = []string{blocked.Msg}
	}
	out, err = d.backPlan(ctx, d.DB.R, m, d.serverAway(ctx, m), gate)
	if err != nil {
		return out, err
	}
	// What only the old server can say is not part of the value: go_back asks it again.
	if why := d.siteGate(ctx, m.fromServer, out.Domains); why != "" {
		out.Blocks, out.Ready = append(out.Blocks, why), false
	}
	return out, nil
}

// backPlan is the plan of the way back that m is. moves.go_back makes it again in its own
// transaction and compares the hash.
func (d *svcDeps) backPlan(ctx context.Context, q moveQuerier, m backMove, away bool, blocks []string) (GoBackPlanOut, error) {
	out := GoBackPlanOut{Blocks: append([]string{}, blocks...), Ticks: []MoveTick{}, Notes: []string{}, Domains: []MoveDomain{}, Covered: []string{}}
	server := serverShown(m.toServer)
	out.Move, out.Service, out.Moved, out.From, out.To = m.id, m.fromRef, m.toRef, server, serverShown(m.fromServer)
	if away {
		out.Ticks = append(out.Ticks, MoveTick{tickServerAway, agent.CleanText(server, 64) + " cannot be asked to stop the app. It may still run there until that server is back."})
	}
	if m.namesStay != "" {
		out.Ticks = append(out.Ticks, MoveTick{tickNamesStay, m.namesStay})
	}
	changed, err := d.backChanges(ctx, q, m)
	if err != nil {
		return out, err
	}
	if len(changed) > 0 {
		out.Ticks = append(out.Ticks, MoveTick{tickChanged, changedText(changed)})
	}
	out.Notes = append(out.Notes, fmt.Sprintf("What was changed on %s since %s stays there and is not in the old app.", server, m.upAt))
	if m.swapped && m.namesStay == "" {
		out.Notes = append(out.Notes, "The two projects get back the names they had before the move.")
	}
	if away {
		out.Notes = append(out.Notes, agent.CleanText(server, 64)+" still holds the app's variables and files: change the secrets in them.")
	}
	// The names go back with the app, under the same rules as on the way there.
	if m.to != 0 {
		names, why, err := d.judgeDomains(ctx, q, m.to, m.toServer, m.fromServer, true)
		if err != nil {
			return out, err
		}
		out.Domains = append(out.Domains, names...)
		out.Blocks = append(out.Blocks, why...)
		covered, err := d.coveredByMove(ctx, q, m.to, m.fromServer)
		if ue := (*actions.UserError)(nil); errors.As(err, &ue) {
			out.Blocks = append(out.Blocks, ue.Msg)
		} else if err != nil {
			return out, err
		}
		out.Covered = append(out.Covered, covered...)
	}
	var digest string
	if err := q.QueryRowContext(ctx, `SELECT COALESCE(repo_digest, '') FROM deploys WHERE id = ?`, m.fromDeploy).Scan(&digest); err != nil && !errors.Is(err, sql.ErrNoRows) {
		return out, err
	}
	out.Ready = len(out.Blocks) == 0
	out.Plan = shortHash(m.id, out.Service, out.Moved, m.fromServer, m.toServer, digest,
		m.fromPin.instance, m.fromPin.serial, m.toPin.instance, m.toPin.serial, out.Blocks, out.Ticks, out.Domains, out.Covered)
	return out, nil
}

// serverAway: unreachable, removed, enrolled again or another instance are handled alike.
func (d *svcDeps) serverAway(ctx context.Context, m backMove) bool {
	if m.toServer == "" {
		return false
	}
	err := samePin(ctx, d.DB.R, m.toServer, m.toPin)
	if err == nil && d.Gate != nil {
		err = d.Gate.Check(ctx, RemoteServer(m.toServer))
	}
	return err != nil
}

func changedText(changed []string) string {
	return "The old app comes back without what was changed since the move: " + strings.Join(changed, "; ") + "."
}

// backShared says the references of the app that is left are filled in now with other values
// than the version that comes back was deployed with (plan 0051).
func (d *svcDeps) backShared(ctx context.Context, q moveQuerier, m backMove) (bool, error) {
	var raw sql.NullString
	var env sql.NullInt64
	err := q.QueryRowContext(ctx, `SELECT p.snapshot_json, s.env_version_id FROM app_moves a JOIN deploys p ON p.id = a.from_deploy_id
		JOIN services s ON s.id = a.to_service_id WHERE a.id = ? AND s.id = ?`, m.id, m.to).Scan(&raw, &env)
	if errors.Is(err, sql.ErrNoRows) || err == nil && (!raw.Valid || !env.Valid) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	was, err := ParseSnapshot(raw.String)
	if err != nil {
		return false, nil // the other differences say what cannot be compared
	}
	now, _, err := currentSharedIDs(ctx, q, m.to)
	if err != nil {
		return false, err
	}
	_, doc, err := openEnvVersion(ctx, q, d.Box, m.to, env.Int64)
	if err != nil {
		return false, nil // "the variables cannot be compared" is already said
	}
	return hasRefs(doc.Vars) && sharedRefsDiffer(ctx, q, d.Box, doc.Vars, was.sharedIDs(), now), nil
}

// backChanges names what differs between the app that is left and the one that comes back.
// What cannot be compared is named too.
func (d *svcDeps) backChanges(ctx context.Context, q moveQuerier, m backMove) ([]string, error) {
	var out []string
	if m.to == 0 {
		return []string{"the moved app is gone, so nothing can be compared"}, nil
	}
	diff := func(what string, old, now map[string]string) {
		var added, removed, other []string
		for k, v := range now {
			if was, ok := old[k]; !ok {
				added = append(added, k)
			} else if was != v {
				other = append(other, k)
			}
		}
		for k := range old {
			if _, ok := now[k]; !ok {
				removed = append(removed, k)
			}
		}
		for _, l := range []struct {
			how   string
			names []string
		}{{"added", added}, {"removed", removed}, {"changed", other}} {
			if len(l.names) == 0 {
				continue
			}
			slices.Sort(l.names)
			more := ""
			if n := len(l.names) - 10; n > 0 {
				l.names, more = l.names[:10], fmt.Sprintf(" and %d more", n)
			}
			for i, n := range l.names {
				l.names[i] = agent.CleanText(n, 128)
			}
			out = append(out, what+" "+l.how+": "+strings.Join(l.names, ", ")+more)
		}
	}

	var vars, files [2]map[string]string
	var image, digest, closed [2]string
	for i, id := range []int64{m.from, m.to} {
		var env, file sql.NullInt64
		if err := q.QueryRowContext(ctx, `SELECT env_version_id, file_version_id, image_ref, maintenance || ':' || COALESCE(maintenance_message, '') FROM services WHERE id = ?`, id).
			Scan(&env, &file, &image[i], &closed[i]); err != nil {
			return nil, err
		}
		vars[i], files[i] = map[string]string{}, map[string]string{}
		if env.Valid {
			_, doc, err := openEnvVersion(ctx, q, d.Box, id, env.Int64)
			if err != nil {
				vars[i] = nil
			} else {
				for _, v := range doc.Vars {
					vars[i][v.Name] = fmt.Sprint(v.Secret, v.Ref, v.Value)
				}
			}
		}
		if file.Valid {
			_, list, err := openFileVersion(ctx, q, d.Box, id, file.Int64)
			if err != nil {
				files[i] = nil
			} else {
				for _, f := range list {
					files[i][f.Path] = fmt.Sprint(f.Mode, f.Secret, f.Content)
				}
			}
		}
	}
	// The version the old app goes back to, and the one that runs now.
	for i, query := range []string{
		`SELECT COALESCE(repo_digest, '') FROM deploys WHERE id = (SELECT from_deploy_id FROM app_moves WHERE id = ?)`,
		`SELECT COALESCE(repo_digest, '') FROM deploys WHERE id = (SELECT s.active_deploy_id FROM app_moves m JOIN services s ON s.id = m.to_service_id WHERE m.id = ?)`,
	} {
		var d string
		if err := q.QueryRowContext(ctx, query, m.id).Scan(&d); err != nil && !errors.Is(err, sql.ErrNoRows) {
			return nil, err
		}
		_, digest[i], _ = strings.Cut(d, "@")
	}
	if vars[0] == nil || vars[1] == nil {
		out = append(out, "the variables cannot be compared")
	} else {
		diff("variables", vars[0], vars[1])
	}
	differ, err := d.backShared(ctx, q, m)
	if err != nil {
		return nil, err
	}
	if differ {
		out = append(out, "shared variables")
	}
	if files[0] == nil || files[1] == nil {
		out = append(out, "the config files cannot be compared")
	} else {
		diff("config files", files[0], files[1])
	}
	for _, t := range []struct {
		what, table, key string
		skip             []string
	}{
		{"scheduled jobs", "cron_jobs", "name", []string{"id", "enabled", "next_at", "created_at", "updated_at"}},
		{"volumes", "(SELECT * FROM service_volumes WHERE kind = 'volume' AND detached_at IS NULL)", "name", []string{"id", "part", "created_at"}},
		{"redirects", "path_redirects", "path", []string{"id", "created_at"}},
		{"logins", "site_logins", "username", []string{"id", "created_at", "updated_at"}},
		{"protection rules", "guard_rules", "name", []string{"id", "created_at", "updated_at"}},
		{"protection settings", "app_guard", "", []string{"version", "created_at", "updated_at"}},
		// The status token goes with the app at the switch and back again: it is no change.
		{"source", "git_sources", "", []string{"auto_deploy", "status_provider", "status_credential_id", "created_at", "updated_at",
			"repo_id", "check_at", "check_commit", "check_result", "repo_warning", "repo_warning_at", "push_proven_at", "seen_sha"}},
	} {
		var rows [2]map[string]string
		for i, id := range []int64{m.from, m.to} {
			var err error
			if rows[i], err = serviceRows(ctx, q, t.table, t.key, id, t.skip); err != nil {
				return nil, err
			}
		}
		switch {
		case t.key != "":
			diff(t.what, rows[0], rows[1])
		case rows[0][""] != rows[1][""]:
			out = append(out, "the "+t.what)
		}
	}
	settings, err := changedSettings(ctx, q, m.from, m.to)
	if err != nil {
		return nil, err
	}
	if len(settings) > 0 {
		out = append(out, "the settings: "+strings.Join(settings, ", "))
	}
	if closed[0] != closed[1] {
		out = append(out, "the maintenance page")
	}
	if image[0] != image[1] {
		out = append(out, "the image")
	}
	if digest[0] != "" && digest[1] != "" && digest[0] != digest[1] {
		out = append(out, "the version that runs")
	}
	return out, nil
}

// copiedSettings are the columns of services that cloneService copies, as a person knows them.
var copiedSettings = []struct{ column, name string }{
	{"container_port", "port"}, {"health_kind", "health check"}, {"health_path", "health check path"}, {"health_timeout_s", "health check time"},
	{"health_passes", "health check passes"}, {"strategy", "deploy strategy"}, {"drain_s", "drain time"}, {"stop_grace_s", "stop time"},
	{"memory_mb", "memory limit"}, {"cpus_milli", "CPU limit"}, {"no_new_privileges", "privileges"}, {"command_json", "command"},
	{"run_json", "run options"}, {"keep_versions", "kept versions"}, {"before_deploy_json", "command before a deploy"},
	{"after_deploy_json", "command after a deploy"}, {"replicas", "replicas"}, {"processes_json", "processes"},
	{"static_json", "static site"}, {"config_file_off", "config file"},
}

func changedSettings(ctx context.Context, q moveQuerier, a, b int64) ([]string, error) {
	var cols []string
	for _, c := range copiedSettings {
		cols = append(cols, c.column)
	}
	var rows [2][]any
	for i, id := range []int64{a, b} {
		rows[i] = make([]any, len(cols))
		into := make([]any, len(cols))
		for j := range into {
			into[j] = &rows[i][j]
		}
		if err := q.QueryRowContext(ctx, `SELECT `+strings.Join(cols, ", ")+` FROM services WHERE id = ?`, id).Scan(into...); err != nil {
			return nil, err
		}
	}
	var out []string
	for j, c := range copiedSettings {
		if fmt.Sprint(rows[0][j]) != fmt.Sprint(rows[1][j]) {
			out = append(out, c.name)
		}
	}
	return out, nil
}

// serviceRows are a service's rows of table by their key column ("": there is one), each
// with every column but service_id and skip.
func serviceRows(ctx context.Context, q moveQuerier, table, key string, service int64, skip []string) (map[string]string, error) {
	rows, err := q.QueryContext(ctx, `SELECT * FROM `+table+` WHERE service_id = ?`, service)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	cols, err := rows.Columns()
	if err != nil {
		return nil, err
	}
	out := map[string]string{}
	for rows.Next() {
		vals := make([]any, len(cols))
		into := make([]any, len(cols))
		for i := range vals {
			into[i] = &vals[i]
		}
		if err := rows.Scan(into...); err != nil {
			return nil, err
		}
		name, rest := "", strings.Builder{}
		for i, c := range cols {
			if c == key {
				name = fmt.Sprint(vals[i])
			}
			if c != "service_id" && !slices.Contains(skip, c) {
				fmt.Fprintf(&rest, "%q=%v;", c, vals[i])
			}
		}
		out[name] = rest.String()
	}
	return out, rows.Err()
}
