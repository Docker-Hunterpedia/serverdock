package agentops

import (
	"context"
	"testing"

	"github.com/Docker-Hunterpedia/serverdock/internal/agent"
)

// The mark of an extra process is not a serverdock.* label, so it comes as a field of its own,
// from the local agent only, and ownership is judged on the six labels as before (plan 0067 D6).
func TestInspectSaysWhichProcessFromTheLocalAgentOnly(t *testing.T) {
	for name, remote := range map[string]bool{"local": false, "enrolled": true} {
		var r *rig
		if remote {
			r = newRigMode(t, agent.ModeEnrolled, func(d *Deps) { d.Remote = true })
		} else {
			r = newRig(t)
		}
		web := r.fd.add(&fakeContainer{Name: "sd-shop-web-d1-a1", Labels: ours(nil)})
		worker := r.fd.add(&fakeContainer{Name: "sd-shop-web-d1-a1-i2", Labels: ours(map[string]string{LabelProcess: "worker"})})
		for id, want := range map[string]string{web.ID: "", worker.ID: "worker"} {
			if remote {
				want = ""
			}
			st, err := r.cl.ContainerInspect(context.Background(), id)
			if err != nil {
				t.Fatal(name, err)
			}
			if st.Process != want || !st.Owned || len(st.Labels) != 6 {
				t.Errorf("%s: process %q, want %q; owned %v, %d labels", name, st.Process, want, st.Owned, len(st.Labels))
			}
		}
	}
}
