package checks

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"path"
	"slices"
	"sort"
	"strconv"
	"strings"
	"syscall"
)

const modeSocket = fs.ModeSocket

func isNotExist(err error) bool {
	return errors.Is(err, fs.ErrNotExist) || errors.Is(err, syscall.ENOENT)
}

// holder is the process that owns a listening socket.
type holder struct {
	pid  int
	comm string
	exe  string
}

// isServerDock says whether a process is ServerDock: its executable is the installed
// DATA/bin/serverdock (also when that file was replaced since: "(deleted)"), or it is the
// service's main process. Its name proves nothing: any program can call itself serverdock.
func (r *runner) isServerDock(h holder, mainPID int) bool {
	if mainPID > 0 && h.pid == mainPID {
		return true
	}
	exe := strings.TrimSuffix(h.exe, " (deleted)")
	if exe == "" {
		return false
	}
	want := path.Join(r.dataDir(), "bin", "serverdock")
	if exe == want {
		return true
	}
	real, err := r.env.fs().EvalSymlinks(want)
	return err == nil && real == exe
}

// serviceMainPID is the unit's main process, 0 when it cannot be told.
func (r *runner) serviceMainPID() int {
	if r.env.Run == nil {
		return 0
	}
	show, err := r.loadShow()
	if err != nil {
		return 0
	}
	return atoi(show["MainPID"])
}

// portOwners finds who listens on the given ports: the listening sockets come from
// /proc/net/tcp and tcp6, their owners from the sockets in /proc/<pid>/fd. A port whose
// owner could not be found is in unseen.
func (r *runner) portOwners(ports ...int) (owners map[int][]holder, unseen map[int]bool, err error) {
	fsys := r.env.fs()
	want := map[int]bool{}
	for _, p := range ports {
		want[p] = true
	}
	inodePort := map[uint64]int{}
	read := 0
	for _, f := range []string{"/proc/net/tcp", "/proc/net/tcp6"} {
		b, rerr := fsys.ReadFile(f, maxProcNet)
		if rerr != nil {
			continue
		}
		read++
		for _, l := range ParseProcNetTCP(b) {
			if want[l.Port] {
				inodePort[l.Inode] = l.Port
			}
		}
	}
	if read == 0 {
		return nil, nil, errors.New("could not read /proc/net/tcp")
	}
	owners = map[int][]holder{}
	unseen = map[int]bool{}
	found := map[uint64]bool{}
	if len(inodePort) > 0 {
		pids, _ := fsys.ReadDir("/proc")
		fds := 0
	scan:
		for _, p := range pids {
			pid, perr := strconv.Atoi(p)
			if perr != nil || pid <= 0 || strconv.Itoa(pid) != p {
				continue
			}
			names, derr := fsys.ReadDir("/proc/" + p + "/fd")
			if derr != nil {
				continue
			}
			for _, n := range names {
				if fds++; fds > maxFD {
					break scan
				}
				target, lerr := fsys.Readlink("/proc/" + p + "/fd/" + n)
				if lerr != nil || !strings.HasPrefix(target, "socket:[") || !strings.HasSuffix(target, "]") {
					continue
				}
				ino, perr := strconv.ParseUint(target[len("socket:["):len(target)-1], 10, 64)
				if perr != nil {
					continue
				}
				port, ok := inodePort[ino]
				if !ok || found[ino] {
					continue
				}
				found[ino] = true
				h := holder{pid: pid}
				if b, cerr := fsys.ReadFile("/proc/"+p+"/comm", 256); cerr == nil {
					h.comm = strings.TrimSpace(string(b))
				}
				if e, eerr := fsys.Readlink("/proc/" + p + "/exe"); eerr == nil {
					h.exe = e
				}
				owners[port] = append(owners[port], h)
			}
		}
	}
	for ino, port := range inodePort {
		if !found[ino] {
			unseen[port] = true
		}
	}
	return owners, unseen, nil
}

