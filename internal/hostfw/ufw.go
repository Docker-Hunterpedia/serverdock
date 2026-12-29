package hostfw

import (
	"context"
	"errors"
	"io/fs"
	"net/netip"
	"slices"
	"strconv"
	"strings"
)

// "Turn ufw off and use this firewall" (D9). ufw stays on during the trial and is disabled
// only after Keep. A rule this firewall cannot express is never taken as "everybody".

// UFWRules is what `ufw show added` holds, as far as it is read.
type UFWRules struct {
	// Everybody are the ports allowed to everybody on no particular interface.
	Everybody []string
	// From are the source addresses allowed to a port.
	From map[string][]string
	// Restricted are ports that a deny, reject or limit rule names.
	Restricted []string
	// Lost are the rules this firewall cannot express, word for word.
	Lost []string
	// Route: there are route rules, which guard forwarded traffic.
	Route bool
}

var ufwServices = map[string]string{"ssh": "22/tcp", "OpenSSH": "22/tcp", "http": "80/tcp", "https": "443/tcp"}

const maxUFWLines = 200

// ufwPorts reads "22", "22/tcp", "80,443/tcp" or a service's name. A range is not read.
func ufwPorts(spec, proto string) ([]string, bool) {
	if s, ok := ufwServices[spec]; ok {
		spec = s
	}
	list, p, found := strings.Cut(spec, "/")
	if found {
		if proto != "" && proto != p {
			return nil, false
		}
		proto = p
	}
	protos := []string{proto}
	if proto == "" {
		protos = []string{"tcp", "udp"}
	}
	var out []string
	for _, n := range strings.Split(list, ",") {
		for _, pr := range protos {
			if _, _, ok := ParsePort(pr + "/" + n); !ok {
				return nil, false
			}
			out = append(out, pr+"/"+n)
		}
	}
	return out, true
}

// ParseUFWAdded reads `ufw show added`.
func ParseUFWAdded(b []byte) UFWRules {
	r := UFWRules{From: map[string][]string{}}
	n := 0
	for _, raw := range strings.Split(string(b), "\n") {
		line := strings.TrimSpace(raw)
		rest, ok := strings.CutPrefix(line, "ufw ")
		if !ok {
			continue
		}
		if n++; n > maxUFWLines {
			r.Lost = append(r.Lost, "more rules than ServerDock reads")
			break
		}
		lost := func() { r.Lost = append(r.Lost, cleanName(line)) }
		if i := strings.Index(rest, " comment "); i >= 0 {
			rest = rest[:i]
		}
		f := strings.Fields(rest)
		if len(f) < 2 {
			lost()
			continue
		}
		if f[0] == "route" {
			r.Route = true
			lost()
			continue
		}
		verb, args := f[0], f[1:]
		if args[0] == "in" && len(args) > 1 && args[1] != "on" {
			args = args[1:]
		}
		var ports []string
		var from string
		switch {
		case len(args) == 1:
			ports, ok = ufwPorts(args[0], "")
		default:
			from, ports, ok = ufwLong(args)
		}
		if !ok || len(ports) == 0 {
			lost()
			continue
		}
		switch {
		case verb == "deny" || verb == "reject" || verb == "limit":
			r.Restricted = append(r.Restricted, ports...)
			lost()
		case verb != "allow":
			lost()
		case from != "":
			for _, p := range ports {
				r.From[p] = append(r.From[p], from)
			}
		default:
			r.Everybody = append(r.Everybody, ports...)
		}
	}
	return r
}

// ufwLong reads "from A to any port N [proto P]" (in either order of proto), and "proto P
// from A to any port N". Anything else (an interface, a destination) is not read.
func ufwLong(args []string) (from string, ports []string, ok bool) {
	var port, proto, to string
	for len(args) >= 2 {
		k, v := args[0], args[1]
		args = args[2:]
		switch k {
		case "from":
			from = v
		case "to":
			to = v
		case "port":
			port = v
		case "proto":
			proto = v
		default:
			return "", nil, false
		}
	}
	if len(args) != 0 || to != "any" || port == "" {
		return "", nil, false
	}
	ports, ok = ufwPorts(port, proto)
	if from == "any" {
		from = ""
	}
	if ok && from != "" {
		p, err := ParseAddress(from)
		if err != nil {
			return "", nil, false
		}
		from = AddressText(p)
	}
	return from, ports, ok
}

