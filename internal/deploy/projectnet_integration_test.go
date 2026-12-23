//go:build integration

package deploy

import (
	"context"
	"crypto/rand"
	"fmt"
	"net/netip"
	"os"
	"os/exec"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/actions"
	"github.com/Docker-Hunterpedia/serverdock/internal/agent/dockerapi"
	"github.com/Docker-Hunterpedia/serverdock/internal/jobs"
	"github.com/Docker-Hunterpedia/serverdock/internal/policy"
)

// itPool is a /23 (two project networks) in 10.251.0.0/16 that no Docker network uses:
// the integration packages run side by side on one daemon, and none of them may pick
// another's project range.
func itPool(t *testing.T) netip.Prefix {
	t.Helper()
	used := subnetsOfNetworks(strings.Fields(itDocker(t, "network", "ls", "-q")))
	for i := 0; i < 80; i++ {
		b := make([]byte, 1)
		_, _ = rand.Read(b)
		cand := netip.PrefixFrom(netip.AddrFrom4([4]byte{10, 251, b[0] &^ 1, 0}), 23)
		if !strings.Contains(used, fmt.Sprintf("10.251.%d.", b[0]&^1)) && !strings.Contains(used, fmt.Sprintf("10.251.%d.", b[0]|1)) {
			return cand
		}
	}
	t.Skip("no free test pool")
	return netip.Prefix{}
}

// itProjectNets turns the project networks on in an itRunner's configuration (the real
// agent ops, the real Docker, a private pool).
func itProjectNets(t *testing.T, g *switchRig, pool netip.Prefix) func(*RunnerConfig) {
	t.Helper()
	sock := os.Getenv("DOCKER_SOCK")
	if sock == "" {
		sock = dockerapi.DefaultSocket
	}
	docker := dockerapi.New(sock)
	t.Cleanup(docker.Close)
	return func(c *RunnerConfig) {
		c.Projects = NewProjectNets(ProjectNetsConfig{DB: c.DB, Instance: g.inst, Ops: c.Ops.(ProjectNetOps), Docker: docker, Pool: pool})
	}
}

// deployService queues and runs a deploy of a service of the runner's store.
func (x *itRunner) deployService(t *testing.T, svc int64, s Snapshot) (int64, error) {
	t.Helper()
	raw, _ := s.Marshal()
	out, err := x.js.EnqueueDeploy(context.Background(), jobs.NewDeploy{ServiceID: svc, Kind: "deploy", Snapshot: raw, Settings: s.Settings(),
		Actor: jobs.ActorOf(actions.TokenActor("1", actions.RoleAdmin, actions.ScopeWrite))})
	if err != nil {
		t.Fatal(err)
	}
	j, ok, err := x.js.Pick(context.Background(), "it-boot")
	if err != nil || !ok || j.ID != out.JobID {
		t.Fatalf("pick: %v %v", ok, err)
	}
	_, runErr := x.r.runDeploy(x.g.ctx, actions.Call{}, j.ID)
	state, text := jobs.StateSucceeded, ""
	if runErr != nil {
		state, text = jobs.StateFailed, runErr.Error()
	}
	if err := x.js.Finish(context.Background(), j.ID, state, text); err != nil {
		t.Fatalf("finish: %v", err)
	}
	return out.DeployID, runErr
}

func itPeerSnapshot(ref, healthPath string, timeoutS int) Snapshot {
	return Snapshot{V: SnapshotVersion, ImageRef: ref, ContainerPort: 8080, Health: SnapHealth{Kind: "http", Path: healthPath, TimeoutS: timeoutS, Passes: 1},
		Strategy: "blue_green", DrainS: 10, StopGraceS: 1}
}

func (x *itRunner) containerOf(t *testing.T, d int64) string {
	t.Helper()
	ids := x.idsOfDeploy(t, d)
	if len(ids) != 1 {
		t.Fatalf("deploy %d has %d containers", d, len(ids))
	}
	return ids[0]
}

