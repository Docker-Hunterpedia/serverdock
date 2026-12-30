package hostfw

import (
	"context"
	"encoding/json"
	"slices"
	"strings"
)

// The states the page shows. Never "off" for what could not be read.
const (
	StateOn            = "on"
	StateOff           = "off"
	StateWaiting       = "waiting"
	StateRemoved       = "removed"
	StateNotLoaded     = "not_loaded"
	StateRestoreFailed = "restore_failed"
	StateConsoleOff    = "console_off"
	StateUnknown       = "unknown"
)

// Who reaches a listening port.
const (
	ReachOpen    = "open"
	ReachLimited = "limited"
	ReachClosed  = "closed"
)

// Port is a listening port with who reaches it.
type Port struct {
	Proto string `json:"proto" doc:"tcp or udp"`
	Port  int    `json:"port"`
	Owner string `json:"owner" doc:"ssh, serverdock, docker, wireguard or other"`
	Name  string `json:"name" doc:"the program's own word for itself: it proves nothing"`
	// OneAddress: it is bound to one address only, and is let in on every address.
	OneAddress bool   `json:"one_address,omitempty" doc:"bound to one address only, and let in on every address"`
	Reach      string `json:"reach" doc:"open, limited (SSH: these addresses only) or closed"`
	// Kept: the administrator keeps it open.
	Kept bool `json:"kept,omitempty" doc:"the administrator keeps it open"`
}

// Data is the answer of the read "firewall.read".
type Data struct {
	State   string       `json:"state"`
	On      bool         `json:"on"`
	SSH     string       `json:"ssh"`
	Address []string     `json:"addresses"`
	Keep    []string     `json:"keep"`
	Ports   []Port       `json:"ports"`
	SSHPort []int        `json:"ssh_ports"`
	Docker  []DockerPort `json:"docker"`
	// Warnings are fixed texts with cleaned names in them.
	Warnings []string `json:"warnings"`
	// Blocker is why turning on would be refused now: a reason, or "".
	Blocker string `json:"blocker,omitempty"`
	// Iface is the interface of the blocker firewall_iface.
	Iface string `json:"iface,omitempty"`
	// NeedsNft: turning on installs the package nftables first.
	NeedsNft bool `json:"needs_nft,omitempty"`
	UFW      *UFW `json:"ufw,omitempty"`
	// UFWOff: this firewall turned ufw off, and it is off still.
	UFWOff bool `json:"ufw_off,omitempty"`
}

// EmptyData has no nil list.
func EmptyData(state string) Data {
	return Data{State: state, SSH: SSHEverybody, Address: []string{}, Keep: []string{}, Ports: []Port{}, SSHPort: []int{},
		Docker: []DockerPort{}, Warnings: []string{}}
}

// Ports says who reaches each listening port under the rules of s, on or off.
func Ports(listens []Listen, s Settings, on bool) []Port {
	out := []Port{}
	for _, l := range listens {
		p := Port{Proto: l.Proto, Port: l.Port, Owner: l.Owner, Name: l.Name, OneAddress: l.OneAddress, Reach: ReachOpen, Kept: slices.Contains(s.Keep, PortName(l.Proto, l.Port))}
		if on {
			switch {
			case !s.Covered(l.Proto, l.Port):
				p.Reach = ReachClosed
			case l.Owner == OwnerSSH && s.SSH == SSHThese:
				p.Reach = ReachLimited
			}
		}
		out = append(out, p)
	}
	return out
}

func (h *Host) state(ctx context.Context, s Settings) string {
	if h.marker() {
		return StateConsoleOff
	}
	if !h.Sys.has("nft") {
		if s.On {
			return StateUnknown
		}
		return StateOff
	}
	loaded, err := h.loaded(ctx)
	switch {
	case err != nil:
		return StateUnknown
	case loaded && s.On:
		return StateOn
	case loaded:
		return StateUnknown
	case h.unitState(ctx, "is-failed", Unit) == "failed":
		return StateRestoreFailed
	case !s.On:
		return StateOff
	}
	out, err := h.Sys.Run(ctx, "systemctl", "show", "--property=ExecMainStartTimestampMonotonic", "--value", Unit)
	if err == nil && strings.TrimSpace(string(out)) == "0" {
		return StateNotLoaded
	}
	return StateRemoved
}