// UFWPort is what ufw lets through to a port of SSH or ServerDock.
type UFWPort struct {
	Port      string   `json:"port"`
	Everybody bool     `json:"everybody"`
	From      []string `json:"from"`
}

// UFW is what the page shows before it replaces ufw.
type UFW struct {
	// Seen is the digest of what was read; turning on is refused when it changed.
	Seen string `json:"seen"`
	// Keep are the listening ports allowed to everybody: ticked under "Keep open".
	Keep []string `json:"keep"`
	// Addresses are the sources of rules for SSH: they fill the list.
	Addresses []string `json:"addresses"`
	// Closing are allowed ports with nothing listening.
	Closing []string `json:"closing"`
	// Ports are SSH's and ServerDock's.
	Ports []UFWPort `json:"ports"`
	// Lost are the rules that will be lost.
	Lost []string `json:"lost"`
	// Docker: ufw guards Docker's published ports, so it is not replaced from here.
	Docker bool `json:"docker"`
}

var errUFW = errors.New("ufw's rules could not be read")

var ufwFiles = []string{"/etc/ufw/before.rules", "/etc/ufw/before6.rules", "/etc/ufw/after.rules", "/etc/ufw/after6.rules"}

// readUFW reads ufw's rules and judges them for the ports of scan.
func (h *Host) readUFW(ctx context.Context, scan Scan) (UFW, error) {
	added, err := h.Sys.Run(ctx, "ufw", "show", "added")
	if err != nil {
		return UFW{}, errUFW
	}
	verbose, err := h.Sys.Run(ctx, "ufw", "status", "verbose")
	if err != nil {
		return UFW{}, errUFW
	}
	def := ""
	for _, l := range strings.Split(string(verbose), "\n") {
		if strings.HasPrefix(l, "Default:") {
			def = l
		}
	}
	docker := false
	for _, f := range ufwFiles {
		b, err := h.Sys.read(f, maxFile)
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			return UFW{}, errUFW
		}
		for _, l := range strings.Split(string(b), "\n") {
			if l = strings.TrimSpace(l); !strings.HasPrefix(l, "#") && strings.Contains(l, "DOCKER-USER") {
				docker = true
			}
		}
	}
	rules := ParseUFWAdded(added)
	u := UFW{Seen: Digest([]byte(string(added) + "\x00" + def)), Keep: []string{}, Addresses: []string{}, Closing: []string{},
		Ports: []UFWPort{}, Lost: rules.Lost, Docker: docker || rules.Route}
	if u.Lost == nil {
		u.Lost = []string{}
	}
	defaultAllow := strings.Contains(def, "allow (incoming)")
	everybody := func(p string) bool {
		return !slices.Contains(rules.Restricted, p) && (defaultAllow || slices.Contains(rules.Everybody, p))
	}
	listening := map[string]string{}
	for _, l := range scan.Listens {
		listening[PortName(l.Proto, l.Port)] = l.Owner
	}
	var own []string
	for _, p := range scan.Found.SSH {
		own = append(own, PortName("tcp", p))
	}
	own = append(own, scan.Found.Own...)
	for _, p := range sortNames(own) {
		from := slices.Clone(rules.From[p])
		slices.Sort(from)
		u.Ports = append(u.Ports, UFWPort{Port: p, Everybody: everybody(p), From: append([]string{}, slices.Compact(from)...)})
	}
	for _, p := range scan.Found.SSH {
		u.Addresses = append(u.Addresses, rules.From[PortName("tcp", p)]...)
	}
	slices.Sort(u.Addresses)
	u.Addresses = slices.Compact(u.Addresses)
	// A source rule for any other port cannot be expressed.
	for p, from := range rules.From {
		_, n, _ := ParsePort(p)
		if strings.HasPrefix(p, "tcp/") && slices.Contains(scan.Found.SSH, n) {
			continue
		}
		slices.Sort(from)
		for _, a := range slices.Compact(from) {
			u.Lost = append(u.Lost, "ufw allow from "+a+" to port "+p)
		}
	}
	slices.Sort(u.Lost)
	for _, p := range sortNames(slices.Clone(rules.Everybody)) {
		switch owner, ok := listening[p]; {
		case ok && owner == OwnerOther && !slices.Contains(rules.Restricted, p):
			u.Keep = append(u.Keep, p)
		case !ok && !slices.Contains(own, p):
			u.Closing = append(u.Closing, p)
		}
	}
	return u, nil
}

