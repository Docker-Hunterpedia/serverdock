package adopt

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/actions"
	"github.com/Docker-Hunterpedia/serverdock/internal/agent/dockerapi"
	"github.com/Docker-Hunterpedia/serverdock/internal/agentops"
	"github.com/Docker-Hunterpedia/serverdock/internal/audit"
	"github.com/Docker-Hunterpedia/serverdock/internal/policy"
	"github.com/Docker-Hunterpedia/serverdock/internal/store"
	"github.com/Docker-Hunterpedia/serverdock/internal/store/storetest"
)

type fakeOps struct {
	Ops     // what the plan never asks for
	list    []dockerapi.InvContainer
	cut     bool
	facts   map[string]agentops.AdoptContainer
	images  map[string]agentops.ImageInfo
	sizes   map[string]int64
	missing map[string]bool // references the registry does not give
	asked   []agentops.AdoptRef
	files   map[string][]byte // single mounted files, by target
	failed  bool
	logins  map[string]string // the login each reference was asked with
}

func (f *fakeOps) Inventory(context.Context) (agentops.InventoryResult, error) {
	return agentops.InventoryResult{Containers: dockerapi.InvList[dockerapi.InvContainer]{Items: f.list, Total: len(f.list), Truncated: f.cut, Failed: f.failed}}, nil
}

func (f *fakeOps) AdoptRead(_ context.Context, refs []agentops.AdoptRef) (agentops.AdoptReadResult, error) {
	f.asked = refs
	var r agentops.AdoptReadResult
	for _, x := range refs {
		r.Containers = append(r.Containers, f.facts[x.ID])
	}
	return r, nil
}

// AdoptReadValues is AdoptRead with what the old containers hold, made up from the masked
// facts: a test that wants values of its own is world.
func (f *fakeOps) AdoptReadValues(ctx context.Context, refs []agentops.AdoptRef) (agentops.AdoptReadResult, error) {
	r, err := f.AdoptRead(ctx, refs)
	for i, c := range r.Containers {
		raw := agentops.AdoptRaw{Entrypoint: c.Entrypoint, Command: c.Command, Files: f.rawFiles(c)}
		for _, e := range c.Env {
			if !e.FromImage {
				v := "value-of-" + e.Name
				if e.Short {
					v = "v"
				}
				raw.Env = append(raw.Env, agentops.AdoptValue{Name: e.Name, Value: v})
			}
		}
		r.Containers[i].Raw = &raw
	}
	return r, err
}

func (f *fakeOps) rawFiles(c agentops.AdoptContainer) []agentops.AdoptRawFile {
	var out []agentops.AdoptRawFile
	for _, m := range c.Mounts {
		if m.Kind == agentops.AdoptFile {
			out = append(out, agentops.AdoptRawFile{Target: m.Target, Data: f.files[m.Target]})
		}
	}
	return out
}

func (f *fakeOps) VolumeSizes(context.Context) (agentops.VolumeSizesResult, error) {
	var r agentops.VolumeSizesResult
	for n, s := range f.sizes {
		r.Volumes = append(r.Volumes, dockerapi.VolumeSize{Name: n, Size: s, SizeKnown: true})
	}
	return r, nil
}

func (f *fakeOps) ImageInspect(_ context.Context, id string, _ bool) (agentops.ImageInfo, error) {
	i, ok := f.images[id]
	if !ok {
		return i, errors.New("no image")
	}
	return i, nil
}

func (f *fakeOps) ImageDistribution(_ context.Context, ref, auth string) (string, error) {
	f.logins[ref] = auth
	if f.missing[ref] {
		return "", errors.New("denied: requested access to the resource is denied")
	}
	return "sha256:" + strings.Repeat("d", 64), nil
}

func id(c string) string { return strings.Repeat(c, 64) }

func digestOf(c string) string { return "sha256:" + strings.Repeat(c, 64) }

