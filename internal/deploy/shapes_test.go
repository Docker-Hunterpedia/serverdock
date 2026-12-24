package deploy

import (
	"context"
	"encoding/json"
	"slices"
	"strings"
	"testing"

	"github.com/Docker-Hunterpedia/serverdock/internal/actions"
)

func proc(name string) Process {
	return Process{Name: name, Command: []string{"node", "worker.js"}, Replicas: 1, Health: ProcessHealth{Kind: HealthRunning, TimeoutS: 60, Passes: 3}}
}

func TestProcessRules(t *testing.T) {
	five := []Process{proc("a"), proc("b"), proc("c"), proc("d"), proc("e")}
	if err := ValidateProcesses(10, five); err != nil {
		t.Fatal(err)
	}
	with := func(f func(*Process)) []Process { p := proc("worker"); f(&p); return []Process{p} }
	for what, c := range map[string]struct {
		replicas  int
		processes []Process
	}{
		"11 copies":        {11, nil},
		"negative":         {-1, nil},
		"6 processes":      {1, append(slices.Clone(five), proc("f"))},
		"21 containers":    {10, with(func(p *Process) { p.Replicas = 10 }) /* 20 */},
		"named web":        {1, []Process{proc("web")}},
		"bad name":         {1, []Process{proc("A_b")}},
		"twice":            {1, []Process{proc("a"), proc("a")}},
		"no command":       {1, with(func(p *Process) { p.Command = nil })},
		"no copies":        {1, with(func(p *Process) { p.Replicas = 0 })},
		"little memory":    {1, with(func(p *Process) { p.MemoryMB = 1 })},
		"odd cpu":          {1, with(func(p *Process) { p.CPUsMilli = 51 })},
		"container health": {1, with(func(p *Process) { p.Health.Kind = HealthContainer })},
		"http health":      {1, with(func(p *Process) { p.Health.Kind = "http" })},
		"no timeout":       {1, with(func(p *Process) { p.Health.TimeoutS = 0 })},
	} {
		err := ValidateProcesses(c.replicas, c.processes)
		if what == "21 containers" { // exactly 20 is allowed, one more is not
			if err != nil {
				t.Errorf("20 containers: %v", err)
			}
			err = ValidateProcesses(10, append(c.processes, proc("one")))
		}
		if err == nil {
			t.Errorf("%s was accepted", what)
		}
	}
}

func TestShapeRules(t *testing.T) {
	writable := []SnapMount{{Kind: "volume", Source: "data", Target: "/data"}}
	two := proc("worker")
	two.Replicas = 2
	if err := checkShape(1, []Process{proc("worker")}, nil, writable, nil); err != nil {
		t.Fatal(err)
	}
	for _, err := range []error{
		checkShape(2, nil, nil, writable, nil),
		checkShape(1, []Process{two}, nil, writable, nil),
		checkShape(1, []Process{proc("w")}, &StaticSpec{Dir: "/site"}, nil, nil),
		checkShape(1, nil, &StaticSpec{Dir: "/site"}, nil, []string{"x"}),
		checkShape(1, nil, &StaticSpec{Dir: "/"}, nil, nil),
		checkShape(1, nil, &StaticSpec{Dir: "/a/../b"}, nil, nil),
		checkShape(1, nil, &StaticSpec{Dir: "../out"}, nil, nil),
	} {
		if err == nil {
			t.Error("accepted")
		}
	}
	for _, dir := range []string{"/usr/share/nginx/html", "dist", "site/public"} {
		if err := checkShape(1, nil, &StaticSpec{Dir: dir}, nil, nil); err != nil {
			t.Errorf("%s: %v", dir, err)
		}
	}
}

func TestPortForwardRules(t *testing.T) {
	app := PortForward{Proto: "udp", PublicPort: 5000, ContainerPort: 53, Mode: PortPlain, Public: true}
	db := PortForward{Proto: "tcp", PublicPort: 5432, ContainerPort: 5432, Mode: PortPostgres, Allow: []string{"203.0.0.0/16", "2001:db8::/32"}, Names: []string{"db.example.com", "203.0.113.7"}}
	for _, f := range []PortForward{app, db} {
		if err := f.Validate(); err != nil {
			t.Fatal(err)
		}
	}
	for what, f := range map[string]func(*PortForward){
		"low port":         func(f *PortForward) { f.PublicPort = 1023 },
		"proto":            func(f *PortForward) { f.Proto = "sctp" },
		"mode":             func(f *PortForward) { f.Mode = "x" },
		"udp database":     func(f *PortForward) { f.Proto = "udp" },
		"public database":  func(f *PortForward) { f.Public, f.Allow = true, nil },
		"no list":          func(f *PortForward) { f.Allow = nil },
		"everyone in list": func(f *PortForward) { f.Allow = []string{"0.0.0.0/0"} },
		"wide v4":          func(f *PortForward) { f.Allow = []string{"10.0.0.0/15"} },
		"wide v6":          func(f *PortForward) { f.Allow = []string{"2001::/31"} },
		"mapped":           func(f *PortForward) { f.Allow = []string{"::ffff:203.0.113.0/120"} },
		"host bits":        func(f *PortForward) { f.Allow = []string{"203.0.113.7/24"} },
		"no prefix":        func(f *PortForward) { f.Allow = []string{"203.0.113.7"} },
		"51 ranges":        func(f *PortForward) { f.Allow = slices.Repeat([]string{"203.0.113.0/24"}, 51) },
		"bad name":         func(f *PortForward) { f.Names = []string{"a b"} },
	} {
		g := db
		g.Allow = slices.Clone(db.Allow)
		f(&g)
		if g.Validate() == nil {
			t.Errorf("%s was accepted", what)
		}
	}
	app.Public, app.Allow = false, []string{"10.0.0.0/8"} // an app's list has no width limit
	if err := app.Validate(); err != nil {
		t.Error(err)
	}
}

