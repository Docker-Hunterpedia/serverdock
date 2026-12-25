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
	"github.com/Docker-Hunterpedia/serverdock/internal/policy"
)

// exec_tty, the terminal in an app's container (plan 0047). Whatever ends it, this handler
// ends the shell and what it started before it answers (EndMarked). Nothing that is typed
// or shown is kept or logged.

// TTYDocker is what the terminal needs of the Docker client besides Docker.
type TTYDocker interface {
	ExecCreateTTY(ctx context.Context, container string, argv, env []string) (string, error)
	ExecAttachTTY(ctx context.Context, id string) (io.ReadWriteCloser, error)
	ExecResize(ctx context.Context, id string, cols, rows int) error
}

// The shells that are tried, in this order. No argv of the terminal comes from input.
var shells = [...]string{"/bin/bash", "/bin/sh"}

// ttyPeerWait is how long the handler waits, after its own end frame, for the panel's.
const ttyPeerWait = 5 * time.Second

func (h *handlers) execTTY(ctx context.Context, raw json.RawMessage, o *agent.Out) (any, error) {
	var a agentops.ExecTTYArgs
	if err := decode(raw, &a); err != nil {
		return nil, err
	}
	info, err := h.Docker.ContainerInspect(ctx, a.Container)
	if err != nil {
		return nil, dockerErr(ctx, err)
	}
	// ServerDock's own containers beside an app (tasks, one-off commands) are not the app.
	if !h.ours(info, a.Container, a.Service) || info.Labels[policy.LabelTask] != "" {
		return nil, opErr(agent.CodeRefusedUnowned, "the container is not this service's ServerDock container")
	}
	if !info.State.Running {
		return nil, opErr(agent.CodeConflict, "the container is not running")
	}
	shell := ""
	for _, s := range shells {
		_, _, code, err := h.run(ctx, a.Container, []string{s, "-c", "exit 0"}, nil)
		if err == nil && code == 0 {
			shell = s
			break
		}
		if ctx.Err() != nil {
			return nil, dockerErr(ctx, ctx.Err())
		}
	}
	if shell == "" {
		return nil, opErr(agent.CodeConflict, "%s", agentops.MsgNoShell)
	}

	streamCtx, stopStream := context.WithCancel(ctx)
	defer stopStream()
	in, out, release, err := o.Duplex(streamCtx)
	if err != nil {
		return nil, err
	}
	defer release()
	opened := time.Now()
	execID, err := h.TTY.ExecCreateTTY(ctx, a.Container, []string{shell}, []string{"TERM=xterm-256color", MarkerEnv + "=" + a.ID})
	if err != nil {
		return nil, dockerErr(ctx, err)
	}
	// From here a shell may exist, so every way out ends what carries the marker.
	ended := false
	end := func() bool {
		ended = true
		return EndMarked(ctx, h.Docker, a.Container, a.ID, execID, time.Since(opened))
	}
	defer func() {
		if !ended {
			end()
		}
	}()
	// The panel records the id before the shell runs, so that it can ask after it later.
	if err := agentops.WriteTTYFrame(out, agentops.TTYStarted, []byte(execID)); err != nil {
		return nil, err
	}
	conn, err := h.TTY.ExecAttachTTY(ctx, execID)
	if err != nil {
		return nil, dockerErr(ctx, err)
	}
	defer conn.Close()

	read := make(chan struct{}) // the panel's frames have ended
	go func() {
		defer close(read)
		defer conn.Close() // ends the copy below
		buf := make([]byte, agentops.TTYMaxPayload)
		for {
			typ, p, err := agentops.ReadTTYFrame(in, buf)
			if err != nil {
				return
			}
			switch typ {
			case agentops.TTYData, agentops.TTYAnswer:
				if _, err := conn.Write(p); err != nil {
					drain(in, buf)
					return
				}
			case agentops.TTYResize:
				if s, err := agentops.ParseTTYSize(p); err == nil {
					_ = h.TTY.ExecResize(ctx, execID, s.Cols, s.Rows)
				}
			case agentops.TTYEnd:
				return
			}
		}
	}()
	// A cancelled op (the agent stops) must not wait for the program to print something.
	stop := context.AfterFunc(ctx, func() { conn.Close() })
	defer stop()
	buf := make([]byte, agentops.TTYMaxPayload)
	for {
		n, err := conn.Read(buf)
		if n > 0 && agentops.WriteTTYFrame(out, agentops.TTYData, buf[:n]) != nil {
			break
		}
		if err != nil {
			break
		}
	}
	conn.Close()

	var res agentops.ExecTTYResult
	res.Interrupted = ctx.Err() != nil // the agent stops, or the op's time is up: the shell did not exit
	res.Ended = end()
	// Still on a context of its own: ctx may be cancelled.
	ictx, cancel := context.WithTimeout(context.WithoutCancel(ctx), ttyPeerWait)
	defer cancel()
	now, err := h.Docker.ContainerInspect(ictx, a.Container)
	res.ContainerStopped = errors.Is(err, dockerapi.ErrNotFound) || err == nil && !now.State.Running

	_ = agentops.WriteTTYFrame(out, agentops.TTYEnd, nil)
	select {
	case <-read:
	case <-time.After(ttyPeerWait):
		stopStream() // the panel does not answer: its read ends now
		<-read
	}
	return res, nil
}

// drain reads the panel's frames to their end after the shell takes no more input.
func drain(r io.Reader, buf []byte) {
	for {
		typ, _, err := agentops.ReadTTYFrame(r, buf)
		if err != nil || typ == agentops.TTYEnd {
			return
		}
	}
}
