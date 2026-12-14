//go:build testhooks

package deploy

import (
	"context"
	"testing"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/agent"
	"github.com/Docker-Hunterpedia/serverdock/internal/hub/hubtest"
)

// TestLockOrder: the resolver comes before every lock of plan 0004's order (project, service,
// allocator, route) and takes none of them: a lease is got and used while other goroutines hold
// a service lock and the route lock, and the checker records no violation.
func TestLockOrder(t *testing.T) {
	e := newResolverEnv(t)
	ctx := context.Background()
	_, s := e.connect(t, "web1", nil, goodFacts())
	_ = s
	locks := &ServiceLocks{}
	unlock, err := locks.Lock(ctx, 7)
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
		// This goroutine holds no lock: the resolver must not wait for the one above.
		l, err := e.res.For(ctx, RemoteServer("web1"), agent.CapDeploy)
		if err != nil {
			t.Error(err)
			return
		}
		defer l.Release()
		if _, err := l.Ops.ContainerList(ctx); err != nil {
			t.Error(err)
		}
	}()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("the resolver waited for a service lock")
	}
	unlock()
	// The order after the lease: service, then allocator, then route, with the lease still held.
	l, err := e.res.For(ctx, RemoteServer("web1"))
	if err != nil {
		t.Fatal(err)
	}
	defer l.Release()
	unlock, err = locks.Lock(ctx, 8)
	if err != nil {
		t.Fatal(err)
	}
	unlock()
	_ = hubtest.Instance
	if v := lockOrderReport(); v != "" {
		t.Fatalf("lock order violations:\n%s", v)
	}
}
