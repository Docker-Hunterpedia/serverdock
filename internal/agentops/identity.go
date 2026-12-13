package agentops

import (
	"context"
	"encoding/json"
	"errors"

	"github.com/Docker-Hunterpedia/serverdock/internal/agent"
)

// IdentityRenewer is the agent's side of a certificate renewal (plan 0033): *agent.Renewer.
type IdentityRenewer interface {
	// NewCSR makes a new key in identity/agent.key.next and returns its PEM certificate request.
	NewCSR() (string, error)
	// Install checks the hub's certificate and writes agent.crt.next.
	Install(certPEM, caPEM string) error
}

// identityCSR is the identity_csr op: a new key stays on this server; the result is the request.
func (h *handlers) identityCSR(_ context.Context, raw json.RawMessage, _ *agent.Out) (any, error) {
	if err := decode(raw, &Empty{}); err != nil {
		return nil, err
	}
	csr, err := h.Identity.NewCSR()
	if err != nil {
		h.Log.Warn("identity_csr failed", "err", agent.CleanText(err.Error(), 200))
		return nil, opErr(agent.CodeInvalid, "the new key could not be made: %s", agent.CleanText(err.Error(), 160))
	}
	return agent.IdentityCSRResult{CSR: csr}, nil
}

// identityInstall is the identity_install op. A refusal is "invalid" with the reason, and every
// current identity file stays as it was.
func (h *handlers) identityInstall(_ context.Context, raw json.RawMessage, _ *agent.Out) (any, error) {
	var a agent.IdentityInstallArgs
	if err := decode(raw, &a); err != nil {
		return nil, err
	}
	if a.Certificate == "" || a.CA == "" || len(a.Certificate) > agent.MaxIdentityInstall || len(a.CA) > agent.MaxIdentityInstall {
		return nil, opErr(agent.CodeInvalid, "certificate and ca are required and at most %d bytes each", agent.MaxIdentityInstall)
	}
	if err := h.Identity.Install(a.Certificate, a.CA); err != nil {
		reason := agent.CleanText(err.Error(), 200)
		if !errors.Is(err, agent.ErrInvalidInstall) {
			h.Log.Warn("identity_install failed", "err", reason)
		}
		return nil, opErr(agent.CodeInvalid, "%s", reason)
	}
	return agent.IdentityInstallResult{OK: true}, nil
}

// IdentityCSR asks the agent for a new key and its PEM certificate request (plan 0033 D2).
func (c *Client) IdentityCSR(ctx context.Context) (string, error) {
	raw, err := c.c.Call(ctx, agent.OpIdentityCSR, nil, nil)
	if err != nil {
		return "", err
	}
	var r agent.IdentityCSRResult
	if err := agent.DecodeArgs(raw, &r); err != nil || r.CSR == "" || len(r.CSR) > agent.MaxIdentityCSRResult {
		return "", bad(agent.OpIdentityCSR, "no usable request")
	}
	return r.CSR, nil
}

// IdentityInstall sends the certificate the hub issued, and the hub CA, to the agent.
func (c *Client) IdentityInstall(ctx context.Context, certPEM, caPEM string) error {
	raw, err := c.c.Call(ctx, agent.OpIdentityInstall, agent.IdentityInstallArgs{Certificate: certPEM, CA: caPEM}, nil)
	if err != nil {
		return err
	}
	var r agent.IdentityInstallResult
	if err := agent.DecodeArgs(raw, &r); err != nil || !r.OK {
		return bad(agent.OpIdentityInstall, "the agent did not confirm")
	}
	return nil
}
