package hostfw

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"slices"
	"strconv"
	"strings"
	"unicode"

	"github.com/Docker-Hunterpedia/serverdock/internal/checks"
)

// Whose a listening port is.
const (
	OwnerSSH        = "ssh"
	OwnerServerDock = "serverdock"
	OwnerDocker     = "docker"
	OwnerWireGuard  = "wireguard"
	OwnerOther      = "other"
)

// Listen is a port something listens on, not only for the server itself.
type Listen struct {
	Proto string `json:"proto"`
	Port  int    `json:"port"`
	Owner string `json:"owner"`
	// Name is a program's own word for itself: shown as text, it proves nothing.
	Name string `json:"name"`
	// OneAddress: it is bound to one address only, and is let in on every address.
	OneAddress bool `json:"one_address,omitempty"`
}

// Scan is what listens.
type Scan struct {
	Found   Found
	Listens []Listen
	// SSHBroken: `sshd -T` fails, so the SSH ports are not known.
	SSHBroken bool
	// ServerDock: its main process was seen listening. Without it nothing may be closed.
	ServerDock bool
}

const sshdPath = "/usr/sbin/sshd"

// maxFD bounds the descriptors a scan reads; a test lowers it.
var maxFD = 200000

var proxyPaths = []string{"/usr/bin/docker-proxy", "/usr/libexec/docker/docker-proxy", "/usr/sbin/docker-proxy"}

func cleanName(s string) string {
	s = checks.CleanLine(s)
	s = strings.Map(func(r rune) rune {
		if !unicode.IsPrint(r) {
			return -1
		}
		return r
	}, s)
	if len(s) > 64 {
		s = strings.ToValidUTF8(s[:64], "")
	}
	return s
}

type proc struct {
	pid  int
	comm string
	exe  string
}

// errShort: what listens could not be read as a whole. A scan that fails closes nothing.
var errShort = errors.New("what listens could not be read as a whole")

// owners finds the processes that hold the sockets, by /proc/<pid>/fd. The processes of
// first are read first, so that others cannot use up the bound before them.
func (s *Sys) owners(want map[uint64]bool, first []int) (map[uint64][]proc, error) {
	out := map[uint64][]proc{}
	dirs, err := os.ReadDir(s.P("/proc"))
	if err != nil {
		return nil, errShort
	}
	var pids []int
	for _, d := range dirs {
		if pid, err := strconv.Atoi(d.Name()); err == nil && pid > 0 && !slices.Contains(first, pid) {
			pids = append(pids, pid)
		}
	}
	fds := 0
	for _, pid := range append(slices.Clone(first), pids...) {
		base := "/proc/" + strconv.Itoa(pid)
		entries, err := os.ReadDir(s.P(base + "/fd"))
		if err != nil {
			continue
		}
		var p *proc
		for _, e := range entries {
			if fds++; fds > maxFD {
				return nil, errShort
			}
			target, err := os.Readlink(s.P(base + "/fd/" + e.Name()))
			if err != nil {
				continue
			}
			v, ok := strings.CutPrefix(target, "socket:[")
			if !ok {
				continue
			}
			ino, err := strconv.ParseUint(strings.TrimSuffix(v, "]"), 10, 64)
			if err != nil || !want[ino] {
				continue
			}
			if p == nil {
				comm, _ := s.read(base+"/comm", 256)
				exe, _ := os.Readlink(s.P(base + "/exe"))
				p = &proc{pid: pid, comm: strings.TrimSpace(string(comm)), exe: strings.TrimPrefix(strings.TrimSuffix(exe, " (deleted)"), s.Root)}
			}
			out[ino] = append(out[ino], *p)
		}
	}
	return out, nil
}

// mainPID is 0 when the unit has none.
func (s *Sys) mainPID(ctx context.Context, unit string) (int, error) {
	out, err := s.Run(ctx, "systemctl", "show", "--property=MainPID", "--value", unit)
	if err != nil {
		return 0, errShort
	}
	n, _ := strconv.Atoi(strings.TrimSpace(string(out)))
	return n, nil
}

// sshPorts are the ports of `sshd -T` and of ssh.socket.
func (s *Sys) sshPorts(ctx context.Context) (ports []int, installed bool, err error) {
	if _, serr := os.Stat(s.P(sshdPath)); serr != nil {
		return nil, false, nil
	}
	// Socket-started SSH may not have made this yet, and then refuses its test.
	_ = os.MkdirAll(s.P("/run/sshd"), 0o755)
	_ = os.Chmod(s.P("/run/sshd"), 0o755)
	out, err := s.Run(ctx, sshdPath, "-T")
	if err != nil {
		return nil, true, errors.New("sshd -T fails")
	}
	ports = ParseSSHD(out)
	sock, err := s.Run(ctx, "systemctl", "show", "--property=ActiveState,Listen", "ssh.socket")
	if err != nil {
		return nil, true, errShort
	}
	ports = append(ports, ParseSocketListen(sock)...)
	return ports, true, nil
}

func sortPorts(p []int) []int {
	slices.Sort(p)
	if p = slices.Compact(p); p == nil {
		return []int{}
	}
	return p
}

func sortNames(names []string) []string {
	slices.SortFunc(names, func(a, b string) int {
		ap, an, _ := ParsePort(a)
		bp, bn, _ := ParsePort(b)
		if c := strings.Compare(ap, bp); c != 0 {
			return c
		}
		return an - bn
	})
	if names = slices.Compact(names); names == nil {
		return []string{}
	}
	return names
}

