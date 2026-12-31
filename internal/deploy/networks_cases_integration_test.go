//go:build integration

package deploy

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"os"
	"os/exec"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/actions"
	"github.com/Docker-Hunterpedia/serverdock/internal/agent"
	"github.com/Docker-Hunterpedia/serverdock/internal/agent/dockerapi"
	"github.com/Docker-Hunterpedia/serverdock/internal/agentops"
	"github.com/Docker-Hunterpedia/serverdock/internal/hub"
	"github.com/Docker-Hunterpedia/serverdock/internal/hub/hubtest"
	"github.com/Docker-Hunterpedia/serverdock/internal/jobs"
	"github.com/Docker-Hunterpedia/serverdock/internal/policy"
	"github.com/Docker-Hunterpedia/serverdock/internal/redact"
)

// The cases of plan 0053's systems review, on real containers.

// separate puts web with api and api with db, on two own networks: web and db are apart.
func (n *isoRig) separate() map[string]string {
	n.t.Helper()
	n.call("networks.save", map[string]any{"project": "p", "create": []map[string]any{
		{"name": "front", "services": []string{"web", "api"}}, {"name": "back", "services": []string{"api", "db"}}}})
	return map[string]string{"p/web>p/api": "api", "p/api>p/web": "web", "p/api>p/db": "db", "p/db>p/api": "api"}
}

func (n *isoRig) offline(service string) {
	n.t.Helper()
	n.call("networks.save", map[string]any{"project": "p", "internet": []map[string]any{{"service": service, "on": false}}})
}

