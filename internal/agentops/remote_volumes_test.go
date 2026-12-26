package agentops

import (
	"encoding/json"
	"testing"

	"github.com/Docker-Hunterpedia/serverdock/internal/agent"
)

// An enrolled server's agent says which volumes a container mounts only when asked: a hub that
// does not ask reads what it always read.
func TestRemoteInspectSaysVolumesWhenAsked(t *testing.T) {
	r := remoteRig(t)
	c := r.fd.add(&fakeContainer{Name: "sd-p-web-d1-a1", Labels: ours(nil), IP: "10.250.7.2", Configured: "10.250.7.2",
		Mounts: []map[string]any{{"Type": "volume", "Name": "sd-01234567-s7-data", "Destination": "/data"}}})
	for _, ask := range []bool{false, true} {
		args := map[string]any{"id": containerID(c.Name)}
		if ask {
			args["volumes"] = true
		}
		raw, err := r.rawCall(agent.OpContainerInspect, args)
		if err != nil {
			t.Fatal(err)
		}
		var got ContainerState
		if err := json.Unmarshal(raw, &got); err != nil {
			t.Fatal(err)
		}
		if (len(got.Volumes) == 1) != ask {
			t.Errorf("asked %v: volumes %+v", ask, got.Volumes)
		}
	}
}
