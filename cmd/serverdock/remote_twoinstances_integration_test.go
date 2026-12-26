//go:build integration

package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/netip"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/agent"
	"github.com/Docker-Hunterpedia/serverdock/internal/agent/dockerapi"
	"github.com/Docker-Hunterpedia/serverdock/internal/agentops"
	"github.com/Docker-Hunterpedia/serverdock/internal/deploy"
	"github.com/Docker-Hunterpedia/serverdock/internal/hub"
	"github.com/Docker-Hunterpedia/serverdock/internal/hub/hubtest"
	"github.com/Docker-Hunterpedia/serverdock/internal/policy"
	"github.com/Docker-Hunterpedia/serverdock/internal/testbin"
)

// TestIntegrationTwoInstancesOnOneHost (plan 0036 D8, plan 0031 D3): a local install and an agent on one Docker
// daemon never list, stop, remove, start, mount, join or read the logs of each other's containers, networks or
// volumes. Part A runs the hub's own install beside a worker agent; part B runs a second, hostile hub against a
// real agent and sends it every foreign target with otherwise valid requests.
func TestIntegrationTwoInstancesOnOneHost(t *testing.T) {
	r := newRemoteRig(t, rigOpts{})
	const server = "wk1"
	// A worker agent (no proxy), with the Go GC trace on so its live heap can be measured.
	a := r.addAgent(server, false, "GODEBUG=gctrace=1")
	r.waitSynced(server, 60*time.Second)
	hub8, ag8 := r.hubInstance[:8], a.instance[:8]

	// Local service loc/web (a public port, a named volume) and remote rem/web (a named volume).
	pub, relPub := testbin.ReserveAddrs(t, 1)
	_, pp, _ := net.SplitHostPort(pub[0])
	pubPort, _ := strconv.Atoi(pp)
	relPub()
	r.volumeService("loc/web", "", r.localImage, map[string]any{"public_port": pubPort})
	r.volumeService("rem/web", server, r.remoteImage, nil)
	locID, remID := r.serviceID("loc/web"), r.serviceID("rem/web")
	hubCtr := func() ctr { return r.runningOf(r.hubInstance, locID)[0] }
	agCtr := func() ctr { return r.runningOf(a.instance, remID)[0] }
	started := func(id string) string { return r.inspectField(id, "{{.Id}} {{.State.Status}} {{.State.StartedAt}}") }
	loc0, rem0 := started(hubCtr().ID), started(agCtr().ID)

	// 1. Labels, names, subnets, volumes.
	if len(r.runningOf(r.hubInstance, remID)) != 0 || len(r.runningOf(a.instance, locID)) != 0 {
		t.Error("a service's container is on the other install")
	}
	wantVols := map[string]string{"sd-" + hub8 + "-s" + i64s(locID) + "-data": r.hubInstance, "sd-" + ag8 + "-s" + i64s(remID) + "-data": a.instance}
	for v, inst := range wantVols {
		if got := r.docker("volume", "inspect", "-f", `{{index .Labels "serverdock.instance"}}`, v); got != inst {
			t.Errorf("volume %s: instance label %q, want %q", v, got, inst)
		}
	}
	var prefixes []netip.Prefix
	for _, n := range strings.Split(r.docker("network", "ls", "--format", `{{.Name}} {{.Label "serverdock.instance"}}`), "\n") {
		f := strings.Fields(n)
		if len(f) == 0 || !strings.HasPrefix(f[0], "serverdock-") {
			continue
		}
		for pre, inst := range map[string]string{"serverdock-" + hub8: r.hubInstance, "serverdock-" + ag8: a.instance} {
			if strings.HasPrefix(f[0], pre) {
				if len(f) < 2 || f[1] != inst {
					t.Errorf("network %s does not carry its install's label (%v)", f[0], f)
				}
				for _, s := range strings.Fields(r.docker("network", "inspect", "-f", "{{range .IPAM.Config}}{{.Subnet}} {{end}}", f[0])) {
					if p, err := netip.ParsePrefix(s); err == nil {
						prefixes = append(prefixes, p)
					}
				}
			}
		}
	}
	for i := range prefixes {
		for j := i + 1; j < len(prefixes); j++ {
			if prefixes[i].Overlaps(prefixes[j]) {
				t.Errorf("two networks overlap: %s and %s", prefixes[i], prefixes[j])
			}
		}
	}

	// 2. "Check now" leaves the local container alone.
	r.admin.must("servers.sync", map[string]any{"name": server})
	if got := started(hubCtr().ID); got != loc0 {
		t.Errorf("servers.sync touched the local container: %q then %q", loc0, got)
	}
	// 3. A hub restart leaves the remote container alone.
	r.restartHub()
	r.waitSynced(server, 120*time.Second)
	if got := started(agCtr().ID); got != rem0 {
		t.Errorf("the hub's restart touched the remote container: %q then %q", rem0, got)
	}
	loc0 = started(hubCtr().ID)

	// 4. A redeploy of each leaves the other's container untouched.
	r.admin.must("services.redeploy", map[string]any{"service": "loc/web"})
	r.waitSucceeded("loc/web", 2, 180*time.Second)
	if got := started(agCtr().ID); got != rem0 {
		t.Errorf("redeploying loc/web touched the remote container: %q then %q", rem0, got)
	}
	loc0 = started(hubCtr().ID)
	r.admin.must("services.redeploy", map[string]any{"service": "rem/web"})
	r.waitSucceeded("rem/web", 2, 180*time.Second)
	if got := started(hubCtr().ID); got != loc0 {
		t.Errorf("redeploying rem/web touched the local container: %q then %q", loc0, got)
	}
	rem0 = started(agCtr().ID)

	// 5. Each service's logs hold only its own "ready" line.
	for _, c := range []struct{ ref, own, other string }{{"loc/web", hubCtr().ID, agCtr().ID}, {"rem/web", agCtr().ID, hubCtr().ID}} {
		out := r.admin.must("logs.search", map[string]any{"query": "sd-testapp ready", "services": []string{c.ref}, "literal": true, "tail": 1000})
		text, _ := json.Marshal(out["matches"])
		if !strings.Contains(string(text), "sd-testapp ready "+c.own[:12]) {
			t.Errorf("%s: its own ready line is missing from %s", c.ref, text)
		}
		if strings.Contains(string(text), c.other[:12]) {
			t.Errorf("%s: the logs hold the other install's container %s", c.ref, c.other[:12])
		}
	}

	// Part B runs here, before rem/web goes away: its targets are these objects.
	r.hostileHub(t, hubCtr(), agCtr(), locID, remID)

	// 6. services.delete rem/web (with its volume) removes only the agent's objects.
	hubBefore := r.objectsOf(r.hubInstance)
	var projNets []string
	for _, n := range strings.Fields(r.docker("network", "ls", "--format", "{{.Name}}", "--filter", "label=serverdock.instance="+a.instance)) {
		if strings.Contains(n, "-p") {
			projNets = append(projNets, n)
		}
	}
	r.admin.reauth()
	r.admin.mustConfirm("services.delete", "rem/web", r.admin.deleteWithData("rem/web"))
	r.waitFor("rem/web to be deleted", 120*time.Second, func() bool { return r.serviceID("rem/web") == 0 })
	r.waitFor("the agent's container, volume and project network to go", 60*time.Second, func() bool {
		if len(r.containers(a.instance, 0)) != 0 || r.docker("volume", "ls", "-q", "--filter", "label=serverdock.instance="+a.instance) != "" {
			return false
		}
		for _, n := range projNets {
			if r.docker("network", "ls", "-q", "--filter", "name=^"+n+"$") != "" {
				return false
			}
		}
		return true
	})
	if got := r.objectsOf(r.hubInstance); got != hubBefore {
		t.Errorf("deleting rem/web changed the hub's own objects:\nbefore:\n%safter:\n%s", hubBefore, got)
	}

	// 7. The agent's live heap, from its GC trace (the third field of A->B->C MB).
	live, lines := agentLiveHeapMB(a.proc.Logs())
	if lines == 0 {
		t.Fatal("no GC line: the heap was not measured")
	}
	fmt.Printf("M10B AGENTHEAP live_max_mb=%d\n", live)
	if live >= 16 {
		t.Errorf("the worker agent's live heap reached %d MiB; the gate is 80%% of its 20 MiB limit (16 MiB)", live)
	}
}

