package dockerapi

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/netip"
	"net/url"
	"sort"
	"strconv"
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

// NetworkSpec describes the app network.
type NetworkSpec struct {
	Name   string
	Subnet string            // IPv4 CIDR, canonical, /16 to /26
	Labels map[string]string // all must be present, with these values, on an existing network
	// Subnet6, when set, makes a network that is created here one with outgoing IPv6 on this
	// private /64 (plan 0043, E). An existing network is never changed or judged by it.
	Subnet6 string
	// Internal makes a network without a way out (the bridge of services without internet).
	Internal bool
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
	// EnableIPv6 is the network's EnableIPv6 flag.
	EnableIPv6 bool
	// Subnet6 is the first private /64 of a network with IPv6 on ("" otherwise).
	Subnet6 string
	// Options are the network's driver options as Docker reports them.
	Options map[string]string
	Labels  map[string]string
	// Created is set by NetworkEnsure on a network this call made.
	Created bool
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
	if !isName(spec.Name, 64) {
		return NetworkInfo{}, errors.New("dockerapi: invalid network name")
	}
	if len(spec.Labels) == 0 {
		return NetworkInfo{}, errors.New("dockerapi: a network needs ownership labels")
	}
	gw, rng, err := networkAddrs(spec.Subnet)
	if err != nil {
		return NetworkInfo{}, err
	}
	if spec.Subnet6 != "" && !IsAppSubnet6(spec.Subnet6) {
		return NetworkInfo{}, errors.New("dockerapi: the IPv6 subnet must be a canonical private /64")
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
		if err := checkGatewayMode(spec.Name, info); err != nil {
			return NetworkInfo{}, err
		}
		if err := checkNetworkOptions(spec.Name, info); err != nil {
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
		case spec.Internal && !info.Internal:
			return NetworkInfo{}, fmt.Errorf("%w: the network is not internal", ErrNetworkSettings)
		}
		return info, nil
	}
	info, err := check()
	if !errors.Is(err, ErrNotFound) {
		return info, err
	}
	create := createNetwork{
		Name:   spec.Name,
		Driver: "bridge",
		IPAM: createIPAM{Driver: "default", Config: []createIPAMConfig{
			{Subnet: spec.Subnet, IPRange: rng.String(), Gateway: gw.String()},
		}},
		Options:  c.gatewayModeOptions(map[string]string{"com.docker.network.bridge.enable_icc": "false"}),
		Labels:   spec.Labels,
		Internal: spec.Internal,
	}
	if spec.Subnet6 != "" {
		create.EnableIPv6 = true
		create.IPAM.Config = append(create.IPAM.Config, createIPAMConfig{Subnet: spec.Subnet6})
	}
	body, _ := json.Marshal(create)
	st, resp, err := c.call(ctx, c.short, http.MethodPost, "/networks/create", body)
	if err != nil {
		return NetworkInfo{}, err
	}
	if err := statusErr("network create", st, resp, http.StatusCreated); err != nil {
		if errors.Is(err, ErrConflict) { // created by someone else in between
			return afterLostCreate(check())
		}
		var ae *APIError
		if errors.As(err, &ae) && ae.Status == http.StatusForbidden && strings.Contains(strings.ToLower(ae.Msg), "overlap") {
			return NetworkInfo{}, fmt.Errorf("%w: %s", ErrSubnetOverlap, ae.Msg)
		}
		return NetworkInfo{}, err
	}
	info, err = check()
	if err == nil && spec.Subnet6 != "" && info.Subnet6 != spec.Subnet6 {
		info, err = NetworkInfo{}, fmt.Errorf("%w: the network was not made with the IPv6 subnet", ErrNetworkSettings)
	}
	// Only a real verdict on the network (an option, the gateway mode, the driver,
	// not internal) removes it: a failed or timed-out inspect says nothing, and the
	// network may by now be in use by another caller.
	if errors.Is(err, ErrNetworkSettings) {
		c.removeCreated(ctx, resp)
	}
	info.Created = err == nil
	return info, err
}

