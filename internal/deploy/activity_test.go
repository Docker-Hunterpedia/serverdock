package deploy

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/actions"
	"github.com/Docker-Hunterpedia/serverdock/internal/audit"
	"github.com/Docker-Hunterpedia/serverdock/internal/auth"
	"github.com/Docker-Hunterpedia/serverdock/internal/store"
)

type actClock struct {
	mu sync.Mutex
	t  time.Time
}

func (c *actClock) Now() time.Time { c.mu.Lock(); defer c.mu.Unlock(); return c.t }
func (c *actClock) Add(d time.Duration) {
	c.mu.Lock()
	c.t = c.t.Add(d)
	c.mu.Unlock()
}

type actRig struct {
	t   *testing.T
	st  *store.Store
	log *audit.Logger
	clk *actClock
	reg *actions.Registry
}

func newActRig(t *testing.T) *actRig {
	t.Helper()
	st := openStore(t)
	g := &actRig{t: t, st: st, clk: &actClock{t: time.Date(2026, 12, 9, 9, 0, 0, 0, time.UTC)}}
	quiet := slog.New(slog.NewTextHandler(io.Discard, nil))
	var err error
	g.log, err = audit.New(st, quiet, audit.WithClock(g.clk.Now))
	if err != nil {
		t.Fatal(err)
	}
	g.reg = actions.New(g.log, quiet)
	RegisterActivityRecent(g.reg, ActivityDeps{DB: st, Now: g.clk.Now})
	return g
}

// row writes an intent and its outcome row, one second after the last.
func (g *actRig) row(action, kind, id, target, result, args, errText string) int64 {
	g.t.Helper()
	g.clk.Add(time.Second)
	iid, err := g.log.Append(context.Background(), audit.Entry{ActorKind: kind, ActorID: id, Action: action, Target: target, Risk: "mutate",
		Phase: audit.PhaseIntent, Result: audit.ResultPending, ArgsJSON: args, RequestID: "r"})
	if err != nil {
		g.t.Fatal(err)
	}
	oid, err := g.log.Append(context.Background(), audit.Entry{ActorKind: kind, ActorID: id, Action: action, Target: target, Risk: "mutate",
		Phase: audit.PhaseOutcome, IntentID: iid, Result: result, ArgsJSON: args, Error: errText, RequestID: "r"})
	if err != nil {
		g.t.Fatal(err)
	}
	return oid
}

func (g *actRig) ok(action, target string) int64 {
	return g.row(action, "user", "user:1", target, audit.ResultOK, `{}`, "")
}

// denied appends a denied row without the limiter.
func (g *actRig) denied(action, target string) {
	g.t.Helper()
	g.clk.Add(time.Second)
	if _, err := g.log.Append(context.Background(), audit.Entry{ActorKind: "anonymous", ActorID: "anonymous:" + action, Action: action, Target: target, Risk: "mutate",
		Phase: audit.PhaseDenied, Result: audit.ResultDenied, ArgsJSON: `{"username":"x","ip_key":"192.0.2.9"}`, Error: "denied", RequestID: "r"}); err != nil {
		g.t.Fatal(err)
	}
}

func (g *actRig) setSplit(id int64) {
	g.t.Helper()
	if _, err := g.st.W.Exec(`INSERT INTO meta(key, value) VALUES (?, ?) ON CONFLICT(key) DO UPDATE SET value = excluded.value`, audit.LoginSplitKey, fmt.Sprint(id)); err != nil {
		g.t.Fatal(err)
	}
}

func (g *actRig) count() int {
	var n int
	if err := g.st.R.QueryRow(`SELECT count(*) FROM audit_log`).Scan(&n); err != nil {
		g.t.Fatal(err)
	}
	return n
}