// Wider names the ports of SSH and ServerDock that the rule lets more people into than ufw
// does.
func (u UFW) Wider(r Rule, ssh []int) []string {
	out := []string{}
	for _, p := range u.Ports {
		if p.Everybody {
			continue
		}
		_, n, _ := ParsePort(p.Port)
		if r.SSH == SSHThese && strings.HasPrefix(p.Port, "tcp/") && slices.Contains(ssh, n) {
			if !slices.ContainsFunc(r.Addresses, func(a string) bool { return !coveredBy(a, p.From) }) {
				continue
			}
		}
		out = append(out, p.Port)
	}
	return out
}

func coveredBy(a string, from []string) bool {
	x, err := ParseAddress(a)
	if err != nil {
		return false
	}
	return slices.ContainsFunc(from, func(f string) bool {
		y, err := netip.ParsePrefix(f)
		if err != nil {
			y, err = ParseAddress(f)
		}
		return err == nil && y.Bits() <= x.Bits() && y.Contains(x.Addr())
	})
}

// checkUFW is root's part of D9: what the person saw is what is there, and each thing that
// gets wider or is lost was accepted.
func (h *Host) checkUFW(ctx context.Context, in ApplyInput) string {
	scan, err := h.Sys.Scan(ctx)
	if err != nil {
		return ReasonCommand
	}
	u, err := h.readUFW(ctx, scan)
	switch {
	case err != nil || u.Docker:
		return ReasonUFWDocker
	case u.Seen != in.UFWSeen || len(u.Lost) != in.UFWLost:
		return ReasonUFWChanged
	}
	for _, p := range u.Wider(in.Rule, scan.Found.SSH) {
		if !slices.Contains(in.UFWWider, p) {
			return ReasonUFWChanged
		}
	}
	return ""
}

// dropUFW turns ufw off after a kept change that replaces it. `ufw disable` leaves the
// FORWARD policy at ACCEPT, also where Docker had set DROP, and a restart of Docker does not
// bring DROP back (measured, plan 0050 D9). So the policy it was before is put back.
func (h *Host) dropUFW(ctx context.Context, s Settings) string {
	if !s.ReplaceUFW {
		return ""
	}
	active, err := h.ufwActive(ctx)
	var drop []string
	if err == nil && active {
		for _, prog := range []string{"iptables", "ip6tables"} {
			var out []byte
			if out, err = h.Sys.Run(ctx, prog, "-S", "FORWARD"); err != nil {
				// What cannot be read cannot be put back.
				break
			}
			if first, _, _ := strings.Cut(string(out), "\n"); strings.TrimSpace(first) == "-P FORWARD DROP" {
				drop = append(drop, prog)
			}
		}
		if err == nil {
			if _, err = h.Sys.Run(ctx, "ufw", "disable"); err == nil {
				active, err = h.ufwActive(ctx)
			}
		}
	}
	if err != nil || active {
		h.say("ufw disable did not succeed (%s)", strconv.FormatBool(active))
		return ReasonUFWStillOn
	}
	var failed string
	for _, prog := range drop {
		if _, err := h.Sys.Run(ctx, prog, "-P", "FORWARD", "DROP"); err != nil {
			h.say("The FORWARD policy could not be set again. Run: sudo %s -P FORWARD DROP", prog)
			failed = ReasonUFWForward
		}
	}
	// Once: ufw that somebody turns on later is theirs.
	s.ReplaceUFW = false
	if rules, err := h.Sys.read(Dir+"/"+ActiveFile, maxFile); err == nil {
		_ = h.commit(rules, s)
	}
	return failed
}
