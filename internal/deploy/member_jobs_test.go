package deploy

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"testing"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/actions"
	"github.com/Docker-Hunterpedia/serverdock/internal/audit"
	"github.com/Docker-Hunterpedia/serverdock/internal/store"
)

// Plan 0039: a member's deploy, restart and build run as jobs, so the job-only actions
// behind them are in the member list; a delete's and the automatic update's are not. A dry
// run stops after the policy check, so nothing is run.
func TestAMemberMayRunItsOwnJobs(t *testing.T) {
	ctx := context.Background()
	st, err := store.Open(ctx, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	al, err := audit.New(st, log)
	if err != nil {
		t.Fatal(err)
	}
	reg := actions.New(al, log)
	RegisterJobActions(reg, &Runner{})
	registerBuildActions(reg, &svcDeps{}, &BuildEngine{})
	inv := reg.SystemInvoker()
	for _, a := range []actions.Actor{
		actions.UserSessionActor("1", "pub", actions.RoleMember, actions.ScopeWrite, time.Now()),
		actions.TokenActor("1", actions.RoleMember, actions.ScopeWrite),
	} {
		for name, c := range map[string]struct {
			in   string
			want bool
		}{
			"jobs.run_deploy":         {`{"job":1,"service":"p/s"}`, true},
			"jobs.run_restart":        {`{"job":1}`, true},
			"jobs.run_build":          {`{"job":1,"service":"p/s"}`, true},
			"jobs.run_service_delete": {`{"job":1,"service":"p/s"}`, false},
		} {
			_, err := inv.InvokeAs(ctx, a, name, []byte(c.in), actions.Options{DryRun: true})
			want := actions.ErrDenied
			if c.want {
				want = actions.ErrNoDryRun
			}
			if !errors.Is(err, want) {
				t.Errorf("%s as a member's %s: %v", name, a.Kind(), err)
			}
		}
	}
}
