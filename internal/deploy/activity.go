package deploy

import (
	"context"
	"database/sql"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/actions"
	"github.com/Docker-Hunterpedia/serverdock/internal/agent"
	"github.com/Docker-Hunterpedia/serverdock/internal/audit"
	"github.com/Docker-Hunterpedia/serverdock/internal/auth"
	"github.com/Docker-Hunterpedia/serverdock/internal/store"
)

// activity.recent (plan 0016 D15 to D17, D21): a short, redacted list of what happened
// on this server, for the Overview. Admin scope; not AuditRead, so reading it writes no
// audit row (loading the Overview never adds activity).
//
// Two sources are merged by time, newest first, at most activityMax items:
//   - the last activityDeploys rows of the deploys table;
//   - audit rows of a fixed allowlist of actions, read from a bounded window of the
//     newest activityWindow ids (id > head - 500, by primary key).
//
// The audit query selects id, ts, actor_kind, actor_id, action, target, phase and result.
// It never selects args_json or error, so no secret, environment value, token, address
// or error text can reach the output, whatever a row holds. A subject is a target that
// passed the character allowlist below, or it is dropped.
//
// The allowlisted actions and what their target holds (checked in code, plan 0016 step 4):
//
//	auth.login (outcome ok), auth.login_password (outcome ok or denied), auth.login (denied)
//	                                      the user name: never shown
//	auth.logout                           the user name: never shown
//	auth.password_change, auth.totp_reenroll_confirm, auth.recovery_regenerate
//	                                      a fixed word ("password", "totp", "recovery_codes"): not shown
//	auth.sessions_revoke                  "all_others" or a session's public id: not shown
//	tokens.create                         the token's name (validated): shown if it passes the allowlist
//	tokens.revoke                         the numeric token id: not shown
//	projects.clone, services.create, services.delete, services.env_set, services.files_set, services.set_resources, services.set_volumes,
//	services.set_source, services.set_processes, services.set_public_port, services.restart, services.rollback
//	                                      <project>/<service> (validated names)
//	domains.add, domains.remove, domains.move, domains.use_certificate, domains.record_cert_event
//	                                      the domain name (validated)
//	certificates.add, certificates.replace, certificates.delete
//	                                      the certificate name (validated)
//	certificates.moved                    a fixed word: not shown
//	internal_ca.create, .replace, .remove, .confirm
//	                                      the authority's name: shown if it passes the allowlist
//	internal_ca.confirm_server            the server's name (validated)
//	domains.use_internal_ca               the domain name (validated)
//	panel.set_domain, panel.set_keep_ip, acme.set, system.docker_ack
//	                                      a fixed word: not shown
//	registries.set, registries.delete     the registry host (validated)
//	system.lifecycle_recorded             "<kind> <version>" (validated by the installer's own patterns)
//	system.restart_recorded               "<docker|server|docker_connection> <RFC 3339>" or, when the time of the restart was not
//	                                      known, "<kind> noticed <RFC 3339>": parsed strictly, shown as a kind and a time
//	system.restart_check                  "<docker|server|docker_connection> <number of services that did not come back>" or
//	                                      "<kind> docker_down"
//	databases.load, volumes.load          the service (validated)
//	environments.create, .set, .delete    the project's name (validated)
//	members.invite, .set_role, .remove    a user name or an id: not shown
//	auth.join (outcome ok)                the name the person was invited with: shown
//
// Deploy-job audit rows are not read (the deploys table is the source for deploys).
// activityActionList is the allowlist as an SQL list (a cheap cut in the window query).
// It is written out, not built at load; a test checks it equals activityAudit plus the
// two sign-in actions.
const activityActionList = `'auth.login','auth.login_password','auth.logout','auth.password_change','auth.totp_reenroll_confirm','auth.recovery_regenerate','auth.sessions_revoke',` +
	`'projects.clone','tokens.create','tokens.revoke','services.create','services.delete','services.env_set','services.files_set','services.set_resources','services.set_volumes','services.set_source','services.set_config_file','services.set_processes',` +
	`'services.set_public_port','ports.set','ports.close','ports.confirm','databases.open_access','databases.close_access','services.restart','services.stop','services.start','services.lock_deploys','services.unlock_deploys','services.rollback','domains.add','domains.remove','domains.move','domains.set_certificate','certificates.add','certificates.replace','certificates.delete','domains.use_certificate','certificates.moved','domains.record_cert_event','internal_ca.create','internal_ca.replace','internal_ca.remove','internal_ca.confirm_server','internal_ca.confirm','domains.use_internal_ca',` +
	`'panel.set_domain','panel.set_keep_ip','acme.set','registries.set','registries.delete','system.docker_ack','system.lifecycle_recorded','system.restart_recorded','system.restart_check',` +
	`'environments.create','environments.set','environments.delete','projects.delete','members.invite','members.set_role','members.remove','auth.join',` +
	`'terminal.open','terminal.open_host','terminal.end','explorer.enable','explorer.disable','push.subscribe','push.remove','servers.remove',` +
	`'state.restore_started','state.restore_recorded','state.restore_returned','databases.load','volumes.load'`

