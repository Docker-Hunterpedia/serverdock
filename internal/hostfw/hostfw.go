// Package hostfw is the server's firewall (plan 0050, ShieldDock): one nftables table,
// `inet serverdock`, the files root keeps of it, and the root operations that change it
// with a way back. Nothing here starts a goroutine or a timer.
package hostfw

import (
	"errors"
	"net/netip"
	"slices"
	"strconv"
	"strings"
)

// The places.
const (
	Dir        = "/var/lib/serverdock-host/firewall"
	PendingDir = Dir + "/pending"
	ActiveFile = "active.json"
	// NextSettingsFile holds the settings of rules that are being put in place, so that a
	// kill between the two files can be put right (Recover).
	NextSettingsFile = "next-settings.json"
	SettingsFile     = "settings.json"
	ChangeFile       = "change.json"

	LockPath = "/run/serverdock-firewall.lock"
	// OffMarker says the firewall was turned off at the console. No job removes it.
	OffMarker = "/etc/serverdock/firewall.off"

	Table = "serverdock"

	Unit      = "serverdock-firewall.service"
	OpenUnit  = "serverdock-firewall-open.service"
	UndoUnit  = "serverdock-firewall-undo"
	UndoTimer = UndoUnit + ".timer"

	// Format is the version of the rules and files. A newer generator takes effect only
	// through a change with a way back.
	Format = 1

	// Wait is how long a change waits for Keep.
	WaitSeconds = 60

	MaxAddresses = 16
	MaxKeep      = 32
	maxFile      = 256 << 10
)

// Who may use SSH.
const (
	SSHEverybody = "everybody"
	SSHThese     = "these"
)

// Why root refused or failed: the reasons of the helper's protocol.
const (
	ReasonConsoleOff = "firewall_console_off"
	ReasonOther      = "firewall_other"
	ReasonPending    = "firewall_pending"
	ReasonIface      = "firewall_iface"
	ReasonGone       = "firewall_gone"
	ReasonNft        = "firewall_nft"
	ReasonSSHConfig  = "ssh_config"
	ReasonForeign    = "foreign_file"
	ReasonBadValue   = "bad_value"
	ReasonCommand    = "command_failed"
	ReasonBusy       = "busy"
	ReasonUFWChanged = "firewall_ufw_changed"
	ReasonUFWDocker  = "firewall_ufw_docker"
	// ReasonScan: what listens could not be read as a whole, so nothing was changed.
	ReasonScan = "firewall_scan"
	// ReasonUFWUnread: ufw has something that cannot be carried over, so it stays on.
	ReasonUFWUnread = "firewall_ufw_unread"
	// ReasonUFWStillOn: the change is kept and `ufw disable` did not succeed.
	ReasonUFWStillOn = "firewall_ufw_still_on"
	// ReasonUFWForward: ufw is off and the FORWARD policy could not be put back to DROP.
	ReasonUFWForward = "firewall_ufw_forward"
)

// Found are the ports root found by itself. Nothing in it comes from the panel.
type Found struct {
	SSH       []int    `json:"ssh"`
	Own       []string `json:"own"`
	Proxy     []string `json:"proxy"`
	WireGuard []int    `json:"wireguard"`
}

// Settings are settings.json.
type Settings struct {
	Format    int      `json:"format"`
	On        bool     `json:"on"`
	SSH       string   `json:"ssh"`
	Addresses []string `json:"addresses"`
	Keep      []string `json:"keep"`
	Found     Found    `json:"found"`
	ChangeID  string   `json:"change_id,omitempty"`
	// ReplaceUFW: `ufw disable` runs after this change is kept (D9).
	ReplaceUFW bool `json:"replace_ufw,omitempty"`
	// ForwardDrop: the programs whose FORWARD policy was DROP when ufw was turned off, and
	// is put back. Written before `ufw disable`, dropped once it was read back.
	ForwardDrop []string `json:"forward_drop,omitempty"`
	// UFWOff: this firewall turned ufw off, which whoever turns it off again is told.
	UFWOff bool `json:"ufw_off,omitempty"`
	// Rules is the SHA-256 of the active.json these settings belong to.
	Rules string `json:"rules_sha256,omitempty"`
}

