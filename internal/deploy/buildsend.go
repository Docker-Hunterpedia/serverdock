package deploy

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"
	"sync/atomic"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/agent"
	"github.com/Docker-Hunterpedia/serverdock/internal/build"
)

// A built image for an app on an enrolled server travels through this server (plan 0045): it
// is checked and unpacked here as it passes, checked again there, and stored nowhere here.

// ServerLeases hands out the ops of a server: *Resolver. A lease is the shared side of the
// server's lock: while a transfer holds it, no agent update or certificate renewal starts.
type ServerLeases interface {
	For(ctx context.Context, srv Server, caps ...string) (*Lease, error)
}

// lateWait is how long after a load that was stopped late no other image goes to that
// server: Docker's older image store goes on unpacking, which the look at the disk cannot
// tell.
const lateWait = 10 * time.Minute

// targetWait is how long the first byte of an image waits for its server: an agent upgrade,
// a certificate renewal or a reconnect takes a moment, and the build before it took long.
// Nobody reads a builder's stream meanwhile, so this, one more pause and the last lease's
// wait for a sync stay below agent.DataWriteTimeout.
const targetWait = 4 * time.Minute

// targetEvery is the pause between two asks for that lease.
const targetEvery = 5 * time.Second

func (e *BuildEngine) setLate(srv Server) {
	e.lateMu.Lock()
	defer e.lateMu.Unlock()
	if e.late == nil {
		e.late = map[string]time.Time{}
	}
	e.late[strings.ToLower(srv.Name)] = e.now().Add(lateWait)
}

func (e *BuildEngine) stillLoading(srv Server) error {
	e.lateMu.Lock()
	defer e.lateMu.Unlock()
	if e.now().Before(e.late[strings.ToLower(srv.Name)]) {
		return fmt.Errorf("%s may still be unpacking the image of a build that was stopped; try again in a few minutes", srv.Name)
	}
	return nil
}

func (e *BuildEngine) silence() time.Duration {
	if e.sendSilence > 0 {
		return e.sendSilence
	}
	return sendSilence
}

// checkTarget refuses, before anything is built, a build whose image could not be sent.
func (e *BuildEngine) checkTarget(ctx context.Context, srv Server) (arch string, err error) {
	failed := func(err error) (string, error) {
		return "", deliveryFailure(err, "The image cannot be sent to "+srv.Name, agent.CleanText(err.Error(), 300))
	}
	if e.Servers == nil {
		return failed(errors.New("builds for another server are not wired on this server"))
	}
	if err := e.stillLoading(srv); err != nil {
		return failed(err)
	}
	lease, err := e.Servers.For(ctx, srv, agent.CapImage)
	if err != nil {
		return failed(err)
	}
	defer lease.Release()
	info, _, err := lease.Ops.ServerInfo(ctx)
	if err != nil {
		return failed(fmt.Errorf("it did not say what it is: %w", err))
	}
	if _, err := build.UnpackRoom(info.DockerRootFreeBytes, info.DockerRootTotalBytes); err != nil {
		return failed(err)
	}
	return info.Arch, nil
}

// deliveryFailure words why an image does not reach its server, with the code that says so.
func deliveryFailure(err error, lead, detail string) *build.Failure {
	detail = " Details: " + sentence(detail)
	var oe *agent.OpError
	if errors.Is(err, build.ErrLoadDiskFull) || errors.As(err, &oe) && oe.Code == agent.CodeDiskFull {
		return &build.Failure{Code: build.CodeDiskFull, Msg: lead + "." + detail}
	}
	next := " Build again when it is connected."
	if errors.Is(err, ErrAgentTooOld) {
		next = " Upgrade its agent, then build again."
	}
	return &build.Failure{Code: build.CodeTransfer, Msg: lead + "." + next + detail}
}

// sendSilence is how long an archive that has begun may stand still.
const sendSilence = time.Minute

var errSendSilent = errors.New("the image archive stood still for too long, so the sending was given up")

// sourceReader keeps what the build's side said, to tell it from what the target said,
// counts the bytes, and gives the archive up: after limit without a byte, or when asked. A
// builder that only shows signs of life must not hold the target's lease.
type sourceReader struct {
	r      io.Reader
	n      int64
	err    error
	limit  time.Duration
	silent atomic.Bool // given up for its silence
	left   atomic.Bool // given up at all: what reading says afterwards is ours
	timer  *time.Timer
}

// close ends the archive, which wakes a read that waits.
func (s *sourceReader) close() {
	s.left.Store(true)
	if c, ok := s.r.(io.Closer); ok {
		_ = c.Close()
	}
}

