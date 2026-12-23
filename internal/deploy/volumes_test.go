package deploy

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"path"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/actions"
	"github.com/Docker-Hunterpedia/serverdock/internal/agentops"
	"github.com/Docker-Hunterpedia/serverdock/internal/jobs"
	"github.com/Docker-Hunterpedia/serverdock/internal/store"
)

// fakeBinds is the bind rules with a tiny host: every source must be under /srv/bind,
// links maps a spelling to its real path, and a source that is "missing" is refused.
type fakeBinds struct {
	mu    sync.Mutex
	off   bool
	links map[string]string
	reads int // calls of ResolveMany (Docker's root is read once for each)
}

func (f *fakeBinds) On() bool { return !f.off }

func (f *fakeBinds) real(p string) string {
	if r, ok := f.links[p]; ok {
		return r
	}
	return path.Clean(p)
}

func (f *fakeBinds) ResolveMany(srcs []string) ([]string, error) {
	f.mu.Lock()
	f.reads++
	f.mu.Unlock()
	out := make([]string, len(srcs))
	for i, s := range srcs {
		r := f.real(s)
		if !strings.HasPrefix(r, "/srv/bind/") || strings.Contains(r, "missing") {
			return nil, fmt.Errorf("bind source %q is not allowed", s)
		}
		out[i] = r
	}
	return out, nil
}

func (f *fakeBinds) Normalise(p string) string { return f.real(p) }

// fakeLister is Docker's container list with the deploy ids of containers that exist.
type fakeLister struct {
	mu      sync.Mutex
	deploys []string
	err     error
	calls   int
}

func (f *fakeLister) ContainerList(context.Context) (agentops.ListResult, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls++
	if f.err != nil {
		return agentops.ListResult{}, f.err
	}
	var r agentops.ListResult
	for _, d := range f.deploys {
		r.Containers = append(r.Containers, agentops.ListedContainer{ID: strings.Repeat("a", 64), Labels: agentops.ListedLabels{Deploy: d, Service: "1"}})
	}
	return r, nil
}

type volRig struct {
	*svcRig
	binds *fakeBinds
	list  *fakeLister
}

func newVolRig(t *testing.T) *volRig {
	t.Helper()
	b, l := &fakeBinds{links: map[string]string{}}, &fakeLister{}
	g := newSvcRig(t, withJobs, func(d *ServiceDeps) { d.Binds, d.Containers = b, l })
	return &volRig{svcRig: g, binds: b, list: l}
}

func (v *volRig) set(svc string, vols ...m) (ServiceChangeOut, error) {
	list := make([]any, len(vols))
	for i, x := range vols {
		list[i] = x
	}
	return callAs[ServiceChangeOut](v.svcRig, adminActor(), "services.set_volumes", m{"service": svc, "volumes": list})
}

func vol(name, target string, ro bool) m {
	return m{"kind": "volume", "name": name, "target": target, "read_only": ro}
}
func bind(p, target string, ro bool) m {
	return m{"kind": "bind", "path": p, "target": target, "read_only": ro}
}

type vrow struct {
	id       int64
	kind     string
	name     sql.NullString
	path     sql.NullString
	target   string
	ro       bool
	detached sql.NullString
}

func (v *volRig) rows(service string) []vrow {
	v.t.Helper()
	rs, err := v.st.R.Query(`SELECT v.id, v.kind, v.name, v.host_path, v.target, v.read_only, v.detached_at FROM service_volumes v
		JOIN services s ON s.id = v.service_id WHERE s.name = ? ORDER BY v.id`, service)
	if err != nil {
		v.t.Fatal(err)
	}
	defer rs.Close()
	var out []vrow
	for rs.Next() {
		var r vrow
		var ro int
		if err := rs.Scan(&r.id, &r.kind, &r.name, &r.path, &r.target, &ro, &r.detached); err != nil {
			v.t.Fatal(err)
		}
		r.ro = ro == 1
		out = append(out, r)
	}
	return out
}

