package deploy

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/netip"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/actions"
	"github.com/Docker-Hunterpedia/serverdock/internal/cfanalytics"
	"github.com/Docker-Hunterpedia/serverdock/internal/edgepolicy"
	"github.com/Docker-Hunterpedia/serverdock/internal/shield"
)

type ctlRig struct {
	*guardRig
	g    *GuardDeps
	eps  *shield.Episodes
	ref  string
	read edgepolicy.ReadResult // what the server says, when set
	ops  []string
}

// readCaller answers guard_read and guard_unban from the rig.
type readCaller struct{ r *ctlRig }

func (c readCaller) GuardCall(ctx context.Context, op string, args, dst any) error {
	b, _ := json.Marshal(args)
	c.r.ops = append(c.r.ops, op+" "+string(b))
	out, _ := json.Marshal(c.r.read)
	if op != "guard_read" {
		out = []byte(`{}`)
	}
	return json.Unmarshal(out, dst)
}

func newCtlRig(t *testing.T) *ctlRig {
	t.Helper()
	r := &ctlRig{guardRig: newGuardRig(t)}
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	r.eps = shield.NewEpisodes(context.Background(), shield.EpisodesDeps{Store: r.st, Log: log, Now: r.clock})
	r.g = &GuardDeps{DB: r.st, Data: t.TempDir(), Log: log, Routes: r.routes, Episodes: r.eps, Run: r.inv, Now: r.clock}
	r.g.local = readCaller{r}
	RegisterGuardActions(r.reg, r.g)
	if err := r.st.R.QueryRow(`SELECT p.name || '/' || s.name FROM services s JOIN projects p ON p.id = s.project_id WHERE s.id = ?`, r.svc).Scan(&r.ref); err != nil {
		t.Fatal(err)
	}
	return r
}

func (r *ctlRig) admin(fresh bool) actions.Actor {
	until := r.clock().Add(-time.Minute)
	if fresh {
		until = r.clock().Add(5 * time.Minute)
	}
	return actions.UserSessionActor("1", "pub", actions.RoleAdmin, actions.ScopeAdmin, until).WithPeer(netip.MustParseAddr("203.0.113.9"))
}

func (r *ctlRig) invoke(actor actions.Actor, name string, in any) (any, error) {
	b, err := json.Marshal(in)
	if err != nil {
		r.t.Fatal(err)
	}
	res, err := r.reg.Invoke(context.Background(), actor, name, b, actions.Options{})
	return res.Out, err
}

func (r *ctlRig) get() GuardGetOut {
	r.t.Helper()
	out, err := r.invoke(r.admin(true), "guard.get", GuardGetIn{Service: r.ref})
	if err != nil {
		r.t.Fatal(err)
	}
	return out.(GuardGetOut)
}

func (r *ctlRig) set(fresh bool, change func(*GuardSettings)) (GuardChangeOut, error) {
	r.t.Helper()
	cur := r.get()
	s := *cur.Settings
	change(&s)
	out, err := r.invoke(r.admin(fresh), "guard.set", GuardSetIn{Service: r.ref, Version: cur.Version, Settings: s})
	o, _ := out.(GuardChangeOut)
	return o, err
}

func (r *ctlRig) rules(fresh bool, rules ...GuardRule) (GuardChangeOut, error) {
	r.t.Helper()
	out, err := r.invoke(r.admin(fresh), "guard.rules_set", GuardRulesIn{Service: r.ref, Version: r.get().Version, Rules: rules})
	o, _ := out.(GuardChangeOut)
	return o, err
}

// code is the word of a refusal the panel acts on.
func code(err error) string {
	var de *actions.DeniedError
	if errors.As(err, &de) {
		return de.Code
	}
	var ue *actions.UserError
	if errors.As(err, &ue) {
		return ue.Code
	}
	return ""
}