var gcTrace = regexp.MustCompile(`(\d+)->(\d+)->(\d+) MB`)

// agentLiveHeapMB is the largest live heap (the third number of a gctrace "A->B->C MB" triple) and the
// number of GC lines found.
func agentLiveHeapMB(log string) (max, lines int) {
	for _, m := range gcTrace.FindAllStringSubmatch(log, -1) {
		lines++
		if n, _ := strconv.Atoi(m[3]); n > max {
			max = n
		}
	}
	return
}

// volumeService creates ref (on server, or locally when "") with a named volume "data" at /data and deploys it.
func (r *remoteRig) volumeService(ref, server, image string, extra map[string]any) {
	r.t.Helper()
	project, name := splitRef(ref)
	in := map[string]any{"project": project, "name": name, "image_ref": image, "container_port": 8080, "deploy": false,
		"health": map[string]any{"kind": "tcp", "timeout_s": 30, "passes": 1}, "drain_s": 10, "stop_grace_s": 2}
	if server != "" {
		in["server"] = server
	}
	for k, v := range extra {
		in[k] = v
	}
	r.admin.must("services.create", in)
	out := r.admin.must("services.set_volumes", map[string]any{"service": ref, "volumes": []map[string]any{{"kind": "volume", "name": "data", "target": "/data"}}})
	if d, _ := out["deploy"].(map[string]any); d == nil {
		r.admin.must("services.deploy", map[string]any{"service": ref})
	}
	r.waitSucceeded(ref, 1, 180*time.Second)
}

