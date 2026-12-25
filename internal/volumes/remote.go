package volumes

import (
	"context"
	"database/sql"
	"errors"
	"io"
	"sync"
	"sync/atomic"
	"time"
)

// Volumes of apps on enrolled servers (plan 0042 B7): the same copy, restore and removal, over
// that server's session. The keys and the targets stay here, and what such a server sends is
// read only as a tar with the usual limits.

// serverKey holds the ops of the enrolled server a job works on.
type serverKey struct{}

type onServer struct {
	ops     Ops
	several bool
}

// on makes what runs with the returned context reach the server of the service; release ends
// the use of it. For a service of this server nothing changes.
func (d *Deps) on(ctx context.Context, service int64) (context.Context, func(), error) {
	none := func() {}
	if d.Server == nil {
		return ctx, none, nil
	}
	ops, several, release, err := d.Server(ctx, service)
	if err != nil || ops == nil {
		return ctx, none, err
	}
	return context.WithValue(ctx, serverKey{}, onServer{ops, several}), release, nil
}

// ops is the agent that has the volumes of the job in ctx.
func (d *Deps) ops(ctx context.Context) Ops {
	if s, ok := ctx.Value(serverKey{}).(onServer); ok {
		return s.ops
	}
	return d.Ops
}

// severalKnown is false only for an enrolled server whose agent knows one container per app.
func severalKnown(ctx context.Context) bool {
	s, ok := ctx.Value(serverKey{}).(onServer)
	return !ok || s.several
}

// instanceOf is the install id of the agent that has a service's volumes.
func (d *Deps) instanceOf(ctx context.Context, service int64) (string, error) {
	var server, instance sql.NullString
	err := d.DB.R.QueryRowContext(ctx, `SELECT p.server_name, sv.instance_id FROM services s JOIN projects p ON p.id = s.project_id LEFT JOIN servers sv ON sv.name = p.server_name WHERE s.id = ?`, service).Scan(&server, &instance)
	if err != nil || !server.Valid {
		return d.Instance, err
	}
	return instance.String, nil
}

var errTrickle = errors.New("the transfer with the server averaged under 64 KB/s for 10 minutes")

// floor counts what goes to or from an enrolled server and cancels when it averaged under
// d.minRate over d.rateOver: a server that only trickles would otherwise hold the one slot of a
// long job for hours. It counts from the first byte, since the app is stopped before it, until
// stop is called. For a service of this server it does nothing.
func (d *Deps) floor(ctx context.Context, cancel context.CancelCauseFunc, r io.Reader) (io.Reader, func()) {
	if _, ok := ctx.Value(serverKey{}).(onServer); !ok {
		return r, func() {}
	}
	f := &floorReader{r: r, d: d, cancel: cancel, done: make(chan struct{})}
	return f, f.stop
}

type floorReader struct {
	r      io.Reader
	d      *Deps
	cancel context.CancelCauseFunc
	n      atomic.Int64
	start  sync.Once
	end    sync.Once
	done   chan struct{}
}

func (f *floorReader) Read(p []byte) (int, error) {
	f.start.Do(func() { go watchRate(f.done, f.cancel, &f.n, f.d.minRate, f.d.rateOver) })
	n, err := f.r.Read(p)
	f.n.Add(int64(n))
	return n, err
}

func (f *floorReader) stop() { f.end.Do(func() { close(f.done) }) }

// OnAlive passes the agent's sign that it is reading again what it had sent.
func (f *floorReader) OnAlive(fn func()) {
	if a, ok := f.r.(interface{ OnAlive(func()) }); ok {
		a.OnAlive(fn)
	}
}

func watchRate(done <-chan struct{}, cancel context.CancelCauseFunc, n *atomic.Int64, rate int64, over time.Duration) {
	t := time.NewTicker(over)
	defer t.Stop()
	least := int64(float64(rate) * over.Seconds())
	for last := int64(0); ; {
		select {
		case <-done:
			return
		case <-t.C:
			now := n.Load()
			if now-last < least {
				cancel(errTrickle)
				return
			}
			last = now
		}
	}
}
