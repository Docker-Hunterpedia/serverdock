package agentops

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/netip"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/Docker-Hunterpedia/serverdock/internal/agent"
	"github.com/Docker-Hunterpedia/serverdock/internal/agent/dockerapi"
	"github.com/Docker-Hunterpedia/serverdock/internal/policy"
)

// netWorld is the part of Docker plan 0053 asks: which container is on which network, on
// which one of that name, and under which other name.
type netWorld struct {
	mu         sync.Mutex
	networks   map[string]*netDef
	containers map[string]*netBox
	removed    []string
	made       int
	version    string // Docker's; "": 29.1.0
}

type netDef struct {
	id, subnet, icc string
	internal        bool
	labels          map[string]string
}

type netBox struct {
	labels  map[string]string
	capDrop []string
	on      map[string]netEnd
}

type netEnd struct {
	NetworkID, IPAddress string
	Aliases              []string
	configured           string
}

func (w *netWorld) define(name, subnet string, internal bool, project string) {
	w.made++
	l := map[string]string{LabelManaged: "1", LabelInstance: testInstance}
	if project != "" {
		l[LabelProject] = project
	}
	w.networks[name] = &netDef{id: containerID(name + strconv.Itoa(w.made)), subnet: subnet, icc: "false", internal: internal, labels: l}
}

func (w *netWorld) join(box *netBox, name, ip string, aliases ...string) {
	box.on[name] = netEnd{NetworkID: w.networks[name].id, IPAddress: ip, configured: ip, Aliases: aliases}
}

func (w *netWorld) byID(at string) string {
	for name, n := range w.networks {
		if at == name || at == n.id {
			return name
		}
	}
	return at
}

// ipamOf is a range as Docker shows it, with the gateway and dynamic range ServerDock gives.
func ipamOf(subnet string) map[string]string {
	gw, rng, _ := networkAddrsForTest(subnet)
	return map[string]string{"Subnet": subnet, "Gateway": gw, "IPRange": rng}
}

