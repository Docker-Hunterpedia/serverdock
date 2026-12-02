package agentops

import (
	"strings"
	"testing"

	"github.com/Docker-Hunterpedia/serverdock/internal/agent"
	"github.com/Docker-Hunterpedia/serverdock/internal/agent/dockerapi"
	"github.com/Docker-Hunterpedia/serverdock/internal/policy"
)

func withProjectNet(name string) CreateArgs {
	a := goodCreate()
	a.Spec.NetworkingConfig.EndpointsConfig[name] = dockerapi.EndpointConfig{Aliases: []string{"api"}}
	return a
}

// The agent inspects the project network before it asks Docker to create: it must exist
// (a distinct, fixed not_found), be this install's for the container's own project, and
// be internal. None of the refusals reaches Docker's create.
func TestCreateInspectsTheProjectNetworkBeforeDocker(t *testing.T) {
	other := policy.ProjectNetworkName(testInstance, 4)
	foreignInstance := ourPNet("3", "10.250.0.0/25")
	foreignInstance.Labels[LabelInstance] = strings.Repeat("f", 32)
	noManaged := ourPNet("3", "10.250.0.0/25")
	delete(noManaged.Labels, LabelManaged)
	external := ourPNet("3", "10.250.0.0/25")
	external.Internal = false
	wrongProject := ourPNet("4", "10.250.0.0/25") // labelled for project 4, named for 3
	type tc struct {
		name string
		net  *fakeNet
		args CreateArgs
		code string
		msg  string
	}
	for _, c := range []tc{
		{"missing", nil, withProjectNet(pnet3), agent.CodeNotFound, MsgProjectNetworkMissing},
		{"another install's label", foreignInstance, withProjectNet(pnet3), agent.CodeRefusedUnowned, "not this install's"},
		{"not managed", noManaged, withProjectNet(pnet3), agent.CodeRefusedUnowned, "not this install's"},
		{"not internal", external, withProjectNet(pnet3), agent.CodeRefusedUnowned, "not internal"},
		{"labelled for another project", wrongProject, withProjectNet(pnet3), agent.CodeRefusedUnowned, "not this install's"},
		{"another project's network", ourPNet("3", "10.250.0.0/25"), withProjectNet(other), agent.CodePolicy, "own project"},
		{"a foreign network name", nil, withProjectNet("bridge"), agent.CodePolicy, "project network"},
		{"another install's name", nil, withProjectNet(policy.ProjectNetworkName(strings.Repeat("e", 32), 3)), agent.CodePolicy, "project network"},
	} {
		r := newRig(t)
		if c.net != nil {
			r.fd.pnets[pnet3] = c.net
		}
		_, err := r.create(c.args)
		wantCode(t, err, c.code)
		if !strings.Contains(err.Error(), c.msg) {
			t.Errorf("%s: %v, want %q", c.name, err, c.msg)
		}
		if n := r.fd.called("POST /containers/create"); n != 0 {
			t.Errorf("%s: Docker was asked to create", c.name)
		}
		if (c.name == "missing") != IsProjectNetworkMissing(err) {
			t.Errorf("%s: IsProjectNetworkMissing = %v", c.name, IsProjectNetworkMissing(err))
		}
	}
	// A good one goes through, with the body Docker receives carrying both endpoints.
	r := newRig(t)
	r.fd.pnets[pnet3] = ourPNet("3", "10.250.0.0/25")
	if _, err := r.create(withProjectNet(pnet3)); err != nil {
		t.Fatal(err)
	}
	if n := r.fd.called("POST /containers/create"); n != 1 || !strings.Contains(string(r.fd.createBodies[0]), `"`+pnet3+`":{"Aliases":["api"]}`) {
		t.Errorf("create calls %d, body %s", n, r.fd.createBodies)
	}
	// A create with only the app network never inspects a project network.
	r2 := newRig(t)
	if _, err := r2.create(goodCreate()); err != nil {
		t.Fatal(err)
	}
	if n := r2.fd.called("GET /networks/" + pnet3); n != 0 {
		t.Errorf("a project network was inspected for a plain create: %d", n)
	}
	// Two extra networks are refused outright.
	three := withProjectNet(pnet3)
	three.Spec.NetworkingConfig.EndpointsConfig[other] = dockerapi.EndpointConfig{Aliases: []string{"x"}}
	r3 := newRig(t)
	r3.fd.pnets[pnet3] = ourPNet("3", "10.250.0.0/25")
	_, err := r3.create(three)
	wantCode(t, err, agent.CodePolicy)
	if r3.fd.called("POST /containers/create") != 0 {
		t.Error("three networks reached Docker")
	}
}

// A 404 from Docker's create (the network vanished after the inspect, or the image is
// gone) is told apart by inspecting again: only a network that is really missing gets the
// distinct answer the control plane acts on.
func TestCreate404IsClassifiedByInspectingTheNetworkAgain(t *testing.T) {
	for _, gone := range []bool{true, false} {
		r := newRig(t)
		r.fd.pnets[pnet3] = ourPNet("3", "10.250.0.0/25")
		r.fd.createNotFound = func() {
			if gone {
				delete(r.fd.pnets, pnet3)
			}
		}
		_, err := r.create(withProjectNet(pnet3))
		wantCode(t, err, agent.CodeNotFound)
		if got := IsProjectNetworkMissing(err); got != gone {
			t.Errorf("network gone=%v: IsProjectNetworkMissing = %v (%v)", gone, got, err)
		}
	}
}
