//go:build integration

package adopt

// Real Docker (plan 0044, D2): what a container started by "docker run" and by "docker compose"
// reports must read as Docker's defaults, and adopt.plan must change nothing. Everything made
// here is named sd-44d-it- and removed again.

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"io"
	"log/slog"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/agent"
	"github.com/Docker-Hunterpedia/serverdock/internal/agent/dockerapi"
	"github.com/Docker-Hunterpedia/serverdock/internal/agentops"
	"github.com/Docker-Hunterpedia/serverdock/internal/policy"
)

func docker(t *testing.T, args ...string) string {
	t.Helper()
	out, err := exec.Command("docker", args...).CombinedOutput()
	if err != nil {
		t.Fatalf("docker %s: %v\n%s", strings.Join(args, " "), err, out)
	}
	return strings.TrimSpace(string(out))
}

// inProcess calls the agent's handlers as the in-process local agent does.
type inProcess map[string]agent.Handler

func (p inProcess) Call(ctx context.Context, op string, args any, _ func(agent.Line)) (json.RawMessage, error) {
	raw, err := json.Marshal(args)
	if err != nil {
		return nil, err
	}
	out, err := p[op](ctx, raw, nil)
	if err != nil {
		return nil, err
	}
	return json.Marshal(out)
}

func localAgent(t *testing.T) *agentops.Client {
	t.Helper()
	sock := os.Getenv("DOCKER_SOCK")
	if sock == "" {
		sock = "/var/run/docker.sock"
	}
	d := dockerapi.New(sock)
	t.Cleanup(d.Close)
	rules, err := policy.NewBindRules(policy.BindConfig{DockerSocket: sock, DockerRootDir: func() string {
		dir, _ := d.DataRoot(context.Background())
		return dir
	}})
	if err != nil {
		t.Fatal(err)
	}
	ops, err := agentops.Handlers(agentops.Deps{Docker: d, Instance: strings.Repeat("4", 32), CheckCreate: policy.CheckCreateAgent, PanelOps: agentops.PanelOps,
		AllowLoopbackRegistry: true, Log: slog.New(slog.NewTextHandler(io.Discard, nil))})
	if err != nil {
		t.Fatal(err)
	}
	maps.Copy(ops, agentops.AdoptHandlers(agentops.AdoptDeps{Docker: d, Folder: rules.Outside}))
	return agentops.NewClient(inProcess(ops))
}

const marker = "M4rker-value-0042"

// itName starts the name of everything the tests here make: random, so that two runs on one
// Docker do not meet.
var itName = "sd-44d-it-" + strings.ToLower(rand.Text()[:8])