// checkPorts is D11's "Ports 80, 443" row: a listener that is not ServerDock, or a
// container that publishes either port, is refused. In `doctor` it also says when
// nothing listens.
func (r *runner) checkPorts() []Result {
	res := Result{ID: IDPorts, Title: titleOf(IDPorts)}
	owners, unseen, err := r.portOwners(80, 443)
	if err != nil {
		res.State, res.Detail = Unknown, "Could not read which programs listen on ports 80 and 443 (/proc/net/tcp)."
		return []Result{res}
	}
	mainPID := r.mainPIDOf(owners, 80, 443)
	var programs, proxies, own, nothing []string
	for _, port := range []int{80, 443} {
		hs := owners[port]
		sort.Slice(hs, func(i, j int) bool { return hs[i].pid < hs[j].pid })
		listening := len(hs) > 0 || unseen[port]
		if !listening {
			nothing = append(nothing, strconv.Itoa(port))
		}
		for _, h := range hs {
			switch {
			case r.isServerDock(h, mainPID):
				own = append(own, fmt.Sprintf("port %d is held by ServerDock (process %d)", port, h.pid))
			case isDockerProxy(h):
				proxies = append(proxies, holderText(port, h))
			default:
				programs = append(programs, holderText(port, h))
			}
		}
	}
	var hidden []string
	for _, port := range []int{80, 443} {
		if unseen[port] {
			hidden = append(hidden, strconv.Itoa(port))
		}
	}

	// Containers that publish either port. A failed look is "unknown", not "none".
	published := ""
	var containers, names []string
	if r.env.Docker != nil && !r.dockerNonDefault() {
		ctx, cancel := context.WithTimeout(r.ctx, r.dockerWait())
		ps, perr := r.env.Docker.PublishedPorts(ctx)
		cancel()
		switch {
		case perr != nil:
			published = "unknown"
		default:
			for _, p := range ps {
				if (p.HostPort == 80 || p.HostPort == 443) && (p.Proto == "" || p.Proto == "tcp") {
					line := fmt.Sprintf("the container %s publishes port %d", clean(p.Container, 60), p.HostPort)
					if !slices.Contains(containers, line) {
						containers = append(containers, line)
					}
					if !slices.Contains(names, p.Container) {
						names = append(names, p.Container)
					}
				}
			}
		}
	} else {
		published = "unknown"
	}

	// Docker's own port programs count as the containers they serve. Without one (a Swarm
	// service's routing mesh, or a Docker that could not be asked) they are just holders.
	if len(containers) == 0 {
		programs = append(programs, proxies...)
		proxies = nil
	}
	guest := r.guest()
	if len(containers) > 0 && len(programs) == 0 {
		r.beside = r.besideOf(names)
	}

	switch {
	case len(programs) > 0:
		res.State = Refuse
		res.Detail = strings.Join(append(append(programs, proxies...), containers...), "; ") + "."
		res.Fix = "Stop that program, or move it to other ports. ServerDock needs ports 80 and 443 for its panel and for HTTPS certificates."
	case len(containers) > 0 && guest:
		res.State = Ok
		res.Detail = "Guest: " + r.beside.Who() + " holds ports 80 and 443. ServerDock leaves it alone."
	case len(containers) > 0:
		res.State, res.besideExit = Refuse, r.beside != nil
		res.Detail = strings.Join(containers, "; ") + "."
		res.Fix = "Install beside " + r.beside.Who() + " (--beside): the panel is then on port 8443 and nothing of it is changed. Or stop that container, or move it to other ports."
	case len(hidden) > 0:
		res.State = Unknown
		res.Detail = "Something listens on port " + strings.Join(hidden, " and ") + ", but this user cannot see which program. Run as root."
	case published == "unknown":
		res.State = Unknown
		res.Detail = "No program was found on ports 80 and 443, but Docker could not be asked whether a container publishes them."
	case r.env.Mode == ModeDoctor && guest && len(own) == 0:
		res.State = Warn
		res.Detail = "This server runs as a guest, but nothing holds ports 80 and 443. The other panel's proxy seems to be stopped."
	case r.env.Mode == ModeDoctor && len(nothing) > 0 && !guest:
		res.State = Warn
		res.Detail = "Nothing listens on port " + strings.Join(nothing, " or ") + ". If the service is running, ServerDock's proxy is not serving."
		res.Fix = "Check: sudo serverdock status"
	case len(own) > 0:
		res.State = Ok
		res.Detail = strings.Join(own, "; ") + "."
	default:
		res.State, res.Detail = Ok, "Ports 80 and 443 are free."
	}
	return []Result{res}
}
