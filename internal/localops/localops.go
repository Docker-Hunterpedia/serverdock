// Package localops serves the database ops of plan 0042 that only the server's own agent
// has: they run inside a database's container, and the agent of an enrolled server does not
// link this package.
package localops

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"strconv"

	"github.com/Docker-Hunterpedia/serverdock/internal/agent"
	"github.com/Docker-Hunterpedia/serverdock/internal/agent/dockerapi"
	"github.com/Docker-Hunterpedia/serverdock/internal/agentops"
)

// Docker is what the ops need of the Docker client.
type Docker interface {
	ContainerInspect(ctx context.Context, idOrName string) (dockerapi.ContainerInfo, error)
	ExecCreate(ctx context.Context, container string, argv, env []string) (string, error)
	ExecStart(ctx context.Context, id string, stdout, stderr io.Writer) (int, error)
	ExecExitCode(ctx context.Context, id string) (int, error)
}

// Deps is what Handlers needs. Instance is this install's id.
type Deps struct {
	Docker   Docker
	Instance string
	// Dial opens a connection from the agent to a container; nil is the system's dialer.
	Dial func(ctx context.Context, network, addr string) (net.Conn, error)
	// TTY serves the web terminal (plan 0047); nil leaves its op out.
	TTY TTYDocker
	// Helpers serves the database helpers of upgrades; nil leaves their ops out.
	Helpers *Helpers
}

type handlers struct{ Deps }

// Handlers are the ops served here, to add to the local agent's table.
func Handlers(d Deps) map[string]agent.Handler {
	if d.Dial == nil {
		d.Dial = (&net.Dialer{}).DialContext
	}
	h := &handlers{d}
	ops := map[string]agent.Handler{
		agent.OpDBReady:         h.ready,
		agent.OpDBCheck:         h.check,
		agent.OpDBScramSecret:   h.scramSecret,
		agent.OpExecEnd:         h.execEnd,
		agent.OpExplorerRead:    h.explorerRead,
		agent.OpExplorerAccount: h.explorerAccount,
		agent.OpDBHealth:        h.dbHealth,
		agent.OpDBSlowQueries:   h.dbSlowQueries,
	}
	if d.TTY != nil {
		ops[agent.OpExecTTY] = h.execTTY
	}
	if d.Helpers != nil {
		ops[agent.OpDBSetPassword] = h.setPassword
		ops[agent.OpVolumeVersion] = h.volumeVersion
		ops[agent.OpConvertStart] = h.convertStart
		ops[agent.OpConvertDump] = h.convertDump
		ops[agent.OpConvertLoad] = h.convertLoad
		ops[agent.OpConvertEnd] = h.convertEnd
	}
	return ops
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

// dockerErr keeps Docker's own words out of the answer: an exec's error can repeat what it
// was given.
func dockerErr(ctx context.Context, err error) error {
	switch {
	case errors.Is(err, dockerapi.ErrNotFound):
		return opErr(agent.CodeNotFound, "not found")
	case ctx.Err() != nil:
		return opErr(agent.CodeTimeout, "timed out")
	}
	return opErr(agent.CodeDocker, "the Docker request failed")
}

// container is the running container of the service that a deploy of this install made.
// ours reports whether the inspected container is this install's app container of the service.
func (h *handlers) ours(info dockerapi.ContainerInfo, id string, service int64) bool {
	l := info.Labels
	return info.ID == id && !info.LabelsDropped && l[agentops.LabelManaged] == "1" && l[agentops.LabelInstance] == h.Instance &&
		l[agentops.LabelService] == strconv.FormatInt(service, 10) && l[agentops.LabelDeploy] != ""
}

func (h *handlers) container(ctx context.Context, id string, service int64) (dockerapi.ContainerInfo, error) {
	info, err := h.Docker.ContainerInspect(ctx, id)
	if err != nil {
		return info, dockerErr(ctx, err)
	}
	if !h.ours(info, id, service) {
		return info, opErr(agent.CodeRefusedUnowned, "the container is not this service's ServerDock container")
	}
	if !info.State.Running {
		return info, opErr(agent.CodeConflict, "the database is not running")
	}
	return info, nil
}

// maxOutput bounds what is kept of a client program's output.
const maxOutput = 256 << 10

type capped struct{ bytes.Buffer }

func (c *capped) Write(p []byte) (int, error) {
	if room := maxOutput - c.Len(); room > 0 {
		c.Buffer.Write(p[:min(room, len(p))])
	}
	return len(p), nil
}

// run runs a client program in the database's container. env may hold a password; argv
// never does.
func (h *handlers) run(ctx context.Context, container string, argv, env []string) (stdout, stderr string, code int, err error) {
	id, err := h.Docker.ExecCreate(ctx, container, argv, env)
	if err != nil {
		return "", "", -1, dockerErr(ctx, err)
	}
	var o, e capped
	code, err = h.Docker.ExecStart(ctx, id, &o, &e)
	if err != nil {
		return "", "", -1, dockerErr(ctx, err)
	}
	return o.String(), e.String(), code, nil
}
