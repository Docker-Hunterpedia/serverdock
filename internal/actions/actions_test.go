package actions

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/netip"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/audit"
	"github.com/Docker-Hunterpedia/serverdock/internal/memstat"
	"github.com/Docker-Hunterpedia/serverdock/internal/store"
	"github.com/Docker-Hunterpedia/serverdock/internal/store/storetest"
)

var ctx = context.Background()
var quiet = slog.New(slog.NewTextHandler(io.Discard, nil))

type clock struct {
	mu sync.Mutex
	t  time.Time
}

func (c *clock) Now() time.Time { c.mu.Lock(); defer c.mu.Unlock(); return c.t }
func (c *clock) Add(d time.Duration) {
	c.mu.Lock()
	c.t = c.t.Add(d)
	c.mu.Unlock()
}

type in struct {
	Name   string `json:"name"`
	Secret string `json:"secret,omitempty" sd:"secret"`
}

func (i in) Validate() error {
	if i.Name == "" {
		return errors.New("name is required")
	}
	return nil
}

func target(i in) string { return "app:" + i.Name }

// env is a registry over a real store and audit log, with one action per cell of
// the policy table, each counting its executions.
type env struct {
	reg   *Registry
	st    *store.Store
	log   *audit.Logger
	clk   *clock
	execs map[string]*atomic.Int32
}

func newEnv(t *testing.T) *env {
	t.Helper()
	st := storetest.Open(t)
	clk := &clock{t: time.Date(2026, 11, 20, 12, 0, 0, 0, time.UTC)}
	al, err := audit.New(st, quiet, audit.WithClock(clk.Now))
	if err != nil {
		t.Fatal(err)
	}
	e := &env{st: st, log: al, clk: clk, execs: map[string]*atomic.Int32{}}
	e.reg = New(al, quiet, WithClock(clk.Now))
	e.add("t.read", Def[in, string]{Risk: RiskRead, Scope: ScopeRead})
	e.add("t.sensitive", Def[in, string]{Risk: RiskRead, Scope: ScopeAdmin, Sensitive: true, Target: target})
	e.add("t.mutate", Def[in, string]{Risk: RiskMutate, Scope: ScopeWrite, Target: target})
	e.add("t.mutate_hook", Def[in, string]{Risk: RiskMutate, Scope: ScopeWrite, Target: target, WebhookAllowed: true})
	e.add("t.mutate_sys", Def[in, string]{Risk: RiskMutate, Scope: ScopeWrite, Target: target, System: "scheduled cleanup"})
	e.add("t.destroy", Def[in, string]{Risk: RiskDestructive, Scope: ScopeAdmin, Target: target})
	e.add("t.destroy_sys", Def[in, string]{Risk: RiskDestructive, Scope: ScopeAdmin, Target: target, System: "retention sweep"})
	e.add("t.session", Def[in, string]{Risk: RiskMutate, Scope: ScopeWrite, Target: target, SessionOnly: true})
	return e
}

func (e *env) add(name string, d Def[in, string]) {
	d.Name, d.Summary = name, "test action"
	cnt := &atomic.Int32{}
	e.execs[name] = cnt
	d.Execute = func(_ context.Context, _ Call, i in) (string, error) {
		cnt.Add(1)
		return "did " + i.Name, nil
	}
	d.DryRun = func(_ context.Context, _ Call, i in) (Plan, error) { return Plan{Summary: "would " + i.Name}, nil }
	Register(e.reg, d)
}

func raw(name string) json.RawMessage { return json.RawMessage(fmt.Sprintf(`{"name":%q}`, name)) }

func (e *env) fresh() time.Time { return e.clk.Now().Add(5 * time.Minute) }

