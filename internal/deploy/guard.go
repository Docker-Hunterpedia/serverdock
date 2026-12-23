package deploy

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/netip"
	"slices"
	"strings"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/actions"
	"github.com/Docker-Hunterpedia/serverdock/internal/agent"
	"github.com/Docker-Hunterpedia/serverdock/internal/edgepolicy"
	"github.com/Docker-Hunterpedia/serverdock/internal/shield"
)

// The protection actions (plan 0040, section G, track 40-G). The database is what is saved;
// Routes.GuardState is what a server confirmed. Nothing is called "on" before that.

// MaxServerCIDRs is the most addresses and ranges the rules of one server may hold.
const MaxServerCIDRs = 5000

// GuardLogSettings is the request log of an app.
type GuardLogSettings struct {
	Mode      string   `json:"mode" doc:"off, errors or all"`
	Sample    int      `json:"sample,omitempty" doc:"keep 1 in N successful requests, 1 to 1000 (default 1)"`
	Days      int      `json:"days,omitempty" doc:"1 to 30 (default 7)"`
	Address   string   `json:"address,omitempty" doc:"full (default), short or none"`
	Country   bool     `json:"country,omitempty"`
	ShowUUIDs bool     `json:"show_uuids,omitempty"`
	Hide      []string `json:"hide,omitempty" doc:"path prefixes hidden on top of the built-in ones, at most 16"`
}

// GuardSettings are the settings of one app. guard.set replaces all of them.
type GuardSettings struct {
	CloudflareOnly bool                 `json:"cloudflare_only,omitempty"`
	Proxy          *edgepolicy.OwnProxy `json:"proxy,omitempty" doc:"a proxy of your own in front of the server"`
	RequestID      string               `json:"request_id,omitempty" doc:"off, separate or replace"`
	Log            GuardLogSettings     `json:"log"`
	VisitorPerMin  int                  `json:"visitor_per_min,omitempty" doc:"0: no limit"`
	VisitorBurst   int                  `json:"visitor_burst,omitempty"`
	AppPerMin      int                  `json:"app_per_min,omitempty" doc:"0: no limit"`
	Probes         string               `json:"probes,omitempty" doc:"off, watch or on"`
	ProbesSkip     []string             `json:"probes_skip,omitempty"`
	Bans           string               `json:"bans,omitempty" doc:"off, watch or on"`
	Sensitive      edgepolicy.Sensitive `json:"sensitive"`
	SigninDetect   bool                 `json:"signin_detect,omitempty"`
	BrowserCheck   bool                 `json:"browser_check,omitempty" doc:"stops only simple scripts; a browser-driven bot passes"`
	Excluded       []string             `json:"excluded" doc:"prefixes that never see the check and never give a strike"`
	Headers        edgepolicy.Headers   `json:"headers"`
}

// defaultGuard is a service without a row of app_guard.
func defaultGuard() GuardSettings {
	return GuardSettings{RequestID: "off", Log: GuardLogSettings{Mode: "off", Sample: 1, Days: 7, Address: edgepolicy.AddressFull},
		Probes: "off", Bans: "off", Excluded: []string{"/api/", "/webhook", "/hooks/"}}
}

// normal fills what may be left out.
func (s GuardSettings) normal() GuardSettings {
	d := defaultGuard()
	or := func(v *string, def string) {
		if *v == "" {
			*v = def
		}
	}
	or(&s.RequestID, d.RequestID)
	or(&s.Probes, d.Probes)
	or(&s.Bans, d.Bans)
	or(&s.Log.Mode, d.Log.Mode)
	or(&s.Log.Address, d.Log.Address)
	if s.Log.Sample == 0 {
		s.Log.Sample = d.Log.Sample
	}
	if s.Log.Days == 0 {
		s.Log.Days = d.Log.Days
	}
	if s.Excluded == nil {
		s.Excluded = d.Excluded
	}
	if s.VisitorPerMin != 0 && s.VisitorBurst == 0 {
		s.VisitorBurst = 100
	}
	return s
}

// GuardRule is one rule. A rule with id 0 is new.
type GuardRule struct {
	ID     int64            `json:"id,omitempty"`
	Name   string           `json:"name" doc:"1 to 64 characters, unique in its list"`
	Action string           `json:"action" doc:"allow, only, block, limit or check"`
	State  string           `json:"state,omitempty" doc:"on (default), watch (only counts) or off"`
	Match  edgepolicy.Match `json:"match"`
	PerMin int              `json:"per_min,omitempty" doc:"the rate of a limit"`
	Until  string           `json:"until,omitempty" doc:"RFC 3339; empty: no end"`
}

func (r GuardRule) until() (int64, error) {
	if r.Until == "" {
		return 0, nil
	}
	t, err := time.Parse(time.RFC3339, r.Until)
	if err != nil || t.Unix() <= 0 {
		return 0, errors.New("an end time is RFC 3339")
	}
	return t.Unix(), nil
}