func (g *actRig) call(a actions.Actor) (ActivityRecentOut, string, error) {
	g.t.Helper()
	res, err := g.reg.Invoke(context.Background(), a, "activity.recent", json.RawMessage(`{}`), actions.Options{})
	if err != nil {
		return ActivityRecentOut{}, "", err
	}
	raw, _ := json.Marshal(res.Out)
	return res.Out.(ActivityRecentOut), string(raw), nil
}

func (g *actRig) items() (ActivityRecentOut, string) {
	g.t.Helper()
	out, raw, err := g.call(adminActor())
	if err != nil {
		g.t.Fatal(err)
	}
	return out, raw
}

func kinds(o ActivityRecentOut) []string {
	var k []string
	for _, it := range o.Items {
		k = append(k, it.Kind)
	}
	return k
}

func has(o ActivityRecentOut, kind string) bool {
	for _, it := range o.Items {
		if it.Kind == kind {
			return true
		}
	}
	return false
}

func (g *actRig) seedService(deploys ...string) {
	g.t.Helper()
	g.st.W.Exec(`INSERT INTO projects(id, name, created_at) VALUES (1, 'shop', 'x')`)
	g.st.W.Exec(`INSERT INTO services(id, project_id, name, image_ref, container_port, health_kind, health_timeout_s, health_passes, strategy, drain_s, stop_grace_s, created_at, updated_at)
		VALUES (1, 1, 'web', 'nginx:1', 80, 'tcp', 60, 3, 'blue_green', 10, 10, 'x', 'x')`)
	for i, status := range deploys {
		ts := g.clk.Now().Add(time.Duration(i) * time.Second).Format("2006-01-02T15:04:05.000Z")
		if _, err := g.st.W.Exec(`INSERT INTO deploys(service_id, number, kind, snapshot_json, status, actor_kind, actor_id, created_at, finished_at)
			VALUES (1, ?, 'deploy', '{}', ?, 'user', '1', ?, ?)`, i+1, status, ts, ts); err != nil {
			g.t.Fatal(err)
		}
	}
}

func TestActivityIsAdminOnlyAndWritesNothing(t *testing.T) {
	g := newActRig(t)
	g.ok("services.create", "shop/web")
	info, ok := g.reg.Lookup("activity.recent")
	if !ok || info.Scope != actions.ScopeAdmin || info.Risk != actions.RiskRead || info.AuditRead || info.Sensitive {
		t.Fatalf("activity.recent: %+v", info)
	}
	before := g.count()
	for name, a := range map[string]actions.Actor{
		"read token":  actions.TokenActor("1", actions.RoleAdmin, actions.ScopeRead),
		"write token": actions.TokenActor("2", actions.RoleAdmin, actions.ScopeWrite),
		"mcp":         actions.MCPActor("m", actions.RoleAdmin),
	} {
		if _, _, err := g.call(a); err == nil {
			t.Errorf("%s was allowed", name)
		} else if !errors.Is(err, actions.ErrDenied) {
			t.Errorf("%s: %v", name, err)
		}
	}
	// A policy refusal writes at most one rate-limited denied row per actor; the allowed
	// calls below write none.
	if denials := g.count() - before; denials > 3 {
		t.Fatalf("%d rows for 3 refusals", denials)
	}
	before = g.count()
	for _, a := range []actions.Actor{adminActor(), actions.TokenActor("3", actions.RoleAdmin, actions.ScopeAdmin)} {
		if _, _, err := g.call(a); err != nil {
			t.Fatalf("admin refused: %v", err)
		}
	}
	if g.count() != before {
		t.Fatalf("reading the activity wrote %d audit rows", g.count()-before)
	}
}

