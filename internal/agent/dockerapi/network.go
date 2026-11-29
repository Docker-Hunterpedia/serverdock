package dockerapi

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/netip"
	"net/url"
	"regexp"
	"sort"
	"strings"

	"github.com/Docker-Hunterpedia/serverdock/internal/agent"
	"github.com/Docker-Hunterpedia/serverdock/internal/policy"
)

// ErrForeignNetwork is a same-name network that is not ours (it lacks one of
// the expected labels).
var ErrForeignNetwork = errors.New("dockerapi: a network with this name exists and is not ServerDock's")

// ErrNetworkSettings is our network with settings that differ from what
// NetworkEnsure creates (driver, gateway, IPRange, inter-container traffic).
var ErrNetworkSettings = errors.New("dockerapi: the network exists with other settings")

// ErrSubnetOverlap is Docker refusing to create the network because its subnet
// overlaps another network or a host route.
var ErrSubnetOverlap = errors.New("dockerapi: the subnet overlaps another network")

// ErrSubnetMismatch is our network with another subnet than the one asked for.
var ErrSubnetMismatch = errors.New("dockerapi: the network exists with another subnet")

// ErrInvalidSubnet is a subnet NetworkEnsure refuses before asking Docker.
var ErrInvalidSubnet = errors.New("dockerapi: subnet must be a canonical IPv4 CIDR from /16 to /26")