// itRun runs a one-shot client container attached to the given networks (the first at
// create, the others joined before it starts) and returns its output and whether it
// succeeded. dnsSearch simulates a host with a search domain.
func itRun(t *testing.T, image, dnsSearch string, networks []string, argv ...string) (string, bool) {
	t.Helper()
	name := fmt.Sprintf("sd-it-client-%d", time.Now().UnixNano())
	args := []string{"create", "--name", name, "--network", networks[0]}
	if dnsSearch != "" {
		args = append(args, "--dns-search", dnsSearch)
	}
	args = append(args, image)
	args = append(args, argv...)
	if out, err := exec.Command("docker", args...).CombinedOutput(); err != nil {
		t.Fatalf("docker %v: %v %s", args, err, out)
	}
	defer exec.Command("docker", "rm", "-f", name).Run()
	for _, n := range networks[1:] {
		if out, err := exec.Command("docker", "network", "connect", n, name).CombinedOutput(); err != nil {
			t.Fatalf("connect %s: %v %s", n, err, out)
		}
	}
	out, err := exec.Command("docker", "start", "-a", name).CombinedOutput()
	return strings.TrimSpace(string(out)), err == nil
}

// A candidate reaches its peers BY NAME while its own health gate runs: web's health
// path makes the app fetch http://db:8080 from inside the container, so it can be
// healthy only if the name resolves and db answers. A name that does not resolve fails
// the gate, and the candidate is removed.
func TestCandidateReachesPeersByNameDuringItsHealthGate(t *testing.T) {
	g, ref := newSwitchRig(t)
	pool := itPool(t)
	x := newITRunner(t, g, itProjectNets(t, g, pool))
	db := addServiceTo(t, x.st, 1, "db")
	mustExec(t, x.st, `UPDATE services SET container_port = 8080 WHERE id IN (?, ?)`, x.svc, db)

	dDB, err := x.deployService(t, db, itPeerSnapshot(ref, "/cgi-bin/id", 30))
	if err != nil {
		t.Fatalf("db: %v", err)
	}
	dbBody := "app-" + x.containerOf(t, dDB)[:12]
	// web's gate: /cgi-bin/peer?name=db must answer 200 from inside web's container.
	dWeb, err := x.deployService(t, x.svc, itPeerSnapshot(ref, "/cgi-bin/peer?name=db", 30))
	if err != nil {
		status, code, reason, _ := x.row(t, dWeb)
		t.Fatalf("web's health gate could not reach db by name: %v / %s %s %q", err, status, code, reason)
	}
	webID := x.containerOf(t, dWeb)
	ip := x.ipOf(t, dWeb)
	if code, body := itHTTP(t, "GET", "http://"+ip+":8080/cgi-bin/peer?name=db", ""); code != 200 || body != dbBody {
		t.Errorf("web asked for db: %d %q, want 200 %q", code, body, dbBody)
	}
	_ = webID
	// The name that does not exist fails the gate and the candidate goes.
	dBad, err := x.deployService(t, x.svc, itPeerSnapshot(ref, "/cgi-bin/peer?name=nosuchservice", 5))
	if err == nil {
		t.Fatal("a candidate that cannot resolve its peer became healthy")
	}
	if status, code, _, _ := x.row(t, dBad); status != "failed" || code != CodeHealthTimeout {
		t.Errorf("the failing deploy: %s %s", status, code)
	}
	if x.containersOfDeploy(t, dBad) != 0 {
		t.Error("the failed candidate was left behind")
	}
}