func TestActivityNeverReadsArgsOrError(t *testing.T) {
	for _, q := range []string{activityHeadSQL, activityWindowSQL, activityDeploysSQL} {
		for _, bad := range []string{"args_json", "error", "SELECT *", "select *"} {
			if strings.Contains(q, bad) {
				t.Errorf("query selects %q: %s", bad, q)
			}
		}
	}
	g := newActRig(t)
	const secret = "sk_live_TOPSECRET_0123456789"
	g.row("services.env_set", "user", "user:1", "shop/web", audit.ResultOK, `{"vars":[{"key":"A","value":"`+secret+`"}]}`, "")
	g.row("registries.set", "user", "user:1", "registry.example.com", audit.ResultError, `{"password":"`+secret+`"}`, "login failed with "+secret)
	g.row("tokens.create", "user", "user:1", "ci", audit.ResultOK, `{"token":"`+secret+`"}`, "")
	g.denied("auth.login_password", "admin")
	out, raw := g.items()
	if len(out.Items) != 4 {
		t.Fatalf("%s", raw)
	}
	for _, bad := range []string{secret, "TOPSECRET", "login failed", "password", "192.0.2.9", "ip_key", "admin"} {
		if strings.Contains(raw, bad) {
			t.Errorf("the output contains %q: %s", bad, raw)
		}
	}
}

func TestActivityRefusedSignInShowsNoUsername(t *testing.T) {
	g := newActRig(t)
	g.denied("auth.login_password", "Visit evil.example to fix your server")
	out, raw := g.items()
	if len(out.Items) != 1 {
		t.Fatalf("%s", raw)
	}
	it := out.Items[0]
	if it.Kind != "sign_in_refused" || it.Subject != "" || it.By != "anonymous" || it.Result != "refused" || it.Count != 1 {
		t.Fatalf("%+v", it)
	}
	if strings.Contains(raw, "evil") || strings.Contains(raw, "Visit") {
		t.Fatalf("attacker text in the output: %s", raw)
	}
}

func TestActivityRefusedSignInsAreAtLeastTheRowsInTheWindow(t *testing.T) {
	// 25 refused sign-ins in one minute: the denied limiter writes 10 rows and counts the
	// rest into a summary row it writes later. The item says "at least 10".
	g := newActRig(t)
	for i := 0; i < 25; i++ {
		if _, err := g.log.Denied(context.Background(), audit.Entry{ActorKind: "anonymous", ActorID: "anonymous:auth.login_password", Action: "auth.login_password",
			Target: "x", Risk: "mutate", ArgsJSON: `{}`, Error: "denied", RequestID: "r"}); err != nil {
			t.Fatal(err)
		}
		g.clk.Add(time.Second)
	}
	out, raw := g.items()
	if len(out.Items) != 1 || out.Items[0].Kind != "sign_in_refused" || out.Items[0].Count != 10 {
		t.Fatalf("%s", raw)
	}
	// 300 refused sign-ins spread over the window (both steps): one item, N the denied rows.
	g = newActRig(t)
	for i := 0; i < 300; i++ {
		g.denied([]string{"auth.login", "auth.login_password"}[i%2], "x")
	}
	out, raw = g.items()
	if len(out.Items) != 1 || out.Items[0].Count != 300 {
		t.Fatalf("%s", raw)
	}
}

func TestActivityAPasswordThenAWrongCodeIsNotASignIn(t *testing.T) {
	g := newActRig(t)
	g.setSplit(1)
	g.row("auth.login_password", "user", "user:1", "admin", audit.ResultOK, `{}`, "")
	g.denied("auth.login", "admin") // the wrong code
	// Inside the pending-2FA lifetime: the admin may still be typing, so nothing about the
	// password step shows; the refused code does.
	out, _ := g.items()
	if has(out, "sign_in_incomplete") || has(out, "signed_in") || !has(out, "sign_in_refused") {
		t.Fatalf("%v", kinds(out))
	}
	g.clk.Add(auth.PendingTTL + time.Second)
	out, raw := g.items()
	if has(out, "signed_in") || has(out, "sign_in_step_old") {
		t.Fatalf("a password step with a wrong code counted as a sign-in: %s", raw)
	}
	var inc *ActivityItem
	for i := range out.Items {
		if out.Items[i].Kind == "sign_in_incomplete" {
			inc = &out.Items[i]
		}
	}
	if inc == nil || inc.Result != "incomplete" || inc.By != "password_only" || inc.Subject != "" {
		t.Fatalf("%s", raw)
	}
}