func TestGuardSetStepUpAndState(t *testing.T) {
	r := newCtlRig(t)
	if got := r.get(); got.Status.State != GuardOff || got.Version != 0 {
		t.Fatalf("%+v", got)
	}
	if w := r.g.AppProtection(context.Background()); w != "off" {
		t.Error(w)
	}
	out, err := r.set(false, func(s *GuardSettings) { s.VisitorPerMin = 600 })
	if err != nil {
		t.Fatal("tightening asks for nothing:", err)
	}
	if out.Status.State != GuardEnforcing || out.Status.Confirmed != out.Version || out.Status.ConfirmedAt == "" {
		t.Fatalf("%+v", out)
	}
	if w := r.g.AppProtection(context.Background()); w != "on" {
		t.Error(w)
	}
	for name, loosen := range map[string]func(*GuardSettings){
		"higher":  func(s *GuardSettings) { s.VisitorPerMin = 700 },
		"removed": func(s *GuardSettings) { s.VisitorPerMin, s.VisitorBurst = 0, 0 },
		"proxy": func(s *GuardSettings) {
			s.Proxy = &edgepolicy.OwnProxy{Header: "X-Real-IP", CIDRs: []string{"198.51.100.4"}}
		},
		"skip": func(s *GuardSettings) { s.Excluded = append(s.Excluded, "/x/") },
	} {
		if _, err := r.set(false, loosen); code(err) != "mfa_required" {
			t.Errorf("%s: %v", name, err)
		}
	}
	if got := r.get(); got.Settings.VisitorPerMin != 600 || got.Version != out.Version || got.Settings.Proxy != nil {
		t.Fatalf("a refused change was written: %+v", got.Settings)
	}
	if len(r.eps.Open()) != 0 {
		t.Fatal("an alert for a change that was not made")
	}
	if _, err := r.set(true, func(s *GuardSettings) { s.VisitorPerMin = 700 }); err != nil {
		t.Fatal(err)
	}
	if eps := r.eps.Open(); len(eps) != 1 || eps[0].Source != shield.SourceProtectionWeakened || strings.Contains(eps[0].Title, "203.0.113") {
		t.Fatalf("%+v", eps)
	}
	// An old version is refused.
	_, err = r.invoke(r.admin(true), "guard.set", GuardSetIn{Service: r.ref, Version: out.Version, Settings: *r.get().Settings})
	if code(err) != "guard_changed" {
		t.Fatal(err)
	}
}

func TestGuardBansStartInWatch(t *testing.T) {
	r := newCtlRig(t)
	out, err := r.set(false, func(s *GuardSettings) { s.Bans = "on" })
	if err != nil {
		t.Fatal(err)
	}
	got := r.get()
	if out.Status.State != GuardWatching || got.BansWatchUntil != r.clock().Add(24*time.Hour).UTC().Format(time.RFC3339) {
		t.Fatalf("%+v %q", out.Status, got.BansWatchUntil)
	}
	// Saving again does not start the watch anew; switching the probe pack on has its own.
	r.now = r.now.Add(25 * time.Hour)
	if _, err := r.set(false, func(s *GuardSettings) { s.Probes = "on" }); err != nil {
		t.Fatal(err)
	}
	if got := r.get(); got.BansWatchUntil != "" || got.ProbesUntil == "" || got.Status.State != GuardEnforcing {
		t.Fatalf("%+v", got)
	}
}

