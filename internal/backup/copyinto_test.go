package backup

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/Docker-Hunterpedia/serverdock/internal/agent"
	"github.com/Docker-Hunterpedia/serverdock/internal/agentops"
)

// copyOps lists a container for each of the two databases of a copy.
type copyOps struct {
	*fakeOps
	stopped bool // the target's container does not run
}

func (o *copyOps) ContainerList(context.Context) (agentops.ListResult, error) {
	return agentops.ListResult{Containers: []agentops.ListedContainer{
		{ID: strings.Repeat("c", 64), Labels: agentops.ListedLabels{Service: "1", Deploy: "7"}},
		{ID: strings.Repeat("d", 64), Labels: agentops.ListedLabels{Service: "2", Deploy: "8"}},
	}}, nil
}

func (o *copyOps) ContainerInspect(_ context.Context, id string) (agentops.ContainerState, error) {
	return agentops.ContainerState{ID: id, Owned: true, Running: !o.stopped || id[0] == 'c'}, nil
}

// copyRig is shop/db (service 1) with two backups and pv/db (service 2), both live.
func copyRig(t *testing.T, engine string) (*rig, *copyOps) {
	t.Helper()
	g := newRig(t)
	g.database(engine)
	g.target()
	for range 2 {
		out, err := g.call(admin(), "backups.run", map[string]any{"service": "shop/db"})
		if err != nil {
			t.Fatal(err)
		}
		if err := g.runJob(out.(QueuedOut).Job); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := g.call(admin(), "databases.create", map[string]any{"project": "pv", "name": "db", "engine": engine}); err != nil {
		t.Fatal(err)
	}
	for _, q := range []string{
		`INSERT INTO deploys(id, service_id, number, kind, snapshot_json, status, actor_kind, actor_id, created_at, committed_at)
			SELECT 8, 2, 1, 'deploy', json_set(d.snapshot_json, '$.env_version_id', s.env_version_id), 'succeeded', 'user', '1', 'x', 'x' FROM deploys d, services s WHERE d.id = 7 AND s.id = 2`,
		`UPDATE services SET active_deploy_id = 8 WHERE id = 2`,
	} {
		if _, err := g.st.W.Exec(q); err != nil {
			t.Fatal(err)
		}
	}
	ops := &copyOps{fakeOps: g.ops}
	g.deps.Ops = ops
	return g, ops
}

func TestCopyInto(t *testing.T) {
	g, ops := copyRig(t, "postgres")
	ctx := context.Background()
	newest, err := g.run.NewestReadBack(ctx, 1)
	if err != nil || newest != 2 {
		t.Fatal("newest: ", newest, err)
	}
	g.st.W.Exec(`UPDATE backups SET missing_at = 'x' WHERE id = 2`)
	if id, err := g.run.NewestReadBack(ctx, 1); err != nil || id != 1 {
		t.Fatal("a missing one counts: ", id, err)
	}
	g.st.W.Exec(`UPDATE backups SET missing_at = NULL`)

	began := 0
	begin := func() error {
		began++
		if began == 1 && len(ops.restores) != 0 {
			t.Error("loaded before it was recorded")
		}
		return nil
	}
	refused := func(what, want string) {
		t.Helper()
		err := g.run.CopyInto(ctx, 1, 2, newest, begin)
		if err == nil || !strings.Contains(err.Error(), want) || began != 0 || len(ops.restores) != 0 {
			t.Fatal(what, err, began, len(ops.restores))
		}
	}
	g.deps.FreeDisk = func() (uint64, error) { return 3*400 - 1, nil }
	refused("disk", "not enough free disk space")
	g.deps.FreeDisk = nil
	g.st.W.Exec(`UPDATE backups SET engine_version = '18' WHERE id = 2`)
	g.st.W.Exec(`UPDATE databases SET engine_version = '18' WHERE service_id = 1`)
	g.st.W.Exec(`UPDATE databases SET engine_version = '17' WHERE service_id = 2`)
	refused("version", "remove the preview and open it again")
	g.st.W.Exec(`UPDATE databases SET engine_version = '18' WHERE service_id = 2`)
	ops.stopped = true
	refused("stopped", "not running")
	ops.stopped = false

	stop := errors.New("no login")
	if err := g.run.CopyInto(ctx, 1, 2, newest, func() error { return stop }); !errors.Is(err, stop) || len(ops.restores) != 0 {
		t.Fatal(err, len(ops.restores))
	}
	if err := g.run.CopyInto(ctx, 1, 2, newest, begin); err != nil || began != 1 {
		t.Fatal(err, began)
	}
	a := ops.restores[0]
	// Grants are left out: the preview's server has none of the roles they name.
	if a.Service != 2 || a.Container != strings.Repeat("d", 64) || !slices.Contains(a.Dump.Cmd, "--no-privileges") || !strings.Contains(a.Key, ops.runs[1].Key) {
		t.Fatalf("%d %s %v", a.Service, a.Container, a.Dump.Cmd)
	}

	for _, c := range []struct{ code, msg, want string }{
		{agent.CodeUnavailable, "503", "from its storage"},
		{agent.CodeDocker, "the backup could not be read: connection reset", "from its storage"},
		{agent.CodeDocker, "the restore command failed", "memory limit"},
	} {
		g.ops.restErr = &agent.OpError{Code: c.code, Msg: c.msg}
		if err := g.run.CopyInto(ctx, 1, 2, newest, begin); err == nil || !strings.Contains(err.Error(), c.want) {
			t.Error(c.code, c.msg, err)
		}
	}
}

// Systems M1: a load that failed leaves the preview's Redis stopped, and it can be run again.
func TestCopyIntoAStoppedRedis(t *testing.T) {
	g, ops := copyRig(t, "redis")
	ops.stopped = true
	if err := g.run.CopyInto(context.Background(), 1, 2, 2, func() error { return nil }); err != nil || len(ops.restores) != 1 || ops.restores[0].Container != strings.Repeat("d", 64) {
		t.Fatal(err, len(ops.restores))
	}
}