// shop is a Compose project of two containers: web, which waits for db.
func shop() *fakeOps {
	f := &fakeOps{facts: map[string]agentops.AdoptContainer{}, images: map[string]agentops.ImageInfo{}, sizes: map[string]int64{}, missing: map[string]bool{}, logins: map[string]string{}}
	f.add("a", agentops.AdoptContainer{Name: "shop-web-1", Image: "nginx:1.27", ComposeProject: "shop", ComposeService: "web", DependsOn: []string{"db"},
		Env:      []agentops.AdoptEnv{{Name: "PATH", FromImage: true}, {Name: "API_KEY"}, {Name: "DEBUG", Short: true}},
		Ports:    []agentops.AdoptPort{{Container: 80, Protocol: "tcp", HostIP: "127.0.0.1", Host: 8080}},
		Mounts:   []agentops.AdoptMount{{Target: "/srv", Kind: "folder", Source: "/opt/shop/srv"}, {Target: "/etc/web.conf", Kind: "file", Source: "/opt/shop/web.conf", FileBytes: 100}},
		Networks: []agentops.AdoptNetwork{{Name: "shop_default"}}})
	f.add("b", agentops.AdoptContainer{Name: "shop-db-1", Image: "postgres:18", ComposeProject: "shop", ComposeService: "db",
		Env:      []agentops.AdoptEnv{{Name: "POSTGRES_PASSWORD"}},
		Ports:    []agentops.AdoptPort{{Container: 5432, Protocol: "tcp", Host: 5432}},
		Mounts:   []agentops.AdoptMount{{Target: "/var/lib/postgresql", Kind: "volume", Source: "shop_db_data"}},
		Networks: []agentops.AdoptNetwork{{Name: "shop_default"}}})
	f.images[digestOf("b")] = agentops.ImageInfo{ID: digestOf("b"), RepoDigests: []string{"postgres@" + digestOf("2")}, Engines: map[string]string{"postgres": "18"}}
	f.sizes["shop_db_data"] = 5 << 20
	return f
}

// add puts a container into the list and gives it facts with the usual defaults.
func (f *fakeOps) add(c string, a agentops.AdoptContainer) {
	a.ID, a.ImageID, a.Running, a.Restart, a.StopGraceS = id(c), digestOf(c), true, "always", -1
	a.Created, a.StartedAt = "2026-12-01T10:00:00Z", "2026-12-01T10:00:01Z"
	f.facts[a.ID] = a
	f.list = append(f.list, dockerapi.InvContainer{ID: a.ID, Name: a.Name, Created: 100, State: "running", Compose: dockerapi.ComposeInfo{Project: a.ComposeProject, Service: a.ComposeService, OneOff: a.ComposeOneOff}})
	repo, _, _ := strings.Cut(a.Image, ":")
	f.images[a.ImageID] = agentops.ImageInfo{ID: a.ImageID, RepoDigests: []string{repo + "@" + digestOf("1")}}
}

func (f *fakeOps) edit(c string, fn func(*agentops.AdoptContainer)) {
	a := f.facts[id(c)]
	fn(&a)
	f.facts[a.ID] = a
}

type rig struct {
	t       *testing.T
	st      *store.Store
	reg     *actions.Registry
	log     *audit.Logger
	ops     *fakeOps
	free    uint64
	freeErr error
	authErr error
}

func newRig(t *testing.T, ops *fakeOps) *rig {
	t.Helper()
	st := storetest.Open(t)
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	al, err := audit.New(st, log)
	if err != nil {
		t.Fatal(err)
	}
	g := &rig{t: t, st: st, log: al, ops: ops, free: 1 << 40}
	g.use(ops, policy.Options{})
	return g
}

// use registers adopt.plan over an agent.
func (g *rig) use(ops Ops, opts policy.Options) {
	g.reg = actions.New(g.log, slog.New(slog.NewTextHandler(io.Discard, nil)))
	Register(g.reg, Deps{DB: g.st, Ops: ops, Policy: opts, Instance: strings.Repeat("a", 32), Host: fakeHost{},
		Auth: func(context.Context, string) (string, bool, error) { return "a-login", false, g.authErr },
		Free: func(context.Context) (uint64, error) { return g.free, g.freeErr }})
}

func (g *rig) exec(sql string, args ...any) {
	g.t.Helper()
	if _, err := g.st.W.Exec(sql, args...); err != nil {
		g.t.Fatal(err)
	}
}

var admin = func() actions.Actor {
	return actions.UserActor("1", actions.RoleAdmin, actions.ScopeAdmin, time.Time{})
}

func (g *rig) invoke(a actions.Actor, in PlanIn) (PlanOut, error) {
	raw, _ := json.Marshal(in)
	res, err := g.reg.Invoke(context.Background(), a, "adopt.plan", raw, actions.Options{})
	if err != nil {
		return PlanOut{}, err
	}
	return res.Out.(PlanOut), nil
}

func (g *rig) plan(in PlanIn) PlanOut {
	g.t.Helper()
	if in.Containers == nil {
		in.Containers = []string{id("a")}
	}
	out, err := g.invoke(admin(), in)
	if err != nil {
		g.t.Fatal(err)
	}
	return out
}

func service(t *testing.T, out PlanOut, container string) PlanService {
	t.Helper()
	for _, s := range out.Services {
		if s.Container == container {
			return s
		}
	}
	t.Fatalf("no service of %s: %+v", container, out.Services)
	return PlanService{}
}

