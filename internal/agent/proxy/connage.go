package proxy

import (
	"context"
	"net"
	"net/http"
	"strconv"
	"sync"

	"github.com/caddyserver/caddy/v2"
	"github.com/caddyserver/caddy/v2/modules/caddyhttp"

	"github.com/Docker-Hunterpedia/serverdock/internal/connproof"
)

// serverdock_conn is on the panel's own route (plan 0050 D5): it records when each
// connection was accepted and tells the API, and closes the connection when the API says it
// is too old for a Keep. One time value for each connection, nothing that runs.

const (
	connHandlerName = "serverdock_conn"
	keepPath        = "/api/v1/actions/host.firewall_keep"
)

var registerConn sync.Once

func registerConnHandler() { registerConn.Do(func() { caddy.RegisterModule(ConnHandler{}) }) }

type acceptedKey struct{}

// ConnHandler is http.handlers.serverdock_conn.
type ConnHandler struct{}

// CaddyModule implements caddy.Module.
func (ConnHandler) CaddyModule() caddy.ModuleInfo {
	return caddy.ModuleInfo{ID: "http.handlers." + connHandlerName, New: func() caddy.Module { return new(ConnHandler) }}
}

// Provision notes the accept time of every connection of this server.
func (ConnHandler) Provision(ctx caddy.Context) error {
	if srv, ok := ctx.Value(caddyhttp.ServerCtxKey).(*caddyhttp.Server); ok {
		srv.RegisterConnContext(func(c context.Context, _ net.Conn) context.Context {
			return context.WithValue(c, acceptedKey{}, connproof.Now())
		})
	}
	return nil
}

// ServeHTTP sets the header over whatever the client sent.
func (ConnHandler) ServeHTTP(w http.ResponseWriter, r *http.Request, next caddyhttp.Handler) error {
	r.Header.Del(connproof.HeaderAccepted)
	if at, ok := r.Context().Value(acceptedKey{}).(int64); ok && at > 0 {
		r.Header.Set(connproof.HeaderAccepted, strconv.FormatInt(at, 10))
	}
	if r.URL.Path == keepPath {
		w = &closer{ResponseWriterWrapper: &caddyhttp.ResponseWriterWrapper{ResponseWriter: w}}
	}
	return next.ServeHTTP(w, r)
}

// closer turns the API's mark into "Connection: close": over HTTP/2 that sends GOAWAY.
type closer struct {
	*caddyhttp.ResponseWriterWrapper
}

// WriteHeader implements http.ResponseWriter.
func (c *closer) WriteHeader(status int) {
	h := c.Header()
	if h.Get(connproof.HeaderReconnect) != "" {
		h.Del(connproof.HeaderReconnect)
		h.Set("Connection", "close")
	}
	c.ResponseWriterWrapper.WriteHeader(status)
}

// Write implements http.ResponseWriter.
func (c *closer) Write(b []byte) (int, error) { return c.ResponseWriterWrapper.Write(b) }

var (
	_ caddyhttp.MiddlewareHandler = (*ConnHandler)(nil)
	_ caddy.Provisioner           = (*ConnHandler)(nil)
)
