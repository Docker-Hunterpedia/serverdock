package checks

// The conditions for outgoing IPv6 on the app network (plan 0043, E). Each reads the host's
// own files; what cannot be read counts as a refusal. The texts are shown to the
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
)

// IPv6FS is the part of FS these checks read with. A missing file is fs.ErrNotExist.
type IPv6FS interface {
	ReadFile(name string, limit int) ([]byte, error)
	ReadDir(name string) ([]string, error)
}

const (
	ipv6FileLimit = 1 << 20
	daemonJSON    = "/etc/docker/daemon.json"
	bridgeNF6     = "/proc/sys/net/bridge/bridge-nf-call-ip6tables"
)

// dockerUnitDirs are where systemd looks for units, the first one winning.
var dockerUnitDirs = [...]string{"/etc/systemd/system", "/run/systemd/system", "/usr/local/lib/systemd/system", "/usr/lib/systemd/system", "/lib/systemd/system"}

// IPv6Host says whether a network with IPv6 may be made on this server: nil, or the reason.
// engine is the Docker Engine's version.
func IPv6Host(fsys IPv6FS, engine string) error {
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
// files show it. BridgeFilter6 is checked on its own, once a network exists.
func IPv6Firewall(fsys IPv6FS, engine string) error {
	major, _, _ := strings.Cut(engine, ".")
	if n, err := strconv.Atoi(major); err != nil || n < 27 {
		return errors.New("Docker Engine 27 or later is needed")
	}
	args, err := dockerdArgs(fsys)
	if err != nil {
		return err
	}
	config := daemonJSON
	for i, a := range args {
		name, value, ok := strings.Cut(a, "=")
		if !ok && i+1 < len(args) {
			value = args[i+1]
		}
		switch {
		case (name == "--iptables" || name == "--ip6tables") && value == "false":
			return fmt.Errorf("Docker's systemd unit turns %s off", strings.TrimPrefix(name, "--"))
		case name == "--firewall-backend" && value == "nftables":
			return errors.New("Docker's systemd unit chooses the nftables firewall")
		case name == "--config-file" && path.IsAbs(value):
			config = value
		}
	}
	b, err := fsys.ReadFile(config, ipv6FileLimit)
	if errors.Is(err, fs.ErrNotExist) || (err == nil && strings.TrimSpace(string(b)) == "") {
		return nil
	}
	if err != nil {
		return errors.New("Docker's daemon.json cannot be read")
	}
	var d map[string]any
	if json.Unmarshal(b, &d) != nil {
		return errors.New("Docker's daemon.json cannot be read")
	}
	for _, k := range [...]string{"iptables", "ip6tables"} {
		if v, ok := d[k]; ok && v != true {
			return fmt.Errorf("Docker's daemon.json turns %s off", k)
		}
	}
	if d["firewall-backend"] == "nftables" {
		return errors.New("Docker's daemon.json chooses the nftables firewall")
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
// from the unit's Environment= and EnvironmentFile=.
func dockerdArgs(fsys IPv6FS) ([]string, error) {
	unreadable := errors.New("Docker's systemd unit cannot be read")
	var files []string
	for _, dir := range dockerUnitDirs {
		if _, err := fsys.ReadFile(dir+"/docker.service", ipv6FileLimit); err == nil {
			files = []string{dir + "/docker.service"}
			break
		} else if !errors.Is(err, fs.ErrNotExist) {
			return nil, unreadable
		}
	}
	if files == nil {
		return nil, unreadable
	}
	dropIns := map[string]string{} // by file name: an earlier directory wins
	for _, dir := range dockerUnitDirs {
		names, err := fsys.ReadDir(dir + "/docker.service.d")
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			return nil, unreadable
		}
		for _, n := range names {
			if _, seen := dropIns[n]; !seen && strings.HasSuffix(n, ".conf") {
				dropIns[n] = dir + "/docker.service.d/" + n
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
	env, envFiles := map[string]string{}, []string(nil)
	for _, f := range files {
		b, err := fsys.ReadFile(f, ipv6FileLimit)
		if err != nil {
			return nil, unreadable
		}
		for _, line := range strings.Split(strings.ReplaceAll(string(b), "\\\n", " "), "\n") {
			key, value, ok := strings.Cut(strings.TrimSpace(line), "=")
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
		return nil, unreadable
	}
	for _, f := range envFiles {
		name, optional := strings.CutPrefix(f, "-")
		b, err := fsys.ReadFile(name, ipv6FileLimit)
		if errors.Is(err, fs.ErrNotExist) && optional {
			continue
		}
		if err != nil {
			return nil, unreadable
		}
		for _, line := range strings.Split(strings.ReplaceAll(string(b), "\\\n", " "), "\n") {
			line = strings.TrimSpace(line)
			k, v, ok := strings.Cut(line, "=")
			if ok && !strings.HasPrefix(line, "#") && !strings.HasPrefix(line, ";") {
				env[k] = strings.Trim(v, `"'`)
			}
		}
	}
	var args []string
	for _, w := range unitWords(execStart) {
		switch {
		case strings.HasPrefix(w, "${") && strings.HasSuffix(w, "}"):
			args = append(args, env[w[2:len(w)-1]])
		case strings.HasPrefix(w, "$"): // systemd splits $VAR into words
			args = append(args, strings.Fields(env[w[1:]])...)
		case strings.Contains(w, "${"):
			return nil, unreadable
		default:
			args = append(args, w)
		}
	}
	return args, nil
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