// reasons is every refusal of the plan in one text.
func reasons(out PlanOut) string {
	var all []string
	for _, f := range out.Refused {
		all = append(all, "project: "+f.Field+": "+f.Reason)
	}
	for _, s := range out.Services {
		for _, f := range s.Refused {
			all = append(all, s.Container+": "+f.Field+": "+f.Reason)
		}
	}
	return strings.Join(all, "\n")
}

func TestPlanOfAComposeProject(t *testing.T) {
	g := newRig(t, shop())
	out := g.plan(PlanIn{})
	if !out.Ready || reasons(out) != "" {
		t.Fatalf("not ready: %s", reasons(out))
	}
	if out.Project != "shop" || out.Source != "shop" || len(out.Services) != 2 || out.Services[0].Name != "db" || out.Services[1].Name != "web" {
		t.Fatalf("the database starts first: %+v", out.Services)
	}
	web, db := service(t, out, "shop-web-1"), service(t, out, "shop-db-1")
	if web.Pinned != "nginx@"+digestOf("1") || !web.Adopted {
		t.Errorf("%+v", web)
	}
	if want := []PlanVariable{{"PATH", VarFromImage}, {"API_KEY", VarSecret}, {"DEBUG", VarShort}}; !slices.Equal(web.Variables, want) {
		t.Errorf("%v", web.Variables)
	}
	// Nothing is public by itself; a database's port is not suggested for the Ports card.
	if p := web.Ports[0]; !p.WebAddress || !p.PortsCard || p.Warning != "Only this server could reach it" {
		t.Errorf("%+v", p)
	}
	if p := db.Ports[0]; p.PortsCard || p.Warning != "" {
		t.Errorf("%+v", p)
	}
	if m := db.Mounts[0]; m.NewVolume != "db-data" || m.Bytes == nil || *m.Bytes != 5<<20 {
		t.Errorf("%+v", m)
	}
	if m := web.Mounts[0]; m.NewVolume == "" || m.Bytes != nil {
		t.Errorf("a folder's size is not known, and it gets a volume: %+v", m)
	}
	d := out.Downtime
	// Nobody outside reaches the new app: said with the outage and with what is not carried.
	if !strings.Contains(d.Text, "nobody outside reaches the new app") || !slices.ContainsFunc(out.NotCarried, func(s string) bool { return strings.Contains(s, "nobody outside reaches the new app") }) {
		t.Errorf("not said: %q %q", d.Text, out.NotCarried)
	}
	if d.LimitMin != 30 || d.CopyBytes != 5<<20+100 || !d.SizeUnknown || !strings.Contains(d.Text, "cannot be said") {
		t.Errorf("%+v", d)
	}
	want := []string{"docker update --restart=always shop-db-1", "docker start shop-db-1", "docker update --restart=always shop-web-1", "docker start shop-web-1"}
	if !slices.Equal(out.ByHand, want) {
		t.Errorf("%v", out.ByHand)
	}
	if len(out.NotCarried) == 0 || len(out.Unreachable) != 0 {
		t.Errorf("%v %v", out.NotCarried, out.Unreachable)
	}
}