func TestPolicyMatrix(t *testing.T) {
	e := newEnv(t)
	userAdmin := UserActor("u-admin", RoleAdmin, ScopeAdmin, e.fresh())
	userStale := UserActor("u-stale", RoleAdmin, ScopeAdmin, e.clk.Now().Add(-time.Minute))
	userWrite := UserActor("u-write", RoleAdmin, ScopeWrite, e.fresh())
	userRead := UserActor("u-read", RoleAdmin, ScopeRead, e.fresh())
	tokAdmin := TokenActor("tok-admin", RoleAdmin, ScopeAdmin)
	tokWrite := TokenActor("tok-write", RoleAdmin, ScopeWrite)
	tokRead := TokenActor("tok-read", RoleAdmin, ScopeRead)
	mcp := MCPActor("mcp-1", RoleAdmin)
	hook := WebhookActor("hook-1", "app:web")
	hookOther := WebhookActor("hook-2", "app:other")
	sys := Actor{kind: KindSystem, id: "system"} // only the SystemInvoker builds this outside the package

	type cell struct {
		actor   Actor
		action  string
		confirm string
		allow   bool
	}
	cells := []cell{
		// read
		{userRead, "t.read", "", true}, {tokRead, "t.read", "", true}, {mcp, "t.read", "", true}, {hook, "t.read", "", false}, {sys, "t.read", "", true},
		// sensitive (admin, read risk): user needs scope + fresh MFA; everything else but system denied
		{userAdmin, "t.sensitive", "", true}, {userStale, "t.sensitive", "", false}, {userWrite, "t.sensitive", "", false},
		{tokAdmin, "t.sensitive", "", false}, {mcp, "t.sensitive", "", false}, {hook, "t.sensitive", "", false}, {sys, "t.sensitive", "", true},
		// mutate
		{userWrite, "t.mutate", "", true}, {userRead, "t.mutate", "", false}, {tokWrite, "t.mutate", "", true}, {tokRead, "t.mutate", "", false},
		{mcp, "t.mutate", "", false}, {hook, "t.mutate", "", false}, {sys, "t.mutate", "", false},
		{hook, "t.mutate_hook", "", true}, {hookOther, "t.mutate_hook", "", false}, {mcp, "t.mutate_hook", "", false},
		{sys, "t.mutate_sys", "", true}, {userWrite, "t.mutate_sys", "", true},
		// destructive: user needs scope + fresh MFA + the exact target
		{userAdmin, "t.destroy", "app:web", true}, {userAdmin, "t.destroy", "", false}, {userAdmin, "t.destroy", "app:wrong", false},
		{userStale, "t.destroy", "app:web", false}, {userWrite, "t.destroy", "app:web", false},
		{tokAdmin, "t.destroy", "app:web", false}, {mcp, "t.destroy", "app:web", false}, {hook, "t.destroy", "app:web", false},
		{sys, "t.destroy", "", false}, {sys, "t.destroy_sys", "", true},
		// SessionOnly refuses everyone but a user
		{userWrite, "t.session", "", true}, {tokAdmin, "t.session", "", false}, {tokWrite, "t.session", "", false},
		{mcp, "t.session", "", false}, {hook, "t.session", "", false}, {sys, "t.session", "", false},
	}
	for _, c := range cells {
		name := fmt.Sprintf("%s/%s/%s", string(c.actor.kind)+":"+c.actor.id, c.action, c.confirm)
		t.Run(name, func(t *testing.T) {
			before := e.execs[c.action].Load()
			nm := "web"
			res, err := e.reg.invoke(ctx, c.actor, "", c.action, raw(nm), Options{Confirm: c.confirm})
			ran := e.execs[c.action].Load() - before
			if c.allow {
				if err != nil || ran != 1 || res.Out != "did web" {
					t.Fatalf("expected allow: out=%v err=%v ran=%d", res.Out, err, ran)
				}
				return
			}
			if !errors.Is(err, ErrDenied) || ran != 0 {
				t.Fatalf("expected deny: err=%v ran=%d", err, ran)
			}
			var de *DeniedError
			if !errors.As(err, &de) || de.Reason == "" {
				t.Errorf("denied without a reason: %v", err)
			}
		})
	}
	// The zero Actor is no one.
	if _, err := e.reg.Invoke(ctx, Actor{}, "t.read", raw("x"), Options{}); !errors.Is(err, ErrDenied) {
		t.Errorf("zero actor: %v", err)
	}
}

func TestDeniedAttemptsAreAuditedAndRateLimited(t *testing.T) {
	e := newEnv(t)
	tok := TokenActor("tok-1", RoleAdmin, ScopeAdmin)
	for i := 0; i < 15; i++ {
		_, _ = e.reg.Invoke(ctx, tok, "t.destroy", raw("web"), Options{RequestID: "rq"})
	}
	var n int
	var kind, id, result, phase string
	e.st.R.QueryRow(`SELECT count(*) FROM audit_log WHERE phase='denied'`).Scan(&n)
	e.st.R.QueryRow(`SELECT actor_kind, actor_id, result, phase FROM audit_log WHERE phase='denied' LIMIT 1`).Scan(&kind, &id, &result, &phase)
	if n != 10 || kind != "token" || id != "tok-1" || result != "denied" {
		t.Fatalf("denied rows: n=%d %s/%s %s", n, kind, id, result)
	}
	if e.execs["t.destroy"].Load() != 0 {
		t.Error("a denied action ran")
	}
}

func TestSessionOnlyRefusesTokens(t *testing.T) {
	e := newEnv(t)
	if _, err := e.reg.Invoke(ctx, TokenActor("t", RoleAdmin, ScopeAdmin), "t.session", raw("x"), Options{}); !errors.Is(err, ErrDenied) {
		t.Fatalf("token on a SessionOnly action: %v", err)
	}
	if _, err := e.reg.Invoke(ctx, UserActor("u", RoleAdmin, ScopeWrite, e.fresh()), "t.session", raw("x"), Options{}); err != nil {
		t.Fatalf("user on a SessionOnly action: %v", err)
	}
}

