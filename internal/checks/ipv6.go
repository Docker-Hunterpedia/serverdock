package checks

// The conditions for outgoing IPv6 on the app network (plan 0043, E). Each reads the host's
// own files, and what Docker says about itself; what cannot be read or is not plain counts as
// a refusal.
//
// The running dockerd's command line is not read: the server's and the agent's units run them
// as their own user with ProtectProc=invisible, so /proc/<dockerd> does not exist for them.
// So the unit and daemon.json are judged, and the firewall backend comes from GET /info. They
// say what the running dockerd does only if none changed since it started: that is compared
// with its pid file, and a change at or after that time refuses. The texts are shown to the
// administrator and are kept under 200 bytes.

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"path"
	"slices"
	"strconv"
	"strings"
	"time"
)

// IPv6FS is the part of FS these checks read with. A missing file is fs.ErrNotExist.
type IPv6FS interface {
	ReadFile(name string, limit int) ([]byte, error)
	ReadDir(name string) ([]string, error)
	// Changed is the file's or directory's change time (ctime).
	Changed(name string) (time.Time, error)
}

const (
	ipv6FileLimit = 1 << 20
	daemonJSON    = "/etc/docker/daemon.json"
	bridgeNF6     = "/proc/sys/net/bridge/bridge-nf-call-ip6tables"
	// dockerPID is written by dockerd when it starts.
	dockerPID = "/run/docker.pid"
)

// dockerUnitDirs are where systemd looks for units, the first one winning.
var dockerUnitDirs = [...]string{"/etc/systemd/system", "/run/systemd/system", "/usr/local/lib/systemd/system", "/usr/lib/systemd/system", "/lib/systemd/system"}

// Engine is what Docker says about itself.
type Engine struct {
	Version string // the Engine's version
	API     string // the daemon's newest API version
	// Firewall is the firewall backend GET /info names, from API 1.49.
	Firewall string
}

// IPv6Host says whether a network with IPv6 may be made on this server: nil, or the reason.
func IPv6Host(fsys IPv6FS, engine Engine) error {
	b, err := fsys.ReadFile("/proc/net/ipv6_route", ipv6FileLimit)
	ifaces := ipv6DefaultInterfaces(string(b))
	if errors.Is(err, fs.ErrNotExist) || (err == nil && len(ifaces) == 0) {
		return errors.New("this server has no IPv6 default route")
	}
	if err != nil {
		return errors.New("this server's IPv6 routes cannot be read")
	}
	if err := IPv6Firewall(fsys, engine); err != nil {
		return err
	}
	// Docker turns IPv6 forwarding on; with accept_ra=1 the kernel then ignores router
	// advertisements and the server can lose its own IPv6.
	forwarding, err := sysctlValue(fsys, "/proc/sys/net/ipv6/conf/all/forwarding")
	if err != nil {
		return errors.New("IPv6 forwarding cannot be read")
	}
	for _, i := range ifaces {
		ra, err := sysctlValue(fsys, "/proc/sys/net/ipv6/conf/"+i+"/accept_ra")
		if err != nil {
			return fmt.Errorf("accept_ra of %s cannot be read", i)
		}
		if ra == "1" && forwarding == "0" {
			return fmt.Errorf("Docker would turn IPv6 forwarding on and %s could lose its own IPv6: set net.ipv6.conf.%s.accept_ra=2 first", i, i)
		}
	}
	return nil
}

