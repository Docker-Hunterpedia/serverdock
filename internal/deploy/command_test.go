package deploy

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/actions"
	"github.com/Docker-Hunterpedia/serverdock/internal/policy"
)

// The stored command is expanded from the service's own variables at create, the
// body carries the expanded argv, and both policy checks accept it.
func TestBuildCreateExpandsTheCommand(t *testing.T) {
	in := m3bInput()
	in.Env = append(in.Env, policy.EnvVar{Name: "REDIS_PASSWORD", Value: "s3cr3t-sentinel-value", Secret: true})
	in.Command = []string{"redis-server", "--requirepass", "$(REDIS_PASSWORD)", "--note", "$$(literal)"}
	a, err := BuildCreate(in)
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"redis-server", "--requirepass", "s3cr3t-sentinel-value", "--note", "$(literal)"}
	if strings.Join(a.Spec.Cmd, "|") != strings.Join(want, "|") {
		t.Fatalf("Cmd %q", a.Spec.Cmd)
	}
	if err := agentView(t, a, expFor(in)); err != nil {
		t.Fatalf("agent refused: %v", err)
	}
}

// A reference to a variable the service does not have fails the check stage, and the
// error names the variable but no value.
func TestBuildCreateRefusesAnUnknownCommandReference(t *testing.T) {
	in := m3bInput()
	in.Command = []string{"app", "--key=$(MISSING)"}
	_, err := BuildCreate(in)
	if err == nil || !strings.Contains(err.Error(), "MISSING") {
		t.Fatalf("err %v", err)
	}
	for _, v := range in.Env {
		if strings.Contains(err.Error(), v.Value) {
			t.Fatal("a value leaked into the error")
		}
	}
}