func TestSecondSystemInvokerPanics(t *testing.T) {
	e := newEnv(t)
	_ = e.reg.SystemInvoker()
	defer func() {
		if recover() == nil {
			t.Fatal("a second SystemInvoker() did not panic")
		}
	}()
	e.reg.SystemInvoker()
}

func TestSystemInvokerRunsAsTheSystemActor(t *testing.T) {
	e := newEnv(t)
	inv := e.reg.SystemInvoker()
	if _, err := inv.Invoke(ctx, "t.mutate_sys", raw("web"), Options{}); err != nil {
		t.Fatal(err)
	}
	if _, err := inv.Invoke(ctx, "t.mutate", raw("web"), Options{}); !errors.Is(err, ErrDenied) {
		t.Fatalf("system without a System reason: %v", err)
	}
	var kind, id string
	var ex *string
	if err := e.st.R.QueryRow(`SELECT actor_kind, actor_id, executor FROM audit_log WHERE action='t.mutate_sys' AND phase='intent'`).Scan(&kind, &id, &ex); err != nil {
		t.Fatal(err)
	}
	if kind != "system" || id != "system" || ex != nil {
		t.Errorf("system row: %s/%s executor=%v", kind, id, ex)
	}
}

// A job runs as the actor that queued it: the policy is checked at enqueue
// (Authorize) and again, now, for each action the job runs (InvokeAs); the audit
// row records the queuing actor with executor = 'system'.
func TestInvokeAsChecksTheOriginalActorAtEnqueueAndAtRunTime(t *testing.T) {
	e := newEnv(t)
	inv := e.reg.SystemInvoker()
	userAdmin := UserActor("u1", RoleAdmin, ScopeAdmin, e.fresh())
	opts := Options{Confirm: "app:web"}

	// Enqueue time: allowed now.
	if err := e.reg.Authorize(ctx, userAdmin, "t.destroy", raw("web"), opts); err != nil {
		t.Fatalf("enqueue check: %v", err)
	}
	if e.execs["t.destroy"].Load() != 0 {
		t.Fatal("Authorize executed the action")
	}
	// Run time, while still fresh: allowed, recorded with executor 'system'.
	if _, err := inv.InvokeAs(ctx, userAdmin, "t.destroy", raw("web"), opts); err != nil {
		t.Fatalf("run while fresh: %v", err)
	}
	var kind, id, executor string
	if err := e.st.R.QueryRow(`SELECT actor_kind, actor_id, executor FROM audit_log WHERE action='t.destroy' AND phase='intent'`).Scan(&kind, &id, &executor); err != nil {
		t.Fatal(err)
	}
	if kind != "user" || id != "u1" || executor != "system" {
		t.Errorf("row: %s/%s executor=%s", kind, id, executor)
	}
	// Later the 2FA window has expired: the same queued job is refused at run time.
	e.clk.Add(10 * time.Minute)
	if _, err := inv.InvokeAs(ctx, userAdmin, "t.destroy", raw("web"), opts); !errors.Is(err, ErrDenied) {
		t.Fatalf("run after the 2FA window: %v", err)
	}
	if e.execs["t.destroy"].Load() != 1 {
		t.Errorf("executions = %d, want 1", e.execs["t.destroy"].Load())
	}
}

// The job-executor marker never widens what an actor may do: a token running a
// destructive action through InvokeAs is denied, and the denied row records the
// token actor with executor = 'system'.
func TestInvokeAsDoesNotWidenATokensPolicy(t *testing.T) {
	e := newEnv(t)
	inv := e.reg.SystemInvoker()
	tok := TokenActor("tok-9", RoleAdmin, ScopeAdmin)
	if err := e.reg.Authorize(ctx, tok, "t.destroy", raw("web"), Options{}); !errors.Is(err, ErrDenied) {
		t.Fatalf("enqueue check: %v", err)
	}
	if _, err := inv.InvokeAs(ctx, tok, "t.destroy", raw("web"), Options{Confirm: "app:web"}); !errors.Is(err, ErrDenied) {
		t.Fatalf("InvokeAs: %v", err)
	}
	if e.execs["t.destroy"].Load() != 0 {
		t.Error("the action ran")
	}
	var kind, id, executor, phase string
	if err := e.st.R.QueryRow(`SELECT actor_kind, actor_id, executor, phase FROM audit_log WHERE action='t.destroy' ORDER BY id DESC LIMIT 1`).Scan(&kind, &id, &executor, &phase); err != nil {
		t.Fatal(err)
	}
	if kind != "token" || id != "tok-9" || executor != "system" || phase != "denied" {
		t.Errorf("row: %s/%s executor=%s phase=%s", kind, id, executor, phase)
	}
}