const (
	activityMax     = 20
	activityDeploys = 10
	activityWindow  = 500
	subjectMax      = 128

	// activityHeadSQL and activityWindowSQL are the two audit queries; a test runs
	// EXPLAIN QUERY PLAN on both. Both are by primary key.
	activityHeadSQL   = `SELECT COALESCE(MAX(id), 0) FROM audit_log`
	activityWindowSQL = `SELECT id, ts, actor_kind, actor_id, action, target, phase, result
		FROM audit_log WHERE id > ? AND phase IN ('outcome', 'denied') AND action IN (` + activityActionList + `) ORDER BY id DESC`
	activityDeploysSQL = `SELECT p.name, s.name, d.number, d.kind, d.status, COALESCE(d.finished_at, d.created_at), a.number, d.actor_kind, d.actor_id, d.reason_code
		FROM deploys d
		JOIN services s ON s.id = d.service_id
		JOIN projects p ON p.id = s.project_id
		LEFT JOIN deploys a ON a.id = s.active_deploy_id
		ORDER BY d.id DESC LIMIT 10` // activityDeploys
)

// plainName reports whether s is made only of the characters of the names ServerDock
// validates (services, domains, registry hosts, token names, "upgrade 1.2.3"), starting
// with a letter or digit.
func plainName(s string) bool {
	for i := 0; i < len(s); i++ {
		c := s[i]
		switch {
		case c >= 'a' && c <= 'z', c >= 'A' && c <= 'Z', c >= '0' && c <= '9':
		case i > 0 && strings.IndexByte("._:/@+ -", c) >= 0:
		default:
			return false
		}
	}
	return s != ""
}

