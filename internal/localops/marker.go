package localops

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/agent"
	"github.com/Docker-Hunterpedia/serverdock/internal/agent/dockerapi"
	"github.com/Docker-Hunterpedia/serverdock/internal/agentops"
)

// Docker has no call that ends an exec, and closing its stream leaves the program running
// (plan 0047). So a program that must be endable is started with MarkerEnv set to a random
// id, which its children inherit, and EndMarked ends whatever carries it. The terminal and
// the explorer's client programs use this.

// MarkerEnv is the variable that marks an exec and everything it starts.
const MarkerEnv = "SERVERDOCK_TERMINAL"

// EndMarkedWait bounds EndMarked.
const EndMarkedWait = 8 * time.Second

// markerScript is constant; the id is its only argument. It reads the environment of the
// processes of the container's own user, sends HUP to the marked ones and, after 2 seconds,
// KILL. Exit 0: none is left; 3: the image has no grep; 4: one is left.
const markerScript = `command -v grep >/dev/null 2>&1 || exit 3
found() { for p in /proc/[0-9]*; do grep -q "SERVERDOCK_TERMINAL=$1" "$p/environ" 2>/dev/null && echo "${p#/proc/}"; done; }
pids=$(found "$1")
[ -z "$pids" ] && exit 0
kill -HUP $pids 2>/dev/null
sleep 2
pids=$(found "$1")
[ -z "$pids" ] && exit 0
kill -KILL $pids 2>/dev/null
sleep 1
[ -z "$(found "$1")" ] || exit 4
`

// EndMarked ends what carries the marker id in the container, and reports whether that is
// confirmed: no marked process is left and Docker says that the exec no longer runs. A
// stopped or missing container counts as ended. False means that it may still run, also when
// execID is empty, because Docker then cannot be asked. It runs on a context of its own
// (EndMarkedWait), since it is called when the stream's is cancelled. The caller has already
// checked that the container is the app's own.
func EndMarked(ctx context.Context, d Docker, container, id, execID string) bool {
	if !agentops.ValidMarkerID(id) {
		return false
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), EndMarkedWait)
	defer cancel()
	gone := func() bool {
		info, err := d.ContainerInspect(ctx, container)
		if err != nil {
			return errors.Is(err, dockerapi.ErrNotFound)
		}
		return !info.State.Running
	}
	if gone() {
		return true
	}
	ex, err := d.ExecCreate(ctx, container, []string{"/bin/sh", "-c", markerScript, "sh", id}, nil)
	if err != nil {
		return gone()
	}
	if code, err := d.ExecStart(ctx, ex, io.Discard, io.Discard); err != nil || code != 0 {
		return gone()
	}
	if execID == "" {
		return false
	}
	if _, err := d.ExecExitCode(ctx, execID); err != nil { // waits until it has stopped
		return gone()
	}
	return true
}

// execEnd serves exec_end.
func (h *handlers) execEnd(ctx context.Context, raw json.RawMessage, _ *agent.Out) (any, error) {
	var a agentops.ExecEndArgs
	if err := decode(raw, &a); err != nil {
		return nil, err
	}
	if err := a.Check(); err != nil {
		return nil, opErr(agent.CodeInvalid, "%s", err.Error())
	}
	info, err := h.Docker.ContainerInspect(ctx, a.Container)
	switch {
	case errors.Is(err, dockerapi.ErrNotFound):
		return agentops.ExecEndResult{Ended: true}, nil
	case err != nil:
		return nil, dockerErr(ctx, err)
	}
	if !h.ours(info, a.Container, a.Service) {
		return nil, opErr(agent.CodeRefusedUnowned, "the container is not this service's ServerDock container")
	}
	return agentops.ExecEndResult{Ended: EndMarked(ctx, h.Docker, a.Container, a.ID, a.ExecID)}, nil
}