func TestInputIsDecodedStrictlyAndValidated(t *testing.T) {
	e := newEnv(t)
	u := UserActor("u", RoleAdmin, ScopeAdmin, e.fresh())
	bad := []json.RawMessage{
		json.RawMessage(`{"name":"x","extra":1}`),
		json.RawMessage(`{"name":"x"} {"name":"y"}`),
		json.RawMessage(`{"name":"x"} trailing`),
		json.RawMessage(`{"name":`),
		json.RawMessage(`{}`),                                                // Validate: name required
		json.RawMessage(`{"name":5}`),                                        // wrong type
		json.RawMessage(strings.Repeat(" ", MaxInputBytes) + `{"name":"x"}`), // over the size cap
	}
	for i, b := range bad {
		if _, err := e.reg.Invoke(ctx, u, "t.mutate", b, Options{}); !errors.Is(err, ErrInvalidInput) {
			t.Errorf("case %d: %v", i, err)
		}
	}
	if e.execs["t.mutate"].Load() != 0 {
		t.Error("invalid input reached Execute")
	}
	if _, err := e.reg.Invoke(ctx, u, "no.such", raw("x"), Options{}); !errors.Is(err, ErrUnknownAction) {
		t.Errorf("unknown action: %v", err)
	}
}

func TestDryRunNeverExecutes(t *testing.T) {
	e := newEnv(t)
	u := UserActor("u", RoleAdmin, ScopeAdmin, e.fresh())
	res, err := e.reg.Invoke(ctx, u, "t.destroy", raw("web"), Options{DryRun: true, Confirm: "app:web"})
	if err != nil || res.Plan == nil || res.Plan.Summary != "would web" || res.Out != nil {
		t.Fatalf("%+v %v", res, err)
	}
	if e.execs["t.destroy"].Load() != 0 {
		t.Fatal("a dry run executed")
	}
	var dry int
	e.st.R.QueryRow(`SELECT dry_run FROM audit_log WHERE action='t.destroy' AND phase='intent'`).Scan(&dry)
	if dry != 1 {
		t.Error("the audit row does not say dry run")
	}
	// An action without a DryRun refuses it, still without executing.
	st := newEnv(t)
	Register(st.reg, Def[in, string]{Name: "t.nodry", Summary: "x", Risk: RiskMutate, Scope: ScopeWrite, Target: target,
		Execute: func(context.Context, Call, in) (string, error) { t.Fatal("executed"); return "", nil }})
	if _, err := st.reg.Invoke(ctx, UserActor("u", RoleAdmin, ScopeWrite, st.fresh()), "t.nodry", raw("x"), Options{DryRun: true}); !errors.Is(err, ErrNoDryRun) {
		t.Errorf("no dry run: %v", err)
	}
}

func TestPanicBecomesAnErrorOutcome(t *testing.T) {
	e := newEnv(t)
	Register(e.reg, Def[in, string]{Name: "t.boom", Summary: "x", Risk: RiskMutate, Scope: ScopeWrite, Target: target,
		Execute: func(context.Context, Call, in) (string, error) { panic("kaboom") }})
	res, err := e.reg.Invoke(ctx, UserActor("u", RoleAdmin, ScopeWrite, e.fresh()), "t.boom", raw("x"), Options{})
	if err == nil || !strings.Contains(err.Error(), "panicked") || !res.Audited {
		t.Fatalf("%+v %v", res, err)
	}
	var result string
	e.st.R.QueryRow(`SELECT result FROM audit_log WHERE action='t.boom' AND phase='outcome'`).Scan(&result)
	if result != "error" {
		t.Errorf("outcome %q", result)
	}
	// A plain read that panics is also an error, not a crash.
	Register(e.reg, Def[in, string]{Name: "t.boomread", Summary: "x", Risk: RiskRead, Scope: ScopeRead,
		Execute: func(context.Context, Call, in) (string, error) { panic("read kaboom") }})
	if _, err := e.reg.Invoke(ctx, TokenActor("t", RoleAdmin, ScopeRead), "t.boomread", raw("x"), Options{}); err == nil {
		t.Error("a panicking read returned no error")
	}
}

type failingSink struct {
	inner  Sink
	failAt int
	calls  int
}

func (f *failingSink) Append(ctx context.Context, e audit.Entry) (int64, error) {
	f.calls++
	if f.calls == f.failAt {
		return 0, errors.New("disk full")
	}
	return f.inner.Append(ctx, e)
}
func (f *failingSink) Denied(ctx context.Context, e audit.Entry) (bool, error) {
	return f.inner.Denied(ctx, e)
}

