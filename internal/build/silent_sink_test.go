package build

import (
	"context"
	"errors"
	"io"
	"slices"
	"testing"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/netpolicy"
)

// hangDocker's build writes one byte of an archive and then says nothing more.
type hangDocker struct {
	*fakeDocker
	hung chan struct{}
}

func (h *hangDocker) ExecStart(ctx context.Context, id string, stdout, stderr io.Writer) (int, error) {
	h.mu.Lock()
	argv := h.execs[len(h.execs)-1]
	h.mu.Unlock()
	if argv[0] == "buildctl" && slices.Contains(argv, "build") {
		_, _ = stdout.Write([]byte("b"))
		close(h.hung)
		<-ctx.Done()
		return -1, ctx.Err()
	}
	return h.fakeDocker.ExecStart(ctx, id, stdout, stderr)
}

// A sink that gives up ends the build also when the build writes nothing more.
func TestSecSinkGivesUpOnASilentBuild(t *testing.T) {
	f := &hangDocker{&fakeDocker{getent: "140.82.112.3 STREAM github.com\n"}, make(chan struct{})}
	b := newTestBuilder(f.fakeDocker, netpolicy.Policy{})
	b.cfg.Docker = f
	r := req(t)
	r.Sink = func(_ context.Context, in io.Reader) (string, error) {
		_, _ = in.Read(make([]byte, 1))
		return "", &Failure{Code: CodeLoad, Msg: "the target is gone"}
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	go func() { _, err := b.Run(ctx, r, NewLogBuffer(nil), nil); done <- err }()
	select {
	case <-f.hung:
	case err := <-done:
		t.Fatalf("ended before the build: %v", err)
	}
	select {
	case err := <-done:
		t.Logf("%v", err)
	case <-time.After(5 * time.Second):
		t.Error("the sink gave up 5 s ago and the build still holds the builder")
		cancel()
		<-done
	}
}

// A build stopped while its image is sent was stopped, whatever the sending says of it.
func TestAStoppedBuildIsNotAFailedDelivery(t *testing.T) {
	f := &hangDocker{&fakeDocker{getent: "140.82.112.3 STREAM github.com\n"}, make(chan struct{})}
	b := newTestBuilder(f.fakeDocker, netpolicy.Policy{})
	b.cfg.Docker = f
	r := req(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	r.Sink = func(_ context.Context, in io.Reader) (string, error) {
		_, _ = in.Read(make([]byte, 1))
		cancel()
		return "", &Failure{Code: CodeTransfer, Msg: "the image could not be sent"}
	}
	_, err := b.Run(ctx, r, NewLogBuffer(nil), nil)
	var bf *Failure
	if !errors.As(err, &bf) || bf.Code != CodeCancelled {
		t.Fatalf("%v", err)
	}
}
