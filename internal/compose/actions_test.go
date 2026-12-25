package compose

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/actions"
	"github.com/Docker-Hunterpedia/serverdock/internal/agent/dockerapi"
	"github.com/Docker-Hunterpedia/serverdock/internal/agentops"
	"github.com/Docker-Hunterpedia/serverdock/internal/audit"
	"github.com/Docker-Hunterpedia/serverdock/internal/deploy"
	"github.com/Docker-Hunterpedia/serverdock/internal/jobs"
	"github.com/Docker-Hunterpedia/serverdock/internal/secretbox"
	"github.com/Docker-Hunterpedia/serverdock/internal/store"
)

type nopProxy struct{}

func (nopProxy) ProxyApply(context.Context, []agentops.Route, bool) (agentops.ApplyResult, error) {
	return agentops.ApplyResult{}, nil
}

type hostFacts struct{}

func (hostFacts) Facts(context.Context) (dockerapi.HostFacts, error) {
	return dockerapi.HostFacts{Version: "29.9.3", MemTotal: 4 << 30, NCPU: 4}, nil
}

type rig struct {
	box  *secretbox.Box
	t    *testing.T
	st   *store.Store
	reg  *actions.Registry
	deps Deps
}

func newRig(t *testing.T) *rig {
	t.Helper()
	st, err := store.Open(context.Background(), t.TempDir())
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
	box, err := secretbox.New(bytes.Repeat([]byte{9}, 32))
	if err != nil {
		t.Fatal(err)
	}
	sched, err := jobs.NewScheduler(jobs.Config{Store: jobs.NewStore(st, nil), Run: func(context.Context, jobs.Job) error { return nil }})
	if err != nil {
		t.Fatal(err)
	}
	deploy.RegisterServiceActions(reg, deploy.ServiceDeps{DB: st, Routes: deploy.NewRoutes(st, nopProxy{}, log), Box: box, Jobs: sched, Host: hostFacts{}, ReservedPorts: []int{8443}, Log: log})
	deploy.RegisterEnvActions(reg, deploy.EnvDeps{DB: st, Box: box, Log: log})
	d := Deps{Registry: reg, DB: st, Box: box}
	Register(reg, d)
	return &rig{box: box, t: t, st: st, reg: reg, deps: d}
}

var admin = func() actions.Actor {
	return actions.UserActor("1", actions.RoleAdmin, actions.ScopeAdmin, time.Now().Add(time.Hour))
}

func (g *rig) call(a actions.Actor, name string, in any) (any, error) {
	g.t.Helper()
	raw, _ := json.Marshal(in)
	res, err := g.reg.Invoke(context.Background(), a, name, raw, actions.Options{})
	return res.Out, err
}

const stackFile = `
services:
  cache:
    image: redis:7.4.5-alpine
    environment: {PW: "${PW}"}
    command: [redis-server, --requirepass, "$$(PW)"]
    volumes: [cachedata:/data]
  web:
    image: ghcr.io/acme/web:1.0
    ports: ["8090:8080"]
    depends_on: [cache]
    deploy: {resources: {limits: {memory: 128m}}}
volumes:
  cachedata:
`

var pw = map[string]any{"name": "PW", "value": "sentinel-pw-0123456789", "secret": true}

func TestComposeCheckListsProblemsAndPlan(t *testing.T) {
	g := newRig(t)
	out, err := g.call(admin(), "compose.check", map[string]any{"project": "shop", "file": "services:\n  a:\n    image: nginx:1\n    privileged: true\n"})
	if err != nil {
		t.Fatal(err)
	}
	co := out.(CheckOut)
	if co.OK || len(co.Problems) != 1 || co.Problems[0].Path != "services.a.privileged" {
		t.Fatalf("%+v", co)
	}
	out, err = g.call(admin(), "compose.check", map[string]any{"project": "shop", "file": stackFile, "variables": []any{pw}})
	if err != nil {
		t.Fatal(err)
	}
	co = out.(CheckOut)
	if !co.OK || len(co.Services) != 2 || co.Services[0].Service != "shop/cache" || co.Services[0].Env[0] != "PW (secret)" {
		t.Fatalf("%+v", co)
	}
}

