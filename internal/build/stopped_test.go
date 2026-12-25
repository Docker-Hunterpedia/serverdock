package build

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/netpolicy"
)

// stoppedRig is a builder whose build step stays until the build is cancelled.
func stoppedRig() (*fakeDocker, *Builder) {
	f := &fakeDocker{getent: "140.82.112.3    STREAM github.com\n", tar: imageTar("serverdock.invalid/s7:b3"), blockBuild: make(chan struct{})}
	b := newTestBuilder(f, netpolicy.Policy{})
	b.cfg.idleStop = time.Hour
	return f, b
}

// cancelledRun runs a Git build, cancels it once the build step runs, and returns its end.
func cancelledRun(t *testing.T, f *fakeDocker, b *Builder, log *LogBuffer) *Failure {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	ended := make(chan error, 1)
	go func() {
		_, err := b.Run(ctx, req(t), log, nil)
		ended <- err
	}()
	building := func() bool {
		f.mu.Lock()
		defer f.mu.Unlock()
		return execNumber(f, " build ") >= 0
	}
	for deadline := time.Now().Add(5 * time.Second); !building(); time.Sleep(time.Millisecond) {
		if time.Now().After(deadline) || len(ended) > 0 {
			t.Fatal("the build step did not start")
		}
	}
	cancel()
	var bf *Failure
	if err := <-ended; !errors.As(err, &bf) || bf.Code != CodeCancelled {
		t.Fatalf("%v", err)
	}
	return bf
}

func TestACancelledBuildEndsTheBuilderBeforeItReturns(t *testing.T) {
	f, b := stoppedRig()
	log := NewLogBuffer(nil)
	bf := cancelledRun(t, f, b, log)
	// The client is ended first, so that buildkitd stops without waiting for it.
	if execNumber(f, "killall buildctl") < execNumber(f, " build ") {
		t.Errorf("%v", f.execs)
	}
	// Already true when Run has returned: the build's end is recorded only after that.
	if f.stops != 1 || f.removes != 1 || bf.Left != "" || bf.Msg != "the build was stopped" {
		t.Errorf("stops %d, removes %d, %+v", f.stops, f.removes, bf)
	}
	if text, _ := log.Text(); !strings.Contains(text, "stopping the builder") {
		t.Errorf("the log says nothing while the builder stops: %s", text)
	}
}

func TestABuildPastItsTimeEndsTheBuilder(t *testing.T) {
	f, b := stoppedRig()
	b.cfg.Settings = func(context.Context) (Settings, error) {
		s := Defaults()
		s.TimeoutS = 1
		return s, nil
	}
	_, err := b.Run(context.Background(), req(t), NewLogBuffer(nil), nil)
	var bf *Failure
	if !errors.As(err, &bf) || bf.Code != CodeTimeout || f.removes != 1 {
		t.Errorf("%v, removes %d", err, f.removes)
	}
}

// A stream to Docker that breaks leaves the build's process running, with no cancel.
func TestABrokenStreamEndsTheBuilder(t *testing.T) {
	for name, broke := range map[string]func(*fakeDocker){
		"cut while building":             func(f *fakeDocker) { f.streamErr = errors.New("unexpected EOF") },
		"Docker refuses the image early": func(f *fakeDocker) { f.loadEarly, f.loadErr = true, errors.New("no space left on device") },
	} {
		f, b := stoppedRig()
		f.blockBuild = nil
		broke(f)
		_, err := b.Run(context.Background(), req(t), NewLogBuffer(nil), nil)
		if err == nil || f.stops != 1 || f.removes != 1 {
			t.Errorf("%s: %v, stops %d, removes %d", name, err, f.stops, f.removes)
		}
		// Nothing else runs in it first.
		if execNumber(f, " prune ") >= 0 {
			t.Errorf("%s: the cache was trimmed beside it: %v", name, f.execs)
		}
	}
}

// A build that fails by itself has ended: the container stays for the next one.
func TestAFailedBuildKeepsTheBuilder(t *testing.T) {
	f, b := stoppedRig()
	f.blockBuild, f.buildCode = nil, 1
	if _, err := b.Run(context.Background(), req(t), NewLogBuffer(nil), nil); err == nil || f.stops != 0 || f.removes != 0 {
		t.Errorf("%v, stops %d, removes %d", err, f.stops, f.removes)
	}
}

func TestABuilderThatDoesNotStopIsSaidAndEndedBeforeTheNextBuild(t *testing.T) {
	f, b := stoppedRig()
	f.stopErr = errors.New("no")
	bf := cancelledRun(t, f, b, NewLogBuffer(nil))
	if !strings.Contains(bf.Msg, "may still be running") || !strings.Contains(bf.Msg, "docker rm -f "+b.name()) || bf.Left == "" {
		t.Fatalf("%+v", bf)
	}
	// The next build, a Git one too, does not start beside it.
	f.blockBuild, f.execs = nil, nil
	if _, err := b.Run(context.Background(), req(t), NewLogBuffer(nil), nil); err == nil || !strings.Contains(err.Error(), "nothing was built") || len(f.execs) != 0 {
		t.Errorf("%v %v", err, f.execs)
	}
	f.stopErr = nil
	if _, err := b.Run(context.Background(), req(t), NewLogBuffer(nil), nil); err != nil || f.removes != 1 {
		t.Errorf("%v, removes %d", err, f.removes)
	}
}

// A container that stopped but could not be removed runs nothing: nothing is claimed.
func TestAStoppedContainerThatStaysRunsNothing(t *testing.T) {
	f, b := stoppedRig()
	f.removeErr = errors.New("no")
	if bf := cancelledRun(t, f, b, NewLogBuffer(nil)); bf.Left != "" || f.stops != 1 {
		t.Errorf("%+v, stops %d", bf, f.stops)
	}
}

// The job queue runs one build at a time; were another counted, it is not ended.
func TestACancelledBuildDoesNotEndAnother(t *testing.T) {
	f, b := stoppedRig()
	_, release, err := b.acquire(context.Background(), Defaults(), NewLogBuffer(nil), false)
	if err != nil {
		t.Fatal(err)
	}
	defer release(false)
	if bf := cancelledRun(t, f, b, NewLogBuffer(nil)); f.stops != 0 || f.removes != 0 || bf.Left == "" || execNumber(f, "killall") >= 0 {
		t.Errorf("stops %d, removes %d, %+v, %v", f.stops, f.removes, bf, f.execs)
	}
}