// plainRanges writes ranges the one way the policy takes them; a single address becomes a range.
func plainRanges(cidrs []string) []string {
	out := make([]string, len(cidrs))
	for i, c := range cidrs {
		c = strings.TrimSpace(c)
		if a, err := netip.ParseAddr(c); err == nil && a.Zone() == "" {
			a = a.Unmap()
			c = netip.PrefixFrom(a, a.BitLen()).String()
		} else if p, err := netip.ParsePrefix(c); err == nil && !p.Addr().Is4In6() {
			c = p.Masked().String()
		}
		out[i] = c
	}
	return out
}

// storedGuard is what the database holds about one app, or about all apps (service 0).
type storedGuard struct {
	version                int64
	exists, off            bool
	s                      GuardSettings
	probesUntil, bansUntil int64
	attackUntil            int64
	logMB                  int
	memberAddresses        bool
	rules                  []GuardRule // those that are off too
}

func loadStoredGuard(ctx context.Context, q queryer, service int64) (storedGuard, error) {
	g := storedGuard{s: defaultGuard()}
	if service == 0 {
		var on bool
		if err := q.QueryRowContext(ctx, `SELECT version, enabled, log_mb, member_addresses FROM guard_settings WHERE id = 1`).
			Scan(&g.version, &on, &g.logMB, &g.memberAddresses); err != nil {
			return g, err
		}
		g.exists, g.off = true, !on
	} else {
		var (
			on                                        bool
			header                                    sql.NullString
			cidrs, hide, skip, sens, excl, headers    string
			perMin, burst, appMin, probes, bans, attk sql.NullInt64
		)
		s := &g.s
		err := q.QueryRowContext(ctx, `SELECT version, enabled, cloudflare_only, proxy_header, proxy_cidrs_json, request_id, log_mode, log_sample,
			log_days, log_address, log_country, log_show_uuids, log_hide_json, visitor_per_min, visitor_burst, app_per_min, probes,
			probes_watch_until, probes_skip_json, bans, bans_watch_until, sensitive_json, sensitive_tor, sensitive_hosting, sensitive_tools,
			signin_detect, browser_check, attack_until, excluded_json, headers_json FROM app_guard WHERE service_id = ?`, service).
			Scan(&g.version, &on, &s.CloudflareOnly, &header, &cidrs, &s.RequestID, &s.Log.Mode, &s.Log.Sample, &s.Log.Days, &s.Log.Address,
				&s.Log.Country, &s.Log.ShowUUIDs, &hide, &perMin, &burst, &appMin, &s.Probes, &probes, &skip, &s.Bans, &bans, &sens,
				&s.Sensitive.Tor, &s.Sensitive.Hosting, &s.Sensitive.Tools, &s.SigninDetect, &s.BrowserCheck, &attk, &excl, &headers)
		switch {
		case errors.Is(err, sql.ErrNoRows):
		case err != nil:
			return g, err
		default:
			g.exists, g.off = true, !on
			s.VisitorPerMin, s.VisitorBurst, s.AppPerMin = int(perMin.Int64), int(burst.Int64), int(appMin.Int64)
			g.probesUntil, g.bansUntil, g.attackUntil = probes.Int64, bans.Int64, attk.Int64
			var px []string
			for _, j := range []struct {
				text string
				into any
			}{{cidrs, &px}, {hide, &s.Log.Hide}, {skip, &s.ProbesSkip}, {sens, &s.Sensitive.Paths}, {excl, &s.Excluded}, {headers, &s.Headers}} {
				if err := json.Unmarshal([]byte(j.text), j.into); err != nil {
					return g, fmt.Errorf("the stored protection settings cannot be read: %w", err)
				}
			}
			if header.Valid {
				s.Proxy = &edgepolicy.OwnProxy{Header: header.String, CIDRs: px}
			}
		}
	}
	query, args := `SELECT id, name, action, state, match_json, ifnull(limit_per_min, 0), ifnull(until, 0) FROM guard_rules WHERE service_id = ? ORDER BY id`, []any{service}
	if service == 0 {
		query, args = `SELECT id, name, action, state, match_json, ifnull(limit_per_min, 0), ifnull(until, 0) FROM guard_rules WHERE service_id IS NULL ORDER BY id`, nil
	}
	err := queryEach(ctx, q, query, args, func(rows *sql.Rows) error {
		var r GuardRule
		var match string
		var until int64
		if err := rows.Scan(&r.ID, &r.Name, &r.Action, &r.State, &match, &r.PerMin, &until); err != nil {
			return err
		}
		if err := json.Unmarshal([]byte(match), &r.Match); err != nil {
			return fmt.Errorf("a stored rule cannot be read: %w", err)
		}
		if until != 0 {
			r.Until = time.Unix(until, 0).UTC().Format(time.RFC3339)
		}
		g.rules = append(g.rules, r)
		return nil
	})
	return g, err
}