func TestSensitiveReadWhoseIntentWriteFailsRevealsNothing(t *testing.T) {
	e := newEnv(t)
	reveal := &atomic.Int32{}
	reg := New(&failingSink{inner: e.log, failAt: 1}, quiet, WithClock(e.clk.Now))
	Register(reg, Def[in, string]{Name: "secret.reveal", Summary: "x", Risk: RiskRead, Scope: ScopeAdmin, Sensitive: true, Target: target,
		Execute: func(context.Context, Call, in) (string, error) { reveal.Add(1); return "THE-SECRET", nil }})
	res, err := reg.Invoke(ctx, UserActor("u", RoleAdmin, ScopeAdmin, e.fresh()), "secret.reveal", raw("db"), Options{})
	if !errors.Is(err, audit.ErrAuditUnavailable) || res.Out != nil || reveal.Load() != 0 {
		t.Fatalf("out=%v err=%v reveals=%d", res.Out, err, reveal.Load())
	}
	// A failed outcome write still returns the result, flagged.
	reg2 := New(&failingSink{inner: e.log, failAt: 2}, quiet, WithClock(e.clk.Now))
	Register(reg2, Def[in, string]{Name: "t.ok", Summary: "x", Risk: RiskMutate, Scope: ScopeWrite, Target: target,
		Execute: func(context.Context, Call, in) (string, error) { return "done", nil }})
	res, err = reg2.Invoke(ctx, UserActor("u", RoleAdmin, ScopeWrite, e.fresh()), "t.ok", raw("x"), Options{})
	if !errors.Is(err, audit.ErrAuditOutcome) || res.Out != "done" || res.AuditOutcomeRecorded {
		t.Fatalf("outcome failure: %+v %v", res, err)
	}
}

func TestSentinelSecretNeverReachesTheDatabaseBytes(t *testing.T) {
	dir := t.TempDir()
	st, err := store.Open(ctx, dir)
	if err != nil {
		t.Fatal(err)
	}
	al, _ := audit.New(st, quiet)
	reg := New(al, quiet)
	const sentinel = "SENTINEL-do-not-store-9f3a"
	Register(reg, Def[in, string]{Name: "t.secret", Summary: "x", Risk: RiskMutate, Scope: ScopeWrite, Target: target,
		Execute: func(_ context.Context, _ Call, i in) (string, error) {
			return "", fmt.Errorf("connect failed using %s", i.Secret)
		}})
	_, err = reg.Invoke(ctx, UserActor("u", RoleAdmin, ScopeWrite, time.Now().Add(time.Hour)), "t.secret",
		json.RawMessage(`{"name":"db","secret":"`+sentinel+`"}`), Options{})
	if err == nil {
		t.Fatal("expected the action to fail")
	}
	st.Close() // checkpoint into the main file
	var all []byte
	files, _ := filepath.Glob(filepath.Join(dir, "serverdock.db*"))
	for _, f := range files {
		b, _ := os.ReadFile(f)
		all = append(all, b...)
	}
	if len(all) == 0 {
		t.Fatal("no database files read")
	}
	if strings.Contains(string(all), "SENTINEL-do-not-store") {
		t.Fatal("the secret is in the database bytes")
	}
	if !strings.Contains(string(all), "[redacted]") {
		t.Error("expected the redaction placeholder in the stored rows")
	}
}

type envVar struct {
	Key   string `json:"key"`
	Value string `json:"value" sd:"secret"`
}

type embeddedSecrets struct {
	Token string `json:"token" sd:"secret"`
}

type nestedIn struct {
	Name   string            `json:"name"`
	Vars   []envVar          `json:"vars"`
	ByName map[string]envVar `json:"by_name" sd:"audit"`
	Ptr    *envVar           `json:"ptr"`
	embeddedSecrets
}

func (n nestedIn) Validate() error { return nil }

// Secrets in a slice, in a map value, behind a pointer and inside an unexported
// embedded struct never reach the args column, the error column or the logs.
func TestNestedSentinelSecretsNeverReachTheDatabaseBytes(t *testing.T) {
	dir := t.TempDir()
	st, err := store.Open(ctx, dir)
	if err != nil {
		t.Fatal(err)
	}
	var logs strings.Builder
	lg := slog.New(slog.NewTextHandler(&logs, nil))
	al, _ := audit.New(st, lg)
	reg := New(al, lg)
	sentinels := []string{"SLICE-SENTINEL-77", "MAP-SENTINEL-77", "PTR-SENTINEL-77", "EMBEDDED-SENTINEL-77"}
	Register(reg, Def[nestedIn, string]{Name: "t.nested", Summary: "x", Risk: RiskMutate, Scope: ScopeWrite,
		Target: func(n nestedIn) string { return "app:" + n.Name },
		Execute: func(_ context.Context, _ Call, n nestedIn) (string, error) {
			return "", fmt.Errorf("failed with %s %s %s %s", n.Vars[0].Value, n.ByName["k"].Value, n.Ptr.Value, n.Token)
		}})
	body := `{"name":"db","vars":[{"key":"A","value":"SLICE-SENTINEL-77"}],"by_name":{"k":{"key":"K","value":"MAP-SENTINEL-77"}},
		"ptr":{"key":"P","value":"PTR-SENTINEL-77"},"token":"EMBEDDED-SENTINEL-77"}`
	if _, err := reg.Invoke(ctx, UserActor("u", RoleAdmin, ScopeWrite, time.Now().Add(time.Hour)), "t.nested", json.RawMessage(body), Options{}); err == nil {
		t.Fatal("expected the action to fail")
	}
	st.Close()
	var all []byte
	files, _ := filepath.Glob(filepath.Join(dir, "serverdock.db*"))
	for _, f := range files {
		b, _ := os.ReadFile(f)
		all = append(all, b...)
	}
	for _, s := range sentinels {
		if strings.Contains(string(all), s) {
			t.Errorf("%s is in the database bytes", s)
		}
		if strings.Contains(logs.String(), s) {
			t.Errorf("%s is in the logs", s)
		}
	}
	if !strings.Contains(string(all), `"key":"A"`) || !strings.Contains(string(all), "[redacted]") {
		t.Error("the non-secret parts of the arguments should still be recorded")
	}
}

