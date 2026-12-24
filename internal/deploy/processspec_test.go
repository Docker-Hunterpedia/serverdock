package deploy

import (
	"strings"
	"testing"

	"github.com/Docker-Hunterpedia/serverdock/internal/policy"
)

// With project networks on, as in production, an extra process is built, marked and has no
// name there; the main process keeps the service's name and no mark (plan 0043).
func TestBuildCreateOfAnExtraProcessOnAProjectNetwork(t *testing.T) {
	in := CreateInput{ProjectName: "p", ServiceName: "web", ProjectID: 3, ServiceID: 7, DeployID: 12, Attempt: 1,
		ImageID: "sha256:" + strings.Repeat("a", 64), IP: "10.250.7.2", Network: "serverdock-01234567", Subnet: "10.250.7.0/24",
		Instance: "0123456789abcdef0123456789abcdef", ProjectNetwork: true}
	name := policy.ProjectNetworkName(in.Instance, 3)
	main, err := BuildCreate(in)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := main.Spec.Labels[policy.LabelProcess]; ok || len(main.Spec.NetworkingConfig.EndpointsConfig[name].Aliases) != 1 {
		t.Fatal(main.Spec.Labels, main.Spec.NetworkingConfig.EndpointsConfig[name])
	}
	in.K, in.Process = 2, "worker"
	extra, err := BuildCreate(in)
	if err != nil {
		t.Fatal(err)
	}
	if extra.Spec.Labels[policy.LabelProcess] != "worker" || len(extra.Spec.NetworkingConfig.EndpointsConfig[name].Aliases) != 0 {
		t.Fatal(extra.Spec.Labels, extra.Spec.NetworkingConfig.EndpointsConfig[name])
	}
}