func TestGuardRulesRefusals(t *testing.T) {
	r := newCtlRig(t)
	only := GuardRule{Name: "office", Action: "only", Match: edgepolicy.Match{CIDRs: []string{"198.51.100.7"}}}
	_, err := r.rules(true, only)
	if code(err) != "needs_ack" {
		t.Fatal("the saver would be locked out:", err)
	}
	only.Match.CIDRs = append(only.Match.CIDRs, "203.0.113.0/24")
	out, err := r.rules(false, only)
	if err != nil || out.Status.State != GuardEnforcing || !out.Status.Closed {
		t.Fatalf("%+v %v", out, err)
	}
	if b, err := os.ReadFile(filepath.Join(r.g.Data, RestrictedFile)); err != nil || string(b) != `["`+r.ref+`"]` {
		t.Fatalf("%s %v", b, err)
	}
	stored := r.get().Rules
	if stored[0].Match.CIDRs[0] != "198.51.100.7/32" {
		t.Fatal(stored)
	}
	// A name behind Cloudflare cannot be added now, and the rule cannot be saved with one.
	tx, err := r.st.W.Begin()
	if err != nil {
		t.Fatal(err)
	}
	if err := CheckEdgeChange(context.Background(), tx, r.svc, "shop.example.com", EdgeProxied); code(err) != "guard_edge_claims" {
		t.Error(err)
	}
	if err := CheckEdgeChange(context.Background(), tx, r.svc2, "shop.example.com", EdgeProxied); err != nil {
		t.Error("another app:", err)
	}
	_ = tx.Rollback()
	mustExec(t, r.st, `UPDATE domains SET proxied = 1 WHERE service_id = ? AND kind = 'app'`, r.svc)
	if _, err := r.rules(true, stored...); code(err) != "guard_edge_claims" {
		t.Error(err)
	}
	mustExec(t, r.st, `UPDATE domains SET proxied = 0 WHERE service_id = ?`, r.svc)
	// Removing it needs the second factor, and the list of restricted apps empties.
	if _, err := r.rules(false); code(err) != "mfa_required" {
		t.Fatal(err)
	}
	if _, err := r.rules(true); err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(filepath.Join(r.g.Data, RestrictedFile)); string(b) != `[]` {
		t.Fatalf("%s", b)
	}
	// Without a domain there is no browser check.
	mustExec(t, r.st, `DELETE FROM domains WHERE service_id = ?`, r.svc)
	if _, err := r.set(true, func(s *GuardSettings) { s.BrowserCheck = true }); code(err) != "guard_no_https" {
		t.Error(err)
	}
	if _, err := r.rules(true, GuardRule{Name: "c", Action: "check", Match: edgepolicy.Match{Paths: []string{"/a"}}}); code(err) != "guard_no_https" {
		t.Error(err)
	}
	// A country rule needs the data on the server.
	if _, err := r.rules(true, GuardRule{Name: "c", Action: "block", Match: edgepolicy.Match{Countries: []string{"DE"}}}); code(err) != "guard_country_data" {
		t.Error(err)
	}
}

func TestGuardProxyAndLogBounds(t *testing.T) {
	r := newCtlRig(t)
	for _, cidr := range []string{"10.250.9.0/24", "173.245.48.0/24", "198.0.0.0/8"} {
		_, err := r.set(true, func(s *GuardSettings) { s.Proxy = &edgepolicy.OwnProxy{Header: "X-Real-IP", CIDRs: []string{cidr}} })
		if !errors.Is(err, actions.ErrInvalidInput) {
			t.Errorf("%s: %v", cidr, err)
		}
	}
	// A project's own network, outside the default pool.
	mustExec(t, r.st, `UPDATE projects SET subnet = '192.168.50.0/24'`)
	if _, err := r.set(true, func(s *GuardSettings) {
		s.Proxy = &edgepolicy.OwnProxy{Header: "X-Real-IP", CIDRs: []string{"192.168.50.9"}}
	}); err == nil {
		t.Error("a container network was accepted as a proxy")
	}
	// The 41st log.
	for i := range 40 {
		mustExec(t, r.st, `INSERT INTO services(project_id, name, image_ref, health_kind, health_timeout_s, health_passes, strategy, drain_s, stop_grace_s, created_at, updated_at)
			SELECT project_id, 'l' || ?, image_ref, health_kind, health_timeout_s, health_passes, strategy, drain_s, stop_grace_s, created_at, updated_at FROM services WHERE id = ?`, i, r.svc)
		mustExec(t, r.st, `INSERT INTO app_guard(service_id, log_mode, created_at, updated_at) SELECT id, 'all', 1, 1 FROM services WHERE name = 'l' || ?`, i)
	}
	if _, err := r.set(true, func(s *GuardSettings) { s.Log.Mode = "errors" }); code(err) != "guard_log_full" {
		t.Error(err)
	}
}

func TestGuardAttack(t *testing.T) {
	r := newCtlRig(t)
	attack := func(fresh bool, hours int) error {
		_, err := r.invoke(r.admin(fresh), "guard.attack_set", GuardAttackIn{Service: r.ref, Hours: hours})
		return err
	}
	if err := attack(false, 2); err != nil {
		t.Fatal(err)
	}
	if err := attack(false, 4); err != nil {
		t.Fatal("longer:", err)
	}
	for _, h := range []int{0, 1} {
		if err := attack(false, h); code(err) != "mfa_required" {
			t.Error(h, err)
		}
	}
	r.now = r.now.Add(5 * time.Hour)
	if err := attack(false, 0); err != nil {
		t.Error("it had ended already:", err)
	}
}