// IPv6Firewall says whether Docker filters IPv6 between containers, as far as the server's
// files and Docker show it. BridgeFilter6 is checked on its own, once a network exists.
func IPv6Firewall(fsys IPv6FS, engine Engine) error {
	major, _, _ := strings.Cut(engine.Version, ".")
	if n, err := strconv.Atoi(major); err != nil || n < 27 {
		return errors.New("Docker Engine 27 or later is needed")
	}
	if apiMajor, apiMinor, ok := strings.Cut(engine.API, "."); !ok {
		return errors.New("Docker's API version cannot be read")
	} else if minor, err := strconv.Atoi(apiMinor); err != nil || apiMajor != "1" || minor >= 49 || engine.Firewall != "" {
		if !strings.HasPrefix(engine.Firewall, "iptables") {
			return errors.New("Docker does not say that it uses the iptables firewall")
		}
	}
	args, env, judged, err := dockerdArgs(fsys)
	if err != nil {
		return err
	}
	if v, ok := env["DOCKER_FIREWALL_BACKEND"]; ok && v != "" && v != "iptables" {
		return errors.New("DOCKER_FIREWALL_BACKEND chooses a firewall other than iptables, such as nftables")
	}
	if off := argsFilterOff(args); off != "" {
		return fmt.Errorf("Docker's systemd unit turns %s off: change it, then restart the server", off)
	}
	config := configFile(args)
	if !path.IsAbs(config) {
		return errors.New("Docker's systemd unit names a configuration file that cannot be found")
	}
	for i, a := range args {
		name, value, ok := strings.Cut(a, "=")
		next := ""
		if !ok && i+1 < len(args) {
			next = args[i+1]
		}
		switch name {
		case "--firewall-backend":
			if value+next != "iptables" {
				return errors.New("Docker's systemd unit chooses a firewall other than iptables, such as nftables")
			}
		}
	}
	b, err := fsys.ReadFile(config, ipv6FileLimit)
	if errors.Is(err, fs.ErrNotExist) {
		return unchangedSinceStart(fsys, append(judged, path.Dir(config)))
	}
	judged = append(judged, config)
	if err == nil && strings.TrimSpace(string(b)) == "" {
		return unchangedSinceStart(fsys, judged)
	}
	if err != nil {
		return errors.New("Docker's daemon.json cannot be read")
	}
	var d map[string]any
	if json.Unmarshal(b, &d) != nil {
		return errors.New("Docker's daemon.json cannot be read")
	}
	if off := daemonFilterOff(d); off != "" {
		return fmt.Errorf("Docker's daemon.json turns %s off (after changing it, restart Docker)", off)
	}
	for k, v := range d {
		switch key := strings.ToLower(k); {
		case key == "firewall-backend" && v != "iptables" && v != "":
			return errors.New("Docker's daemon.json chooses a firewall other than iptables, such as nftables")
		}
	}
	return unchangedSinceStart(fsys, judged)
}

// FilterOff says whether Docker's filter may be turned off by the unit (with its drop-ins and
// environment files) or by daemon.json: it is off, or what is there cannot be judged. No unit
// file, no daemon.json and an empty one say nothing. A configuration file the unit names
// counts for the unit.
func FilterOff(fsys IPv6FS) (unit, daemon bool) {
	config := daemonJSON
	args, _, _, err := dockerdArgs(fsys)
	switch {
	case err == nil:
		unit = argsFilterOff(args) != ""
		config = configFile(args)
	case unitExists(fsys):
		unit = true
	}
	if !path.IsAbs(config) {
		return true, false
	}
	bad := false
	switch b, err := fsys.ReadFile(config, ipv6FileLimit); {
	case errors.Is(err, fs.ErrNotExist):
	case err != nil:
		bad = true
	case strings.TrimSpace(string(b)) != "":
		var d map[string]any
		bad = json.Unmarshal(b, &d) != nil || daemonFilterOff(d) != ""
	}
	if config != daemonJSON {
		return unit || bad, false
	}
	return unit, bad
}

// bridgeNF4 makes the traffic on one bridge pass the firewall.
const bridgeNF4 = "/proc/sys/net/bridge/bridge-nf-call-iptables"

