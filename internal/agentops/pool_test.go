package agentops

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/Docker-Hunterpedia/serverdock/internal/agent"
)

func at(i int) *int { return &i }

func applyArgs(t *testing.T, r *rig, a ApplyArgs) error {
	t.Helper()
	_, err := r.cl.ProxyApplyArgs(context.Background(), a)
	return err
}

func TestAPoolReachesTheProxyAndIsChecked(t *testing.T) {
	f := &fakeApplier{}
	r := proxyRig(t, f)
	pool := []string{"10.250.7.2:80", "10.250.7.3:80"}
	if err := applyArgs(t, r, ApplyArgs{Pools: [][]string{pool}, Routes: []Route{{Port: 9000, Upstream: pool[0], Pool: at(0)}}}); err != nil {
		t.Fatal(err)
	}
	if got := f.got[0][0]; got.Upstream != pool[0] || strings.Join(got.Pool, " ") != strings.Join(pool, " ") {
		t.Fatalf("%+v", got)
	}
	for name, c := range map[string]struct {
		a    ApplyArgs
		code string
	}{
		"no such pool":         {ApplyArgs{Routes: []Route{{Port: 9000, Upstream: pool[0], Pool: at(0)}}}, agent.CodeInvalid},
		"a pool with a page":   {ApplyArgs{Pools: [][]string{pool}, Routes: []Route{{Port: 9000, Page: PageNotRunning, Pool: at(0)}}}, agent.CodeInvalid},
		"a member outside":     {ApplyArgs{Pools: [][]string{{pool[0], "10.250.7.1:80"}}, Routes: []Route{{Port: 9000, Upstream: pool[0], Pool: at(0)}}}, agent.CodePolicy},
		"a member not address": {ApplyArgs{Pools: [][]string{{pool[0], "web:80"}}, Routes: []Route{{Port: 9000, Upstream: pool[0], Pool: at(0)}}}, agent.CodeInvalid},
		"more than 20 members": {ApplyArgs{Pools: [][]string{strings.Split(strings.Repeat("10.250.7.2:80 ", 21), " ")[:21]}, Routes: []Route{{Port: 9000, Upstream: pool[0], Pool: at(0)}}}, agent.CodeInvalid},
		"too many pools":       {ApplyArgs{Pools: make([][]string, MaxRoutes+MaxDomains+1)}, agent.CodeInvalid},
		"a domain's no such":   {ApplyArgs{Domains: []DomainSpec{{Host: "a.example.com", Upstream: pool[0], Pool: at(2)}}}, agent.CodeInvalid},
		"a domain without one": {ApplyArgs{Pools: [][]string{pool}, Domains: []DomainSpec{{Host: "a.example.com", Pool: at(0)}}}, agent.CodeInvalid},
	} {
		if err := applyArgs(t, r, c.a); !IsCode(err, c.code) {
			t.Errorf("%s: %v", name, err)
		}
	}
}

// On a remote server a member that is not running is left out, never refused; the upstream is
// one that runs, and with none running the route says so.
func TestAPoolNeverBlocksAServer(t *testing.T) {
	f := &fakeDesired{}
	r := remoteRig(t, func(d *Deps) { d.Proxy = f })
	up := func(ip string) *fakeContainer {
		return r.fd.add(&fakeContainer{Name: "sd-p-web-d1-a1-" + ip, Labels: ours(nil), IP: ip, Configured: ip})
	}
	a, b := up("10.250.7.2"), up("10.250.7.3")
	pool := []string{"10.250.7.2:80", "10.250.7.3:80", "10.250.7.4:80"}
	args := ApplyArgs{Pools: [][]string{pool}, Routes: []Route{}, Domains: []DomainSpec{{Host: "a.example.com", Upstream: pool[0], Pool: at(0)}}}
	apply := func(step string) {
		t.Helper()
		if err := applyArgs(t, r, args); err != nil {
			t.Fatalf("%s: %v", step, err)
		}
	}
	apply("one member just stopped")
	a.State = "exited"
	apply("the upstream stopped")
	b.State = "exited"
	apply("all stopped")
	// The hub is told how many were left out, so that it sends the list again.
	if res, err := r.cl.ProxyApplyArgs(context.Background(), args); err != nil || res.LeftOut != 3 {
		t.Fatal(res.LeftOut, err)
	}
	if len(f.want) != 4 {
		t.Fatal(len(f.want))
	}
	got := []string{}
	for _, d := range f.want[:3] {
		x := d.TLS.Domains[0]
		got = append(got, fmt.Sprintf("%s %s %t", x.Upstream, strings.Join(x.Pool, ","), x.Static != nil))
	}
	want := []string{
		"10.250.7.2:80 10.250.7.2:80,10.250.7.3:80 false",
		"10.250.7.3:80  false",
		"  true",
	}
	if !slices.Equal(got, want) {
		t.Fatalf("%q", got)
	}
	// Without a pool a stopped upstream is refused, as before.
	err := applyArgs(t, r, ApplyArgs{Domains: []DomainSpec{{Host: "a.example.com", Upstream: pool[0]}}})
	if !IsCode(err, agent.CodePolicy) {
		t.Fatal(err)
	}
}

func TestAnAgentSaysItSharesRequests(t *testing.T) {
	if !instancesSupported {
		t.Fatal("instances/1 is off")
	}
}

// An extra process carries its mark: the agent takes it, the ownership rule does not count
// it, and a repeated create (a lost answer) still finds the container its own.
func TestAProcessContainerIsMadeOnceAndStaysOurs(t *testing.T) {
	r := newRig(t)
	a := goodCreate()
	a.Spec.Labels[LabelProcess] = "worker"
	first, err := r.create(a)
	if err != nil || first.Existed {
		t.Fatal(first, err)
	}
	again, err := r.create(a)
	if err != nil || !again.Existed || again.ID != first.ID {
		t.Fatal(again, err)
	}
	st, err := r.cl.ContainerInspect(context.Background(), first.ID)
	if err != nil || !st.Owned {
		t.Fatal(st, err)
	}
	a.Spec.Labels["io.example.other"] = "1"
	if _, err := r.create(a); !IsCode(err, agent.CodePolicy) {
		t.Fatal(err)
	}
}

// An image may not bring the process mark with it: no container is made from it.
func TestAnImageWithTheProcessMarkIsRefused(t *testing.T) {
	r := newRig(t)
	r.fd.mu.Lock()
	r.fd.images[imgID] = `{"Id":"` + imgID + `","Config":{"Labels":{"` + LabelProcess + `":"worker"}}}`
	r.fd.mu.Unlock()
	if _, err := r.create(goodCreate()); !IsCode(err, agent.CodePolicy) {
		t.Fatal(err)
	}
	if r.fd.called("POST /containers/create") != 0 {
		t.Fatal("a create reached Docker")
	}
}