func (w *netWorld) mux() *http.ServeMux {
	m := http.NewServeMux()
	reply := func(rw http.ResponseWriter, code int, v any) {
		rw.WriteHeader(code)
		_ = json.NewEncoder(rw).Encode(v)
	}
	missing := func(rw http.ResponseWriter) { reply(rw, 404, map[string]string{"message": "not found"}) }
	endpoints := func(b *netBox) map[string]any {
		out := map[string]any{}
		for name, e := range b.on {
			out[name] = map[string]any{"NetworkID": e.NetworkID, "IPAddress": e.IPAddress, "Aliases": e.Aliases,
				"IPAMConfig": map[string]string{"IPv4Address": e.configured}}
		}
		return out
	}
	m.HandleFunc("GET /version", func(rw http.ResponseWriter, _ *http.Request) {
		reply(rw, 200, map[string]string{"Version": cmp.Or(w.version, "29.1.0"), "ApiVersion": "1.52"})
	})
	m.HandleFunc("GET /containers/json", func(rw http.ResponseWriter, _ *http.Request) {
		w.mu.Lock()
		defer w.mu.Unlock()
		out := []map[string]any{}
		for id, b := range w.containers {
			out = append(out, map[string]any{"Id": id, "Names": []string{"/" + id[:8]}, "Labels": b.labels, "State": "running",
				"NetworkSettings": map[string]any{"Networks": endpoints(b)}})
		}
		reply(rw, 200, out)
	})
	m.HandleFunc("GET /containers/{id}/json", func(rw http.ResponseWriter, r *http.Request) {
		w.mu.Lock()
		defer w.mu.Unlock()
		b := w.containers[r.PathValue("id")]
		if b == nil {
			missing(rw)
			return
		}
		reply(rw, 200, map[string]any{"Id": r.PathValue("id"), "Name": "/c", "Image": imgID,
			"Config": map[string]any{"Labels": b.labels}, "State": map[string]any{"Status": "running", "Running": true},
			"HostConfig": map[string]any{"CapDrop": b.capDrop}, "NetworkSettings": map[string]any{"Networks": endpoints(b)}})
	})
	m.HandleFunc("GET /networks", func(rw http.ResponseWriter, _ *http.Request) {
		w.mu.Lock()
		defer w.mu.Unlock()
		out := []map[string]any{}
		for name, n := range w.networks {
			out = append(out, map[string]any{"Id": n.id, "Name": name, "Labels": n.labels, "IPAM": map[string]any{"Config": []map[string]string{{"Subnet": n.subnet}}}})
		}
		reply(rw, 200, out)
	})
	m.HandleFunc("POST /networks/create", func(rw http.ResponseWriter, r *http.Request) {
		w.mu.Lock()
		defer w.mu.Unlock()
		var req struct {
			Name     string
			Internal bool
			IPAM     struct{ Config []struct{ Subnet string } }
		}
		_ = json.NewDecoder(r.Body).Decode(&req)
		w.define(req.Name, req.IPAM.Config[0].Subnet, req.Internal, "")
		reply(rw, 201, map[string]string{"Id": w.networks[req.Name].id})
	})
	m.HandleFunc("GET /networks/{name}", func(rw http.ResponseWriter, r *http.Request) {
		w.mu.Lock()
		defer w.mu.Unlock()
		name := w.byID(r.PathValue("name"))
		n := w.networks[name]
		if n == nil {
			missing(rw)
			return
		}
		reply(rw, 200, map[string]any{"Id": n.id, "Name": name, "Driver": "bridge", "Internal": n.internal, "Labels": n.labels,
			"Options": map[string]string{"com.docker.network.bridge.enable_icc": n.icc}, "IPAM": map[string]any{"Config": []map[string]string{ipamOf(n.subnet)}}})
	})
	m.HandleFunc("DELETE /networks/{name}", func(rw http.ResponseWriter, r *http.Request) {
		w.mu.Lock()
		defer w.mu.Unlock()
		name := w.byID(r.PathValue("name"))
		w.removed = append(w.removed, name)
		delete(w.networks, name)
		rw.WriteHeader(204)
	})
	change := func(rw http.ResponseWriter, r *http.Request, connect bool) {
		w.mu.Lock()
		defer w.mu.Unlock()
		var req struct {
			Container      string
			EndpointConfig struct {
				Aliases    []string
				IPAMConfig *struct{ IPv4Address string }
			}
		}
		_ = json.NewDecoder(r.Body).Decode(&req)
		b, name := w.containers[req.Container], w.byID(r.PathValue("name"))
		if b == nil || connect && w.networks[name] == nil {
			missing(rw)
			return
		}
		if connect {
			ip := ""
			if c := req.EndpointConfig.IPAMConfig; c != nil {
				ip = c.IPv4Address
			}
			w.join(b, name, ip, req.EndpointConfig.Aliases...)
		} else {
			delete(b.on, name)
		}
		rw.WriteHeader(200)
	}
	m.HandleFunc("POST /networks/{name}/connect", func(rw http.ResponseWriter, r *http.Request) { change(rw, r, true) })
	m.HandleFunc("POST /networks/{name}/disconnect", func(rw http.ResponseWriter, r *http.Request) { change(rw, r, false) })
	return m
}

var (
	offNetName     = policy.OffNetworkName(testInstance)
	projectNetName = policy.ProjectNetworkName(testInstance, 3)
	ownNetName     = policy.OwnNetworkName(testInstance, 1)
	sharedNetName  = policy.OwnNetworkName(testInstance, 2)
)

// netRig is an agent in front of a world with the app network, project 3's, an own network
// of it, a shared one, and one app container of project 3 on the app and project networks.
func netRig(t *testing.T, mods ...func(*Deps)) (*rig, *netWorld, string) {
	t.Helper()
	r := newRig(t, mods...)
	w := &netWorld{networks: map[string]*netDef{}, containers: map[string]*netBox{}}
	w.define(testNet, testSubnet, false, "")
	w.define(projectNetName, "10.250.8.0/24", true, "3")
	w.define(ownNetName, "10.250.9.0/25", true, "3")
	w.define(sharedNetName, "10.250.9.128/25", true, policy.SharedNetworkProject)
	box := &netBox{labels: map[string]string{LabelManaged: "1", LabelInstance: testInstance, LabelProject: "3", LabelService: "7", LabelDeploy: "1", LabelAttempt: "1"},
		capDrop: []string{policy.NetRaw}, on: map[string]netEnd{}}
	id := containerID("web")
	w.containers[id] = box
	w.join(box, testNet, "10.250.7.5")
	w.join(box, projectNetName, "10.250.8.5", "web")
	r.fd.extra = w.mux()
	return r, w, id
}