// IPv4Filtering says whether Docker filters between containers, as far as the server's
// files show it (plan 0053). off: why it certainly does not, so nothing may be promised.
// unknown: why it could not be checked. Both "": nothing speaks against it. Rules flushed
// while Docker runs are not seen: reading them needs root.
func IPv4Filtering(fsys IPv6FS) (off, unknown string) {
	args, env, judged, err := dockerdArgs(fsys)
	config := daemonJSON
	if err != nil {
		unknown = "Docker's systemd unit could not be read"
		if !unitExists(fsys) {
			unknown = "Docker has no systemd unit here"
		}
	} else {
		for i, a := range args {
			name, value, ok := strings.Cut(a, "=")
			if name != "--iptables" {
				continue
			}
			on, perr := strconv.ParseBool(value)
			if ok && (perr != nil || !on) || !ok && i+1 < len(args) && args[i+1] != "" && !strings.HasPrefix(args[i+1], "-") {
				return "Docker's systemd unit turns iptables off", ""
			}
		}
		config = configFile(args)
		_ = env
	}
	if !path.IsAbs(config) {
		return "", "Docker's configuration file cannot be found"
	}
	b, rerr := fsys.ReadFile(config, ipv6FileLimit)
	switch {
	case errors.Is(rerr, fs.ErrNotExist):
		judged = append(judged, path.Dir(config))
	case rerr != nil:
		return "", "Docker's daemon.json cannot be read"
	default:
		judged = append(judged, config)
		if strings.TrimSpace(string(b)) == "" {
			break
		}
		var d map[string]any
		if json.Unmarshal(b, &d) != nil {
			return "", "Docker's daemon.json cannot be read"
		}
		for k, v := range d {
			if strings.EqualFold(k, "iptables") && v != true {
				return "Docker's daemon.json turns iptables off", ""
			}
		}
	}
	switch v, nerr := sysctlValue(fsys, bridgeNF4); {
	case nerr != nil:
		if unknown == "" {
			unknown = "net.bridge.bridge-nf-call-iptables cannot be read"
		}
	case v != "1":
		return "net.bridge.bridge-nf-call-iptables is 0, so traffic on a bridge passes no rule", ""
	}
	if unknown == "" && unchangedSinceStart(fsys, judged) != nil {
		unknown = "Docker's settings may have changed since it started (restart Docker)"
	}
	return "", unknown
}

// unitExists says whether there is a docker.service, readable or not.
func unitExists(fsys IPv6FS) bool {
	return slices.ContainsFunc(dockerUnitDirs[:], func(dir string) bool {
		_, err := fsys.ReadFile(dir+"/docker.service", ipv6FileLimit)
		return !errors.Is(err, fs.ErrNotExist)
	})
}

// argsFilterOff is the filter switch dockerd's command line turns off, or "". Each is a
// switch: alone it is on, and takes no word after it.
func argsFilterOff(args []string) string {
	for i, a := range args {
		name, value, ok := strings.Cut(a, "=")
		if name != "--iptables" && name != "--ip6tables" {
			continue
		}
		on, err := strconv.ParseBool(value)
		if ok && (err != nil || !on) || !ok && i+1 < len(args) && args[i+1] != "" && !strings.HasPrefix(args[i+1], "-") {
			return strings.TrimPrefix(name, "--")
		}
	}
	return ""
}

// configFile is the configuration file dockerd's command line names.
func configFile(args []string) string {
	config := daemonJSON
	for i, a := range args {
		name, value, ok := strings.Cut(a, "=")
		if name != "--config-file" {
			continue
		}
		if !ok && i+1 < len(args) {
			value = args[i+1]
		}
		config = value
	}
	return config
}

// daemonFilterOff is the filter key of daemon.json that is not true, or "".
func daemonFilterOff(d map[string]any) string {
	for k, v := range d {
		if key := strings.ToLower(k); (key == "iptables" || key == "ip6tables") && v != true {
			return key
		}
	}
	return ""
}

// unchangedSinceStart refuses when one of the files or directories changed at or after the
// time Docker wrote its pid file. One that does not exist has nothing to say.
func unchangedSinceStart(fsys IPv6FS, names []string) error {
	_, err := fsys.ReadFile(dockerPID, 64)
	var started time.Time
	if err == nil {
		started, err = fsys.Changed(dockerPID)
	}
	if err != nil {
		return errors.New("when Docker started cannot be read from /run/docker.pid: restart Docker, then ServerDock")
	}
	for _, name := range names {
		changed, err := fsys.Changed(name)
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil || !changed.Before(started) {
			return errors.New("Docker's settings changed after Docker started: restart Docker, then ServerDock")
		}
	}
	return nil
}