type createNetwork struct {
	Name     string            `json:"Name"`
	Driver   string            `json:"Driver"`
	IPAM     createIPAM        `json:"IPAM"`
	Options  map[string]string `json:"Options"`
	Labels   map[string]string `json:"Labels"`
	Internal bool              `json:"Internal,omitempty"`
	// EnableIPv6 is left out unless true: a daemon's own default stays what it was.
	EnableIPv6 bool `json:"EnableIPv6,omitempty"`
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
	if !isName(name, 64) {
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
		Id         string
		Name       string
		Driver     string
		Internal   bool
		EnableIPv6 bool
		Options    map[string]string
		Labels     map[string]string
		IPAM       struct {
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
	info := NetworkInfo{Options: r.Options, ID: r.Id, Driver: r.Driver, ICC: r.Options["com.docker.network.bridge.enable_icc"], Internal: r.Internal, EnableIPv6: r.EnableIPv6, Labels: r.Labels, Used: map[string]string{},
		GatewayModeIPv4: r.Options[optGatewayModeIPv4], GatewayModeIPv6: r.Options[optGatewayModeIPv6]}
	for _, cfg := range r.IPAM.Config {
		if p, err := netip.ParsePrefix(cfg.Subnet); err == nil && p.Addr().Is4() {
			info.Subnet, info.Gateway, info.IPRange = cfg.Subnet, cfg.Gateway, cfg.IPRange
			break
		}
	}
	for _, cfg := range r.IPAM.Config {
		if r.EnableIPv6 && IsAppSubnet6(cfg.Subnet) {
			info.Subnet6 = cfg.Subnet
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

// IsAppSubnet6 reports whether s is a canonical /64 of the private IPv6 range fd00::/8, the
// only IPv6 subnet ServerDock gives a network.
func IsAppSubnet6(s string) bool {
	p, err := netip.ParsePrefix(s)
	return err == nil && p.Addr().Is6() && p.Bits() == 64 && p.Masked() == p && p.String() == s && p.Addr().As16()[0] == 0xfd
}

// NetworkSubnet is the name and IPv4 subnets of one Docker network.
type NetworkSubnet struct {
	ID      string
	Name    string
	Subnets []netip.Prefix
	// Subnets6 are the IPv6 IPAM subnets, filled only by NetworkSubnetsAllFamilies.
	Subnets6 []netip.Prefix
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
	return parseNetworkSubnets(body, false)
}

// NetworkSubnetsAllFamilies is NetworkSubnets that also fills Subnets6. Subnet selection
// keeps using NetworkSubnets (IPv4 only); the domain check, which must never probe into a
// local network of either family, uses this one.
func (c *Client) NetworkSubnetsAllFamilies(ctx context.Context) ([]NetworkSubnet, error) {
	st, body, err := c.call(ctx, c.short, http.MethodGet, "/networks", nil)
	if err != nil {
		return nil, err
	}
	if err := statusErr("network list", st, body, http.StatusOK); err != nil {
		return nil, err
	}
	return parseNetworkSubnets(body, true)
}

func parseNetworkSubnets(body []byte, both bool) ([]NetworkSubnet, error) {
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
			p, err := netip.ParsePrefix(cfg.Subnet)
			switch {
			case err != nil:
			case p.Addr().Is4():
				ns.Subnets = append(ns.Subnets, p.Masked())
			case both && p.Addr().Is6():
				ns.Subnets6 = append(ns.Subnets6, p.Masked())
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

// ErrGatewayMode is a network whose gateway mode is not nat. It is an
// ErrNetworkSettings too (errors.Is matches both).
var ErrGatewayMode = errors.New("dockerapi: the network's gateway mode is not nat")

// GatewayModeDocs is where the recovery steps for ErrGatewayMode are written.
const GatewayModeDocs = "docs/architecture.md#gateway-mode-recovery"

type gatewayModeError struct{ msg string }

func (e *gatewayModeError) Error() string { return e.msg }
func (e *gatewayModeError) Is(target error) bool {
	return target == ErrGatewayMode || target == ErrNetworkSettings
}

// checkGatewayMode refuses a network whose gateway mode is not nat. The text is
// short on purpose: it is cut to 512 bytes on the wire and to 240 in a boot
// reason, so it names the network, the option and its value, the exposure and
// the docs anchor that holds the recovery steps. The IPv6 mode is ignored on a
// network that has IPv6 off.
func checkGatewayMode(name string, info NetworkInfo) error {
	modes := []struct{ opt, mode string }{{"gateway_mode_ipv4", info.GatewayModeIPv4}}
	if info.EnableIPv6 {
		modes = append(modes, struct{ opt, mode string }{"gateway_mode_ipv6", info.GatewayModeIPv6})
	}
	for _, m := range modes {
		if !natOK(m.mode) {
			return &gatewayModeError{fmt.Sprintf("dockerapi: network %s: %s is %q, not nat; unpublished ports may be reachable from the LAN. Steps: %s",
				agent.CleanText(name, 64), m.opt, agent.CleanText(m.mode, 24), GatewayModeDocs)}
		}
	}
	return nil
}

// gatewayModeOptions are the options a new network is created with on an engine
// that knows them (API 1.48, Engine 28.0), so a daemon-wide default-network-opts
// cannot give a new network another mode. Older engines get no new option.
func (c *Client) gatewayModeOptions(opts map[string]string) map[string]string {
	if v := c.NegotiatedAPI(); v != "" && !apiLess(v, "1.48") {
		opts[optGatewayModeIPv4] = "nat"
		opts[optGatewayModeIPv6] = "nat"
	}
	return opts
}

// afterLostCreate re-inspects after a create that answered 409. A network that
// is gone again is a changed network, not a missing one.
func afterLostCreate(info NetworkInfo, err error) (NetworkInfo, error) {
	if errors.Is(err, ErrNotFound) {
		return NetworkInfo{}, fmt.Errorf("%w: the network changed while it was being created; try again", ErrConflict)
	}
	return info, err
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
	if !isName(spec.Name, 64) {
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
		if err := checkGatewayMode(spec.Name, info); err != nil {
			return NetworkInfo{}, err
		}
		if err := checkNetworkOptions(spec.Name, info); err != nil {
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
		Options:  c.gatewayModeOptions(map[string]string{}),
		Labels:   spec.Labels,
		Internal: true,
	})
	st, resp, err := c.call(ctx, c.short, http.MethodPost, "/networks/create", body)
	if err != nil {
		return NetworkInfo{}, err
	}
	if err := statusErr("network create", st, resp, http.StatusCreated); err != nil {
		if errors.Is(err, ErrConflict) { // created by someone else in between
			return afterLostCreate(check())
		}
		var ae *APIError
		if errors.As(err, &ae) && ae.Status == http.StatusForbidden && strings.Contains(strings.ToLower(ae.Msg), "overlap") {
			return NetworkInfo{}, fmt.Errorf("%w: %s", ErrSubnetOverlap, ae.Msg)
		}
		return NetworkInfo{}, err
	}
	info, err = check()
	// Only a real verdict on the network (an option, the gateway mode, the driver,
	// not internal) removes it: a failed or timed-out inspect says nothing, and the
	// network may by now be in use by another caller.
	if errors.Is(err, ErrNetworkSettings) {
		c.removeCreated(ctx, resp)
	}
	return info, err
}

// OptionsDocs is where the recovery steps for a network option ServerDock does
// not set are written.
const OptionsDocs = "docs/architecture.md#network-option-recovery"

const optMTU = "com.docker.network.driver.mtu"

// networkOptionOK lists the driver options one of our networks (the app network
// or a project's) may carry: the gateway modes (checked on their own), inter-
// container traffic, the IPv4/IPv6 switches Docker records on every network and
// an MTU (checked for its value). Anything else (a trusted_host_interfaces, a
// host binding address, a masquerade switch, any other option a daemon-wide
// default-network-opts added) changes who can reach the network or the host,
// and is refused: the check is default-deny.
var networkOptionOK = map[string]bool{
	optGatewayModeIPv4:                     true,
	optGatewayModeIPv6:                     true,
	"com.docker.network.bridge.enable_icc": true,
	"com.docker.network.enable_ipv4":       true,
	"com.docker.network.enable_ipv6":       true,
	optMTU:                                 true,
}

// validMTU reports whether v is a canonical integer from 68 to 65535.
func validMTU(v string) bool {
	n, err := strconv.Atoi(v)
	return err == nil && n >= 68 && n <= 65535 && strconv.Itoa(n) == v
}

// checkNetworkOptions refuses a network with a driver option outside
// networkOptionOK, or an MTU that is not 68..65535. The text is short on purpose
// (a boot reason keeps 240 bytes): the network, the option and the docs anchor
// that holds the recovery steps. It is an ErrNetworkSettings.
func checkNetworkOptions(name string, info NetworkInfo) error {
	keys := make([]string, 0, len(info.Options))
	for k, v := range info.Options {
		if !networkOptionOK[k] || (k == optMTU && !validMTU(v)) {
			keys = append(keys, k)
		}
	}
	if len(keys) == 0 {
		return nil
	}
	sort.Strings(keys)
	return &optionError{fmt.Sprintf("dockerapi: network %s: option %s is not one ServerDock sets. Steps: %s",
		agent.CleanText(name, 64), agent.CleanText(keys[0], 56), OptionsDocs)}
}

type optionError struct{ msg string }

func (e *optionError) Error() string        { return e.msg }
func (e *optionError) Is(target error) bool { return target == ErrNetworkSettings }

// removeCreated removes a network this same call just created (by the id
// Docker answered with), best effort and never forced, when the check of what
// was created fails: so recovery from a daemon-wide default-network-opts is "fix
// daemon.json, deploy again". Nothing else is ever removed this way.
func (c *Client) removeCreated(ctx context.Context, resp []byte) {
	var r struct{ Id string }
	if json.Unmarshal(resp, &r) != nil || !validNetworkID(r.Id) {
		return
	}
	_, _, _ = c.call(ctx, c.short, http.MethodDelete, "/networks/"+r.Id, nil)
}

// NetworkRemoveIf removes a network by exact name, never forced (the Engine API
// has no force for networks), after a required check of that network: it inspects
// once, hands that inspection to check and, if check returns nil, deletes by the
// id it inspected. The check and the removal therefore judge the same network,
// not two inspections of a name that could have been reused in between (Docker
// also matches an id prefix, which is why the delete goes by the full id). A
// check is required: there is no unchecked removal. A network that still has
// endpoints is ErrConflict: the Engine answers 403 "has active endpoints", mapped
// here with its message kept (still an *APIError with status 403). A missing
// network is ErrNotFound.
func (c *Client) NetworkRemoveIf(ctx context.Context, name string, check func(NetworkInfo) error) error {
	if check == nil {
		return errors.New("dockerapi: network remove needs a check")
	}
	info, err := c.NetworkInspect(ctx, name)
	if err != nil {
		return err
	}
	if err := check(info); err != nil {
		return err
	}
	if info.ID == "" || !validNetworkID(info.ID) {
		return errors.New("dockerapi: network remove: bad network id")
	}
	st, body, err := c.call(ctx, c.short, http.MethodDelete, "/networks/"+info.ID, nil)
	if err != nil {
		return err
	}
	err = statusErr("network remove", st, body, http.StatusNoContent)
	var ae *APIError
	if errors.As(err, &ae) && ae.Status == http.StatusForbidden && strings.Contains(ae.Msg, "active endpoints") {
		return &inUseError{ae}
	}
	return err
}

// inUseError is a network removal the Engine refused with 403 because endpoints
// are still connected. It matches ErrConflict and unwraps to the *APIError.
type inUseError struct{ *APIError }

func (e *inUseError) Unwrap() error        { return e.APIError }
func (e *inUseError) Is(target error) bool { return target == ErrConflict }

func validNetworkID(id string) bool { return isHex64(id) }