// Every row of the plan's table of actions.
func TestGuardActionsWhoMayRunWhat(t *testing.T) {
	r := newCtlRig(t)
	fresh := r.clock().Add(5 * time.Minute)
	member := actions.UserSessionActor("2", "m", actions.RoleMember, actions.ScopeWrite, fresh)
	writeToken := actions.TokenActor("3", actions.RoleAdmin, actions.ScopeWrite)
	adminToken := actions.TokenActor("4", actions.RoleAdmin, actions.ScopeAdmin)
	mcp := actions.MCPActor("5", actions.RoleAdmin)
	inputs := map[string]string{
		"guard.get":            `{"service":"` + r.ref + `"}`,
		"guard.set":            `{"service":"p/s","version":0,"settings":{"log":{"mode":"off"}}}`,
		"guard.rules_set":      `{"version":1,"rules":[]}`,
		"guard.attack_set":     `{"service":"p/s","hours":0}`,
		"guard.settings_set":   `{"log_mb":200,"member_addresses":true}`,
		"guard.overview":       `{}`,
		"guard.bans":           `{}`,
		"guard.unban":          `{"service":"p/s","address":"203.0.113.7/32"}`,
		"shield.console_apply": `{"off":"p/s"}`,

		"requests.search":          `{"service":"p/s"}`,
		"requests.trace":           `{"id":"0123456789abcdef0123456789abcdef"}`,
		"requests.prune":           `{}`,
		"netdata.status":           `{}`,
		"netdata.set":              `{"kind":"tor","auto":false}`,
		"netdata.refresh":          `{"kind":"tor"}`,
		"netdata.remove":           `{"kind":"tor"}`,
		"netdata.tor_accept":       `{"sha256":"` + strings.Repeat("a", 64) + `"}`,
		"netdata.run_refresh":      `{}`,
		"cf_analytics.list":        `{}`,
		"cf_analytics.zone_set":    `{"label":"a","zone_id":"0123456789abcdef0123456789abcdef","token":"test-token-aaaaaaaaaaaaaaaaaaaa1234"}`,
		"cf_analytics.zone_remove": `{"id":1}`,
		"cf_analytics.lookup":      `{"zone":1,"kind":"address","value":"203.0.113.7"}`,
	}
	RegisterRequestActions(r.reg, r.g)
	RegisterNetdataActions(r.reg, r.g)
	cfanalytics.Register(r.reg, cfanalytics.Deps{DB: r.st})
	seen := 0
	for _, info := range r.reg.List() {
		group, _, _ := strings.Cut(info.Name, ".")
		if !slices.Contains([]string{"guard", "requests", "netdata", "cf_analytics"}, group) && info.Name != "shield.console_apply" {
			continue
		}
		seen++
		in, ok := inputs[info.Name]
		if !ok {
			t.Errorf("%s is not in this table", info.Name)
			continue
		}
		for who, actor := range map[string]actions.Actor{"member": member, "write token": writeToken, "admin token": adminToken, "mcp": mcp} {
			err := r.reg.Authorize(context.Background(), actor, info.Name, json.RawMessage(in), actions.Options{})
			may := info.Name == "guard.get" && who != "mcp" ||
				(info.Name == "requests.search" || info.Name == "requests.trace") && who != "mcp"
			if may != (err == nil) {
				t.Errorf("%s as %s: %v", info.Name, who, err)
			}
		}
	}
	if seen != len(inputs) {
		t.Errorf("%d actions for %d rows", seen, len(inputs))
	}
}

// A member sees no address, unless an administrator switched it on.
func TestGuardGetHidesAddresses(t *testing.T) {
	r := newCtlRig(t)
	if _, err := r.rules(true, GuardRule{Name: "b", Action: "block", Match: edgepolicy.Match{CIDRs: []string{"198.51.100.9"}}}); err != nil {
		t.Fatal(err)
	}
	member := actions.UserSessionActor("2", "m", actions.RoleMember, actions.ScopeWrite, r.clock())
	for _, on := range []bool{false, true} {
		if on {
			if _, err := r.invoke(r.admin(true), "guard.settings_set", GuardSettingsIn{LogMB: 200, MemberAddresses: true}); err != nil {
				t.Fatal(err)
			}
		}
		out, err := r.invoke(member, "guard.get", GuardGetIn{Service: r.ref})
		if err != nil {
			t.Fatal(err)
		}
		b, _ := json.Marshal(out)
		if strings.Contains(string(b), "198.51.100.9") != on {
			t.Errorf("switched on %v: %s", on, b)
		}
	}
}