// BridgeFilter6 says whether the kernel passes bridged IPv6 traffic through the firewall.
func BridgeFilter6(fsys IPv6FS) error {
	if v, err := sysctlValue(fsys, bridgeNF6); err != nil || v != "1" {
		return errors.New("the kernel setting bridge-nf-call-ip6tables is not 1, so apps could reach each other over IPv6")
	}
	return nil
}

func sysctlValue(fsys IPv6FS, name string) (string, error) {
	b, err := fsys.ReadFile(name, 64)
	return strings.TrimSpace(string(b)), err
}

// ipv6DefaultInterfaces reads /proc/net/ipv6_route and returns the interfaces of the default
// routes that are up and do not reject.
func ipv6DefaultInterfaces(routes string) []string {
	var out []string
	for _, line := range strings.Split(routes, "\n") {
		f := strings.Fields(line)
		if len(f) != 10 || f[0] != strings.Repeat("0", 32) || f[1] != "00" || f[9] == "lo" {
			continue
		}
		flags, err := strconv.ParseUint(f[8], 16, 64)
		const up, reject = 0x1, 0x200
		if err != nil || flags&up == 0 || flags&reject != 0 || strings.ContainsAny(f[9], "/.\\") && !isVLAN(f[9]) {
			continue
		}
		if !slices.Contains(out, f[9]) {
			out = append(out, f[9])
		}
	}
	return out
}

// isVLAN reports an interface name such as eth0.100, which is safe in a /proc/sys path.
func isVLAN(name string) bool {
	return !strings.ContainsAny(name, "/\\") && !strings.HasPrefix(name, ".") && !strings.Contains(name, "..")
}