// policy is the settings and the rules that are not off, as the server would get them. The
// same value is validated on save and judged by shield.Classify.
func (g storedGuard) policy() *edgepolicy.Policy {
	s := g.s
	p := &edgepolicy.Policy{Version: max(g.version, 1), CloudflareOnly: s.CloudflareOnly, Proxy: s.Proxy, VisitorPerMin: s.VisitorPerMin,
		VisitorBurst: s.VisitorBurst, AppPerMin: s.AppPerMin, SigninDetect: s.SigninDetect, BrowserCheck: s.BrowserCheck,
		AttackUntil: g.attackUntil, Excluded: s.Excluded, ProbesSkip: s.ProbesSkip, LogMB: g.logMB}
	if s.RequestID != "off" {
		p.RequestID = s.RequestID
	}
	if s.Log.Mode != "off" {
		l := s.Log
		p.Log = &edgepolicy.Log{Mode: l.Mode, Sample: l.Sample, Days: l.Days, Address: l.Address, Country: l.Country, ShowUUIDs: l.ShowUUIDs, Hide: l.Hide}
	}
	if s.Probes != "off" {
		p.Probes = &edgepolicy.Phase{Mode: s.Probes, WatchUntil: g.probesUntil}
	}
	if s.Bans != "off" {
		p.Bans = &edgepolicy.Phase{Mode: s.Bans, WatchUntil: g.bansUntil}
	}
	if x := s.Sensitive; len(x.Paths) > 0 || x.Tor || x.Hosting || x.Tools {
		p.Sensitive = &x
	}
	if s.Headers != (edgepolicy.Headers{}) {
		h := s.Headers
		p.Headers = &h
	}
	for _, r := range g.rules {
		if r.State == "off" {
			continue
		}
		until, _ := r.until()
		state := ""
		if r.State == edgepolicy.ModeWatch {
			state = edgepolicy.ModeWatch
		}
		p.Rules = append(p.Rules, edgepolicy.Rule{ID: r.ID, Name: r.Name, Action: r.Action, State: state, Match: r.Match, PerMin: r.PerMin, Until: until})
	}
	return p
}

// live is g without what has ended by now, for what is shown and alerted. An ended "only
// these" rule stays: it keeps the app closed.
func (g storedGuard) live(now time.Time) storedGuard {
	if g.attackUntil <= now.Unix() {
		g.attackUntil = 0
	}
	g.rules = slices.DeleteFunc(slices.Clone(g.rules), func(r GuardRule) bool {
		until, err := r.until()
		return err == nil && r.Action != edgepolicy.ActionOnly && until != 0 && until <= now.Unix()
	})
	return g
}

// protective reports whether the app asks to be protected: a request ID and a log protect
// nothing.
func (g storedGuard) protective() bool {
	p := g.policy()
	p.RequestID, p.Log, p.LogMB, p.Excluded = "", nil, 0, nil
	return !p.Empty()
}

func (g storedGuard) view(now int64) shield.Settings {
	return shield.Settings{Guard: shield.GuardView{Policy: g.policy(), Off: g.off, MemberAddresses: g.memberAddresses, Now: now}}
}

// enforcedWith are the rules that are enforced together with those of service: for an app
// the rules for all apps.
func enforcedWith(ctx context.Context, q queryer, service int64) ([]edgepolicy.Rule, error) {
	if service == 0 {
		return nil, nil
	}
	all, err := loadStoredGuard(ctx, q, 0)
	if err != nil || all.off {
		return nil, err
	}
	return all.policy().Rules, nil
}

// guardChange writes one change of the protection of an app (0: of all apps) inside tx: the
// stored state is read before and after the write, and a change that weakens needs a fresh
// second factor, else nothing is written. The version goes up with every change.
func guardChange(ctx context.Context, tx *sql.Tx, c actions.Call, service int64, now time.Time, write func(before storedGuard) error) (shield.Verdict, error) {
	before, err := loadStoredGuard(ctx, tx, service)
	if err != nil {
		return shield.Verdict{}, err
	}
	if service != 0 && !before.exists {
		if _, err := tx.ExecContext(ctx, `INSERT INTO app_guard(service_id, created_at, updated_at) VALUES (?, ?, ?)`, service, now.Unix(), now.Unix()); err != nil {
			return shield.Verdict{}, err
		}
	}
	others, err := enforcedWith(ctx, tx, service)
	if err != nil {
		return shield.Verdict{}, err
	}
	if err := write(before); err != nil {
		return shield.Verdict{}, err
	}
	bump, args := `UPDATE app_guard SET version = version + 1, updated_at = ? WHERE service_id = ?`, []any{now.Unix(), service}
	if service == 0 {
		bump, args = `UPDATE guard_settings SET version = version + 1, updated_at = ? WHERE id = 1`, []any{now.Unix()}
	}
	if _, err := tx.ExecContext(ctx, bump, args...); err != nil {
		return shield.Verdict{}, err
	}
	after, err := loadStoredGuard(ctx, tx, service)
	if err != nil {
		return shield.Verdict{}, err
	}
	was, is := before.view(now.Unix()), after.view(now.Unix())
	was.Guard.Others, is.Guard.Others = others, others
	v := shield.Classify(was, is)
	// The console has its own gate: the person is on the machine.
	if v.Weakens && c.Actor.Kind() != actions.KindSystem && !c.Actor.MFAFreshUntil().After(now) {
		return v, &actions.DeniedError{Reason: "fresh two-factor confirmation required: this change makes the protection weaker", Code: "mfa_required"}
	}
	return v, nil
}

