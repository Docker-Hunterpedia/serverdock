package main

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/actions"
	"github.com/Docker-Hunterpedia/serverdock/internal/housekeeping"
)

func (g *offRig) call(who actions.Actor, name, in string) (any, error) {
	g.t.Helper()
	res, err := g.reg.Invoke(context.Background(), who, name, json.RawMessage(in), actions.Options{})
	return res.Out, err
}

var (
	sessAdmin = func() actions.Actor {
		return actions.UserSessionActor("1", "s", actions.RoleAdmin, actions.ScopeAdmin, time.Time{})
	}
)

// a notice that is shown now: a local archive, no S3 target.
func (g *offRig) noticeRig() string {
	g.setStrength(strengthStrong)
	g.src.ok = false
	g.archive(100)
	return "state_backup_local_only"
}

func attentionCodes(o housekeeping.MaintenanceOut) map[string]housekeeping.AttentionOut {
	m := map[string]housekeeping.AttentionOut{}
	for _, a := range o.Attention {
		m[a.Code] = a
	}
	return m
}

func TestRollbackNoticeKeyAndOnlyNoticesHaveKeys(t *testing.T) {
	now := time.Date(2026, 12, 11, 12, 0, 0, 0, time.UTC)
	at := time.Date(2026, 12, 10, 11, 0, 5, 700, time.FixedZone("x", 3600))
	since := now.Add(-time.Hour)
	o := housekeeping.MaintenanceOut{Update: housekeeping.UpdateStatusOut{StaleFile: true, DeferredSince: &since, BlockedBy: "x",
		Last: &housekeeping.UpdateLastOut{From: "0.1.0", To: "0.2.0", Outcome: "rolled_back", At: at}}}
	items := attention(o, now)
	got := attentionCodes(housekeeping.MaintenanceOut{Attention: items})
	rb := got["update_rolled_back"]
	if rb.Severity != "info" || rb.DismissKey != "update_rolled_back:0.2.0:2026-12-10T10:00:05Z" || !housekeeping.ValidDismissKey(rb.DismissKey) {
		t.Fatalf("%+v", rb)
	}
	if !strings.Contains(rb.Text, "discarded") {
		t.Fatalf("the text must say what was discarded: %q", rb.Text)
	}
	for _, it := range items {
		if it.Severity == "warning" && it.DismissKey != "" {
			t.Errorf("a problem has a key: %+v", it)
		}
	}
}

func TestDismissHidesOnlyTheItemWithThatComputedKey(t *testing.T) {
	g := newOffRig(t)
	code := g.noticeRig()
	ctx := context.Background()
	if !hasItem(g.status(t, sessAdmin()), code) {
		t.Fatal("the notice is not shown")
	}
	// A planted list with a warning's code and a stale key hides nothing but the match.
	planted, _ := json.Marshal([]dismissal{{Key: "state_backup_none"}, {Key: "update_deferred"}, {Key: "state_backup_stale"}, {Key: "update_rolled_back:0.2.0:2020-01-01T00:00:00Z"}})
	if err := g.m.setMeta(ctx, metaDismissed, string(planted)); err != nil {
		t.Fatal(err)
	}
	if !hasItem(g.status(t, sessAdmin()), code) {
		t.Fatal("a planted entry hid a notice it does not name")
	}
	if _, err := g.call(sessAdmin(), "attention.dismiss", `{"key":"state_backup_local_only"}`); err != nil {
		t.Fatal(err)
	}
	if hasItem(g.status(t, sessAdmin()), code) {
		t.Fatal("the dismissed notice is shown")
	}
	// Hidden for every actor and browser: the list is the server's.
	if hasItem(g.status(t, actions.TokenActor("t", actions.RoleAdmin, actions.ScopeRead)), code) {
		t.Fatal("hidden for one reader only")
	}
	// A different kind of notice (the S3 target saved, switch off) has another key and shows.
	g.src.ok = true
	_ = housekeeping.SetEnabled(ctx, g.m.st.W, housekeeping.TaskStateBackupUpload, false)
	if !hasItem(g.status(t, sessAdmin()), "state_backup_remote_off") {
		t.Fatal("another notice was hidden by the first")
	}
	// Clear brings everything back.
	if _, err := g.call(sessAdmin(), "attention.dismiss", `{"clear":true}`); err != nil {
		t.Fatal(err)
	}
	g.src.ok = false
	if !hasItem(g.status(t, sessAdmin()), code) {
		t.Fatal("clear did not restore the notice")
	}
}

