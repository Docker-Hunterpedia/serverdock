package templates

import (
	"context"
	"sync"
)

// Background runs the one-shot work that follows a deploy and ends it with the server:
// Stop cancels it and waits, so that nothing is at the store when it closes.
type Background struct {
	mu      sync.Mutex
	stopped bool
	wg      sync.WaitGroup
	ctx     context.Context
	cancel  context.CancelFunc
}

// NewBackground is a Background that runs until Stop.
func NewBackground() *Background {
	ctx, cancel := context.WithCancel(context.Background())
	return &Background{ctx: ctx, cancel: cancel}
}

// start runs f, unless Stop was called.
func (b *Background) start(f func(context.Context)) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if !b.stopped {
		b.wg.Go(func() { f(b.ctx) })
	}
}

// Stop cancels what runs and waits for its end. Nothing starts afterwards.
func (b *Background) Stop() {
	b.mu.Lock()
	b.stopped = true
	b.mu.Unlock()
	b.cancel()
	b.wg.Wait()
}
