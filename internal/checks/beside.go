package checks

import (
	"context"
	"fmt"
	"net"
	"path"
	"slices"
	"sort"
	"strconv"
	"strings"

	"github.com/Docker-Hunterpedia/serverdock/internal/front"
)

// Installing beside another panel (plan 0056 D1 to D3): who holds ports 80 and 443, the
// guest's own port 8443, and the old apps that publish other ports.

// Beside is who holds ports 80 and 443. A container's name proves nothing: it decides which
// words are shown and, later, which reader is offered. It gives no right.
type Beside struct {
	Panel      string   `json:"panel" doc:"dokploy, coolify or docker"`
	Containers []string `json:"containers"`
}

// The panels.
const (
	PanelDokploy = "dokploy"
	PanelCoolify = "coolify"
	PanelDocker  = "docker"
)

// Who is the holder in words.
func (b *Beside) Who() string {
	switch {
	case b == nil:
		return "another program"
	case b.Panel == PanelDokploy:
		return "Dokploy"
	case b.Panel == PanelCoolify:
		return "Coolify"
	case len(b.Containers) == 1:
		return "the container " + b.Containers[0]
	}
	return "the containers " + strings.Join(b.Containers, " and ")
}

const (
	// besideMinAvailable is the memory a guest install needs available now.
	besideMinAvailable uint64 = 250 << 20
	// besideSmall is where testing copies beside an old panel get tight: a "2 GB" server
	// reports a little less than 2 GiB.
	besideSmall uint64 = 1900 << 20
)

// besideOf names the holder of the ports from the containers that publish them.
func (r *runner) besideOf(publishing []string) *Beside {
	b := &Beside{Panel: PanelDocker}
	for _, n := range publishing {
		b.Containers = append(b.Containers, clean(n, 60))
	}
	ctx, cancel := context.WithTimeout(r.ctx, r.dockerWait())
	defer cancel()
	containers, services, err := r.env.Docker.Names(ctx)
	if err != nil {
		return b
	}
	switch {
	case slices.Contains(publishing, "dokploy-traefik") && slices.Contains(services, "dokploy"):
		b.Panel = PanelDokploy
	case slices.Contains(publishing, "coolify-proxy") && slices.Contains(containers, "coolify"):
		b.Panel = PanelCoolify
	}
	return b
}

// guest says that this run is about a guest: asked for, or written in DATA/front.
func (r *runner) guest() bool {
	if r.env.Beside {
		return true
	}
	if r.front == nil {
		b, err := r.env.fs().ReadFileNoFollow(path.Join(r.dataDir(), front.Name), front.Limit)
		m, _ := front.Parse(b)
		g := err == nil && m == front.Guest
		r.front = &g
	}
	return *r.front
}

// isDockerProxy is Docker's own holder of a published port.
func isDockerProxy(h holder) bool {
	name := h.comm
	if h.exe != "" {
		name = path.Base(strings.TrimSuffix(h.exe, " (deleted)"))
	}
	return name == "docker-proxy" || name == "dockerd"
}

func holderText(port int, h holder) string {
	name := clean(h.comm, 40)
	if name == "" {
		name = "a program"
	}
	return fmt.Sprintf("port %d is held by %s (process %d)", port, name, h.pid)
}

func (r *runner) mainPIDOf(owners map[int][]holder, ports ...int) int {
	for _, p := range ports {
		if len(owners[p]) > 0 {
			return r.serviceMainPID()
		}
	}
	return 0
}

// panelPort is where a guest's panel listens: 8443, or what --https-listen in server.env
// says (a flag wins over DATA/front).
func (r *runner) panelPort() int {
	b, err := r.env.fs().ReadFile(serverEnvPath, 64<<10)
	if err == nil {
		if v := FlagValues(b, "https-listen"); len(v) > 0 {
			if _, p, err := net.SplitHostPort(v[len(v)-1]); err == nil {
				if n, err := strconv.Atoi(p); err == nil && n > 0 && n <= 65535 {
					return n
				}
			}
		}
	}
	return front.GuestPanelPort
}