// Two services of a project resolve and reach each other by name, from the app's own
// libc and from a musl and a glibc client that is on both networks, WITHOUT --dns-search:
// the clients carry a search domain, as a host's search list would be inherited.
func TestServicesResolveEachOtherByName(t *testing.T) {
	g, ref := newSwitchRig(t)
	pool := itPool(t)
	x := newITRunner(t, g, itProjectNets(t, g, pool))
	db := addServiceTo(t, x.st, 1, "db")
	mustExec(t, x.st, `UPDATE services SET container_port = 8080 WHERE id IN (?, ?)`, x.svc, db)
	dDB, err := x.deployService(t, db, itPeerSnapshot(ref, "/cgi-bin/id", 30))
	if err != nil {
		t.Fatal(err)
	}
	dWeb, err := x.deployService(t, x.svc, itPeerSnapshot(ref, "/cgi-bin/id", 30))
	if err != nil {
		t.Fatal(err)
	}
	dbBody, webBody := "app-"+x.containerOf(t, dDB)[:12], "app-"+x.containerOf(t, dWeb)[:12]
	// The services' own resolver (busybox on glibc) both ways.
	if code, body := itHTTP(t, "GET", "http://"+x.ipOf(t, dWeb)+":8080/cgi-bin/peer?name=db", ""); code != 200 || body != dbBody {
		t.Errorf("web to db: %d %q, want %q", code, body, dbBody)
	}
	if code, body := itHTTP(t, "GET", "http://"+x.ipOf(t, dDB)+":8080/cgi-bin/peer?name=web", ""); code != 200 || body != webBody {
		t.Errorf("db to web: %d %q, want %q", code, body, webBody)
	}
	// A client of each libc, on the app network and the project network, with a search domain.
	proj := policy.ProjectNetworkName(g.inst, 1)
	for _, image := range []string{"busybox:musl", "busybox:glibc"} {
		for name, want := range map[string]string{"db": dbBody, "web": webBody} {
			out, ok := itRun(t, image, "example.invalid", []string{g.netName, proj}, "wget", "-q", "-T", "5", "-O-", "http://"+name+":8080/cgi-bin/id")
			if !ok || strings.TrimSpace(out) != want {
				t.Errorf("%s client resolving %s: ok=%v %q, want %q", image, name, ok, out, want)
			}
		}
	}
}

// Another project cannot resolve a service by name or reach it at either of its
// addresses (its app-network address, which enable_icc=false closes, and its project
// address, on a bridge the other project is not on). A client of the SAME project reaches
// the project address and the name: the control that keeps the test from passing vacuously.
func TestOtherProjectsCannotResolveOrReach(t *testing.T) {
	g, ref := newSwitchRig(t)
	pool := itPool(t)
	x := newITRunner(t, g, itProjectNets(t, g, pool))
	p2 := addProject(t, x.st, "other")
	db := addServiceTo(t, x.st, 1, "db")
	svc2 := addServiceTo(t, x.st, p2, "api")
	mustExec(t, x.st, `UPDATE services SET container_port = 8080 WHERE id IN (?, ?, ?)`, x.svc, db, svc2)
	dDB, err := x.deployService(t, db, itPeerSnapshot(ref, "/cgi-bin/id", 30))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := x.deployService(t, svc2, itPeerSnapshot(ref, "/cgi-bin/id", 30)); err != nil {
		t.Fatal(err)
	}
	dbID := x.containerOf(t, dDB)
	proj1, proj2 := policy.ProjectNetworkName(g.inst, 1), policy.ProjectNetworkName(g.inst, p2)
	addrOn := func(net string) string {
		return itDocker(t, "inspect", "-f", fmt.Sprintf(`{{(index .NetworkSettings.Networks %q).IPAddress}}`, net), dbID)
	}
	appAddr, projAddr := addrOn(g.netName), addrOn(proj1)
	if appAddr == "" || projAddr == "" {
		t.Fatalf("db addresses: app %q project %q", appAddr, projAddr)
	}
	body := "app-" + dbID[:12]
	fetch := func(networks []string, host string) (string, bool) {
		return itRun(t, "busybox:glibc", "", networks, "wget", "-q", "-T", "3", "-O-", "http://"+host+":8080/cgi-bin/id")
	}
	// The control: a client of db's own project, by name and at the project address.
	same := []string{g.netName, proj1}
	for _, host := range []string{"db", projAddr} {
		if out, ok := fetch(same, host); !ok || out != body {
			t.Fatalf("control: a client of the same project reaching %s: ok=%v %q", host, ok, out)
		}
	}
	// The other project's client (on the app network and its own project network).
	other := []string{g.netName, proj2}
	for what, host := range map[string]string{"the name": "db", "the project address": projAddr, "the app-network address": appAddr} {
		if out, ok := fetch(other, host); ok {
			t.Errorf("a client of another project reached db by %s (%s): %q", what, host, out)
		}
	}
}

