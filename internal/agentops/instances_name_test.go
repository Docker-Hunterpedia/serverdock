package agentops

import (
	"testing"

	"github.com/Docker-Hunterpedia/serverdock/internal/agent/dockerapi"
)

func TestContainerNamesOfFurtherContainers(t *testing.T) {
	r := newRig(t)
	for _, bad := range []string{"sd-p-web-d1-a1-i1", "sd-p-web-d1-a1-i0", "sd-p-web-d1-a1-i21", "sd-p-web-d1-a1-i02", "sd-p-web-d1-a1-i", "sd-p-web-d1-a1-i2-i3", "sd-p-web-d1-a1-x2"} {
		a := goodCreate()
		a.Name = bad
		if _, err := r.create(a); err == nil {
			t.Errorf("%s was accepted", bad)
		}
	}
	for i, name := range []string{"sd-p-web-d1-a1-i2", "sd-p-web-d1-a1-i20"} {
		a := goodCreate()
		a.Name, a.IP = name, []string{"10.250.7.3", "10.250.7.4"}[i]
		a.Spec.NetworkingConfig.EndpointsConfig[testNet] = endpointAt(a.IP)
		res, err := r.create(a)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		st, err := r.cl.ContainerInspect(t.Context(), res.ID)
		if err != nil || st.Name != name {
			t.Fatalf("inspect of %s: %q %v", name, st.Name, err)
		}
	}
}

func endpointAt(ip string) dockerapi.EndpointConfig {
	return dockerapi.EndpointConfig{IPAMConfig: dockerapi.EndpointIPAM{IPv4Address: ip}}
}