func TestSetVolumesSavesTheListAndShowsItInServiceGet(t *testing.T) {
	g := newVolRig(t)
	open(t, g.r)
	g.create("shop", "api", nil)
	out, err := g.set("shop/api", vol("data", "/data", false), vol("cache", "/cache", true))
	if err != nil {
		t.Fatal(err)
	}
	if len(out.Service.Volumes) != 2 || out.Service.Volumes[0].Name != "data" || out.Service.Volumes[1].ReadOnly != true ||
		out.Service.EffectiveStrategy != "stop_first" || !strings.Contains(out.Notice, "Deploy to apply") || !strings.Contains(out.Notice, "stop the old version first") {
		t.Errorf("out: %+v %q", out.Service, out.Notice)
	}
	if got := g.get("shop/api"); len(got.Volumes) != 2 || got.Strategy != "blue_green" || got.EffectiveStrategy != "stop_first" {
		t.Errorf("get: %+v", got)
	}
	// Read-only only: blue-green stays.
	out, err = g.set("shop/api", vol("cache", "/cache", true))
	if err != nil || out.Service.EffectiveStrategy != "blue_green" || strings.Contains(out.Notice, "stop the old version first") {
		t.Errorf("read-only: %+v %v", out, err)
	}
}

// Taking an entry off the list keeps its row, with detached_at set, and calls Docker for
// nothing: the data stays. (The integration test TestDataSurvivesARedeploy keeps real data.)
func TestRemovingAVolumeEntryKeepsTheDataAndTheRow(t *testing.T) {
	g := newVolRig(t)
	open(t, g.r)
	g.create("shop", "api", nil)
	if _, err := g.set("shop/api", vol("data", "/data", false), vol("logs", "/logs", false)); err != nil {
		t.Fatal(err)
	}
	if _, err := g.set("shop/api", vol("logs", "/logs", false)); err != nil {
		t.Fatal(err)
	}
	rows := g.rows("api")
	if len(rows) != 2 {
		t.Fatalf("rows: %+v", rows)
	}
	var data, logs vrow
	for _, r := range rows {
		if r.name.String == "data" {
			data = r
		} else {
			logs = r
		}
	}
	if !data.detached.Valid || logs.detached.Valid {
		t.Errorf("data detached=%v logs detached=%v", data.detached, logs.detached)
	}
	if got := g.get("shop/api"); len(got.Volumes) != 1 || got.Volumes[0].Name != "logs" {
		t.Errorf("the list after the removal: %+v", got.Volumes)
	}
	// services.get lists the detached volume (the delete dialog and the Storage table read it); a reattached one leaves the list.
	if got := g.get("shop/api"); len(got.DetachedVolumes) != 1 || got.DetachedVolumes[0].Name != "data" || got.DetachedVolumes[0].Target != "/data" {
		t.Errorf("detached volumes: %+v", got.DetachedVolumes)
	}
	if _, err := g.set("shop/api", vol("data", "/data", false), vol("logs", "/logs", false)); err != nil {
		t.Fatal(err)
	}
	if got := g.get("shop/api"); len(got.DetachedVolumes) != 0 {
		t.Errorf("a reattached volume is still listed as detached: %+v", got.DetachedVolumes)
	}
	if _, err := g.set("shop/api", vol("logs", "/logs", false)); err != nil {
		t.Fatal(err)
	}
	// An empty list detaches the rest; nothing is deleted.
	if _, err := g.set("shop/api"); err != nil {
		t.Fatal(err)
	}
	for _, r := range g.rows("api") {
		if !r.detached.Valid {
			t.Errorf("row %d is still attached", r.id)
		}
	}
	if len(g.rows("api")) != 2 {
		t.Error("a row was deleted")
	}
}

