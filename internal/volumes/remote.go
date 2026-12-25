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

// maxAfterArchive is what may follow a tar's end mark (Docker pads to a record).
const maxAfterArchive = 1 << 20

// heldByConnection is more than the connection to a server takes in by itself.
const heldByConnection = 512 << 10

var errSilent = errors.New("the server sent no data: it did not start the copy in time")
var errNotTaken = errors.New("the server did not take the data: it did not start the restore in time")
var errNoResult = errors.New("the server did not say in time what it wrote")

// A restore's result is waited for this long after the last byte, plus the time the agent needs
// to read the volume back at a low rate.
const (
	resultRate      = 1 << 20 // bytes a second
	resultEntryRate = 500     // entries a second
)

// silence cancels with why after wait unless stop is called first, for an enrolled server only.
// Without it a server that says nothing holds the one slot for long jobs for hours.
func (d *Deps) silence(ctx context.Context, cancel context.CancelCauseFunc, wait time.Duration, why ...error) (stop func()) {
	if _, ok := ctx.Value(serverKey{}).(onServer); !ok {
		return func() {}
	}
	cause := errSilent
	if len(why) > 0 {
		cause = why[0]
	}
	t := time.AfterFunc(wait, func() { cancel(cause) })
	return func() { t.Stop() }
}

// serverGone is the reason of a job whose server's connection ended under it.
const serverGone = "the server disconnected during the operation"

var errTrickle = errors.New("averaged under 64 KB/s for 10 minutes")

// aliveSeconds is what one sign of life counts as, in seconds at the floor's rate: an agent that
// reads a changed volume again sends no data for as long as that takes.
const aliveSeconds = 10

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

// OnAlive counts the agent's sign that it is reading again what it had sent, and passes it on.
// The copy's time limit still bounds a server that only says that it is alive.
func (f *floorReader) OnAlive(fn func()) {
	if a, ok := f.r.(interface{ OnAlive(func()) }); ok {
		a.OnAlive(func() {
			f.n.Add(f.d.minRate * aliveSeconds)
			fn()
		})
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
