package agentops

import (
	"context"
	"errors"
	"log/slog"
	"strings"
	"testing"

	"github.com/Docker-Hunterpedia/serverdock/internal/agent"
)

// A start that the dropped capability refused says so; other failures do not.
func TestStartFailureNamesTheDroppedCapability(t *testing.T) {
	h := &handlers{Deps: Deps{Log: slog.New(slog.DiscardHandler)}}
	refused := opErr(agent.CodeDocker, "exec /bin/ping: operation not permitted")
	for _, c := range []struct {
		drop []string
		err  error
		hint bool
	}{
		{[]string{"NET_RAW"}, refused, true},
		{nil, refused, false},
		{[]string{"NET_RAW"}, opErr(agent.CodeDocker, "no such file"), false},
	} {
		err := h.startFail(context.Background(), agent.OpContainerStart, c.drop, c.err)
		var oe *agent.OpError
		if !errors.As(err, &oe) || strings.Contains(oe.Msg, "NET_RAW") != c.hint {
			t.Errorf("%v %v: %v", c.drop, c.err, err)
		}
	}
}
