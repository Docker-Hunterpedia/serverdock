package main

import (
	"context"
	"database/sql"
	"io"
	"log/slog"
	"testing"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/actions"
	"github.com/Docker-Hunterpedia/serverdock/internal/agent/proxy"
	"github.com/Docker-Hunterpedia/serverdock/internal/agentops"
	"github.com/Docker-Hunterpedia/serverdock/internal/audit"
	"github.com/Docker-Hunterpedia/serverdock/internal/deploy"
	"github.com/Docker-Hunterpedia/serverdock/internal/domainstore"
	"github.com/Docker-Hunterpedia/serverdock/internal/jobs"
	"github.com/Docker-Hunterpedia/serverdock/internal/store"
)

// applier is the smallest proxy client the domain part accepts.
type nullClient struct{}

func (nullClient) ProxyApply(context.Context, []agentops.Route, bool) (agentops.ApplyResult, error) {
	return agentops.ApplyResult{Applied: true}, nil
}
func (nullClient) ProxyApplyArgs(context.Context, agentops.ApplyArgs) (agentops.ApplyResult, error) {
	return agentops.ApplyResult{Applied: true}, nil
}

// The boot order of D4 is wired in bootDomains: removing the restart budget from it must
// fail a test (plan 0006 Revision 8, review fix 5). A name with two restarts inside the
// window is paused before the base config is built, so the boot is the third load.
func TestBootDomainsRunsTheRestartBudgetAndLeavesThePausedNameOut(t *testing.T) {
	ctx := context.Background()
	st, err := store.Open(ctx, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	for _, q := range []string{
		`INSERT INTO projects(id, name, created_at) VALUES (1, 'p', 'x')`,
		`INSERT INTO services(id, project_id, name, image_ref, container_port, health_kind, health_timeout_s, health_passes, strategy, drain_s, stop_grace_s, created_at, updated_at)
			VALUES (1, 1, 'web', 'nginx:1', 8080, 'tcp', 60, 3, 'blue_green', 10, 10, 'x', 'x')`,
	} {
		if _, err := st.W.Exec(q); err != nil {
			t.Fatal(err)
		}
	}
	ds := domainstore.New(st, nil)
	if _, err := ds.Add(ctx, domainstore.AddIn{Raw: "a.example.com", ServiceID: 1}); err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	for i := 0; i < 2; i++ {
		if _, err := st.W.Exec(`INSERT INTO acme_restart_log(name, at) VALUES ('a.example.com', ?)`, now.Add(-time.Duration(i+1)*time.Minute).Format(domainstore.TimeLayout)); err != nil {
			t.Fatal(err)
		}
	}
	routes := deploy.NewRoutes(st, nullClient{}, log)
	js := jobs.NewStore(st, nil)
	ds.EnqueueSystem = func(ctx context.Context, tx *sql.Tx, kind string, at time.Time) error {
		_, _, err := jobs.EnqueueSystemTx(ctx, tx, kind, at, js.Now())
		return err
	}
	if err := routes.SetDomains(deploy.DomainConfig{Store: ds}); err != nil {
		t.Fatal(err)
	}
	al, err := audit.New(st, log)
	if err != nil {
		t.Fatal(err)
	}
	inv := actions.New(al, log).SystemInvoker()
	t.Cleanup(func() { proxy.SetEventWriter(nil) })

	part, _ := bootDomains(ctx, st, acmeFlags{}, routes, ds, inv, log)
	d, err := ds.Get(ctx, "a.example.com")
	if err != nil {
		t.Fatal(err)
	}
	if !d.AcmePaused {
		t.Fatal("bootDomains did not run the restart budget: a name with two restarts inside the window must be paused before the base load")
	}
	if len(part.Domains) != 1 || !part.Domains[0].Paused {
		t.Errorf("the base part loads the paused name: %+v", part.Domains)
	}
	if _, ok, _ := js.QueuedSystem(ctx, jobs.KindDomainsResume); !ok {
		t.Error("no resume job was queued with the boot pause")
	}
}

// The job kinds the domain store queues are the ones the scheduler runs.
func TestDomainStoreJobKindsAreTheSchedulersKinds(t *testing.T) {
	if domainstore.JobPause != jobs.KindDomainsPause || domainstore.JobResume != jobs.KindDomainsResume {
		t.Fatalf("%q %q vs %q %q", domainstore.JobPause, domainstore.JobResume, jobs.KindDomainsPause, jobs.KindDomainsResume)
	}
}
