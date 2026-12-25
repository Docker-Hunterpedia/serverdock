package adopt

import (
	"strings"
	"testing"

	"github.com/Docker-Hunterpedia/serverdock/internal/agentops"
)

// M5 and D3-6: each way the old app can have come back, or somebody else arrived.
func TestStillStopped(t *testing.T) {
	id, other := strings.Repeat("a", 64), strings.Repeat("b", 64)
	old := []oldContainer{{ID: id, Name: "web", StartedAt: "2026-01-01T00:00:00Z"}}
	fine := func() agentops.AdoptContainer {
		return agentops.AdoptContainer{ID: id, Name: "web", ImageID: "sha256:x", StartedAt: "2026-01-01T00:00:00Z", Restart: "no",
			Mounts: []agentops.AdoptMount{{Target: "/data", Others: []string{other}, ReadBy: []string{"backup"}}}}
	}
	check := func(c agentops.AdoptContainer, allowed map[string]bool) error {
		return stillStopped(agentops.AdoptReadResult{Containers: []agentops.AdoptContainer{c}}, old, allowed)
	}
	ticked := map[string]bool{other: true}
	if err := check(fine(), ticked); err != nil {
		t.Fatalf("a ticked reader: %v", err)
	}
	// A running copy that the person left alone carries the same Compose labels.
	left := fine()
	left.Newcomers = []agentops.AdoptOther{{ID: other, Name: "web-old"}}
	if err := check(left, ticked); err != nil {
		t.Fatalf("a container left alone: %v", err)
	}
	for name, c := range map[string]struct {
		change func(*agentops.AdoptContainer)
		want   string
	}{
		"gone":          {func(c *agentops.AdoptContainer) { c.ImageID = "" }, "gone"},
		"running":       {func(c *agentops.AdoptContainer) { c.Running = true }, "runs again"},
		"restarting":    {func(c *agentops.AdoptContainer) { c.Refused = []agentops.AdoptFinding{{Field: "state"}} }, "runs again"},
		"ran meanwhile": {func(c *agentops.AdoptContainer) { c.StartedAt = "2026-01-02T00:00:00Z" }, "started again"},
		"policy":        {func(c *agentops.AdoptContainer) { c.Restart = "always" }, "restart policy"},
		"newcomer": {func(c *agentops.AdoptContainer) {
			c.Newcomers = []agentops.AdoptOther{{ID: strings.Repeat("c", 64), Name: "web-2"}}
		}, "web-2"},
		"writer":     {func(c *agentops.AdoptContainer) { c.Mounts[0].SharedWith = []string{"cron"} }, "cron"},
		"new reader": {func(c *agentops.AdoptContainer) { c.Mounts[0].Others = []string{strings.Repeat("c", 64)} }, "not there before"},
		"too many":   {func(c *agentops.AdoptContainer) { c.Mounts[0].OthersMore = true }, "not there before"},
		"mount":      {func(c *agentops.AdoptContainer) { c.Mounts[0].Refused = "the volume is gone" }, "gone"},
	} {
		x := fine()
		c.change(&x)
		if err := check(x, ticked); err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: %v", name, err)
		}
	}
}
