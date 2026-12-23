package deploy

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/netip"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/actions"
	"github.com/Docker-Hunterpedia/serverdock/internal/agent"
	"github.com/Docker-Hunterpedia/serverdock/internal/edgepolicy"
	"github.com/Docker-Hunterpedia/serverdock/internal/reqlog"
)

// GuardGetIn is the input of guard.get.
type GuardGetIn struct {
	Service string `json:"service,omitempty" doc:"<project>/<service>; empty: the rules for all apps"`
}

// Validate implements actions.Validator.
func (in GuardGetIn) Validate() error { return optionalRef(in.Service) }

func optionalRef(ref string) error {
	if ref == "" {
		return nil
	}
	_, _, err := splitRef(ref)
	return err
}

// GuardGetOut is one app's protection, or that of all apps. It holds no visitor address:
// the addresses of the rules are left out for those who may not see addresses.
type GuardGetOut struct {
	Service string      `json:"service,omitempty"`
	Server  string      `json:"server,omitempty" doc:"empty: this server"`
	Version int64       `json:"version" doc:"give it back with guard.set and guard.rules_set"`
	Status  GuardStatus `json:"status"`
	// Settings is absent for the rules for all apps.
	Settings       *GuardSettings       `json:"settings,omitempty"`
	Rules          []GuardRule          `json:"rules"`
	RulesHidden    bool                 `json:"addresses_hidden,omitempty" doc:"the addresses of the rules are not shown to you"`
	AttackUntil    string               `json:"attack_until,omitempty" doc:"RFC 3339, while Under attack is on"`
	BansWatchUntil string               `json:"bans_watch_until,omitempty"`
	ProbesUntil    string               `json:"probes_watch_until,omitempty"`
	Counters       *edgepolicy.AppGuard `json:"counters,omitempty" doc:"since the server's proxy started; absent when the server did not answer"`
	Domains        int                  `json:"domains" doc:"0: the app has only a public port, so it cannot have the browser check"`
	ClaimedDomain  string               `json:"claimed_domain,omitempty" doc:"a name behind Cloudflare or a tunnel: no rule by address can let people in"`
}

func stampUntil(u int64, now time.Time) string {
	if u <= now.Unix() {
		return ""
	}
	return time.Unix(u, 0).UTC().Format(time.RFC3339)
}

func (g *GuardDeps) get(ctx context.Context, actor actions.Actor, in GuardGetIn) (GuardGetOut, error) {
	// The rules for all apps are the administrators': their names may hold addresses.
	if in.Service == "" && (actor.Kind() != actions.KindUser || actor.Role() != actions.RoleAdmin) {
		return GuardGetOut{}, &actions.DeniedError{Reason: "the rules for all apps are for administrators"}
	}
	t, err := g.target(ctx, in.Service)
	if err != nil {
		return GuardGetOut{}, err
	}
	st, err := loadStoredGuard(ctx, g.DB.R, t.id)
	if err != nil {
		return GuardGetOut{}, err
	}
	sees, err := g.seesAddresses(ctx, actor)
	if err != nil {
		return GuardGetOut{}, err
	}
	out := GuardGetOut{Service: t.ref, Server: t.server, Version: st.version, Rules: st.rules}
	if out.Rules == nil {
		out.Rules = []GuardRule{}
	}
	if !sees {
		for i := range out.Rules {
			if len(out.Rules[i].Match.CIDRs) > 0 {
				out.Rules[i].Match.CIDRs, out.RulesHidden = nil, true
			}
		}
	}
	now := g.now()
	if t.id != 0 {
		s := st.s
		if !sees && s.Proxy != nil {
			s.Proxy = &edgepolicy.OwnProxy{Header: s.Proxy.Header}
		}
		out.Settings = &s
		out.AttackUntil, out.BansWatchUntil, out.ProbesUntil = stampUntil(st.attackUntil, now), stampUntil(st.bansUntil, now), stampUntil(st.probesUntil, now)
		if out.Domains, out.ClaimedDomain, err = domainsOf(ctx, g.DB.R, t.id); err != nil {
			return GuardGetOut{}, err
		}
		if st.live(now).protective() {
			out.Counters = g.counters(ctx, t.server, t.id)
		}
	}
	out.Status = g.status(t.server, t.id, st)
	return out, nil
}

// GuardChangeOut is what a change answers: saved, and how it stands now.
type GuardChangeOut struct {
	Version int64       `json:"version"`
	Status  GuardStatus `json:"status"`
	Notice  string      `json:"notice,omitempty"`
}

