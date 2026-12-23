package proxy

import (
	"crypto/rand"
	"encoding/binary"
	"encoding/hex"
	"net/http"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/edgepolicy"
)

// Request IDs (plan 0040, section B): 32 hex characters, 8 of the time and 24 random, so a
// search knows which piece of the log to open. A visitor's value is never used as ours.

// The headers, in Go's canonical spelling.
const (
	requestIDHeader = "X-Serverdock-Request-Id"
	plainIDHeader   = "X-Request-Id"
)

func newRequestID(now time.Time) string {
	var b [16]byte
	binary.BigEndian.PutUint32(b[:4], uint32(now.Unix()))
	_, _ = rand.Read(b[4:]) // never fails
	var h [32]byte
	hex.Encode(h[:], b[:])
	return string(h[:])
}

// idHeader is the header the app's setting puts our ID in, "" for off.
func idHeader(mode string) string {
	switch mode {
	case edgepolicy.RequestIDSeparate:
		return requestIDHeader
	case edgepolicy.RequestIDReplace:
		return plainIDHeader
	}
	return ""
}

// setRequestID tells the app and the visitor the ID. In replace mode the visitor's own
// values of both headers are dropped. The response header is set now, for the error pages
// that Caddy writes after us, and again when the response starts.
func setRequestID(key string, r *http.Request, w http.ResponseWriter, value []string) {
	if key == plainIDHeader {
		delete(r.Header, requestIDHeader)
	}
	r.Header[key] = value
	w.Header()[key] = value
}
