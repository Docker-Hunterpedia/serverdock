//go:build integration

package agentops_test

import (
	"context"
	"io"
	"log/slog"
	"os/exec"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/agent"
	"github.com/Docker-Hunterpedia/serverdock/internal/agent/dockerapi"
	"github.com/Docker-Hunterpedia/serverdock/internal/agentops"
	"github.com/Docker-Hunterpedia/serverdock/internal/policy"
)

// Plan 0057 L2: a disk that fills while a dump loads stops the load, the database beside can
// be removed, the data in use is as before and another program on the server still answers.
// The disk's figure is given by the test: the real disk of a shared machine is not filled.
func TestIntegrationLoadStopsOnAFullDisk(t *testing.T) {
	if exec.Command("docker", "info").Run() != nil {
		t.Skip("no Docker")
	}
	docker := func(args ...string) string {
		t.Helper()
		out, err := exec.Command("docker", args...).CombinedOutput()
		if err != nil {
			t.Fatalf("docker %s: %v: %s", args[0], err, out)
		}
		return strings.TrimSpace(string(out))
	}
	db, other := "sd-loaddata-disk", "sd-loaddata-disk-other"
	cleanup := func() { _ = exec.Command("docker", "rm", "-f", "-v", db, other).Run() }
	cleanup()
	t.Cleanup(cleanup)
	docker("run", "-d", "--name", other, "--network", "none", "redis:7.4.5-alpine")
	id := docker("run", "-d", "--name", db, "--network", "none", "-e", "POSTGRES_USER=app", "-e", "POSTGRES_PASSWORD=it-pass", "-e", "POSTGRES_DB=app",
		"--label", agentops.LabelManaged+"=1", "--label", agentops.LabelInstance+"="+vcInstance, "--label", agentops.LabelProject+"=3",
		"--label", agentops.LabelService+"=7", "--label", agentops.LabelDeploy+"=1", "--label", agentops.LabelAttempt+"=1",
		"postgres:17.6-alpine")
	psql := func(name, sql string) string {
		return docker("exec", db, "psql", "-At", "-v", "ON_ERROR_STOP=1", "-U", "app", "-d", name, "-c", sql)
	}
	for i := 0; exec.Command("docker", "exec", db, "psql", "-h", "127.0.0.1", "-U", "app", "-d", "app", "-c", "SELECT 1").Run() != nil; i++ {
		if i > 120 {
			t.Fatal("postgres did not start")
		}
		time.Sleep(time.Second)
	}
	psql("app", "CREATE TABLE t(n int); INSERT INTO t VALUES (1)")

	d := dockerapi.New("/var/run/docker.sock")
	t.Cleanup(d.Close)
	var full atomic.Bool
	deps := agentops.Deps{Docker: d, Instance: vcInstance, CheckCreate: policy.CheckCreateAgent, PanelOps: agentops.PanelOps, Log: slog.New(slog.DiscardHandler)}
	agentops.SetDiskProbes(&deps, func() uint64 {
		if full.Load() {
			return 100 << 20
		}
		return 100 << 30
	}, func() uint64 { return 1 << 30 })
	ops, err := agentops.Handlers(deps)
	if err != nil {
		t.Fatal(err)
	}
	c := hubClient(t, ops)

	ctx := context.Background()
	a := agentops.LoadArgs{Container: id, Service: 7, Engine: "postgres", DB: "app", User: "app", ID: strings.Repeat("ab", 16), Env: []string{"PGPASSWORD=it-pass"}}
	step := func(s string) {
		t.Helper()
		x := a
		x.Step = s
		if _, err := c.DatabaseLoad(ctx, x); err != nil {
			t.Fatal(s, err)
		}
	}
	step(agentops.LoadPrepare)
	in := a
	in.Kind = "postgres_sql"
	time.AfterFunc(3*time.Second, func() { full.Store(true) })
	start := time.Now()
	_, err = c.DatabaseLoadIn(ctx, in, func(w io.Writer) error {
		_, err := io.WriteString(w, "--\n-- PostgreSQL database dump\n--\n\nCREATE TABLE public.u (n int);\nSELECT pg_sleep(60);\n")
		return err
	})
	if !agentops.IsCode(err, agent.CodeDiskFull) {
		t.Fatal("the load on a full disk:", err)
	}
	if took := time.Since(start); took > 30*time.Second {
		t.Error("stopped after", took)
	}
	t.Log(err)
	full.Store(false)
	step(agentops.LoadDiscard)
	if got := psql("postgres", "SELECT count(*) FROM pg_database WHERE datname LIKE 'app\\_sd%' OR datname LIKE 'sdload%'"); got != "0" {
		t.Error("a database stayed beside:", got)
	}
	if got := psql("app", "SELECT count(*) FROM t"); got != "1" {
		t.Error("the data in use:", got)
	}
	if got := docker("exec", other, "redis-cli", "ping"); got != "PONG" {
		t.Error("the other program:", got)
	}
}