// Read is what root finds. It changes nothing.
func (h *Host) Read(ctx context.Context) Data {
	s, serr := h.settings()
	if serr != nil {
		s = DefaultSettings()
	}
	state := StateUnknown
	if serr == nil {
		state = h.state(ctx, s)
	}
	if _, _, waiting, err := h.pending(); err != nil {
		state = StateUnknown
	} else if waiting {
		state = StateWaiting
	}
	out := EmptyData(state)
	out.On, out.SSH, out.Address, out.Keep = state == StateOn, s.SSH, s.Addresses, s.Keep
	out.NeedsNft = !h.Sys.has("nft")

	scan, err := h.Sys.Scan(ctx)
	if err != nil {
		out.Blocker = ReasonScan
		out.Warnings = append(out.Warnings, "What listens on the server could not be read as a whole, so the list is not shown and no port is opened or closed.")
		return out
	}
	// The rules say what is open; with the firewall on, a port that opened since the last
	// sync is still closed.
	shown := s
	if !out.On {
		shown.Found = scan.Found
	}
	out.Ports = Ports(scan.Listens, shown, out.On)
	out.SSHPort = scan.Found.SSH

	ufw, uerr := h.ufwActive(ctx)
	out.UFWOff = s.UFWOff && !ufw && uerr == nil
	if ufw {
		if u, err := h.readUFW(ctx, scan); err == nil {
			out.UFW = &u
		}
		out.Warnings = append(out.Warnings, "ufw is on.")
		out.Blocker = ReasonOther
	}
	switch {
	case uerr != nil:
		out.Warnings = append(out.Warnings, "ufw could not be asked whether it is on.")
		out.Blocker = ReasonOther
	case h.firewalld(ctx):
		out.UFW = nil
		out.Warnings = append(out.Warnings, "firewalld is on. To use this firewall, turn it off on the server: sudo systemctl disable --now firewalld")
		out.Blocker = ReasonOther
	}
	if dev, err := h.trustedDefaultRoute(ctx); err != nil {
		out.Warnings = append(out.Warnings, "The server's routes could not be read.")
	} else if dev != "" {
		dev = cleanName(dev)
		if out.Blocker == "" {
			out.Blocker, out.Iface = ReasonIface, dev
		}
		if out.On {
			out.Warnings = append(out.Warnings, "The way to the internet now leaves by "+dev+", which these rules let everything in from.")
		} else {
			out.Warnings = append(out.Warnings, "The way to the internet leaves by "+dev+", which these rules would let everything in from, so the firewall cannot be turned on.")
		}
	}
	if scan.SSHBroken {
		out.Warnings = append(out.Warnings, "`sshd -T` fails, so SSH's ports are not known. Check the SSH configuration on the server.")
		if out.Blocker == "" {
			out.Blocker = ReasonSSHConfig
		}
	}
	if h.marker() {
		out.Blocker = ReasonConsoleOff
	}
	if h.unitState(ctx, "is-enabled", "nftables.service") == "enabled" {
		out.Warnings = append(out.Warnings, "nftables.service is enabled: reloading it removes these rules.")
	}
	if h.Sys.has("nft") {
		if table := h.dropChain(ctx); table != "" {
			out.Warnings = append(out.Warnings, "Another firewall rule set drops incoming traffic by default (table "+table+"): a port shown open may still be blocked.")
		}
	}
	for _, br := range h.uncovered() {
		out.Warnings = append(out.Warnings, "Containers on "+br+" are not covered: with the firewall on they cannot reach this server.")
	}
	for _, l := range scan.Listens {
		if l.Proto == "udp" && l.Owner == OwnerOther && l.Name == "" {
			out.Warnings = append(out.Warnings, "UDP port "+itoa(l.Port)+" is held by the server's kernel (a VPN or NFS, for example): the firewall closes it unless you keep it open.")
		}
	}
	if h.Sys.has("docker") {
		if b, err := h.Sys.Run(ctx, "docker", "ps", "--format", "{{.Names}}\t{{.Ports}}"); err == nil {
			out.Docker = append(out.Docker, ParseDockerPS(b)...)
		} else {
			out.Warnings = append(out.Warnings, "Docker could not be asked which ports containers publish.")
		}
	}
	return out
}

// dropChain names another table whose input chain drops by default.
func (h *Host) dropChain(ctx context.Context) string {
	b, err := h.Sys.Run(ctx, "nft", "-j", "list", "chains")
	if err != nil {
		return ""
	}
	var v struct {
		Nftables []struct {
			Chain *struct{ Family, Table, Hook, Policy string } `json:"chain"`
		} `json:"nftables"`
	}
	if json.Unmarshal(b, &v) != nil {
		return ""
	}
	for _, x := range v.Nftables {
		if c := x.Chain; c != nil && c.Hook == "input" && c.Policy == "drop" && c.Table != Table {
			return cleanName(c.Family + " " + c.Table)
		}
	}
	return ""
}

// uncovered are bridges whose containers rule 5 does not let in.
func (h *Host) uncovered() []string {
	var out []string
	entries, err := readNames(h.Sys.P("/sys/class/net"))
	if err != nil {
		return nil
	}
	for _, name := range entries {
		if trusted(name) {
			continue
		}
		if _, err := h.Sys.read("/sys/class/net/"+name+"/bridge/bridge_id", 64); err == nil && len(out) < 5 {
			out = append(out, cleanName(name))
		}
	}
	return out
}