// listener stands for "outside": it listens on this machine's own address, beyond the bridge
// of a container that has no way out. It returns the URL.
func listener(t *testing.T) string {
	t.Helper()
	outside := hostAddress(t)
	l, err := net.Listen("tcp4", "0.0.0.0:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { l.Close() })
	go func() {
		for {
			c, err := l.Accept()
			if err != nil {
				return
			}
			_, _ = io.WriteString(c, "HTTP/1.0 200 OK\r\n\r\noutside\n")
			_ = c.(*net.TCPConn).CloseWrite()
			time.AfterFunc(time.Second, func() { c.Close() })
		}
	}()
	_, port, _ := net.SplitHostPort(l.Addr().String())
	return "http://" + outside + ":" + port + "/"
}

func reaches8(container, url string) bool {
	b, err := exec.Command("docker", "exec", container, "wget", "-q", "-T", "2", "-O-", url).Output()
	return err == nil && strings.TrimSpace(string(b)) == "outside"
}

// A new version that never gets healthy, stop-first: the old one is started again with the
// separation and without internet.
func TestNetworksStopFirstRestoresTheOldVersionAsItWas(t *testing.T) {
	n := newIsoRig(t)
	url := listener(t)
	separated := n.separate()
	n.offline("db")
	ref := os.Getenv("SD_TEST_APP_IMAGE")
	for _, name := range []string{"p/db", "p/web"} {
		old := n.container(name)
		if name == "p/web" && !reaches8(old, url) {
			t.Skip("a container cannot reach this machine's address")
		}
		bad := itPeerSnapshot(ref, "/no/such/page", 6)
		bad.Strategy = "stop_first"
		if _, err := n.x.deployService(t, n.svc[name], bad); err == nil {
			t.Fatalf("%s: the deploy did not fail", name)
		}
		if got := n.container(name); got != old || itDocker(t, "inspect", "-f", "{{.State.Running}}", old) != "true" {
			t.Fatalf("%s: the old version was not restored", name)
		}
	}
	time.Sleep(time.Second)
	n.matrix("after two failed stop-first deploys", separated)
	if reaches8(n.container("p/db"), url) {
		t.Error("the restored app without internet reaches outside")
	}
}

// Networks removed by hand while the app is stopped are made again at Start.
func TestNetworksRemovedByHandAreMadeAgainAtStart(t *testing.T) {
	n := newIsoRig(t)
	url := listener(t)
	separated := n.separate()
	n.offline("db")
	db := n.container("p/db")
	itDocker(t, "stop", "-t", "1", db)
	removed := 0
	for _, name := range strings.Fields(itDocker(t, "network", "ls", "--format", "{{.Name}}", "--filter", "label=serverdock.instance="+n.x.g.inst)) {
		_, own := policy.ParseOwnNetworkName(n.x.g.inst, name)
		if name != policy.OffNetworkName(n.x.g.inst) && !(own && strings.Contains(itDocker(t, "inspect", "-f", "{{range $n, $v := .NetworkSettings.Networks}}{{$n}} {{end}}", db)+" ", name+" ")) {
			continue
		}
		// The others on it are taken off first, as a person would have to.
		for _, c := range strings.Fields(itDocker(t, "network", "inspect", "-f", "{{range $id, $v := .Containers}}{{$id}} {{end}}", name)) {
			itDocker(t, "network", "disconnect", name, c)
		}
		itDocker(t, "network", "rm", name)
		removed++
	}
	if removed != 2 {
		t.Fatalf("removed %d networks, want the own one and the one without internet", removed)
	}
	if err := n.ops.ContainerStart(context.Background(), db); err != nil {
		t.Fatalf("start: %v", err)
	}
	// api lost its endpoint by hand too; a repair brings it back.
	n.nets.Repair(context.Background(), "")
	time.Sleep(time.Second)
	n.matrix("made again", separated)
	if reaches8(db, url) {
		t.Error("the app without internet reaches outside")
	}
}

// The commands around a deploy and a scheduled command of an app without internet have no
// way out from their first instruction.
func TestNetworksCommandsOfAnOfflineAppHaveNoWayOut(t *testing.T) {
	n := newIsoRig(t)
	url := listener(t)
	ref := os.Getenv("SD_TEST_APP_IMAGE")
	// Fails when it reaches outside.
	cmd := []string{"/bin/sh", "-c", "if wget -q -T 2 -O- " + url + "; then exit 1; fi; echo no way out"}
	deploy := func() error {
		s := itPeerSnapshot(ref, "/cgi-bin/id", 30)
		s.Before = &DeployCommand{Command: cmd, TimeoutS: 60}
		s.After = &DeployCommand{Command: cmd, TimeoutS: 60}
		d, err := n.x.deployService(t, n.svc["p/db"], s)
		if err == nil {
			n.deploy["p/db"] = d
		}
		return err
	}
	if !reaches8(n.container("p/db"), url) {
		t.Skip("a container cannot reach this machine's address")
	}
	if err := deploy(); err == nil {
		t.Fatal("with internet the command does not reach outside, so the test proves nothing")
	}
	n.offline("db")
	if err := deploy(); err != nil {
		t.Fatalf("offline: %v", err)
	}
	var after int
	if err := n.x.st.R.QueryRow(`SELECT count(*) FROM task_runs WHERE service_id = ? AND kind IN (?, ?) AND state = ?`, n.svc["p/db"], TaskBefore, TaskAfter, TaskSucceeded).Scan(&after); err != nil || after != 2 {
		t.Errorf("%d commands succeeded %v", after, err)
	}
	img, err := n.x.cl.ImageInspect(n.x.g.ctx, ref, false)
	if err != nil {
		t.Fatal(err)
	}
	mustExec(t, n.x.st, `INSERT INTO cron_jobs(id, service_id, name, schedule, timezone, command_json, timeout_s, enabled, next_at, created_at, updated_at) VALUES (1, ?, 'out', '0 3 * * *', 'UTC', '["x"]', 60, 0, NULL, 1, 1)`, n.svc["p/db"])
	e := n.x.r.runTask(n.x.g.ctx, taskSpec{Service: n.svc["p/db"], Kind: TaskCron, Cron: 1, Command: cmd, Timeout: time.Minute, Redact: redact.New(),
		In: CreateInput{ProjectName: "p", ServiceName: "db", ProjectID: 1, ServiceID: n.svc["p/db"], DeployID: n.deploy["p/db"], Instance: n.x.g.inst,
			ImageID: img.ID, Network: n.x.g.netName, Subnet: n.x.g.subnet, NoNewPrivileges: true}})
	if e.State != TaskSucceeded || !strings.Contains(e.Output, "no way out") {
		t.Errorf("scheduled: %+v", e)
	}
}

// cutOps is a ServerDock that stops in the middle: from phase on nothing more is asked.
type cutOps struct {
	NetOps
	phase string
}

func (o cutOps) NetworkApply(ctx context.Context, a agentops.NetworkApplyArgs) (agentops.NetworkApplyResult, error) {
	if o.phase == "" || a.Phase == o.phase {
		return agentops.NetworkApplyResult{}, errors.New("ServerDock was stopped")
	}
	return o.NetOps.NetworkApply(ctx, a)
}

// Stopped between saving and applying, and between connecting and disconnecting: the next
// start of ServerDock finishes it.
func TestNetworksAHalfAppliedChangeIsFinishedAfterARestart(t *testing.T) {
	for phase, what := range map[string]string{"": "saved, nothing applied", agentops.PhaseDisconnect: "connected, not disconnected"} {
		t.Run(what, func(t *testing.T) {
			n := newIsoRig(t)
			log := slog.New(slog.NewTextHandler(io.Discard, nil))
			host := n.nets.cfg.Host
			n.nets.cfg.Host = func(ctx context.Context, server string) (NetHost, error) {
				h, err := host(ctx, server)
				h.Ops = cutOps{h.Ops, phase}
				return h, err
			}
			in := `{"project":"p","create":[{"name":"front","services":["web","api"]},{"name":"back","services":["api","db"]}]}`
			var confirm []string
			for range 2 {
				raw := in
				if confirm != nil {
					b, _ := json.Marshal(confirm)
					raw = strings.TrimSuffix(in, "}") + `,"confirm":` + string(b) + "}"
				}
				_, err := n.x.reg.Invoke(context.Background(), n.admin, "networks.save", []byte(raw), actions.Options{})
				var ue *actions.UserError
				if errors.As(err, &ue) && ue.Code == codeConfirmReach {
					confirm = ue.Names
					continue
				}
				if err != nil {
					t.Fatal(err)
				}
				break
			}
			if _, ok := isoFetch(n.container("p/web"), "db"); !ok {
				t.Fatal("the change went through although ServerDock stopped")
			}
			var pending int
			if err := n.x.st.R.QueryRow(`SELECT count(*) FROM services WHERE network_rev <> network_applied_rev`).Scan(&pending); err != nil || pending == 0 {
				t.Fatalf("shown as applied: %d %v", pending, err)
			}
			again := NewNets(NetsConfig{DB: n.x.st, Log: log, Host: host})
			again.Repair(context.Background(), "")
			n.matrix(what+", after the restart", map[string]string{"p/web>p/api": "api", "p/api>p/web": "web", "p/api>p/db": "db", "p/db>p/api": "api"})
		})
	}
}

// A pooler goes where its database goes.
func TestNetworksAPoolerFollowsItsDatabaseApart(t *testing.T) {
	n := newIsoRig(t)
	// api stands for db's pooler: the networks read only these rows.
	mustExec(t, n.x.st, `INSERT INTO databases(service_id, engine, db_name, db_user, created_at) VALUES (?, 'postgres', 'app', 'app', 'x')`, n.svc["p/db"])
	mustExec(t, n.x.st, `INSERT INTO db_poolers(service_id, database_id, mode, pool_size, max_clients, created_at) VALUES (?, ?, 'transaction', 10, 100, 'x')`, n.svc["p/api"], n.svc["p/db"])
	n.call("networks.save", map[string]any{"project": "p", "create": []map[string]any{{"name": "back", "services": []string{"db"}}}})
	n.matrix("database apart with its pooler", map[string]string{"p/api>p/db": "db", "p/db>p/api": "api"})
}

// A new environment of a separated project is separated the same way, and no nearer to
// production.
func TestNetworksAnEnvironmentOfASeparatedProject(t *testing.T) { copyOfASeparatedProject(t, false) }

// The same for a preview, which also never joins a shared network. The row that makes the
// copy a preview is written here; the webhook that writes it is tested in package previews.
func TestNetworksAPreviewOfASeparatedProject(t *testing.T) { copyOfASeparatedProject(t, true) }

func copyOfASeparatedProject(t *testing.T, preview bool) {
	n := newIsoRig(t)
	n.separate()
	n.offline("db")
	url := listener(t)
	sched, err := jobs.NewScheduler(jobs.Config{Store: n.x.js, Run: func(context.Context, jobs.Job) error { return nil }})
	if err != nil {
		t.Fatal(err)
	}
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	box := testBox(t, 7)
	n.x.r.cfg.Box = box
	n.x.r.cfg.Secrets = (&Secrets{DB: n.x.st, Box: box}).For
	RegisterServiceActions(n.x.reg, ServiceDeps{DB: n.x.st, Routes: n.x.rt, Jobs: sched, Box: box, Log: log})
	RegisterEnvActions(n.x.reg, EnvDeps{DB: n.x.st, Box: box, Log: log})
	mustExec(t, n.x.st, `UPDATE services SET image_ref = ?`, os.Getenv("SD_TEST_APP_IMAGE"))
	mustExec(t, n.x.st, `UPDATE services SET health_kind = 'tcp'`)
	if _, err := n.x.reg.Invoke(context.Background(), adminActor(), "environments.create", []byte(`{"project":"p","name":"staging","secrets":"copy"}`), actions.Options{}); err != nil {
		t.Fatal(err)
	}
	if preview {
		mustExec(t, n.x.st, `INSERT INTO previews(base_project, number, project_id, state, fork, head_ref, head_sha, event_at, provider, status_host, status_repo, expires_at, created_at, updated_at)
			SELECT 'p', 7, id, 'active', 0, 'change', ?, 'x', 'github', 'github.com', 'example/p', '2999-01-01T00:00:00Z', 'x', 'x' FROM projects WHERE name = 'p-staging'`, strings.Repeat("a", 40))
		m, err := loadNetModel(context.Background(), n.x.st.R, "")
		if err != nil {
			t.Fatal(err)
		}
		seen := 0
		for _, s := range m.services {
			if s.ProjectName == "p-staging" && s.Preview {
				seen++
			}
		}
		if seen != 3 {
			t.Fatalf("%d services of the copy are seen as a preview", seen)
		}
	}
	var shared int
	if err := n.x.st.R.QueryRow(`SELECT count(*) FROM network_members m JOIN networks w ON w.id = m.network_id JOIN services s ON s.id = m.service_id
		JOIN projects p ON p.id = s.project_id WHERE w.project_id IS NULL AND p.name = 'p-staging'`).Scan(&shared); err != nil || shared != 0 {
		t.Fatalf("%d services of the copy are in a shared network %v", shared, err)
	}
	staging := map[string]string{}
	for _, name := range []string{"db", "api", "web"} {
		if _, err := n.x.reg.Invoke(context.Background(), rigWrite, "services.deploy", []byte(`{"service":"p-staging/`+name+`"}`), actions.Options{}); err != nil {
			t.Fatal(err)
		}
		j, ok, err := n.x.js.Pick(context.Background(), "it-boot")
		if err != nil || !ok {
			t.Fatalf("pick: %v %v", ok, err)
		}
		if _, err := n.x.r.runDeploy(n.x.g.ctx, actions.Call{}, j.ID); err != nil {
			t.Fatalf("deploy staging %s: %v", name, err)
		}
		if err := n.x.js.Finish(context.Background(), j.ID, jobs.StateSucceeded, ""); err != nil {
			t.Fatal(err)
		}
		var d int64
		if err := n.x.st.R.QueryRow(`SELECT s.active_deploy_id FROM services s JOIN projects p ON p.id = s.project_id WHERE p.name = 'p-staging' AND s.name = ?`, name).Scan(&d); err != nil {
			t.Fatal(err)
		}
		staging[name] = n.x.containerOf(t, d)
	}
	time.Sleep(time.Second)
	reach := func(from, to, host string) bool {
		body, ok := isoFetch(from, host)
		return ok && body == "app-"+to[:12]
	}
	if !reach(staging["web"], staging["api"], "api") || !reach(staging["api"], staging["db"], "db") {
		t.Error("staging lacks what production has")
	}
	for _, host := range append(n.addresses(staging["db"]), "db", "db.p-staging.internal") {
		if reach(staging["web"], staging["db"], host) {
			t.Errorf("staging's web reaches staging's db at %s", host)
		}
	}
	for _, from := range []string{"web", "api", "db"} {
		for _, to := range []string{"p/web", "p/api", "p/db"} {
			dst := n.container(to)
			for _, host := range n.addresses(dst) {
				if reach(staging[from], dst, host) {
					t.Errorf("staging's %s reaches production's %s at %s", from, to, host)
				}
			}
		}
	}
	if reaches8(staging["web"], url) && reaches8(staging["db"], url) {
		t.Error("staging's copy of an app without internet reaches outside")
	}
	var pending int
	if err := n.x.st.R.QueryRow(`SELECT count(*) FROM services WHERE network_rev <> network_applied_rev`).Scan(&pending); err != nil || pending != 0 {
		t.Errorf("%d services say not applied after a good deploy %v", pending, err)
	}
}

// A connected server: a separation that could not be applied is applied by the sync before
// it starts the stopped container. The "connected server" is this Docker, reached by an
// enrolled agent with the real ops.
func TestNetworksConnectedServerAppliesBeforeItStarts(t *testing.T) {
	n := newIsoRig(t)
	inst := n.x.g.inst
	sock := os.Getenv("DOCKER_SOCK")
	if sock == "" {
		sock = dockerapi.DefaultSocket
	}
	docker := dockerapi.New(sock)
	t.Cleanup(docker.Close)
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	if os.Getenv("SD_TEST_LOG") != "" {
		log = slog.New(slog.NewTextHandler(os.Stderr, nil))
	}

	var ss *ServerSync
	env := hubtest.New(t, hub.WithHooks(hub.Hooks{OnAttach: func(ctx context.Context, s *hub.Session) { ss.OnAttach(ctx, s) },
		OnDetach: func(s *hub.Session) { ss.OnDetach(s) }}))
	st := n.x.st
	// The sync works on the rig's database, the enrollment on the hub's.
	res := NewResolver(ResolverConfig{Hub: env.Hub, Servers: env.Reg, SyncWait: 10 * time.Second})
	nets := NewNets(NetsConfig{DB: st, Log: log, Host: NetHosts{DB: st, Resolver: res, Servers: env.Reg, Log: log}.Host})
	t.Cleanup(nets.Close)
	ss = NewServerSync(SyncConfig{DB: st, Servers: env.Reg, Resolver: res, Locks: &ServiceLocks{}, Slot: env.Hub.SyncSlot, Nets: nets, Log: log})

	old := n.container("p/web")
	// The deploys and projects are now the server's.
	mustExec(t, st, `INSERT INTO servers(name, state, created_at, updated_at) VALUES ('web1', 'pending', 'x', 'x')`)
	// A project never changes server: this one was "made there", which only a test may write.
	mustExec(t, st, `DROP TRIGGER projects_server_fixed`)
	mustExec(t, st, `UPDATE projects SET server_name = 'web1'`)
	mustExec(t, st, `UPDATE deploys SET server_name = 'web1'`)
	// Saved while the server was away: web and db apart, pending.
	mustExec(t, st, `INSERT INTO networks(id, server_name, project_id, name, created_at) VALUES (21, 'web1', 1, 'front', 'x'), (22, 'web1', 1, 'back', 'x')`)
	mustExec(t, st, `INSERT INTO network_members(network_id, service_id) VALUES (21, ?1), (21, ?2), (22, ?2), (22, ?3)`, n.svc["p/web"], n.svc["p/api"], n.svc["p/db"])
	// A stop-first gap: the old web is stopped, a new version that never committed runs.
	d2 := addDeploy(t, st, n.svc["p/web"], 2, "failed", nil)
	mustExec(t, st, `UPDATE deploys SET server_name = 'web1' WHERE id = ?`, d2)
	itDocker(t, "stop", "-t", "1", old)
	labels := []string{"create", "--network", n.x.g.netName, "--cap-drop", "NET_RAW"}
	for k, v := range map[string]string{agentops.LabelManaged: "1", agentops.LabelInstance: inst, agentops.LabelProject: "1",
		agentops.LabelService: strconv.FormatInt(n.svc["p/web"], 10), agentops.LabelDeploy: strconv.FormatInt(d2, 10), agentops.LabelAttempt: "1"} {
		labels = append(labels, "--label", k+"="+v)
	}
	cand := itDocker(t, append(labels, os.Getenv("SD_TEST_APP_IMAGE"))...)
	itDocker(t, "start", cand)

	deps := agentops.Deps{Docker: docker, Instance: inst, CheckCreate: policy.CheckCreateAgent, Log: log, Remote: true,
		DatabaseAccess: func(context.Context) (bool, error) { return false, nil },
		AppSubnet:      func(context.Context) (string, error) { return n.x.g.subnet, nil }}
	ops, err := agentops.Handlers(deps)
	if err != nil {
		t.Fatal(err)
	}
	// What this Docker is asked is real; who it says it is follows the rig's install.
	ops[agent.OpServerInfo] = hubtest.InfoHandler(inst, agent.CapDeploy, agent.CapNetworks)
	ops[agent.OpProxyApply] = func(context.Context, json.RawMessage, *agent.Out) (any, error) {
		return agentops.ApplyResult{Applied: true}, nil
	}
	env.EnrolledAgent(t, "web1", ops, nil)
	s := env.WaitSession(t, "web1", 0)
	select {
	case <-s.Synced():
	case <-time.After(60 * time.Second):
		t.Fatal("no sync")
	}
	for deadline := time.Now().Add(60 * time.Second); s.Syncing(); time.Sleep(50 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("the sync did not end")
		}
	}
	nets.Wait()
	if itDocker(t, "inspect", "-f", "{{.State.Running}}", old) != "true" {
		t.Fatal("the old version was not started")
	}
	time.Sleep(time.Second)
	n.matrix("applied by the sync", map[string]string{"p/web>p/api": "api", "p/api>p/web": "web", "p/api>p/db": "db", "p/db>p/api": "api"})
}