func (g *GuardDeps) now() time.Time {
	if g.Now != nil {
		return g.Now()
	}
	return time.Now()
}

// weakened says that protection got weaker, without an address.
func (g *GuardDeps) weakened(ctx context.Context, v shield.Verdict, service int64, ref string, loud bool) {
	if !v.Weakens || g.Episodes == nil {
		return
	}
	title := "The rules for all apps were made weaker"
	if service != 0 {
		title = "The protection of " + ref + " was made weaker"
	}
	key := fmt.Sprintf("app:%d", service)
	if loud {
		g.Episodes.Event(ctx, shield.SourceProtectionWeakened, key, title)
		return
	}
	g.Episodes.EventQuiet(ctx, shield.SourceProtectionWeakened, key, title)
}

// guardTarget is the app a change is about.
type guardTarget struct {
	ref, server string
	id          int64 // 0: all apps
}

func (g *GuardDeps) target(ctx context.Context, ref string) (guardTarget, error) {
	if ref == "" {
		return guardTarget{}, nil
	}
	a, err := g.requestApp(ctx, ref)
	if err != nil {
		return guardTarget{}, err
	}
	return guardTarget{ref: ref, server: a.server, id: a.id}, nil
}

// domainsOf counts the app's domains and names one that is behind Cloudflare or a tunnel.
func domainsOf(ctx context.Context, q queryer, service int64) (n int, claimed string, err error) {
	err = queryEach(ctx, q, `SELECT name, proxied, via FROM domains WHERE service_id = ? AND kind = 'app' ORDER BY name`, []any{service}, func(rows *sql.Rows) error {
		var name, via string
		var proxied bool
		if err := rows.Scan(&name, &proxied, &via); err != nil {
			return err
		}
		n++
		if proxied || via != "direct" {
			claimed = name
		}
		return nil
	})
	return n, claimed, err
}

// apply runs mutate and sends the result to the servers that have to know. For one app its
// server must be there, so that nothing is saved that cannot be told to it; the rules for all
// apps are saved at any time. notice says where the change has not arrived yet.
func (g *GuardDeps) apply(ctx context.Context, t guardTarget, mutate func() error) (notice string, err error) {
	unwrap := func(err error) (string, error) {
		var me *MutateError
		if errors.As(err, &me) {
			return "", me.Err
		}
		return "Saved, but the server did not take the change. Save again to send it again.", nil
	}
	if t.id != 0 && t.server != "" {
		if g.Servers == nil {
			return "", actions.Unavailable("apps of other servers cannot be changed here")
		}
		routes, lease, err := g.Servers.DomainRoutes(ctx, t.server)
		if err != nil {
			return "", domainGateConflict(err, t.server)
		}
		defer lease.Release()
		if !lease.HasCap(agent.CapGuard) {
			return "", actions.ConflictCode("server_agent_old", "%s cannot protect apps: update its agent", agent.CleanText(t.server, 64))
		}
		if err := routes.ApplyRoutesNoRetry(WithLease(ctx, lease), mutate); err != nil {
			return unwrap(err)
		}
		return "", nil
	}
	if g.Routes == nil {
		if err := mutate(); err != nil {
			return "", err
		}
	} else if err := g.Routes.ApplyRoutesNoRetry(ctx, mutate); err != nil {
		if n, err := unwrap(err); err != nil || t.id != 0 {
			return n, err
		}
		notice = "Saved, but this server did not take the change yet."
	}
	if t.id != 0 || g.Servers == nil {
		return notice, nil
	}
	ctx = context.WithoutCancel(ctx) // it is saved
	names, err := g.serverNames(ctx)
	if err != nil {
		return notice, err
	}
	var behind []string
	for _, name := range names {
		routes, lease, err := g.Servers.DomainRoutes(ctx, name)
		if err != nil {
			behind = append(behind, name)
			continue
		}
		if !lease.HasCap(agent.CapGuard) || routes.ApplyRoutesNoRetry(WithLease(ctx, lease), nil) != nil {
			behind = append(behind, name)
		}
		lease.Release()
	}
	if len(behind) > 0 {
		notice = strings.TrimSpace(notice + " Not yet on: " + agent.CleanText(strings.Join(behind, ", "), 300) + ". They get it when they connect.")
	}
	return notice, nil
}

