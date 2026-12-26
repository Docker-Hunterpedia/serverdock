package deploy

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"net/netip"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/actions"
	"github.com/Docker-Hunterpedia/serverdock/internal/agent"
	"github.com/Docker-Hunterpedia/serverdock/internal/agentops"
	"github.com/Docker-Hunterpedia/serverdock/internal/alerts"
	"github.com/Docker-Hunterpedia/serverdock/internal/edgepolicy"
	"github.com/Docker-Hunterpedia/serverdock/internal/jobs"
	"github.com/Docker-Hunterpedia/serverdock/internal/netpolicy"
	"github.com/Docker-Hunterpedia/serverdock/internal/secretbox"
	"github.com/Docker-Hunterpedia/serverdock/internal/shield"
	"github.com/Docker-Hunterpedia/serverdock/internal/store"
)

// The hub's side of app protection (plan 0040). Each track has its own file: guardstore.go
// (40-A), requests.go (40-B), netdata.go (40-E), guard.go (40-G).

// GuardDeps is what the actions of app protection need.
type GuardDeps struct {
	DB      *store.Store
	Box     *secretbox.Box
	Data    string
	Log     *slog.Logger
	Routes  *Routes          // this server
	Servers *ServerSync      // the enrolled ones
	Ops     *agentops.Client // this server's agent
	Live    *LiveLogs        // container output, with the secret redactor
	Jobs    *jobs.Scheduler
	Alerts  *alerts.Engine
	// Outbound is the rule every download is checked against.
	Outbound func(context.Context) netpolicy.Policy
	// Episodes raises the alerts of kind shield (track 40-G); nil: none.
	Episodes *shield.Episodes
	// Run carries out what the console asked for (nil: nothing).
	Run *actions.SystemInvoker
	// Now is the clock of the protection actions (nil: time.Now).
	Now func() time.Time

	fileMu  sync.Mutex // restricted-apps.json
	reading sync.Mutex // one guard_read round at a time
	dropped map[int64]uint64
	stub    func(server string) guardCaller // stands for the servers in tests
	// seen is what each server last said of its apps: the overview, the card and an app's
	// page word the state from it. offset stands for the measured clock offset in tests.
	seenMu sync.Mutex
	seen   map[string]map[int64]edgepolicy.AppGuard
	offset func(server string) time.Duration
}

// newAppGuard gives a new service the settings a new app starts with, in the transaction
// that inserts it: a request ID of our own, nothing else.
func newAppGuard(ctx context.Context, tx *sql.Tx, service int64, now time.Time) error {
	_, err := tx.ExecContext(ctx, `INSERT INTO app_guard(service_id, request_id, created_at, updated_at) VALUES (?, ?, ?, ?)`,
		service, edgepolicy.RequestIDSeparate, now.Unix(), now.Unix())
	return err
}

// guardSet is the protection of one server's apps, as the database says it.
type guardSet struct {
	apps map[int64]guardApp
	all  *edgepolicy.Policy // policy 0: the rules for all apps and the log size
	// allProblem says why policy 0 cannot be made; all is then nil.
	allProblem string
}

// guardApp is one protected service. policy is nil when the stored settings cannot be made
// into one (problem says why); closed is then still right, so the app is never opened by that.
// warning is a setting that is left out of a policy that is sent.
type guardApp struct {
	policy  *edgepolicy.Policy
	closed  bool
	problem string
	warning string
}

// why is what keeps the app's settings from being enforced as saved, "" for nothing.
func (a guardApp) why() string {
	if a.problem != "" {
		return a.problem
	}
	return a.warning
}

// of is the guard and closed of a route or domain of the service.
func (g guardSet) of(service int64) (guard int64, closed bool) {
	a, ok := g.apps[service]
	if !ok {
		return 0, false
	}
	return service, a.closed
}

