package agentops

import (
	"context"
	"encoding/json"
	"fmt"

	"github.com/Docker-Hunterpedia/serverdock/internal/agent"
)

// The tunnel ops (plan 0041, track 41-E). The hub sends the complete wanted state; the image,
// the limits and the configuration are the agent's own.

// TunnelRunner is what runs cloudflared on this server (internal/tunnel). Without it the
// tunnel ops are not served and tunnel/1 is not listed.
type TunnelRunner interface {
	// Ensure makes the containers match wanted; nil means none.
	Ensure(ctx context.Context, wanted *TunnelWanted) error
	Status(ctx context.Context) (TunnelStatusResult, error)
}

// TunnelWanted is one tunnel's identity and credentials. Secret opens that one tunnel only; it
// is never logged or returned, and the type prints without it.
type TunnelWanted struct {
	TunnelID string `json:"tunnel_id"`
	Account  string `json:"account"`
	Secret   string `json:"secret"`
}

// String, GoString and Format keep the secret out of any log line or error.
func (w TunnelWanted) String() string   { return "tunnel " + w.TunnelID }
func (w TunnelWanted) GoString() string { return w.String() }
func (w TunnelWanted) Format(f fmt.State, _ rune) {
	_, _ = f.Write([]byte(w.String()))
}

// TunnelApplyArgs is the tunnel_apply request. No Wanted: there must be no tunnel.
type TunnelApplyArgs struct {
	Wanted *TunnelWanted `json:"wanted,omitempty"`
}

// The states of TunnelStatusResult.
const (
	TunnelConnected    = "connected"
	TunnelStarting     = "starting"
	TunnelNotConnected = "not_connected"
)

// TunnelStatusResult is the tunnel_status result. Reason is ServerDock's own words.
type TunnelStatusResult struct {
	State   string `json:"state"`
	Reason  string `json:"reason,omitempty"`
	Version string `json:"version,omitempty"`
}

func (h *handlers) tunnelApply(ctx context.Context, raw json.RawMessage, _ *agent.Out) (any, error) {
	var a TunnelApplyArgs
	if err := decode(raw, &a); err != nil {
		return nil, err
	}
	if err := h.Tunnel.Ensure(ctx, a.Wanted); err != nil {
		return nil, h.fail(ctx, agent.OpTunnelApply, err)
	}
	return Empty{}, nil
}

func (h *handlers) tunnelStatus(ctx context.Context, raw json.RawMessage, _ *agent.Out) (any, error) {
	if err := decode(raw, &Empty{}); err != nil {
		return nil, err
	}
	res, err := h.Tunnel.Status(ctx)
	if err != nil {
		return nil, h.fail(ctx, agent.OpTunnelStatus, err)
	}
	return res, nil
}