// Blue-green: while the candidate lives, the name resolves to both versions; after an
// unhealthy candidate is removed it resolves to the old version only (a removed
// candidate never stays resolvable).
func TestUnhealthyCandidateLeavesTheNameWhenRemoved(t *testing.T) {
	g, ref := newSwitchRig(t)
	pool := itPool(t)
	x := newITRunner(t, g, itProjectNets(t, g, pool))
	db := addServiceTo(t, x.st, 1, "db")
	mustExec(t, x.st, `UPDATE services SET container_port = 8080 WHERE id IN (?, ?)`, x.svc, db)
	dOld, err := x.deployService(t, db, itPeerSnapshot(ref, "/cgi-bin/id", 30))
	if err != nil {
		t.Fatal(err)
	}
	// The observer lives on the project network and asks for every address of "db".
	proj := policy.ProjectNetworkName(g.inst, 1)
	obs := fmt.Sprintf("sd-it-observer-%d", time.Now().UnixNano())
	itDocker(t, "run", "-d", "--name", obs, "--network", proj, "busybox:glibc", "sleep", "300")
	t.Cleanup(func() { exec.Command("docker", "rm", "-f", obs).Run() })
	addrs := func() map[string]bool {
		out, err := exec.Command("docker", "exec", obs, "nslookup", "db.").CombinedOutput()
		set := map[string]bool{}
		if err != nil {
			return set
		}
		inAnswer := false
		for _, l := range strings.Split(string(out), "\n") {
			l = strings.TrimSpace(l)
			if strings.HasPrefix(l, "Name:") {
				inAnswer = true
				continue
			}
			if inAnswer && strings.HasPrefix(l, "Address") {
				if f := strings.Fields(l); len(f) >= 2 {
					set[f[len(f)-1]] = true
				}
			}
		}
		return set
	}
	oldID := x.containerOf(t, dOld)
	oldAddr := itDocker(t, "inspect", "-f", fmt.Sprintf(`{{(index .NetworkSettings.Networks %q).IPAddress}}`, proj), oldID)
	if got := addrs(); len(got) != 1 || !got[oldAddr] {
		t.Fatalf("before the deploy db resolves to %v, want only %s", got, oldAddr)
	}
	var mu sync.Mutex
	most := 0
	stop := make(chan struct{})
	done := make(chan struct{})
	go func() {
		defer close(done)
		for {
			select {
			case <-stop:
				return
			default:
			}
			n := len(addrs())
			mu.Lock()
			most = max(most, n)
			mu.Unlock()
			time.Sleep(50 * time.Millisecond)
		}
	}()
	dBad, err := x.deployService(t, db, itPeerSnapshot(ref, "/definitely-not-here", 6))
	close(stop)
	<-done
	if err == nil {
		t.Fatal("the unhealthy candidate was accepted")
	}
	if x.containersOfDeploy(t, dBad) != 0 {
		t.Fatal("the candidate is still there")
	}
	mu.Lock()
	peak := most
	mu.Unlock()
	if peak < 2 {
		t.Errorf("during the gate db resolved to at most %d address(es): the candidate's name never answered", peak)
	}
	if got := addrs(); len(got) != 1 || !got[oldAddr] {
		t.Errorf("after the candidate was removed db resolves to %v, want only %s", got, oldAddr)
	}
}

// A project network that is removed after the check stage's ensure (a prune, or someone
// by hand) is ensured again ONCE at create: the real agent inspects it, answers with its
// own "project network does not exist", and the deploy still ends live on the network.
func TestRealDaemonNetworkRemovedBeforeCreateIsEnsuredAgain(t *testing.T) {
	g, ref := newSwitchRig(t)
	pool := itPool(t)
	x := newITRunner(t, g, itProjectNets(t, g, pool))
	mustExec(t, x.st, `UPDATE services SET container_port = 8080 WHERE id = ?`, x.svc)
	proj := policy.ProjectNetworkName(g.inst, 1)
	var once sync.Once
	x.cc.onOp = func(op string) {
		if op == "container_create" {
			once.Do(func() { itDocker(t, "network", "rm", proj) }) // nothing is on it yet
		}
	}
	d, err := x.deployService(t, x.svc, itPeerSnapshot(ref, "/cgi-bin/id", 30))
	if err != nil {
		status, code, reason, _ := x.row(t, d)
		t.Fatalf("%v / %s %s %q", err, status, code, reason)
	}
	if n := x.cc.n("project_network_ensure"); n != 2 {
		t.Errorf("%d project_network_ensure calls, want 2 (the check stage's and the one after the miss)", n)
	}
	if n := x.cc.n("container_create"); n != 2 {
		t.Errorf("%d container_create calls, want 2", n)
	}
	id := x.containerOf(t, d)
	if out := itDocker(t, "inspect", "-f", fmt.Sprintf(`{{(index .NetworkSettings.Networks %q).Aliases}}`, proj), id); !strings.Contains(out, "web") {
		t.Errorf("the container's aliases on the project network: %s", out)
	}
}