func TestDismissAuthorizationAndKeys(t *testing.T) {
	g := newOffRig(t)
	g.noticeRig()
	for name, who := range map[string]actions.Actor{
		"token admin": actions.TokenActor("t", actions.RoleAdmin, actions.ScopeAdmin), "token read": actions.TokenActor("t", actions.RoleAdmin, actions.ScopeRead), "mcp": actions.MCPActor("m", actions.RoleAdmin),
		"read session": actions.UserSessionActor("1", "s", actions.RoleAdmin, actions.ScopeRead, time.Time{}),
	} {
		if _, err := g.call(who, "attention.dismiss", `{"key":"getting_started"}`); err == nil {
			t.Errorf("%s dismissed", name)
		}
	}
	for _, bad := range []string{`{"key":"state_backup_none"}`, `{"key":"update_deferred"}`, `{"key":"unknown_thing"}`, `{"key":"Bad Key"}`, `{"key":"a:b c"}`,
		`{"key":""}`, `{}`, `{"key":"getting_started","clear":true}`, `{"key":"` + strings.Repeat("a", 41) + `"}`, `{"key":"update_rolled_back:0.2.0:2026-12-10T10:00:05Z"}`} {
		if _, err := g.call(sessAdmin(), "attention.dismiss", bad); err == nil {
			t.Errorf("accepted %s", bad)
		}
	}
	// No step-up: a session whose 2FA window is long past can dismiss. Idempotent, one audit row per call.
	for range 2 {
		out, err := g.call(sessAdmin(), "attention.dismiss", `{"key":"getting_started"}`)
		if err != nil || out.(housekeeping.DismissOut).Dismissed != 1 {
			t.Fatalf("%v %v", out, err)
		}
	}
	if _, err := g.call(sessAdmin(), "attention.dismiss", `{"key":"state_backup_local_only"}`); err != nil {
		t.Fatal(err)
	}
	if _, err := g.call(sessAdmin(), "attention.dismiss", `{"key":"state_backup_local_only"}`); err != nil {
		t.Fatal(err)
	}
	if n := len(parseDismissed(mustMeta(t, g, metaDismissed))); n != 2 {
		t.Fatalf("%d entries (a duplicate was added)", n)
	}
	var rows int
	if err := g.m.st.R.QueryRow(`SELECT COUNT(*) FROM audit_log WHERE action = 'attention.dismiss' AND phase = 'outcome' AND result = 'ok'`).Scan(&rows); err != nil || rows != 4 {
		t.Fatalf("audit rows: %d %v", rows, err)
	}
	var target string
	_ = g.m.st.R.QueryRow(`SELECT target FROM audit_log WHERE action = 'attention.dismiss' ORDER BY id DESC LIMIT 1`).Scan(&target)
	if target != "state_backup_local_only" {
		t.Fatalf("audit target %q", target)
	}
}

func mustMeta(t *testing.T, g *offRig, k string) string {
	t.Helper()
	v, _, err := g.m.getMeta(context.Background(), k)
	if err != nil {
		t.Fatal(err)
	}
	return v
}

func TestDismissedListIsCappedWithGettingStartedExempt(t *testing.T) {
	g := newOffRig(t)
	ctx := context.Background()
	if _, err := g.m.addDismissed(ctx, keyGettingStarted); err != nil {
		t.Fatal(err)
	}
	for i := range 65 {
		if _, err := g.m.addDismissed(ctx, fmt.Sprintf("update_rolled_back:0.%d.0:2026-01-01T00:00:00Z", i)); err != nil {
			t.Fatal(err)
		}
	}
	l := parseDismissed(mustMeta(t, g, metaDismissed))
	if len(l) != maxDismissed+1 || l[0].Key != keyGettingStarted {
		t.Fatalf("%d entries, first %q", len(l), l[0].Key)
	}
	if l[1].Key != "update_rolled_back:0.1.0:2026-01-01T00:00:00Z" {
		t.Fatalf("the oldest other entry stayed: %q", l[1].Key)
	}
	// Even a flood of more keys never evicts getting_started.
	for i := range 100 {
		_, _ = g.m.addDismissed(ctx, fmt.Sprintf("x:%d", i))
	}
	if !g.m.dismissedSet(ctx)[keyGettingStarted] {
		t.Fatal("getting_started was evicted")
	}
}

func TestTwoDismissalsAtOnceBothLand(t *testing.T) {
	g := newOffRig(t)
	var wg sync.WaitGroup
	for i := range 12 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if _, err := g.m.addDismissed(context.Background(), fmt.Sprintf("k:%d", i)); err != nil {
				t.Error(err)
			}
		}()
	}
	wg.Wait()
	if n := len(g.m.dismissedSet(context.Background())); n != 12 {
		t.Fatalf("%d of 12 landed", n)
	}
}