func TestReaddingTheNameReattaches(t *testing.T) {
	g := newVolRig(t)
	open(t, g.r)
	g.create("shop", "api", nil)
	if _, err := g.set("shop/api", vol("data", "/data", false)); err != nil {
		t.Fatal(err)
	}
	first := g.rows("api")[0]
	if _, err := g.set("shop/api"); err != nil {
		t.Fatal(err)
	}
	// The same name comes back (with another target and read-only): the same row.
	if _, err := g.set("shop/api", vol("data", "/var/data", true)); err != nil {
		t.Fatal(err)
	}
	rows := g.rows("api")
	if len(rows) != 1 || rows[0].id != first.id || rows[0].detached.Valid || rows[0].target != "/var/data" || !rows[0].ro {
		t.Fatalf("rows after re-adding: %+v (first %d)", rows, first.id)
	}
	// A bind path does the same.
	if _, err := g.set("shop/api", bind("/srv/bind/a", "/a", true)); err != nil {
		t.Fatal(err)
	}
	b1 := g.rows("api")[1]
	if _, err := g.set("shop/api"); err != nil {
		t.Fatal(err)
	}
	if _, err := g.set("shop/api", bind("/srv/bind/a", "/b", true)); err != nil {
		t.Fatal(err)
	}
	rows = g.rows("api")
	if len(rows) != 2 || rows[1].id != b1.id || rows[1].target != "/b" || rows[1].detached.Valid {
		t.Fatalf("bind rows: %+v", rows)
	}
	// Two entries that swap targets pass the unique index.
	if _, err := g.set("shop/api", vol("data", "/one", true), vol("other", "/two", true)); err != nil {
		t.Fatal(err)
	}
	if _, err := g.set("shop/api", vol("data", "/two", true), vol("other", "/one", true)); err != nil {
		t.Fatalf("a swap of targets: %v", err)
	}
}

func TestSetVolumesNeedsFreshTwoFactorAndDeniesTokens(t *testing.T) {
	g := newVolRig(t)
	open(t, g.r)
	g.create("shop", "api", nil)
	in := m{"service": "shop/api", "volumes": []any{vol("data", "/data", false)}}
	stale := actions.UserActor("1", actions.RoleAdmin, actions.ScopeAdmin, time.Now().Add(-time.Minute))
	_, err := callAs[ServiceChangeOut](g.svcRig, stale, "services.set_volumes", in)
	var de *actions.DeniedError
	if !errors.As(err, &de) || de.Code != "mfa_required" {
		t.Errorf("without fresh 2FA: %v", err)
	}
	for name, a := range map[string]actions.Actor{"admin token": adminTok, "write token": writeTok, "read token": readTok, "mcp": actions.MCPActor("1", actions.RoleAdmin),
		"write user": actions.UserActor("1", actions.RoleAdmin, actions.ScopeWrite, time.Now().Add(time.Hour))} {
		if _, err := callAs[ServiceChangeOut](g.svcRig, a, "services.set_volumes", in); !errors.Is(err, actions.ErrDenied) {
			t.Errorf("%s: %v", name, err)
		}
	}
	if n := len(g.rows("api")); n != 0 {
		t.Errorf("a refused call wrote %d rows", n)
	}
	if _, err := callAs[ServiceChangeOut](g.svcRig, adminActor(), "services.set_volumes", in); err != nil {
		t.Errorf("an admin with fresh 2FA: %v", err)
	}
}

func TestBindRefusedWithoutABindRoot(t *testing.T) {
	for name, mod := range map[string]func(*ServiceDeps){
		"no rules":       func(d *ServiceDeps) { d.Binds = nil },
		"rules, no root": func(d *ServiceDeps) { d.Binds = &fakeBinds{off: true} },
	} {
		g := newSvcRig(t, func(d *ServiceDeps) { d.Containers = &fakeLister{}; mod(d) })
		open(t, g.r)
		g.create("shop", "api", nil)
		_, err := callAs[ServiceChangeOut](g, adminActor(), "services.set_volumes", m{"service": "shop/api", "volumes": []any{bind("/srv/bind/a", "/a", true)}})
		wantKind(t, err, actions.ErrConflict)
		if !strings.Contains(err.Error(), "--bind-root") {
			t.Errorf("%s: %v", name, err)
		}
		// A named volume needs no root.
		if _, err := callAs[ServiceChangeOut](g, adminActor(), "services.set_volumes", m{"service": "shop/api", "volumes": []any{vol("data", "/data", false)}}); err != nil {
			t.Errorf("%s: a named volume: %v", name, err)
		}
	}
	// No way to ask Docker: a bind entry is not saved either.
	g := newSvcRig(t, func(d *ServiceDeps) { d.Binds = &fakeBinds{} })
	open(t, g.r)
	g.create("shop", "api", nil)
	_, err := callAs[ServiceChangeOut](g, adminActor(), "services.set_volumes", m{"service": "shop/api", "volumes": []any{bind("/srv/bind/a", "/a", true)}})
	wantKind(t, err, actions.ErrUnavailable)
}

