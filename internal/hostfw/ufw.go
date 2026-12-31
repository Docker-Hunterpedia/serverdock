package hostfw

import (
	"context"
	"errors"
	"io/fs"
	"net/netip"
	"unicode"

	"github.com/Docker-Hunterpedia/serverdock/internal/checks"
	"os"
	"path"
	"slices"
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
	// Blocked names what cannot be read exactly: ufw is not turned off then.
	Blocked []string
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
			r.Blocked = append(r.Blocked, "more rules than ServerDock reads")
			break
		}
		lost := func() { r.Lost = append(r.Lost, ufwLine(line)) }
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
		if len(args) > 1 && ufwRepeats(args) {
			// A port of the sender's side, for one: read as the port it opens, it would
			// count as open to everybody.
			lost()
			r.Blocked = append(r.Blocked, ufwLine(line))
			continue
		}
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

// ufwRepeats: a keyword twice, or a port before "to", which is the sender's port.
func ufwRepeats(args []string) bool {
	seen := map[string]bool{}
	for i := 0; i < len(args); i++ {
		switch k := args[i]; k {
		case "from", "to", "port", "proto":
			if seen[k] || k == "port" && !seen["to"] {
				return true
			}
			seen[k] = true
			i++
		}
	}
	return false
}

// ufwLine is a line as it is shown: whole, unless it is very long.
func ufwLine(s string) string {
	s = strings.Map(func(r rune) rune {
		if r == '\t' {
			return ' '
		}
		if !unicode.IsPrint(r) {
			return -1
		}
		return r
	}, checks.CleanLine(s))
	if len(s) > 200 {
		s = strings.ToValidUTF8(s[:200], "") + " …"
	}
	return s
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
	// Blocked names what cannot be carried over exactly: ufw is not turned off then.
	Blocked []string `json:"blocked"`
	// Docker: ufw guards Docker's published ports, so it is not replaced from here.
	Docker bool `json:"docker"`
}

var errUFW = errors.New("ufw's rules could not be read")

var ufwFiles = []string{"/etc/ufw/before.rules", "/etc/ufw/before6.rules", "/etc/ufw/after.rules", "/etc/ufw/after6.rules"}

const (
	ufwTemplates = "/usr/share/ufw/iptables/"
	maxNamed     = 20
)

var ufwHooks = []string{"/etc/ufw/before.init", "/etc/ufw/after.init"}

type ufwOwn struct {
	docker  bool
	blocked []string
	// all is what was read, for the digest.
	all string
}

// readUFWFiles compares ufw's rule files with the copies its package ships. `ufw show added`
// does not show what somebody wrote into them, and `ufw disable` loses it.
func (h *Host) readUFWFiles() (ufwOwn, error) {
	var out ufwOwn
	lines := func(b []byte) []string {
		var l []string
		for _, x := range strings.Split(string(b), "\n") {
			if x = strings.TrimSpace(x); x != "" && !strings.HasPrefix(x, "#") {
				l = append(l, x)
			}
		}
		return l
	}
	name := func(s string) {
		if len(out.blocked) < maxNamed {
			out.blocked = append(out.blocked, s)
		}
	}
	for _, f := range ufwFiles {
		b, err := h.Sys.read(f, maxFile+1)
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil || len(b) > maxFile {
			return out, errUFW
		}
		out.all += "\x00" + f + "\x00" + string(b)
		file := path.Base(f)
		have := lines(b)
		for _, l := range have {
			out.docker = out.docker || strings.Contains(l, "DOCKER-USER")
		}
		t, err := h.Sys.read(ufwTemplates+file, maxFile)
		if err != nil {
			name(file + ": ufw's own copy to compare with is missing")
			continue
		}
		want := lines(t)
		left := map[string]int{}
		for _, l := range want {
			left[l]++
		}
		added := 0
		for _, l := range have {
			if left[l] > 0 {
				left[l]--
				continue
			}
			added++
			name(file + ": " + ufwLine(l))
		}
		removed := 0
		for _, l := range want {
			if left[l] > 0 {
				left[l]--
				removed++
				name(file + ", removed: " + ufwLine(l))
			}
		}
		if added == 0 && removed == 0 && !slices.Equal(have, want) {
			name(file + ": the lines are in another order")
		}
	}
	for _, f := range ufwHooks {
		info, err := os.Stat(h.Sys.P(f))
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			return out, errUFW
		}
		if info.Mode().Perm()&0o111 != 0 {
			b, err := h.Sys.read(f, maxFile)
			if err != nil {
				return out, errUFW
			}
			out.all += "\x00" + f + "\x00" + string(b)
			name(path.Base(f) + " runs its own commands")
		}
	}
	out.all += "\x00" + strings.Join(out.blocked, "\x00")
	return out, nil
}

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
	files, err := h.readUFWFiles()
	if err != nil {
		return UFW{}, errUFW
	}
	rules := ParseUFWAdded(added)
	u := UFW{Seen: Digest([]byte(string(added) + "\x00" + def + "\x00" + files.all)), Keep: []string{}, Addresses: []string{}, Closing: []string{},
		Ports: []UFWPort{}, Lost: rules.Lost, Docker: files.docker || rules.Route,
		Blocked: append(append([]string{}, files.blocked...), rules.Blocked...)}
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
		return ReasonScan
	}
	u, err := h.readUFW(ctx, scan)
	switch {
	case err != nil || u.Docker:
		return ReasonUFWDocker
	case u.Seen != in.UFWSeen || len(u.Lost) != in.UFWLost:
		return ReasonUFWChanged
	case len(u.Blocked) > 0:
		return ReasonUFWUnread
	}
	for _, p := range u.Wider(in.Rule, scan.Found.SSH) {
		if !slices.Contains(in.UFWWider, p) {
			return ReasonUFWChanged
		}
	}
	return ""
}