func (s *sourceReader) Read(p []byte) (int, error) {
	if s.timer != nil {
		s.timer.Reset(s.limit)
		defer s.timer.Stop()
	}
	n, err := s.r.Read(p)
	s.n += int64(n)
	if err != nil && !errors.Is(err, io.EOF) && !s.left.Load() {
		s.err = err
	}
	return n, err
}

// awaitTarget takes the target's lease, waiting while it is only away or busy. Nothing is
// held while it waits: that would block the upgrade it may be waiting for.
func (e *BuildEngine) awaitTarget(ctx context.Context, srv Server, log *build.LogBuffer) (*Lease, error) {
	wait, every := e.targetWait, e.targetEvery
	if wait <= 0 {
		wait, every = targetWait, targetEvery
	}
	until := time.Now().Add(wait)
	for said := false; ; said = true {
		lease, err := e.Servers.For(ctx, srv, agent.CapImage)
		if err == nil || !Transient(err) && !errors.Is(err, ErrServerOffline) || time.Now().After(until) {
			return lease, err
		}
		if !said {
			log.Line("== waiting up to " + wait.String() + " for " + srv.Name + " to take the image: " + log.Redact(agent.CleanText(err.Error(), 200)))
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(every):
		}
	}
}

// sendSink takes a build's archive to the app's server under tag. An error of the archive's
// source is returned as it is: the build says what failed. ask (nil: nothing) is asked once
// the target is held and before anything goes to it: what was confirmed about it can have
// changed during the build.
func (e *BuildEngine) sendSink(srv Server, tag string, log *build.LogBuffer, ask func(context.Context) error) build.Sink {
	return func(ctx context.Context, archive io.Reader) (string, error) {
		src := &sourceReader{r: archive}
		in := bufio.NewReader(src)
		// The target is asked at the first byte: the build before it may take long.
		if _, err := in.Peek(1); err != nil {
			if src.err != nil {
				return "", src.err
			}
			return "", &build.Failure{Code: build.CodeLoad, Msg: "the build wrote no image"}
		}
		failed := func(err error) (string, error) {
			return "", deliveryFailure(err, "The image could not be sent to "+srv.Name, log.Redact(agent.CleanText(err.Error(), 300)))
		}
		if err := e.stillLoading(srv); err != nil {
			return failed(err)
		}
		lease, err := e.awaitTarget(ctx, srv, log)
		if err != nil {
			return failed(err)
		}
		defer lease.Release()
		if ask != nil {
			if err := ask(ctx); err != nil {
				return "", &build.Failure{Code: build.CodePrecheck, Msg: agent.CleanText(err.Error(), 300)}
			}
		}
		info, _, err := lease.Ops.ServerInfo(ctx)
		if err != nil {
			return failed(err)
		}
		room, err := build.UnpackRoom(info.DockerRootFreeBytes, info.DockerRootTotalBytes)
		if err != nil {
			return failed(err)
		}
		// From here on the target's lease is held for the sending: silence ends it.
		src.limit = e.silence()
		src.timer = time.AfterFunc(src.limit, func() {
			src.silent.Store(true)
			src.close()
		})
		src.timer.Stop()
		defer src.timer.Stop()
		log.Line("== the image travels through this server to " + srv.Name)
		var ids []string
		whole := false
		began := e.now()
		id, err := lease.Ops.ImageIn(ctx, tag, func(w io.Writer) error {
			done := make(chan struct{})
			defer close(done)
			if a, ok := w.(interface{ Answered() <-chan struct{} }); ok {
				go func() {
					select {
					case <-a.Answered(): // a refusal: nothing more is wanted
						src.close()
					case <-done:
					}
				}()
			}
			var err error
			ids, err = build.Relay(ctx, w, in, tag, info.Arch, room)
			whole = err == nil
			return err
		})
		switch {
		case src.silent.Load():
			return failed(errSendSilent)
		case src.err != nil:
			return "", src.err
		case err != nil:
			var oe *agent.OpError
			if whole && (ctx.Err() != nil || errors.Is(err, ErrServerDisconnected) ||
				errors.As(err, &oe) && (oe.Code == agent.CodeTimeout || oe.Code == agent.CodeCancelled || oe.Code == agent.CodeDiskFull)) {
				e.setLate(srv)
			}
			if build.Refused(err) {
				return "", err
			}
			return failed(err)
		case !slices.Contains(ids, id):
			return failed(errors.New("it reports another image than the one that was sent"))
		}
		log.Line(fmt.Sprintf("== sent %d MB in %s", src.n>>20, e.now().Sub(began).Round(time.Second)))
		return id, nil
	}
}
