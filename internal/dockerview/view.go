package dockerview

import (
	"context"
	"log/slog"
	"sync"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/actions"
	"github.com/Docker-Hunterpedia/serverdock/internal/agentops"
	"github.com/Docker-Hunterpedia/serverdock/internal/audit"
	"github.com/Docker-Hunterpedia/serverdock/internal/deploy"
	"github.com/Docker-Hunterpedia/serverdock/internal/store"
)

// The inventory cache (plan 0022 D3). One answer, the CLASSIFIED form only (never the op
// result), kept 45 s and then cleared by one time.AfterFunc that exists only while an
// answer is cached. A late callback cannot clear a newer answer: each fill has a generation.
const (
	// CacheTTL is how long a classified answer is kept.
	CacheTTL = 45 * time.Second
	// FreshFloor is how old a cached answer must be before `fresh` reads again.
	FreshFloor = 10 * time.Second
	// readBound is the deadline of one read (the op's own timeout).
	readBound = 2 * time.Minute
)

// Ops is what the Docker page asks of the agent: *agentops.Client.
type Ops interface {
	Inventory(ctx context.Context) (agentops.InventoryResult, error)
}

// Stopper is a timer that can be stopped.
type Stopper interface{ Stop() bool }

// Deps are what View needs.
type Deps struct {
	DB      *store.Store
	Ops     Ops
	Install string
	// Full is the agent with the prune ops (*agentops.Client); Ops falls back to it.
	Full FullOps
	// Servers reaches the enrolled servers (plan 0046 C); nil: only this server.
	Servers deploy.ServerLeases
	// Life is the server's lifetime context: a prune that was confirmed runs on it, not on the
	// request (nil: context.Background()). Cancelling it stops a prune between items.
	Life context.Context
	// Log records what cannot be returned (a failed audit row); nil is silent.
	Log *slog.Logger
	// HK holds the removal slot (LockRemovals) and the disk-use cache to drop.
	HK *deploy.Housekeeping
	// Audit records the per-item outcomes of a prune (the registry's own rows carry the input).
	Audit audit.Appender
	// Gate is the df gate shared with housekeeping.disk (nil does not gate).
	Gate *deploy.DFGate
	// Managed reads managed_images (deploy.ManagedImages over the read pool).
	Managed func(ctx context.Context) (map[string]string, error)
	Now     func() time.Time
	// AfterFunc starts the cache drop timer (time.AfterFunc; tests count and fire it).
	AfterFunc func(d time.Duration, f func()) Stopper
}

type flight struct {
	done chan struct{}
	out  InventoryOut
	err  error
	gen  uint64
}

// View is the Docker page's read side.
type View struct {
	Deps
	server string // the enrolled server this view shows; "": this one
	other  *View  // the one view of an enrolled server that is kept, under mu

	mu    sync.Mutex // guards the fields below; never held across a read
	have  bool
	out   InventoryOut
	at    time.Time
	gen   uint64 // bumped by every fill and every Invalidate
	timer Stopper
	cur   *flight

	prev  previewState
	sizes cell[agentops.VolumeSizesResult]
}

// New returns a View. It starts nothing.
func New(d Deps) *View {
	if d.Ops == nil && d.Full != nil {
		d.Ops = d.Full
	}
	if d.Now == nil {
		d.Now = time.Now
	}
	if d.AfterFunc == nil {
		d.AfterFunc = func(dur time.Duration, f func()) Stopper { return time.AfterFunc(dur, f) }
	}
	return &View{Deps: d}
}

// Invalidate drops the cached answer and its timer (after a prune), and makes any read that
// is running not cache what it read.
func (v *View) Invalidate() {
	if v == nil {
		return
	}
	v.mu.Lock()
	v.gen++
	v.drop()
	v.mu.Unlock()
}

// drop clears the entry and stops the timer. The caller holds mu.
func (v *View) drop() {
	v.have, v.out = false, InventoryOut{}
	if v.timer != nil {
		v.timer.Stop()
		v.timer = nil
	}
}

// expire is the timer callback of the fill with generation gen: it clears only its own.
func (v *View) expire(gen uint64) {
	v.mu.Lock()
	defer v.mu.Unlock()
	if v.gen != gen {
		return
	}
	v.drop()
}

// cached returns the entry when it may be served. The caller holds mu.
func (v *View) cached(fresh bool) (InventoryOut, bool) {
	if !v.have {
		return InventoryOut{}, false
	}
	age := v.Now().Sub(v.at)
	if age < 0 || age >= CacheTTL { // a clock that went backwards reads again
		return InventoryOut{}, false
	}
	if fresh && age >= FreshFloor {
		return InventoryOut{}, false
	}
	return v.out, true
}

