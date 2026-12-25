package compose

import (
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/Docker-Hunterpedia/serverdock/internal/actions"
	"github.com/Docker-Hunterpedia/serverdock/internal/policy"
)

const runFile = `
services:
  app:
    image: nginx:1.27
    ports: ["8081:80", "8443:443", "22:22", "53:53/udp", "127.0.0.1:9000:9000"]
    entrypoint: [nginx, -g, "$$(FLAGS)"]
    user: "101:101"
    working_dir: /srv
    init: true
    shm_size: 64mb
    environment: {FLAGS: "daemon off;"}
    healthcheck: {test: [CMD, curl, "$$(FLAGS)"], interval: 1m, timeout: 30s, retries: 2}
    deploy: {replicas: 3}
`

func TestNewKeysReachTheService(t *testing.T) {
	g := newRig(t)
	chk := g.check(stack(runFile))
	var ports []string
	for _, p := range chk.Ports {
		ports = append(ports, strings.Join([]string{p.Protocol, p.HostIP, itoa(p.Published), itoa(p.ContainerPort), itoa(p.Free)}, " "))
	}
	want := []string{"tcp  8443 443 ", "tcp  22 22 8022", "udp  53 53 8053", "tcp 127.0.0.1 9000 9000 "}
	if !slices.Equal(ports, want) {
		t.Fatalf("suggestions %q", ports)
	}
	if got := chk.Services[0].Published; !slices.Equal(got, []int{80, 443, 22}) {
		t.Fatal(got)
	}
	g.must("compose.deploy", stack(runFile))
	so := g.get("shop/app")
	if so.ContainerPort == nil || *so.ContainerPort != 80 || so.PublicPort == nil || *so.PublicPort != 8081 {
		t.Fatalf("web port %v %v", so.ContainerPort, so.PublicPort)
	}
	r := so.Run
	if r == nil || !slices.Equal(r.Entrypoint, []string{"nginx", "-g", "$(FLAGS)"}) || r.User != "101:101" || r.WorkingDir != "/srv" || !r.Init || r.ShmMB != 64 ||
		r.Healthcheck == nil || r.Healthcheck.IntervalS != 60 || r.Healthcheck.Retries != 2 {
		t.Fatalf("run %+v", r)
	}
	// How long a deploy waits follows from the check at the gate (deploy's tests): the file
	// writes the kind only.
	if so.Health.Kind != "container" || so.Health.TimeoutS != 60 || so.Replicas != 3 {
		t.Fatalf("health %+v replicas %d", so.Health, so.Replicas)
	}
	equal(t, changes(g.check(stack(runFile))))
	if _, err := g.apply(stack(strings.Replace(runFile, "interval: 1m", "interval: 2m", 1)), UseFile); err != nil {
		t.Fatal(err)
	}
	if got := g.get("shop/app").Run.Healthcheck.IntervalS; got != 120 {
		t.Fatal("interval", got)
	}
	// Leaving the keys out takes them back.
	bare := stack("services:\n  app:\n    image: nginx:1.27\n    ports: [\"8081:80\"]\n    environment: {FLAGS: \"daemon off;\"}\n")
	if _, err := g.apply(bare, UseFile); err != nil {
		t.Fatal(err)
	}
	so = g.get("shop/app")
	if so.Run != nil || so.Health.Kind != "tcp" || so.Replicas > 1 {
		t.Fatalf("%+v %+v %d", so.Run, so.Health, so.Replicas)
	}
}

func TestWebPortIsChosenAndRemembered(t *testing.T) {
	g := newRig(t)
	in := stack("services:\n  app:\n    image: nginx:1.27\n    ports: [\"8081:80\", \"9443:443\"]\n")
	in["web_ports"] = []WebPort{{Service: "app", ContainerPort: 443}}
	g.must("compose.deploy", in)
	if so := g.get("shop/app"); *so.ContainerPort != 443 || *so.PublicPort != 9443 {
		t.Fatal(*so.ContainerPort)
	}
	delete(in, "web_ports")
	equal(t, changes(g.check(in)))
	for name, w := range map[string]WebPort{"no such port": {"app", 9}, "no such service": {"nope", 80}} {
		in["web_ports"] = []WebPort{w}
		if _, err := g.call(admin(), "compose.check", in); !errors.Is(err, actions.ErrInvalidInput) {
			t.Error(name, err)
		}
	}
}

// A file never raises the copies of an app that exists.
func TestCopiesAreNeverRaisedByAFile(t *testing.T) {
	g := newRig(t)
	const file = "services:\n  app:\n    image: nginx:1.27\n    deploy: {replicas: 2}\n"
	g.must("compose.deploy", stack(file))
	more := stack(strings.Replace(file, "replicas: 2", "replicas: 4", 1))
	chk := g.check(more)
	equal(t, changes(chk), "app replicas keep")
	if !strings.Contains(chk.Services[0].Changes[0].Note, "never raises") {
		t.Fatalf("%+v", chk.Services[0].Changes[0])
	}
	g.must("compose.deploy", more)
	if got := g.get("shop/app").Replicas; got != 2 {
		t.Fatal(got)
	}
}