// DefaultSettings is a server without a firewall.
func DefaultSettings() Settings {
	return Settings{Format: Format, SSH: SSHEverybody, Addresses: []string{}, Keep: []string{},
		Found: Found{SSH: []int{}, Own: []string{}, Proxy: []string{}, WireGuard: []int{}}}
}

// Change is pending/change.json: a change that waits for Keep.
type Change struct {
	Format   int    `json:"format"`
	ID       string `json:"id"`
	BootID   string `json:"boot_id"`
	LoadNS   int64  `json:"load_ns"`
	Deadline int64  `json:"deadline_ns"`
	Session  string `json:"session"`
}

// ParsePort reads "tcp/25".
func ParsePort(s string) (proto string, port int, ok bool) {
	proto, n, found := strings.Cut(s, "/")
	if !found || proto != "tcp" && proto != "udp" || n == "" || n[0] == '0' || len(n) > 5 {
		return "", 0, false
	}
	for _, c := range n {
		if c < '0' || c > '9' {
			return "", 0, false
		}
	}
	port, err := strconv.Atoi(n)
	if err != nil || port < 1 || port > 65535 {
		return "", 0, false
	}
	return proto, port, true
}

// PortName is "tcp/25".
func PortName(proto string, port int) string { return proto + "/" + strconv.Itoa(port) }

// ParseAddress takes one address or network that is not everybody.
func ParseAddress(s string) (netip.Prefix, error) {
	bad := errors.New("not an address or a network such as 203.0.113.7 or 203.0.113.0/24")
	if len(s) > 49 || strings.Contains(s, "%") {
		return netip.Prefix{}, bad
	}
	var p netip.Prefix
	if strings.Contains(s, "/") {
		var err error
		if p, err = netip.ParsePrefix(s); err != nil {
			return netip.Prefix{}, bad
		}
	} else {
		a, err := netip.ParseAddr(s)
		if err != nil {
			return netip.Prefix{}, bad
		}
		p = netip.PrefixFrom(a, a.BitLen())
	}
	if p.Addr().Is4In6() {
		if p.Bits() < 96 {
			return netip.Prefix{}, bad
		}
		p = netip.PrefixFrom(p.Addr().Unmap(), p.Bits()-96)
	}
	if p.Bits() == 0 {
		return netip.Prefix{}, errors.New("/0 is everybody: choose Everybody instead")
	}
	return p.Masked(), nil
}

// AddressText is a prefix as it is saved: without the length for a single address.
func AddressText(p netip.Prefix) string {
	if p.IsSingleIP() {
		return p.Addr().String()
	}
	return p.String()
}

// Rule is what the administrator chooses, checked.
type Rule struct {
	On        bool
	SSH       string
	Addresses []string
	Keep      []string
}

// CheckRule validates and normalises a choice. It is the decision of both sides.
func CheckRule(on bool, ssh string, addresses, keep []string) (Rule, error) {
	r := Rule{On: on, SSH: ssh, Addresses: []string{}, Keep: []string{}}
	if ssh != SSHEverybody && ssh != SSHThese {
		return r, errors.New("ssh is everybody or these")
	}
	if len(addresses) > MaxAddresses {
		return r, errors.New("at most 16 addresses")
	}
	for _, a := range addresses {
		p, err := ParseAddress(a)
		if err != nil {
			return r, err
		}
		if t := AddressText(p); !slices.Contains(r.Addresses, t) {
			r.Addresses = append(r.Addresses, t)
		}
	}
	if ssh == SSHThese && len(r.Addresses) == 0 {
		return r, errors.New("give at least one address")
	}
	if len(keep) > MaxKeep {
		return r, errors.New("at most 32 ports")
	}
	for _, k := range keep {
		if _, _, ok := ParsePort(k); !ok {
			return r, errors.New("a port is tcp/N or udp/N")
		}
		if !slices.Contains(r.Keep, k) {
			r.Keep = append(r.Keep, k)
		}
	}
	return r, nil
}
