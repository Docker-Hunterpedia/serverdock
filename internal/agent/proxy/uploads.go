package proxy

import (
	"crypto/tls"
	"sync/atomic"
)

// certMap is the uploaded certificates by exact name (plan 0006 D12): one atomic
// pointer to an immutable map, read by the manager module on every handshake of an
// uploaded name and by the :80 handler. It is never filled from the JSON config.
// nil means "none". Server mode only (nothing stores it in agent mode).
var certMap atomic.Pointer[map[string]*tls.Certificate]

// uploadedPresent reports whether name has an uploaded certificate in the map
// (expired or not).
func uploadedPresent(name string) bool {
	if m := certMap.Load(); m != nil {
		_, ok := (*m)[name]
		return ok
	}
	return false
}
