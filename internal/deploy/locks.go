package deploy

import (
	"context"
	"sync"
)

// LOCK ORDER (plan 0004 "Lock order", extended by plan 0005 step 9). Five locks exist.
// They are taken in this order only, never the reverse, never two projects' locks by one
// goroutine, and two services' locks only through LockAfter (a database, then its pooler; the app a move's job works on, then the other one): the project lock, then the service
// lock, then the network lock, then the allocator's lock, then the route lock. The test-only checker
// (lockcheck_on.go, built with -tags testhooks) fails a run that breaks it.
//
//	project, shared     a deploy job, from its start (before its service lock) until its
//	                    container is created: the project's network is ensured and joined
//	                    under it, so it cannot be removed meanwhile.
//	project, exclusive  the removal of a project's network at the END of a service delete
//	                    (taken after the delete let go of its service lock, so a delete
//	                    holds no project lock while it works). reconciler.remove_network
//	                    takes none: it runs only from the resync, which takes this lock with
//	                    TryLock and skips a busy project.
//	service             a job, for its whole run; the resync takes it with TryLock only.
//	network             ProjectNets.Ensure, by project, while it looks at the networks and makes one.
//	allocator, route    inside a stage, as before.

// ServiceLocks is the per-service in-memory lock of plan 0004 ("Jobs and the
// scheduler", "Lock order"): the deploy runner holds a service's lock for the
// whole job, and the step 10 resync takes it with TryLock only, so it never waits
// behind a job. (The database already allows one running job per service; this lock
// is what makes the resync's "is a job running here" check race-free.)
//
// Entries exist only while a lock is held or awaited, so the map is bounded by
// the number of services in use at once (at most 2 running jobs plus the resync).
type ServiceLocks struct {
	mu   sync.Mutex
	m    map[int64]*svcLock
	kind lockKind // for the lock-order checker; 0 is a service lock
}

func (l *ServiceLocks) rank() lockKind {
	if l.kind == 0 {
		return lockService
	}
	return l.kind
}

type svcLock struct {
	ch   chan struct{} // capacity 1: a token in it means held
	refs int           // holders and waiters
}

// Lock waits for the service's lock or for ctx. It returns the unlock function.
func (l *ServiceLocks) Lock(ctx context.Context, service int64) (unlock func(), err error) {
	e := l.ref(service)
	select {
	case e.ch <- struct{}{}:
		lockTaken(l.rank(), l, service)
		return l.unlocker(service, e), nil
	case <-ctx.Done():
		l.unref(service, e)
		return nil, context.Cause(ctx)
	}
}

// LockAfter is Lock for a service that goes with first, whose lock the caller holds: a
// database and then its pooler (plan 0042), in a delete job; or the other app of a move (plan
// 0046), in the move's job. No two other places hold two services' locks, and none takes the
// reverse order of one that may run beside it: the guard keeps both apps of a move from others.
func (l *ServiceLocks) LockAfter(ctx context.Context, first, service int64) (unlock func(), err error) {
	defer lockPermit(l, first, service)()
	return l.Lock(ctx, service)
}

// TryLock takes the lock if it is free; it never waits.
func (l *ServiceLocks) TryLock(service int64) (unlock func(), ok bool) {
	e := l.ref(service)
	select {
	case e.ch <- struct{}{}:
		lockTaken(l.rank(), l, service)
		return l.unlocker(service, e), true
	default:
		l.unref(service, e)
		return nil, false
	}
}

func (l *ServiceLocks) ref(service int64) *svcLock {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.m == nil {
		l.m = map[int64]*svcLock{}
	}
	e := l.m[service]
	if e == nil {
		e = &svcLock{ch: make(chan struct{}, 1)}
		l.m[service] = e
	}
	e.refs++
	return e
}

func (l *ServiceLocks) unref(service int64, e *svcLock) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if e.refs--; e.refs == 0 {
		delete(l.m, service)
	}
}

func (l *ServiceLocks) unlocker(service int64, e *svcLock) func() {
	var once sync.Once
	return func() {
		once.Do(func() {
			lockReleased(l.rank(), l, service)
			<-e.ch
			l.unref(service, e)
		})
	}
}