func (g *GuardDeps) serverNames(ctx context.Context) (names []string, err error) {
	err = queryEach(ctx, g.DB.R, `SELECT name FROM servers ORDER BY name`, nil, func(rows *sql.Rows) error {
		var n string
		if err := rows.Scan(&n); err != nil {
			return err
		}
		names = append(names, n)
		return nil
	})
	return names, err
}

// routesOf are the routes of a server, for what it confirmed; nil when not known.
func (g *GuardDeps) routesOf(server string) *Routes {
	if server == "" {
		return g.Routes
	}
	if g.Servers == nil {
		return nil
	}
	return g.Servers.Routes(server)
}

// The words of a protection's state.
const (
	GuardOff         = "off"
	GuardWatching    = "watching"
	GuardEnforcing   = "enforcing"
	GuardPartly      = "partly_enforced"
	GuardNotEnforced = "not_enforced"
)

// GuardStatus is how one protection stands. "enforcing" only when the server confirmed the
// saved version and had nothing against it.
type GuardStatus struct {
	State       string `json:"state" doc:"off, watching, enforcing, partly_enforced or not_enforced"`
	Reason      string `json:"reason,omitempty"`
	Confirmed   int64  `json:"confirmed_version,omitempty"`
	ConfirmedAt string `json:"confirmed_at,omitempty" doc:"RFC 3339"`
	Closed      bool   `json:"closed,omitempty" doc:"the app is closed without its protection"`
	Unsupported bool   `json:"unsupported,omitempty" doc:"the server's agent cannot protect apps"`
}

// watching reports whether nothing of p refuses anybody yet.
func watching(p *edgepolicy.Policy, now int64) bool {
	phase := func(f *edgepolicy.Phase) bool {
		return f == nil || f.Mode == edgepolicy.ModeWatch || f.WatchUntil > now
	}
	if p.CloudflareOnly || p.Proxy != nil || p.SigninDetect || p.VisitorPerMin > 0 || p.AppPerMin > 0 || p.Sensitive != nil || p.BrowserCheck || p.AttackUntil > now || p.Headers != nil {
		return false
	}
	return phase(p.Probes) && phase(p.Bans) && !slices.ContainsFunc(p.Rules, func(r edgepolicy.Rule) bool { return r.State != edgepolicy.ModeWatch })
}

// status words the state of a stored protection, with what its server last said. It is the
// one source of the overview, the card and an app's page.
func (g *GuardDeps) status(server string, service int64, st storedGuard) GuardStatus {
	st = st.live(g.now())
	var counters *edgepolicy.AppGuard
	if service != 0 {
		counters = g.lastSaid(server, service)
	}
	var have GuardState
	known := false
	if r := g.routesOf(server); r != nil {
		have, known = r.GuardState(service)
	}
	out := GuardStatus{Confirmed: have.Confirmed, Closed: have.Closed, Unsupported: have.Unsupported, Reason: have.Reason}
	if !have.At.IsZero() {
		out.ConfirmedAt = have.At.UTC().Format(time.RFC3339)
	}
	on := server
	if on == "" {
		on = "this server"
	}
	wanted := st.protective() && !st.off
	if service == 0 {
		wanted = len(st.policy().Rules) > 0 && !st.off
	}
	switch {
	case st.off && st.protective():
		out.State, out.Reason = GuardOff, "switched off at the console; the settings are kept"
	case !wanted:
		out.State = GuardOff
	case !known || have.Confirmed != st.version:
		out.State = GuardNotEnforced
		if out.Reason == "" {
			out.Reason = "not confirmed by " + on + " since ServerDock started"
			if out.ConfirmedAt != "" {
				out.Reason = "not confirmed by " + on + ": it last confirmed an older version"
			}
		}
	case out.Reason != "":
		out.State = GuardPartly
	case counters != nil && (counters.Partly || len(counters.Missing) > 0):
		out.State = GuardPartly
		out.Reason = "visitors whose address cannot be proved were seen: mark the name as behind Cloudflare, or name your proxy"
		if len(counters.Missing) > 0 {
			out.Reason = "the server does not have the data a rule needs: " + agent.CleanText(strings.Join(counters.Missing, ", "), 100)
		}
	case watching(st.policy(), g.now().Unix()):
		out.State = GuardWatching
	default:
		out.State = GuardEnforcing
	}
	return out
}

// guardRead is the first page of guard_read of a server.
func (g *GuardDeps) guardRead(ctx context.Context, server string, args edgepolicy.ReadArgs) (edgepolicy.ReadResult, error) {
	var out edgepolicy.ReadResult
	c, release, err := g.guardOn(ctx, server)
	if err != nil {
		return out, err
	}
	defer release()
	ctx, cancel := context.WithTimeout(ctx, guardBound)
	defer cancel()
	if err := c.GuardCall(ctx, agent.OpGuardRead, args, &out); err != nil {
		return edgepolicy.ReadResult{}, actions.Unavailable("the server did not answer")
	}
	if args.Cursor == "" {
		g.remember(server, out.Apps)
	}
	return out, nil
}

// maxSeen bounds what is held of one server's answer.
const maxSeen = 1000