func TestGuardBansAndConsole(t *testing.T) {
	r := newCtlRig(t)
	if _, err := r.set(false, func(s *GuardSettings) { s.VisitorPerMin = 60 }); err != nil {
		t.Fatal(err)
	}
	ban := func(service int64, a string) edgepolicy.Ban {
		return edgepolicy.Ban{BanKey: edgepolicy.BanKey{Service: service, Address: a}, Reason: "probes", Until: r.clock().Unix() + 60}
	}
	r.read = edgepolicy.ReadResult{Bans: []edgepolicy.Ban{ban(r.svc, "203.0.113.7/32"), ban(999, "203.0.113.7/32"), ban(r.svc, "203.0.113.8/32")}}
	out, err := r.invoke(r.admin(true), "guard.bans", GuardBansIn{})
	if err != nil || len(out.(GuardBansOut).Bans) != 2 {
		t.Fatalf("a ban of an app that is not there: %+v %v", out, err)
	}
	if _, err := r.invoke(r.admin(false), "guard.unban", GuardUnbanIn{Service: r.ref, Address: "203.0.113.7/32"}); code(err) != "mfa_required" {
		t.Fatal(err)
	}
	// The console: a request file, carried out by the server.
	dir := filepath.Join(r.g.Data, ConsoleDir)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	write := func(name, body string, mode os.FileMode) {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(body), mode); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(filepath.Join(dir, name), mode); err != nil {
			t.Fatal(err)
		}
	}
	write("others", `{"off":"`+r.ref+`"}`, 0o666)
	r.g.ApplyConsoleRequests(context.Background())
	if r.get().Status.State == GuardOff {
		t.Fatal("a file others can write was used")
	}
	write("a", `{"unban":"203.0.113.7"}`, 0o600)
	write("b", `{"off":"`+r.ref+`"}`, 0o600)
	r.ops = nil
	r.g.ApplyConsoleRequests(context.Background())
	if got := r.get(); got.Status.State != GuardOff || got.Settings.VisitorPerMin != 60 {
		t.Fatalf("%+v", got)
	}
	if n := strings.Count(strings.Join(r.ops, "\n"), "guard_unban"); n != 2 {
		t.Errorf("%d unbans: %q", n, r.ops)
	}
	if left, _ := os.ReadDir(dir); len(left) != 0 {
		t.Error("files left", left)
	}
	// guard.set switches it on again.
	if _, err := r.set(false, func(*GuardSettings) {}); err != nil || r.get().Status.State != GuardEnforcing {
		t.Fatal(err)
	}
}

func TestGuardWatchAlerts(t *testing.T) {
	r := newCtlRig(t)
	if _, err := r.set(false, func(s *GuardSettings) { s.VisitorPerMin = 60 }); err != nil {
		t.Fatal(err)
	}
	r.read = edgepolicy.ReadResult{Apps: []edgepolicy.AppGuard{{Service: r.svc, BansFull: true, SigninUntil: r.clock().Unix() + 60, Missing: []string{"country"}}}}
	sources := func() map[string]bool {
		out := map[string]bool{}
		for _, e := range r.eps.Open() {
			out[e.Source] = true
		}
		return out
	}
	r.g.watch(context.Background())
	r.g.watch(context.Background())
	if got := sources(); len(got) != 3 || !got[shield.SourceAppBansFull] || !got[shield.SourceAppSignin] || !got[shield.SourceAppCountry] || len(r.eps.Open()) != 3 {
		t.Fatalf("%v", got)
	}
	if got := r.get().Status; got.State != GuardPartly {
		t.Errorf("%+v", got)
	}
	// The server saved a newer version than it confirmed.
	mustExec(t, r.st, `UPDATE app_guard SET version = version + 1`)
	r.g.watch(context.Background())
	if !sources()[shield.SourceAppNotEnforced] {
		t.Error(sources())
	}
	// Protection gone: the alerts close after the quiet hour.
	mustExec(t, r.st, `DELETE FROM app_guard`)
	r.g.watch(context.Background())
	r.now = r.now.Add(2 * time.Hour)
	r.g.watch(context.Background())
	if got := sources(); got[shield.SourceAppBansFull] || got[shield.SourceAppNotEnforced] {
		t.Error(got)
	}
}
