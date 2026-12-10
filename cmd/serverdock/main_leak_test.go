package main

import (
	"fmt"
	"net/http"
	"os"
	"runtime/pprof"
	"testing"

	"go.uber.org/goleak"

	"github.com/Docker-Hunterpedia/serverdock/internal/store"
	"github.com/Docker-Hunterpedia/serverdock/internal/testbin"
)

// closeIdle drops the keep-alive connections tests leave in the shared
// http.DefaultTransport before goleak looks (their loops are not leaks of ours).
type closeIdle struct{ m *testing.M }

func (c closeIdle) Run() int {
	testbin.Init()
	// A store closed while a connection is still in use means a goroutine outlived the
	// server's work (the SQLITE_BUSY flake): print who, so CI shows it.
	store.CloseHook = func(n int) {
		fmt.Fprintf(os.Stderr, "STORE CLOSED WITH %d CONNECTION(S) IN USE; goroutines:\n", n)
		_ = pprof.Lookup("goroutine").WriteTo(os.Stderr, 1)
	}
	code := c.m.Run()
	testbin.Cleanup()
	http.DefaultClient.CloseIdleConnections()
	return code
}

// TestMain fails the package's tests if any goroutine outlives them.
func TestMain(m *testing.M) {
	goleak.VerifyTestMain(closeIdle{m},
		// certmagic's lock-file refresher sleeps one interval (5 s) after the
		// lock is released before it notices and exits; it cannot be stopped
		// from outside the library.
		goleak.IgnoreAnyFunction("github.com/caddyserver/certmagic.keepLockfileFresh"),
		// certmagic's ACME rate limiter is one shared loop per process that is never
		// stopped (plan 0006 V10: +1 goroutine from the first managed name on).
		goleak.IgnoreAnyFunction("github.com/caddyserver/certmagic.(*RingBufferRateLimiter).loop"),
	)
}