func TestIntegrationAdoptPlan(t *testing.T) {
	image := os.Getenv("SD_TEST_APP_IMAGE")
	if image == "" {
		t.Skip("SD_TEST_APP_IMAGE is not set")
	}
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	files := filepath.Join(dir, "files")
	if err := os.Mkdir(files, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "app.conf"), []byte("a=1\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	project := itName
	compose := filepath.Join(dir, "compose.yaml")
	if err := os.WriteFile(compose, []byte(`services:
  web:
    image: `+image+`
    restart: always
    depends_on: [db]
    environment: {APP_PASSWORD: `+marker+`, DEBUG: "1"}
    command: ["sh", "-c", "sleep 1000; echo `+marker+` $$HOME"]
    healthcheck: {test: ["CMD-SHELL", "true `+marker+`"], interval: 30s}
    ports: ["127.0.0.1:0:8080"]
    volumes: [`+files+`:/files, `+dir+`/app.conf:/etc/app.conf:ro, /anonymous]
  db:
    image: `+image+`
    restart: unless-stopped
    command: ["sleep", "1000"]
    stop_grace_period: 5s
    mem_limit: 64m
    cpus: 0.5
    volumes: [data:/data]
volumes: {data: {}}
`), 0o644); err != nil {
		t.Fatal(err)
	}
	up := func(args ...string) string {
		return docker(t, append([]string{"compose", "-p", project, "-f", compose}, args...)...)
	}
	t.Cleanup(func() { up("down", "-v", "--timeout", "1") })
	up("up", "-d")
	web, db := docker(t, "inspect", "-f", "{{.Id}}", project+"-web-1"), docker(t, "inspect", "-f", "{{.Id}}", project+"-db-1")
	state := func() string {
		return docker(t, "inspect", "-f", "{{.State.Status}} {{.State.StartedAt}} {{.HostConfig.RestartPolicy.Name}}", web, db)
	}
	before := state()

	g := newRig(t, nil)
	ops := localAgent(t)
	g.use(ops, policy.Options{AllowLoopbackRegistry: true})
	out := g.plan(PlanIn{Containers: []string{web}, Project: "adopted"})
	if !out.Ready || len(out.Services) != 2 || out.Services[0].Name != "db" || out.Source != project {
		t.Fatalf("%v\n%s", out.Ready, reasons(out))
	}
	b, _ := json.Marshal(out)
	if strings.Contains(string(b), marker) {
		t.Fatalf("a value is in the plan: %s", b)
	}
	w, d := service(t, out, project+"-web-1"), service(t, out, project+"-db-1")
	if len(w.Mounts) != 3 || len(w.Commands) != 2 || len(w.Ports) != 1 || w.Ports[0].Warning == "" {
		t.Fatalf("%+v", w)
	}
	if d.MemoryMB != 64 || d.CPUsMilli != 500 || d.Mounts[0].NewVolume != "data" || d.Mounts[0].Bytes == nil {
		t.Fatalf("%+v", d)
	}
	for _, s := range out.Services {
		if len(s.Confirm) != 0 || !strings.Contains(s.Pinned, "@sha256:") {
			t.Fatalf("a plain Compose service has nothing to confirm: %+v", s)
		}
	}
	if after := state(); after != before {
		t.Fatalf("adopt.plan changed something: %q, before %q", after, before)
	}
	var audit string
	if err := g.st.R.QueryRow(`SELECT group_concat(target || ' ' || args_json || ' ' || coalesce(error, ''), '|') FROM audit_log`).Scan(&audit); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(audit, marker) {
		t.Fatalf("a value is in the audit log: %s", audit)
	}

	// An image built here has a digest on Docker's containerd store too; no registry gives it.
	build := filepath.Join(dir, "build")
	if err := os.Mkdir(build, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(build, "Dockerfile"), []byte("FROM "+image+"\nLABEL sd.built=here\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	docker(t, "build", "-q", "-t", itName+"-built", build)
	t.Cleanup(func() { docker(t, "rmi", "-f", itName+"-built") })
	docker(t, "run", "-d", "--name", itName+"-local", itName+"-built", "sleep", "1000")
	t.Cleanup(func() { docker(t, "rm", "-f", "-v", itName+"-local") })
	out = g.plan(PlanIn{Containers: []string{docker(t, "inspect", "-f", "{{.Id}}", itName+"-local")}, Project: "built", Names: nil})
	if out.Ready || !strings.Contains(reasons(out), "Its registry did not give this image") {
		t.Fatalf("%s", reasons(out))
	}
}

// The agent's read alone, without a registry, so it also runs against another daemon
// (DOCKER_HOST and DOCKER_SOCK): a plain container reads as Docker's defaults on every version.
func TestIntegrationAdoptRead(t *testing.T) {
	image := os.Getenv("SD_TEST_APP_IMAGE")
	if image == "" {
		t.Skip("SD_TEST_APP_IMAGE is not set")
	}
	run := func(name string, args ...string) agentops.AdoptRef {
		docker(t, append(append([]string{"run", "-d", "--name", name}, args...), image, "sleep", "1000")...)
		t.Cleanup(func() { docker(t, "rm", "-f", "-v", name) })
		created, err := time.Parse(time.RFC3339Nano, docker(t, "inspect", "-f", "{{.Created}}", name))
		if err != nil {
			t.Fatal(err)
		}
		return agentops.AdoptRef{ID: docker(t, "inspect", "-f", "{{.Id}}", name), Created: created.Unix()}
	}
	plain := run(itName + "-plain")
	odd := run(itName+"-odd", "--read-only", "--cap-drop", "ALL", "--security-opt", "no-new-privileges", "--hostname", "box", "--log-opt", "max-size=1m")
	bad := run(itName+"-bad", "--privileged", "--pid", "host", "--tmpfs", "/run", "--add-host", "x:127.0.0.1", "--ulimit", "nofile=100", "--network", "none",
		"--security-opt", "systempaths=unconfined", "-v", "/etc:/host-etc:ro", "-v", "/var/run/docker.sock:/var/run/docker.sock")
	got, err := localAgent(t).AdoptRead(context.Background(), []agentops.AdoptRef{plain, odd, bad})
	if err != nil {
		t.Fatal(err)
	}
	p, o, b := got.Containers[0], got.Containers[1], got.Containers[2]
	if len(p.Refused) != 0 || len(p.Drops) != 0 || len(p.Mounts) != 0 || p.Restart != "no" {
		t.Errorf("a plain container: refused %v drops %v", p.Refused, p.Drops)
	}
	var drops []string
	for _, d := range o.Drops {
		drops = append(drops, d.Key)
	}
	if len(o.Refused) != 0 || !o.NoNewPrivs || strings.Join(drops, " ") != "hostname cap_drop log_options read_only" {
		t.Errorf("refused %v drops %v", o.Refused, drops)
	}
	var fields []string
	for _, f := range b.Refused {
		fields = append(fields, f.Field)
	}
	for _, want := range []string{"Privileged", "PidMode", "Tmpfs", "ExtraHosts", "Ulimits", "NetworkMode", "MaskedPaths"} {
		if !strings.Contains(strings.Join(fields, " "), want) {
			t.Errorf("%s is not refused: %v", want, fields)
		}
	}
	for _, m := range b.Mounts {
		if m.Refused == "" {
			t.Errorf("%s of %s is not refused", m.Target, m.Source)
		}
	}
}