func TestProcessesAndReplicasAreFrozen(t *testing.T) {
	g := newSvcRig(t)
	g.create("p", "a", m{"container_port": 80})
	ctx := context.Background()
	before, err := loadFrozen(ctx, g.st.R, 1)
	if err != nil {
		t.Fatal(err)
	}
	d := &svcDeps{}
	plain := d.snapshotOf(svcRow{healthKind: "running", timeoutS: 60, passes: 3, drainS: 10, graceS: 10, strategy: "blue_green"}, "nginx:1.27", before)
	raw, err := plain.Marshal()
	if err != nil {
		t.Fatal(err)
	}
	for _, field := range []string{"replicas", "processes", "static"} {
		if strings.Contains(string(raw), `"`+field+`"`) {
			t.Errorf("an ordinary snapshot carries %s: %s", field, raw)
		}
	}

	slow := proc("worker")
	slow.Health.TimeoutS = 300
	procs, _ := json.Marshal([]Process{slow})
	if _, err := g.st.W.Exec(`UPDATE services SET replicas = 3, processes_json = ? WHERE id = 1`, string(procs)); err != nil {
		t.Fatal(err)
	}
	after, err := loadFrozen(ctx, g.st.R, 1)
	if err != nil {
		t.Fatal(err)
	}
	if before.equal(after, true) || before.equal(after, false) || !after.equal(after, true) {
		t.Fatal("a change of the processes is not seen")
	}
	snap := plain
	after.apply(&snap, "blue_green", true) // as a rollback: today's processes
	raw, err = snap.Marshal()
	if err != nil {
		t.Fatal(err)
	}
	got, err := ParseSnapshot(string(raw))
	if err != nil {
		t.Fatal(err)
	}
	if got.Replicas != 3 || len(got.Processes) != 1 || got.Settings().HealthTimeoutS != 300 {
		t.Errorf("%+v", got)
	}
	got.Replicas = 1
	if got.Validate() == nil {
		t.Error("replicas 1 is written as nothing")
	}
}

func TestStaticStages(t *testing.T) {
	s := Snapshot{Static: &StaticSpec{Dir: "/site"}, Strategy: "blue_green", Before: &DeployCommand{}}
	want := []string{StagePull, StageCheck, StageBefore, StageExtract, StageHealth, StageSwitch, StageCommit, StageStopOld}
	if got := stagesFor(s); !slices.Equal(got, want) {
		t.Errorf("%v", got)
	}
}

// A port that is forwarded is answered in words by every action that would take it, not by
// the trigger (plan 0043, "Data model").
func TestForwardedPortsAreRefusedInWords(t *testing.T) {
	g := newSvcRig(t)
	open(t, g.r)
	g.create("shop", "db", m{"container_port": 80})
	g.create("shop", "web", m{"container_port": 8000})
	forward := func(service string, public, container int) {
		t.Helper()
		if _, err := g.st.W.Exec(`INSERT INTO port_forwards(service_id, proto, public_port, container_port, mode, public, created_at, updated_at)
			SELECT s.id, 'tcp', ?, ?, 'plain', 1, 0, 0 FROM services s WHERE s.name = ?`, public, container, service); err != nil {
			t.Fatal(err)
		}
	}
	forward("db", 5000, 80)
	refused := func(name string, in m, words string) {
		t.Helper()
		_, err := callAs[ServiceChangeOut](g, adminActor(), name, in)
		wantKind(t, err, actions.ErrConflict)
		if !strings.Contains(err.Error(), words) {
			t.Errorf("%s: %q", name, err)
		}
	}
	const taken = "port 5000 is a public port of shop/db"
	refused("services.create", m{"project": "shop", "name": "c", "image_ref": "nginx", "container_port": 80, "public_port": 5000}, taken)
	refused("services.set_public_port", m{"service": "shop/web", "public_port": 5000}, taken)
	refused("services.set_public_port", m{"service": "shop/db", "public_port": 9000}, "cannot be its web port")
	must[ServiceChangeOut](g, "services.set_public_port", m{"service": "shop/web", "public_port": 9000})
	forward("web", 5001, 9100)
	refused("services.update", m{"service": "shop/web", "container_port": 9100}, "cannot be its web port")
	// The same as the trigger would say it, for a forward saved meanwhile.
	_, err := g.st.W.Exec(`UPDATE services SET public_port = 5000 WHERE name = 'web'`)
	wantKind(t, portRefusal(err), actions.ErrConflict)
}
