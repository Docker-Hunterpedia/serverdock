package checks

import (
	"net/netip"
	"path"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
)

// ShieldDock host checks (plan 0015 D10, step P1-1). The service runs them without root:
// they read files only, never run a program, and say "unknown" whenever a file they need
// cannot be read. `doctor`, which runs as root, adds what needs root (`sshd -T`, the
// firewall) and writes it to the host status file (hoststatus.go).

// Tri is a yes, no or not-known answer.
type Tri string

// The answers.
const (
	TriOn      Tri = "on"
	TriOff     Tri = "off"
	TriUnknown Tri = "unknown"
)

// Host paths the service-side checks read.
const (
	SSHDConfigPath      = "/etc/ssh/sshd_config"
	UpdatesNotifierPath = "/var/lib/update-notifier/updates-available"
	AutoUpgradesPath    = "/etc/apt/apt.conf.d/20auto-upgrades"
)

const (
	maxSSHDFile   = 256 << 10
	maxSSHDFiles  = 64
	maxSSHDDepth  = 8
	maxUpdateFile = 16 << 10
)

// SSHPassword is what the sshd configuration says about password sign-in.
type SSHPassword struct {
	State  Tri
	Reason string // why it is unknown, or which setting decided; never a path the admin did not write
}

type sshdParse struct {
	fs       FS
	files    int
	vals     map[string]string // first value wins, global context only
	inMatch  bool
	matchHit bool
	bad      string // why the answer is unknown ("" when every file was read)
}

// The settings that decide whether a password works.
var sshdKeys = map[string]bool{
	"passwordauthentication":          true,
	"kbdinteractiveauthentication":    true,
	"challengeresponseauthentication": true, // the old name of the one above
	"usepam":                          true,
	"authenticationmethods":           true,
}

// SSHPasswordFromConfig reads sshd_config and the files it includes, the way sshd does:
// the first value of a setting wins, and an Include is read where it stands. It answers
// "unknown", never "off", when a file cannot be read (for example cloud-init's 0600
// drop-in), when a Match block sets one of the deciding settings, or when a value is not
// one it knows.
func SSHPasswordFromConfig(fsys FS) SSHPassword {
	p := &sshdParse{fs: fsys, vals: map[string]string{}}
	b, err := fsys.ReadFile(SSHDConfigPath, maxSSHDFile)
	if err != nil {
		if isNotExist(err) {
			return SSHPassword{State: TriUnknown, Reason: "No sshd configuration was found."}
		}
		return SSHPassword{State: TriUnknown, Reason: "The sshd configuration could not be read."}
	}
	p.files = 1
	p.parse(b, 0)
	if p.bad != "" {
		return SSHPassword{State: TriUnknown, Reason: p.bad}
	}
	if p.matchHit {
		return SSHPassword{State: TriUnknown, Reason: "A Match block changes how people sign in, so it depends on who connects from where."}
	}
	return p.decide()
}

func (p *sshdParse) decide() SSHPassword {
	yesNo := func(k, def string) (string, bool) {
		v, ok := p.vals[k]
		if !ok {
			return def, true
		}
		v = strings.ToLower(v)
		return v, v == "yes" || v == "no"
	}
	if am, ok := p.vals["authenticationmethods"]; ok && strings.ToLower(am) != "any" {
		return SSHPassword{State: TriUnknown, Reason: "AuthenticationMethods is set, which ServerDock does not read yet."}
	}
	pw, ok1 := yesNo("passwordauthentication", "yes")
	kbdKey := "kbdinteractiveauthentication"
	if _, set := p.vals[kbdKey]; !set {
		kbdKey = "challengeresponseauthentication"
	}
	kbd, ok2 := yesNo(kbdKey, "yes")
	pam, ok3 := yesNo("usepam", "no")
	if !ok1 || !ok2 || !ok3 {
		return SSHPassword{State: TriUnknown, Reason: "A setting has a value ServerDock does not know."}
	}
	switch {
	case pw == "yes":
		return SSHPassword{State: TriOn, Reason: "PasswordAuthentication is yes (or not set, and yes is sshd's default)."}
	case kbd == "yes" && pam == "yes":
		return SSHPassword{State: TriOn, Reason: "KbdInteractiveAuthentication and UsePAM are yes, so PAM can ask for a password."}
	}
	return SSHPassword{State: TriOff, Reason: "PasswordAuthentication is no, and PAM cannot ask for a password."}
}