func (w *netWorld) names(id string) []string {
	w.mu.Lock()
	defer w.mu.Unlock()
	out := []string{}
	for name := range w.containers[id].on {
		out = append(out, name)
	}
	slices.Sort(out)
	return out
}

func apply2(t *testing.T, r *rig, a NetworkApplyArgs) {
	t.Helper()
	for _, phase := range []string{PhaseConnect, PhaseDisconnect} {
		a.Phase = phase
		if _, err := r.cl.NetworkApply(context.Background(), a); err != nil {
			t.Fatalf("%s: %v", phase, err)
		}
	}
}

func sorted(s ...string) []string { slices.Sort(s); return s }

func TestNetworkApplyMovesAContainerAndItsWayOut(t *testing.T) {
	r, w, id := netRig(t)
	want := []NetworkJoin{{Name: ownNetName, Alias: "web"}}
	apply2(t, r, NetworkApplyArgs{Container: id, Networks: want})
	if got := w.names(id); !slices.Equal(got, sorted(testNet, ownNetName)) {
		t.Fatalf("separated: %v", got)
	}
	apply2(t, r, NetworkApplyArgs{Container: id, Networks: want, NoInternet: true})
	if got := w.names(id); !slices.Equal(got, sorted(offNetName, ownNetName)) {
		t.Fatalf("without internet: %v", got)
	}
	if off := w.networks[offNetName]; off == nil || !off.internal || off.icc != "false" {
		t.Fatalf("the bridge without internet: %+v", off)
	}
	// The same host number, and the control plane sees the address it always saw.
	on := w.containers[id].on[offNetName]
	if p := w.networks[offNetName].subnet; on.configured == "" || on.configured[len(on.configured)-2:] != ".5" {
		t.Fatalf("address %q in %s", on.configured, p)
	}
	apply2(t, r, NetworkApplyArgs{Container: id, Networks: want})
	if got := w.names(id); !slices.Equal(got, sorted(testNet, ownNetName)) || w.containers[id].on[testNet].configured != "10.250.7.5" {
		t.Fatalf("back: %v %+v", got, w.containers[id].on[testNet])
	}
}

// A network removed by hand and made again has another id: the endpoint that names the old
// one is made again, the network without internet too, or the container could not start.
func TestNetworkApplyMakesAStaleEndpointAgain(t *testing.T) {
	r, w, id := netRig(t)
	want := []NetworkJoin{{Name: ownNetName, Alias: "web"}}
	apply2(t, r, NetworkApplyArgs{Container: id, Networks: want, NoInternet: true})
	w.mu.Lock()
	w.define(ownNetName, "10.250.9.0/25", true, "3")
	delete(w.networks, offNetName)
	w.mu.Unlock()
	apply2(t, r, NetworkApplyArgs{Container: id, Networks: want, NoInternet: true})
	w.mu.Lock()
	defer w.mu.Unlock()
	box := w.containers[id]
	for _, name := range []string{ownNetName, offNetName} {
		if w.networks[name] == nil || box.on[name].NetworkID != w.networks[name].id {
			t.Errorf("%s: %+v", name, box.on[name])
		}
	}
	if ip := box.on[offNetName].configured; len(ip) < 2 || ip[len(ip)-2:] != ".5" {
		t.Errorf("the address: %q", ip)
	}
}

