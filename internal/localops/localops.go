// Package localops serves the database ops of plan 0042 that only the server's own agent
// has: they run inside a database's container, and the agent of an enrolled server does not
// link this package.
package localops

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"

	"github.com/Docker-Hunterpedia/serverdock/internal/agent"
	"github.com/Docker-Hunterpedia/serverdock/internal/agent/dockerapi"
)

// Docker is what the ops need of the Docker client.
type Docker interface {
	ContainerInspect(ctx context.Context, idOrName string) (dockerapi.ContainerInfo, error)
	ExecCreate(ctx context.Context, container string, argv, env []string) (string, error)
	ExecStart(ctx context.Context, id string, stdout, stderr io.Writer) (int, error)
}

// Deps is what Handlers needs. Instance is this install's id.
type Deps struct {
	Docker   Docker
	Instance string
	// Dial opens a connection from the agent to a container; nil is the system's dialer.
	Dial func(ctx context.Context, network, addr string) (net.Conn, error)
}

type handlers struct{ Deps }

// Handlers are the ops served here, to add to the local agent's table.
func Handlers(d Deps) map[string]agent.Handler {
	if d.Dial == nil {
		d.Dial = (&net.Dialer{}).DialContext
	}
	h := &handlers{d}
	return map[string]agent.Handler{
		agent.OpDBReady: h.ready,
	}
}

func opErr(code, format string, a ...any) *agent.OpError {
	return &agent.OpError{Code: code, Msg: fmt.Sprintf(format, a...)}
}

func decode(raw json.RawMessage, dst interface{ Check() error }) error {
	if err := agent.DecodeArgs(raw, dst); err != nil {
		return opErr(agent.CodeInvalid, "%v", err)
	}
	if err := dst.Check(); err != nil {
		return opErr(agent.CodeInvalid, "%v", err)
	}
	return nil
}