// loadGuards reads the policies of the apps of one server ("" is this one).
func loadGuards(ctx context.Context, q queryer, server string, pool netip.Prefix, now time.Time) (guardSet, error) {
	out := guardSet{apps: map[int64]guardApp{}, all: &edgepolicy.Policy{}}
	var enabled int
	err := queryEach(ctx, q, `SELECT version, enabled, log_mb FROM guard_settings WHERE id = 1`, nil, func(rows *sql.Rows) error {
		return rows.Scan(&out.all.Version, &enabled, &out.all.LogMB)
	})
	if err != nil {
		return guardSet{}, err
	}
	if out.all.Version < 1 { // no row: the defaults of the table
		out.all.Version, out.all.LogMB, enabled = 1, 200, 1
	}
	const onServer = ` JOIN services s ON s.id = x.service_id JOIN projects p ON p.id = s.project_id WHERE ifnull(p.server_name, '') = ? COLLATE NOCASE`
	policies := map[int64]*edgepolicy.Policy{}
	off := map[int64]bool{} // `shield off`: the settings stay, nothing is refused
	problems := map[int64]string{}
	warnings := map[int64]string{} // apart: a warning never takes a problem's place
	var withProxy []int64
	err = queryEach(ctx, q, `SELECT x.service_id, x.version, x.enabled, x.cloudflare_only, x.proxy_header, x.proxy_cidrs_json,
		x.request_id, x.log_mode, x.log_sample, x.log_days, x.log_address, x.log_country, x.log_show_uuids, x.log_hide_json,
		x.visitor_per_min, x.visitor_burst, x.app_per_min, x.probes, x.probes_watch_until, x.probes_skip_json, x.bans, x.bans_watch_until,
		x.sensitive_json, x.sensitive_tor, x.sensitive_hosting, x.sensitive_tools, x.signin_detect, x.browser_check, x.attack_until,
		x.excluded_json, x.headers_json FROM app_guard x`+onServer, []any{server}, func(rows *sql.Rows) error {
		var (
			id                                                     int64
			on, cfOnly, country, uuids, tor, hosting, tools        bool
			signin, check                                          bool
			header                                                 sql.NullString
			cidrs, requestID, logMode, address, hide, probes, skip string
			bans, sensitive, excluded, headers                     string
			sample, days                                           int
			perMin, burst, appPerMin, probesUntil, bansUntil       sql.NullInt64
			attack                                                 sql.NullInt64
			p                                                      edgepolicy.Policy
		)
		if err := rows.Scan(&id, &p.Version, &on, &cfOnly, &header, &cidrs, &requestID, &logMode, &sample, &days, &address, &country, &uuids, &hide,
			&perMin, &burst, &appPerMin, &probes, &probesUntil, &skip, &bans, &bansUntil, &sensitive, &tor, &hosting, &tools, &signin, &check, &attack,
			&excluded, &headers); err != nil {
			return err
		}
		bad := false
		list := func(s string) []string {
			var l []string
			if json.Unmarshal([]byte(s), &l) != nil {
				bad = true
			}
			if len(l) == 0 {
				return nil
			}
			return l
		}
		if requestID != "off" {
			p.RequestID = requestID
		}
		if logMode != "off" {
			p.Log = &edgepolicy.Log{Mode: logMode, Sample: sample, Days: days, Address: address, Country: country, ShowUUIDs: uuids, Hide: list(hide)}
		}
		if header.Valid {
			p.Proxy = &edgepolicy.OwnProxy{Header: header.String, CIDRs: list(cidrs)}
			withProxy = append(withProxy, id)
		}
		if on {
			p.CloudflareOnly = cfOnly
			p.VisitorPerMin, p.VisitorBurst, p.AppPerMin = int(perMin.Int64), int(burst.Int64), int(appPerMin.Int64)
			if probes != "off" {
				p.Probes, p.ProbesSkip = &edgepolicy.Phase{Mode: probes, WatchUntil: probesUntil.Int64}, list(skip)
			}
			if bans != "off" {
				p.Bans = &edgepolicy.Phase{Mode: bans, WatchUntil: bansUntil.Int64}
			}
			if s := (edgepolicy.Sensitive{Paths: list(sensitive), Tor: tor, Hosting: hosting, Tools: tools}); s.Paths != nil || tor || hosting || tools {
				p.Sensitive = &s
			}
			p.SigninDetect, p.BrowserCheck = signin, check
			if attack.Int64 > now.Unix() {
				p.AttackUntil = attack.Int64
			}
			if p.Probes != nil || p.Bans != nil || p.BrowserCheck || p.AttackUntil != 0 {
				p.Excluded = list(excluded)
			}
			var h edgepolicy.Headers
			if json.Unmarshal([]byte(headers), &h) != nil {
				bad = true
			} else if h != (edgepolicy.Headers{}) {
				p.Headers = &h
			}
		} else {
			off[id] = true
		}
		if bad {
			problems[id] = "its stored settings cannot be read"
		}
		policies[id] = &p
		return nil
	})
	if err != nil {
		return guardSet{}, err
	}

	// The rules: for all apps (no service) and of this server's apps.
	restricting := map[int64]bool{} // decided from the columns, so unreadable conditions never open an app
	// An "only these" rule with an end would open its app to everyone when it ends, unless
	// another one has none.
	endingOnly, lastingOnly := map[int64]bool{}, map[int64]bool{}
	err = queryEach(ctx, q, `SELECT x.service_id, x.id, x.name, x.action, x.state, x.match_json, x.limit_per_min, x.until FROM guard_rules x
		LEFT JOIN services s ON s.id = x.service_id LEFT JOIN projects p ON p.id = s.project_id
		WHERE x.state <> 'off' AND (x.service_id IS NULL OR ifnull(p.server_name, '') = ? COLLATE NOCASE) ORDER BY x.id`, []any{server}, func(rows *sql.Rows) error {
		var (
			service, perMin, until sql.NullInt64
			match, state           string
			r                      edgepolicy.Rule
		)
		if err := rows.Scan(&service, &r.ID, &r.Name, &r.Action, &state, &match, &perMin, &until); err != nil {
			return err
		}
		if !service.Valid && enabled == 0 || off[service.Int64] {
			return nil
		}
		if service.Valid && r.Action == edgepolicy.ActionOnly && state == "on" {
			if until.Valid {
				endingOnly[service.Int64] = true
			} else {
				lastingOnly[service.Int64] = true
			}
		}
		if until.Valid && until.Int64 <= now.Unix() {
			return nil
		}
		if state != "on" {
			r.State = state
		}
		r.PerMin, r.Until = int(perMin.Int64), until.Int64
		if service.Valid && r.Action == edgepolicy.ActionOnly && state == "on" {
			restricting[service.Int64] = true
		}
		p := out.all
		if service.Valid {
			if p = policies[service.Int64]; p == nil {
				p = &edgepolicy.Policy{Version: 1}
				policies[service.Int64] = p
			}
		}
		dec := json.NewDecoder(strings.NewReader(match))
		dec.DisallowUnknownFields()
		if err := dec.Decode(&r.Match); err != nil {
			problems[service.Int64] = "one of its rules cannot be read"
			return nil
		}
		p.Rules = append(p.Rules, r)
		return nil
	})
	if err != nil {
		return guardSet{}, err
	}

	for id := range endingOnly {
		if !lastingOnly[id] {
			restricting[id] = true
			problems[id] = "its only \"only these\" rule has an end time, so the app is closed: save the rule without one"
			if policies[id] == nil {
				policies[id] = &edgepolicy.Policy{Version: 1}
			}
		}
	}

	if len(withProxy) > 0 {
		nets, err := containerNetworks(ctx, q, server)
		if err != nil {
			return guardSet{}, err
		}
		if pool.IsValid() {
			nets = append(nets, pool)
		}
		for _, id := range withProxy {
			if p := policies[id]; p.Proxy != nil && p.Proxy.CheckProxyNetworks(nets) != nil {
				p.Proxy = nil
				warnings[id] = "its trusted proxy overlaps Cloudflare's or ServerDock's container networks or is too wide, so it is not used"
			}
		}
	}

	out.allProblem = problems[0]
	if err := out.all.ValidateFor(0); err != nil && out.allProblem == "" {
		out.allProblem = "the rules for all apps cannot be applied: " + agent.CleanText(err.Error(), 120)
	}
	if out.allProblem != "" { // never send less in its place: the agent keeps the last one
		out.all = nil
	}
	for id, p := range policies {
		a := guardApp{closed: p.Restricts() || restricting[id], problem: problems[id], warning: warnings[id], policy: p}
		// A closed app without its proxy would be judged on the proxy's address: not sent.
		if a.problem != "" || a.closed && a.warning != "" {
			a.policy = nil
		} else if err := p.ValidateFor(id); err != nil {
			a.policy, a.problem = nil, "its protection settings cannot be applied: "+agent.CleanText(err.Error(), 120)
		} else if p.Empty() && a.warning == "" {
			continue
		}
		out.apps[id] = a
	}
	return out, nil
}