// system.info leaves rss_bytes out when VmRSS was not read, and returns it when it was
// (plan 0016 D8).
func TestSystemInfoRSSOnlyWhenRead(t *testing.T) {
	e := newEnv(t)
	for _, tc := range []struct {
		name string
		snap memstat.Snapshot
		want bool
	}{
		{"not read", memstat.Snapshot{Goroutines: 3}, false},
		{"read", memstat.Snapshot{Goroutines: 3, Proc: memstat.Proc{VmRSS: 52 << 20, HasVmRSS: true}}, true},
	} {
		reg := New(e.log, quiet)
		snap := tc.snap
		RegisterBuiltins(reg, Deps{Version: "v", Started: time.Now(), Audit: e.log, DB: e.st.R, Docker: fakeDocker{}, ReadMem: func() memstat.Snapshot { return snap }})
		res, err := reg.Invoke(ctx, MCPActor("m", RoleAdmin), "system.info", nil, Options{})
		if err != nil {
			t.Fatal(err)
		}
		raw, _ := json.Marshal(res.Out)
		has := strings.Contains(string(raw), `"rss_bytes"`)
		if has != tc.want {
			t.Errorf("%s: rss_bytes present = %v in %s", tc.name, has, raw)
		}
		if tc.want && !strings.Contains(string(raw), `"rss_bytes":54525952`) {
			t.Errorf("%s: wrong value in %s", tc.name, raw)
		}
	}
}

func TestBuiltinsAndSystemInfoReturnsTheAuditHead(t *testing.T) {
	e := newEnv(t)
	reg := New(e.log, quiet)
	RegisterBuiltins(reg, Deps{Version: "v-test", Started: time.Now().Add(-90 * time.Second), Audit: e.log, DB: e.st.R,
		Docker: fakeDocker{}})
	// Give the log some rows first.
	for i := 0; i < 3; i++ {
		e.log.Append(ctx, audit.Entry{ActorKind: "user", ActorID: "u", Action: "app.x", Target: "t", Risk: "mutate",
			Phase: audit.PhaseIntent, Result: audit.ResultPending, ArgsJSON: "{}", RequestID: "r"})
	}
	res, err := reg.Invoke(ctx, MCPActor("m", RoleAdmin), "system.info", nil, Options{})
	if err != nil {
		t.Fatal(err)
	}
	info := res.Out.(SystemInfo)
	h, _ := e.log.Head(ctx)
	if info.AuditRows != 3 || info.AuditHead != h.HashHex() || info.AuditHead == "" || info.Version != "v-test" || info.UptimeSeconds < 89 || info.Goroutines == 0 {
		t.Fatalf("info %+v head %s", info, h.HashHex())
	}
	res, err = reg.Invoke(ctx, MCPActor("m", RoleAdmin), "system.docker", nil, Options{})
	if d := res.Out.(DockerInfo); err != nil || !d.Available || d.Engine != "25.0.0" || d.API != "1.44" {
		t.Fatalf("docker %+v %v", res.Out, err)
	}
	// audit.verify is admin-only (a full scan) and reports the chain.
	if _, err := reg.Invoke(ctx, TokenActor("t", RoleAdmin, ScopeRead), "audit.verify", nil, Options{}); !errors.Is(err, ErrDenied) {
		t.Errorf("audit.verify as a read token: %v", err)
	}
	res, err = reg.Invoke(ctx, TokenActor("t", RoleAdmin, ScopeAdmin), "audit.verify", nil, Options{})
	if v := res.Out.(AuditVerifyResult); err != nil || !v.OK || v.Rows < 3 || v.Head == "" {
		t.Fatalf("verify %+v %v", res.Out, err)
	}
}

type fakeDocker struct{}

func (fakeDocker) Info(context.Context) (string, string, error) { return "25.0.0", "1.44", nil }

// newFuzzEnv is newEnv with a shared store per fuzz worker process (opening a
// database per input would dominate the run).
var fuzzOnce sync.Once
var fuzzShared *env