// ActivityItem is one entry of Recent activity.
type ActivityItem struct {
	Kind         string `json:"kind" doc:"what happened: deploy, signed_in, sign_in_step_old (an older record that may be only the password step), sign_in_incomplete (password accepted, second factor not completed), sign_in_refused, signed_out, password_changed, authenticator_reset, recovery_codes_regenerated, sessions_revoked, token_created, token_revoked, project_cloned, service_created, service_deleted, environment_changed, files_changed, resources_changed, volumes_changed, source_changed, processes_changed, public_port_changed, port_opened (also a change of an open one), port_closed, port_confirmed, database_access_opened, database_access_closed, service_restarted, service_stopped, service_started, deploys_locked, deploys_unlocked, service_rolled_back, domain_added, domain_removed, domain_moved, certificate_uploaded, certificate_added, certificate_replaced, certificate_deleted, certificate_used, certificates_moved, certificate_event, internal_ca_created, internal_ca_replaced, internal_ca_removed, internal_ca_server_confirmed, internal_ca_confirmed, internal_ca_used, panel_domain_changed, keep_ip_changed, acme_changed, registry_saved, registry_deleted, docker_acknowledged, lifecycle, docker_restarted, docker_reconnected, server_restarted restart_checked, restart_docker_down, environment_added, environment_set, environment_deleted, project_deleted, person_invited, person_joined, role_changed, person_removed, terminal_opened, server_shell_opened, terminal_ended, explorer_enabled, explorer_disabled, device_added, device_removed, server_removed, restore_started, restored, restore_returned, database_loaded or files_loaded"`
	At           string `json:"at" doc:"when, RFC 3339 UTC"`
	Subject      string `json:"subject,omitempty" doc:"the service, domain, registry host or token name; absent when the record has none worth showing (never a typed user name)"`
	Result       string `json:"result" doc:"ok, failed, refused or incomplete"`
	By           string `json:"by" doc:"you (your own), user (another person), api_token, serverdock, anonymous, password_only (a password was accepted and no second factor followed) or unknown (an older record)"`
	ByName       string `json:"by_name,omitempty" doc:"for user and api_token: who, for example alice, bob (removed) or alice, token ci"`
	TimeUnknown  bool   `json:"time_unknown,omitempty" doc:"docker_restarted, docker_reconnected, server_restarted: the time of the restart was not known, so at is when ServerDock noticed it"`
	Count        int    `json:"count,omitempty" doc:"sign_in_refused: at least this many refused sign-ins (rows past the denied limiter's cap are not counted); restart_checked: services that did not come back healthy"`
	Number       int    `json:"number,omitempty" doc:"deploy only: the deploy's number"`
	DeployKind   string `json:"deploy_kind,omitempty" doc:"deploy only: deploy, redeploy or rollback"`
	Status       string `json:"status,omitempty" doc:"deploy only: queued, running, succeeded, failed, cancelled or superseded"`
	ReasonCode   string `json:"reason_code,omitempty" doc:"deploy only: the fixed code a failed deploy ended with (for example health_timeout or pull_failed), never free text"`
	ActiveNumber int    `json:"active_number,omitempty" doc:"deploy only: the number of the deploy that is serving now, absent when none"`
}

// ActivityRecentOut is the output of activity.recent.
type ActivityRecentOut struct {
	Items []ActivityItem `json:"items" doc:"at most 20, newest first"`
}

// ActivityDeps are what activity.recent needs.
type ActivityDeps struct {
	DB  *store.Store
	Now func() time.Time
}

// auditKind maps an allowlisted action to its item kind. showSubject says whether its
// target is a name worth showing.
type auditKind struct {
	kind        string
	showSubject bool
}