// Two projects each have a "db" and share a network: every name leads to the right one.
func TestNetworksTwoDatabasesOfOneNameInASharedNetwork(t *testing.T) {
	n := newIsoRig(t)
	var other int64
	if err := n.x.st.R.QueryRow(`SELECT id FROM projects WHERE name = 'other'`).Scan(&other); err != nil {
		t.Fatal(err)
	}
	twin := addServiceTo(t, n.x.st, other, "db")
	mustExec(t, n.x.st, `UPDATE services SET container_port = 8080 WHERE id = ?`, twin)
	d, err := n.x.deployService(t, twin, itPeerSnapshot(os.Getenv("SD_TEST_APP_IMAGE"), "/cgi-bin/id", 30))
	if err != nil {
		t.Fatal(err)
	}
	n.call("networks.shared_create", map[string]any{"server": "", "name": "bridge", "members": []map[string]any{
		{"project": "p", "service": "db"}, {"project": "other", "service": "db"}}})
	mine, theirs := n.container("p/db"), n.x.containerOf(t, d)
	for _, c := range []struct{ from, host, want string }{
		{mine, "db.other.internal", theirs}, {theirs, "db.p.internal", mine},
		{n.container("p/web"), "db", mine}, {n.container("other/worker"), "db", theirs},
	} {
		if body, ok := isoFetch(c.from, c.host); !ok || body != "app-"+c.want[:12] {
			t.Errorf("%s from %s: %v %q, want %s", c.host, c.from[:12], ok, body, c.want[:12])
		}
	}
}