func newFuzzEnv(t *testing.T) *env {
	fuzzOnce.Do(func() {
		dir, err := os.MkdirTemp("", "sdfuzz")
		if err != nil {
			t.Fatal(err)
		}
		st, err := store.Open(ctx, dir)
		if err != nil {
			t.Fatal(err)
		}
		clk := &clock{t: time.Date(2026, 11, 20, 12, 0, 0, 0, time.UTC)}
		al, _ := audit.New(st, quiet, audit.WithClock(clk.Now))
		e := &env{st: st, log: al, clk: clk, execs: map[string]*atomic.Int32{}}
		e.reg = New(al, quiet, WithClock(clk.Now))
		e.add("t.mutate", Def[in, string]{Risk: RiskMutate, Scope: ScopeWrite, Target: target})
		fuzzShared = e
	})
	return fuzzShared
}

func TestSystemPanelCertIsAPublicRead(t *testing.T) {
	e := newEnv(t)
	// Without a panel (--proxy=false) the action does not exist.
	bare := New(e.log, quiet)
	RegisterBuiltins(bare, Deps{DB: e.st.R})
	if _, err := bare.Invoke(ctx, TokenActor("t", RoleAdmin, ScopeRead), "system.panel_cert", nil, Options{}); err == nil {
		t.Error("system.panel_cert is registered without a panel")
	}
	reg := New(e.log, quiet)
	RegisterBuiltins(reg, Deps{DB: e.st.R, PanelCert: func() PanelCert {
		return PanelCert{Fingerprint: "AB:CD", Created: time.Unix(1, 0), NotAfter: time.Unix(2, 0), RenewSoon: true}
	}})
	res, err := reg.Invoke(ctx, TokenActor("t", RoleAdmin, ScopeRead), "system.panel_cert", nil, Options{})
	if got, _ := res.Out.(PanelCert); err != nil || got.Fingerprint != "AB:CD" || !got.RenewSoon {
		t.Fatalf("%+v %v", res.Out, err)
	}
}

func TestSystemDockerShowsTheBindFactsOnlyWhenTheServerKnowsThem(t *testing.T) {
	e := newEnv(t)
	call := func(d Deps) DockerInfo {
		reg := New(e.log, quiet)
		RegisterBuiltins(reg, d)
		res, err := reg.Invoke(ctx, TokenActor("t", RoleAdmin, ScopeRead), "system.docker", nil, Options{})
		if err != nil {
			t.Fatal(err)
		}
		return res.Out.(DockerInfo)
	}
	if o := call(Deps{DB: e.st.R}); o.BindsEnabled != nil || len(o.BindWarnings) != 0 {
		t.Errorf("no facts: %+v", o)
	}
	off := call(Deps{DB: e.st.R, BindFacts: func() BindFacts { return BindFacts{} }})
	if off.BindsEnabled == nil || *off.BindsEnabled {
		t.Errorf("off must be said as false, not left out: %+v", off.BindsEnabled)
	}
	on := call(Deps{DB: e.st.R, BindFacts: func() BindFacts {
		return BindFacts{Enabled: true, Warnings: []string{"the bind root /srv is on a filesystem mounted without nosuid"}}
	}})
	if on.BindsEnabled == nil || !*on.BindsEnabled || len(on.BindWarnings) != 0 {
		t.Errorf("a read-scope caller sees whether binds are on, never the warnings: %+v", on)
	}
	reg := New(e.log, quiet)
	RegisterBuiltins(reg, Deps{DB: e.st.R, BindFacts: func() BindFacts {
		return BindFacts{Enabled: true, Warnings: []string{"the bind root /srv is on a filesystem mounted without nosuid"}}
	}})
	res, err := reg.Invoke(ctx, TokenActor("a", RoleAdmin, ScopeAdmin), "system.docker", nil, Options{})
	if err != nil {
		t.Fatal(err)
	}
	if adm := res.Out.(DockerInfo); len(adm.BindWarnings) != 1 {
		t.Errorf("an admin caller sees the warnings: %+v", adm)
	}
}

// A webhook delivery's sender address is recorded in its audit row (it may have passed
// the panel allowlist on its signature alone).
func TestWebhookSenderIPIsAudited(t *testing.T) {
	e := newEnv(t)
	hook := WebhookActor("hook-1", "app:web").WithPeer(netip.MustParseAddr("140.82.112.1"))
	if _, err := e.reg.Invoke(ctx, hook, "t.mutate_hook", raw("web"), Options{}); err != nil {
		t.Fatal(err)
	}
	var args string
	if err := e.st.R.QueryRow(`SELECT args_json FROM audit_log WHERE action = 't.mutate_hook' AND phase = 'intent'`).Scan(&args); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(args, `"sender_ip":"140.82.112.1"`) {
		t.Fatalf("args %s", args)
	}
}

type countingDocker struct {
	fakeDocker
	run, total int
	err        error
}

func (c countingDocker) Counts(context.Context) (int, int, error) { return c.run, c.total, c.err }