var activityAudit = map[string]auditKind{
	"databases.load":             {"database_loaded", true},
	"volumes.load":               {"files_loaded", true},
	"auth.logout":                {"signed_out", false},
	"auth.password_change":       {"password_changed", false},
	"auth.totp_reenroll_confirm": {"authenticator_reset", false},
	"auth.recovery_regenerate":   {"recovery_codes_regenerated", false},
	"auth.sessions_revoke":       {"sessions_revoked", false},
	"state.restore_started":      {"restore_started", false},
	"state.restore_recorded":     {"restored", false},
	"state.restore_returned":     {"restore_returned", false},
	"tokens.create":              {"token_created", true},
	"tokens.revoke":              {"token_revoked", false},
	"projects.clone":             {"project_cloned", true},
	"services.create":            {"service_created", true},
	"services.delete":            {"service_deleted", true},
	"services.env_set":           {"environment_changed", true},
	"services.files_set":         {"files_changed", true},
	"services.set_resources":     {"resources_changed", true},
	"services.set_volumes":       {"volumes_changed", true},
	"services.set_source":        {"source_changed", true},
	"services.set_config_file":   {"source_changed", true},
	"services.set_processes":     {"processes_changed", true},
	"services.set_public_port":   {"public_port_changed", true},
	"ports.set":                  {"port_opened", true},
	"ports.close":                {"port_closed", true},
	"ports.confirm":              {"port_confirmed", true},
	"databases.open_access":      {"database_access_opened", true},
	"databases.close_access":     {"database_access_closed", true},
	"services.restart":           {"service_restarted", true},
	"services.stop":              {"service_stopped", true},
	"services.lock_deploys":      {"deploys_locked", true},
	"services.unlock_deploys":    {"deploys_unlocked", true},
	"services.start":             {"service_started", true},
	"services.rollback":          {"service_rolled_back", true},
	"domains.add":                {"domain_added", true},
	"domains.remove":             {"domain_removed", true},
	"domains.move":               {"domain_moved", true},
	"domains.set_certificate":    {"certificate_uploaded", true}, // removed in plan 0027; its old rows keep their label
	"certificates.add":           {"certificate_added", true},
	"certificates.replace":       {"certificate_replaced", true},
	"certificates.delete":        {"certificate_deleted", true},
	"domains.use_certificate":    {"certificate_used", true},
	"certificates.moved":         {"certificates_moved", false}, // the one-time move at start (system actor)
	"domains.record_cert_event":  {"certificate_event", true},
	"internal_ca.create":         {"internal_ca_created", true},
	"internal_ca.replace":        {"internal_ca_replaced", true},
	"internal_ca.remove":         {"internal_ca_removed", true},
	"internal_ca.confirm_server": {"internal_ca_server_confirmed", true},
	"internal_ca.confirm":        {"internal_ca_confirmed", true},
	"domains.use_internal_ca":    {"internal_ca_used", true},
	"panel.set_domain":           {"panel_domain_changed", false},
	"panel.set_keep_ip":          {"keep_ip_changed", false},
	"acme.set":                   {"acme_changed", false},
	"registries.set":             {"registry_saved", true},
	"registries.delete":          {"registry_deleted", true},
	"system.docker_ack":          {"docker_acknowledged", false},
	"system.lifecycle_recorded":  {"lifecycle", true},
	// The restart watch (plan 0023 D7). The kind comes from the target, parsed strictly.
	"system.restart_recorded": {"docker_restarted", false},
	"system.restart_check":    {"restart_checked", false},
	"environments.create":     {"environment_added", true},
	"environments.set":        {"environment_set", true},
	"environments.delete":     {"environment_deleted", true},
	"projects.delete":         {"project_deleted", true},
	"members.invite":          {"person_invited", false},
	"members.set_role":        {"role_changed", false},
	"members.remove":          {"person_removed", false},
	"auth.join":               {"person_joined", true},
	// Plan 0047: shells, the data explorer, phones and removed servers.
	"terminal.open":      {"terminal_opened", true},
	"terminal.open_host": {"server_shell_opened", true},
	"terminal.end":       {"terminal_ended", true},
	"explorer.enable":    {"explorer_enabled", true},
	"explorer.disable":   {"explorer_disabled", true},
	"push.subscribe":     {"device_added", false},
	"push.remove":        {"device_removed", false},
	"servers.remove":     {"server_removed", true},
}

const (
	actLogin         = "auth.login"
	actLoginPassword = "auth.login_password"
)

// RegisterActivityRecent registers activity.recent (admin scope, read risk).
func RegisterActivityRecent(r *actions.Registry, deps ActivityDeps) {
	if deps.Now == nil {
		deps.Now = time.Now
	}
	a := &activity{ActivityDeps: deps}
	actions.Register(r, actions.Def[actions.None, ActivityRecentOut]{
		Name: "activity.recent", Summary: "A short list of recent activity for the Overview: the last deploys and a fixed set of changes from the audit log (at most 20 items, newest first). It never contains arguments, error text or addresses. Admin only.",
		Risk: actions.RiskRead, Scope: actions.ScopeAdmin,
		Execute: func(ctx context.Context, c actions.Call, _ actions.None) (ActivityRecentOut, error) {
			return a.recent(ctx, c.Actor)
		},
	})
}