// Somebody with a shell joins a container to a network by hand. It reaches what is there, so
// the page must not say that the two are apart.
func TestNetworksAContainerJoinedByHandIsNotPromisedApart(t *testing.T) {
	n := newIsoRig(t)
	n.call("networks.save", map[string]any{"project": "p", "create": []map[string]any{{"name": "back", "services": []string{"db"}}}})
	web, db := n.container("p/web"), n.container("p/db")
	view := func() ProjectNetworksOut {
		res, err := n.x.reg.Invoke(context.Background(), n.admin, "projects.networks", []byte(`{"project":"p"}`), actions.Options{})
		if err != nil {
			t.Fatal(err)
		}
		return res.Out.(ProjectNetworksOut)
	}
	doubt := func(out ProjectNetworksOut, name string) string {
		for _, s := range out.Services {
			if s.Name == name {
				return s.Doubt
			}
		}
		t.Fatalf("no service %s", name)
		return ""
	}
	before := view()
	if d := doubt(before, "web"); d != "" {
		t.Fatalf("in doubt before anything was joined: %s", d)
	}
	back := policy.OwnNetworkName(n.x.g.inst, n.network("back"))
	itDocker(t, "network", "connect", back, web)
	time.Sleep(time.Second)
	at := itDocker(t, "inspect", "-f", fmt.Sprintf(`{{(index .NetworkSettings.Networks %q).IPAddress}}`, back), db)
	if body, ok := isoFetch(web, at); !ok || body != "app-"+db[:12] {
		t.Fatalf("web does not reach db at %s, so there is nothing to warn about: %q", at, body)
	}
	if d := doubt(view(), "web"); !strings.Contains(d, "back") {
		t.Errorf("web reaches db and is not in doubt: %q", d)
	}
}