func TestComposeDeployCreatesThenUpdates(t *testing.T) {
	g := newRig(t)
	in := map[string]any{"project": "shop", "file": stackFile, "variables": []any{pw}, "deploy": true}
	out, err := g.call(admin(), "compose.deploy", in)
	if err != nil {
		t.Fatal(err)
	}
	do := out.(DeployOut)
	if len(do.Services) != 2 || !do.Services[0].Created || do.Services[0].Job == 0 || do.Services[1].Job == 0 {
		t.Fatalf("%+v", do)
	}
	got, err := g.call(admin(), "services.get", map[string]any{"service": "shop/cache"})
	if err != nil {
		t.Fatal(err)
	}
	so := got.(deploy.ServiceOut)
	if strings.Join(so.Command, " ") != "redis-server --requirepass $(PW)" || len(so.Volumes) != 1 || so.EffectiveStrategy != "stop_first" {
		t.Fatalf("%+v", so)
	}
	web, _ := g.call(admin(), "services.get", map[string]any{"service": "shop/web"})
	if w := web.(deploy.ServiceOut); w.MemoryMB != 128 || w.PublicPort == nil || *w.PublicPort != 8090 {
		t.Fatalf("%+v", w)
	}
	// Applying the same file again updates in place (env_set, set_command, ...), and a
	// service that left the file is kept.
	in["file"] = strings.Replace(stackFile, "128m", "256m", 1) + "  # same\n"
	in["deploy"] = false
	// The second apply needs what compose.check saw.
	chk, err := g.call(admin(), "compose.check", in)
	if err != nil {
		t.Fatal(err)
	}
	in["digest"] = chk.(CheckOut).Digest
	out, err = g.call(admin(), "compose.deploy", in)
	if err != nil {
		t.Fatal(err)
	}
	do = out.(DeployOut)
	if do.Services[0].Created || !contains(do.Services[1].Changes, "services.set_resources") {
		t.Fatalf("%+v", do)
	}
	// The secret value is in no audit row, and the file is recorded by hash only.
	var args string
	if err := g.st.R.QueryRow(`SELECT group_concat(args_json, '|') FROM audit_log`).Scan(&args); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(args, "sentinel-pw") || strings.Contains(args, "requirepass") && strings.Contains(args, "sentinel") {
		t.Fatal("a secret reached the audit log")
	}
	if !strings.Contains(args, "file_sha256") {
		t.Fatal("the file hash is not recorded")
	}
}

func TestComposeDeployPolicy(t *testing.T) {
	g := newRig(t)
	in := map[string]any{"project": "shop", "file": stackFile, "variables": []any{pw}}
	// Tokens are denied (it sets storage), and a user needs fresh two-factor.
	if _, err := g.call(actions.TokenActor("t", actions.RoleAdmin, actions.ScopeAdmin), "compose.deploy", in); !errors.Is(err, actions.ErrDenied) {
		t.Fatalf("token: %v", err)
	}
	stale := actions.UserActor("1", actions.RoleAdmin, actions.ScopeAdmin, time.Now().Add(-time.Minute))
	if _, err := g.call(stale, "compose.deploy", in); !errors.Is(err, actions.ErrDenied) {
		t.Fatalf("stale 2FA: %v", err)
	}
	// A refused file changes nothing.
	in["file"] = "services:\n  a:\n    image: nginx:1\n    network_mode: host\n"
	if _, err := g.call(admin(), "compose.deploy", in); !errors.Is(err, actions.ErrInvalidInput) {
		t.Fatalf("%v", err)
	}
	var n int
	g.st.R.QueryRow(`SELECT count(*) FROM services`).Scan(&n)
	if n != 0 {
		t.Fatalf("%d services", n)
	}
}

func contains(list []string, s string) bool {
	for _, v := range list {
		if v == s {
			return true
		}
	}
	return false
}
