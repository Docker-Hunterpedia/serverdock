// Package connproof is how Keep of a firewall change proves that a new connection got in
// (plan 0050 D5): the panel's own proxy records when each connection was accepted, on
// CLOCK_MONOTONIC, and tells the API in a header of its own.
package connproof

import "context"

// The headers between the proxy and the API, on the proxy's socket only.
const (
	// HeaderAccepted is the accept time of the connection; the proxy sets it over whatever
	// a client sent, and an app never gets it.
	HeaderAccepted = "X-Serverdock-Conn-Accepted"
	// HeaderReconnect is the API's answer "this connection is too old": the proxy closes it.
	HeaderReconnect = "X-Serverdock-Reconnect"
)

// Conn is what the API knows of the connection of one request.
type Conn struct {
	// Accepted is the accept time, 0 when the request did not come through the proxy.
	Accepted int64
	// Client is the address the request came from, "" when not known.
	Client string
	// Reconnect asks the proxy to close the connection after the answer.
	Reconnect bool
}

type key struct{}

// With puts c into ctx.
func With(ctx context.Context, c *Conn) context.Context { return context.WithValue(ctx, key{}, c) }

// From is the connection of ctx; never nil.
func From(ctx context.Context) *Conn {
	if c, ok := ctx.Value(key{}).(*Conn); ok {
		return c
	}
	return &Conn{}
}