func TestOverviewSetupStepsHiddenAndNoTargetDetails(t *testing.T) {
	g := newOffRig(t)
	ctx := context.Background()
	steps := func() map[string]bool {
		out, err := g.call(sessAdmin(), "overview.setup", `{}`)
		if err != nil {
			t.Fatal(err)
		}
		m := map[string]bool{}
		for _, s := range out.(housekeeping.SetupOut).Steps {
			m[s.ID] = s.Done
		}
		return m
	}
	for id, done := range steps() {
		if done {
			t.Errorf("%s is done on an empty server", id)
		}
	}
	// Each step turns true as its data appears.
	mustExec2(t, g.m.st.W, `INSERT INTO projects(id, name, created_at) VALUES (1, 'shop', 'x')`)
	mustExec2(t, g.m.st.W, `INSERT INTO services(project_id, name, image_ref, health_kind, health_timeout_s, health_passes, strategy, drain_s, stop_grace_s, created_at, updated_at)
		VALUES (1, 'api', 'nginx:1', 'tcp', 60, 3, 'blue_green', 10, 10, 'x', 'x')`)
	g.m.panelDomain = func() string { return "panel.example.com" }
	g.m.firstService = func(context.Context) (string, string, bool) { return "shop/api", "running", true }
	mustExec2(t, g.m.st.W, `INSERT INTO backup_target(id, endpoint, region, bucket, prefix, access_key, secret, path_style, allow_http, allow_private, updated_at)
		VALUES (1, 'https://endpoint-sentinel.example', 'region-sentinel', 'bucket-sentinel', '', 'AKIA-ACCESS-SENTINEL', x'00', 1, 0, 0, 'x')`)
	mustExec2(t, g.m.st.W, `INSERT INTO notify_channels(id, kind, name, config_json, created_at, updated_at) VALUES (1, 'webhook', 'ops', '{}', 1, 1)`)
	g.setStrength(strengthStrong)
	for id, done := range steps() {
		if !done {
			t.Errorf("%s is not done", id)
		}
	}
	out, _ := g.call(sessAdmin(), "overview.setup", `{}`)
	raw, _ := json.Marshal(out)
	for _, bad := range []string{"endpoint-sentinel", "region-sentinel", "bucket-sentinel", "AKIA-ACCESS-SENTINEL"} {
		if strings.Contains(string(raw), bad) {
			t.Fatalf("the target leaks %q: %s", bad, raw)
		}
	}
	if f := out.(housekeeping.SetupOut).Facts; f == nil || f.Service != "shop/api" || f.ServiceState != "running" || f.Domain != "panel.example.com" {
		t.Fatalf("%+v", f)
	}
	// Hidden after dismiss; shown again after clear.
	if _, err := g.call(sessAdmin(), "attention.dismiss", `{"key":"getting_started"}`); err != nil {
		t.Fatal(err)
	}
	if o, _ := g.call(sessAdmin(), "overview.setup", `{}`); !o.(housekeeping.SetupOut).Hidden {
		t.Fatal("not hidden")
	}
	if _, err := g.call(sessAdmin(), "attention.dismiss", `{"clear":true}`); err != nil {
		t.Fatal(err)
	}
	if o, _ := g.call(sessAdmin(), "overview.setup", `{}`); o.(housekeeping.SetupOut).Hidden {
		t.Fatal("still hidden")
	}
	// Tokens and MCP clients are refused, whatever their scope.
	for _, who := range []actions.Actor{actions.TokenActor("t", actions.RoleAdmin, actions.ScopeAdmin), actions.TokenActor("t", actions.RoleAdmin, actions.ScopeRead), actions.MCPActor("m", actions.RoleAdmin)} {
		if _, err := g.call(who, "overview.setup", `{}`); err == nil {
			t.Errorf("%s read the checklist", who.Kind())
		}
	}
	// The lookups use an index or the primary key, not a scan of a big table.
	for _, q := range []string{`SELECT 1 FROM backup_target WHERE id = 1`, `SELECT 1 FROM notify_channels LIMIT 1`, `SELECT 1 FROM services LIMIT 1`, `SELECT value FROM meta WHERE key = 'attention_dismissed'`} {
		rows, err := g.m.st.R.QueryContext(ctx, `EXPLAIN QUERY PLAN `+q)
		if err != nil {
			t.Fatal(err)
		}
		var plan []string
		for rows.Next() {
			var a, b, c int
			var d string
			_ = rows.Scan(&a, &b, &c, &d)
			plan = append(plan, d)
		}
		rows.Close()
		if joined := strings.Join(plan, "; "); strings.Contains(joined, "SCAN") && !strings.Contains(q, "LIMIT 1") {
			t.Errorf("%s: %s", q, joined)
		}
	}
}
