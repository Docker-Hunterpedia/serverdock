package agentops

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/Docker-Hunterpedia/serverdock/internal/agent/dockerapi"
)

// While database access is open, or when that cannot be read, a container made with raw
// sockets is not started.
func TestPortsMayStartFailsClosed(t *testing.T) {
	info := func(drop ...string) dockerapi.ContainerInfo { return dockerapi.ContainerInfo{CapDrop: drop} }
	for name, c := range map[string]struct {
		open bool
		err  error
		drop []string
		want string
	}{
		"closed":            {},
		"open":              {open: true, want: "redeploy the app"},
		"unreadable":        {err: errors.New("database is locked"), want: "cannot be read"},
		"made with no drop": {open: true, drop: []string{"MKNOD"}, want: "redeploy the app"},
		"made with it":      {open: true, drop: []string{"NET_RAW"}},
		"as Docker says it": {err: errors.New("x"), drop: []string{"CAP_NET_RAW"}},
	} {
		h := &handlers{Deps: Deps{DatabaseAccess: func(context.Context) (bool, error) { return c.open, c.err }}}
		err := h.portsMayStart(t.Context(), info(c.drop...))
		if (c.want == "") != (err == nil) || err != nil && !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: %v, want %q", name, err, c.want)
		}
	}
	if err := (&handlers{}).portsMayStart(t.Context(), info()); err != nil {
		t.Errorf("no server beside the agent: %v", err)
	}
}