// Delete project (plan 0051) with networks of its own and a member of a shared one: its own
// networks leave Docker, and the other project keeps running in the shared one.
func TestNetworksDeleteProjectWithItsOwnNetworks(t *testing.T) {
	n := newIsoRig(t)
	n.separate()
	n.call("networks.shared_create", map[string]any{"server": "", "name": "bridge", "members": []map[string]any{
		{"project": "p", "service": "web"}, {"project": "other", "service": "worker"}}})
	own := []int64{n.network("front"), n.network("back")}
	shared := policy.OwnNetworkName(n.x.g.inst, n.network("bridge"))
	worker := n.container("other/worker")
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	sched, err := jobs.NewScheduler(jobs.Config{Store: n.x.js, Run: func(context.Context, jobs.Job) error { return nil }})
	if err != nil {
		t.Fatal(err)
	}
	box := testBox(t, 7)
	RegisterServiceActions(n.x.reg, ServiceDeps{DB: n.x.st, Routes: n.x.rt, Jobs: sched, Box: box, Log: log})
	admin := seedSession(t, &svcRig{t: t, st: n.x.st, reg: n.x.reg}, "netdelete")
	if _, err := n.x.reg.Invoke(n.x.g.ctx, admin, "projects.delete", []byte(`{"project":"p","services":["web","api","db"]}`), actions.Options{Confirm: "p"}); err != nil {
		t.Fatal(err)
	}
	for range 3 {
		j, ok, err := n.x.js.Pick(n.x.g.ctx, "it-boot")
		if err != nil || !ok {
			t.Fatalf("pick: %v %v", ok, err)
		}
		if _, err := n.x.r.runDelete(n.x.g.ctx, actions.Call{}, j.ID); err != nil {
			t.Fatal(err)
		}
		if err := n.x.js.Finish(n.x.g.ctx, j.ID, jobs.StateSucceeded, ""); err != nil {
			t.Fatal(err)
		}
	}
	left := itDocker(t, "network", "ls", "--format", "{{.Name}}", "--filter", "label=serverdock.instance="+n.x.g.inst)
	for _, id := range own {
		if slices.Contains(strings.Fields(left), policy.OwnNetworkName(n.x.g.inst, id)) {
			t.Errorf("an own network of the deleted project is left: %s", left)
		}
	}
	if !slices.Contains(strings.Fields(left), shared) || itDocker(t, "inspect", "-f", "{{.State.Running}}", worker) != "true" {
		t.Errorf("the shared network or the other project's app is gone: %s", left)
	}
}
