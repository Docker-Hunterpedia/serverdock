package agentops

import (
	"context"
	"errors"
	"net/netip"
	"slices"
	"strings"
	"testing"

	"github.com/Docker-Hunterpedia/serverdock/internal/agent"
)

type fakeForwards struct {
	got             []PortForward
	refuse, targets []netip.Prefix
	fail            error
}

func (f *fakeForwards) Apply(list []PortForward, refuse, targets []netip.Prefix, _ bool) ([]PortStatus, error) {
	f.got, f.refuse, f.targets = slices.Clone(list), refuse, targets
	out := []PortStatus{}
	for _, x := range list {
		// As the real forwarder does.
		if x.Mode != "" && x.Target != "" && x.Verify == nil {
			return nil, errors.New("a database port has no way to check its target")
		}
		s := PortStatus{Proto: x.Proto, Port: x.Port, State: PortWaiting}
		if x.Target != "" {
			s.State = PortOpen
		}
		out = append(out, s)
	}
	return out, f.fail
}

func (f *fakeForwards) Read() []PortTrace {
	return []PortTrace{{Proto: "tcp", Port: 5000, State: PortOpen, Active: 1}}
}

func portsRigOps(t *testing.T, mods ...func(*Deps)) (*rig, *fakeForwards) {
	fw := &fakeForwards{}
	r := newRig(t, append([]func(*Deps){func(d *Deps) {
		d.Forwarder, d.ReservedPorts = fw, []int{7443}
		d.addrs = func() ([]netip.Addr, error) {
			return []netip.Addr{netip.MustParseAddr("203.0.113.9"), netip.MustParseAddr("2001:db8::9")}, nil
		}
	}}, mods...)...)
	app := netip.MustParsePrefix(testSubnet).Addr().As4()
	for i, svc := range []string{"7", "8"} {
		r.fd.containers = append(r.fd.containers, &fakeContainer{ID: strings.Repeat(svc, 64), Name: "c" + svc, State: "running",
			Labels: map[string]string{LabelInstance: testInstance, LabelService: svc, LabelManaged: "1"},
			IP:     netip.AddrFrom4([4]byte{app[0], app[1], app[2], byte(2 + i)}).String()})
	}
	return r, fw
}

func forward(port int, service int64, target string) PortForward {
	return PortForward{Proto: "tcp", Port: port, Service: service, Target: target, Public: true}
}

// A target must be a running container of the service the forward is for; what may never
// connect is the containers' networks, loopback, link-local and this server itself.
func TestPortsApplyChecksTheTargetAndWhoIsRefused(t *testing.T) {
	r, fw := portsRigOps(t)
	mine, other := r.fd.containers[0].IP+":80", r.fd.containers[1].IP+":80"
	got, err := r.cl.PortsApply(context.Background(), []PortForward{
		forward(5000, 7, mine), forward(5001, 7, other), forward(5002, 7, "192.168.1.1:80"), forward(5003, 7, ""),
	}, false)
	if err != nil {
		t.Fatal(err)
	}
	states := []string{}
	for _, s := range got {
		states = append(states, s.State)
	}
	if !slices.Equal(states, []string{PortOpen, PortRefused, PortRefused, PortWaiting}) || fw.got[1].Target != "" || fw.got[2].Target != "" {
		t.Fatal(states, fw.got)
	}
	if !slices.Equal(fw.targets, []netip.Prefix{netip.MustParsePrefix(testSubnet)}) {
		t.Error(fw.targets)
	}
	for _, a := range []string{"127.0.0.1", "::1", "169.254.169.254", "fe80::1", "203.0.113.9", "2001:db8::9", mine[:strings.Index(mine, ":")]} {
		ip := netip.MustParseAddr(a)
		if !slices.ContainsFunc(fw.refuse, func(p netip.Prefix) bool { return p.Contains(ip) }) {
			t.Errorf("%s may connect (refused: %v)", a, fw.refuse)
		}
	}
}