// A stop-first deploy whose create fails (a foreign container holds the name the
// candidate would take) after the old version was stopped for the gap: the old
// container is started again and still has BOTH its endpoints, the project network's
// with its alias included (a stopped container keeps its endpoints), and its name still
// resolves for a peer.
func TestRestoredOldContainerKeepsItsProjectEndpoint(t *testing.T) {
	g, ref := newSwitchRig(t)
	pool := itPool(t)
	x := newITRunner(t, g, itProjectNets(t, g, pool))
	mustExec(t, x.st, `UPDATE services SET container_port = 8080, stop_grace_s = 1 WHERE id = ?`, x.svc)
	proj := policy.ProjectNetworkName(g.inst, 1)
	snap := Snapshot{V: SnapshotVersion, ImageRef: ref, ContainerPort: 8080, Health: SnapHealth{Kind: "http", Path: "/cgi-bin/id", TimeoutS: 30, Passes: 1},
		Strategy: "stop_first", DrainS: 10, StopGraceS: 1}
	d1, err := x.deployService(t, x.svc, snap)
	if err != nil {
		t.Fatal(err)
	}
	oldID := x.containerOf(t, d1)
	// The second deploy: when its create is about to be sent, a foreign container takes the candidate's name.
	var once sync.Once
	x.cc.onOp = func(op string) {
		if op != "container_create" {
			return
		}
		once.Do(func() {
			var id int64
			if err := x.st.R.QueryRow(`SELECT id FROM deploys WHERE status = 'running'`).Scan(&id); err != nil {
				t.Errorf("the running deploy: %v", err)
				return
			}
			name := fmt.Sprintf("sd-p-web-d%d-a1", id)
			itDocker(t, "create", "--name", name, "busybox:glibc", "true")
			t.Cleanup(func() { exec.Command("docker", "rm", "-f", name).Run() })
		})
	}
	d2, err := x.deployService(t, x.svc, snap)
	if err == nil {
		t.Fatal("the deploy succeeded although its name was taken")
	}
	status, code, reason, appSafe := x.row(t, d2)
	if status != "failed" || code != CodeNameConflict || appSafe != AppSafeYes {
		t.Fatalf("the failed deploy: %s %s %q app_safe=%s", status, code, reason, appSafe)
	}
	if out := itDocker(t, "inspect", "-f", "{{.State.Running}}", oldID); out != "true" {
		t.Fatalf("the old container is not running again: %s", out)
	}
	nets := itDocker(t, "inspect", "-f", `{{range $k, $v := .NetworkSettings.Networks}}{{$k}} {{end}}`, oldID)
	if !strings.Contains(nets, proj) || !strings.Contains(nets, g.netName) {
		t.Errorf("the restored container's networks: %q, want both %s and %s", nets, g.netName, proj)
	}
	if out := itDocker(t, "inspect", "-f", fmt.Sprintf(`{{(index .NetworkSettings.Networks %q).Aliases}}`, proj), oldID); !strings.Contains(out, "web") {
		t.Errorf("its alias on the project network: %s", out)
	}
	// A peer still resolves it by name.
	if out, ok := itRun(t, "busybox:glibc", "", []string{g.netName, proj}, "wget", "-q", "-T", "5", "-O-", "http://web:8080/cgi-bin/id"); !ok || out != "app-"+oldID[:12] {
		t.Errorf("a peer reaching the restored version by name: ok=%v %q", ok, out)
	}
}