// Read returns the classified inventory: the cached answer, or the result of the one read
// that is running (started now when none is). The read runs on a detached context with its
// own deadline, so a caller that leaves does not cancel it for the others; each caller waits
// bounded by its own context.
func (v *View) Read(ctx context.Context, fresh bool) (InventoryOut, error) {
	v.mu.Lock()
	if o, ok := v.cached(fresh); ok {
		v.mu.Unlock()
		return o, nil
	}
	f := v.cur
	if f != nil && f.gen != v.gen {
		f = nil // started before an Invalidate: it would show what the prune changed as not changed
	}
	if f == nil {
		f = &flight{done: make(chan struct{}), gen: v.gen}
		v.cur = f
		cctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), readBound)
		go v.fly(cctx, cancel, f)
	}
	v.mu.Unlock()
	select {
	case <-f.done:
		return f.out, f.err
	case <-ctx.Done():
		return InventoryOut{}, actions.Unavailable("Docker is still being read: try again in a moment")
	}
}

func (v *View) fly(ctx context.Context, cancel context.CancelFunc, f *flight) {
	defer cancel()
	var out InventoryOut
	var err error
	func() {
		defer func() {
			if r := recover(); r != nil {
				err = actions.Unavailable("could not read Docker")
			}
		}()
		out, err = v.read(ctx)
	}()
	v.mu.Lock()
	if err == nil && f.gen == v.gen {
		v.gen++ // this fill's own generation
		v.drop()
		v.have, v.out, v.at = true, out, v.Now()
		gen := v.gen
		v.timer = v.AfterFunc(CacheTTL, func() { v.expire(gen) })
	}
	if v.cur == f {
		v.cur = nil
	}
	f.out, f.err = out, err
	v.mu.Unlock()
	close(f.done)
}

// read reads Docker once and classifies it.
func (v *View) read(ctx context.Context) (InventoryOut, error) {
	if v.Ops == nil {
		return InventoryOut{}, actions.Unavailable("the Docker page needs the local agent")
	}
	facts, err := loadFacts(ctx, v.DB, v.Install, v.Managed, v.server)
	if err != nil {
		return InventoryOut{}, err
	}
	inv, err := v.Ops.Inventory(ctx)
	if err != nil {
		return InventoryOut{}, actions.Unavailable("Status unknown: could not read Docker")
	}
	o := newSnapshot(inv, facts.with(inv)).out(v.Now())
	o.Server, o.Mode = v.server, inv.Mode
	return o, nil
}

// ---- the action ----

// Register registers docker.inventory.
func Register(r *actions.Registry, v *View) {
	actions.Register(r, actions.Def[InventoryIn, InventoryOut]{
		Name: "docker.inventory", Summary: "Everything Docker holds on this server, or on an enrolled one (server; what it shows there its root decides): containers, images, volumes and networks, including what ServerDock did not create, each marked as ServerDock's or not and with the containers that use it. Read-only; environment variables, commands, most labels, volume options and host paths are never read. Kept for 45 seconds; fresh reads again only when the answer is older than 10 seconds. Admin only: it lists the software the operator runs beside ServerDock.",
		Risk: actions.RiskRead, Scope: actions.ScopeAdmin,
		Execute: func(ctx context.Context, _ actions.Call, in InventoryIn) (InventoryOut, error) {
			on, err := v.On(ctx, in.Server)
			if err != nil {
				return InventoryOut{}, err
			}
			return on.Read(ctx, in.Fresh)
		},
	})
}

// RegisterReads registers the Docker page's other reads (the volume sizes and the prune
// previews). Both are read risk, admin scope: MCP is denied because the registry lets MCP
// run only read-scope actions.
func RegisterReads(r *actions.Registry, v *View) {
	actions.Register(r, actions.Def[SizesIn, VolumeSizesOut]{
		Name: "docker.volume_sizes", Summary: "The size of each Docker volume, from one /system/df?type=volume (Docker measures every local volume, which can take minutes on large ones). A volume Docker does not size is size_known false, never 0. Kept for 60 seconds; shares a one-slot gate with housekeeping.disk so two volume walks never run at once. Admin only.",
		Risk: actions.RiskRead, Scope: actions.ScopeAdmin,
		Execute: func(ctx context.Context, _ actions.Call, in SizesIn) (VolumeSizesOut, error) {
			on, err := v.On(ctx, in.Server)
			if err != nil {
				return VolumeSizesOut{}, err
			}
			return on.volumeSizesOut(ctx)
		},
	})
	actions.Register(r, actions.Def[PreviewIn, PreviewOut]{
		Name: "docker.prune_preview", Summary: "What a prune of one kind (containers, images, volumes, networks or build_cache) would remove: only objects ServerDock did not create and nothing uses, at most 200, each with the fingerprint docker.prune re-checks. Read fresh from Docker, never from the inventory cache; one read per kind at a time and an answer under 10 seconds old is returned as is. Changes nothing. Admin only.",
		Risk: actions.RiskRead, Scope: actions.ScopeAdmin,
		Target: func(in PreviewIn) string { return in.Kind },
		Execute: func(ctx context.Context, _ actions.Call, in PreviewIn) (PreviewOut, error) {
			on, err := v.On(ctx, in.Server)
			if err != nil {
				return PreviewOut{}, err
			}
			return on.Preview(ctx, in.Kind)
		},
	})
}
