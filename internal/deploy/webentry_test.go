package deploy

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/Docker-Hunterpedia/serverdock/internal/jobs"
)

// A static site has no container port: its domain is still sent, with no error on it.
func TestAStaticSitesDomainIsSent(t *testing.T) {
	g := newDomRig(t)
	mustExec(t, g.st, `UPDATE services SET static_json = '{"dir":"/site","spa":false}', container_port = NULL WHERE id = ?`, g.svc2)
	g.must(domAdmin, "domains.add", DomainAddIn{Service: "p/api", Name: "site.example.com"})
	calls := g.px.calls()
	sent := false
	for _, d := range calls[len(calls)-1].Domains {
		sent = sent || d.Host == "site.example.com" && !d.Block
	}
	if !sent {
		t.Errorf("the domain was not sent: %+v", calls[len(calls)-1].Domains)
	}
	if d := g.domain("site.example.com"); d.RouteError != "" {
		t.Errorf("route error %q", d.RouteError)
	}
}

var errPort = errors.New("the agent did not confirm the ports")

// A port problem fails nobody who has no forward.
func TestAFailedPortListDoesNotFailASwitch(t *testing.T) {
	g := newRRig(t)
	g.routes.ports.before = func(context.Context) error { return errPort }
	g.routes.ports.after = func(context.Context) error { return errPort }
	old := g.live(g.svc, 1, "10.250.0.2")
	oldID := g.containerOf(old).id
	g.start(false)
	d, job := g.deploy(g.svc, func(s *Snapshot) { s.ContainerPort = 8081 })
	if s := g.wait(job); s != jobs.StateSucceeded {
		t.Fatalf("job %s: %+v", s, g.row(d))
	}
	if g.ops.find(oldID) != nil {
		t.Error("the old container was left behind")
	}
}

// A service whose forward cannot be moved keeps its old version.
func TestAnUnconfirmedForwardRevertsTheSwitch(t *testing.T) {
	g := newRRig(t)
	g.routes.ports.confirm = func(context.Context, int64) error { return errPort }
	old := g.live(g.svc, 1, "10.250.0.2")
	oldID := g.containerOf(old).id
	g.start(false)
	d, job := g.deploy(g.svc)
	if s := g.wait(job); s != jobs.StateFailed {
		t.Fatalf("job %s", s)
	}
	if r := g.row(d); r.code != CodeSwitchFailed || !strings.Contains(r.reason, "public port") {
		t.Errorf("%+v", r)
	}
	if f := g.ops.find(oldID); f == nil || !f.running || g.ops.count("stop") > 1 {
		t.Error("the old version was touched")
	}
}

func TestTheReconcilerKeepsAContainerAPortMayName(t *testing.T) {
	g := newRecRig(t, nil)
	g.routes.ports.confirm = func(context.Context, int64) error { return errPort }
	_, err := g.rec.removeContainer(t.Context(), RemoveContainerIn{Container: strings.Repeat("a", 64), Service: g.svc, Deploy: 99, Grace: 1})
	if err == nil || !strings.Contains(err.Error(), "public port") {
		t.Fatal(err)
	}
	if g.ops.count("stop") != 0 || g.ops.count("remove") != 0 {
		t.Error("the container was touched")
	}
}

// Copies, processes and the static setting show as not deployed yet.
func TestServiceGetShowsPendingShapeChanges(t *testing.T) {
	g := newCfgRig(t)
	g.fixture(1, snapWith(nil), true)
	pending := func() []string {
		t.Helper()
		return must[ServiceOut](g.svcRig(), "services.get", m{"service": "p/web"}).PendingChanges
	}
	for _, x := range []string{"copies", "processes", "static"} {
		if slices.Contains(pending(), x) {
			t.Fatalf("%s before any change: %v", x, pending())
		}
	}
	raw, err := json.Marshal([]Process{proc("worker")})
	if err != nil {
		t.Fatal(err)
	}
	mustExec(t, g.st, `UPDATE services SET replicas = 2, processes_json = ?, static_json = '{"dir":"/site","spa":true}'`, string(raw))
	for _, x := range []string{"copies", "processes", "static"} {
		if !slices.Contains(pending(), x) {
			t.Errorf("%s is missing: %v", x, pending())
		}
	}
}