// A bad entry gets its own result and stays closed; it stops no other port.
func TestPortsApplyRefusesABadEntryAlone(t *testing.T) {
	r, fw := portsRigOps(t)
	udp := forward(5000, 7, "")
	udp.Proto = "icmp"
	nobody := forward(5000, 7, "")
	nobody.Public = false
	everyone := forward(5000, 7, "")
	everyone.Public, everyone.Allow = false, []string{"0.0.0.0/0"}
	for name, x := range map[string]PortForward{
		"a low port": forward(80, 7, ""), "ServerDock's port": forward(7443, 7, ""), "another protocol": udp,
		"a name as a target": forward(5000, 7, "example.com:80"), "no port": forward(5000, 7, "10.0.0.1:0"),
		"nobody may connect": nobody, "everyone as a range": everyone,
	} {
		got, err := r.cl.PortsApply(context.Background(), []PortForward{x, forward(5001, 7, "")}, false)
		if err != nil || got[0].State != PortRefused || got[0].Error == "" || got[1].State != PortWaiting || len(fw.got) != 1 || fw.got[0].Port != 5001 {
			t.Errorf("%s: %+v %v %+v", name, got, err, fw.got)
		}
	}
	got, err := r.cl.PortsApply(context.Background(), []PortForward{forward(5000, 7, ""), forward(5000, 8, "")}, false)
	if err != nil || got[0].State != PortWaiting || got[1].State != PortRefused || len(fw.got) != 1 || fw.got[0].Service != 7 {
		t.Error("twice:", got, err, fw.got)
	}
	many := []PortForward{}
	for i := range MaxPortForwards + 1 {
		many = append(many, forward(5000+i, 7, ""))
	}
	if _, err := r.rawCall(agent.OpPortsApply, PortsApplyArgs{Forwards: many}); err == nil {
		t.Error("too many ports were accepted")
	}
}

// Closing does not wait for Docker, and a failed Apply is an error, not a status.
func TestPortsCloseWorksWithoutDocker(t *testing.T) {
	r, fw := portsRigOps(t)
	r.fd.netFails = true
	before := len(r.fd.calls)
	if _, err := r.cl.PortsApply(context.Background(), []PortForward{}, false); err != nil {
		t.Fatal(err)
	}
	if len(r.fd.calls) != before {
		t.Error("Docker was asked:", r.fd.calls[before:])
	}
	fw.fail = errors.New("boom")
	if _, err := r.cl.PortsApply(context.Background(), []PortForward{}, false); !IsCode(err, agent.CodeConflict) {
		t.Fatal(err)
	}
	if got, err := r.cl.PortsRead(context.Background()); err != nil || len(got) != 1 || got[0].Active != 1 {
		t.Fatal(got, err)
	}
}

// With another port open and Docker not answering, a port still closes and an allowlist
// still narrows, to what was checked before; no target moves.
func TestPortsCloseAndNarrowWhileDockerFails(t *testing.T) {
	r, fw := portsRigOps(t)
	mine, other := r.fd.containers[0].IP+":80", r.fd.containers[1].IP+":80"
	a, b := forward(5000, 7, mine), forward(5001, 8, other)
	if _, err := r.cl.PortsApply(context.Background(), []PortForward{a, b}, false); err != nil {
		t.Fatal(err)
	}
	r.fd.netFails, r.fd.down = true, true
	b.Public, b.Allow, b.Target = false, []string{"192.0.2.7/32"}, "10.250.9.9:80"
	if _, err := r.cl.PortsApply(context.Background(), []PortForward{b}, false); err == nil {
		t.Fatal("the new target was not checked")
	}
	if len(fw.got) != 1 || fw.got[0].Port != 5001 || fw.got[0].Public || !slices.Equal(fw.got[0].Allow, b.Allow) || fw.got[0].Target != other {
		t.Fatalf("%+v", fw.got)
	}
	if len(fw.refuse) == 0 || len(fw.targets) != 1 {
		t.Error("without the last refused ranges:", fw.refuse, fw.targets)
	}
}

// The whole range project networks are made from is refused, also the ones not made yet.
func TestPortsRefuseTheProjectPool(t *testing.T) {
	fw := &fakeForwards{}
	r, _ := portsRigOps(t, func(d *Deps) { d.Forwarder, d.ProjectPool = fw, netip.MustParsePrefix("10.251.0.0/16") })
	if _, err := r.cl.PortsApply(context.Background(), []PortForward{forward(5000, 7, r.fd.containers[0].IP+":80")}, false); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"10.251.0.0/16", testSubnet} {
		if !slices.Contains(fw.refuse, netip.MustParsePrefix(want)) {
			t.Error(want, "is not refused:", fw.refuse)
		}
	}
}

// A list whose caller gave up while it waited is not applied.
func TestPortsApplyStopsForACallerThatGaveUp(t *testing.T) {
	fw := &fakeForwards{}
	h := &handlers{Deps: Deps{Forwarder: fw}}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := h.portsApply(ctx, []byte(`{"forwards":[]}`), nil); !errors.Is(err, context.Canceled) || fw.got != nil {
		t.Fatal(err, fw.got)
	}
}