// remember keeps what a server said until it answers again: silence improves no state.
// forgetSeen drops what is about a revoked server or a deleted app.
func (g *GuardDeps) remember(server string, apps []edgepolicy.AppGuard) {
	m := make(map[int64]edgepolicy.AppGuard, min(len(apps), maxSeen))
	for _, a := range apps[:min(len(apps), maxSeen)] {
		m[a.Service] = *cleanCounters(a)
	}
	g.seenMu.Lock()
	defer g.seenMu.Unlock()
	if g.seen == nil {
		g.seen = map[string]map[int64]edgepolicy.AppGuard{}
	}
	g.seen[server] = m
}

func (g *GuardDeps) lastSaid(server string, service int64) *edgepolicy.AppGuard {
	g.seenMu.Lock()
	defer g.seenMu.Unlock()
	a, ok := g.seen[server][service]
	if !ok {
		return nil
	}
	return &a
}

// forgetSeen keeps what is about an app of apps on a server that is not revoked.
func (g *GuardDeps) forgetSeen(ctx context.Context, apps []guardTarget) {
	servers := map[string]bool{"": true}
	if err := queryEach(ctx, g.DB.R, `SELECT name FROM servers WHERE state <> 'revoked'`, nil, func(rows *sql.Rows) error {
		var n string
		err := rows.Scan(&n)
		servers[n] = true
		return err
	}); err != nil {
		return
	}
	keep := map[string]map[int64]bool{}
	for _, a := range apps {
		if keep[a.server] == nil {
			keep[a.server] = map[int64]bool{}
		}
		keep[a.server][a.id] = true
	}
	g.seenMu.Lock()
	defer g.seenMu.Unlock()
	for server, m := range g.seen {
		maps.DeleteFunc(m, func(id int64, _ edgepolicy.AppGuard) bool { return !servers[server] || !keep[server][id] })
		if len(m) == 0 {
			delete(g.seen, server)
		}
	}
}

// skew is the server's clock minus this one, as measured at its last sync.
func (g *GuardDeps) skew(server string) time.Duration {
	switch {
	case g.offset != nil:
		return g.offset(server)
	case server == "" || g.Servers == nil:
		return 0
	}
	st, ok := g.Servers.Status(server)
	if !ok {
		return 0
	}
	return time.Duration(st.OffsetMS) * time.Millisecond
}

// maxSkew is how far a server's clock may be off before end times are looked at.
const maxSkew = 2 * time.Minute

// checkClocks looks at the ends (unix seconds) being set, against the clocks of the servers
// that will keep them. On a clock that is off, an end under an hour away is refused when
// refuse is set, and warned about otherwise: one wrong clock must not block the rules of
// all apps.
func (g *GuardDeps) checkClocks(servers []string, ends []int64, refuse bool) (warning string, err error) {
	now := g.now().Unix()
	var warnings []string
	for _, server := range servers {
		off := g.skew(server)
		if off.Abs() <= maxSkew {
			continue
		}
		name, minutes := agent.CleanText(server, 64), int(off.Abs().Round(time.Minute)/time.Minute)
		way := "ahead"
		if off < 0 {
			way = "behind"
		}
		said := ""
		for _, end := range ends {
			if end <= now {
				continue
			}
			// A clock ahead reaches the end that much sooner.
			switch soon := end-now-int64(max(off, 0)/time.Second) < 3600; {
			case soon && refuse:
				return "", actions.ConflictCode("guard_clock", "the clock of %s is %d minutes %s, so an end less than an hour away would not be kept: set the clock right, or choose a later end", name, minutes, way)
			case soon:
				said = fmt.Sprintf("The clock of %s is %d minutes %s: an end less than an hour away is not kept there.", name, minutes, way)
			case said == "":
				said = fmt.Sprintf("The clock of %s is %d minutes %s: end times are that much off there.", name, minutes, way)
			}
		}
		if said != "" {
			warnings = append(warnings, said)
		}
	}
	return strings.Join(warnings, " "), nil
}

// cleanCounters bounds what a server says about one app.
func cleanCounters(a edgepolicy.AppGuard) *edgepolicy.AppGuard {
	m := func(in map[string]int64) map[string]int64 {
		out := map[string]int64{}
		for k, v := range in {
			if len(out) < 32 {
				out[agent.CleanText(k, 32)] = max(v, 0)
			}
		}
		return out
	}
	a.Refused, a.Watched = m(a.Refused), m(a.Watched)
	a.Missing = a.Missing[:min(len(a.Missing), 3)]
	for i, v := range a.Missing {
		a.Missing[i] = agent.CleanText(v, 16)
	}
	return &a
}

func (g *GuardDeps) counters(ctx context.Context, server string, service int64) *edgepolicy.AppGuard {
	res, err := g.guardRead(ctx, server, edgepolicy.ReadArgs{})
	if err != nil {
		return nil
	}
	for _, a := range res.Apps {
		if a.Service == service {
			return cleanCounters(a)
		}
	}
	return &edgepolicy.AppGuard{Service: service}
}