func TestNetworkApplyRefusesForeignAndUnsafeJoins(t *testing.T) {
	r, w, id := netRig(t)
	w.mu.Lock()
	w.define(policy.OwnNetworkName(testInstance, 4), "10.250.10.0/25", true, "9")
	w.define(policy.OwnNetworkName(testInstance, 5), "10.250.10.128/25", true, "3")
	w.networks[policy.OwnNetworkName(testInstance, 5)].labels[LabelInstance] = "somebody"
	w.define("theirs", "10.250.11.0/25", true, "3")
	w.mu.Unlock()
	refused := func(what, code string, j NetworkJoin) {
		t.Helper()
		before := w.names(id)
		_, err := r.cl.NetworkApply(context.Background(), NetworkApplyArgs{Phase: PhaseConnect, Container: id, Networks: []NetworkJoin{j}})
		if !IsCode(err, code) || !slices.Equal(before, w.names(id)) {
			t.Errorf("%s: %v, on %v", what, err, w.names(id))
		}
	}
	refused("another project's network", agent.CodePolicy, NetworkJoin{Name: policy.OwnNetworkName(testInstance, 4), Alias: "web"})
	refused("another install's network", agent.CodeRefusedUnowned, NetworkJoin{Name: policy.OwnNetworkName(testInstance, 5), Alias: "web"})
	refused("a network ServerDock did not make", agent.CodePolicy, NetworkJoin{Name: "theirs", Alias: "web"})
	refused("another project's project network", agent.CodePolicy, NetworkJoin{Name: policy.ProjectNetworkName(testInstance, 4)})
	refused("a short name in a shared network", agent.CodePolicy, NetworkJoin{Name: sharedNetName, Alias: "web"})
	w.mu.Lock()
	w.containers[id].capDrop = nil
	w.mu.Unlock()
	refused("a container that keeps NET_RAW", agent.CodePolicy, NetworkJoin{Name: sharedNetName, Alias: "web.p.internal"})
}

func TestNetworkSweepRemovesOnlyWhatIsOursUnusedAndNotKept(t *testing.T) {
	r, w, id := netRig(t)
	w.mu.Lock()
	for i, subnet := range map[int64]string{6: "10.250.12.0/25", 7: "10.250.12.128/25", 8: "10.250.13.0/25"} {
		w.define(policy.OwnNetworkName(testInstance, i), subnet, true, "3")
	}
	w.networks[policy.OwnNetworkName(testInstance, 8)].labels[LabelInstance] = "somebody"
	w.join(w.containers[id], policy.OwnNetworkName(testInstance, 7), "10.250.12.130")
	w.mu.Unlock()
	res, err := r.cl.NetworkSweep(context.Background(), NetworkSweepArgs{Keep: []int64{1, 2}})
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(w.removed, []string{policy.OwnNetworkName(testInstance, 6)}) || res.Removed != 1 {
		t.Errorf("removed %v", w.removed)
	}
	if len(res.Members) != 1 || res.Members[0].Service != "7" {
		t.Errorf("members %+v", res.Members)
	}
}

// A task whose networks could not be applied is not left behind, never started.
func TestATaskIsRemovedWhenItsBeforeFails(t *testing.T) {
	r := newRig(t)
	no := errors.New("no")
	_, err := r.cl.TaskStart(context.Background(), TaskStartArgs{Name: "sd-shop-web-t9", Spec: taskSpec(), ImageID: imgID,
		Before: func(context.Context, string) error { return no }})
	if !errors.Is(err, no) {
		t.Fatal(err)
	}
	left, err := r.cl.TaskList(context.Background())
	if err != nil || len(left) != 0 {
		t.Errorf("left behind: %+v %v", left, err)
	}
}

// Health checks and requests dial the address the container has: on the bridge without
// internet when it has no app address.
func TestDialAddrOfAContainerWithoutInternet(t *testing.T) {
	nets := map[string]dockerapi.ContainerNet{offNetName: {IPAddress: "10.250.20.5"}, ownNetName: {IPAddress: "10.250.9.2"}}
	if got := DialAddr(nets, testInstance); got != "10.250.20.5" {
		t.Errorf("without internet: %q", got)
	}
	nets[testNet] = dockerapi.ContainerNet{IPAddress: "10.250.7.5"}
	if got := DialAddr(nets, testInstance); got != "10.250.7.5" {
		t.Errorf("on the app network: %q", got)
	}
}

