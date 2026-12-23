package agentops

import (
	"context"
	"encoding/json"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/agent"
	"github.com/Docker-Hunterpedia/serverdock/internal/proxyspec"
)

// dns01_next (plan 0041): the hub keeps one question open, and the agent answers it with the
// next TXT record its proxy needs. An agent cannot call the hub itself.

// DNS01Source is the queue of an edge proxy that orders certificates by DNS-01: *proxy.Applier
// from step 41-C4. Without it dns01_next is not served and dns01/1 is not listed.
type DNS01Source interface {
	// DNS01Next takes the answer to the request before (nil: none) and waits at most wait for
	// the next one; an empty result means there is none.
	DNS01Next(ctx context.Context, wait time.Duration, done *proxyspec.DNS01Done) (proxyspec.DNS01Request, error)
}

// DNS01NextArgs is the dns01_next request.
type DNS01NextArgs struct {
	WaitS int                  `json:"wait_s"`
	Done  *proxyspec.DNS01Done `json:"done,omitempty"`
}

func (h *handlers) dns01Next(ctx context.Context, raw json.RawMessage, _ *agent.Out) (any, error) {
	var a DNS01NextArgs
	if err := decode(raw, &a); err != nil {
		return nil, err
	}
	wait := time.Duration(a.WaitS) * time.Second
	if a.WaitS < 0 || a.WaitS > int(agent.MaxDNS01Wait/time.Second) {
		return nil, opErr(agent.CodeInvalid, "wait_s out of range")
	}
	src, ok := h.Proxy.(DNS01Source)
	if !ok {
		return nil, opErr(agent.CodeConflict, "the proxy on this server makes no DNS checks")
	}
	req, err := src.DNS01Next(ctx, wait, a.Done)
	if err != nil {
		return nil, h.fail(ctx, agent.OpDNS01Next, err)
	}
	return req, nil
}