// GuardSetIn is the input of guard.set.
type GuardSetIn struct {
	Service   string        `json:"service" doc:"<project>/<service>"`
	Version   int64         `json:"version" doc:"the version guard.get gave; 0 for an app without settings"`
	Settings  GuardSettings `json:"settings"`
	SkipWatch bool          `json:"skip_watch,omitempty" doc:"bans and the probe pack enforce at once, not after 24 hours of watch"`
}

// Validate implements actions.Validator.
func (in GuardSetIn) Validate() error {
	if _, _, err := splitRef(in.Service); err != nil {
		return err
	}
	s := in.Settings.normal()
	if s.Proxy != nil {
		s.Proxy = &edgepolicy.OwnProxy{Header: s.Proxy.Header, CIDRs: plainRanges(s.Proxy.CIDRs)}
	}
	if (s.RequestID != "off" && s.RequestID != edgepolicy.RequestIDSeparate && s.RequestID != edgepolicy.RequestIDReplace) ||
		(s.Log.Mode != "off" && s.Log.Mode != edgepolicy.LogErrors && s.Log.Mode != edgepolicy.LogAll) {
		return errors.New("unknown request ID or log setting")
	}
	st := storedGuard{version: 1, s: s}
	return st.policy().ValidateFor(1)
}

func (g *GuardDeps) set(ctx context.Context, c actions.Call, in GuardSetIn) (GuardChangeOut, error) {
	t, err := g.target(ctx, in.Service)
	if err != nil {
		return GuardChangeOut{}, err
	}
	s := in.Settings.normal()
	if s.Proxy != nil {
		s.Proxy = &edgepolicy.OwnProxy{Header: s.Proxy.Header, CIDRs: plainRanges(s.Proxy.CIDRs)}
	}
	out, err := g.change(ctx, c, t, func(tx *sql.Tx, before storedGuard) error {
		if before.version != in.Version && (before.exists || in.Version != 0) {
			return actions.ConflictCode("guard_changed", "the protection was changed meanwhile: load it again")
		}
		domains, _, err := domainsOf(ctx, tx, t.id)
		if err != nil {
			return err
		}
		if s.BrowserCheck && domains == 0 {
			return actions.ConflictCode("guard_no_https", "the browser check needs HTTPS, so an app that only has a public port cannot have it")
		}
		if s.Proxy != nil {
			nets, err := containerNetworks(ctx, tx, t.server)
			if err != nil {
				return err
			}
			if r := g.routesOf(t.server); r != nil && r.ProjectPool.IsValid() {
				nets = append(nets, r.ProjectPool)
			}
			if err := s.Proxy.CheckProxyNetworks(nets); err != nil {
				return actions.InvalidInput("%s", err.Error())
			}
		}
		if s.Log.Mode != "off" && before.s.Log.Mode == "off" {
			var n int
			if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM app_guard x JOIN services sv ON sv.id = x.service_id JOIN projects p ON p.id = sv.project_id
				WHERE x.log_mode <> 'off' AND x.service_id <> ? AND ifnull(p.server_name, '') = ? COLLATE NOCASE`, t.id, t.server).Scan(&n); err != nil {
				return err
			}
			if n >= reqlog.MaxApps {
				return actions.ConflictCode("guard_log_full", "%d apps of this server keep a request log already, which is the most: switch one off first", reqlog.MaxApps)
			}
		}
		return writeSettings(ctx, tx, t.id, before, s, in.SkipWatch, g.now())
	})
	if err == nil && s.Proxy != nil && wideProxy(s.Proxy.CIDRs) {
		out.Notice = strings.TrimSpace(out.Notice + " A proxy range is wider than /24 (IPv6 /48): anyone who rents an address in it can forge visitors.")
	}
	return out, err
}

func wideProxy(cidrs []string) bool {
	return slices.ContainsFunc(cidrs, func(c string) bool {
		p, err := netip.ParsePrefix(c)
		if err != nil {
			return false
		}
		return p.Addr().Is4() && p.Bits() < 24 || p.Addr().Is6() && p.Bits() < 48
	})
}

// change is one write of an app's protection (or of the rules for all apps) and its send.
func (g *GuardDeps) change(ctx context.Context, c actions.Call, t guardTarget, write func(*sql.Tx, storedGuard) error) (GuardChangeOut, error) {
	var weak func()
	notice, err := g.apply(ctx, t, func() error {
		return g.DB.WriteTx(ctx, func(tx *sql.Tx) error {
			v, err := guardChange(ctx, tx, c, t.id, g.now(), func(before storedGuard) error { return write(tx, before) })
			weak = func() { g.weakened(context.WithoutCancel(ctx), v, t.id, t.ref, false) }
			return err
		})
	})
	if err != nil {
		return GuardChangeOut{}, err
	}
	if weak != nil {
		weak()
	}
	ctx = context.WithoutCancel(ctx) // it is saved: a caller who left changes nothing now
	g.WriteRestricted(ctx)
	st, err := loadStoredGuard(ctx, g.DB.R, t.id)
	if err != nil {
		return GuardChangeOut{}, err
	}
	return GuardChangeOut{Version: st.version, Status: g.status(t.server, t.id, st), Notice: notice}, nil
}

// GuardRulesIn is the input of guard.rules_set.
type GuardRulesIn struct {
	Service    string      `json:"service,omitempty" doc:"<project>/<service>; empty: the rules for all apps"`
	Version    int64       `json:"version" doc:"the version guard.get gave"`
	Rules      []GuardRule `json:"rules" doc:"the whole list; a rule left out is removed"`
	AckLockout bool        `json:"ack_lockout,omitempty" doc:"save although these rules would refuse the address you are using"`
}

// Validate implements actions.Validator.
func (in GuardRulesIn) Validate() error {
	if err := optionalRef(in.Service); err != nil {
		return err
	}
	id := int64(0)
	if in.Service != "" {
		id = 1
	}
	return checkRules(id, slices.Clone(in.Rules))
}

func (g *GuardDeps) rulesSet(ctx context.Context, c actions.Call, in GuardRulesIn) (GuardChangeOut, error) {
	t, err := g.target(ctx, in.Service)
	if err != nil {
		return GuardChangeOut{}, err
	}
	rules := slices.Clone(in.Rules)
	if err := checkRules(t.id, rules); err != nil {
		return GuardChangeOut{}, actions.InvalidInput("%s", err.Error())
	}
	if !in.AckLockout && refusedNow(rules, c.Actor.Peer()) {
		return GuardChangeOut{}, actions.ConflictCode("needs_ack", "these rules would refuse the address you are using; save again with ack_lockout to keep them anyway")
	}
	if err := g.countryCheck(ctx, t, rules); err != nil {
		return GuardChangeOut{}, err
	}
	warning := ""
	out, err := g.change(ctx, c, t, func(tx *sql.Tx, before storedGuard) error {
		if before.version != in.Version && (before.exists || in.Version != 0) {
			return actions.ConflictCode("guard_changed", "the protection was changed meanwhile: load it again")
		}
		if t.id != 0 {
			domains, claimed, err := domainsOf(ctx, tx, t.id)
			if err != nil {
				return err
			}
			for _, r := range rules {
				if r.State != "off" && r.Action == edgepolicy.ActionCheck && domains == 0 {
					return actions.ConflictCode("guard_no_https", "the browser check needs HTTPS, so an app that only has a public port cannot have it")
				}
				byAddress := r.Action == edgepolicy.ActionOnly || r.Action == edgepolicy.ActionAllow && len(r.Match.CIDRs) > 0
				if r.State != "off" && byAddress && claimed != "" {
					return actions.ConflictCode("guard_edge_claims", "%s is behind Cloudflare, so ServerDock cannot prove who a visitor is. Use an access rule in Cloudflare for this name", agent.CleanText(claimed, 253))
				}
			}
		}
		ends := changedEnds(before.rules, rules)
		if len(ends) > 0 {
			servers := []string{t.server}
			if t.id == 0 {
				names, err := txServers(ctx, tx)
				if err != nil {
					return err
				}
				servers = append(servers, names...)
			}
			var err error
			if warning, err = g.checkClocks(servers, ends); err != nil {
				return err
			}
		}
		if err := writeRules(ctx, tx, t.id, before.rules, rules, g.now()); err != nil {
			return err
		}
		servers := []string{t.server}
		if t.id == 0 {
			names, err := txServers(ctx, tx)
			if err != nil {
				return err
			}
			servers = append([]string{""}, names...)
		}
		for _, server := range servers {
			n, err := serverCIDRs(ctx, tx, server)
			if err != nil {
				return err
			}
			if n > MaxServerCIDRs {
				return actions.InvalidInput("the rules of one server hold at most %d addresses and ranges", MaxServerCIDRs)
			}
		}
		return nil
	})
	if err == nil && warning != "" {
		out.Notice = strings.TrimSpace(out.Notice + " " + warning)
	}
	return out, err
}

// changedEnds are the ends that this save sets or moves.
func changedEnds(before, rules []GuardRule) (ends []int64) {
	was := map[int64]string{}
	for _, r := range before {
		was[r.ID] = r.Until
	}
	for _, r := range rules {
		if until, err := r.until(); err == nil && until != 0 && r.State != "off" && (r.ID == 0 || was[r.ID] != r.Until) {
			ends = append(ends, until)
		}
	}
	return ends
}

func txServers(ctx context.Context, q queryer) (names []string, err error) {
	err = queryEach(ctx, q, `SELECT name FROM servers`, nil, func(rows *sql.Rows) error {
		var n string
		if err := rows.Scan(&n); err != nil {
			return err
		}
		names = append(names, n)
		return nil
	})
	return names, err
}

// GuardAttackIn is the input of guard.attack_set.
type GuardAttackIn struct {
	Service string `json:"service" doc:"<project>/<service>"`
	Hours   int    `json:"hours" doc:"1 to 24: Under attack for that long from now; 0: end it"`
}

// Validate implements actions.Validator.
func (in GuardAttackIn) Validate() error {
	if in.Hours < 0 || in.Hours > 24 {
		return errors.New("Under attack lasts 1 to 24 hours")
	}
	_, _, err := splitRef(in.Service)
	return err
}

func (g *GuardDeps) attackSet(ctx context.Context, c actions.Call, in GuardAttackIn) (GuardChangeOut, error) {
	t, err := g.target(ctx, in.Service)
	if err != nil {
		return GuardChangeOut{}, err
	}
	var until any
	warning := ""
	if in.Hours > 0 {
		end := g.now().Add(time.Duration(in.Hours) * time.Hour).Unix()
		if warning, err = g.checkClocks([]string{t.server}, []int64{end}); err != nil {
			return GuardChangeOut{}, err
		}
		until = end
	}
	out, err := g.change(ctx, c, t, func(tx *sql.Tx, _ storedGuard) error {
		_, err := tx.ExecContext(ctx, `UPDATE app_guard SET attack_until = ?, enabled = CASE WHEN ? IS NULL THEN enabled ELSE 1 END WHERE service_id = ?`, until, until, t.id)
		return err
	})
	if err == nil && warning != "" {
		out.Notice = strings.TrimSpace(out.Notice + " " + warning)
	}
	return out, err
}

// GuardSettingsIn is the input of guard.settings_set.
type GuardSettingsIn struct {
	Version         int64 `json:"version" doc:"rules_version of guard.overview"`
	LogMB           int   `json:"log_mb" doc:"request logs per server in MB, 50 to 2000"`
	MemberAddresses bool  `json:"member_addresses" doc:"members and API tokens see visitor addresses"`
}

// Validate implements actions.Validator.
func (in GuardSettingsIn) Validate() error {
	if in.LogMB < 50 || in.LogMB > 2000 {
		return errors.New("the log size is 50 to 2000 MB")
	}
	return nil
}

func (g *GuardDeps) settingsSet(ctx context.Context, c actions.Call, in GuardSettingsIn) (GuardChangeOut, error) {
	return g.change(ctx, c, guardTarget{}, func(tx *sql.Tx, before storedGuard) error {
		if before.version != in.Version {
			return actions.ConflictCode("guard_changed", "the protection was changed meanwhile: load it again")
		}
		_, err := tx.ExecContext(ctx, `UPDATE guard_settings SET log_mb = ?, member_addresses = ? WHERE id = 1`, in.LogMB, in.MemberAddresses)
		return err
	})
}

// GuardOverviewApp is one protected app in the overview.
type GuardOverviewApp struct {
	Service     string      `json:"service"`
	Server      string      `json:"server,omitempty"`
	Status      GuardStatus `json:"status"`
	AttackUntil string      `json:"attack_until,omitempty"`
}

// GuardOverviewOut is the output of guard.overview.
type GuardOverviewOut struct {
	Apps            []GuardOverviewApp `json:"apps" doc:"apps that ask for protection"`
	RulesVersion    int64              `json:"rules_version"`
	RulesStatus     GuardStatus        `json:"rules_status" doc:"the rules for all apps on this server"`
	ServersBehind   []string           `json:"servers_behind" doc:"enrolled servers that have not confirmed the rules for all apps"`
	LogMB           int                `json:"log_mb"`
	MemberAddresses bool               `json:"member_addresses"`
}

// guardedApps are the services that have settings or rules of their own.
func (g *GuardDeps) guardedApps(ctx context.Context) (out []guardTarget, err error) {
	err = queryEach(ctx, g.DB.R, `SELECT s.id, p.name || '/' || s.name, ifnull(p.server_name, '') FROM services s JOIN projects p ON p.id = s.project_id
		WHERE s.id IN (SELECT service_id FROM app_guard UNION SELECT service_id FROM guard_rules) ORDER BY 2`, nil, func(rows *sql.Rows) error {
		var t guardTarget
		if err := rows.Scan(&t.id, &t.ref, &t.server); err != nil {
			return err
		}
		out = append(out, t)
		return nil
	})
	return out, err
}

func (g *GuardDeps) overview(ctx context.Context) (GuardOverviewOut, error) {
	out := GuardOverviewOut{Apps: []GuardOverviewApp{}, ServersBehind: []string{}}
	apps, err := g.guardedApps(ctx)
	if err != nil {
		return out, err
	}
	for _, t := range apps {
		st, err := loadStoredGuard(ctx, g.DB.R, t.id)
		if err != nil {
			return out, err
		}
		if !st.live(g.now()).protective() {
			continue
		}
		out.Apps = append(out.Apps, GuardOverviewApp{Service: t.ref, Server: t.server, Status: g.status(t.server, t.id, st), AttackUntil: stampUntil(st.attackUntil, g.now())})
	}
	all, err := loadStoredGuard(ctx, g.DB.R, 0)
	if err != nil {
		return out, err
	}
	out.RulesVersion, out.LogMB, out.MemberAddresses = all.version, all.logMB, all.memberAddresses
	out.RulesStatus = g.status("", 0, all)
	names, err := g.serverNames(ctx)
	if err != nil {
		return out, err
	}
	for _, n := range names {
		if len(all.live(g.now()).policy().Rules) > 0 && g.status(n, 0, all).State == GuardNotEnforced {
			out.ServersBehind = append(out.ServersBehind, n)
		}
	}
	return out, nil
}

// AppProtection is the word on the ShieldDock card: off, on or attention.
func (g *GuardDeps) AppProtection(ctx context.Context) string {
	o, err := g.overview(ctx)
	if err != nil {
		return "attention"
	}
	word := "off"
	states := []string{o.RulesStatus.State}
	for _, a := range o.Apps {
		states = append(states, a.Status.State)
	}
	for _, s := range states {
		switch s {
		case GuardNotEnforced, GuardPartly:
			return "attention"
		case GuardEnforcing, GuardWatching:
			word = "on"
		}
	}
	if len(o.ServersBehind) > 0 {
		return "attention"
	}
	return word
}

// GuardBansIn is the input of guard.bans.
type GuardBansIn struct {
	Server string `json:"server,omitempty" doc:"empty: this server"`
	Cursor string `json:"cursor,omitempty" doc:"next of the page before"`
}

// Validate implements actions.Validator.
func (in GuardBansIn) Validate() error {
	if len(in.Server) > 64 || len(in.Cursor) > 400 {
		return errors.New("the server or the cursor is too long")
	}
	return nil
}

// GuardBan is one ban or slowing.
type GuardBan struct {
	Service string `json:"service"`
	Domain  string `json:"domain,omitempty" doc:"empty: the whole app; \":port\": its public port"`
	Address string `json:"address"`
	Reason  string `json:"reason" doc:"probes, missing_pages or slow_scan"`
	PerMin  int    `json:"per_min,omitempty" doc:"0: refused; else slowed to this rate"`
	Since   string `json:"since"`
	Until   string `json:"until"`
	Strikes int    `json:"strikes"`
	Hits    int64  `json:"hits" doc:"requests since the ban: still trying"`
}

// GuardRange is "Block this range?".
type GuardRange struct {
	Service string `json:"service"`
	Range   string `json:"range"`
	Bans    int    `json:"bans"`
	Search  bool   `json:"search_engine,omitempty"`
}

// GuardBansOut is the output of guard.bans.
type GuardBansOut struct {
	Bans   []GuardBan   `json:"bans"`
	Ranges []GuardRange `json:"ranges"`
	Next   string       `json:"next,omitempty"`
	Full   bool         `json:"full,omitempty" doc:"the ban table is full"`
}

// appsOn names the services of one server: what the server says about another is dropped.
func (g *GuardDeps) appsOn(ctx context.Context, server string) (map[int64]string, error) {
	out := map[int64]string{}
	err := queryEach(ctx, g.DB.R, `SELECT s.id, p.name || '/' || s.name FROM services s JOIN projects p ON p.id = s.project_id
		WHERE ifnull(p.server_name, '') = ? COLLATE NOCASE`, []any{server}, func(rows *sql.Rows) error {
		var id int64
		var ref string
		if err := rows.Scan(&id, &ref); err != nil {
			return err
		}
		out[id] = ref
		return nil
	})
	return out, err
}

func (g *GuardDeps) bans(ctx context.Context, in GuardBansIn) (GuardBansOut, error) {
	out := GuardBansOut{Bans: []GuardBan{}, Ranges: []GuardRange{}}
	apps, err := g.appsOn(ctx, in.Server)
	if err != nil {
		return out, err
	}
	res, err := g.guardRead(ctx, in.Server, edgepolicy.ReadArgs{Cursor: in.Cursor})
	if err != nil {
		return out, err
	}
	stamp := func(u int64) string { return time.Unix(max(u, 0), 0).UTC().Format(time.RFC3339) }
	for _, b := range res.Bans[:min(len(res.Bans), 1000)] {
		ref, ok := apps[b.Service]
		if !ok || b.BanKey.Validate() != nil {
			continue
		}
		out.Bans = append(out.Bans, GuardBan{Service: ref, Domain: b.Domain, Address: b.Address, Reason: agent.CleanText(b.Reason, 32), PerMin: b.PerMin,
			Since: stamp(b.Since), Until: stamp(b.Until), Strikes: b.Strikes, Hits: b.Hits})
	}
	for _, r := range res.Ranges[:min(len(res.Ranges), 100)] {
		if ref, ok := apps[r.Service]; ok {
			out.Ranges = append(out.Ranges, GuardRange{Service: ref, Range: agent.CleanText(r.Range, 64), Bans: r.Bans, Search: r.Search})
		}
	}
	for _, a := range res.Apps {
		out.Full = out.Full || a.BansFull
	}
	out.Next = agent.CleanText(res.Next, 400)
	return out, nil
}

// GuardUnbanIn is the input of guard.unban.
type GuardUnbanIn struct {
	Service string `json:"service"`
	Domain  string `json:"domain,omitempty"`
	Address string `json:"address" doc:"as guard.bans shows it"`
}

// Validate implements actions.Validator.
func (in GuardUnbanIn) Validate() error {
	if _, _, err := splitRef(in.Service); err != nil {
		return err
	}
	return edgepolicy.BanKey{Service: 1, Domain: in.Domain, Address: in.Address}.Validate()
}

// GuardUnbanOut is the output of guard.unban.
type GuardUnbanOut struct {
	Removed bool `json:"removed" doc:"the server took the request; also when there was no such ban"`
}

func (g *GuardDeps) unbanOn(ctx context.Context, server string, k edgepolicy.BanKey) error {
	c, release, err := g.guardOn(ctx, server)
	if err != nil {
		return err
	}
	defer release()
	ctx, cancel := context.WithTimeout(ctx, guardBound)
	defer cancel()
	var out json.RawMessage
	if err := c.GuardCall(ctx, agent.OpGuardUnban, k, &out); err != nil {
		return actions.Unavailable("the ban was not removed: the server did not answer")
	}
	return nil
}

func (g *GuardDeps) unban(ctx context.Context, in GuardUnbanIn) (GuardUnbanOut, error) {
	t, err := g.target(ctx, in.Service)
	if err != nil {
		return GuardUnbanOut{}, err
	}
	if err := g.unbanOn(ctx, t.server, edgepolicy.BanKey{Service: t.id, Domain: in.Domain, Address: in.Address}); err != nil {
		return GuardUnbanOut{}, err
	}
	return GuardUnbanOut{Removed: true}, nil
}

// RestrictedFile names, in DATA, the apps that are "only these" or "only through
// Cloudflare": `state restore` and a downgrade read it, because an older database may not
// know.
const RestrictedFile = "restricted-apps.json"

// WriteRestricted rewrites the list when it changed. A failure is logged.
func (g *GuardDeps) WriteRestricted(ctx context.Context) {
	if g.Data == "" {
		return
	}
	names := []string{}
	err := queryEach(ctx, g.DB.R, `SELECT p.name || '/' || s.name FROM services s JOIN projects p ON p.id = s.project_id
		LEFT JOIN app_guard x ON x.service_id = s.id WHERE ifnull(x.enabled, 1) = 1 AND (ifnull(x.cloudflare_only, 0) = 1
		OR EXISTS (SELECT 1 FROM guard_rules r WHERE r.service_id = s.id AND r.action = 'only' AND r.state = 'on')) ORDER BY 1`, nil, func(rows *sql.Rows) error {
		var n string
		if err := rows.Scan(&n); err != nil {
			return err
		}
		names = append(names, n)
		return nil
	})
	if err == nil {
		var b []byte
		if b, err = json.Marshal(names); err == nil {
			path := filepath.Join(g.Data, RestrictedFile)
			if old, rerr := os.ReadFile(path); rerr == nil && string(old) == string(b) {
				return
			}
			g.fileMu.Lock()
			defer g.fileMu.Unlock()
			if err = os.WriteFile(path+".tmp", b, 0o600); err == nil {
				err = os.Rename(path+".tmp", path)
			}
		}
	}
	if err != nil && g.Log != nil {
		g.Log.Warn("the list of restricted apps was not written", "err", err.Error())
	}
}

// ShieldConsoleIn is a request left by `serverdock shield off` or `shield unban`.
type ShieldConsoleIn struct {
	Off   string `json:"off,omitempty" doc:"<project>/<service> to switch off"`
	Unban string `json:"unban,omitempty" doc:"an address whose bans are removed"`
}

// Validate implements actions.Validator.
func (in ShieldConsoleIn) Validate() error {
	switch {
	case (in.Off == "") == (in.Unban == ""):
		return errors.New("name an app to switch off, or an address to unban")
	case in.Off != "":
		_, _, err := splitRef(in.Off)
		return err
	}
	_, err := banAddressOf(in.Unban)
	return err
}

// ShieldConsoleOut says what was done.
type ShieldConsoleOut struct {
	Done string `json:"done"`
}

func (g *GuardDeps) consoleApply(ctx context.Context, c actions.Call, in ShieldConsoleIn) (ShieldConsoleOut, error) {
	if in.Off != "" {
		t, err := g.target(ctx, in.Off)
		if err != nil {
			return ShieldConsoleOut{}, err
		}
		var verdict func()
		mutate := func() error {
			return g.DB.WriteTx(ctx, func(tx *sql.Tx) error {
				v, err := guardChange(ctx, tx, c, t.id, g.now(), func(storedGuard) error {
					_, err := tx.ExecContext(ctx, `UPDATE app_guard SET enabled = 0 WHERE service_id = ?`, t.id)
					return err
				})
				verdict = func() { g.weakened(context.WithoutCancel(ctx), v, t.id, t.ref, true) }
				return err
			})
		}
		// Saved whether or not its server is there: it arrives at the next sync.
		notice, err := g.apply(ctx, t, mutate)
		if err != nil && t.server != "" && verdict == nil {
			notice, err = "Saved; the server gets it when it connects.", mutate()
		}
		if err != nil {
			return ShieldConsoleOut{}, err
		}
		if verdict != nil {
			verdict()
		}
		g.WriteRestricted(context.WithoutCancel(ctx))
		return ShieldConsoleOut{Done: strings.TrimSpace("Protection of " + t.ref + " is switched off; its settings are kept. " + notice)}, nil
	}
	want, err := banAddressOf(in.Unban)
	if err != nil {
		return ShieldConsoleOut{}, actions.InvalidInput("%s", err.Error())
	}
	names, err := g.serverNames(ctx)
	if err != nil {
		return ShieldConsoleOut{}, err
	}
	removed, missed := 0, 0
	for _, server := range append([]string{""}, names...) {
		cursor := ""
		var keys []edgepolicy.BanKey
		for range 8 {
			res, err := g.guardRead(ctx, server, edgepolicy.ReadArgs{Cursor: cursor})
			if err != nil {
				missed++
				break
			}
			for _, b := range res.Bans {
				if b.Address == want {
					keys = append(keys, b.BanKey)
				}
			}
			if cursor = res.Next; cursor == "" {
				break
			}
		}
		for _, k := range keys {
			if g.unbanOn(ctx, server, k) == nil {
				removed++
			}
		}
	}
	done := fmt.Sprintf("Removed %d ban(s).", removed)
	if missed > 0 {
		done += fmt.Sprintf(" %d server(s) did not answer; a restart of their agent clears their bans.", missed)
	}
	return ShieldConsoleOut{Done: done}, nil
}

// SwitchOff is `shield off` with the server stopped: the settings stay, nothing is refused.
func (g *GuardDeps) SwitchOff(ctx context.Context, ref string) error {
	t, err := g.target(ctx, ref)
	if err != nil {
		return err
	}
	return g.DB.WriteTx(ctx, func(tx *sql.Tx) error {
		res, err := tx.ExecContext(ctx, `UPDATE app_guard SET enabled = 0, version = version + 1, updated_at = ? WHERE service_id = ?`, g.now().Unix(), t.id)
		if err != nil {
			return err
		}
		if n, err := res.RowsAffected(); err != nil || n == 0 {
			return errors.Join(err, actions.NotFound("%s has no protection settings", agent.CleanText(ref, 130)))
		}
		return nil
	})
}

// ShieldConsoleReason is why the console request runs unattended.
const ShieldConsoleReason = "only carries out what `serverdock shield off` or `shield unban` left in DATA/run/shield, which only the service user can write"

// RegisterGuardActions registers the guard.* actions. None is offered to AI clients,
// webhooks or change requests.
func RegisterGuardActions(r *actions.Registry, g *GuardDeps) {
	if g.Live != nil {
		g.WriteRestricted(context.Background())
	}
	actions.Register(r, actions.Def[GuardGetIn, GuardGetOut]{
		Name: "guard.get", Summary: "The protection of one app (or the rules for all apps): settings, rules, state as its server confirmed it, and counters. No visitor address.",
		// Write scope: not for AI clients, which only read.
		Risk: actions.RiskRead, Scope: actions.ScopeWrite,
		Target: func(in GuardGetIn) string { return in.Service },
		Execute: func(ctx context.Context, c actions.Call, in GuardGetIn) (GuardGetOut, error) {
			return g.get(ctx, c.Actor, in)
		},
	})
	actions.Register(r, actions.Def[GuardSetIn, GuardChangeOut]{
		Name: "guard.set", Summary: "Save the protection and request log settings of one app. A change that makes protection weaker needs a fresh second factor.",
		Risk: actions.RiskMutate, Scope: actions.ScopeAdmin, SessionOnly: true,
		Target:  func(in GuardSetIn) string { return in.Service },
		Execute: g.set,
	})
	actions.Register(r, actions.Def[GuardRulesIn, GuardChangeOut]{
		Name: "guard.rules_set", Summary: "Save the rules of one app or of all apps. A change that makes protection weaker needs a fresh second factor.",
		Risk: actions.RiskMutate, Scope: actions.ScopeAdmin, SessionOnly: true,
		Target: func(in GuardRulesIn) string {
			if in.Service == "" {
				return "all apps"
			}
			return in.Service
		},
		Execute: g.rulesSet,
	})
	actions.Register(r, actions.Def[GuardAttackIn, GuardChangeOut]{
		Name: "guard.attack_set", Summary: "Switch Under attack on for 1 to 24 hours, or end it. Ending it early needs a fresh second factor.",
		Risk: actions.RiskMutate, Scope: actions.ScopeAdmin, SessionOnly: true,
		Target:  func(in GuardAttackIn) string { return in.Service },
		Execute: g.attackSet,
	})
	actions.Register(r, actions.Def[GuardSettingsIn, GuardChangeOut]{
		Name: "guard.settings_set", Summary: "The size of the request logs per server, and whether members and API tokens see visitor addresses.",
		Risk: actions.RiskMutate, Scope: actions.ScopeAdmin, SessionOnly: true,
		Target:  func(GuardSettingsIn) string { return "request logs" },
		Execute: g.settingsSet,
	})
	actions.Register(r, actions.Def[actions.None, GuardOverviewOut]{
		Name: "guard.overview", Summary: "The protection of all apps and of the rules for all apps.",
		Risk: actions.RiskRead, Scope: actions.ScopeAdmin, SessionOnly: true,
		Execute: func(ctx context.Context, _ actions.Call, _ actions.None) (GuardOverviewOut, error) {
			return g.overview(ctx)
		},
	})
	actions.Register(r, actions.Def[GuardBansIn, GuardBansOut]{
		Name: "guard.bans", Summary: "The active bans and slowed addresses of one server, in pages.",
		Risk: actions.RiskRead, Scope: actions.ScopeAdmin, SessionOnly: true,
		Execute: func(ctx context.Context, _ actions.Call, in GuardBansIn) (GuardBansOut, error) {
			return g.bans(ctx, in)
		},
	})
	actions.Register(r, actions.Def[GuardUnbanIn, GuardUnbanOut]{
		Name: "guard.unban", Summary: "Remove one ban. Needs a fresh second factor.",
		Risk: actions.RiskMutate, Scope: actions.ScopeAdmin, SessionOnly: true, Sensitive: true,
		Target: func(in GuardUnbanIn) string { return in.Service },
		Execute: func(ctx context.Context, _ actions.Call, in GuardUnbanIn) (GuardUnbanOut, error) {
			return g.unban(ctx, in)
		},
	})
	actions.Register(r, actions.Def[ShieldConsoleIn, ShieldConsoleOut]{
		Name: "shield.console_apply", Summary: "Console only: carry out `serverdock shield off` or `shield unban`.",
		Risk: actions.RiskMutate, Scope: actions.ScopeAdmin, ConsoleOnly: true, System: ShieldConsoleReason,
		Target: func(in ShieldConsoleIn) string {
			if in.Off != "" {
				return in.Off
			}
			return "bans"
		},
		Execute: g.consoleApply,
	})
}
