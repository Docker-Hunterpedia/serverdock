package hostjob

import (
	"regexp"
	"slices"
	"strings"
	"sync"
)

// The rules of D5: which unit may be started, stopped or restarted. Root asks them before it
// does anything; the read helper asks them to say which buttons a page may show. Every list
// looks at the unit's Id and at every entry of its Names, so an alias does not pass by.

// The three things that can be done to a unit.
const (
	OpStart   = "start"
	OpStop    = "stop"
	OpRestart = "restart"
)

// Unit is what systemd says of a unit.
type Unit struct {
	ID          string
	Names       []string
	Description string
	Load        string
	Active      string
	Sub         string
	FileState   string
	Fragment    string
	// Holds are the units that stop or restart with this one: RequiredBy, BoundBy, ConsistsOf,
	// RequisiteOf. Root and the read helper add the holders of the holders before they judge.
	Holds []string
}

var unitName = sync.OnceValue(func() *regexp.Regexp {
	return regexp.MustCompile(`^[A-Za-z0-9@_.:\\-]+\.(service|timer)$`)
})

// ValidUnit says name is one a request may hold: a service or a timer in the narrow
// alphabet, at most 200 bytes, that cannot be taken for an option.
func ValidUnit(name string) bool {
	return len(name) <= 200 && !strings.HasPrefix(name, "-") && unitName().MatchString(name)
}

// base is the name without .service or .timer.
func base(name string) string {
	return strings.TrimSuffix(strings.TrimSuffix(name, ".service"), ".timer")
}

// matches says b is one of list: an entry that ends in "@" or "*" is a beginning.
func matches(b string, list []string) bool {
	for _, l := range list {
		if p, star := strings.CutSuffix(l, "*"); star || strings.HasSuffix(l, "@") {
			if strings.HasPrefix(b, p) {
				return true
			}
		} else if b == l {
			return true
		}
	}
	return false
}

var (
	// Never touched at all: the firewalls (they can remove Docker's rules and ours), the bus,
	// logind, the network, people's sessions, the rescue shells and the power units.
	neverTouched = []string{
		"nftables", "netfilter-persistent", "iptables", "ip6tables", "ufw", "firewalld",
		"dbus", "dbus-broker", "systemd-logind",
		"systemd-networkd", "systemd-networkd-wait-online", "systemd-resolved", "systemd-network-generator",
		"NetworkManager", "NetworkManager-wait-online", "NetworkManager-dispatcher", "network-manager", "networking",
		"ifupdown-pre", "ifupdown-wait-online", "resolvconf", "wpa_supplicant", "dhcpcd", "connman", "ifup@", "wpa_supplicant@",
		"dhcpcd@", "netplan-*",
		"user@", "user-runtime-dir@",
		"debug-shell", "rescue", "emergency",
		"systemd-poweroff", "systemd-reboot", "systemd-halt", "systemd-kexec", "systemd-soft-reboot", "systemd-suspend",
		"systemd-hibernate", "systemd-hybrid-sleep", "systemd-suspend-then-hibernate",
	}
	// What the person reaches the server through, and what runs the apps: never stopped.
	lifelines  = []string{"docker", "containerd", "ssh", "sshd", "ssh@", "sshd@", "tailscaled", "wg-quick@", "openvpn*", "zerotier-one"}
	consoles   = []string{"getty@", "serial-getty@", "container-getty@", "console-getty"}
	sshUnits   = []string{"ssh", "sshd", "ssh@", "sshd@"}
	aptUnits   = []string{"apt-daily", "apt-daily-upgrade", "unattended-upgrades"}
	alwaysRun  = []string{"fail2ban.service", "unattended-upgrades.service", "cron.service", "systemd-timesyncd.service"}
	protection = []string{"fail2ban", "unattended-upgrades", "rsyslog"}
	// Other ways a person reaches a server: a code is asked for them too.
	ways    = []string{"cloudflared*", "netbird*", "strongswan*"}
	dockerd = []string{"docker", "containerd", "serverdock"}
)