func TestActivityAFinishedSignInIsOneSignedInAndNoIncompleteItem(t *testing.T) {
	g := newActRig(t)
	g.setSplit(1)
	g.row("auth.login_password", "user", "user:1", "admin", audit.ResultOK, `{}`, "")
	g.clk.Add(30 * time.Second)
	g.row("auth.login", "user", "user:1", "admin", audit.ResultOK, `{}`, "")
	g.clk.Add(auth.PendingTTL + time.Minute)
	out, raw := g.items()
	if len(out.Items) != 1 || out.Items[0].Kind != "signed_in" || out.Items[0].By != "you" {
		t.Fatalf("%s", raw)
	}
	// A sign-in of another user or after the lifetime does not finish the password step.
	g = newActRig(t)
	g.setSplit(1)
	g.row("auth.login_password", "user", "user:1", "admin", audit.ResultOK, `{}`, "")
	g.row("auth.login", "user", "user:2", "other", audit.ResultOK, `{}`, "")
	g.clk.Add(auth.PendingTTL + time.Minute)
	g.row("auth.login", "user", "user:1", "admin", audit.ResultOK, `{}`, "")
	out, _ = g.items()
	if !has(out, "sign_in_incomplete") || has(out, "signed_in") || !has(out, "sign_in_step_old") {
		t.Fatalf("%v", kinds(out))
	}
}

func TestActivityRowsBeforeTheLoginSplitAreOlderRecords(t *testing.T) {
	g := newActRig(t)
	// Two auth.login ok rows (an old password step and its 2FA), then one alone: never "signed in".
	g.ok("auth.login", "admin")
	g.ok("auth.login", "admin")
	g.clk.Add(time.Hour)
	g.ok("auth.login", "admin")
	for _, setup := range []string{"missing", "garbage", "zero"} {
		switch setup {
		case "garbage":
			g.st.W.Exec(`INSERT INTO meta(key, value) VALUES (?, 'abc')`, audit.LoginSplitKey)
		case "zero":
			g.setSplit(0)
		}
		out, raw := g.items()
		if len(out.Items) != 3 || has(out, "signed_in") {
			t.Fatalf("split %s: %s", setup, raw)
		}
		for _, it := range out.Items {
			if it.Kind != "sign_in_step_old" || it.Result != "ok" {
				t.Fatalf("split %s: %+v", setup, it)
			}
		}
	}
	// The boundary: ids at or after it are sign-ins.
	var head int64
	g.st.R.QueryRow(`SELECT max(id) FROM audit_log`).Scan(&head)
	g.setSplit(head + 1)
	g.ok("auth.login_password", "admin")
	g.ok("auth.login", "admin")
	out, raw := g.items()
	n, old := 0, 0
	for _, it := range out.Items {
		switch it.Kind {
		case "signed_in":
			n++
		case "sign_in_step_old":
			old++
		}
	}
	if n != 1 || old != 3 {
		t.Fatalf("%d signed in, %d older records: %s", n, old, raw)
	}
}

func TestActivityTheWindowHolds(t *testing.T) {
	g := newActRig(t)
	g.ok("services.restart", "shop/old") // ids 1, 2
	for i := 0; i < 2000; i++ {
		g.ok("services.deploy", "shop/web") // not on the allowlist
	}
	out, _ := g.items()
	if len(out.Items) != 0 {
		t.Fatalf("a row outside the window or outside the list was returned: %+v", out.Items)
	}
	// Exactly the last 500 ids are examined: with head 503 the window is id > 3, so the
	// outcome row of "in" (id 4) is the oldest one examined and "out" (id 2) is not.
	g = newActRig(t)
	g.ok("services.restart", "shop/out") // intent 1, outcome 2
	g.ok("services.restart", "shop/in")  // intent 3, outcome 4
	for i := 0; i < 499; i++ {
		g.denied("auth.something", "x") // ids 5..503
	}
	out, raw := g.items()
	if len(out.Items) != 1 || out.Items[0].Subject != "shop/in" {
		t.Fatalf("%s", raw)
	}
	g.denied("auth.something", "x") // head 504: "in" falls out too
	out, raw = g.items()
	if len(out.Items) != 0 {
		t.Fatalf("%s", raw)
	}
}

