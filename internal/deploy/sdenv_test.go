package deploy

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/actions"
	"github.com/Docker-Hunterpedia/serverdock/internal/agent"
	"github.com/Docker-Hunterpedia/serverdock/internal/jobs"
	"github.com/Docker-Hunterpedia/serverdock/internal/policy"
)

// Plan 0039, B2: SD_ENV is the environment's name, and an agent that would refuse it is not asked.

func asStaging(t *testing.T, g *rrig, project int64) {
	t.Helper()
	mustExec(t, g.st, `UPDATE projects SET environment = 'staging', environment_of = 'shop' WHERE id = ?`, project)
}

func TestSDEnvInACreatedContainer(t *testing.T) {
	in := goodInput()
	in.Environment = "staging"
	a, err := BuildCreate(in)
	if err != nil {
		t.Fatal(err)
	}
	task, err := BuildTask(in, 9, []string{"x"})
	if err != nil {
		t.Fatal(err)
	}
	for _, env := range [][]string{a.Spec.Env, task.Spec.Env} {
		if !slices.Contains(env, "SD_ENV=staging") || slices.Contains(env, "SD_ENV=production") {
			t.Errorf("%q", env)
		}
	}
}

// The reserve for the context variables did not grow, so a set at the very limit that does not fit
// with a longer name is refused when the container is built, with the reason.
func TestASetAtTheLimitIsRefusedWithALongerName(t *testing.T) {
	in := m3bInput()
	in.FQDN, in.Commit, in.DeployID = strings.Repeat("a", 253), strings.Repeat("f", 64), policy.MaxObjectID
	v := policy.EnvVar{Name: "BIG", Value: strings.Repeat("a", 24000)}
	for policy.ValidateEnvSet([]policy.EnvVar{{Name: "BIG", Value: v.Value + "a"}}) == nil {
		v.Value += "a"
	}
	in.Env = []policy.EnvVar{v}
	if _, err := BuildCreate(in); err != nil {
		t.Fatalf("production: %v", err)
	}
	in.Environment = strings.Repeat("s", policy.MaxEnvironmentName)
	if _, err := BuildCreate(in); err == nil || !strings.Contains(err.Error(), "limit") {
		t.Errorf("%v", err)
	}
}

func TestADeployUsesTheProjectsEnvironment(t *testing.T) {
	g := newRRig(t)
	asStaging(t, g, 1)
	g.start(false)
	d, job := g.deploy(g.svc)
	if s := g.wait(job); s != jobs.StateSucceeded {
		t.Fatalf("job %s (%+v)", s, g.row(d))
	}
	g.ops.mu.Lock()
	defer g.ops.mu.Unlock()
	if len(g.ops.cs) != 1 {
		t.Fatalf("%d containers", len(g.ops.cs))
	}
	for _, c := range g.ops.cs {
		if !slices.Contains(c.env, "SD_ENV=staging") {
			t.Errorf("%q", c.env)
		}
	}
}

// The lease of this rig lists no capability: an old agent. Production deploys, staging is refused
// before anything is pulled.
func TestADeployOfAnEnvironmentOnAnOldAgent(t *testing.T) {
	g, fs := remoteRig(t)
	fs.liveOn(g, g.svc, 1, "10.250.0.2")
	g.start(false)
	d, job := g.deploy(g.svc)
	if s := g.wait(job); s != jobs.StateSucceeded {
		t.Fatalf("production: %s (%+v)", s, g.row(d))
	}
	before := len(fs.ops.names())
	asStaging(t, g, 1)
	d, job = g.deploy(g.svc, func(s *Snapshot) { s.Strategy = "stop_first" })
	if s := g.wait(job); s != jobs.StateFailed {
		t.Fatalf("staging: %s", s)
	}
	var code, reason string
	g.st.R.QueryRow(`SELECT reason_code, reason FROM deploys WHERE id = ?`, d).Scan(&code, &reason)
	if code != CodeAgentTooOld || !strings.Contains(reason, "web1") {
		t.Errorf("%s: %s", code, reason)
	}
	for _, c := range fs.ops.names()[before:] {
		if op, _, _ := strings.Cut(c, ":"); op == "pull" || op == "stop" || op == "create" {
			t.Errorf("the agent was asked to %s", c)
		}
	}
}