// MaxHolders bounds the walk over the units that need a unit. A unit with more is judged as
// one that must not be touched.
const MaxHolders = 200

var anyUnit = sync.OnceValue(func() *regexp.Regexp {
	return regexp.MustCompile(`^[A-Za-z0-9@_.:\\-]+\.(service|timer|socket|target|mount|automount|swap|path|slice|scope|device)$`)
})

// UnitLike says name is a unit of any kind that can be asked about.
func UnitLike(name string) bool {
	return len(name) <= maxName && !strings.HasPrefix(name, "-") && anyUnit().MatchString(name)
}

func (u Unit) names() []string {
	return append([]string{u.ID}, u.Names...)
}

func anyName(names, list []string) bool {
	return slices.ContainsFunc(names, func(n string) bool { return matches(base(n), list) })
}

// Important says a job on a unit of these names asks for a code (D4): what runs the apps and
// the panel, what the person signs in through, and what protects the server.
func Important(names ...string) bool {
	return anyName(names, lifelines) || anyName(names, dockerd) || anyName(names, protection) || anyName(names, aptUnits) || anyName(names, ways)
}

// CutsOff says restarting a unit of this name cuts off what runs, as restarting the server does.
func CutsOff(name string) bool { return matches(base(name), dockerd) }

// Needs says a job of op on u asks for a code: the unit's own names, and for a restart or a
// stop the names of everything that needs it.
func Needs(op string, u Unit, asked ...string) bool {
	names := append(u.names(), asked...)
	if op != OpStart {
		names = append(names, u.Holds...)
	}
	return Important(names...)
}

// RestartCutsOff says restarting u cuts off what runs: it is, or is needed by, what CutsOff names.
func RestartCutsOff(u Unit) bool {
	return slices.ContainsFunc(append(u.names(), u.Holds...), CutsOff)
}

// SSHUnit and AptUnit say which checks a unit needs before it is touched.
func SSHUnit(u Unit) bool { return anyName(u.names(), sshUnits) }

// AptUnit says the unit is one that runs apt.
func AptUnit(u Unit) bool { return anyName(u.names(), aptUnits) }

// Protected says why op is never done to a unit with these names, or "". ServerDock's own
// units are left alone, but for a restart of serverdock.service.
func Protected(op string, names ...string) string {
	for _, n := range names {
		b := base(n)
		if matches(b, neverTouched) || strings.HasPrefix(b, "serverdock") && !(op == OpRestart && n == UnitServerDock) {
			return ReasonProtected
		}
		if op == OpStop && (matches(b, lifelines) || matches(b, consoles) ||
			strings.HasPrefix(b, "systemd-") && b != "systemd-timesyncd") {
			return ReasonProtected
		}
	}
	return ""
}

// Judge says why op must not be done to u, which was asked for as name, or "".
func Judge(u Unit, name, op string) string {
	if !ValidUnit(name) {
		return ReasonNoUnit
	}
	if r := Protected(op, append(u.names(), name)...); r != "" {
		return r
	}
	// Loaded from a file: not masked, not missing, not made up by another unit's wish.
	if u.ID == "" || u.Load != "loaded" || u.Fragment == "" {
		return ReasonNoUnit
	}
	switch op {
	case OpStop:
		// Stopping a unit stops what needs it: nothing that is never stopped may hang on it.
		if Protected(OpStop, u.Holds...) != "" {
			return ReasonProtected
		}
		return ""
	case OpStart, OpRestart:
		if u.FileState == "enabled" || u.Active == "active" || u.Active == "failed" || u.Active == "activating" || u.Active == "reloading" {
			return ""
		}
		if slices.ContainsFunc(u.names(), func(n string) bool { return slices.Contains(alwaysRun, n) }) {
			return ""
		}
		return ReasonNotStartable
	}
	return ReasonProtected
}