func TestActivityOnlyTheAllowlistAppears(t *testing.T) {
	g := newActRig(t)
	for _, a := range []string{"auth.setup", "auth.session_info", "services.deploy", "services.redeploy", "jobs.run_deploy", "tokens.list", "system.checks", "audit.verify", "services.env_reveal", "services.file_reveal", "deploys.cancel"} {
		g.ok(a, "shop/web")
	}
	g.row("services.restart", "user", "user:1", "shop/web", audit.ResultError, `{}`, "boom")
	out, raw := g.items()
	if len(out.Items) != 1 || out.Items[0].Kind != "service_restarted" || out.Items[0].Result != "failed" || out.Items[0].Subject != "shop/web" {
		t.Fatalf("%s", raw)
	}
	// Intent rows alone (the work has not finished) and a policy denial of an ordinary action are not shown.
	g.clk.Add(time.Second)
	g.log.Append(context.Background(), audit.Entry{ActorKind: "user", ActorID: "user:1", Action: "services.delete", Target: "shop/web", Risk: "destructive",
		Phase: audit.PhaseIntent, Result: audit.ResultPending, ArgsJSON: `{}`, RequestID: "r"})
	g.denied("services.create", "shop/web")
	if out, raw = g.items(); len(out.Items) != 1 {
		t.Fatalf("%s", raw)
	}
}

func TestActivitySubjectsAreCleanedOrDropped(t *testing.T) {
	g := newActRig(t)
	g.ok("domains.add", "app.example.com‮")
	g.ok("domains.remove", "<script>alert(1)</script>")
	g.ok("services.restart", strings.Repeat("a", 300))
	g.ok("tokens.revoke", "17")
	g.ok("panel.set_domain", "panel")
	out, raw := g.items()
	got := map[string]string{}
	for _, it := range out.Items {
		got[it.Kind] = it.Subject
	}
	if got["domain_added"] != "app.example.com" {
		t.Errorf("bidi override not removed: %q", got["domain_added"])
	}
	if got["domain_removed"] != "" || strings.Contains(raw, "script") {
		t.Errorf("a target that is not a plain name was shown: %s", raw)
	}
	if got["service_restarted"] != "" {
		t.Errorf("a subject over %d characters must be dropped, not cut: %q", subjectMax, got["service_restarted"])
	}
	if got["token_revoked"] != "" || got["panel_domain_changed"] != "" {
		t.Errorf("a fixed or numeric target was shown: %s", raw)
	}
	if strings.ContainsRune(raw, '‮') || strings.Contains(raw, `‮`) {
		t.Errorf("bidi override in the output: %s", raw)
	}
}

func TestActivityDeploysAndMerge(t *testing.T) {
	g := newActRig(t)
	g.seedService("succeeded", "failed")
	// Two deploys exist; the service serves #1.
	g.st.W.Exec(`UPDATE deploys SET reason_code = 'health_timeout' WHERE number = 2`)
	g.st.W.Exec(`UPDATE deploys SET reason_code = 'Free text: password=hunter2' WHERE number = 1`)
	g.st.W.Exec(`UPDATE services SET active_deploy_id = (SELECT id FROM deploys WHERE number = 1) WHERE id = 1`)
	g.clk.Add(time.Minute)
	g.ok("services.restart", "shop/web")
	out, raw := g.items()
	if len(out.Items) != 3 || out.Items[0].Kind != "service_restarted" {
		t.Fatalf("%s", raw)
	}
	var failed ActivityItem
	for _, it := range out.Items {
		if it.Kind == "deploy" && it.Number == 2 {
			failed = it
		}
	}
	if failed.By != "you" || failed.ReasonCode != "health_timeout" {
		t.Fatalf("by/reason: %+v", failed)
	}
	if failed.Result != "failed" || failed.Status != "failed" || failed.ActiveNumber != 1 || failed.Subject != "shop/web" || failed.DeployKind != "deploy" {
		t.Fatalf("%+v", failed)
	}
	// Newest first across both sources, and the order is by time, not source.
	for i := 1; i < len(out.Items); i++ {
		a, _ := time.Parse(time.RFC3339, out.Items[i-1].At)
		b, _ := time.Parse(time.RFC3339, out.Items[i].At)
		if b.After(a) {
			t.Fatalf("not newest first: %s", raw)
		}
	}
}

