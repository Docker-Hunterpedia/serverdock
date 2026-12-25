package agentops

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/Docker-Hunterpedia/serverdock/internal/agent"
)

// D3-2: every op that changes or reads for a copy takes the id and the creation time, and
// refuses a container of ServerDock. The fake Docker fails the test on any request but a GET,
// so a refusal that came after a change would be seen.
func TestAdoptOpsRefuseAnotherContainer(t *testing.T) {
	d := newAdoptDocker()
	d.container(t, 'a', "web", []any{volumeMount("data", "/data")}, nil)
	ours := d.container(t, 'b', "ours", []any{volumeMount("data", "/data")}, nil)
	sub(ours, "Config")["Labels"] = map[string]any{"serverdock.managed": "1"}
	for _, c := range d.containers {
		c["Created"] = "2026-12-25T04:00:00.5Z"
		sub(c, "State")["Status"] = "exited"
	}
	h := &handlers{Deps: Deps{Docker: d.serve(t), Instance: strings.Repeat("4", 32),
		AdoptFolder: func(p string) (string, error) { return p, nil }}}
	wrongTime := AdoptRef{ID: adoptID('a'), Created: 1798171200 + 1}
	mine := AdoptRef{ID: adoptID('b'), Created: 1798171200}
	gone := AdoptRef{ID: adoptID('c'), Created: 1798171200}
	vol := "sd-44444444-s1-data"
	args := func(r AdoptRef) map[string]any {
		return map[string]any{
			agent.OpAdoptPolicy: AdoptPolicyArgs{Ref: r, Name: "no"},
			agent.OpAdoptStop:   AdoptStopArgs{Ref: r, GraceS: 1},
			agent.OpAdoptStart:  AdoptStartArgs{Ref: r},
			agent.OpAdoptCopy:   AdoptCopyArgs{Ref: r, Target: "/data", Kind: AdoptVolume, Source: "data", Volume: vol, Service: 1},
			agent.OpAdoptFile:   AdoptFileArgs{Ref: r, Target: "/data", Source: "/srv/x"},
		}
	}
	ops := h.adoptOps()
	if len(ops) != len(args(mine)) {
		t.Fatalf("an op has no row in this table: %d", len(ops))
	}
	for name, ref := range map[string]struct {
		ref  AdoptRef
		code string
	}{"another creation time": {wrongTime, agent.CodeConflict}, "our label": {mine, agent.CodeRefusedUnowned}, "gone": {gone, agent.CodeNotFound}} {
		for op, in := range args(ref.ref) {
			if spec, ok := agent.SpecFor(op); !ok || spec.RemoteOK || spec.EnrolledOK {
				t.Fatalf("%s is served to more than this server's own agent", op)
			}
			raw, err := json.Marshal(in)
			if err != nil {
				t.Fatal(err)
			}
			_, err = ops[op](context.Background(), raw, nil)
			var oe *agent.OpError
			if !errors.As(err, &oe) || oe.Code != ref.code {
				t.Errorf("%s, %s: %v", op, name, err)
			}
		}
	}
}