func TestSetVolumesRefusesBadEntriesAndPathsOutsideTheRoot(t *testing.T) {
	g := newVolRig(t)
	open(t, g.r)
	g.create("shop", "api", nil)
	many := []m{}
	for i := 0; i < 11; i++ {
		many = append(many, vol(fmt.Sprintf("v%d", i), fmt.Sprintf("/m%d", i), true))
	}
	cases := map[string][]m{
		"eleven mounts":        many,
		"bad volume name":      {vol("Data", "/d", false)},
		"empty name":           {vol("", "/d", false)},
		"target not absolute":  {vol("d", "d", false)},
		"target /":             {vol("d", "/", false)},
		"target under /proc":   {vol("d", "/proc/x", false)},
		"same target twice":    {vol("a", "/d", false), vol("b", "/d", false)},
		"same volume twice":    {vol("a", "/d", false), vol("a", "/e", false)},
		"unknown kind":         {{"kind": "tmpfs", "name": "a", "target": "/d"}},
		"a path on a volume":   {{"kind": "volume", "name": "a", "path": "/srv/bind/x", "target": "/d"}},
		"a name on a bind":     {{"kind": "bind", "name": "a", "path": "/srv/bind/x", "target": "/d"}},
		"relative bind":        {bind("srv/bind/a", "/a", true)},
		"bind with a comma":    {bind("/srv/bind/a,b", "/a", true)},
		"bind outside roots":   {bind("/etc", "/a", true)},
		"bind that is missing": {bind("/srv/bind/missing", "/a", true)},
	}
	for name, vols := range cases {
		if _, err := g.set("shop/api", vols...); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	if n := len(g.rows("api")); n != 0 {
		t.Errorf("refused calls wrote %d rows", n)
	}
	// Docker's root is read once per save, however many binds it has.
	g.binds.reads = 0
	if _, err := g.set("shop/api", bind("/srv/bind/a", "/a", true), bind("/srv/bind/b", "/b", true), bind("/srv/bind/c", "/c", true)); err != nil {
		t.Fatal(err)
	}
	if g.binds.reads != 1 {
		t.Errorf("the rules were asked %d times for one save", g.binds.reads)
	}
	// A path that is a link is refused: what is recorded must be what is mounted.
	g.binds.links["/srv/bind/link"] = "/srv/bind/real"
	_, err := g.set("shop/api", bind("/srv/bind/link", "/a", true))
	if err == nil || !strings.Contains(err.Error(), "not a real path") {
		t.Errorf("a link: %v", err)
	}
	if _, err := g.set("shop/api", bind("/srv/bind/real", "/a", true)); err != nil {
		t.Errorf("the real path: %v", err)
	}
}

// ---- the overlap rule at save: every source of "existing" ----

func (v *volRig) deployWithBinds(service string, status string, binds ...string) int64 {
	v.t.Helper()
	var svc int64
	if err := v.st.R.QueryRow(`SELECT id FROM services WHERE name = ?`, service).Scan(&svc); err != nil {
		v.t.Fatal(err)
	}
	return insertBindDeploy(v.t, v.st, svc, status, binds...)
}

// insertBindDeploy adds a deploy row of service whose snapshot records read-only bind
// mounts of binds.
func insertBindDeploy(t *testing.T, st *store.Store, svc int64, status string, binds ...string) int64 {
	t.Helper()
	s := baseSnap()
	s.V = SnapshotVersion
	s.ImageRef = "nginx:1"
	for i, b := range binds {
		s.Mounts = append(s.Mounts, SnapMount{Kind: "bind", Source: b, Target: fmt.Sprintf("/b%d", i), ReadOnly: true})
	}
	raw, err := s.Marshal()
	if err != nil {
		t.Fatal(err)
	}
	var n int
	_ = st.R.QueryRow(`SELECT COALESCE(MAX(number), 0) FROM deploys WHERE service_id = ?`, svc).Scan(&n)
	res, err := st.W.Exec(`INSERT INTO deploys(service_id, number, kind, snapshot_json, status, actor_kind, actor_id, created_at) VALUES (?, ?, 'deploy', ?, ?, 'user', '1', 'x')`, svc, n+1, string(raw), status)
	if err != nil {
		t.Fatal(err)
	}
	id, _ := res.LastInsertId()
	return id
}

func (v *volRig) wantOverlap(label, svc string, vols ...m) {
	v.t.Helper()
	_, err := v.set(svc, vols...)
	if err == nil || !errors.Is(err, actions.ErrConflict) || !strings.Contains(err.Error(), "overlap") {
		v.t.Errorf("%s: %v, want an overlap conflict", label, err)
	}
}

// Every source of "existing" is needed: a queued deploy of another service, another
// service's current list, the same service's live and running deploys (the old
// version of a blue-green deploy against the new), and a container kept for the
// resync that no deploy row names as live. The rollback's check stage is in the
// runner's tests (TestRollbackRerunsTheOverlapCheck).
func TestOverlapSeesQueuedAndRunningDeploysAndKeptContainers(t *testing.T) {
	g := newVolRig(t)
	open(t, g.r)
	g.create("shop", "api", nil)
	g.create("shop", "db", nil)
	g.create("shop", "web", nil)

	// 1. Another service's current list.
	if _, err := g.set("shop/db", bind("/srv/bind/shared/x", "/x", false)); err != nil {
		t.Fatal(err)
	}
	g.wantOverlap("another service's list (inside)", "shop/api", bind("/srv/bind/shared/x/y", "/a", true))
	g.wantOverlap("another service's list (above)", "shop/api", bind("/srv/bind/shared", "/a", true))
	g.wantOverlap("another service's list (equal)", "shop/api", bind("/srv/bind/shared/x", "/a", true))
	// db lets go of it: the path is free again (a detached row is not mounted).
	if _, err := g.set("shop/db"); err != nil {
		t.Fatal(err)
	}
	if _, err := g.set("shop/api", bind("/srv/bind/shared/x", "/a", true)); err != nil {
		t.Fatalf("after db let go: %v", err)
	}
	if _, err := g.set("shop/api"); err != nil {
		t.Fatal(err)
	}

	// 2. A QUEUED deploy of another service that records a bind, though its current
	// list has none any more.
	q := g.deployWithBinds("db", "queued", "/srv/bind/queued/data")
	g.wantOverlap("a queued deploy of another service", "shop/api", bind("/srv/bind/queued", "/a", true))
	mustExec(t, g.st, `UPDATE deploys SET status = 'cancelled' WHERE id = ?`, q)
	if _, err := g.set("shop/api", bind("/srv/bind/queued", "/a", true)); err != nil {
		t.Fatalf("a cancelled deploy still counted: %v", err)
	}
	if _, err := g.set("shop/api"); err != nil {
		t.Fatal(err)
	}

	// 3. A RUNNING deploy of another service.
	r := g.deployWithBinds("db", "running", "/srv/bind/running/data")
	g.wantOverlap("a running deploy of another service", "shop/api", bind("/srv/bind/running/data/sub", "/a", true))
	mustExec(t, g.st, `UPDATE deploys SET status = 'failed' WHERE id = ?`, r)

	// 4. The same service's LIVE deploy during blue-green: a changed list may not slip
	// under (or over) the old version's mount, but the same path carried over is fine.
	live := g.deployWithBinds("api", "succeeded", "/srv/bind/live/data")
	mustExec(t, g.st, `UPDATE services SET active_deploy_id = ? WHERE name = 'api'`, live)
	g.wantOverlap("the same service's live deploy (ancestor of it)", "shop/api", bind("/srv/bind/live", "/a", true))
	g.wantOverlap("the same service's live deploy (inside it)", "shop/api", bind("/srv/bind/live/data/sub", "/a", true))
	if _, err := g.set("shop/api", bind("/srv/bind/live/data", "/a", true)); err != nil {
		t.Fatalf("the same path carried over was refused: %v", err)
	}
	// ... but another service's live deploy never allows the same path.
	liveWeb := g.deployWithBinds("web", "succeeded", "/srv/bind/webdata")
	mustExec(t, g.st, `UPDATE services SET active_deploy_id = ? WHERE name = 'web'`, liveWeb)
	g.wantOverlap("another service's live deploy (equal)", "shop/api", bind("/srv/bind/webdata", "/w", true))
	if _, err := g.set("shop/api"); err != nil {
		t.Fatal(err)
	}

	// 5. A container kept for rollback or settling: its deploy is neither queued,
	// running nor live, and only Docker's list names it.
	kept := g.deployWithBinds("db", "failed", "/srv/bind/kept/data")
	if _, err := g.set("shop/api", bind("/srv/bind/kept", "/a", true)); err != nil {
		t.Fatalf("a finished deploy with no container counted: %v", err)
	}
	if _, err := g.set("shop/api"); err != nil {
		t.Fatal(err)
	}
	g.list.deploys = []string{fmt.Sprint(kept)}
	g.wantOverlap("a container kept for rollback (a stopped one too)", "shop/api", bind("/srv/bind/kept", "/a", true))
	// Docker not answering: nothing is saved.
	g.list.err = errors.New("docker is down")
	_, err := g.set("shop/api", bind("/srv/bind/elsewhere", "/a", true))
	wantKind(t, err, actions.ErrUnavailable)
	g.list.err = nil

	// A symlink spelling cannot hide an overlap: the recorded path is resolved afresh.
	g.binds.links["/srv/bind/old-name"] = "/srv/bind/linked/data"
	g.list.deploys = []string{fmt.Sprint(g.deployWithBinds("db", "failed", "/srv/bind/old-name"))}
	g.wantOverlap("a recorded path that is now a link to the same place", "shop/api", bind("/srv/bind/linked/data/q", "/a", true))
	// A recorded snapshot that cannot be read refuses (fail closed).
	var dbID int64
	if err := g.st.R.QueryRow(`SELECT id FROM services WHERE name = 'db'`).Scan(&dbID); err != nil {
		t.Fatal(err)
	}
	res, err := g.st.W.Exec(`INSERT INTO deploys(service_id, number, kind, snapshot_json, status, actor_kind, actor_id, created_at) VALUES (?, 99, 'deploy', 'not json', 'queued', 'user', '1', 'x')`, dbID)
	if err != nil {
		t.Fatal(err)
	}
	_ = res
	g.list.deploys = nil
	_, err = g.set("shop/api", bind("/srv/bind/elsewhere", "/a", true))
	if err == nil {
		t.Error("an unreadable recorded deploy did not refuse the save")
	}
}

// services.get names the DNS name of a service (its service name) and lists its volumes;
// services.list shows the same for each.
func TestServiceOutCarriesTheDNSNameAndVolumes(t *testing.T) {
	g := newVolRig(t)
	open(t, g.r)
	g.create("shop", "api", nil)
	if _, err := g.set("shop/api", vol("data", "/data", true)); err != nil {
		t.Fatal(err)
	}
	got := g.get("shop/api")
	if got.DNSName != "api" || len(got.Volumes) != 1 || got.Volumes[0] != (VolumeOut{Kind: "volume", Name: "data", Target: "/data", ReadOnly: true}) {
		t.Errorf("get: %+v", got)
	}
	list := must[ServicesOut](g.svcRig, "services.list", m{})
	if len(list.Services) != 1 || list.Services[0].DNSName != "api" || len(list.Services[0].Volumes) != 1 {
		t.Errorf("list: %+v", list.Services)
	}
}

// QM3b-11: for a service that has a bind mount, changing what runs in it (set_source, an
// image change through update) needs a signed-in user with fresh two-factor
// confirmation and denies every token; a service without a bind mount is unchanged.
func TestImageChangesOfAServiceWithABindMountNeedFreshTwoFactor(t *testing.T) {
	g := newVolRig(t)
	open(t, g.r)
	g.create("shop", "api", nil)
	g.create("shop", "plain", nil)
	if _, err := g.set("shop/api", bind("/srv/bind/a", "/a", true)); err != nil {
		t.Fatal(err)
	}
	stale := actions.UserActor("1", actions.RoleAdmin, actions.ScopeAdmin, g.clk.Now().Add(-time.Minute)) // the actions' own clock (a fixed one in this rig)
	fresh := adminActor()
	type call struct {
		action string
		in     m
	}
	calls := map[string]call{
		"set_source":        {"services.set_source", m{"service": "shop/api", "image_ref": "ghcr.io/acme/api:1"}},
		"update, a new tag": {"services.update", m{"service": "shop/api", "image_ref": "nginx:1.28"}},
	}
	for name, c := range calls {
		for who, a := range map[string]actions.Actor{"admin token": adminTok, "write token": writeTok, "mcp": actions.MCPActor("1", actions.RoleAdmin)} {
			_, err := callAs[any](g.svcRig, a, c.action, c.in)
			var de *actions.DeniedError
			if !errors.Is(err, actions.ErrDenied) || (errors.As(err, &de) && de.Code == "mfa_required") {
				t.Errorf("%s as %s: %v (a token cannot answer a two-factor prompt: the denial must not ask for one)", name, who, err)
			}
		}
		_, err := callAs[any](g.svcRig, stale, c.action, c.in)
		var de *actions.DeniedError
		if !errors.As(err, &de) || de.Code != "mfa_required" {
			t.Errorf("%s with a stale session: %v", name, err)
		}
		if got := g.get("shop/api"); got.ImageRef != "nginx:1.27" {
			t.Errorf("%s: a refused call changed the image to %s", name, got.ImageRef)
		}
	}
	// Fresh two-factor: both go through.
	if _, err := callAs[ServiceChangeOut](g.svcRig, fresh, "services.update", m{"service": "shop/api", "image_ref": "nginx:1.28"}); err != nil {
		t.Errorf("update with fresh two-factor: %v", err)
	}
	if _, err := callAs[ServiceChangeOut](g.svcRig, fresh, "services.set_source", m{"service": "shop/api", "image_ref": "ghcr.io/acme/api:1"}); err != nil {
		t.Errorf("set_source with fresh two-factor: %v", err)
	}
	// Other changes to the same service (a health check, no new image) need nothing new.
	if _, err := callAs[ServiceChangeOut](g.svcRig, writeTok, "services.update", m{"service": "shop/api", "strategy": "stop_first"}); err != nil {
		t.Errorf("a write token changing the strategy: %v", err)
	}
	// A service with no bind mount: the same calls work for an admin token, as before.
	if _, err := callAs[ServiceChangeOut](g.svcRig, adminTok, "services.set_source", m{"service": "shop/plain", "image_ref": "ghcr.io/acme/api:1"}); err != nil {
		t.Errorf("set_source on a service with no bind mount: %v", err)
	}
	// Detaching the bind frees the service again.
	if _, err := g.set("shop/api"); err != nil {
		t.Fatal(err)
	}
	if _, err := callAs[ServiceChangeOut](g.svcRig, adminTok, "services.set_source", m{"service": "shop/api", "image_ref": "ghcr.io/acme/other:1"}); err != nil {
		t.Errorf("after the bind was detached: %v", err)
	}
	// A volume (not a bind) never triggers it.
	if _, err := g.set("shop/plain", vol("data", "/data", false)); err != nil {
		t.Fatal(err)
	}
	if _, err := callAs[ServiceChangeOut](g.svcRig, adminTok, "services.set_source", m{"service": "shop/plain", "image_ref": "ghcr.io/acme/third:1"}); err != nil {
		t.Errorf("a named volume triggered the bind gate: %v", err)
	}
}

// Security probe, now a regression test: a bind path that is a link is refused at save, so a
// live deploy can never record a name that is later retargeted away from the directory its
// container mounts (which would hide that directory from the overlap rule).
func TestRetargetedLinkCannotHideTheMountedPath(t *testing.T) {
	g := newVolRig(t)
	open(t, g.r)
	g.create("shop", "api", nil)
	g.create("shop", "db", nil)
	g.binds.links["/srv/bind/current"] = "/srv/bind/v1"
	if _, err := g.set("shop/db", bind("/srv/bind/current", "/data", false)); err == nil || !strings.Contains(err.Error(), "not a real path") {
		t.Fatalf("db saved a bind through a link: %v", err)
	}
	// The real path is what is recorded and mounted; api's overlapping bind is refused whatever the link does.
	if _, err := g.set("shop/db", bind("/srv/bind/v1", "/data", false)); err != nil {
		t.Fatal(err)
	}
	g.binds.links["/srv/bind/current"] = "/srv/bind/v2"
	g.wantOverlap("inside db's real directory", "shop/api", bind("/srv/bind/v1/sub", "/a", true))
}

// A deploy of another tag (services.deploy with image_ref) is an image change too: for a
// service with a bind mount it needs fresh two-factor and no token (security probe, now
// a regression test).
func TestDeployWithAnImageRefGoesThroughTheBindGate(t *testing.T) {
	b, l := &fakeBinds{links: map[string]string{}}, &fakeLister{}
	sg := newSvcRig(t, withJobs, func(d *ServiceDeps) { d.Binds, d.Containers = b, l })
	g := &volRig{svcRig: sg, binds: b, list: l}
	g.create("shop", "api", nil)
	if _, err := g.set("shop/api", bind("/srv/bind/a", "/a", false)); err != nil {
		t.Fatal(err)
	}
	if _, err := callAs[any](g.svcRig, writeTok, "services.deploy", m{"service": "shop/api", "image_ref": "nginx:1.28"}); !errors.Is(err, actions.ErrDenied) {
		t.Errorf("a write token queued a deploy of another tag of a service with a bind mount: %v", err)
	}
	if got := g.get("shop/api"); got.ImageRef != "nginx:1.27" {
		t.Errorf("the image changed to %s", got.ImageRef)
	}
	// The same image is fine for the token (a plain deploy changes nothing).
	if _, err := callAs[any](g.svcRig, writeTok, "services.deploy", m{"service": "shop/api"}); err != nil {
		t.Errorf("a plain deploy: %v", err)
	}
}

// A deploy that has just ended (a failed candidate whose container may be kept for the
// resync and not yet listed) still counts for five minutes; an old one does not.
func TestJustFinishedDeployStillCountsForTheOverlapRule(t *testing.T) {
	g := newVolRig(t)
	open(t, g.r)
	g.create("shop", "api", nil)
	g.create("shop", "db", nil)
	d := g.deployWithBinds("db", "failed", "/srv/bind/just/data")
	mustExec(t, g.st, `UPDATE deploys SET finished_at = ? WHERE id = ?`, jobs.FormatTime(g.clk.Now().Add(-time.Minute)), d)
	g.wantOverlap("a deploy that ended a minute ago", "shop/api", bind("/srv/bind/just", "/a", true))
	d2 := g.deployWithBinds("db", "failed", "/srv/bind/old/data")
	mustExec(t, g.st, `UPDATE deploys SET finished_at = ? WHERE id = ?`, jobs.FormatTime(g.clk.Now().Add(-time.Hour)), d2)
	if _, err := g.set("shop/api", bind("/srv/bind/old", "/a", true)); err != nil {
		t.Errorf("a deploy that ended an hour ago counted: %v", err)
	}
}