func TestActivityAtMostTwentyItemsAndTenDeploys(t *testing.T) {
	g := newActRig(t)
	g.seedService(strings.Fields("succeeded succeeded succeeded succeeded succeeded succeeded succeeded succeeded succeeded succeeded succeeded succeeded")...)
	out, _ := g.items()
	if len(out.Items) != activityDeploys {
		t.Fatalf("%d deploys, want the last 10", len(out.Items))
	}
	if out.Items[0].Number != 12 || out.Items[9].Number != 3 {
		t.Fatalf("%+v", out.Items)
	}
	for i := 0; i < 40; i++ {
		g.ok("services.restart", "shop/web")
	}
	out, _ = g.items()
	if len(out.Items) != activityMax {
		t.Fatalf("%d items", len(out.Items))
	}
}

func TestActivityQueriesUseThePrimaryKey(t *testing.T) {
	g := newActRig(t)
	plan := func(q string, args ...any) string {
		rows, err := g.st.R.Query("EXPLAIN QUERY PLAN "+q, args...)
		if err != nil {
			t.Fatal(err)
		}
		defer rows.Close()
		var sb strings.Builder
		for rows.Next() {
			var id, parent, unused int
			var detail string
			if err := rows.Scan(&id, &parent, &unused, &detail); err != nil {
				t.Fatal(err)
			}
			sb.WriteString(detail + "\n")
		}
		return sb.String()
	}
	t.Logf("head:\n%s", plan(activityHeadSQL))
	w := plan(activityWindowSQL, 0)
	t.Logf("window:\n%s", w)
	if !strings.Contains(w, "SEARCH audit_log USING INTEGER PRIMARY KEY") || strings.Contains(w, "TEMP B-TREE") {
		t.Errorf("the audit window must be a primary key range with no sort:\n%s", w)
	}
	d := plan(activityDeploysSQL)
	t.Logf("deploys:\n%s", d)
	if strings.Contains(d, "TEMP B-TREE") || strings.Contains(d, "SCAN s") || strings.Contains(d, "SCAN p") {
		t.Errorf("the deploys query must read deploys in id order with no sort and look the rest up by key:\n%s", d)
	}
}

func TestActivityNoGoroutineLeft(t *testing.T) {
	g := newActRig(t)
	g.seedService("succeeded")
	g.ok("services.restart", "shop/web")
	before := runtime.NumGoroutine()
	for i := 0; i < 100; i++ {
		g.items()
	}
	time.Sleep(20 * time.Millisecond)
	if after := runtime.NumGoroutine(); after > before {
		t.Fatalf("goroutines: %d before, %d after 100 calls", before, after)
	}
}

