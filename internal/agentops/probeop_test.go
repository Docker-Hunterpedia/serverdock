package agentops

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/Docker-Hunterpedia/serverdock/internal/probe"
)

// probe_run checks the request whatever the panel sends, and runs one call at a time.
func TestProbeRunLimits(t *testing.T) {
	h := &handlers{}
	call := func(a ProbeArgs) error {
		raw, _ := json.Marshal(a)
		_, err := h.probeRun(context.Background(), raw, nil)
		return err
	}
	good := probe.Request{ID: 1, Kind: probe.KindTCP, Address: "example.com:443"}
	if call(ProbeArgs{}) == nil {
		t.Error("an empty call is served")
	}
	if call(ProbeArgs{Checks: make([]probe.Request, probe.MaxChecks+1)}) == nil {
		t.Error("26 checks are served")
	}
	bad := probe.Request{ID: 1, Kind: probe.KindHTTP, Address: "https://u:secret-token@example.com/", StatusMin: 200, StatusMax: 399}
	if err := call(ProbeArgs{Checks: []probe.Request{bad}}); err == nil || strings.Contains(err.Error(), "secret-token") {
		t.Errorf("an address with a user: %v", err)
	}
	h.probing.Lock()
	defer h.probing.Unlock()
	if err := call(ProbeArgs{Checks: []probe.Request{good}}); err == nil || !strings.Contains(err.Error(), "still being asked") {
		t.Errorf("a second call: %v", err)
	}
}
