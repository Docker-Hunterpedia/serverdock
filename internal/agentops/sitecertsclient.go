package agentops

import (
	"context"

	"github.com/Docker-Hunterpedia/serverdock/internal/agent"
)

// SiteCertRequest runs site_cert_request (plan 0046 D). The answer is text of a server that
// may be hostile: only its size is checked here.
func (c *Client) SiteCertRequest(ctx context.Context, host string) (string, error) {
	var r SiteCertRequestResult
	if err := c.call(ctx, agent.OpSiteCertRequest, SiteCertRequestArgs{Host: host}, &r, nil); err != nil {
		return "", err
	}
	if r.CSR == "" || len(r.CSR) > agent.MaxSiteCertRequestResult {
		return "", bad(agent.OpSiteCertRequest, "no usable request")
	}
	return r.CSR, nil
}

// SiteCertInstall runs site_cert_install. An empty chain removes the name.
func (c *Client) SiteCertInstall(ctx context.Context, host, chain string) error {
	var r SiteCertInstallResult
	if err := c.call(ctx, agent.OpSiteCertInstall, SiteCertInstallArgs{Host: host, Chain: chain}, &r, nil); err != nil {
		return err
	}
	if !r.OK {
		return bad(agent.OpSiteCertInstall, "not acknowledged")
	}
	return nil
}
