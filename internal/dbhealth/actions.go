package dbhealth

import (
	"context"
	"errors"
	"strings"

	"github.com/Docker-Hunterpedia/serverdock/internal/actions"
)

// ServiceIn names one database.
type ServiceIn struct {
	Service string `json:"service" doc:"<project>/<service>"`
}

// Validate implements actions.Validator.
func (in ServiceIn) Validate() error {
	project, service, ok := strings.Cut(in.Service, "/")
	if !ok || project == "" || service == "" || strings.Contains(service, "/") || len(in.Service) > 200 {
		return errors.New("service: <project>/<service>")
	}
	return nil
}

// SlowSetIn turns slow queries on or off.
type SlowSetIn struct {
	Service string `json:"service" doc:"<project>/<service>"`
	On      bool   `json:"on"`
}

// Validate implements actions.Validator.
func (in SlowSetIn) Validate() error { return ServiceIn{in.Service}.Validate() }

// ResetOut is what databases.health_reset answers.
type ResetOut struct {
	Service string `json:"service"`
	Reset   bool   `json:"reset"`
}

// RegisterActions adds them. Every one is for a signed-in admin.
func RegisterActions(r *actions.Registry, h *Health) {
	target := func(in ServiceIn) string { return in.Service }
	actions.Register(r, actions.Def[ServiceIn, Out]{
		Name: "databases.health", Summary: "Read once what makes a managed database slow or full: connections, size, memory, long and slow queries (numbers only, no query text), and what stands out. Nothing is stored.",
		Risk: actions.RiskRead, Scope: actions.ScopeAdmin, SessionOnly: true, Target: target,
		Execute: func(ctx context.Context, _ actions.Call, in ServiceIn) (Out, error) {
			return h.read(ctx, in.Service, false)
		},
	})
	actions.Register(r, actions.Def[ServiceIn, Out]{
		Name: "databases.health_texts", Summary: "The same reading with the texts of the slow queries. Comments are removed, and strings and numbers are replaced, as far as ServerDock can tell. Names stay, also those in double quotes.",
		Risk: actions.RiskRead, Scope: actions.ScopeAdmin, Sensitive: true, SessionOnly: true, AuditRead: true, Target: target,
		Execute: func(ctx context.Context, _ actions.Call, in ServiceIn) (Out, error) {
			return h.read(ctx, in.Service, true)
		},
	})
	actions.Register(r, actions.Def[SlowSetIn, SlowSetOut]{
		Name: "databases.slow_queries_set", Summary: "Turn the record of slow queries of a PostgreSQL database on or off. The database restarts unless it loads the module already: its apps lose their connection for some seconds. Refused while the database has saved changes that are not deployed, or other work under way. Answers when the database runs again, or says which deploy to look at.",
		Risk: actions.RiskMutate, Scope: actions.ScopeAdmin, Sensitive: true, SessionOnly: true, RecentCode: true,
		Target: func(in SlowSetIn) string { return in.Service },
		Execute: func(ctx context.Context, c actions.Call, in SlowSetIn) (SlowSetOut, error) {
			return h.slowSet(ctx, c, in.Service, in.On)
		},
	})
	actions.Register(r, actions.Def[ServiceIn, ResetOut]{
		Name: "databases.health_reset", Summary: "Start the numbers of the slow queries of a PostgreSQL or MySQL database again from zero.",
		Risk: actions.RiskMutate, Scope: actions.ScopeAdmin, SessionOnly: true, Target: target,
		Execute: func(ctx context.Context, _ actions.Call, in ServiceIn) (ResetOut, error) {
			return ResetOut{Service: in.Service, Reset: true}, h.reset(ctx, in.Service)
		},
	})
}
