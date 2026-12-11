package deploy

import (
	"context"
	"errors"
	"sync"
	"testing"
)

type connCall struct{ first, ended bool }

type connLog struct {
	mu sync.Mutex
	l  []connCall
}

func (c *connLog) add(first, ended bool) {
	c.mu.Lock()
	c.l = append(c.l, connCall{first, ended})
	c.mu.Unlock()
}

func (c *connLog) all() []connCall {
	c.mu.Lock()
	defer c.mu.Unlock()
	return append([]connCall(nil), c.l...)
}

// OnConnected is called once per successful connection; first is true only once; the
// sticky dockerEnded is true after the events call returned (also across failed opens)
// and false after ServerDock's own routes error (plan 0023 D6, Go test 9).
func TestReconcilerOnConnected(t *testing.T) {
	var log connLog
	g := newRecRig(t, func(r *recRig, c *ReconcilerConfig) {
		c.OnConnected = func(ctx context.Context, first, ended bool) {
			if _, ok := ctx.Deadline(); !ok {
				t.Error("the hook has no deadline")
			}
			log.add(first, ended)
		}
	})
	// The first resync fails to apply the routes: a connection of ServerDock's own making.
	g.px.mu.Lock()
	g.px.fail, g.px.failN = errors.New("proxy down"), 1
	g.px.mu.Unlock()
	g.run()
	g.waitUp()
	g.until("first call", func() bool { return len(log.all()) == 1 })
	if got := log.all()[0]; !got.first || got.ended {
		t.Fatalf("first connection: %+v", got)
	}
	// Docker went away: the stream ends.
	g.rops.drop(errors.New("eof"))
	g.until("second call", func() bool { return len(log.all()) == 2 })
	if got := log.all()[1]; got.first || !got.ended {
		t.Fatalf("after a stream end: %+v", got)
	}
	// Failed opens in between keep it sticky.
	g.rops.mu.Lock()
	g.rops.openErr = errors.New("down")
	g.rops.mu.Unlock()
	g.rops.drop(errors.New("eof"))
	g.until("retries", func() bool { return len(g.backoffs()) >= 3 })
	g.rops.mu.Lock()
	g.rops.openErr = nil
	g.rops.mu.Unlock()
	g.until("third call", func() bool { return len(log.all()) == 3 })
	if got := log.all()[2]; got.first || !got.ended {
		t.Fatalf("after failed opens: %+v", got)
	}
	// An ordinary event-free time makes no further call.
	if n := len(log.all()); n != 3 {
		t.Fatalf("%d calls", n)
	}
}
