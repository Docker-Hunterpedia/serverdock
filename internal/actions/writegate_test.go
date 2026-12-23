package actions

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"
)

type gateIn struct{}

func (gateIn) Validate() error { return nil }

// M7b: a closed write gate refuses every non-read action, for every caller (the
// system invoker included), and lets reads run.
func TestWriteGateRefusesNonReadActions(t *testing.T) {
	r := New(newEnv(t).log, quiet)
	ran := 0
	Register(r, Def[gateIn, struct{}]{Name: "t.read", Summary: "r", Risk: RiskRead, Scope: ScopeRead,
		Execute: func(context.Context, Call, gateIn) (struct{}, error) { ran++; return struct{}{}, nil }})
	Register(r, Def[gateIn, struct{}]{Name: "t.mutate", Summary: "m", Risk: RiskMutate, Scope: ScopeAdmin, System: "test", Target: func(gateIn) string { return "x" },
		Execute: func(context.Context, Call, gateIn) (struct{}, error) { ran++; return struct{}{}, nil }})
	closed := true
	r.SetWriteGate(func() bool { return closed })
	admin := UserActor("1", RoleAdmin, ScopeAdmin, time.Time{})
	if _, err := r.Invoke(context.Background(), admin, "t.read", json.RawMessage(`{}`), Options{}); err != nil {
		t.Fatalf("read: %v", err)
	}
	_, err := r.Invoke(context.Background(), admin, "t.mutate", json.RawMessage(`{}`), Options{})
	if !errors.Is(err, ErrUnavailable) {
		t.Fatalf("mutate while closed: %v", err)
	}
	if _, err := r.SystemInvoker().Invoke(context.Background(), "t.mutate", json.RawMessage(`{}`), Options{}); !errors.Is(err, ErrUnavailable) {
		t.Fatalf("system while closed: %v", err)
	}
	closed = false
	if _, err := r.Invoke(context.Background(), admin, "t.mutate", json.RawMessage(`{}`), Options{}); err != nil {
		t.Fatalf("mutate while open: %v", err)
	}
	if ran != 2 {
		t.Fatalf("ran %d", ran)
	}
}