func TestSecretsStayOutOfTheCommandLines(t *testing.T) {
	for _, key := range []string{`entrypoint: [x, "${S}"]`, `healthcheck: {test: [CMD, x, "${S}"]}`, `healthcheck: {test: "curl ${S}"}`, `user: "${S}"`, `working_dir: "/${S}"`} {
		_, err := load(t, "services:\n  app:\n    image: nginx:1\n    "+key+"\n", Var{Name: "S", Value: "sentinel-value-123", Secret: true})
		var refusal *Error
		if !errors.As(err, &refusal) || strings.Contains(err.Error(), "sentinel") {
			t.Error(key, err)
		}
	}
}

func TestHealthCheckThatCannotBeWaitedFor(t *testing.T) {
	for check, set := range map[string]bool{"interval: 9m, timeout: 55s": true, "interval: 9m, timeout: 56s": false} {
		st := mustLoad(t, "services:\n  app:\n    image: nginx:1\n    healthcheck: {test: [CMD, x], "+check+"}\n")
		if got := st.Services[0].Healthcheck != nil; got != set {
			t.Error(check, got)
		}
		if !set && (len(st.Notes) != 1 || !strings.Contains(st.Notes[0].Text, "at most 600s")) {
			t.Error(check, st.Notes)
		}
		if h := st.Services[0].Healthcheck; h != nil && h.WaitS() != policy.MaxHealthTimeoutS {
			t.Error(check, h.WaitS())
		}
	}
}

const chain = `
services:
  db:
    image: postgres:17.6-alpine
  web:
    image: nginx:1.27
    depends_on: [db]
  worker:
    image: nginx:1.27
    depends_on: [web]
  other:
    image: nginx:1.27
`

// waits lists what each queued deploy waits for, as "follower<predecessor".
func (g *rig) waits() []string {
	g.t.Helper()
	rows, err := g.st.R.Query(`SELECT a.name || '<' || b.name FROM job_waits w
		JOIN jobs j ON j.id = w.job_id JOIN jobs p ON p.id = w.after_job_id
		JOIN services a ON j.lock_key = 'service:' || a.id JOIN services b ON p.lock_key = 'service:' || b.id
		WHERE j.state = 'queued' ORDER BY 1`)
	if err != nil {
		g.t.Fatal(err)
	}
	defer rows.Close()
	out := []string{}
	for rows.Next() {
		var s string
		if err := rows.Scan(&s); err != nil {
			g.t.Fatal(err)
		}
		out = append(out, s)
	}
	return out
}

func TestDeploysWaitForWhatTheyDependOn(t *testing.T) {
	g := newRig(t)
	in := stack(chain)
	in["deploy"] = true
	out := g.must("compose.deploy", in).(DeployOut)
	for _, s := range out.Services {
		if s.Job == 0 {
			t.Fatal(out.Services)
		}
	}
	equal(t, g.waits(), "web<db", "worker<web")
}

// A dependency whose deploy failed: its followers are not queued and say why, the rest is.
func TestNotStartedAfterAFailedDependency(t *testing.T) {
	g := newRig(t)
	g.must("compose.deploy", stack(chain))
	g.sql(`CREATE TRIGGER fail_db AFTER INSERT ON jobs WHEN NEW.lock_key = (SELECT 'service:' || id FROM services WHERE name = 'db')
		BEGIN UPDATE jobs SET state = 'failed' WHERE id = NEW.id; END`)
	in := stack(chain)
	in["deploy"] = true
	out := g.must("compose.deploy", in).(DeployOut)
	got := map[string]string{}
	for _, s := range out.Services {
		if s.Job == 0 {
			got[s.Service] = s.Note
		}
	}
	if len(got) != 2 || got["shop/web"] != "not started: shop/db did not succeed" || got["shop/worker"] != "not started: shop/web did not succeed" {
		t.Fatal(got)
	}
	if !strings.Contains(out.Notice, "Not every service") {
		t.Fatal(out.Notice)
	}
}

// A changed file turns a dependency round while the first deploys still wait: the newer file
// wins and nothing waits for itself.
func TestTurnedRoundDependencyHasNoCircle(t *testing.T) {
	g := newRig(t)
	in := stack("services:\n  web:\n    image: nginx:1.27\n    depends_on: [db]\n  db:\n    image: nginx:1.27\n")
	in["deploy"] = true
	g.must("compose.deploy", in)
	equal(t, g.waits(), "web<db")
	next := stack("services:\n  web:\n    image: nginx:1.27\n  db:\n    image: nginx:1.27\n    depends_on: [web]\n")
	next["deploy"] = true
	g.must("compose.deploy", next)
	equal(t, g.waits(), "db<web")
}

// A check chosen on the service page that no deploy could wait for is not in the way of the
// file's own check.
func TestFileCheckReplacesAStoredOneThatCannotBeWaitedFor(t *testing.T) {
	g := newRig(t)
	const file = "services:\n  app:\n    image: nginx:1.27\n"
	g.must("compose.deploy", stack(file))
	g.must("services.set_run_options", map[string]any{"service": "shop/app", "run": map[string]any{"healthcheck": map[string]any{"command": []string{"x"}, "interval_s": 3600}}})
	g.sql(`UPDATE compose_stacks SET applied = NULL`)
	if _, err := g.apply(stack(file+"    healthcheck: {test: [CMD, x]}\n"), UseFile); err != nil {
		t.Fatal(err)
	}
	if so := g.get("shop/app"); so.Health.Kind != "container" || so.Run.Healthcheck.IntervalS != 30 {
		t.Fatalf("%+v %+v", so.Health, so.Run)
	}
}
