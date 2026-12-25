package agentops

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"github.com/Docker-Hunterpedia/serverdock/internal/agent"
)

// The values leave adopt_read only when asked for, only on this server, and printing what
// holds them prints nothing.
func TestAdoptReadGivesValuesOnlyWhenAsked(t *testing.T) {
	const marker = "S3cr3t-marker-9a1c"
	d := newAdoptDocker()
	m := d.container(t, 'a', "web", nil, nil)
	sub(m, "Config")["Env"] = []any{"PASSWORD=" + marker}
	sub(m, "Config")["Cmd"] = []any{"serve", "--key=" + marker, "--token", "another-hidden-1"}
	m["Created"] = "2026-12-25T04:00:00.5Z"
	a := &adopter{AdoptDeps{Docker: d.serve(t), Folder: func(p string) (string, error) { return p, nil }}}
	ask := func(values bool) AdoptContainer {
		raw, _ := json.Marshal(AdoptReadArgs{Containers: []AdoptRef{{ID: adoptID('a'), Created: 1798171200}}, Values: values})
		out, err := a.read(context.Background(), raw, nil)
		if err != nil {
			t.Fatal(err)
		}
		return out.(AdoptReadResult).Containers[0]
	}
	plain := ask(false)
	if b, _ := json.Marshal(plain); plain.Raw != nil || strings.Contains(string(b), marker) {
		t.Fatalf("a value without being asked for: %s", b)
	}
	c := ask(true)
	if c.Raw == nil || len(c.Raw.Env) != 1 || c.Raw.Env[0].Value != marker || c.Raw.Command[1] != "--key="+marker {
		t.Fatalf("raw: %d variables", len(c.Raw.Env))
	}
	if s := fmt.Sprintf("%v %+v %s", c.Raw, c, c.Raw); strings.Contains(s, marker) {
		t.Fatalf("printed: %s", s)
	}
	spec, ok := agent.SpecFor(agent.OpAdoptRead)
	if !ok || spec.RemoteOK || spec.EnrolledOK {
		t.Fatalf("adopt_read must stay local: %+v", spec)
	}
	// The places are the same ones the masked command shows.
	spans := AdoptSpans(c.Raw.Env, c.Raw.Command)
	var hidden, named int
	for _, arg := range spans {
		for _, s := range arg {
			if s.Variable == "" {
				hidden++
			} else {
				named++
			}
		}
	}
	if hidden != len(c.Hidden) || named != 1 || spans[1][0].Variable != "PASSWORD" || c.Raw.Command[1][spans[1][0].From:spans[1][0].To] != marker {
		t.Fatalf("spans %+v, hidden %+v", spans, c.Hidden)
	}
}