// writeSettings stores the settings of one app. Switching the probe pack or the bans on
// starts with 24 hours of watch, unless skipped.
func writeSettings(ctx context.Context, tx *sql.Tx, id int64, before storedGuard, s GuardSettings, skipWatch bool, now time.Time) error {
	until := func(was, is string, have int64) any {
		switch {
		case is != edgepolicy.ModeOn || skipWatch:
			return nil
		case was == edgepolicy.ModeOn:
			if have > now.Unix() {
				return have
			}
			return nil
		}
		return now.Add(24 * time.Hour).Unix()
	}
	list := func(l []string) string {
		if len(l) == 0 {
			return "[]"
		}
		b, _ := json.Marshal(l)
		return string(b)
	}
	num := func(n int) any {
		if n == 0 {
			return nil
		}
		return n
	}
	var header any
	var cidrs []string
	if s.Proxy != nil {
		header, cidrs = s.Proxy.Header, s.Proxy.CIDRs
	}
	headers, err := json.Marshal(s.Headers)
	if err != nil {
		return err
	}
	l := s.Log
	_, err = tx.ExecContext(ctx, `UPDATE app_guard SET enabled = 1, cloudflare_only = ?, proxy_header = ?, proxy_cidrs_json = ?, request_id = ?,
		log_mode = ?, log_sample = ?, log_days = ?, log_address = ?, log_country = ?, log_show_uuids = ?, log_hide_json = ?,
		visitor_per_min = ?, visitor_burst = ?, app_per_min = ?, probes = ?, probes_watch_until = ?, probes_skip_json = ?, bans = ?,
		bans_watch_until = ?, sensitive_json = ?, sensitive_tor = ?, sensitive_hosting = ?, sensitive_tools = ?, signin_detect = ?,
		browser_check = ?, excluded_json = ?, headers_json = ? WHERE service_id = ?`,
		s.CloudflareOnly, header, list(cidrs), s.RequestID, l.Mode, l.Sample, l.Days, l.Address, l.Country, l.ShowUUIDs, list(l.Hide),
		num(s.VisitorPerMin), num(s.VisitorBurst), num(s.AppPerMin), s.Probes, until(before.s.Probes, s.Probes, before.probesUntil), list(s.ProbesSkip), s.Bans,
		until(before.s.Bans, s.Bans, before.bansUntil), list(s.Sensitive.Paths), s.Sensitive.Tor, s.Sensitive.Hosting, s.Sensitive.Tools, s.SigninDetect,
		s.BrowserCheck, list(s.Excluded), string(headers), id)
	return err
}

// writeRules replaces the rules of one app (0: of all apps).
func writeRules(ctx context.Context, tx *sql.Tx, id int64, before []GuardRule, rules []GuardRule, now time.Time) error {
	var service any
	if id != 0 {
		service = id
	}
	old := map[int64]bool{}
	for _, r := range before {
		old[r.ID] = true
	}
	keep := map[int64]bool{}
	for _, r := range rules {
		if r.ID != 0 {
			if !old[r.ID] || keep[r.ID] {
				return actions.Conflict("a rule was changed or removed meanwhile: load the rules again")
			}
			keep[r.ID] = true
		}
	}
	for _, r := range before {
		if !keep[r.ID] {
			if _, err := tx.ExecContext(ctx, `DELETE FROM guard_rules WHERE id = ?`, r.ID); err != nil {
				return err
			}
		}
	}
	// Names first move out of the way, so that two rules can swap them.
	for rid := range keep {
		if _, err := tx.ExecContext(ctx, `UPDATE guard_rules SET name = '#' || id WHERE id = ?`, rid); err != nil {
			return err
		}
	}
	for _, r := range rules {
		match, err := json.Marshal(r.Match)
		if err != nil {
			return err
		}
		until, err := r.until()
		if err != nil {
			return actions.InvalidInput("%s", err.Error())
		}
		var end, rate any
		if until != 0 {
			end = until
		}
		if r.PerMin != 0 {
			rate = r.PerMin
		}
		if r.ID != 0 {
			_, err = tx.ExecContext(ctx, `UPDATE guard_rules SET name = ?, action = ?, state = ?, match_json = ?, limit_per_min = ?, until = ?, updated_at = ? WHERE id = ?`,
				r.Name, r.Action, r.State, string(match), rate, end, now.Unix(), r.ID)
		} else {
			_, err = tx.ExecContext(ctx, `INSERT INTO guard_rules(service_id, name, action, state, match_json, limit_per_min, until, created_at, updated_at) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)`,
				service, r.Name, r.Action, r.State, string(match), rate, end, now.Unix(), now.Unix())
		}
		if err != nil {
			if strings.Contains(err.Error(), "UNIQUE") {
				return actions.InvalidInput("two rules have the name %q", agent.CleanText(r.Name, 64))
			}
			return err
		}
	}
	return nil
}