type activity struct{ ActivityDeps }

type timedItem struct {
	ActivityItem
	t  time.Time
	id int64 // audit id; 0 for a deploy
}

type auditRow struct {
	id                                 int64
	t                                  time.Time
	actorKind, actorID, action, target string
	phase, result                      string
}

// whoFunc says who did something, as the caller sees it: "you" for their own.
type whoFunc func(actorKind, actorID string) (by, name string)

func who(ctx context.Context, q *sql.DB, caller actions.Actor) whoFunc {
	names := auth.ActorNames(ctx, q)
	return func(kind, id string) (string, string) {
		id = strings.TrimPrefix(id, "user:")
		if kind == string(caller.Kind()) && id == caller.ID() && (kind == "user" || kind == "token") {
			return "you", ""
		}
		switch b := by(kind); b {
		case "you": // another person's
			return "user", names(kind, id)
		case "api_token":
			return b, names(kind, id)
		default:
			return b, ""
		}
	}
}

func (a *activity) recent(ctx context.Context, caller actions.Actor) (ActivityRecentOut, error) {
	w := who(ctx, a.DB.R, caller)
	rows, err := a.auditWindow(ctx)
	if err != nil {
		return ActivityRecentOut{}, actions.Unavailable("could not read the recent activity")
	}
	split := a.loginSplit(ctx)
	items := a.auditItems(rows, split, w)
	deploys, err := a.deployItems(ctx, w)
	if err != nil {
		return ActivityRecentOut{}, actions.Unavailable("could not read the recent activity")
	}
	items = append(items, deploys...)
	sort.SliceStable(items, func(i, j int) bool {
		if !items[i].t.Equal(items[j].t) {
			return items[i].t.After(items[j].t)
		}
		return items[i].id > items[j].id
	})
	if len(items) > activityMax {
		items = items[:activityMax]
	}
	out := ActivityRecentOut{Items: make([]ActivityItem, 0, len(items))}
	for _, it := range items {
		out.Items = append(out.Items, it.ActivityItem)
	}
	return out, nil
}

// loginSplit reads the stored boundary. Missing, unreadable or not a positive number:
// no auth.login row counts as a finished sign-in.
func (a *activity) loginSplit(ctx context.Context) int64 {
	var v string
	if err := a.DB.R.QueryRowContext(ctx, `SELECT value FROM meta WHERE key = ?`, audit.LoginSplitKey).Scan(&v); err != nil {
		return 1<<63 - 1
	}
	n, err := strconv.ParseInt(v, 10, 64)
	if err != nil || n < 1 {
		return 1<<63 - 1
	}
	return n
}

func (a *activity) auditWindow(ctx context.Context) ([]auditRow, error) {
	var head int64
	if err := a.DB.R.QueryRowContext(ctx, activityHeadSQL).Scan(&head); err != nil {
		return nil, err
	}
	q, err := a.DB.R.QueryContext(ctx, activityWindowSQL, head-activityWindow)
	if err != nil {
		return nil, err
	}
	defer q.Close()
	var out []auditRow
	for q.Next() {
		var r auditRow
		var ts string
		if err := q.Scan(&r.id, &ts, &r.actorKind, &r.actorID, &r.action, &r.target, &r.phase, &r.result); err != nil {
			return nil, err
		}
		t, err := time.Parse(time.RFC3339Nano, ts)
		if err != nil {
			continue
		}
		r.t = t.UTC()
		out = append(out, r)
	}
	return out, q.Err()
}

func by(actorKind string) string {
	switch actorKind {
	case "user":
		return "you"
	case "token", "mcp":
		return "api_token"
	case "anonymous":
		return "anonymous"
	}
	return "serverdock"
}

func resultOf(r auditRow) string {
	switch {
	case r.phase == audit.PhaseDenied:
		return "refused"
	case r.result == audit.ResultOK:
		return "ok"
	}
	return "failed"
}