func TestAScheduledJobOfAnEnvironment(t *testing.T) {
	r := newCronRig(t)
	spec, _, _, err := r.c.spec(context.Background(), cronJob{service: r.svc})
	if err != nil || spec.In.Environment != policy.EnvProduction {
		t.Fatalf("%q %v", spec.In.Environment, err)
	}
	asStaging(t, r.rrig, 1)
	if spec, _, _, err = r.c.spec(context.Background(), cronJob{service: r.svc}); err != nil || spec.In.Environment != "staging" {
		t.Errorf("%q %v", spec.In.Environment, err)
	}
}

func TestAScheduledJobOfAnEnvironmentOnAnOldAgent(t *testing.T) {
	g := newSyncRig(t)
	far := &fakeTasks{}
	g.box.extra = far.handlers()
	g.box.caps = []string{agent.CapDeploy, agent.CapProxy, agent.CapTasks}
	g.start(t, "web1")
	c := NewCron(CronConfig{Runner: NewRunner(RunnerConfig{DB: g.DB, Jobs: jobs.NewStore(g.DB, nil), Inv: &actions.SystemInvoker{}, Refresh: &fakeRefresh{},
		Locks: &ServiceLocks{}, Ops: newFakeOps(), Servers: g.ss, Instance: instance}), Resolver: g.res})
	spec := taskSpec{Kind: TaskCron, Command: []string{"x"}, Timeout: time.Minute, In: CreateInput{Environment: "staging"}}
	_, end := c.startOn(context.Background(), RemoteServer("web1"), 1, &spec)
	if end == nil || end.State != TaskFailed || !strings.Contains(end.Reason, "too old") || !strings.Contains(end.Reason, "web1") || far.startedN() != 0 {
		t.Errorf("%+v, %d started", end, far.startedN())
	}
}

// capsGate is a server whose agent has these capabilities and no others.
type capsGate []string

func (g capsGate) Check(_ context.Context, _ Server, caps ...string) error {
	for _, c := range caps {
		if !slices.Contains(g, c) {
			return ErrAgentTooOld
		}
	}
	return nil
}

func TestCommandsOfAnEnvironmentOnAnOldAgent(t *testing.T) {
	st := openStore(t)
	mustExec(t, st, `INSERT INTO servers(name, state, cert_serial, cert_sha256, cert_not_after, enrolled_at, created_at, updated_at) VALUES ('web1', 'enrolled', '01', '01', 'x', 'x', 'x', 'x')`)
	mustExec(t, st, `INSERT INTO projects(id, name, server_name, created_at) VALUES (1, 'shop-staging', 'web1', 'x')`)
	svc := addServiceTo(t, st, 1, "web")
	d := &svcDeps{ServiceDeps: ServiceDeps{DB: st, Gate: capsGate{agent.CapDeploy, agent.CapTasks}}}
	if err := d.tasksGate(context.Background(), svc); err != nil {
		t.Errorf("production: %v", err)
	}
	mustExec(t, st, `UPDATE projects SET environment = 'staging', environment_of = 'shop' WHERE id = 1`)
	var ue *actions.UserError
	if err := d.tasksGate(context.Background(), svc); !errors.As(err, &ue) || ue.Code != "server_agent_old" {
		t.Errorf("staging: %v", err)
	}
	d.Gate = capsGate{agent.CapDeploy, agent.CapTasks, agent.CapEnvironments}
	if err := d.tasksGate(context.Background(), svc); err != nil {
		t.Errorf("a new agent: %v", err)
	}
}
