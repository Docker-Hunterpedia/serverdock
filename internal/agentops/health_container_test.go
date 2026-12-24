package agentops

import (
	"testing"

	"github.com/Docker-Hunterpedia/serverdock/internal/agent"
)

// Kind "container" is what Docker's own health check says, of this install's containers only.
func TestHealthCheckOfKindContainer(t *testing.T) {
	r := newRig(t)
	for status, want := range map[string]HealthResult{
		"healthy":   {OK: true},
		"starting":  {Err: "Docker's health check has not passed yet"},
		"unhealthy": {Err: "Docker's health check says unhealthy"},
		"":          {Err: NoHealthCheck},
	} {
		c := r.fd.add(&fakeContainer{Name: "h" + status, Labels: ours(nil), Health: status})
		got, err := r.cl.HealthCheck(ctx5(t), HealthArgs{Target: c.ID, Kind: KindContainer})
		if err != nil || got != want {
			t.Errorf("%q: %+v %v", status, got, err)
		}
	}
	other := r.fd.add(&fakeContainer{Name: "theirs", Labels: map[string]string{}, Health: "healthy"})
	if _, err := r.cl.HealthCheck(ctx5(t), HealthArgs{Target: other.ID, Kind: KindContainer}); !IsCode(err, agent.CodeRefusedUnowned) {
		t.Error("another's container:", err)
	}
	for name, a := range map[string]HealthArgs{
		"a name":    {Target: "hhealthy", Kind: KindContainer},
		"with path": {Target: other.ID, Kind: KindContainer, Path: "/"},
		"address":   {Target: "10.250.7.2:80", Kind: KindContainer},
	} {
		if _, err := r.cl.HealthCheck(ctx5(t), a); !IsCode(err, agent.CodeInvalid) {
			t.Error(name, err)
		}
	}
}