// subject cleans a target and keeps it only if it is a plain name.
func subject(s string) string {
	s = agent.CleanText(s, subjectMax+1)
	if len(s) > subjectMax || !plainName(s) { // too long: dropped, never cut
		return ""
	}
	return s
}

// reasonCode passes a deploy's reason code only if it looks like one of the fixed codes
// (lower-case letters, digits and underscores, at most 32): the column is written from
// constants, and this keeps free text out whatever it holds.
func reasonCode(s string) string {
	if s == "" || len(s) > 32 {
		return ""
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		if !(c >= 'a' && c <= 'z' || c >= '0' && c <= '9' || c == '_') {
			return ""
		}
	}
	return s
}

func at(t time.Time) string { return t.UTC().Format(time.RFC3339) }

// auditItems turns the window (newest first) into items.
func (a *activity) auditItems(rows []auditRow, split int64, w whoFunc) []timedItem {
	var items []timedItem
	now := a.Now()
	var logins, passwords []auditRow
	refused := 0
	var refusedAt auditRow
	for _, r := range rows {
		switch {
		case (r.action == actLogin || r.action == actLoginPassword) && r.phase == audit.PhaseDenied:
			if refused == 0 {
				refusedAt = r // the newest, as the rows come newest first
			}
			refused++
		case r.action == actLogin && r.phase == audit.PhaseOutcome && r.result == audit.ResultOK:
			logins = append(logins, r)
		case r.action == actLoginPassword && r.phase == audit.PhaseOutcome && r.result == audit.ResultOK:
			passwords = append(passwords, r)
		case r.phase == audit.PhaseOutcome:
			k, ok := activityAudit[r.action]
			// A join that did not finish named nobody who is here.
			if !ok || r.action == "auth.join" && r.result != audit.ResultOK {
				continue
			}
			it := ActivityItem{Kind: k.kind, At: at(r.t), Result: resultOf(r)}
			it.By, it.ByName = w(r.actorKind, r.actorID)
			t := r.t
			if r.action == "system.restart_recorded" || r.action == "system.restart_check" {
				var ok bool
				if it, t, ok = restartItem(r, it); !ok {
					continue // a target that does not parse drops the item
				}
				items = append(items, timedItem{it, t, r.id})
				continue
			}
			if k.showSubject {
				if r.action == "services.set_config_file" {
					r.target, _, _ = strings.Cut(r.target, " ") // the app; the switch and path follow
				}
				it.Subject = subject(r.target)
			}
			items = append(items, timedItem{it, r.t, r.id})
		}
	}
	// Pair each finished-looking auth.login with the password step before it (plan 0016
	// R1, review round 2). Oldest first, by id (ids are ordered even when the clock
	// steps); the time is used only for the pending-2FA lifetime bound. One password row
	// is consumed by one auth.login: the newest earlier unmatched one of the same actor.
	// An auth.login with none (an older record, or a downgrade) never counts as signed in.
	type pw struct {
		row  auditRow
		used bool
	}
	var steps []pw
	for i := len(passwords) - 1; i >= 0; i-- { // passwords are newest first
		steps = append(steps, pw{row: passwords[i]})
	}
	for i := len(logins) - 1; i >= 0; i-- { // oldest first
		l := logins[i]
		kind, byWho, byName := "sign_in_step_old", "unknown", ""
		if l.id >= split {
			for k := len(steps) - 1; k >= 0; k-- {
				p := &steps[k]
				if p.used || p.row.actorID != l.actorID || p.row.id >= l.id {
					continue
				}
				if l.t.Sub(p.row.t) <= auth.PendingTTL {
					p.used = true
					kind = "signed_in"
					byWho, byName = w(l.actorKind, l.actorID)
				}
				break // only the newest earlier unmatched row can pair
			}
		}
		items = append(items, timedItem{ActivityItem{Kind: kind, At: at(l.t), Result: "ok", By: byWho, ByName: byName}, l.t, l.id})
	}
	// A password step nothing paired with, once the pending-2FA lifetime is over (the
	// admin may still be typing the code before that). Only id, actor and time are read.
	for _, p := range steps {
		if !p.used && !now.Before(p.row.t.Add(auth.PendingTTL)) {
			items = append(items, timedItem{ActivityItem{Kind: "sign_in_incomplete", At: at(p.row.t), Result: "incomplete", By: "password_only"}, p.row.t, p.row.id})
		}
	}
	if refused > 0 {
		items = append(items, timedItem{ActivityItem{Kind: "sign_in_refused", At: at(refusedAt.t), Result: "refused", By: "anonymous", Count: refused}, refusedAt.t, refusedAt.id})
	}
	return items
}

