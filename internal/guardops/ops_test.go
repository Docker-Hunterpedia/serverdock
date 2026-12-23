package guardops

import (
	"testing"

	"github.com/Docker-Hunterpedia/serverdock/internal/agent"
	"github.com/Docker-Hunterpedia/serverdock/internal/agent/proxy"
)

// The guard is there beside a proxy only, and its handlers make the agent announce guard/1.
func TestNew(t *testing.T) {
	if g := New(t.TempDir(), nil, nil); g != nil {
		t.Errorf("%T", g)
	}
	g := New(t.TempDir(), proxy.NewApplier(proxy.Config{DataDir: t.TempDir()}), nil)
	if g == nil || g.Handlers()[agent.OpGuardPut] == nil || g.Handlers()[agent.OpGuardRead] == nil {
		t.Fatal("no guard")
	}
}