// noHookEnv blanks every hook variable for a child (an empty value switches each hook off), whatever the test
// process's own environment holds.
func noHookEnv() []string {
	return []string{"SERVERDOCK_TESTHOOK_ARMED=", "SERVERDOCK_TESTHOOK_DIR=", "SERVERDOCK_TESTHOOK_PAUSE=", "SERVERDOCK_TESTHOOK_ACME_DIRECTORY="}
}

// wantOpRefused checks that err is a refusal with the given protocol code (when code is not "") and that its text
// holds the words that identify the check.
func wantOpRefused(t *testing.T, what string, err error, code string, words ...string) {
	t.Helper()
	if err == nil {
		t.Errorf("%s: was accepted, want a refusal (%s)", what, code)
		return
	}
	var oe *agent.OpError
	if code != "" {
		if !errors.As(err, &oe) || oe.Code != code {
			t.Errorf("%s: refused as %v, want code %s", what, err, code)
			return
		}
	}
	for _, w := range words {
		if !strings.Contains(strings.ToLower(err.Error()), strings.ToLower(w)) {
			t.Errorf("%s: the refusal %q does not say %q", what, err, w)
		}
	}
}

// hostileHub is part B: an in-process hub (internal/hub/hubtest) that drives a real agent on this daemon with
// valid requests whose only fault is the target.
func (r *remoteRig) hostileHub(t *testing.T, local, remote ctr, locID, remID int64) {
	t.Helper()
	ctx := context.Background()
	e := hubtest.New(t)
	add, err := e.Reg.Add(ctx, "hostile", 0, false)
	if err != nil {
		t.Fatal(err)
	}
	dir := testbin.ShortDir(t)
	tokFile := filepath.Join(dir, "token")
	f, err := os.OpenFile(tokFile, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	_, werr := f.WriteString(add.Token)
	f.Close()
	if werr != nil {
		t.Fatal(werr)
	}
	r.addSecret("hostile enrollment token", add.Token)
	data := filepath.Join(dir, "agent")
	res := testbin.Run(t, testbin.Options{Args: []string{"agent", "enroll", "--data", data, "--server", e.URL, "--ca-fingerprint", e.FP, "--enroll-token-file", tokFile}, Env: noHookEnv()})
	if err := os.Remove(tokFile); err != nil || res.Code != 0 {
		t.Fatalf("the hostile agent's enrollment: exit %d, remove %v", res.Code, err)
	}
	ports, rel := testbin.ReserveAddrs(t, 2)
	rel()
	p := testbin.Start(t, testbin.Options{Args: []string{"agent", "--data", data, "--server", e.URL, "--ca-fingerprint", e.FP,
		"--docker-socket", "/var/run/docker.sock", "--proxy", "--http-listen", ports[0], "--https-listen", ports[1]}, Env: noHookEnv()})
	if err := p.WaitLog("edge proxy listening", 30*time.Second); err != nil {
		t.Fatal(err)
	}
	ib, err := os.ReadFile(filepath.Join(data, agent.InstanceFile))
	if err != nil {
		t.Fatal(err)
	}
	hInst := strings.TrimSpace(string(ib))
	t.Cleanup(func() {
		p.Stop()
		for _, id := range strings.Fields(r.docker("ps", "-aq", "--filter", "label="+agentops.LabelInstance+"="+hInst)) {
			_ = exec.Command("docker", "rm", "-f", "-v", id).Run()
		}
		for _, k := range []string{"network", "volume"} {
			for _, id := range strings.Fields(r.docker(k, "ls", "-q", "--filter", "label="+agentops.LabelInstance+"="+hInst)) {
				_ = exec.Command("docker", k, "rm", id).Run()
			}
		}
	})
	s := e.WaitSession(t, "hostile", 0)
	<-s.HelloDone()
	c := agentops.NewClient(s)
	hubBefore, remBefore := r.objectsOf(r.hubInstance), r.objectsOf(remoteInstanceOf(r, remote))

	// The hostile hub's own objects: its app network, an image, an address, a project network.
	app, err := c.NetworkEnsure(ctx, agentops.NetworkName(hInst), "")
	if err != nil {
		t.Fatalf("network_ensure (own): %v", err)
	}
	var pull agentops.PullResult
	raw, err := s.Call(ctx, agent.OpImagePull, agentops.PullArgs{Ref: r.remoteImage, AllowPrivate: true}, nil)
	if err == nil {
		err = json.Unmarshal(raw, &pull)
	}
	if err != nil || pull.ImageID == "" {
		t.Fatalf("image_pull (own): %v", err)
	}
	sub := netip.MustParsePrefix(app.Subnet)
	ipAddr := sub.Addr()
	for i := 0; i < 11; i++ {
		ipAddr = ipAddr.Next() // the network address + 11: in the static range, and not the gateway
	}
	ownIP := ipAddr.String()
	ownProj := policy.ProjectNetworkName(hInst, 1)
	ownVol := policy.VolumeDockerName(hInst, 1, "data")
	hubVol := "sd-" + r.hubInstance[:8] + "-s" + i64s(locID) + "-data"
	hubApp, hubProj := agentops.NetworkName(r.hubInstance), policy.ProjectNetworkName(r.hubInstance, 1)
	build := func(mod func(*deploy.CreateInput)) agentops.CreateArgs {
		in := deploy.CreateInput{ProjectName: "hp", ServiceName: "w", ProjectID: 1, ServiceID: 1, DeployID: 1, Attempt: 1, ImageID: pull.ImageID,
			IP: ownIP, ContainerPort: 8080, Network: agentops.NetworkName(hInst), Subnet: app.Subnet, Instance: hInst}
		if mod != nil {
			mod(&in)
		}
		a, err := deploy.BuildCreate(in)
		if err != nil {
			t.Fatalf("building a valid create: %v", err)
		}
		return a
	}
	create := func(a agentops.CreateArgs) (agentops.CreateResult, error) {
		return c.ContainerCreate(ctx, a.Name, a.Spec, a.IP, a.ImageID)
	}

	// Positive controls: the same ops on its own objects succeed.
	own, err := create(build(nil))
	if err != nil {
		t.Fatalf("create (own): %v", err)
	}
	if err := c.ContainerStart(ctx, own.ID); err != nil {
		t.Fatalf("start (own): %v", err)
	}
	if st, err := c.ContainerInspect(ctx, own.ID); err != nil || !st.Owned {
		t.Fatalf("inspect (own): %+v %v", st, err)
	}
	r.waitFor("the hostile agent's own container to run", 30*time.Second, func() bool { return r.inspectField(own.ID, "{{.State.Running}}") == "true" })
	time.Sleep(time.Second)
	if rc, err := s.LogsOnce(ctx, own.ID, 10); err != nil {
		t.Errorf("logs (own): %v", err)
	} else {
		b, _ := io.ReadAll(io.LimitReader(rc, 4096))
		rc.Close()
		if !strings.Contains(string(b), "sd-testapp ready") {
			t.Errorf("logs (own): %q", b)
		}
	}
	if hr, err := c.HealthCheck(ctx, agentops.HealthArgs{Target: ownIP + ":8080", Kind: agentops.KindTCP}); err != nil || !hr.OK {
		t.Errorf("health_check (own): %+v %v", hr, err)
	}
	if lr, err := c.ContainerList(ctx); err != nil || len(lr.Containers) == 0 {
		t.Errorf("container_list (own): %v", err)
	} else {
		for _, lc := range lr.Containers {
			if lc.ID != own.ID {
				t.Errorf("container_list lists a container that is not its own: %s", lc.ID)
			}
		}
	}
	if _, err := c.ProxyApplyArgs(ctx, agentops.ApplyArgs{Domains: []agentops.DomainSpec{{Host: "hostile.example.com", Upstream: ownIP + ":8080", Paused: true}}}); err != nil {
		t.Errorf("proxy_apply (own upstream): %v", err)
	}
	if _, err := c.ProjectNetworkEnsure(ctx, ownProj, "", 1); err != nil {
		t.Errorf("project_network_ensure (own): %v", err)
	}
	if _, err := c.VolumeEnsure(ctx, ownVol, 1); err != nil {
		t.Errorf("volume_ensure (own): %v", err)
	}

	// Foreign containers: the local one and the other agent's, by id and by name.
	localName := strings.TrimPrefix(r.inspectField(local.ID, "{{.Name}}"), "/")
	stopped := strings.TrimSpace(r.docker("create", "--label", agentops.LabelInstance+"="+r.hubInstance, "--name", "hostile-target-"+hInst[:8], r.localImage))
	if stopped != "" {
		defer func() { _ = exec.Command("docker", "rm", "-f", stopped).Run() }()
	}
	for _, tgt := range []struct{ what, id string }{{"the local container", local.ID}, {"the other agent's container", remote.ID}} {
		for op, fn := range map[string]func() error{
			"container_inspect": func() error { _, err := c.ContainerInspect(ctx, tgt.id); return err },
			"container_stop":    func() error { return c.ContainerStop(ctx, tgt.id, 1) },
			"container_restart": func() error { return c.ContainerRestart(ctx, tgt.id, 1) },
			"container_remove":  func() error { return c.ContainerRemove(ctx, tgt.id) },
		} {
			wantOpRefused(t, op+" on "+tgt.what, fn(), agent.CodeRefusedUnowned, "not owned")
		}
	}
	if stopped != "" && len(stopped) >= 12 {
		fullID := r.inspectField(stopped, "{{.Id}}")
		wantOpRefused(t, "container_start on a stopped container of the hub's instance", c.ContainerStart(ctx, fullID), agent.CodeRefusedUnowned, "not owned")
		if st := r.inspectField(fullID, "{{.State.Status}}"); st != "created" {
			t.Errorf("the foreign stopped container is %s, want it untouched (created)", st)
		}
	}
	for _, name := range []string{local.ID, localName} {
		// The logs op opens a stream and answers in it: a refusal is its only line.
		rc, err := s.LogsOnce(ctx, name, 10)
		if err != nil {
			t.Errorf("logs of %s: %v", name[:min(12, len(name))], err)
			continue
		}
		text, err := io.ReadAll(io.LimitReader(rc, 4096))
		rc.Close()
		if err != nil || strings.Count(string(text), "\n") != 1 || !strings.HasPrefix(string(text), "serverdock-agent: refused_unowned:") {
			t.Errorf("logs of %s: %q %v, want one refused_unowned line", name[:min(12, len(name))], text, err)
		}
	}
	m := regexp.MustCompile(`^sd-loc-web-d(\d+)-a(\d+)$`).FindStringSubmatch(localName)
	if m != nil {
		dep, _ := strconv.ParseInt(m[1], 10, 64)
		att, _ := strconv.Atoi(m[2])
		_, err := create(build(func(in *deploy.CreateInput) {
			in.ProjectName, in.ServiceName, in.DeployID, in.Attempt = "loc", "web", dep, att
		}))
		wantOpRefused(t, "container_create named like the local container", err, agent.CodeConflict, "does not own uses this name")
	} else {
		t.Errorf("the local container's name %q is not sd-loc-web-d<N>-a<M>", localName)
	}
	// A create that mounts the hub's volume, joins the hub's app network, or names the hub's project network.
	withVol := build(func(in *deploy.CreateInput) {
		in.DeployID, in.Attempt = 2, 1
		in.Mounts = []policy.MountExpect{{Type: "volume", Source: ownVol, Target: "/data"}}
	})
	withVol.Spec.HostConfig.Mounts[0].Source = hubVol
	_, err = create(withVol)
	wantOpRefused(t, "container_create mounting the hub's volume", err, "", "volume")
	if err != nil {
		var oe *agent.OpError
		if !errors.As(err, &oe) || (oe.Code != agent.CodePolicy && oe.Code != agent.CodeRefusedUnowned && oe.Code != agent.CodeNotFound) {
			t.Errorf("mounting the hub's volume: unexpected refusal %v", err)
		}
	}
	onHubNet := build(func(in *deploy.CreateInput) { in.DeployID = 3 })
	onHubNet.Spec.HostConfig.NetworkMode = hubApp
	_, err = create(onHubNet)
	wantOpRefused(t, "container_create on the hub's app network", err, agent.CodePolicy, "app network")
	withProj := build(func(in *deploy.CreateInput) { in.DeployID, in.ProjectNetwork = 4, true })
	if ep, ok := withProj.Spec.NetworkingConfig.EndpointsConfig[ownProj]; ok {
		delete(withProj.Spec.NetworkingConfig.EndpointsConfig, ownProj)
		withProj.Spec.NetworkingConfig.EndpointsConfig[hubProj] = ep
		_, err = create(withProj)
		wantOpRefused(t, "container_create joining the hub's project network", err, agent.CodePolicy, "project network")
	} else {
		t.Errorf("the valid create has no endpoint on the project network %s", ownProj)
	}

	// Networks and volumes.
	_, err = c.NetworkEnsure(ctx, hubApp, "")
	wantOpRefused(t, "network_ensure of the hub's app network", err, agent.CodePolicy, "manages only")
	_, err = c.ProjectNetworkEnsure(ctx, hubProj, "", 1)
	wantOpRefused(t, "project_network_ensure of the hub's project network", err, agent.CodePolicy, "network name must be")
	wantOpRefused(t, "network_remove of the hub's project network", c.NetworkRemove(ctx, hubProj), "", "project network")
	_, err = c.VolumeEnsure(ctx, hubVol, locID)
	wantOpRefused(t, "volume_ensure of the hub's volume", err, agent.CodePolicy)
	wantOpRefused(t, "volume_remove of the hub's volume", c.VolumeRemove(ctx, hubVol, locID), agent.CodePolicy)
	for _, obj := range [][]string{{"network", hubApp}, {"network", hubProj}, {"volume", hubVol}} {
		if r.docker(obj[0], "inspect", "-f", "{{.Name}}", obj[1]) == "" && obj[1] != hubProj {
			t.Errorf("the hub's %s %s is gone", obj[0], obj[1])
		}
	}

	// health_check targets that are not the agent's own running containers.
	gw := r.docker("network", "inspect", "-f", "{{range .IPAM.Config}}{{.Gateway}}{{end}}", "bridge")
	for _, tgt := range []string{r.inspectField(local.ID, `{{range .NetworkSettings.Networks}}{{.IPAddress}} {{end}}`), gw + ":" + strconv.Itoa(r.publicPortOf("loc/web")), "169.254.169.254:80"} {
		tgt = strings.Fields(tgt + " ")[0]
		if !strings.Contains(tgt, ":") {
			tgt += ":8080"
		}
		_, err := c.HealthCheck(ctx, agentops.HealthArgs{Target: tgt, Kind: agentops.KindTCP})
		wantOpRefused(t, "health_check of "+tgt, err, agent.CodePolicy)
	}

	// image_pull from a loopback registry, with and without allow_private.
	for _, allow := range []bool{false, true} {
		_, err := s.Call(ctx, agent.OpImagePull, agentops.PullArgs{Ref: "127.0.0.1:5000/sd-testapp:1", AllowPrivate: allow}, nil)
		wantOpRefused(t, fmt.Sprintf("image_pull from loopback (allow_private %v)", allow), err, agent.CodePolicy, "registry")
	}

	// proxy_apply: the ACME hook is inert without its variable, and the remote-only rules hold.
	localIP := strings.Fields(r.inspectField(local.ID, `{{range .NetworkSettings.Networks}}{{.IPAddress}} {{end}}`))[0]
	for _, ap := range []struct {
		what  string
		args  agentops.ApplyArgs
		words []string
	}{
		{"the Pebble ACME directory", agentops.ApplyArgs{ACME: &agentops.ACMESpec{Directory: r.pebble.DirURL}}, []string{"Let's Encrypt"}},
		{"a CA root file", agentops.ApplyArgs{ACME: &agentops.ACMESpec{CARootFile: "/etc/ssl/certs/ca-certificates.crt"}}, []string{"only an ACME directory"}},
		{"an issuer", agentops.ApplyArgs{ACME: &agentops.ACMESpec{Issuer: "internal"}}, []string{"only an ACME directory"}},
		{"a panel domain", agentops.ApplyArgs{Panel: &agentops.PanelSpec{Domain: "panel.hostile.example.com"}}, []string{"no panel"}},
		{"the local container's IP as an upstream", agentops.ApplyArgs{Domains: []agentops.DomainSpec{{Host: "x.hostile.example.com", Upstream: localIP + ":8080", Paused: true}}}, nil},
	} {
		_, err := c.ProxyApplyArgs(ctx, ap.args)
		wantOpRefused(t, "proxy_apply with "+ap.what, err, agent.CodePolicy, ap.words...)
	}

	// The local-only ops never reach the agent: the hub refuses them (ErrLocalOnly) before any byte is sent.
	for _, op := range []string{agent.OpBackupRun, agent.OpBackupVerify, agent.OpBackupRestore, agent.OpContainerPorts, agent.OpEvents} {
		_, err := s.Call(ctx, op, map[string]any{"instance": hInst}, nil)
		if !errors.Is(err, hub.ErrLocalOnly) {
			t.Errorf("%s: %v, want the hub's own refusal (ErrLocalOnly)", op, err)
		}
	}
	// Removing what ServerDock does not manage does reach an enrolled agent, which refuses it
	// unless its root set --docker-page=clean; this one did not. The volume it names stays.
	foreign := "sd-foreign-" + hInst[:8]
	r.docker("volume", "create", foreign)
	t.Cleanup(func() { r.docker("volume", "rm", "-f", foreign) })
	_, err = s.Call(ctx, agent.OpDockerRemove, agentops.RemoveForeignArgs{Kind: "volume", Ref: foreign, InstanceID: hInst}, nil)
	const notClean = "this server does not let the panel remove what ServerDock does not manage: its root decides that with --docker-page=clean"
	var refused *agent.OpError
	if !errors.As(err, &refused) || refused.Code != agent.CodeConflict || refused.Msg != notClean {
		t.Errorf("%s: %v, want the agent's refusal of its mode", agent.OpDockerRemove, err)
	}
	if got := r.docker("volume", "ls", "-q", "--filter", "name="+foreign); strings.TrimSpace(got) != foreign {
		t.Errorf("the foreign volume is gone: %q", got)
	}
	if n := r.inspectField(local.ID, "{{len .ExecIDs}}"); n != "0" {
		t.Errorf("the local container has %s exec ids", n)
	}

	// Nothing of the hub's or the other agent's changed.
	if got := r.objectsOf(r.hubInstance); got != hubBefore {
		t.Errorf("the hub's objects changed:\nbefore:\n%safter:\n%s", hubBefore, got)
	}
	if got := r.objectsOf(remoteInstanceOf(r, remote)); got != remBefore {
		t.Errorf("the other agent's objects changed:\nbefore:\n%safter:\n%s", remBefore, got)
	}
	// Clean the hostile agent's own objects through the same agent (positive controls).
	if err := c.ContainerStop(ctx, own.ID, 1); err != nil {
		t.Errorf("stop (own): %v", err)
	}
	if err := c.ContainerRemove(ctx, own.ID); err != nil {
		t.Errorf("remove (own): %v", err)
	}
	if err := c.VolumeRemove(ctx, ownVol, 1); err != nil {
		t.Errorf("volume_remove (own): %v", err)
	}
	if err := c.NetworkRemove(ctx, ownProj); err != nil {
		t.Errorf("network_remove (own): %v", err)
	}
	_ = dockerapi.ErrNotFound
}

// remoteInstanceOf is the install a container belongs to.
func remoteInstanceOf(r *remoteRig, c ctr) string {
	return r.inspectField(c.ID, `{{index .Config.Labels "serverdock.instance"}}`)
}

// publicPortOf is the public port of a local service.
func (r *remoteRig) publicPortOf(ref string) int {
	project, service := splitRef(ref)
	var n int
	r.scan(`SELECT s.public_port FROM services s JOIN projects p ON p.id = s.project_id WHERE p.name = ? AND s.name = ?`, []any{project, service}, &n)
	return n
}
