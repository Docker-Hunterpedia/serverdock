package dockerapi

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/netip"
	"net/url"
)

// NetworkConnect connects a container to a network, by the network's full id and the
// container's full id, with at most one extra name and, when ip is set, that static address.
// Docker refuses a container that is on the network already: the caller looks first.
func (c *Client) NetworkConnect(ctx context.Context, network, container, alias string, ip netip.Addr) error {
	if !validNetworkID(network) || !ValidFullID(container) {
		return errors.New("dockerapi: network connect: bad id")
	}
	type ipam struct {
		IPv4Address string `json:"IPv4Address,omitempty"`
	}
	type endpoint struct {
		IPAMConfig *ipam    `json:"IPAMConfig,omitempty"`
		Aliases    []string `json:"Aliases,omitempty"`
	}
	req := struct {
		Container      string   `json:"Container"`
		EndpointConfig endpoint `json:"EndpointConfig"`
	}{Container: container}
	if alias != "" {
		req.EndpointConfig.Aliases = []string{alias}
	}
	if ip.IsValid() {
		req.EndpointConfig.IPAMConfig = &ipam{IPv4Address: ip.String()}
	}
	body, _ := json.Marshal(req)
	st, resp, err := c.call(ctx, c.short, http.MethodPost, "/networks/"+network+"/connect", body)
	if err != nil {
		return err
	}
	return statusErr("network connect", st, resp, http.StatusOK)
}

// NetworkDisconnect takes a container off a network (never forced: a forced disconnect can
// leave Docker's records and the container apart).
func (c *Client) NetworkDisconnect(ctx context.Context, network, container string) error {
	if !validNetworkID(network) || !ValidFullID(container) {
		return errors.New("dockerapi: network disconnect: bad id")
	}
	body, _ := json.Marshal(struct {
		Container string `json:"Container"`
	}{container})
	st, resp, err := c.call(ctx, c.short, http.MethodPost, "/networks/"+network+"/disconnect", body)
	if err != nil {
		return err
	}
	return statusErr("network disconnect", st, resp, http.StatusOK)
}

// NetworkLeave takes off an endpoint whose network is gone or was made again under its
// name: only the name reaches such an endpoint (Docker answers the old id with "not found").
func (c *Client) NetworkLeave(ctx context.Context, name, container string) error {
	if !isName(name, 64) || !ValidFullID(container) {
		return errors.New("dockerapi: network leave: bad name or id")
	}
	body, _ := json.Marshal(struct {
		Container string `json:"Container"`
	}{container})
	st, resp, err := c.call(ctx, c.short, http.MethodPost, "/networks/"+url.PathEscape(name)+"/disconnect", body)
	if err != nil {
		return err
	}
	return statusErr("network leave", st, resp, http.StatusOK)
}
