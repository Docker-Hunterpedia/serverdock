package localops

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"sync"
	"sync/atomic"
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

// shellSearch bounds the search for a shell: an app that hangs on its disk or at its memory
// limit is when a terminal is wanted, and "end" must be heard (systems S1).
const shellSearch = 10 * time.Second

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
	shell, err := h.findShell(ctx, a.Container)
	if err != nil {
		return nil, err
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
	conn, err := h.TTY.ExecAttachTTY(ctx, execID)
	if err != nil {
		// Docker may have started it and only its answer was lost (systems S2).
		if !end() {
			return nil, opErr(agent.CodeDocker, "%s", agentops.MsgShellLeft)
		}
		return nil, dockerErr(ctx, err)
	}
	defer conn.Close()
	// Only now: the panel says "the shell could not be started" as long as it has not heard
	// this. It records the id, to ask after the shell later.
	if err := agentops.WriteTTYFrame(out, agentops.TTYStarted, []byte(execID)); err != nil {
		return nil, err
	}

	// out has two writers: the shell's output and the notice of input that was dropped.
	var outMu sync.Mutex
	write := func(typ byte, p []byte) error {
		outMu.Lock()
		defer outMu.Unlock()
		return agentops.WriteTTYFrame(out, typ, p)
	}
	dropped := make(chan struct{}, 1)
	over := make(chan struct{}) // no more notices
	var noticing sync.WaitGroup
	noticing.Go(func() {
		for {
			select {
			case <-dropped:
				_ = write(agentops.TTYNotice, nil)
			case <-over:
				return
			}
		}
	})
	// A cancelled op (the agent stops) ends the stream's read, and feedTTY then closes conn:
	// the loop below does not wait for the program to print something.
	read := make(chan struct{}) // the panel's frames have ended
	go func() {
		defer close(read)
		feedTTY(ctx, in, conn, dropped, func(s agentops.TTYSize) { _ = h.TTY.ExecResize(ctx, execID, s.Cols, s.Rows) })
	}()
	buf := make([]byte, agentops.TTYMaxPayload)
	for {
		n, err := conn.Read(buf)
		if n > 0 && write(agentops.TTYData, buf[:n]) != nil {
			break
		}
		if err != nil {
			break
		}
	}
	conn.Close()
	close(over)

	var res agentops.ExecTTYResult
	res.Interrupted = ctx.Err() != nil // the agent stops, or the op's time is up: the shell did not exit
	res.Ended = end()
	// Still on a context of its own: ctx may be cancelled.
	ictx, cancel := context.WithTimeout(context.WithoutCancel(ctx), ttyPeerWait)
	defer cancel()
	now, err := h.Docker.ContainerInspect(ictx, a.Container)
	// The stream of a shell ends a moment before Docker says that its container stopped:
	// what could not be confirmed is asked about once more, for a short while.
	for i := 0; i < 5 && !res.Ended && err == nil && now.State.Running && now.State.StartedAt.Equal(info.State.StartedAt); i++ {
		time.Sleep(100 * time.Millisecond)
		now, err = h.Docker.ContainerInspect(ictx, a.Container)
	}
	res.ContainerStopped = errors.Is(err, dockerapi.ErrNotFound) || err == nil && !now.State.Running
	// Nothing runs in a stopped container, also when it was still up at the first look.
	res.Ended = res.Ended || res.ContainerStopped
	// Stopped and started again meanwhile: nothing of the terminal is left (systems S3).
	if err == nil && !info.State.StartedAt.IsZero() && !now.State.StartedAt.Equal(info.State.StartedAt) {
		res.Ended, res.ContainerStopped = true, true
	}

	noticing.Wait()
	_ = write(agentops.TTYEnd, nil)
	select {
	case <-read:
	case <-time.After(ttyPeerWait):
		stopStream() // the panel does not answer: its read ends now
		<-read
	}
	return res, nil
}

// findShell is the first of shells that runs in the container. "No shell" is said only when
// a probe ran and failed, not when Docker did not answer (systems L1).
func (h *handlers) findShell(ctx context.Context, container string) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, shellSearch)
	defer cancel()
	ran := false
	var failed error
	for _, s := range shells {
		_, _, code, err := h.run(ctx, container, []string{s, "-c", "exit 0"}, nil)
		if err == nil && code == 0 {
			return s, nil
		}
		if ctx.Err() != nil {
			return "", dockerErr(ctx, ctx.Err())
		}
		if err == nil {
			ran = true
		} else {
			failed = err
		}
	}
	if !ran {
		return "", failed
	}
	return "", opErr(agent.CodeConflict, "%s", agentops.MsgNoShell)
}

// ttyQueue is how much input the shell may not have taken yet.
const ttyQueue = 64 << 10

// feedTTY reads the panel's frames and gives input and new sizes, in the order they came,
// to the shell from a queue that holds at most ttyQueue bytes of input. The reader never waits for the shell: a program that does not read its
// input must not keep "end" from being heard (systems A1). What does not fit is dropped,
// and dropped is told once until something fits again. It returns, with conn closed, when
// the frames end.
func feedTTY(ctx context.Context, in io.Reader, conn io.WriteCloser, dropped chan<- struct{}, resize func(agentops.TTYSize)) {
	type item struct {
		p    []byte
		size agentops.TTYSize // when p is nil
	}
	queue := make(chan item, 1024)
	var queued atomic.Int64
	var writing sync.WaitGroup
	writing.Go(func() {
		for i := range queue {
			if i.p == nil {
				resize(i.size)
				continue
			}
			_, _ = conn.Write(i.p) // after an error the rest goes nowhere either
			queued.Add(-int64(len(i.p)))
		}
	})
	defer func() {
		_ = conn.Close() // wakes a write that hangs, and ends the read of the output
		close(queue)
		writing.Wait()
	}()
	dropping := false
	buf := make([]byte, agentops.TTYMaxPayload)
	for ctx.Err() == nil {
		typ, p, err := agentops.ReadTTYFrame(in, buf)
		if err != nil {
			return
		}
		switch typ {
		case agentops.TTYData, agentops.TTYAnswer:
			if len(p) == 0 {
				continue // a nil p in the queue is a size
			}
			fits := queued.Load()+int64(len(p)) <= ttyQueue
			if fits {
				queued.Add(int64(len(p)))
				select {
				case queue <- item{p: bytes.Clone(p)}:
				default:
					queued.Add(-int64(len(p)))
					fits = false
				}
			}
			if !fits && !dropping {
				select {
				case dropped <- struct{}{}:
				default:
				}
			}
			dropping = !fits
		case agentops.TTYResize:
			if s, err := agentops.ParseTTYSize(p); err == nil {
				select {
				case queue <- item{size: s}:
				default: // the next one says the size again
				}
			}
		case agentops.TTYEnd:
			return
		}
	}
}
