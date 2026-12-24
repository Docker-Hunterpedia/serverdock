//go:build !testhooks

package deploy

// The lock-order checker (plan 0004 step 10) exists only in a testhooks build. In
// the shipped build these are empty functions the compiler removes.

// lockKind ranks the four locks of the deadlock rule: project lock, then service
// lock, then allocation lock, then route lock. They are only ever taken in that order.
type lockKind int

const (
	lockProject lockKind = 1
	lockService lockKind = 2
	lockAlloc   lockKind = 3
	lockRoute   lockKind = 4
)

func lockTaken(lockKind, any, int64)    {}
func lockReleased(lockKind, any, int64) {}

// lockPermit: see the testhooks build.
func lockPermit(any, int64, int64) func() { return func() {} }

// lockOrderReport is "" in a shipped build.
func lockOrderReport() string { return "" }

// lockCheckExempt excludes the calling goroutine from the checker until the returned
// function runs. Only a test of the lock types themselves (taking two services' locks
// to test the API, or one allocator's lock inside another's to interleave them) uses it.
func lockCheckExempt() func() { return func() {} }