// dockerdArgs is the command line docker.service starts dockerd with, its variables filled in
// from the unit's Environment= and EnvironmentFile=, those variables, and the files and
// directories all this came from. A unit that starts anything but dockerd itself, or says it in
// a way not read here, is refused.
func dockerdArgs(fsys IPv6FS) (args []string, env map[string]string, judged []string, err error) {
	unreadable := errors.New("Docker's systemd unit cannot be read")
	var files []string
	for _, dir := range dockerUnitDirs {
		if _, err := fsys.ReadFile(dir+"/docker.service", ipv6FileLimit); err == nil {
			files = []string{dir + "/docker.service"}
			break
		} else if !errors.Is(err, fs.ErrNotExist) {
			return nil, nil, nil, unreadable
		}
	}
	if files == nil {
		return nil, nil, nil, unreadable
	}
	dropIns := map[string]string{} // by file name: an earlier directory wins
	// docker.service.d, then service.d, which applies to all services: a file name in the first
	// hides the same one in the second.
	for _, kind := range [...]string{"/docker.service.d", "/service.d"} {
		for _, dir := range dockerUnitDirs {
			names, err := fsys.ReadDir(dir + kind)
			if errors.Is(err, fs.ErrNotExist) {
				continue
			}
			if err != nil {
				return nil, nil, nil, unreadable
			}
			judged = append(judged, dir+kind) // its change time tells of a removed drop-in
			for _, n := range names {
				if _, seen := dropIns[n]; !seen && strings.HasSuffix(n, ".conf") {
					dropIns[n] = dir + kind + "/" + n
				}
			}
		}
	}
	names := make([]string, 0, len(dropIns))
	for n := range dropIns {
		names = append(names, n)
	}
	slices.Sort(names)
	for _, n := range names {
		files = append(files, dropIns[n])
	}

	var execStart string
	envFiles := []string(nil)
	env = map[string]string{}
	judged = append(judged, files...)
	for _, f := range files {
		b, err := fsys.ReadFile(f, ipv6FileLimit)
		if err != nil {
			return nil, nil, nil, unreadable
		}
		for _, line := range unitLines(string(b)) {
			key, value, ok := strings.Cut(line, "=")
			if !ok {
				continue
			}
			value = strings.TrimSpace(value)
			switch strings.TrimSpace(key) {
			case "ExecStart":
				execStart = value // an empty one clears it; dockerd has one
			case "Environment":
				if value == "" {
					clear(env)
				}
				for _, kv := range unitWords(value) {
					k, v, _ := strings.Cut(kv, "=")
					env[k] = v
				}
			case "EnvironmentFile":
				if value == "" {
					envFiles = nil
				} else {
					envFiles = append(envFiles, value)
				}
			}
		}
	}
	if execStart == "" {
		return nil, nil, nil, unreadable
	}
	for _, f := range envFiles {
		name, optional := strings.CutPrefix(f, "-")
		// A pattern, a specifier or quotes name files that are not looked up here.
		if !path.IsAbs(name) || strings.ContainsAny(name, "*?[%\\\"'") {
			return nil, nil, nil, unreadable
		}
		b, err := fsys.ReadFile(name, ipv6FileLimit)
		if errors.Is(err, fs.ErrNotExist) && optional {
			judged = append(judged, path.Dir(name)) // it may have been removed
			continue
		}
		if err != nil {
			return nil, nil, nil, unreadable
		}
		judged = append(judged, name)
		for _, line := range strings.Split(string(b), "\n") {
			line = strings.TrimSpace(line)
			// How systemd joins continued lines here depends on comments: not guessed.
			if strings.HasSuffix(line, `\`) {
				return nil, nil, nil, unreadable
			}
			k, v, ok := strings.Cut(line, "=")
			if ok && !strings.HasPrefix(line, "#") && !strings.HasPrefix(line, ";") {
				env[strings.TrimSpace(k)] = strings.Trim(strings.TrimSpace(v), `"'`)
			}
		}
	}
	for _, w := range unitWords(execStart) {
		switch {
		case strings.HasPrefix(w, "${") && strings.HasSuffix(w, "}"):
			args = append(args, env[w[2:len(w)-1]])
		case strings.HasPrefix(w, "$"): // systemd splits $VAR into words
			args = append(args, strings.Fields(env[w[1:]])...)
		case strings.Contains(w, "${"):
			return nil, nil, nil, unreadable
		default:
			args = append(args, w)
		}
	}
	if len(args) == 0 || path.Base(strings.TrimLeft(args[0], "-@:+!")) != "dockerd" {
		return nil, nil, nil, errors.New("Docker's systemd unit does not start dockerd itself")
	}
	if slices.ContainsFunc(args, func(a string) bool { return strings.ContainsAny(a, `%\`) }) {
		return nil, nil, nil, unreadable
	}
	return args, env, judged, nil
}

// unitLines are a unit file's lines with the continued ones joined. As systemd reads them, a
// comment line is skipped, also inside a continued line, and continues nothing.
func unitLines(s string) []string {
	var out []string
	line := ""
	for _, l := range strings.Split(s, "\n") {
		// Only a backslash that ends the line continues it, not one before a space.
		l = strings.TrimLeft(strings.TrimSuffix(l, "\r"), " \t")
		if strings.HasPrefix(l, "#") || strings.HasPrefix(l, ";") {
			continue
		}
		if head, more := strings.CutSuffix(l, `\`); more {
			line += head + " "
			continue
		}
		out = append(out, strings.TrimSpace(line+l))
		line = ""
	}
	return append(out, strings.TrimSpace(line))
}

// unitWords splits a unit file value at spaces, keeping quoted parts together.
func unitWords(s string) []string {
	var out []string
	var b strings.Builder
	var quote rune
	in := false
	for _, r := range s {
		switch {
		case quote != 0 && r == quote:
			quote = 0
		case quote == 0 && (r == '"' || r == '\''):
			quote, in = r, true
		case quote == 0 && (r == ' ' || r == '\t'):
			if in {
				out = append(out, b.String())
				b.Reset()
				in = false
			}
		default:
			b.WriteRune(r)
			in = true
		}
	}
	if in {
		out = append(out, b.String())
	}
	return out
}
