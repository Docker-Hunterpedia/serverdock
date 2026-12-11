package deploy

import (
	"context"
	"sync"
)

// DFGate is the one-slot gate around the reads that make Docker walk its volumes
// (/system/df: housekeeping.disk's disk_usage and the Docker page's docker_volume_sizes), so
// two volume walks never run at once (plan 0022 D9). A caller that cannot get the slot waits
// bounded by its own context. The zero value is ready. A nil *DFGate does not gate.
type DFGate struct {
	once sync.Once
	ch   chan struct{}
}

func (g *DFGate) slot() chan struct{} {
	g.once.Do(func() { g.ch = make(chan struct{}, 1) })
	return g.ch
}

// Gated runs fn while holding the slot. It returns ctx's error when the slot did not come
// free before ctx ended; fn then did not run.
func Gated[T any](ctx context.Context, g *DFGate, fn func(context.Context) (T, error)) (T, error) {
	if g == nil {
		return fn(ctx)
	}
	s := g.slot()
	select {
	case s <- struct{}{}:
	case <-ctx.Done():
		var zero T
		return zero, ctx.Err()
	}
	defer func() { <-s }()
	return fn(ctx)
}