// Docker 26.0.0 and 26.0.1 leave IPv6 on inside containers, which nothing separates.
func TestAnEngineThatLeavesIPv6OnDoesNotSeparate(t *testing.T) {
	for engine, off := range map[string]bool{"26.0.0": true, "26.0.1": true, "26.0.2": false, "29.1.0": false} {
		r, w, _ := netRig(t)
		w.version = engine
		res, err := r.cl.NetworkSweep(context.Background(), NetworkSweepArgs{Look: true})
		if err != nil {
			t.Fatal(err)
		}
		if got := res.Filtering.FilterOff == msgIPv6Engine; got != off {
			t.Errorf("%s: %+v", engine, res.Filtering)
		}
	}
}

// Plan 0046: with --docker-page own an enrolled server says no names of others' containers.
func TestSweepNamesNoForeignContainerInOwnMode(t *testing.T) {
	for page, want := range map[string]bool{DockerPageOwn: false, DockerPageView: true} {
		r := newRigMode(t, agent.ModeEnrolled, func(d *Deps) { d.Remote, d.DockerPage = true, page })
		w := &netWorld{networks: map[string]*netDef{}, containers: map[string]*netBox{}}
		w.define(ownNetName, "10.250.9.0/25", true, "3")
		box := &netBox{labels: map[string]string{}, on: map[string]netEnd{}}
		id := containerID("theirs")
		w.containers[id] = box
		w.join(box, ownNetName, "10.250.9.9")
		r.fd.extra = w.mux()
		res, err := r.cl.NetworkSweep(context.Background(), NetworkSweepArgs{Look: true})
		if err != nil {
			t.Fatal(err)
		}
		if len(res.Members) != 1 || (res.Members[0].Container == id[:8]) != want {
			t.Errorf("%s: %+v", page, res.Members)
		}
	}
}

// Before a change is saved the server says what room it has, without the recorded ranges; the
// bridge without internet is made before a deploy stops anything, in this install's pool.
func TestSweepSaysTheRoomAndMakesTheOffBridgeInThePool(t *testing.T) {
	r, w, _ := netRig(t)
	off := policy.OffNetworkName(testInstance)
	res, err := r.cl.NetworkSweep(context.Background(), NetworkSweepArgs{Look: true, Room: true})
	if err != nil {
		t.Fatal(err)
	}
	if !res.OffRoom || res.Room <= 0 || res.Room > maxRoom {
		t.Fatalf("room %+v", res)
	}
	less, err := r.cl.NetworkSweep(context.Background(), NetworkSweepArgs{Look: true, Room: true, Avoid: []string{"10.250.200.0/25"}})
	if err != nil || less.Room != res.Room-1 {
		t.Errorf("a recorded range counts: %d, then %d %v", res.Room, less.Room, err)
	}
	if w.networks[off] != nil {
		t.Fatal("asking made something")
	}
	pool := func(p string) func(*Deps) { return func(d *Deps) { d.ProjectPool = netip.MustParsePrefix(p) } }
	r, w, _ = netRig(t, pool("10.251.0.0/16"))
	if _, err := r.cl.NetworkSweep(context.Background(), NetworkSweepArgs{Look: true, MakeOff: true}); err != nil {
		t.Fatal(err)
	}
	if n := w.networks[off]; n == nil || !strings.HasPrefix(n.subnet, "10.251.") || !n.internal {
		t.Errorf("the bridge without internet: %+v", n)
	}
	r, _, _ = netRig(t, pool("10.251.0.0/25")) // no room for a /24
	full, err := r.cl.NetworkSweep(context.Background(), NetworkSweepArgs{Look: true, Room: true})
	if err != nil || full.OffRoom {
		t.Errorf("no range for the bridge: %+v %v", full, err)
	}
	if _, err := r.cl.NetworkSweep(context.Background(), NetworkSweepArgs{Look: true, MakeOff: true}); err == nil || !strings.Contains(err.Error(), "no free range") {
		t.Errorf("made where there is no range: %v", err)
	}
}