// Len is the number of entries (for tests: it must return to 0).
func (l *ServiceLocks) Len() int {
	l.mu.Lock()
	defer l.mu.Unlock()
	return len(l.m)
}

// ProjectLocks is the per-project reader/writer lock of plan 0005 step 9. A deploy
// holds it SHARED from the start of its job until its container is created (so the
// project's network, ensured at the check stage and joined at the create, cannot be
// removed under it); a service delete and reconciler.remove_network hold it
// EXCLUSIVELY, at the end of a service delete (so a network is never removed between the
// agent's container check and its delete while a create lands on it). Many deploys of one project run together;
// a delete waits for them and, once it waits, no new deploy starts ahead of it.
//
// It has no goroutine and no timer: a waiter blocks on a channel that is closed and
// replaced at every release, against its own context. Entries exist only while a lock
// is held or awaited, so the map is bounded by the number of projects in use at once.
type ProjectLocks struct {
	mu sync.Mutex
	m  map[int64]*projLock
}

type projLock struct {
	readers int
	writer  bool
	waitW   int           // writers waiting: new readers queue behind them
	changed chan struct{} // closed and replaced at every release or give-up
	refs    int           // holders and waiters
}

// RLock waits for the project's lock in shared mode, or for ctx. It returns the
// unlock function.
func (l *ProjectLocks) RLock(ctx context.Context, project int64) (unlock func(), err error) {
	return l.acquire(ctx, project, false)
}

// Lock waits for the project's lock in exclusive mode, or for ctx.
func (l *ProjectLocks) Lock(ctx context.Context, project int64) (unlock func(), err error) {
	return l.acquire(ctx, project, true)
}

// TryLock takes the exclusive lock if nothing holds the project; it never waits.
func (l *ProjectLocks) TryLock(project int64) (unlock func(), ok bool) {
	l.mu.Lock()
	e := l.entry(project)
	if e.writer || e.readers > 0 {
		l.unrefLocked(project, e)
		l.mu.Unlock()
		return nil, false
	}
	e.writer = true
	l.mu.Unlock()
	lockTaken(lockProject, l, project)
	return l.unlocker(project, e, true), true
}

func (l *ProjectLocks) entry(project int64) *projLock {
	if l.m == nil {
		l.m = map[int64]*projLock{}
	}
	e := l.m[project]
	if e == nil {
		e = &projLock{changed: make(chan struct{})}
		l.m[project] = e
	}
	e.refs++
	return e
}

func (l *ProjectLocks) unrefLocked(project int64, e *projLock) {
	if e.refs--; e.refs == 0 {
		delete(l.m, project)
	}
}

// wake lets every waiter look again.
func (e *projLock) wake() {
	close(e.changed)
	e.changed = make(chan struct{})
}

func (l *ProjectLocks) acquire(ctx context.Context, project int64, write bool) (func(), error) {
	l.mu.Lock()
	e := l.entry(project)
	if write {
		e.waitW++
	}
	for {
		if write && !e.writer && e.readers == 0 {
			e.waitW--
			e.writer = true
			break
		}
		if !write && !e.writer && e.waitW == 0 {
			e.readers++
			break
		}
		ch := e.changed
		l.mu.Unlock()
		select {
		case <-ch:
			l.mu.Lock()
		case <-ctx.Done():
			l.mu.Lock()
			if write {
				e.waitW--
				e.wake() // readers that queued behind this writer may go on
			}
			l.unrefLocked(project, e)
			l.mu.Unlock()
			return nil, context.Cause(ctx)
		}
	}
	l.mu.Unlock()
	lockTaken(lockProject, l, project)
	return l.unlocker(project, e, write), nil
}

func (l *ProjectLocks) unlocker(project int64, e *projLock, write bool) func() {
	var once sync.Once
	return func() {
		once.Do(func() {
			lockReleased(lockProject, l, project)
			l.mu.Lock()
			if write {
				e.writer = false
			} else {
				e.readers--
			}
			e.wake()
			l.unrefLocked(project, e)
			l.mu.Unlock()
		})
	}
}

// Len is the number of entries (for tests: it must return to 0).
func (l *ProjectLocks) Len() int {
	l.mu.Lock()
	defer l.mu.Unlock()
	return len(l.m)
}