func TestSystemDockerCounts(t *testing.T) {
	e := newEnv(t)
	call := func(d interface {
		Info(ctx context.Context) (engine, api string, err error)
	}) (DockerInfo, string) {
		reg := New(e.log, quiet)
		RegisterBuiltins(reg, Deps{DB: e.st.R, Docker: d})
		res, err := reg.Invoke(ctx, TokenActor("t", RoleAdmin, ScopeRead), "system.docker", nil, Options{})
		if err != nil {
			t.Fatal(err)
		}
		raw, _ := json.Marshal(res.Out)
		return res.Out.(DockerInfo), string(raw)
	}
	o, raw := call(countingDocker{run: 7, total: 9})
	if o.ContainersRunning == nil || *o.ContainersRunning != 7 || *o.ContainersTotal != 9 || !strings.Contains(raw, `"containers_running":7`) {
		t.Fatalf("%s", raw)
	}
	// Zero running is a real value.
	if _, raw := call(countingDocker{run: 0, total: 2}); !strings.Contains(raw, `"containers_running":0`) {
		t.Fatalf("%s", raw)
	}
	// /info fails: the counts are absent and the rest is unchanged.
	o, raw = call(countingDocker{err: errors.New("boom /var/run/docker.sock")})
	if strings.Contains(raw, "containers_") || strings.Contains(raw, "boom") || !o.Available || o.Engine != "25.0.0" {
		t.Fatalf("%s", raw)
	}
	// A client that cannot count leaves them out too.
	if _, raw := call(fakeDocker{}); strings.Contains(raw, "containers_") {
		t.Fatalf("%s", raw)
	}
	// An impossible answer is not shown.
	if _, raw := call(countingDocker{run: 5, total: 2}); strings.Contains(raw, "containers_") {
		t.Fatalf("%s", raw)
	}
}

// Unchanged answers in Execute's place and leaves no audit row; the policy still comes first.
func TestAnUnchangedCallIsNotRecorded(t *testing.T) {
	e := newEnv(t)
	r := e.reg
	rows := func() (n int) {
		if err := e.st.R.QueryRow(`SELECT count(*) FROM audit_log WHERE action = 'test.unchanged' AND phase = 'intent'`).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	same, ran := true, 0
	Register(r, Def[in, int]{
		Name: "test.unchanged", Summary: "s", Risk: RiskMutate, Scope: ScopeAdmin,
		Target:    target,
		Unchanged: func(context.Context, Call, in) (int, bool) { return 7, same },
		Execute:   func(context.Context, Call, in) (int, error) { ran++; return 8, nil },
	})
	admin := UserSessionActor("1", "s", RoleAdmin, ScopeAdmin, time.Time{})
	res, err := r.Invoke(ctx, admin, "test.unchanged", json.RawMessage(`{"name":"a"}`), Options{})
	if err != nil || res.Out != 7 || ran != 0 || res.Audited || rows() != 0 {
		t.Fatal(res, err, ran, rows())
	}
	if _, err := r.Invoke(ctx, UserSessionActor("2", "t", RoleMember, ScopeRead, time.Time{}), "test.unchanged", json.RawMessage(`{"name":"a"}`), Options{}); !errors.Is(err, ErrDenied) {
		t.Fatal(err)
	}
	same = false
	res, err = r.Invoke(ctx, admin, "test.unchanged", json.RawMessage(`{"name":"a"}`), Options{})
	if err != nil || ran != 1 || rows() != 1 {
		t.Fatal(res, err, ran, rows())
	}
}

// Unchanged skips the audit row and the guards: nothing that needs either may have it, and a
// panic in it is caught like one in Execute.
func TestUnchangedIsOnlyForAPlainMutateAction(t *testing.T) {
	def := func() Def[in, int] {
		return Def[in, int]{
			Name: "test.same", Summary: "s", Risk: RiskMutate, Scope: ScopeAdmin, Target: target,
			Unchanged: func(context.Context, Call, in) (int, bool) { panic("boom") },
			Execute:   func(context.Context, Call, in) (int, error) { return 0, nil },
		}
	}
	for name, change := range map[string]func(*Def[in, int]){
		"read":           func(d *Def[in, int]) { d.Risk, d.Scope = RiskRead, ScopeRead },
		"destructive":    func(d *Def[in, int]) { d.Risk = RiskDestructive },
		"sensitive":      func(d *Def[in, int]) { d.Sensitive = true },
		"removes access": func(d *Def[in, int]) { d.RemovesAccess = true },
	} {
		e := newEnv(t)
		d := def()
		change(&d)
		func() {
			defer func() {
				if p := recover(); p == nil || !strings.Contains(fmt.Sprint(p), "Unchanged") {
					t.Errorf("%s: %v", name, p)
				}
			}()
			Register(e.reg, d)
		}()
	}
	e := newEnv(t)
	Register(e.reg, def())
	admin := UserSessionActor("1", "s", RoleAdmin, ScopeAdmin, time.Time{})
	if _, err := e.reg.Invoke(ctx, admin, "test.same", json.RawMessage(`{"name":"a"}`), Options{}); err == nil || !strings.Contains(err.Error(), "panicked") {
		t.Error(err)
	}
}