func TestActivityReasonCodeIsOnlyAFixedLookingCode(t *testing.T) {
	for in, want := range map[string]string{"health_timeout": "health_timeout", "": "", "Has Space": "", "password=hunter2": "", "UPPER": "", strings.Repeat("a", 33): ""} {
		if got := reasonCode(in); got != want {
			t.Errorf("reasonCode(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestActivityActionListMatchesTheAllowlist(t *testing.T) {
	want := map[string]bool{actLogin: true, actLoginPassword: true}
	for a := range activityAudit {
		want[a] = true
	}
	got := map[string]bool{}
	for _, a := range strings.Split(activityActionList, ",") {
		got[strings.Trim(a, "'")] = true
	}
	if len(got) != len(want) {
		t.Fatalf("%d in the SQL list, %d in the allowlist", len(got), len(want))
	}
	for a := range want {
		if !got[a] {
			t.Errorf("%s is missing from the SQL list", a)
		}
	}
}

// An auth.login with no password step before it is never "signed in", even above the
// split (a downgrade to a binary that wrote auth.login for both steps).
func TestActivityUnpairedLoginAboveTheSplitIsAnOlderRecord(t *testing.T) {
	g := newActRig(t)
	g.setSplit(1)
	g.ok("auth.login", "admin")
	out, raw := g.items()
	if len(out.Items) != 1 || out.Items[0].Kind != "sign_in_step_old" || out.Items[0].By != "unknown" {
		t.Fatalf("%s", raw)
	}
}

// An attacker's password step at T and the admin's password and code at T+1 min: one
// signed in (the admin's pair) and one incomplete (the attacker's), once the lifetime is over.
func TestActivityAttackerPasswordStepStaysIncomplete(t *testing.T) {
	g := newActRig(t)
	g.setSplit(1)
	g.row("auth.login_password", "user", "user:1", "admin", audit.ResultOK, `{}`, "") // attacker
	g.clk.Add(time.Minute)
	g.row("auth.login_password", "user", "user:1", "admin", audit.ResultOK, `{}`, "") // admin
	g.clk.Add(10 * time.Second)
	g.row("auth.login", "user", "user:1", "admin", audit.ResultOK, `{}`, "")
	g.clk.Add(auth.PendingTTL)
	out, raw := g.items()
	n := map[string]int{}
	for _, it := range out.Items {
		n[it.Kind]++
	}
	if n["signed_in"] != 1 || n["sign_in_incomplete"] != 1 || len(out.Items) != 2 {
		t.Fatalf("%s", raw)
	}
}

// The clock stepping backwards between the two steps still gives exactly one signed in:
// pairing is by id, and time only bounds the lifetime from above.
func TestActivityClockStepBackwardsBetweenStepsStillPairs(t *testing.T) {
	g := newActRig(t)
	g.setSplit(1)
	g.row("auth.login_password", "user", "user:1", "admin", audit.ResultOK, `{}`, "")
	g.clk.Add(-time.Hour)
	g.row("auth.login", "user", "user:1", "admin", audit.ResultOK, `{}`, "")
	g.clk.Add(time.Hour + auth.PendingTTL + time.Minute)
	out, raw := g.items()
	if len(out.Items) != 1 || out.Items[0].Kind != "signed_in" {
		t.Fatalf("%s", raw)
	}
}

// Plan 0046 G: what is done with the internal CA is in the feed, like the other certificate
// actions. The daily run's own signing is not.
func TestActivityInternalCA(t *testing.T) {
	g := newActRig(t)
	g.ok("internal_ca.create", "home")
	g.ok("domains.use_internal_ca", "wiki.corp.internal")
	g.ok("internal_ca.replace", "home")
	g.ok("internal_ca.confirm_server", "web-1")
	g.ok("internal_ca.confirm", "home")
	g.ok("internal_ca.remove", "home")
	g.ok("certificates.renew_internal", "wiki.corp.internal")
	out, raw := g.items()
	var got []string
	for _, it := range out.Items {
		got = append(got, it.Kind+" "+it.Subject)
	}
	want := []string{"internal_ca_removed home", "internal_ca_confirmed home", "internal_ca_server_confirmed web-1", "internal_ca_replaced home", "internal_ca_used wiki.corp.internal", "internal_ca_created home"}
	if !slices.Equal(got, want) {
		t.Fatalf("%q\n%s", got, raw)
	}
}
