package autoupdate

import (
	"context"
	"encoding/json"
	"log/slog"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/audit"
	"github.com/Docker-Hunterpedia/serverdock/internal/redact"
)

// Alert kinds (the alerts engine keys them as <kind>:<service>[:<deploy>]).
const (
	AlertKind       = "auto_update"        // an update's result: loud on a failure
	AlertKindPolicy = "auto_update_policy" // a change of a policy: always quiet
)

// Notice is one alert the auto-update code wants sent. Loud false is sent silently.
type Notice struct {
	Kind, Key, Title, Detail string
	Service                  int64
	Loud                     bool
}

// Hub is what the policy actions, the daily check, the job and the outcome recorder
// share: where to send an alert and where to write a system audit row. Every field is
// optional (nil means "do not"), so a test builds only what it checks.
type Hub struct {
	Audit  audit.Appender
	Notify func(Notice)
	Log    *slog.Logger
	Now    func() time.Time
}

// Time is now.
func (h *Hub) Time() time.Time {
	if h != nil && h.Now != nil {
		return h.Now()
	}
	return time.Now()
}

func (h *Hub) log() *slog.Logger {
	if h == nil || h.Log == nil {
		return slog.New(slog.DiscardHandler)
	}
	return h.Log
}

// Alert sends n through the alert engine.
func (h *Hub) Alert(n Notice) {
	if h == nil || h.Notify == nil {
		return
	}
	h.Notify(n)
}

// AuditSystem writes one system audit row (an outcome, a pause, a turn-off by the
// system). args hold fixed words, versions and short digests: never a secret.
func (h *Hub) AuditSystem(ctx context.Context, action, target, risk string, args map[string]any) {
	if h == nil || h.Audit == nil {
		return
	}
	b, _ := json.Marshal(args)
	_, err := audit.Execute(context.WithoutCancel(ctx), h.Audit, h.log(), redact.New(), audit.Entry{
		ActorKind: "system", ActorID: "system", Executor: "system", Action: action, Target: target, Risk: risk, ArgsJSON: string(b),
	}, func(context.Context) (struct{}, error) { return struct{}{}, nil })
	if err != nil {
		h.log().Warn("autoupdate: could not write the audit rows", "action", action)
	}
}