func TestPlanRefuses(t *testing.T) {
	for _, tc := range []struct {
		name string
		set  func(g *rig)
		want string // part of one refusal
	}{
		{"what the agent refused", func(g *rig) {
			g.ops.edit("a", func(c *agentops.AdoptContainer) {
				c.Refused = []agentops.AdoptFinding{{Field: "Privileged", Reason: "privileged containers can take over the host"}}
			})
		}, "shop-web-1: Privileged"},
		{"a refused mount", func(g *rig) {
			g.ops.edit("a", func(c *agentops.AdoptContainer) { c.Mounts[0].Refused = "/etc is a denied path" })
		}, "shop-web-1: volumes /srv: /etc is a denied path"},
		{"shared data", func(g *rig) {
			g.ops.edit("b", func(c *agentops.AdoptContainer) { c.Mounts[0].SharedWith = []string{"backup"} })
		}, "other containers use this data too: backup"},
		{"already in an adoption", func(g *rig) {
			g.exec(`INSERT INTO adoptions(project_name, source_name, digest, choices_json, state, created_at) VALUES ('other', 's', 'd', '{}', 'returning', 'x')`)
			g.exec(`INSERT INTO adoption_containers(adoption_id, container_id, container_name, created, started_at, position, image_id, image_digest, was_running, restart_name)
				VALUES (1, ?, 'old', 'x', 'x', 0, 'i', 'd', 1, 'always')`, id("a"))
		}, "shop-web-1: container: it is in an adoption"},
		{"more than one copy", func(g *rig) {
			g.ops.add("c", agentops.AdoptContainer{Name: "shop-web-2", Image: "nginx:1.27", ComposeProject: "shop", ComposeService: "web"})
		}, "runs more than one copy"},
		{"an image without a digest", func(g *rig) {
			g.ops.images[digestOf("a")] = agentops.ImageInfo{ID: digestOf("a")}
		}, "Built on this server"},
		{"a digest its registry does not give", func(g *rig) { g.ops.missing["nginx@"+digestOf("1")] = true }, "Its registry did not give this image"},
		{"a registry on this machine", func(g *rig) {
			g.ops.images[digestOf("a")] = agentops.ImageInfo{ID: digestOf("a"), RepoDigests: []string{"127.0.0.1:5000/x@" + digestOf("1")}}
		}, "registry is refused"},
		{"a metadata address as registry", func(g *rig) {
			g.ops.images[digestOf("a")] = agentops.ImageInfo{ID: digestOf("a"), RepoDigests: []string{"169.254.169.254/x@" + digestOf("1")}}
		}, "registry is refused"},
		{"an image with our labels", func(g *rig) {
			i := g.ops.images[digestOf("a")]
			i.ReservedLabelKeys = []string{"serverdock.service"}
			g.ops.images[digestOf("a")] = i
		}, "label spoofing"},
		{"a variable that cannot be kept", func(g *rig) {
			g.ops.edit("a", func(c *agentops.AdoptContainer) { c.Env[1].Problem = "its value cannot be kept" })
		}, "environment.API_KEY"},
		{"a variable name we do not take", func(g *rig) {
			g.ops.edit("a", func(c *agentops.AdoptContainer) { c.Env[1].Name = "a.b" })
		}, "shop-web-1: environment"},
		{"a project of that name", func(g *rig) { g.exec(`INSERT INTO projects(name, created_at) VALUES ('shop', 0)`) }, "there is a project of this name"},
		{"an open adoption of that name", func(g *rig) {
			g.exec(`INSERT INTO adoptions(project_name, source_name, digest, choices_json, state, created_at) VALUES ('shop', 's', 'd', '{}', 'attention', 'x')`)
		}, "there is a project of this name"},
		{"no space", func(g *rig) { g.free = policy.MinFreeBytes }, "must stay free"},
		{"networks that keep apart", func(g *rig) {
			g.ops.edit("a", func(c *agentops.AdoptContainer) { c.Networks = []agentops.AdoptNetwork{{Name: "shop_front"}} })
		}, "keep some of them apart"},
		{"a network without internet", func(g *rig) {
			for _, c := range []string{"a", "b"} {
				g.ops.edit(c, func(c *agentops.AdoptContainer) {
					c.Networks = []agentops.AdoptNetwork{{Name: "shop_back", Internal: true}}
				})
			}
		}, "without internet access"},
		{"one volume for two", func(g *rig) {
			g.ops.edit("a", func(c *agentops.AdoptContainer) {
				c.Mounts = []agentops.AdoptMount{{Target: "/d", Kind: "volume", Source: "shop_db_data"}}
			})
		}, "a volume belongs to one service"},
		{"a mount we cannot have", func(g *rig) {
			g.ops.edit("a", func(c *agentops.AdoptContainer) { c.Mounts[0].Target = "/proc/x" })
		}, "the target"},
		{"more memory than whole MiB", func(g *rig) { g.ops.edit("a", func(c *agentops.AdoptContainer) { c.MemoryB = 1<<26 + 1 }) }, "whole number of MiB"},
		{"an odd CPU limit", func(g *rig) { g.ops.edit("a", func(c *agentops.AdoptContainer) { c.NanoCPUs = 123000000 }) }, "steps of 0.05"},
		{"too long a stop", func(g *rig) { g.ops.edit("a", func(c *agentops.AdoptContainer) { c.StopGraceS = 1000 }) }, "stop_grace_period"},
		{"too many health retries", func(g *rig) {
			g.ops.edit("a", func(c *agentops.AdoptContainer) {
				c.Health = &agentops.AdoptHealth{Command: []string{"ok"}, Retries: 500}
			})
		}, "retries"},
		{"an empty argument", func(g *rig) {
			g.ops.edit("a", func(c *agentops.AdoptContainer) { c.Command = []string{"run", ""} })
		}, "shop-web-1: command"},
		{"a registry whose address is refused", func(g *rig) { g.authErr = errors.New("that address is not allowed") }, "registry is refused: that address"},
		{"free space that cannot be read", func(g *rig) { g.freeErr = errors.New("x") }, "cannot be read"},
		{"too many services", func(g *rig) {
			g.exec(`INSERT INTO projects(id, name, created_at) VALUES (1, 'full', 0)`)
			g.exec(`WITH RECURSIVE n(i) AS (SELECT 1 UNION ALL SELECT i+1 FROM n WHERE i < ?) INSERT INTO services(project_id, name, image_ref, health_kind, health_timeout_s, health_passes, strategy, drain_s, stop_grace_s, created_at, updated_at) SELECT 1, 's'||i, 'x', 'running', 60, 1, 'rolling', 10, 10, 0, 0 FROM n`, policy.MaxServices-1)
		}, "at most"},
		{"too many settings for one stack", func(g *rig) {
			g.ops.edit("a", func(c *agentops.AdoptContainer) {
				for i := range 700 {
					c.Env = append(c.Env, agentops.AdoptEnv{Name: fmt.Sprintf("V%0100d", i)})
				}
			})
		}, "too many settings together"},
		{"a setting without a text", func(g *rig) {
			g.ops.edit("a", func(c *agentops.AdoptContainer) { c.Drops = []agentops.AdoptDrop{{Key: "unheard_of"}} })
		}, "cannot be carried over"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			g := newRig(t, shop())
			tc.set(g)
			out := g.plan(PlanIn{})
			if out.Ready || !strings.Contains(reasons(out), tc.want) {
				t.Fatalf("ready %v, want %q in:\n%s", out.Ready, tc.want, reasons(out))
			}
		})
	}
}