var networkNameRe = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9_.-]{0,63}$`)

// NetworkSpec describes the app network.
type NetworkSpec struct {
	Name   string
	Subnet string            // IPv4 CIDR, canonical, /16 to /26
	Labels map[string]string // all must be present, with these values, on an existing network
}

// NetworkInfo is a network as ServerDock sees it.
type NetworkInfo struct {
	ID      string
	Driver  string
	Subnet  string
	Gateway string
	IPRange string
	ICC     string // the enable_icc option ("" when unset)
	// Internal is the network's Internal flag (no outside route).
	Internal bool
	// GatewayModeIPv4 and GatewayModeIPv6 are the com.docker.network.bridge.
	// gateway_mode_* options ("" when unset, which Docker treats as nat).
	GatewayModeIPv4, GatewayModeIPv6 string
	Labels                           map[string]string
	// Used maps the address of every connected endpoint to the container id.
	// Docker lists only connected endpoints, so a stopped container is absent.
	Used map[string]string
}

// networkAddrs derives the gateway (the subnet's .1) and the dynamic IPRange
// (the top quarter: a /26 of a /24) of a subnet. This client accepts /16 to /26;
// the policy narrows --app-subnet to /24 to /20 (step 4a).
func networkAddrs(subnet string) (gateway netip.Addr, ipRange netip.Prefix, err error) {
	gateway, ipRange, err = policy.NetworkAddrs(subnet)
	if err != nil {
		return netip.Addr{}, netip.Prefix{}, ErrInvalidSubnet
	}
	return gateway, ipRange, nil
}

// DynamicRange returns the IPRange Docker may hand out dynamically on a subnet
// created by NetworkEnsure (its top quarter).
func DynamicRange(subnet string) (netip.Prefix, error) {
	_, r, err := networkAddrs(subnet)
	return r, err
}

// NetworkEnsure makes sure the app network exists, and is idempotent. An
// existing network must carry spec's labels (else ErrForeignNetwork) and the
// same subnet (else ErrSubnetMismatch); it is never recreated. A new network is
// a bridge with the explicit subnet, the Gateway set to the subnet's .1 (with
// IPRange set Docker could otherwise take the gateway from the range), IPRange
// set to the top quarter so a hand-attached container never takes an address
// ServerDock allocates, and inter-container traffic off.
func (c *Client) NetworkEnsure(ctx context.Context, spec NetworkSpec) (NetworkInfo, error) {
	if !networkNameRe.MatchString(spec.Name) {
		return NetworkInfo{}, errors.New("dockerapi: invalid network name")
	}
	if len(spec.Labels) == 0 {
		return NetworkInfo{}, errors.New("dockerapi: a network needs ownership labels")
	}
	gw, rng, err := networkAddrs(spec.Subnet)
	if err != nil {
		return NetworkInfo{}, err
	}
	check := func() (NetworkInfo, error) {
		info, err := c.NetworkInspect(ctx, spec.Name)
		if err != nil {
			return NetworkInfo{}, err
		}
		for k, v := range spec.Labels {
			if got, ok := info.Labels[k]; !ok || got != v {
				return NetworkInfo{}, ErrForeignNetwork
			}
		}
		if info.Subnet != spec.Subnet {
			return NetworkInfo{}, fmt.Errorf("%w (%s, asked for %s)", ErrSubnetMismatch, info.Subnet, spec.Subnet)
		}
		if err := checkGatewayMode(info, natRecovery(spec)); err != nil {
			return NetworkInfo{}, err
		}
		switch {
		case info.Driver != "bridge":
			return NetworkInfo{}, fmt.Errorf("%w: driver is %q, not bridge", ErrNetworkSettings, agent.CleanText(info.Driver, 32))
		case info.Gateway != gw.String():
			return NetworkInfo{}, fmt.Errorf("%w: gateway is %q, not %s", ErrNetworkSettings, agent.CleanText(info.Gateway, 64), gw)
		case info.IPRange != rng.String():
			return NetworkInfo{}, fmt.Errorf("%w: IPRange is %q, not %s", ErrNetworkSettings, agent.CleanText(info.IPRange, 64), rng)
		case info.ICC != "false":
			return NetworkInfo{}, fmt.Errorf("%w: inter-container traffic is not disabled", ErrNetworkSettings)
		}
		return info, nil
	}
	info, err := check()
	if !errors.Is(err, ErrNotFound) {
		return info, err
	}
	body, _ := json.Marshal(createNetwork{
		Name:   spec.Name,
		Driver: "bridge",
		IPAM: createIPAM{Driver: "default", Config: []createIPAMConfig{
			{Subnet: spec.Subnet, IPRange: rng.String(), Gateway: gw.String()},
		}},
		Options: map[string]string{"com.docker.network.bridge.enable_icc": "false"},
		Labels:  spec.Labels,
	})
	st, resp, err := c.call(ctx, c.short, http.MethodPost, "/networks/create", body)
	if err != nil {
		return NetworkInfo{}, err
	}
	if err := statusErr("network create", st, resp, http.StatusCreated); err != nil {
		if errors.Is(err, ErrConflict) { // created by someone else in between
			return check()
		}
		var ae *APIError
		if errors.As(err, &ae) && ae.Status == http.StatusForbidden && strings.Contains(strings.ToLower(ae.Msg), "overlap") {
			return NetworkInfo{}, fmt.Errorf("%w: %s", ErrSubnetOverlap, ae.Msg)
		}
		return NetworkInfo{}, err
	}
	return check()
}

type createNetwork struct {
	Name     string            `json:"Name"`
	Driver   string            `json:"Driver"`
	IPAM     createIPAM        `json:"IPAM"`
	Options  map[string]string `json:"Options"`
	Labels   map[string]string `json:"Labels"`
	Internal bool              `json:"Internal,omitempty"`
}

type createIPAM struct {
	Driver string             `json:"Driver"`
	Config []createIPAMConfig `json:"Config"`
}

type createIPAMConfig struct {
	Subnet  string `json:"Subnet"`
	IPRange string `json:"IPRange,omitempty"`
	Gateway string `json:"Gateway,omitempty"`
}

// NetworkInspect inspects a network by name. A missing network is ErrNotFound.
// Only the first IPv4 IPAM entry is read.
func (c *Client) NetworkInspect(ctx context.Context, name string) (NetworkInfo, error) {
	if !networkNameRe.MatchString(name) {
		return NetworkInfo{}, errors.New("dockerapi: invalid network name")
	}
	st, body, err := c.call(ctx, c.short, http.MethodGet, "/networks/"+url.PathEscape(name), nil)
	if err != nil {
		return NetworkInfo{}, err
	}
	if err := statusErr("network inspect", st, body, http.StatusOK); err != nil {
		return NetworkInfo{}, err
	}
	var r struct {
		Id       string
		Name     string
		Driver   string
		Internal bool
		Options  map[string]string
		Labels   map[string]string
		IPAM     struct {
			Config []struct{ Subnet, IPRange, Gateway string }
		}
		Containers map[string]struct{ IPv4Address string }
	}
	if err := json.Unmarshal(body, &r); err != nil {
		return NetworkInfo{}, fmt.Errorf("dockerapi: network inspect: %w", err)
	}
	if r.Name != name { // Docker also matches id prefixes
		return NetworkInfo{}, &APIError{Op: "network inspect", Status: http.StatusNotFound}
	}
	info := NetworkInfo{ID: r.Id, Driver: r.Driver, ICC: r.Options["com.docker.network.bridge.enable_icc"], Internal: r.Internal, Labels: r.Labels, Used: map[string]string{},
		GatewayModeIPv4: r.Options[optGatewayModeIPv4], GatewayModeIPv6: r.Options[optGatewayModeIPv6]}
	for _, cfg := range r.IPAM.Config {
		if p, err := netip.ParsePrefix(cfg.Subnet); err == nil && p.Addr().Is4() {
			info.Subnet, info.Gateway, info.IPRange = cfg.Subnet, cfg.Gateway, cfg.IPRange
			break
		}
	}
	ids := make([]string, 0, len(r.Containers))
	for id := range r.Containers {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	for _, id := range ids {
		if p, err := netip.ParsePrefix(r.Containers[id].IPv4Address); err == nil {
			info.Used[p.Addr().String()] = id
		}
	}
	return info, nil
}

// NetworkSubnet is the name and IPv4 subnets of one Docker network.
type NetworkSubnet struct {
	ID      string
	Name    string
	Subnets []netip.Prefix
	// Labels holds only the serverdock.* labels (see ourLabels): the instance and
	// project labels a resync rule needs. LabelsDropped says when one was not kept.
	Labels        map[string]string
	LabelsDropped bool
}

// maxNetworks bounds what NetworkSubnets returns; more networks than this is
// not a host ServerDock helps choose a subnet on.
const maxNetworks = 4096

// NetworkSubnets lists every Docker network with its IPv4 subnets (IPAM
// entries that do not parse as IPv4 prefixes are ignored). Subnet selection at
// first start uses it to avoid every network that already exists.
func (c *Client) NetworkSubnets(ctx context.Context) ([]NetworkSubnet, error) {
	st, body, err := c.call(ctx, c.short, http.MethodGet, "/networks", nil)
	if err != nil {
		return nil, err
	}
	if err := statusErr("network list", st, body, http.StatusOK); err != nil {
		return nil, err
	}
	var r []struct {
		ID     string `json:"Id"`
		Name   string
		Labels map[string]string
		IPAM   struct {
			Config []struct{ Subnet string }
		}
	}
	if err := json.Unmarshal(body, &r); err != nil {
		return nil, fmt.Errorf("dockerapi: network list: %w", err)
	}
	if len(r) > maxNetworks {
		return nil, fmt.Errorf("dockerapi: network list: more than %d networks", maxNetworks)
	}
	out := make([]NetworkSubnet, 0, len(r))
	for _, n := range r {
		ns := NetworkSubnet{ID: agent.CleanText(n.ID, 80), Name: agent.CleanText(n.Name, 64)}
		ns.Labels, ns.LabelsDropped = ourLabels(n.Labels)
		for _, cfg := range n.IPAM.Config {
			if p, err := netip.ParsePrefix(cfg.Subnet); err == nil && p.Addr().Is4() {
				ns.Subnets = append(ns.Subnets, p.Masked())
			}
		}
		out = append(out, ns)
	}
	return out, nil
}

const (
	optGatewayModeIPv4 = "com.docker.network.bridge.gateway_mode_ipv4"
	optGatewayModeIPv6 = "com.docker.network.bridge.gateway_mode_ipv6"
)

// natOK reports whether a gateway mode is the safe default: unset or nat. Any
// other mode (nat-unprotected, routed, isolated, ...) changes who can reach the
// container's unpublished ports, which ServerDock's isolation relies on.
func natOK(mode string) bool { return mode == "" || mode == "nat" }

// natRecovery builds the recovery text for an app network (the M3a network)
// whose gateway mode was changed. It means downtime, so it says so.
func natRecovery(spec NetworkSpec) string {
	inst := agent.CleanText(spec.Labels["serverdock.instance"], 64)
	if inst == "" {
		inst = "<id>"
	}
	return "Recovery, which means app downtime: " +
		"1. stop ServerDock; " +
		"2. docker rm -f $(docker ps -aq --filter label=serverdock.instance=" + inst + "); " +
		"3. docker network rm " + spec.Name + "; " +
		"4. start ServerDock, which recreates the network with the recorded subnet; " +
		"5. redeploy each service. " +
		"New deploys are refused until then; running apps keep serving until step 2"
}

// checkGatewayMode refuses a network whose gateway mode is not nat.
func checkGatewayMode(info NetworkInfo, recovery string) error {
	for _, m := range []struct{ opt, mode string }{{"gateway_mode_ipv4", info.GatewayModeIPv4}, {"gateway_mode_ipv6", info.GatewayModeIPv6}} {
		if !natOK(m.mode) {
			return fmt.Errorf("%w: %s is %q, not nat, so unpublished container ports may be reachable from the LAN. %s",
				ErrNetworkSettings, m.opt, agent.CleanText(m.mode, 32), recovery)
		}
	}
	return nil
}

// ProjectNetworkSpec describes a project's internal network.
type ProjectNetworkSpec struct {
	Name   string
	Subnet string            // IPv4 CIDR, canonical, /16 to /26 (a project gets a /25)
	Labels map[string]string // all must be present, with these values, on an existing network
}

// ProjectNetworkEnsure makes sure a project's network exists, and is idempotent.
// It is an internal bridge (no outside route, no NAT) with an explicit subnet,
// our labels and Docker's own gateway and address pool; inter-container traffic
// stays on, because services in a project reach each other by name. An existing
// network must carry spec's labels (ErrForeignNetwork), the same subnet
// (ErrSubnetMismatch), be an internal bridge and have a gateway mode of nat or
// none (ErrNetworkSettings); it is never recreated or changed.
func (c *Client) ProjectNetworkEnsure(ctx context.Context, spec ProjectNetworkSpec) (NetworkInfo, error) {
	if !networkNameRe.MatchString(spec.Name) {
		return NetworkInfo{}, errors.New("dockerapi: invalid network name")
	}
	if len(spec.Labels) == 0 {
		return NetworkInfo{}, errors.New("dockerapi: a network needs ownership labels")
	}
	if _, _, err := networkAddrs(spec.Subnet); err != nil {
		return NetworkInfo{}, err
	}
	check := func() (NetworkInfo, error) {
		info, err := c.NetworkInspect(ctx, spec.Name)
		if err != nil {
			return NetworkInfo{}, err
		}
		for k, v := range spec.Labels {
			if got, ok := info.Labels[k]; !ok || got != v {
				return NetworkInfo{}, ErrForeignNetwork
			}
		}
		if info.Subnet != spec.Subnet {
			return NetworkInfo{}, fmt.Errorf("%w (%s, asked for %s)", ErrSubnetMismatch, info.Subnet, spec.Subnet)
		}
		if err := checkGatewayMode(info, "Remove the project's containers and the network "+spec.Name+" and deploy again (this means downtime for the project's services)"); err != nil {
			return NetworkInfo{}, err
		}
		switch {
		case info.Driver != "bridge":
			return NetworkInfo{}, fmt.Errorf("%w: driver is %q, not bridge", ErrNetworkSettings, agent.CleanText(info.Driver, 32))
		case !info.Internal:
			return NetworkInfo{}, fmt.Errorf("%w: the network is not internal", ErrNetworkSettings)
		}
		return info, nil
	}
	info, err := check()
	if !errors.Is(err, ErrNotFound) {
		return info, err
	}
	body, _ := json.Marshal(createNetwork{
		Name:     spec.Name,
		Driver:   "bridge",
		IPAM:     createIPAM{Driver: "default", Config: []createIPAMConfig{{Subnet: spec.Subnet}}},
		Options:  map[string]string{},
		Labels:   spec.Labels,
		Internal: true,
	})
	st, resp, err := c.call(ctx, c.short, http.MethodPost, "/networks/create", body)
	if err != nil {
		return NetworkInfo{}, err
	}
	if err := statusErr("network create", st, resp, http.StatusCreated); err != nil {
		if errors.Is(err, ErrConflict) { // created by someone else in between
			return check()
		}
		var ae *APIError
		if errors.As(err, &ae) && ae.Status == http.StatusForbidden && strings.Contains(strings.ToLower(ae.Msg), "overlap") {
			return NetworkInfo{}, fmt.Errorf("%w: %s", ErrSubnetOverlap, ae.Msg)
		}
		return NetworkInfo{}, err
	}
	return check()
}

// NetworkRemove removes a network by exact name, never forced (the Engine API
// has no force for networks: a network with connected endpoints is ErrConflict).
// The name is inspected first and the removal goes by the full id, because
// Docker also matches an id prefix: a name that looks like one must not remove
// another network. A missing network is ErrNotFound. The caller checks that the
// network is ServerDock's own before it calls this.
func (c *Client) NetworkRemove(ctx context.Context, name string) error {
	info, err := c.NetworkInspect(ctx, name)
	if err != nil {
		return err
	}
	if info.ID == "" || !validNetworkID(info.ID) {
		return errors.New("dockerapi: network remove: bad network id")
	}
	st, body, err := c.call(ctx, c.short, http.MethodDelete, "/networks/"+info.ID, nil)
	if err != nil {
		return err
	}
	return statusErr("network remove", st, body, http.StatusNoContent)
}

var networkIDRe = regexp.MustCompile(`^[0-9a-f]{64}$`)

func validNetworkID(id string) bool { return networkIDRe.MatchString(id) }
