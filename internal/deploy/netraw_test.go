package deploy

import (
	"slices"
	"testing"

	"github.com/Docker-Hunterpedia/serverdock/internal/policy"
)

// Every app, database and task container is made without NET_RAW; an agent without
// noraw/1 gets the request it always got.
func TestContainersDropNetRaw(t *testing.T) {
	in := CreateInput{
		ProjectName: "p", ServiceName: "a", ProjectID: 1, ServiceID: 1, DeployID: 1, Attempt: 1, ContainerPort: 80,
		ImageID: "sha256:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa", IP: "10.250.7.2",
		Network: "serverdock-01234567", Subnet: "10.250.7.0/24", Instance: "0123456789abcdef0123456789abcdef",
	}
	for _, drop := range []bool{true, false} {
		in.NoRaw = drop
		var want []string
		if drop {
			want = []string{policy.NetRaw}
		}
		c, err := BuildCreate(in)
		if err != nil {
			t.Fatal(err)
		}
		task, err := BuildTask(in, 5, []string{"true"})
		if err != nil {
			t.Fatal(err)
		}
		if !slices.Equal(c.Spec.HostConfig.CapDrop, want) || !slices.Equal(task.Spec.HostConfig.CapDrop, want) {
			t.Errorf("drop %t: %v %v", drop, c.Spec.HostConfig.CapDrop, task.Spec.HostConfig.CapDrop)
		}
	}
	old := &Runner{bundled: true, lease: &Lease{}}
	if old.dropsNetRaw() {
		t.Error("an agent without noraw/1 was given the drop")
	}
	local := &Runner{bundled: true, server: Server{Local: true}, lease: &Lease{}}
	if !local.dropsNetRaw() || !(&Runner{}).dropsNetRaw() {
		t.Error("the drop is missing on this server")
	}
}