// What a finished or given-back adoption held is free again.
func TestPlanAfterAnAdoptionThatIsOver(t *testing.T) {
	g := newRig(t, shop())
	for _, state := range []string{"returned", "closed"} {
		g.exec(`INSERT INTO adoptions(project_name, source_name, digest, choices_json, state, created_at) VALUES ('shop', 's', 'd', '{}', ?, 'x')`, state)
		g.exec(`INSERT INTO adoption_containers(adoption_id, container_id, container_name, created, started_at, position, image_id, image_digest, was_running, restart_name)
			VALUES (last_insert_rowid(), ?, 'old', 'x', 'x', 0, 'i', 'd', 1, 'always')`, id("a"))
	}
	if out := g.plan(PlanIn{}); !out.Ready {
		t.Fatal(reasons(out))
	}
}

// Two Compose projects chosen together keep their two networks apart, so they are refused, and
// a service's depends_on never points into the other project.
func TestPlanTwoComposeProjects(t *testing.T) {
	f := shop()
	f.add("c", agentops.AdoptContainer{Name: "blog-app-1", Image: "nginx:1.27", ComposeProject: "blog", ComposeService: "app", DependsOn: []string{"db"},
		Networks: []agentops.AdoptNetwork{{Name: "blog_default"}}})
	g := newRig(t, f)
	out := g.plan(PlanIn{Containers: []string{id("a"), id("c")}, Project: "both"})
	if out.Ready || !strings.Contains(reasons(out), "keep some of them apart") {
		t.Fatalf("two networks were made one:\n%s", reasons(out))
	}
	doc, err := stackDocument([]member{{c: f.facts[id("c")], name: "app"}, {c: f.facts[id("b")], name: "db"}})
	if err != nil || strings.Contains(string(doc), "depends_on") {
		t.Fatalf("%v\n%s", err, doc)
	}
}

// A container's command means to ServerDock what it meant to Docker.
func TestPlanKeepsDollarsInCommands(t *testing.T) {
	g := newRig(t, shop())
	cmd := []string{"sh", "-c", "echo $(date) $$(x) ${HOME} $ $$"}
	g.ops.edit("a", func(c *agentops.AdoptContainer) {
		c.Command, c.Entrypoint = cmd, []string{"/e", "$(NOT_A_VARIABLE)"}
		c.User, c.WorkingDir = "1000:1000", "/srv/$x"
		c.Health = &agentops.AdoptHealth{Command: []string{"check", "$(HOST)"}, IntervalNS: 5e9}
	})
	out := g.plan(PlanIn{})
	if !out.Ready {
		t.Fatal(reasons(out))
	}
	web := service(t, out, "shop-web-1")
	if len(web.Commands) != 3 || !slices.Equal(web.Commands[1].Args, cmd) || web.Commands[2].Field != "healthcheck" || web.WorkingDir != "/srv/$x" {
		t.Errorf("%+v", web.Commands)
	}
	doc, err := stackDocument([]member{{c: g.ops.facts[id("a")], name: "web", image: "nginx@" + digestOf("1")}})
	if err != nil {
		t.Fatal(err)
	}
	st, problems, _, err := loadStack("p", []member{{c: g.ops.facts[id("a")], name: "web", image: "nginx@" + digestOf("1")}})
	if err != nil || st == nil {
		t.Fatalf("%v %v\n%s", err, problems, doc)
	}
	// What the deploy expands must be the container's own arguments again.
	got, err := policy.ExpandCommand(st.Services[0].Command, nil)
	if err != nil || !slices.Equal(got, cmd) {
		t.Errorf("%q %v", got, err)
	}
	if got, err := policy.ExpandCommand(st.Services[0].Healthcheck.Command, nil); err != nil || got[1] != "$(HOST)" {
		t.Errorf("%q %v", got, err)
	}
}

