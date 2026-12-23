package actions

import (
	"context"
	"errors"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/Docker-Hunterpedia/serverdock/internal/audit"
)

func TestRegisterRefusesAuditReadOnANonRead(t *testing.T) {
	e := newEnv(t)
	for _, risk := range []Risk{RiskMutate, RiskDestructive} {
		func() {
			defer func() {
				p := recover()
				if p == nil || !strings.Contains(p.(string), "AuditRead") {
					t.Errorf("risk %v: Register did not panic about AuditRead: %v", risk, p)
				}
			}()
			Register(e.reg, Def[in, string]{Name: "t.badaudit", Summary: "x", Risk: risk, Scope: ScopeAdmin, AuditRead: true, Target: target,
				Execute: func(context.Context, Call, in) (string, error) { return "", nil }})
		}()
	}
}

func TestAuditReadWritesIntentThenOutcomeWithNoFreshTwoFactor(t *testing.T) {
	e := newEnv(t)
	e.add("t.auditread", Def[in, string]{Risk: RiskRead, Scope: ScopeWrite, AuditRead: true, Target: target})
	info, _ := e.reg.Lookup("t.auditread")
	if !info.AuditRead || info.Sensitive {
		t.Fatalf("info: %+v", info)
	}
	// A write-scope token reads it (no 2FA, tokens keep their scope), and MCP cannot.
	res, err := e.reg.Invoke(ctx, TokenActor("tok", RoleAdmin, ScopeWrite), "t.auditread", raw("web"), Options{})
	if err != nil || res.Out != "did web" || !res.Audited || !res.AuditOutcomeRecorded {
		t.Fatalf("token read: %+v %v", res, err)
	}
	stale := UserActor("u", RoleAdmin, ScopeWrite, e.clk.Now().Add(-1)) // no fresh 2FA
	if _, err := e.reg.Invoke(ctx, stale, "t.auditread", raw("web"), Options{}); err != nil {
		t.Fatalf("a user without fresh 2FA must read: %v", err)
	}
	if _, err := e.reg.Invoke(ctx, MCPActor("m", RoleAdmin), "t.auditread", raw("web"), Options{}); !errors.Is(err, ErrDenied) {
		t.Errorf("MCP must be denied: %v", err)
	}
	if _, err := e.reg.Invoke(ctx, TokenActor("r", RoleAdmin, ScopeRead), "t.auditread", raw("web"), Options{}); !errors.Is(err, ErrDenied) {
		t.Errorf("a read token must be denied: %v", err)
	}
	var intents, outcomes int
	e.st.R.QueryRow(`SELECT count(*) FROM audit_log WHERE action='t.auditread' AND phase='intent'`).Scan(&intents)
	e.st.R.QueryRow(`SELECT count(*) FROM audit_log WHERE action='t.auditread' AND phase='outcome' AND result='ok'`).Scan(&outcomes)
	if intents != 2 || outcomes != 2 {
		t.Errorf("intent rows %d, outcome rows %d (want 2 and 2)", intents, outcomes)
	}
}

func TestAuditReadIntentFailureReturnsNoLog(t *testing.T) {
	e := newEnv(t)
	var reads atomic.Int32
	reg := New(&failingSink{inner: e.log, failAt: 1}, quiet, WithClock(e.clk.Now))
	Register(reg, Def[in, string]{Name: "deploys.logs", Summary: "x", Risk: RiskRead, Scope: ScopeWrite, AuditRead: true, Target: target,
		Execute: func(context.Context, Call, in) (string, error) { reads.Add(1); return "LOG-TEXT", nil }})
	res, err := reg.Invoke(ctx, TokenActor("t", RoleAdmin, ScopeWrite), "deploys.logs", raw("web"), Options{})
	if !errors.Is(err, audit.ErrAuditUnavailable) || res.Out != nil || reads.Load() != 0 {
		t.Fatalf("out=%v err=%v reads=%d: no data may come back when the intent cannot be written", res.Out, err, reads.Load())
	}
	// A failed outcome row still returns the read, flagged (the intent was recorded).
	reg2 := New(&failingSink{inner: e.log, failAt: 2}, quiet, WithClock(e.clk.Now))
	Register(reg2, Def[in, string]{Name: "deploys.logs", Summary: "x", Risk: RiskRead, Scope: ScopeWrite, AuditRead: true, Target: target,
		Execute: func(context.Context, Call, in) (string, error) { return "LOG-TEXT", nil }})
	res, err = reg2.Invoke(ctx, TokenActor("t", RoleAdmin, ScopeWrite), "deploys.logs", raw("web"), Options{})
	if !errors.Is(err, audit.ErrAuditOutcome) || res.AuditOutcomeRecorded || res.Out != "LOG-TEXT" {
		t.Fatalf("outcome failure: %+v %v", res, err)
	}
}