// Scan finds the ports by itself: nothing about a port of SSH or ServerDock comes from the
// panel (D2). A process's name proves nothing: SSH and docker-proxy count only with a
// socket of root's and the packaged program, ServerDock only as its unit's main process.
// What cannot be read as a whole is an error, never a shorter list.
func (s *Sys) Scan(ctx context.Context) (Scan, error) {
	var socks []Socket
	read := 0
	for _, f := range []struct{ proto, file string }{{"tcp", "tcp"}, {"tcp", "tcp6"}, {"udp", "udp"}, {"udp", "udp6"}} {
		b, err := s.read("/proc/net/"+f.file, maxProc+1)
		if errors.Is(err, fs.ErrNotExist) {
			// A kernel without this family.
			continue
		}
		if err != nil || len(b) > maxProc {
			return Scan{}, errShort
		}
		read++
		socks = append(socks, ParseProcNet(f.proto, b)...)
	}
	if read == 0 {
		return Scan{}, errors.New("/proc/net could not be read")
	}
	socks = slices.DeleteFunc(socks, func(x Socket) bool { return Loopback(x.Addr) })
	want := map[uint64]bool{}
	for _, x := range socks {
		want[x.Inode] = true
	}
	mainSD, err := s.mainPID(ctx, "serverdock.service")
	if err != nil {
		return Scan{}, err
	}
	mainSSH := []int{}
	for _, u := range []string{"ssh.service", "sshd.service"} {
		p, err := s.mainPID(ctx, u)
		if err != nil {
			return Scan{}, err
		}
		if p > 0 {
			mainSSH = append(mainSSH, p)
		}
	}
	first := slices.Clone(mainSSH)
	if mainSD > 0 {
		first = append(first, mainSD)
	}
	owners, err := s.owners(want, first)
	if err != nil {
		return Scan{}, err
	}

	var out Scan
	sshSet, sshInstalled, err := s.sshPorts(ctx)
	if errors.Is(err, errShort) {
		return Scan{}, err
	}
	out.SSHBroken = err != nil
	var wg []int
	if s.has("wg") {
		b, err := s.Run(ctx, "wg", "show", "all", "listen-port")
		if err != nil {
			return Scan{}, errShort
		}
		wg = ParseWG(b)
	}
	// packaged says p runs one of paths, and that program is root's.
	packaged := func(p proc, paths ...string) bool {
		return slices.Contains(paths, p.exe) && s.rootOwned("/proc/"+strconv.Itoa(p.pid)+"/exe")
	}
	// SSH: by the unit's main process.
	for _, x := range socks {
		if x.Proto != "tcp" || x.UID != 0 {
			continue
		}
		for _, p := range owners[x.Inode] {
			if slices.Contains(mainSSH, p.pid) && packaged(p, sshdPath) {
				sshSet = append(sshSet, x.Port)
			}
		}
	}
	if len(sshSet) == 0 && (sshInstalled || !out.SSHBroken) {
		sshSet = []int{22}
	}
	ssh := sortPorts(sshSet)

	own := []string{"tcp/80", "tcp/443"}
	var proxy []string
	type key struct {
		proto string
		port  int
	}
	byPort := map[key]*Listen{}
	oneAddr := map[key]bool{}
	var order []key
	for _, x := range socks {
		k := key{x.Proto, x.Port}
		l := byPort[k]
		if l == nil {
			l = &Listen{Proto: x.Proto, Port: x.Port, Owner: OwnerOther}
			byPort[k], oneAddr[k], order = l, true, append(order, k)
		}
		if x.Addr.IsUnspecified() {
			oneAddr[k] = false
		}
		name := PortName(x.Proto, x.Port)
		for _, p := range owners[x.Inode] {
			switch {
			case mainSD > 0 && p.pid == mainSD:
				l.Owner, l.Name = OwnerServerDock, "ServerDock"
				out.ServerDock = true
				own = append(own, name)
			case x.UID == 0 && packaged(p, proxyPaths...):
				if l.Owner == OwnerOther {
					l.Owner, l.Name = OwnerDocker, cleanName(p.comm)
				}
				proxy = append(proxy, name)
			}
			if l.Name == "" {
				l.Name = cleanName(p.comm)
			}
		}
		if x.Proto == "udp" && slices.Contains(wg, x.Port) {
			l.Owner, l.Name = OwnerWireGuard, "WireGuard"
		}
	}
	for _, k := range order {
		l := byPort[k]
		l.OneAddress = oneAddr[k]
		if l.Proto == "tcp" && slices.Contains(ssh, l.Port) && l.Owner != OwnerServerDock {
			l.Owner, l.Name = OwnerSSH, "SSH"
		}
		out.Listens = append(out.Listens, *l)
	}
	slices.SortFunc(out.Listens, func(a, b Listen) int {
		if a.Port != b.Port {
			return a.Port - b.Port
		}
		return strings.Compare(a.Proto, b.Proto)
	})
	out.Found = Found{SSH: ssh, Own: sortNames(own), Proxy: sortNames(proxy), WireGuard: sortPorts(wg)}
	return out, nil
}

// Covered says the port is let in by the rules of s (by everybody, or for SSH by the
// listed addresses).
func (s Settings) Covered(proto string, port int) bool {
	name := PortName(proto, port)
	return proto == "tcp" && slices.Contains(s.Found.SSH, port) || slices.Contains(s.Found.Own, name) ||
		slices.Contains(s.Found.Proxy, name) || slices.Contains(s.Keep, name) ||
		proto == "udp" && slices.Contains(s.Found.WireGuard, port)
}