func TestPlanNamesAndLeftAlone(t *testing.T) {
	g := newRig(t, shop())
	g.ops.edit("a", func(c *agentops.AdoptContainer) { c.ComposeService, c.Peers = "Web_App", []string{"proxy"} })
	g.ops.add("c", agentops.AdoptContainer{Name: "shop-migrate-run-1", Image: "nginx:1.27", ComposeProject: "shop", ComposeService: "migrate", ComposeOneOff: true})

	out := g.plan(PlanIn{})
	if web := service(t, out, "shop-web-1"); out.Ready || !web.NameNeeded || web.Name != "" || reasons(out) != "" {
		t.Fatalf("a name is asked for, not chosen: %v %+v %s", out.Ready, web, reasons(out))
	}
	if len(out.Left) != 1 || out.Left[0].Container != "shop-migrate-run-1" {
		t.Errorf("%v", out.Left)
	}
	out = g.plan(PlanIn{Names: []ServiceName{{id("a"), "web"}}})
	if !out.Ready || len(out.Unreachable) != 2 || !strings.Contains(strings.Join(out.Unreachable, " "), "proxy") {
		t.Fatalf("%v %v %s", out.Ready, out.Unreachable, reasons(out))
	}
	out = g.plan(PlanIn{Leave: []string{id("b")}})
	if len(out.Services) != 1 || len(g.ops.asked) != 1 || g.ops.asked[0] != (agentops.AdoptRef{ID: id("a"), Created: 100}) || len(out.Left) != 2 {
		t.Fatalf("%v %v", g.ops.asked, out.Left)
	}
}

func TestPlanProjectName(t *testing.T) {
	f := shop()
	f.add("c", agentops.AdoptContainer{Name: "Bad.Name", Image: "nginx:1.27"})
	g := newRig(t, f)
	out := g.plan(PlanIn{Containers: []string{id("c")}})
	if out.Ready || !strings.Contains(reasons(out), "give the new project a name") {
		t.Fatal(reasons(out))
	}
	out = g.plan(PlanIn{Containers: []string{id("c")}, Project: "site", Names: []ServiceName{{id("c"), "site"}}})
	if !out.Ready || out.Project != "site" || len(out.Services) != 1 {
		t.Fatal(reasons(out))
	}
}

func TestPlanDigest(t *testing.T) {
	g := newRig(t, shop())
	first := g.plan(PlanIn{}).Digest
	g.ops.edit("a", func(c *agentops.AdoptContainer) { c.Changed = 9 })
	if len(first) != 64 || g.plan(PlanIn{}).Digest != first {
		t.Fatal("files that change while the app runs do not change the plan")
	}
	g.ops.edit("a", func(c *agentops.AdoptContainer) { c.StartedAt = "2026-12-02T00:00:00Z" })
	if g.plan(PlanIn{}).Digest == first {
		t.Fatal("a container that ran again is another plan")
	}
}

