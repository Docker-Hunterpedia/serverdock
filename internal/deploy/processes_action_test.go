package deploy

import (
	"errors"
	"strings"
	"testing"

	"github.com/Docker-Hunterpedia/serverdock/internal/actions"
)

func worker(replicas, memoryMB int) m {
	p := m{"name": "worker", "command": []string{"run", "jobs"}, "replicas": replicas, "health": m{"kind": "running", "timeout_s": 60, "passes": 3}}
	if memoryMB > 0 {
		p["memory_mb"] = memoryMB
	}
	return p
}

func (c *cfgRig) setProcesses(in m) (ServiceChangeOut, error) {
	c.t.Helper()
	out, err := c.invoke(adminTok, "services.set_processes", in)
	if err != nil {
		return ServiceChangeOut{}, err
	}
	return out.(ServiceChangeOut), nil
}

func TestSetProcessesKeepsWhatIsLeftOut(t *testing.T) {
	c := newCfgRig(t)
	out, err := c.setProcesses(m{"service": "p/web", "processes": []m{worker(1, 0)}})
	if err != nil || !strings.HasPrefix(out.Notice, "Saved. Redeploy to use it.") {
		t.Fatalf("%q %v", out.Notice, err)
	}
	if _, err := c.setProcesses(m{"service": "p/web", "replicas": 3}); err != nil {
		t.Fatal(err)
	}
	s := c.getService()
	if s.Replicas != 3 || len(s.Processes) != 1 || s.Processes[0].Name != "worker" {
		t.Fatalf("scaling web changed the worker: %d %+v", s.Replicas, s.Processes)
	}
	if _, err := c.setProcesses(m{"service": "p/web", "processes": []m{}}); err != nil {
		t.Fatal(err)
	}
	if s = c.getService(); s.Replicas != 3 || len(s.Processes) != 0 {
		t.Fatalf("%d %+v", s.Replicas, s.Processes)
	}
}

func TestSetProcessesRefusals(t *testing.T) {
	c := newCfgRig(t) // the host: 2 GiB, 4 CPUs
	big := worker(1, 4096)
	health := worker(1, 0)
	health["health"] = m{"kind": "container", "timeout_s": 60, "passes": 3}
	eleven := worker(11, 0)
	for name, tc := range map[string]struct {
		in   m
		want string
	}{
		"nothing to set":        {m{"service": "p/web"}, "send replicas"},
		"no copies":             {m{"service": "p/web", "replicas": 0}, "copies"},
		"too many copies":       {m{"service": "p/web", "replicas": 11}, "copies"},
		"too many of a worker":  {m{"service": "p/web", "processes": []m{eleven}}, "copies"},
		"twice the same name":   {m{"service": "p/web", "processes": []m{worker(1, 0), worker(1, 0)}}, "twice"},
		"the image's check":     {m{"service": "p/web", "processes": []m{health}}, "not available yet"},
		"a limit above the box": {m{"service": "p/web", "processes": []m{big}}, "worker"},
	} {
		if _, err := c.setProcesses(tc.in); err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: %v", name, err)
		}
	}
	if _, err := c.invoke(rigWrite, "services.set_processes", m{"service": "p/web", "replicas": 2}); err == nil {
		t.Error("write scope set the processes")
	}
	if s := c.getService(); s.Replicas != 0 || len(s.Processes) != 0 {
		t.Errorf("a refusal saved something: %d %+v", s.Replicas, s.Processes)
	}

	mustExec(t, c.st, `INSERT INTO databases(service_id, engine, db_name, db_user, created_at) VALUES (?, 'postgres', 'a', 'a', 'x')`, c.svc)
	if _, err := c.setProcesses(m{"service": "p/web", "replicas": 2}); err == nil || !strings.Contains(err.Error(), "one container") {
		t.Errorf("a database: %v", err)
	}
}

func TestSetProcessesWarnsAboutTheSumOfMemory(t *testing.T) {
	c := newCfgRig(t) // the host: 2048 MB
	for _, tc := range []struct {
		replicas, memory int
		want             string
	}{
		{3, 800, "2400 MB and the server has 2048 MB"},
		{3, 400, "2400 MB and the server has 2048 MB"}, // 1200 once, 2400 while blue-green runs two
		{2, 400, ""},
	} {
		out, err := c.setProcesses(m{"service": "p/web", "processes": []m{worker(tc.replicas, tc.memory)}})
		if err != nil {
			t.Fatal(err)
		}
		if warned := strings.Contains(out.Notice, "Warning"); warned != (tc.want != "") || !strings.Contains(out.Notice, tc.want) {
			t.Errorf("%d x %d MB: %q", tc.replicas, tc.memory, out.Notice)
		}
	}
	if w := memoryWarning(1, 2000, nil, "blue_green", 2<<30); w != "" {
		t.Errorf("one container is warned as before, not at all: %q", w)
	}
	if w := memoryWarning(2, 800, nil, "stop_first", 2<<30); w != "" {
		t.Errorf("a stop-first deploy needs the sum once: %q", w)
	}
}

func TestSetProcessesNeedsAnAgentThatRunsSeveral(t *testing.T) {
	g := newSvcRig(t)
	open(t, g.r)
	mustExec(t, g.st, `INSERT INTO servers(name, state, cert_serial, cert_sha256, cert_not_after, enrolled_at, created_at, updated_at) VALUES ('web1', 'enrolled', '01', '01', 'x', 'x', 'x', 'x')`)
	mustExec(t, g.st, `INSERT INTO projects(name, server_name, created_at) VALUES ('p', 'web1', 'x')`)
	addServiceTo(t, g.st, 1, "web")
	g2 := newSvcRig2(g, func() error { return ErrAgentTooOld }, func(*ServiceDeps) {})
	_, err := callAs[ServiceChangeOut](g2, adminActor(), "services.set_processes", m{"service": "p/web", "replicas": 2})
	var ue *actions.UserError
	if !errors.As(err, &ue) || ue.Code != "server_agent_old" || !strings.Contains(err.Error(), "web1") {
		t.Fatalf("%v", err)
	}
	// One container needs nothing new of the agent.
	if _, err := callAs[ServiceChangeOut](g2, adminActor(), "services.set_processes", m{"service": "p/web", "replicas": 1}); err != nil {
		t.Fatal(err)
	}
	if n := must[ServiceOut](g2, "services.get", m{"service": "p/web"}).Replicas; n != 0 {
		t.Error("the refusal saved copies")
	}
}