// sshdLine splits a line into its keyword (lower case) and its arguments. sshd accepts
// "Key value" and "Key=value".
func sshdLine(line string) (key string, args []string) {
	line = strings.TrimSpace(line)
	if line == "" || line[0] == '#' {
		return "", nil
	}
	i := strings.IndexAny(line, " \t=")
	if i < 0 {
		return strings.ToLower(line), nil
	}
	key = strings.ToLower(line[:i])
	rest := strings.TrimLeft(line[i:], " \t")
	rest = strings.TrimPrefix(rest, "=")
	for _, f := range strings.Fields(rest) {
		args = append(args, strings.Trim(f, `"`))
	}
	return key, args
}

func (p *sshdParse) parse(b []byte, depth int) {
	for _, line := range strings.Split(string(b), "\n") {
		if p.bad != "" {
			return
		}
		key, args := sshdLine(line)
		switch {
		case key == "":
			continue
		case key == "match":
			p.inMatch = true
			continue
		case key == "include":
			for _, a := range args {
				p.include(a, depth)
			}
			continue
		}
		if !sshdKeys[key] {
			continue
		}
		if p.inMatch {
			p.matchHit = true
			continue
		}
		if _, seen := p.vals[key]; !seen && len(args) > 0 {
			p.vals[key] = strings.Join(args, " ")
		}
	}
}

// include reads the files an Include pattern names, in lexical order. A relative
// pattern is relative to /etc/ssh. Only the last part of the pattern may hold a
// wildcard (that is the form distributions use).
func (p *sshdParse) include(pattern string, depth int) {
	if depth >= maxSSHDDepth {
		p.bad = "The sshd configuration includes files too deeply."
		return
	}
	if !strings.HasPrefix(pattern, "/") {
		pattern = "/etc/ssh/" + pattern
	}
	pattern = path.Clean(pattern)
	dir, base := path.Split(pattern)
	if strings.ContainsAny(dir, "*?[") {
		p.bad = "The sshd configuration includes files with a pattern ServerDock does not read."
		return
	}
	var names []string
	if strings.ContainsAny(base, "*?[") {
		ents, err := p.fs.ReadDir(dir)
		if err != nil {
			if isNotExist(err) {
				return
			}
			p.bad = "A directory the sshd configuration includes could not be read."
			return
		}
		for _, e := range ents {
			if ok, err := path.Match(base, e); err == nil && ok {
				names = append(names, path.Join(dir, e))
			}
		}
		sort.Strings(names)
	} else {
		names = []string{pattern}
	}
	for _, n := range names {
		if p.files >= maxSSHDFiles {
			p.bad = "The sshd configuration includes too many files."
			return
		}
		p.files++
		b, err := p.fs.ReadFile(n, maxSSHDFile)
		if err != nil {
			if isNotExist(err) {
				continue
			}
			p.bad = "A file the sshd configuration includes could not be read (it may be readable by root only, like cloud-init's). sudo serverdock doctor reads it."
			return
		}
		// A Match block does not reach past the file that opened it into the next one:
		// sshd ends it at the file's end. Inside a Match, an included file stays in it.
		was := p.inMatch
		p.parse(b, depth+1)
		p.inMatch = was
	}
}

// SSHDTOutput reads `sshd -T` (lower-case "key value" lines) into the same answer.
func SSHDTOutput(out []byte) SSHPassword {
	p := &sshdParse{vals: map[string]string{}}
	for _, line := range strings.Split(string(out), "\n") {
		f := strings.Fields(line)
		if len(f) < 2 {
			continue
		}
		k := strings.ToLower(f[0])
		if sshdKeys[k] {
			if _, seen := p.vals[k]; !seen {
				p.vals[k] = strings.Join(f[1:], " ")
			}
		}
	}
	if _, ok := p.vals["passwordauthentication"]; !ok {
		return SSHPassword{State: TriUnknown, Reason: "sshd -T did not print PasswordAuthentication."}
	}
	return p.decide()
}