// checkPanelPort is a guest's own port. Before the install it must be free; after it,
// ServerDock must be the one that listens.
func (r *runner) checkPanelPort() []Result {
	if !r.guest() {
		return nil
	}
	port := r.panelPort()
	res := Result{ID: IDPanelPort, Title: "Port " + strconv.Itoa(port)}
	owners, unseen, err := r.portOwners(port)
	if err != nil {
		res.State, res.Detail = Unknown, "Could not read which programs listen (/proc/net/tcp)."
		return []Result{res}
	}
	mainPID := r.mainPIDOf(owners, port)
	var others []string
	ours := false
	for _, h := range owners[port] {
		if r.isServerDock(h, mainPID) {
			ours = true
		} else {
			others = append(others, holderText(port, h))
		}
	}
	if r.env.Docker != nil && !r.dockerNonDefault() {
		ctx, cancel := context.WithTimeout(r.ctx, r.dockerWait())
		ps, perr := r.env.Docker.PublishedPorts(ctx)
		cancel()
		if perr == nil {
			for _, p := range ps {
				if p.HostPort == port && (p.Proto == "" || p.Proto == "tcp") {
					others = append(others, fmt.Sprintf("the container %s publishes port %d", clean(p.Container, 60), port))
				}
			}
		}
	}
	switch {
	case len(others) > 0:
		res.State = Refuse
		res.Detail = strings.Join(others, "; ") + "."
		res.Fix = "The panel beside another panel needs port " + strconv.Itoa(port) + ". Stop that program or container, or move it."
	case unseen[port]:
		res.State, res.Detail = Unknown, "Something listens on port "+strconv.Itoa(port)+", but this user cannot see which program. Run as root."
	case ours:
		res.State, res.Detail = Ok, "ServerDock's panel listens here."
	case r.env.Mode == ModeDoctor:
		res.State = Refuse
		res.Detail = "ServerDock's panel does not listen on port " + strconv.Itoa(port) + "."
		res.Fix = "Check: sudo serverdock status"
	default:
		res.State, res.Detail = Ok, "Free for the panel."
	}
	return []Result{res}
}

// checkNeighbours lists, for a guest, the containers that publish other ports: a signed-in
// browser sends them the panel's cookie when they are opened at the same address.
func (r *runner) checkNeighbours() []Result {
	if !r.guest() {
		return nil
	}
	res := Result{ID: IDNeighbours, Title: titleOf(IDNeighbours)}
	const notSeen = " Routes of the old proxy without a host name and Swarm services published through the routing mesh are not looked at."
	if r.env.Docker == nil || r.dockerNonDefault() {
		res.State, res.Detail = Unknown, "Docker could not be asked."
		return []Result{res}
	}
	ctx, cancel := context.WithTimeout(r.ctx, r.dockerWait())
	defer cancel()
	ps, err := r.env.Docker.PublishedPorts(ctx)
	if err != nil {
		res.State, res.Detail = Unknown, "Docker could not be asked which containers publish ports."
		return []Result{res}
	}
	var list []string
	for _, p := range ps {
		if p.Ours || p.HostPort == 0 || p.HostPort == 80 || p.HostPort == 443 || (p.Proto != "" && p.Proto != "tcp") {
			continue
		}
		if ip := net.ParseIP(p.HostIP); ip != nil && ip.IsLoopback() {
			continue
		}
		if line := fmt.Sprintf("%s (port %d)", clean(p.Container, 60), p.HostPort); !slices.Contains(list, line) {
			list = append(list, line)
		}
	}
	sort.Strings(list)
	if len(list) == 0 {
		res.State, res.Detail = Ok, "No other container publishes a port."+notSeen
		return []Result{res}
	}
	if len(list) > 10 {
		list = append(list[:10], fmt.Sprintf("and %d more", len(list)-10))
	}
	res.State = Warn
	res.Detail = strings.Join(list, ", ") + "." + notSeen
	res.Fix = "Do not open these at this server's address while you are signed in to ServerDock. Use their domain names, or open the panel through the SSH tunnel."
	return []Result{res}
}

// guestFirewall is the firewall line of a guest: only 8443 is ServerDock's, and the SSH
// tunnel works without it.
func guestFirewall(res Result, ufw string) Result {
	if ufwAllows(ufw, front.GuestPanelPort) {
		res.State, res.Detail = Ok, "ufw is active and allows port 8443."
		return res
	}
	res.State = Warn
	res.Detail = "ufw is active and does not allow port 8443. The SSH tunnel to the panel works all the same."
	res.Fix = "To open the panel at this server's address: ufw allow 8443/tcp."
	return res
}
