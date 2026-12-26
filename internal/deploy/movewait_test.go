package deploy

import (
	"context"
	"errors"
	"testing"
	"time"
)

// A move waits for a server that is not there yet and goes on when it comes, says so in its
// row, and gives up after its bound or when it is cancelled.
func TestMoveWaitsForItsServer(t *testing.T) {
	m := newMoveRig(t)
	res, err := m.move()
	if err != nil {
		t.Fatal(err)
	}
	move, job := res.(MoveOut).Move, res.(MoveOut).Job
	fs := newFakeJobServers()
	fs.routes = NewServerRoutes(m.st, fs.px, m.runner.cfg.Log, "web2")
	fs.err = serr("web2", ErrServerOffline)
	m.runner.cfg.Servers, m.runner.cfg.ServerWait = fs, 2*time.Second
	step := func() (s string) {
		if err := m.st.R.QueryRow(`SELECT step FROM app_moves WHERE id = ?`, move).Scan(&s); err != nil {
			t.Fatal(err)
		}
		return s
	}
	done := make(chan struct{})
	go func() { defer close(done); m.runner.awaitMoveServers(context.Background(), job) }()
	for deadline := time.Now().Add(time.Second); step() != "Waiting for web2"; time.Sleep(10 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("it does not say what it waits for")
		}
	}
	fs.mu.Lock()
	fs.err = nil
	fs.mu.Unlock()
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("still waiting for a server that is there")
	}
	if step() != "" || fs.freed != 1 {
		t.Fatal(step(), fs.freed)
	}
	for name, c := range map[string]struct {
		err    error
		cancel bool
		atMost time.Duration
	}{
		"never comes":       {serr("web2", ErrServerOffline), false, 3 * time.Second},
		"is cancelled":      {serr("web2", ErrServerOffline), true, time.Second},
		"cannot get better": {serr("web2", ErrServerRevoked), false, time.Second},
		"another error":     {errors.New("x"), false, time.Second},
	} {
		fs.mu.Lock()
		fs.err = c.err
		fs.mu.Unlock()
		ctx, cancel := context.WithCancel(context.Background())
		if c.cancel {
			time.AfterFunc(100*time.Millisecond, cancel)
		}
		began := time.Now()
		m.runner.awaitMoveServers(ctx, job)
		cancel()
		if took := time.Since(began); took > c.atMost || step() != "" {
			t.Error(name, took, step())
		}
	}
}