// Updates is what Ubuntu's update-notifier and the unattended-upgrades setting say.
type Updates struct {
	Known     bool // the notifier file was read and understood
	Pending   int
	Security  int
	Automatic Tri // unattended upgrades on, off or unknown
}

// The patterns are compiled on first use, never at package load (TestNoPackageLevelWorkInNewPackages).
var updatePatterns = sync.OnceValue(func() [3]*regexp.Regexp {
	return [3]*regexp.Regexp{
		regexp.MustCompile(`(?m)^\s*(\d+) (?:updates?|packages?) can be (?:applied|updated|installed) immediately`),
		regexp.MustCompile(`(?m)^\s*(\d+) (?:of these )?(?:updates?|packages?) (?:is a|are|is)? ?(?:standard )?security updates?`),
		regexp.MustCompile(`(?m)^\s*APT::Periodic::Unattended-Upgrade\s+"(\d+)"\s*;`),
	}
})

// UpdatesFromFiles reads the notifier file and 20auto-upgrades. A file that is missing
// or not understood gives "not known", never zero.
func UpdatesFromFiles(fsys FS) Updates {
	u := Updates{Automatic: TriUnknown}
	pats := updatePatterns()
	reUpdates, reSecurity, reAutoUp := pats[0], pats[1], pats[2]
	if b, err := fsys.ReadFile(AutoUpgradesPath, maxUpdateFile); err == nil {
		if m := reAutoUp.FindSubmatch(b); m != nil {
			if string(m[1]) == "0" {
				u.Automatic = TriOff
			} else {
				u.Automatic = TriOn
			}
		}
	}
	b, err := fsys.ReadFile(UpdatesNotifierPath, maxUpdateFile)
	if err != nil {
		return u
	}
	m := reUpdates.FindSubmatch(b)
	if m == nil {
		return u
	}
	n, err := strconv.Atoi(string(m[1]))
	if err != nil {
		return u
	}
	u.Known, u.Pending = true, n
	if s := reSecurity.FindSubmatch(b); s != nil {
		u.Security, _ = strconv.Atoi(string(s[1]))
	}
	return u
}

// ParseProcNetAddr reads the local address column of /proc/net/tcp(6): the address is
// hex in the kernel's byte order, 32 bits at a time.
func ParseProcNetAddr(hexAddr string) (netip.Addr, bool) {
	var raw []byte
	switch len(hexAddr) {
	case 8, 32:
	default:
		return netip.Addr{}, false
	}
	for i := 0; i < len(hexAddr); i += 8 {
		w, err := strconv.ParseUint(hexAddr[i:i+8], 16, 32)
		if err != nil {
			return netip.Addr{}, false
		}
		// Each 32-bit word is stored little-endian on the hosts ServerDock supports
		// (amd64 and arm64).
		raw = append(raw, byte(w), byte(w>>8), byte(w>>16), byte(w>>24))
	}
	a, ok := netip.AddrFromSlice(raw)
	if !ok {
		return netip.Addr{}, false
	}
	return a.Unmap(), true
}

// PublicListeners reads /proc/net/tcp and tcp6 and returns the listening ports that are
// not bound to loopback only, one entry per port, sorted. ok is false when neither file
// could be read.
func PublicListeners(fsys FS) (out []int, ok bool) {
	seen := map[int]bool{}
	for _, f := range []string{"/proc/net/tcp", "/proc/net/tcp6"} {
		b, err := fsys.ReadFile(f, maxProcNet)
		if err != nil {
			continue
		}
		ok = true
		for _, line := range strings.Split(string(b), "\n") {
			fl := strings.Fields(line)
			if len(fl) < 4 || !strings.HasSuffix(fl[0], ":") || fl[3] != "0A" {
				continue
			}
			ah, ph, cut := cutLast(fl[1], ':')
			if !cut || len(ph) != 4 {
				continue
			}
			port, err := strconv.ParseUint(ph, 16, 16)
			if err != nil || port == 0 {
				continue
			}
			a, good := ParseProcNetAddr(ah)
			if !good || a.IsLoopback() {
				continue
			}
			seen[int(port)] = true
		}
	}
	for p := range seen {
		out = append(out, p)
	}
	sort.Ints(out)
	return out, ok
}