// dropUFW turns ufw off after a kept change that replaces it. The caller holds the lock.
//
// `ufw disable` leaves the FORWARD policy at ACCEPT, also where Docker had set DROP, and a
// restart of Docker does not bring DROP back (measured, plan 0050 D9). So which policies were
// DROP is written down first, they are set again whatever `ufw disable` answered, and success
// is said only once they were read back. What is written down is settled by the next run too.
func (h *Host) dropUFW(ctx context.Context, s Settings) string {
	if !s.ReplaceUFW {
		return ""
	}
	// The request's limit must not leave the server half way.
	ctx = context.WithoutCancel(ctx)
	active, err := h.ufwActive(ctx)
	if err == nil && active {
		drop := slices.Clone(s.ForwardDrop)
		for _, prog := range forwardProgs {
			policy, perr := h.forwardPolicy(ctx, prog)
			if perr != nil {
				// What cannot be read cannot be put back.
				h.say("ufw was not turned off: the FORWARD policy could not be read")
				return ReasonUFWStillOn
			}
			if policy == "DROP" && !slices.Contains(drop, prog) {
				drop = append(drop, prog)
			}
		}
		s.ForwardDrop = drop
		if err := h.writeJSON(Dir, SettingsFile, s); err != nil {
			h.say("ufw was not turned off: %v", err)
			return ReasonUFWStillOn
		}
		if _, err := h.Sys.Run(ctx, "ufw", "disable"); err != nil {
			h.say("ufw disable failed")
		}
		if h.hook("ufw-disabled") != nil {
			return ReasonCommand
		}
		active, err = h.ufwActive(ctx)
	}
	restored := h.restoreForward(ctx, s.ForwardDrop)
	if err == nil && !active && !s.UFWOff {
		s.UFWOff = true
		if werr := h.writeJSON(Dir, SettingsFile, s); werr != nil {
			h.say("the settings could not be written: %v", werr)
		}
	}
	switch {
	case err != nil || active:
		return ReasonUFWStillOn
	case !restored:
		return ReasonUFWForward
	}
	// Once: ufw that somebody turns on later is theirs.
	s.ReplaceUFW, s.ForwardDrop = false, nil
	if err := h.writeJSON(Dir, SettingsFile, s); err != nil {
		h.say("the settings could not be written: %v", err)
	}
	return ""
}

// ufwTurnedOff says that s turned ufw off, or asked for it and a person did it by hand as
// advised, and that ufw is installed and known to be off.
func (h *Host) ufwTurnedOff(ctx context.Context, s Settings) bool {
	if !(s.UFWOff || s.ReplaceUFW) || !h.Sys.has("ufw") {
		return false
	}
	active, err := h.ufwActive(ctx)
	return err == nil && !active
}

// UFWOff says that this firewall turned ufw off and it is off still.
func (h *Host) UFWOff(ctx context.Context) bool {
	s, err := h.settings()
	return err == nil && h.ufwTurnedOff(ctx, s)
}

var forwardProgs = []string{"iptables", "ip6tables"}

func (h *Host) forwardPolicy(ctx context.Context, prog string) (string, error) {
	out, err := h.Sys.Run(ctx, prog, "-S", "FORWARD")
	if err != nil {
		return "", err
	}
	first, _, _ := strings.Cut(string(out), "\n")
	policy, ok := strings.CutPrefix(strings.TrimSpace(first), "-P FORWARD ")
	if !ok {
		return "", errUFW
	}
	return policy, nil
}

// restoreForward sets DROP where it was, and says whether it could be read back.
func (h *Host) restoreForward(ctx context.Context, drop []string) bool {
	ok := true
	for _, prog := range forwardProgs {
		if !slices.Contains(drop, prog) {
			continue
		}
		_, _ = h.Sys.Run(ctx, prog, "-P", "FORWARD", "DROP")
		if policy, err := h.forwardPolicy(ctx, prog); err != nil || policy != "DROP" {
			h.say("The FORWARD policy could not be set again. Run: sudo %s -P FORWARD DROP", prog)
			ok = false
		}
	}
	return ok
}

// settleForward finishes what an interrupted `ufw disable` left: the next run of anything
// that holds the lock does it. s is changed and saved when it is done.
func (h *Host) settleForward(ctx context.Context, s *Settings) {
	if len(s.ForwardDrop) == 0 {
		return
	}
	ctx = context.WithoutCancel(ctx)
	if !h.restoreForward(ctx, s.ForwardDrop) {
		return
	}
	if active, err := h.ufwActive(ctx); err != nil || active {
		return // ufw is still to be turned off: Keep again does it
	}
	s.ReplaceUFW, s.ForwardDrop, s.UFWOff = false, nil, true
	if err := h.writeJSON(Dir, SettingsFile, *s); err != nil {
		h.say("the settings could not be written: %v", err)
	}
}