func TestPlanRequestLimits(t *testing.T) {
	g := newRig(t, shop())
	for name, in := range map[string]PlanIn{
		"nothing":       {Containers: []string{}},
		"not an id":     {Containers: []string{"abc"}},
		"unknown":       {Containers: []string{id("e")}},
		"all left":      {Containers: []string{id("a")}, Leave: []string{id("a"), id("b")}},
		"a long outage": {Containers: []string{id("a")}, LimitMin: 361},
		"a bad name":    {Containers: []string{id("a")}, Project: "A B"},
	} {
		if _, err := g.invoke(admin(), in); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	f := shop()
	for i := range 20 {
		f.add(string("0123456789"[i%10])+"", agentops.AdoptContainer{})
		f.list[len(f.list)-1] = dockerapi.InvContainer{ID: id("0")[:62] + string("0123456789abcdef"[i/16]) + string("0123456789abcdef"[i%16]), Name: "x", Compose: dockerapi.ComposeInfo{Project: "shop", Service: "x" + string(rune('a'+i))}}
	}
	if _, err := newRig(t, f).invoke(admin(), PlanIn{Containers: []string{id("a")}}); !errors.Is(err, actions.ErrInvalidInput) {
		t.Errorf("over 20: %v", err)
	}
	cut := shop()
	cut.cut = true
	if _, err := newRig(t, cut).invoke(admin(), PlanIn{Containers: []string{id("a")}}); !errors.Is(err, actions.ErrUnavailable) {
		t.Errorf("a list that was cut: %v", err)
	}
}

// adopt.plan is a signed-in admin's alone, leaves an audit row without a command in it, and
// changes nothing.
func TestPlanWhoMayAndWhatIsRecorded(t *testing.T) {
	g := newRig(t, shop())
	g.ops.edit("a", func(c *agentops.AdoptContainer) { c.Command = []string{"run", "--token=typed-into-the-command"} })
	for name, a := range map[string]actions.Actor{
		"a member":       actions.UserActor("2", actions.RoleMember, actions.ScopeRead, time.Now().Add(time.Hour)),
		"an admin token": actions.TokenActor("1", actions.RoleAdmin, actions.ScopeAdmin),
		"an AI client":   actions.MCPActor("1", actions.RoleAdmin),
	} {
		if _, err := g.invoke(a, PlanIn{Containers: []string{id("a")}}); !errors.Is(err, actions.ErrDenied) {
			t.Errorf("%s: %v", name, err)
		}
	}
	recorded := func() (rows int, all string) {
		if err := g.st.R.QueryRow(`SELECT count(*), coalesce(group_concat(target || ' ' || args_json, '|'), '') FROM audit_log WHERE action = 'adopt.plan'`).Scan(&rows, &all); err != nil {
			t.Fatal(err)
		}
		return rows, all
	}
	before, _ := recorded() // the refusals above
	g.plan(PlanIn{})
	if rows, all := recorded(); rows <= before || strings.Contains(all, "typed-into-the-command") {
		t.Fatalf("%d rows, %d before: %s", rows, before, all)
	}
	for _, table := range []string{"projects", "services", "adoptions", "jobs"} {
		var n int
		if err := g.st.R.QueryRow(`SELECT count(*) FROM ` + table).Scan(&n); err != nil || n != 0 {
			t.Errorf("%s: %d %v", table, n, err)
		}
	}
}

// A container that was not judged says why, and nothing about settings nobody read.
func TestPlanOfAContainerThatCouldNotBeJudged(t *testing.T) {
	g := newRig(t, shop())
	g.ops.facts[id("a")] = agentops.AdoptContainer{ID: id("a"), Changed: -1, Refused: []agentops.AdoptFinding{{Field: "container", Reason: "it is gone"}}}
	out := g.plan(PlanIn{})
	web := service(t, out, "shop-web-1")
	if out.Ready || len(web.Notes) != 0 || len(web.Refused) != 1 || len(out.Refused) != 0 || len(out.ByHand) != 2 {
		t.Fatalf("%+v %v %v", web, out.Refused, out.ByHand)
	}
}

// A stopped container that only comes with its Compose project is left alone; the one that was
// chosen is adopted, with a note. A leftover does not count as a second copy.
func TestPlanStoppedAndLeftover(t *testing.T) {
	f := shop()
	f.add("c", agentops.AdoptContainer{Name: "shop-web-old", Image: "nginx:1.27", ComposeProject: "shop", ComposeService: "web"})
	f.list[len(f.list)-1].State = "exited"
	g := newRig(t, f)
	out := g.plan(PlanIn{})
	if !out.Ready || len(out.Services) != 2 || len(out.Left) != 1 || out.Left[0].Reason != "it is stopped" {
		t.Fatalf("%v %v %s", out.Ready, out.Left, reasons(out))
	}
	if out = g.plan(PlanIn{Leave: []string{id("c")}}); !out.Ready {
		t.Fatal(reasons(out))
	}
	g.ops.edit("c", func(c *agentops.AdoptContainer) {
		c.Running = false
		c.ComposeService = "batch"
		c.Restart = "on-failure"
		c.RestartMax = 3
	})
	f.list[len(f.list)-1].Compose.Service = "batch"
	out = g.plan(PlanIn{Containers: []string{id("a"), id("c")}})
	old := service(t, out, "shop-web-old")
	if len(old.Notes) != 1 || !strings.Contains(old.Notes[0].Reason, "stopped") || !slices.Contains(out.ByHand, "docker update --restart=on-failure:3 shop-web-old") {
		t.Fatalf("%+v %v", old.Notes, out.ByHand)
	}
}

func TestPlanRenamedPlainContainerIsUnreachable(t *testing.T) {
	f := shop()
	f.add("c", agentops.AdoptContainer{Name: "my_db", Image: "nginx:1.27"})
	g := newRig(t, f)
	out := g.plan(PlanIn{Containers: []string{id("c")}, Project: "site", Names: []ServiceName{{id("c"), "my-db"}}})
	if len(out.Unreachable) != 1 || !strings.Contains(out.Unreachable[0], "my_db as my-db") {
		t.Fatalf("%v", out.Unreachable)
	}
}

// The image is asked for by the digest of the repository the container was made from, with the
// saved login, and only for a container that nothing else refuses.
func TestPlanRegistryQuestion(t *testing.T) {
	g := newRig(t, shop())
	img := g.ops.images[digestOf("a")]
	img.RepoDigests = []string{"other.example/nginx@" + digestOf("9"), "nginx@" + digestOf("1")}
	g.ops.images[digestOf("a")] = img
	g.ops.edit("b", func(c *agentops.AdoptContainer) {
		c.Refused = []agentops.AdoptFinding{{Field: "Privileged", Reason: "x"}}
	})
	g.plan(PlanIn{})
	if len(g.ops.logins) != 1 || g.ops.logins["nginx@"+digestOf("1")] != "a-login" {
		t.Fatalf("%v", g.ops.logins)
	}
}

// Everything the person confirms is in the digest.
func TestPlanDigestCoversWhatIsConfirmed(t *testing.T) {
	g := newRig(t, shop())
	g.ops.add("c", agentops.AdoptContainer{Name: "shop-migrate-run-1", Image: "nginx:1.27", ComposeProject: "shop", ComposeOneOff: true})
	first := g.plan(PlanIn{}).Digest
	seen := map[string]string{first: "the plan"}
	differs := func(what string, out PlanOut) {
		t.Helper()
		if other, ok := seen[out.Digest]; ok {
			t.Errorf("%s gives the digest of %s", what, other)
		}
		seen[out.Digest] = what
	}
	differs("another limit", g.plan(PlanIn{LimitMin: 60}))
	g.ops.add("d", agentops.AdoptContainer{Name: "shop-seed-run-1", Image: "nginx:1.27", ComposeProject: "shop", ComposeOneOff: true})
	differs("another container left alone", g.plan(PlanIn{}))
	img := g.ops.images[digestOf("a")]
	img.RepoDigests = []string{"other.example/nginx@" + digestOf("1")}
	g.ops.images[digestOf("a")] = img
	differs("another registry", g.plan(PlanIn{}))
}

func TestPlanWhatIsToTickAndWhatIsHidden(t *testing.T) {
	g := newRig(t, shop())
	g.ops.edit("a", func(c *agentops.AdoptContainer) {
		c.Mounts[0].ReadBy, c.Mounts[0].Unchecked = []string{"backup"}, []string{"odd"}
		c.Drops = []agentops.AdoptDrop{{Key: "host_time", Names: []string{"/etc/localtime"}}}
		c.Command, c.Hidden = []string{"run", "--token=[hidden]"}, []agentops.AdoptHidden{{Field: "command", Arg: 1, Name: "--token"}}
		c.Health = &agentops.AdoptHealth{Command: []string{"ok"}, IntervalNS: 600e9, TimeoutNS: 60e9, Retries: 3, StartIntervalNS: 2e9}
	})
	out := g.plan(PlanIn{})
	web := service(t, out, "shop-web-1")
	var keys []string
	for _, d := range web.Confirm {
		keys = append(keys, d.Key+" "+d.Target)
	}
	if !out.Ready || !slices.Equal(keys, []string{"read_by /srv", "sharing_unchecked /srv", "file_writes /etc/web.conf", "host_time "}) {
		t.Fatalf("%v %v %s", out.Ready, keys, reasons(out))
	}
	var notes []string
	for _, n := range web.Notes {
		notes = append(notes, n.Field)
	}
	if !slices.Equal(web.Commands[0].Hidden, []PlanHidden{{Arg: 1, Name: "--token"}}) || !slices.Contains(notes, "command") {
		t.Errorf("%+v %v", web.Commands, notes)
	}
	// What the reader says about a health check it changes or leaves out is passed on.
	if !slices.ContainsFunc(notes, func(f string) bool { return strings.HasPrefix(f, "healthcheck") }) {
		t.Errorf("%v", notes)
	}
}

// Two volumes whose names would become one do not: the second gets a name of its own.
func TestPlanTwoVolumesNeverGetOneName(t *testing.T) {
	g := newRig(t, shop())
	g.ops.edit("a", func(c *agentops.AdoptContainer) {
		c.Mounts = []agentops.AdoptMount{{Target: "/d", Kind: "volume", Source: "shop_db-data"}}
	})
	out := g.plan(PlanIn{})
	a, b := service(t, out, "shop-web-1").Mounts[0].NewVolume, service(t, out, "shop-db-1").Mounts[0].NewVolume
	if !out.Ready || a == "" || a == b {
		t.Fatalf("%q %q %s", a, b, reasons(out))
	}
}