func queryEach(ctx context.Context, q queryer, query string, args []any, scan func(*sql.Rows) error) error {
	rows, err := q.QueryContext(ctx, query, args...)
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

// MetaAppSubnet6 is the meta key of this server's own app network /64 (plan 0043, E), written
// from what the local agent tells. An enrolled server's is in its recorded server_info.
const MetaAppSubnet6 = "app_subnet6"

// containerNetworks are the ranges ServerDock's containers can have on a server: the pool
// its networks come from, the recorded app subnet and the networks of its projects.
func containerNetworks(ctx context.Context, q queryer, server string) ([]netip.Prefix, error) {
	out := []netip.Prefix{netip.MustParsePrefix(netpolicy.DefaultPool)}
	query, args := `SELECT value FROM meta WHERE key IN (?, ?)`, []any{metaAppSubnet, MetaAppSubnet6}
	if server != "" {
		query, args = `SELECT ifnull(app_subnet, '') FROM servers WHERE name = ? COLLATE NOCASE`, []any{server}
	}
	err := queryEach(ctx, q, query, args, func(rows *sql.Rows) error {
		var s string
		if err := rows.Scan(&s); err != nil {
			return err
		}
		if p, err := netip.ParsePrefix(s); err == nil {
			out = append(out, p)
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	if server != "" {
		err = queryEach(ctx, q, `SELECT ifnull(info_json, '') FROM servers WHERE name = ? COLLATE NOCASE`, []any{server}, func(rows *sql.Rows) error {
			var s string
			if err := rows.Scan(&s); err != nil {
				return err
			}
			var info struct {
				IPv6 agent.IPv6Status `json:"app_ipv6"`
			}
			if json.Unmarshal([]byte(s), &info) != nil {
				return nil
			}
			// Only what the agent may choose: a private /64.
			if p, err := netip.ParsePrefix(info.IPv6.Subnet); err == nil && p.Bits() == 64 && p.Addr().Is6() && p.Addr().As16()[0] == 0xfd {
				out = append(out, p)
			}
			return nil
		})
		if err != nil {
			return nil, err
		}
	}
	err = queryEach(ctx, q, `SELECT subnet FROM projects WHERE subnet IS NOT NULL AND ifnull(server_name, '') = ? COLLATE NOCASE`, []any{server}, func(rows *sql.Rows) error {
		var s string
		if err := rows.Scan(&s); err != nil {
			return err
		}
		if p, err := netip.ParsePrefix(s); err == nil {
			out = append(out, p)
		}
		return nil
	})
	return out, err
}

// guardCaller sends a guard op to the agent of these routes: *agentops.Client, or an
// enrolled server's applier.
type guardCaller interface {
	GuardCall(ctx context.Context, op string, args, dst any) error
}

// errNoGuard: the server's agent cannot protect apps.
var errNoGuard = errors.New("this server's agent cannot protect apps yet: update it")

// guardBound bounds the policies of one send, so that they leave time for the routes.
const guardBound = 10 * time.Second

// GuardState is what is known about one app's protection on its server. "Enforcing" means
// that Confirmed equals the saved version and Reason is empty.
type GuardState struct {
	Confirmed   int64     // the version the agent last confirmed; 0: none since ServerDock started
	At          time.Time // when
	Unsupported bool      // the agent cannot protect apps
	Closed      bool      // the app is closed without its protection
	Reason      string    // why it is not enforced, or not saved; "" for none
}

// GuardState is the protection state of a service of this server; false: nothing is known.
// It never waits for an apply in progress.
func (r *Routes) GuardState(service int64) (GuardState, bool) {
	r.statusMu.Lock()
	defer r.statusMu.Unlock()
	s, ok := r.guardState[service]
	// The agent may hold the policy and still serve the app by a route that does not name it.
	// A policy is not sent twice, so what is stored comes back with the next good apply.
	if ok && r.routeRefused && !s.Unsupported {
		s.Confirmed, s.At = 0, time.Time{}
		if s.Reason == "" {
			s.Reason = "the last change of the routes was not applied"
		}
	}
	return s, ok
}

// sentPolicy is what the agent is known to hold of one service (route lock).
type sentPolicy struct {
	key       string // the policy's Hash; "": send it again
	restricts bool
}

func (r *Routes) setGuardState(service int64, change func(*GuardState)) {
	r.statusMu.Lock()
	defer r.statusMu.Unlock()
	if r.guardState == nil {
		r.guardState = map[int64]GuardState{}
	}
	s := r.guardState[service]
	change(&s)
	r.guardState[service] = s
}

// forgetGuards makes the next send read what the agent holds and send every policy again.
// The caller holds the route lock.
func (r *Routes) forgetGuards() { r.sent, r.reread, r.noGuard = nil, true, false }

// pushGuards is the order of one send (plan 0040, section A). It reads the policies and
// sends those that are new or tighter before the routes; what it returns runs after the
// routes: the policies that lift a restriction and the removal of those nobody wants. A
// failed guard_put is recorded and tried again at the next send; it never stops the routes.
// The caller holds the route lock.
func (r *Routes) pushGuards(ctx context.Context) (after func(context.Context), err error) {
	g, err := loadGuards(ctx, r.db.R, r.server, r.ProjectPool, time.Now())
	if err != nil {
		return nil, fmt.Errorf("reading the app protection: %w", err)
	}
	r.guards = g
	r.statusMu.Lock()
	maps.DeleteFunc(r.guardState, func(id int64, _ GuardState) bool { _, ok := g.apps[id]; return !ok && id != 0 })
	r.statusMu.Unlock()
	if g.allProblem != "" {
		r.log.Warn("the rules for all apps are not sent", "server", r.server, "reason", g.allProblem)
		r.setGuardState(0, func(s *GuardState) { s.Reason = g.allProblem })
	}
	for id, a := range g.apps {
		r.setGuardState(id, func(s *GuardState) {
			s.Closed = a.closed
			if why := a.why(); why != "" {
				s.Reason = why
			}
		})
	}
	c, ok := r.px.(guardCaller)
	if !ok {
		r.unsupported()
		return func(context.Context) {}, nil
	}
	p := &guardPush{r: r, c: c}
	pctx, cancel := context.WithTimeout(ctx, guardBound)
	defer cancel()
	if r.reread {
		p.read(pctx)
	}
	var late []int64
	want := p.wanted()
	for _, id := range slices.Sorted(maps.Keys(want)) {
		if want[id] != nil && !want[id].Restricts() && r.sent[id].restricts {
			late = append(late, id)
			continue
		}
		p.put(pctx, id, want[id])
	}
	return func(ctx context.Context) {
		ctx, cancel := context.WithTimeout(ctx, guardBound)
		defer cancel()
		for _, id := range late {
			p.put(ctx, id, want[id])
		}
		for _, id := range slices.Sorted(maps.Keys(r.sent)) {
			if _, keep := want[id]; !keep {
				p.remove(ctx, id)
			}
		}
	}, nil
}

// unsupported records that nothing on this server can be protected.
func (r *Routes) unsupported() {
	r.noGuard, r.sent = true, nil
	if r.guards.all != nil {
		r.setGuardState(0, func(s *GuardState) { s.Unsupported, s.Confirmed, s.Reason = true, 0, errNoGuard.Error() })
	}
	for id, a := range r.guards.apps {
		r.setGuardState(id, func(s *GuardState) {
			s.Unsupported, s.Confirmed, s.Reason = true, 0, errNoGuard.Error()
			if a.closed {
				s.Reason += "; the app is closed there"
			}
		})
	}
}

// guardPush is the guard ops of one send.
type guardPush struct {
	r    *Routes
	c    guardCaller
	dead bool // the agent cannot be reached or has no guard: no further call
}

// wanted are the policies the agent should hold; nil: whatever it holds stays.
func (p *guardPush) wanted() map[int64]*edgepolicy.Policy {
	out := map[int64]*edgepolicy.Policy{0: p.r.guards.all}
	for id, a := range p.r.guards.apps {
		out[id] = a.policy
	}
	return out
}

// call reports whether the op worked; reason is why not.
func (p *guardPush) call(ctx context.Context, op string, args, dst any) (reason string, ok bool) {
	if p.dead {
		return "not sent: the server could not be asked", false
	}
	err := p.c.GuardCall(ctx, op, args, dst)
	if err == nil {
		p.r.noGuard = false
		return "", true
	}
	var oe *agent.OpError
	switch {
	case errors.Is(err, errNoGuard) || errors.As(err, &oe) && oe.Code == agent.CodeInvalid && strings.HasPrefix(oe.Msg, "unknown op"):
		p.dead = true
		p.r.unsupported()
		return errNoGuard.Error(), false
	case !errors.As(err, &oe):
		p.dead = true // no answer: the others would wait as long
	}
	reason = agent.CleanText(err.Error(), 200)
	p.r.log.Warn("a protection rule could not be sent", "op", op, "server", p.r.server, "err", reason)
	return reason, false
}

// read learns what the agent holds: a saved policy with the same hash is not sent again. What it says about a service that is not this server's
// is dropped; a policy of such a service is only removed.
func (p *guardPush) read(ctx context.Context) {
	var out edgepolicy.ReadResult
	if _, ok := p.call(ctx, agent.OpGuardRead, edgepolicy.ReadArgs{}, &out); !ok || len(out.Policies) > edgepolicy.MaxHeld {
		return
	}
	p.r.reread = false
	p.r.sent = map[int64]sentPolicy{}
	for _, h := range out.Policies {
		if h.Service >= 0 && h.Service <= edgepolicy.MaxService {
			p.r.sent[h.Service] = sentPolicy{key: h.Hash, restricts: h.Restricts}
		}
	}
	for _, u := range out.Unreadable {
		// A damaged file of an app that is not protected here any more goes with the policies
		// nobody wants.
		if _, held := p.r.sent[u.Service]; !held && u.Service > 0 && u.Service <= edgepolicy.MaxService {
			p.r.sent[u.Service] = sentPolicy{}
		}
		reason := agent.CleanText(u.Reason, 200)
		p.r.log.Warn("a server's saved protection rules are not in force", "server", p.r.server, "service", u.Service, "reason", reason)
		if _, ours := p.r.guards.apps[u.Service]; ours || u.Service == 0 {
			p.r.setGuardState(u.Service, func(s *GuardState) { s.Reason = reason })
		}
	}
}

func (p *guardPush) put(ctx context.Context, service int64, policy *edgepolicy.Policy) {
	if policy == nil {
		return
	}
	key := policy.Hash()
	if key != "" && p.r.sent[service].key == key {
		p.confirm(service, policy.Version, "")
		return
	}
	var out edgepolicy.PutResult
	reason, ok := p.call(ctx, agent.OpGuardPut, edgepolicy.PutArgs{Service: service, Version: policy.Version, Policy: policy}, &out)
	if ok {
		if p.r.sent == nil {
			p.r.sent = map[int64]sentPolicy{}
		}
		s := sentPolicy{key: key, restricts: policy.Restricts()}
		if !out.Saved {
			reason = "on, but lost at the next restart: " + agent.CleanText(out.Reason, 200)
			s.key = "" // sent again, so that it is saved when it can be
		}
		p.r.sent[service] = s
	}
	version := policy.Version
	if !ok {
		version = 0
	}
	p.confirm(service, version, reason)
}

// confirm records what the agent said about one policy: that it holds version (0: not said),
// and why it is not enforced or not saved.
func (p *guardPush) confirm(service, version int64, reason string) {
	a, app := p.r.guards.apps[service]
	if !app && service != 0 || p.r.noGuard {
		return
	}
	if reason == "" {
		reason = a.warning
	}
	p.r.setGuardState(service, func(s *GuardState) {
		s.Reason, s.Unsupported = reason, false
		if version != 0 && s.Confirmed != version {
			s.Confirmed, s.At = version, time.Now()
		}
	})
}

func (p *guardPush) remove(ctx context.Context, service int64) {
	var out edgepolicy.PutResult
	if _, ok := p.call(ctx, agent.OpGuardPut, edgepolicy.PutArgs{Service: service}, &out); !ok {
		return
	}
	if !out.Saved {
		p.r.log.Warn("removed protection rules stay on a server's disk", "server", p.r.server, "reason", agent.CleanText(out.Reason, 200))
		p.r.sent[service] = sentPolicy{} // tried again
		return
	}
	delete(p.r.sent, service)
}

// withoutGuard is a for an agent that cannot protect apps: no field of the guard, and an app
// that is closed without its protection is not served there at all.
func withoutGuard(a agentops.ApplyArgs) agentops.ApplyArgs {
	routes := slices.Clone(a.Routes)
	for i := range routes {
		if routes[i].Closed {
			routes[i].Upstream, routes[i].Page = "", agentops.PageNotRunning
		}
		routes[i].Guard, routes[i].Closed = 0, false
	}
	domains := slices.Clone(a.Domains)
	for i := range domains {
		if domains[i].Closed {
			domains[i].Upstream, domains[i].Page, domains[i].Redirect = "", agentops.PageNotRunning, nil
		}
		domains[i].Guard, domains[i].Closed = 0, false
	}
	a.Routes, a.Domains = routes, domains
	return a
}