// refusedNow reports whether the rules would refuse the person who is saving them. Only what
// can be told from an address is tried.
func refusedNow(rules []GuardRule, a netip.Addr) bool {
	a = a.Unmap()
	if !a.IsValid() || a.IsLoopback() {
		return false
	}
	in := func(l []string) bool {
		return slices.ContainsFunc(l, func(c string) bool {
			p, err := netip.ParsePrefix(c)
			return err == nil && p.Contains(a)
		})
	}
	only, listed, blocked := false, false, false
	for _, r := range rules {
		if r.State != "on" {
			continue
		}
		m := r.Match
		switch r.Action {
		case edgepolicy.ActionAllow:
			if len(m.Paths) == 0 && in(m.CIDRs) {
				return false
			}
		case edgepolicy.ActionOnly:
			only, listed = true, listed || in(m.CIDRs)
		case edgepolicy.ActionBlock:
			blocked = blocked || len(m.Countries)+len(m.Networks)+len(m.Paths)+len(m.Methods)+len(m.UserAgent) == 0 && in(m.CIDRs)
		}
	}
	return blocked || only && !listed
}

// countryCheck refuses country rules that cannot work on the app's server yet: the file is
// not there, or "only these countries" would refuse visitors whose country is unknown.
func (g *GuardDeps) countryCheck(ctx context.Context, t guardTarget, rules []GuardRule) error {
	country, onlyThese := false, false
	for _, r := range rules {
		if r.State != "off" && len(r.Match.Countries) > 0 {
			country = true
			onlyThese = onlyThese || r.State == "on" && r.Action == edgepolicy.ActionBlock && r.Match.CountriesNot
		}
	}
	if !country {
		return nil
	}
	servers := []string{t.server}
	if t.id == 0 {
		servers = []string{""} // the other servers get the file with the rules
	}
	for _, server := range servers {
		have, ok, err := g.NetdataOnServer(ctx, server, "country")
		if err != nil {
			return err
		}
		if !ok {
			return actions.ConflictCode("guard_country_data", "there is no country data yet: switch it on under ShieldDock, network data, and wait for the download")
		}
		if have.State != "ready" {
			if err := g.QueueNetdata(ctx); err != nil {
				return err
			}
			return actions.ConflictCode("guard_country_data", "the server does not have the country data yet (%s); try again in a few minutes", agent.CleanText(have.State, 32))
		}
	}
	if !onlyThese {
		return nil
	}
	refs := []guardTarget{t}
	if t.id == 0 {
		names, err := g.serverNames(ctx)
		if err != nil {
			return err
		}
		refs = []guardTarget{{}}
		for _, n := range names {
			refs = append(refs, guardTarget{server: n})
		}
	}
	for _, x := range refs {
		res, err := g.guardRead(ctx, x.server, edgepolicy.ReadArgs{})
		if err != nil {
			continue // a server that cannot be asked gets the rule at its next sync
		}
		for _, a := range res.Apps {
			if a.Partly && (t.id == 0 || a.Service == t.id) {
				return actions.ConflictCode("guard_country_unknown", "visitors whose country cannot be known were seen in the last 10 minutes, and \"only these countries\" would refuse them: mark the name as behind Cloudflare, or name your proxy")
			}
		}
	}
	return nil
}

// checkRules validates a list of rules, as they will be stored, and fills their defaults.
func checkRules(id int64, rules []GuardRule) error {
	if len(rules) > edgepolicy.MaxRules {
		return fmt.Errorf("at most %d rules", edgepolicy.MaxRules)
	}
	st := storedGuard{version: 1, s: GuardSettings{RequestID: "off", Probes: "off", Bans: "off", Log: GuardLogSettings{Mode: "off"}}}
	for i := range rules {
		r := &rules[i]
		if r.State == "" {
			r.State = "on"
		}
		if r.State != "on" && r.State != "watch" && r.State != "off" {
			return errors.New("a rule is on, watch or off")
		}
		if _, err := r.until(); err != nil {
			return err
		}
		r.Match.CIDRs = plainRanges(r.Match.CIDRs)
		check := *r
		check.State, check.ID = "on", int64(i+1) // a rule that is off is valid too
		st.rules = append(st.rules, check)
	}
	p := st.policy()
	p.Excluded = nil
	return p.ValidateFor(id)
}

// serverCIDRs counts the addresses of the rules that are on one server's list.
func serverCIDRs(ctx context.Context, q queryer, server string) (n int, err error) {
	err = q.QueryRowContext(ctx, `SELECT ifnull(sum(ifnull(json_array_length(r.match_json, '$.cidrs'), 0)), 0) FROM guard_rules r
		LEFT JOIN services s ON s.id = r.service_id LEFT JOIN projects p ON p.id = s.project_id
		WHERE r.state <> 'off' AND (r.service_id IS NULL OR ifnull(p.server_name, '') = ? COLLATE NOCASE)`, server).Scan(&n)
	return n, err
}