var restartTarget = sync.OnceValue(func() [3]*regexp.Regexp {
	return [3]*regexp.Regexp{
		regexp.MustCompile(`^(docker|server|docker_connection) (noticed )?(\d{4}-\d{2}-\d{2}T\d{2}:\d{2}:\d{2}(?:Z|[+-]\d{2}:\d{2}))$`),
		regexp.MustCompile(`^(docker|server|docker_connection) (\d{1,4})$`),
		regexp.MustCompile(`^(docker|server|docker_connection) docker_down$`),
	}
})

// restartItem turns a restart row into its item. The time of system.restart_recorded is the
// event's, from the target, not the row's. It reports false when the target does not match.
func restartItem(r auditRow, it ActivityItem) (ActivityItem, time.Time, bool) {
	pats := restartTarget()
	if r.action == "system.restart_check" {
		if pats[2].MatchString(r.target) {
			it.Kind = "restart_docker_down"
			return it, r.t, true
		}
		m := pats[1].FindStringSubmatch(r.target)
		if m == nil {
			return it, r.t, false
		}
		n, _ := strconv.Atoi(m[2])
		it.Kind, it.Count = "restart_checked", n
		return it, r.t, true
	}
	m := pats[0].FindStringSubmatch(r.target)
	if m == nil {
		return it, r.t, false
	}
	t, err := time.Parse(time.RFC3339, m[3])
	if err != nil {
		return it, r.t, false
	}
	switch m[1] {
	case "docker":
		it.Kind = "docker_restarted"
	case "docker_connection":
		it.Kind = "docker_reconnected"
	default:
		it.Kind = "server_restarted"
	}
	it.TimeUnknown = m[2] != ""
	t = t.UTC()
	it.At = at(t)
	return it, t, true
}

func (a *activity) deployItems(ctx context.Context, w whoFunc) ([]timedItem, error) {
	q, err := a.DB.R.QueryContext(ctx, activityDeploysSQL)
	if err != nil {
		return nil, err
	}
	defer q.Close()
	var out []timedItem
	var actors [][2]string // names are read after the rows are closed
	for q.Next() {
		var proj, svc, kind, status, ts, actor, actorID string
		var num int
		var active sql.NullInt64
		var reason sql.NullString
		if err := q.Scan(&proj, &svc, &num, &kind, &status, &ts, &active, &actor, &actorID, &reason); err != nil {
			return nil, err
		}
		t, err := time.Parse(time.RFC3339Nano, ts)
		if err != nil {
			continue
		}
		res := "incomplete"
		switch status {
		case "succeeded":
			res = "ok"
		case "failed":
			res = "failed"
		}
		it := ActivityItem{Kind: "deploy", At: at(t), Subject: subject(proj + "/" + svc), Result: res,
			Number: num, DeployKind: kind, Status: status, ReasonCode: reasonCode(reason.String)}
		if active.Valid {
			it.ActiveNumber = int(active.Int64)
		}
		out = append(out, timedItem{it, t.UTC(), 0})
		actors = append(actors, [2]string{actor, actorID})
	}
	if err := q.Err(); err != nil {
		return nil, err
	}
	q.Close()
	for i, a := range actors {
		out[i].By, out[i].ByName = w(a[0], a[1])
	}
	return out, nil
}
