package deploy

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"runtime"
	"slices"
	"strings"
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

// checkTarget refuses, before anything is built, a build whose image could not be sent.
func (e *BuildEngine) checkTarget(ctx context.Context, srv Server) error {
	if e.Servers == nil {
		return errors.New("builds for another server are not wired on this server")
	}
	if err := e.stillLoading(srv); err != nil {
		return err
	}
	lease, err := e.Servers.For(ctx, srv, agent.CapImage)
	if err != nil {
		return err
	}
	defer lease.Release()
	info, _, err := lease.Ops.ServerInfo(ctx)
	if err != nil {
		return fmt.Errorf("%s did not say what it is: %w", srv.Name, err)
	}
	if info.Arch != runtime.GOARCH {
		return fmt.Errorf("%s is %s and this server builds for %s: build the image for %s elsewhere, such as in GitHub Actions", srv.Name, info.Arch, runtime.GOARCH, info.Arch)
	}
	if _, err := build.UnpackRoom(info.DockerRootFreeBytes, info.DockerRootTotalBytes); err != nil {
		return fmt.Errorf("%s: %w", srv.Name, err)
	}
	return nil
}

// sourceReader keeps what the build's side said, to tell it from what the target said, and
// counts the bytes.
type sourceReader struct {
	r   io.Reader
	n   int64
	err error
}

func (s *sourceReader) Read(p []byte) (int, error) {
	n, err := s.r.Read(p)
	s.n += int64(n)
	if err != nil && !errors.Is(err, io.EOF) {
		s.err = err
	}
	return n, err
}

// sendSink takes a build's archive to the app's server under tag. An error of the archive's
// source is returned as it is: the build says what failed.
func (e *BuildEngine) sendSink(srv Server, tag string, log *build.LogBuffer) build.Sink {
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
			return "", &build.Failure{Code: build.CodeLoad, Msg: "the image could not be sent to " + srv.Name + ": " + log.Redact(agent.CleanText(err.Error(), 300))}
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
			return failed(err)
		}
		room, err := build.UnpackRoom(info.DockerRootFreeBytes, info.DockerRootTotalBytes)
		if err != nil {
			return failed(err)
		}
		log.Line("== the image travels through this server to " + srv.Name)
		var ids []string
		whole := false
		began := e.now()
		id, err := lease.Ops.ImageIn(ctx, tag, func(w io.Writer) error {
			var err error
			ids, err = build.Relay(ctx, w, in, tag, info.Arch, room)
			whole = err == nil
			return err
		})
		switch {
		case src.err != nil:
			return "", src.err
		case err != nil:
			var oe *agent.OpError
			if whole && (ctx.Err() != nil || errors.Is(err, ErrServerDisconnected) ||
				errors.As(err, &oe) && (oe.Code == agent.CodeTimeout || oe.Code == agent.CodeCancelled)) {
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