// A create body whose Cmd differs from what the control plane built is refused, and
// so is a body that drops it.
func TestCreatePolicyChecksTheCommandExactly(t *testing.T) {
	in := m3bInput()
	in.Command = []string{"app", "serve"}
	a, err := BuildCreate(in)
	if err != nil {
		t.Fatal(err)
	}
	exp := expFor(in)
	exp.Exact = exactFor(t, in)
	for name, mutate := range map[string]func(*[]string){
		"changed": func(c *[]string) { (*c)[1] = "shell" },
		"dropped": func(c *[]string) { *c = nil },
		"added":   func(c *[]string) { *c = append(*c, "--extra") },
	} {
		spec := a.Spec
		cmd := append([]string(nil), spec.Cmd...)
		mutate(&cmd)
		spec.Cmd = cmd
		body, err := spec.Marshal()
		if err != nil {
			t.Fatal(err)
		}
		if err := policy.CheckCreateControlPlane(body, exp); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

// exactFor rebuilds what BuildCreate expects, for a test that changes the body.
func exactFor(t *testing.T, in CreateInput) *policy.ExactCreate {
	t.Helper()
	a, err := BuildCreate(in)
	if err != nil {
		t.Fatal(err)
	}
	var probe struct{ Env, Cmd []string }
	body, _ := a.Spec.Marshal()
	if err := json.Unmarshal(body, &probe); err != nil {
		t.Fatal(err)
	}
	return &policy.ExactCreate{Env: probe.Env, Cmd: probe.Cmd, Mounts: in.Mounts, MemoryMB: in.MemoryMB, CPUsMilli: in.CPUsMilli,
		NoNewPrivileges: in.NoNewPrivileges, ProjectNetwork: policy.ProjectNetworkName(in.Instance, in.ProjectID), Alias: in.ServiceName}
}

// A snapshot carries the stored command and validates it.
func TestSnapshotValidatesTheCommand(t *testing.T) {
	s := Snapshot{V: SnapshotVersion, ImageRef: "nginx:1", Health: SnapHealth{Kind: "running", TimeoutS: 60, Passes: 3}, Strategy: "stop_first", DrainS: 10, StopGraceS: 10,
		Command: []string{"a", "$(BAD-NAME)"}}
	if err := s.Validate(); err == nil {
		t.Fatal("a bad reference was accepted")
	}
	s.Command = []string{"redis-server", "--requirepass", "$(REDIS_PASSWORD)"}
	if err := s.Validate(); err != nil {
		t.Fatal(err)
	}
}

// services.set_command is saved on the service, shows as a pending change against the
// live deploy, and is frozen into the next deploy's snapshot.
func TestSetCommandIsFrozenAtEnqueue(t *testing.T) {
	c := newCfgRig(t)
	c.fixture(1, snapWith(nil), true)
	if _, err := c.invoke(adminTok, "services.set_command", m{"service": "p/web", "command": []string{"app", "--port", "8080"}}); err != nil {
		t.Fatal(err)
	}
	got := c.getService()
	if strings.Join(got.Command, " ") != "app --port 8080" || !slicesContain(got.PendingChanges, "command") {
		t.Fatalf("command %q pending %q", got.Command, got.PendingChanges)
	}
	out := c.deployVia(rigWrite)
	s, _, _ := c.snapOf(c.deployID(out.Job))
	if strings.Join(s.Command, " ") != "app --port 8080" {
		t.Fatalf("snapshot command %q", s.Command)
	}
	// An empty list goes back to the image's own command.
	if _, err := c.invoke(adminTok, "services.set_command", m{"service": "p/web", "command": []string{}}); err != nil {
		t.Fatal(err)
	}
	if got := c.getService(); got.Command != nil {
		t.Fatalf("command %q", got.Command)
	}
	// A write token cannot change what a service runs.
	if _, err := c.invoke(rigWrite, "services.set_command", m{"service": "p/web", "command": []string{"sh"}}); err == nil {
		t.Fatal("a write token set the command")
	}
}

func slicesContain(list []string, s string) bool {
	for _, v := range list {
		if v == s {
			return true
		}
	}
	return false
}

// The command decides what runs beside a bind mount as much as the image does
// ("cat /host/file"), so changing it needs a person with fresh two-factor and no token.
func TestSetCommandGoesThroughTheBindGate(t *testing.T) {
	g := newVolRig(t)
	open(t, g.r)
	g.create("shop", "api", nil)
	if _, err := g.set("shop/api", bind("/srv/bind/a", "/a", true)); err != nil {
		t.Fatal(err)
	}
	set := func(a actions.Actor, argv ...string) error {
		_, err := callAs[ServiceChangeOut](g.svcRig, a, "services.set_command", m{"service": "shop/api", "command": append([]string{}, argv...)})
		return err
	}
	if err := set(adminActor(), "serve"); err != nil {
		t.Fatalf("with fresh two-factor: %v", err)
	}
	stale := actions.UserActor("1", actions.RoleAdmin, actions.ScopeAdmin, g.clk.Now().Add(-time.Minute))
	for _, argv := range [][]string{{"cat", "/a/key"}, {}} {
		for who, a := range map[string]actions.Actor{"admin token": adminTok, "mcp": actions.MCPActor("1", actions.RoleAdmin), "stale session": stale} {
			err := set(a, argv...)
			var de *actions.DeniedError
			if !errors.As(err, &de) || (de.Code == "mfa_required") != (who == "stale session") {
				t.Errorf("%q as %s: %v", argv, who, err)
			}
		}
	}
	if got := g.get("shop/api"); strings.Join(got.Command, " ") != "serve" {
		t.Errorf("a refused call changed the command to %q", got.Command)
	}
	// A Compose file applied again sends every command, changed or not.
	if err := set(adminTok, "serve"); err != nil {
		t.Errorf("the same command again: %v", err)
	}
	if _, err := g.set("shop/api"); err != nil {
		t.Fatal(err)
	}
	if err := set(adminTok, "other"); err != nil {
		t.Errorf("after the bind was detached: %v", err)
	}
}
