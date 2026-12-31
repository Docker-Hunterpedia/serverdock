package main

import (
	"bytes"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"net"
	"net/netip"
	"os"
	"os/user"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/agent"
	"github.com/Docker-Hunterpedia/serverdock/internal/agent/dockerapi"
	"github.com/Docker-Hunterpedia/serverdock/internal/agent/proxy"
	"github.com/Docker-Hunterpedia/serverdock/internal/agentops"
	"github.com/Docker-Hunterpedia/serverdock/internal/backup/stream"
	"github.com/Docker-Hunterpedia/serverdock/internal/backup/targets"
	"github.com/Docker-Hunterpedia/serverdock/internal/deploy"
	"github.com/Docker-Hunterpedia/serverdock/internal/hub"
	"github.com/Docker-Hunterpedia/serverdock/internal/localops"
	"github.com/Docker-Hunterpedia/serverdock/internal/policy"
	"github.com/Docker-Hunterpedia/serverdock/internal/siteops"
	"github.com/Docker-Hunterpedia/serverdock/internal/store"
	"github.com/Docker-Hunterpedia/serverdock/internal/tunnel"
)

// loadInstallID reads meta.install_id, which migration 0004 creates (16 random
// bytes in lowercase hex). The agent sets serverdock.instance to it and names the
// app network after it, so two installs on one Docker host never touch each
// other's containers.
func loadInstallID(ctx context.Context, st *store.Store) (string, error) {
	var id string
	err := st.R.QueryRowContext(ctx, `SELECT value FROM meta WHERE key = 'install_id'`).Scan(&id)
	if err == sql.ErrNoRows {
		return "", fmt.Errorf("meta.install_id is missing: the database migration did not run")
	}
	if err != nil {
		return "", err
	}
	if !regexp.MustCompile(`^[0-9a-f]{32}$`).MatchString(id) {
		return "", fmt.Errorf("meta.install_id is not 32 lowercase hex characters")
	}
	return id, nil
}

// localOps builds the handlers of the local-only agent ops for the in-process
// local agent. The remote agent process never gets them: its handler table holds
// RemoteOK ops only, whatever Config.Ops says. CheckCreate is policy.CheckCreateAgent:
// default-deny on the exact bytes sent to Docker.
//
// applier is the embedded proxy's route applier for proxy_apply; nil when the
// proxy is off (the op then says so). reserved are ServerDock's own listen ports
// besides --listen and --https-listen, which an app route may not use.
//
// appSubnet reads the recorded meta.app_subnet on each proxy_apply that carries
// an upstream (no cache, no timer; it is recorded lazily after start).
//
// data is where this server's tunnel keeps its file (plan 0041) and, for plan 0043, the
// sites and the ports CA; appIPv6 is --app-ipv6=on.
//
// forwarder opens the public ports (plan 0043).
//
// databaseAccess is asked before a container made with raw sockets is started (plan 0043).
//
// folder judges a path an adoption would read (policy.BindRules.Copyable); nil: no adoption ops.
//
// bindCheck is the bind-source hook, asked once per create (policy.BindRules.Checker:
// Docker's data root is read once, not once per mount); nil keeps bind mounts off.
func localOps(docker *dockerapi.Client, instance, data string, appIPv6, allowLoopbackRegistry bool, applier *proxy.Applier, reserved []int, appSubnet func(context.Context) (string, error), bindCheck func() func(string) error, s3Dial func(bool) stream.DialFunc, dirs targets.Dirs, guard agentops.Guard, forwarder agentops.Forwarder, projectPool netip.Prefix, databaseCert func() ([]byte, error), databaseAccess func(context.Context) (bool, error), onIPv6 func(*agent.IPv6Status), folder func(string) (string, error), log *slog.Logger) (map[string]agent.Handler, error) {
	d := agentops.Deps{Docker: docker, Instance: instance, CheckCreate: policy.CheckCreateAgent, AllowLoopbackRegistry: allowLoopbackRegistry, ReservedPorts: reserved, AppSubnet: appSubnet, BindCheck: bindCheck, S3Dial: s3Dial, Log: log, Data: data, AppIPv6: appIPv6, OnIPv6: onIPv6, DatabaseAccess: databaseAccess, Forwarder: forwarder, ProjectPool: projectPool, DatabaseCA: databaseCert,
		OpenTarget: func(t agentops.TargetArgs) (stream.Target, error) {
			return targets.Open(t, targets.Env{Dial: s3Dial, CheckDir: dirs.Check})
		}}
	if applier != nil { // never a typed nil in the interface
		d.Proxy = applier
		d.Tunnel = tunnel.New(docker, instance, data, log)
		d.Guard = guard
		d.SiteCerts = proxy.OpenSiteCerts(data, log) // plan 0046 D
	}
	d.AdoptFolder = folder
	d.PanelOps = agentops.PanelOps
	ops, err := agentops.Handlers(d)
	if err != nil {
		return nil, err
	}
	// The ops only this server's agent has (plan 0042).
	maps.Copy(ops, localops.Handlers(localops.Deps{Docker: docker, TTY: docker, Instance: instance, Helpers: &localops.Helpers{Docker: docker, Dumps: agentops.NewDumps(d)}}))
	sites := siteops.New(siteops.Deps{Docker: docker, Instance: instance, Data: data, Log: log}) // plan 0043
	maps.Copy(ops, sites.Handlers())
	if folder != nil { // plan 0044, D
		maps.Copy(ops, agentops.AdoptHandlers(agentops.AdoptDeps{Docker: docker, Folder: folder}))
		maps.Copy(ops, agentops.OldHandlers(agentops.AdoptDeps{Docker: docker, Folder: folder, Instance: instance})) // plan 0056
	}
	go sites.Sweep(context.Background()) // once: what a stopped publish left; bounded by its own time limit
	return ops, nil
}

// recordAppSubnet picks (first start) or reads (later starts) the app subnet and
// returns the AppNet that checks it later. It can block startup for up to 10 s
// when Docker is down. A failure is logged and not fatal (without Docker nothing
// can be deployed anyway, and the choice is retried the next time something asks
// for it), except an explicit --app-subnet that overlaps the host or a Docker
// network: that refuses to start and records nothing.
func recordAppSubnet(ctx context.Context, st *store.Store, docker *dockerapi.Client, instance, flag string, log *slog.Logger) (*deploy.AppNet, error) {
	an, err := deploy.NewAppNet(deploy.AppNetOptions{Store: st, Instance: instance, Flag: flag, Docker: docker, Log: log})
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	if _, err := an.Subnet(ctx); err != nil {
		var oe *deploy.OverlapError
		if errors.As(err, &oe) && oe.FirstStart {
			return nil, err // an explicit --app-subnet that clashes: refuse to start, save nothing
		}
		log.Warn("app subnet not recorded yet", "err", err)
	}
	return an, nil
}

var errLocalAgentDown = deploy.ErrAgentDown

// localLogs opens a container's log without following it, through the local
// agent's hub session (the agent's `logs` op with follow:false).
type localLogs struct{ h *hub.Hub }

func (l localLogs) LogsOnce(ctx context.Context, container string, tail int) (io.ReadCloser, error) {
	s, ok := l.h.Get(hub.LocalID)
	if !ok {
		return nil, errLocalAgentDown
	}
	return s.LogsOnce(ctx, container, tail)
}

// LogsWindow is LogsOnce about a past time (plan 0047).
func (l localLogs) LogsWindow(ctx context.Context, container string, tail int, win agent.LogWindow) (io.ReadCloser, error) {
	s, ok := l.h.Get(hub.LocalID)
	if !ok {
		return nil, errLocalAgentDown
	}
	return s.LogsWindow(ctx, container, tail, win)
}

var _ deploy.PastLogs = localLogs{}

// panelAddrs returns the function that lists the addresses the panel is reachable
// on, for the exposure check: the one it is bound to, or, when it listens on every
// interface (the default), every address of this host including loopback (an SSH
// tunnel reaches the panel there). It runs only when the exposure cache refreshes.
func panelAddrs(httpsListen func() string) func() []netip.Addr {
	return func() []netip.Addr {
		if host, _, err := net.SplitHostPort(httpsListen()); err == nil && host != "" {
			if a, err := netip.ParseAddr(host); err == nil && !a.IsUnspecified() {
				return []netip.Addr{a.Unmap()}
			}
		}
		addrs, err := net.InterfaceAddrs()
		if err != nil {
			return nil
		}
		var out []netip.Addr
		for _, a := range addrs {
			if ipn, ok := a.(*net.IPNet); ok {
				if ip, ok := netip.AddrFromSlice(ipn.IP); ok {
					out = append(out, ip.Unmap())
				}
			}
		}
		return out
	}
}

// dockerRootTimeout bounds the Docker call that reads the daemon's data root
// for one create or one save that has bind mounts.
const dockerRootTimeout = 5 * time.Second

// bindConfig is the policy.BindConfig a server start builds from its flags (plan
// 0005, Policy: Bind mounts). roots are the --bind-root directories; none means
// bind mounts are off and every source is refused ("no bind root is configured").
// The control socket's and the debug socket's directories are denied like the
// Docker socket's, so a root can never hold a path to the control plane. Docker's
// data root is read from the daemon (no cache, no timer); while it cannot be read
// every source is refused.
func bindConfig(cfg serverConfig, docker *dockerapi.Client) policy.BindConfig {
	return bindConfigFor(cfg.BindRoots, cfg.Data, cfg.DockerSocket, cfg.ControlSocket, cfg.DebugSocket, docker)
}

func bindConfigFor(roots []string, dataDir, dockerSocket, controlSocket, debugSocket string, docker *dockerapi.Client) policy.BindConfig {
	execDir := ""
	if exe, err := os.Executable(); err == nil {
		if real, err := filepath.EvalSymlinks(exe); err == nil {
			exe = real
		}
		execDir = filepath.Dir(exe)
	}
	return policy.BindConfig{
		Roots: roots, Data: dataDir, DockerSocket: dockerSocket, ControlSocket: controlSocket, DebugSocket: debugSocket, ExecDir: execDir,
		InContainer: policy.RunningInContainer(policy.OSBindFS()),
		UID:         uint32(os.Geteuid()), GID: uint32(os.Getegid()),
		DockerRootDir: func() string {
			ctx, cancel := context.WithTimeout(context.Background(), dockerRootTimeout)
			defer cancel()
			dir, err := docker.DataRoot(ctx)
			if err != nil {
				return ""
			}
			return dir
		},
	}
}

// bindRules builds the rules and logs what is on. A root that cannot be used now is left out
// until the next start and shown: Docker starts the apps by itself, so refusing the start
// would only take the proxy and every other site away. A denied root, a nested pair, and any
// root while ServerDock runs in a container still refuse the start.
func bindRules(cfg serverConfig, docker *dockerapi.Client, log *slog.Logger) (*policy.BindRules, []string, error) {
	bc := bindConfig(cfg, docker)
	bc.LeaveOut = true
	rules, err := policy.NewBindRules(bc)
	if err != nil {
		return nil, nil, err
	}
	if !rules.On() {
		log.Info("bind mounts are off: no --bind-root is configured")
		return rules, nil, nil
	}
	log.Info("bind mounts are on", "roots", rules.Roots())
	for _, u := range rules.Unusable() {
		log.Warn("a bind root cannot be used and is left out until the next start: apps with a folder in it cannot be deployed", "root", u.Root, "reason", u.Reason)
	}
	mi, merr := os.Open("/proc/self/mountinfo")
	if merr == nil {
		defer mi.Close()
	}
	var grp io.Reader
	if g, err := os.Open("/etc/group"); err == nil {
		defer g.Close()
		grp = g
	}
	var mir io.Reader
	if merr == nil {
		mir = mi
	}
	warnings := bindRootWarnings(rules.Roots(), mir, grp, uint32(os.Getegid()), currentUserName(), noNewPrivsSet())
	for _, w := range warnings {
		log.Warn(w)
	}
	return rules, warnings, nil
}

// nosuidUnknown is the warning for a bind root whose nosuid flag cannot be seen from inside the service.
func nosuidUnknown(root string) string {
	return "whether the bind root " + root + " is on a nosuid mount is unknown from inside the service (systemd shows nosuid on every mount here); see: sudo serverdock doctor"
}

// noNewPrivsSet reports whether this process has NoNewPrivs set (/proc/self/status).
func noNewPrivsSet() bool {
	f, err := os.Open("/proc/self/status")
	if err != nil {
		return false
	}
	defer f.Close()
	return parseNoNewPrivs(f)
}

func parseNoNewPrivs(r io.Reader) bool {
	b, _ := io.ReadAll(io.LimitReader(r, 64<<10))
	for _, line := range strings.Split(string(b), "\n") {
		if v, ok := strings.CutPrefix(line, "NoNewPrivs:"); ok {
			return strings.TrimSpace(v) == "1"
		}
	}
	return false
}

// currentUserName is the name of ServerDock's own user, "" when it cannot be read.
func currentUserName() string {
	u, err := user.Current()
	if err != nil {
		return ""
	}
	return u.Username
}

// bindRootWarnings says, for each bind root, what a start should warn about (plan
// 0005 step 8; these are warnings, not refusals: a refusal would keep bind mounts
// off on every host whose roots sit on an ordinary mount):
//   - the root's filesystem is not mounted nosuid,nodev. A container with a
//     writable bind can leave a setuid file or, with CAP_MKNOD (a default
//     capability), a device node in its own directory, and Docker applies nosuid and
//     nodev to a bind only as the mount of the filesystem has them;
//   - ServerDock's group has other members. The rules accept a directory that
//     ServerDock's group may write, so every member of that group can write there:
//     the group must be private to ServerDock.
//
// mountinfo and group may be nil (the file could not be opened): that is a warning
// of its own, never a silent pass.
//
// noNewPrivs is true when the process has NoNewPrivs set (the systemd unit's
// NoNewPrivileges=yes): systemd then adds nosuid to every mount in the service's own
// view, so mountinfo shows nosuid whether or not the host mount has it (plan 0009
// step 1, F1). The nosuid flag is then reported as unknown, never as present; nodev
// is not added that way and is still checked. `sudo serverdock doctor` reads the
// host's mount table, outside the service.
func bindRootWarnings(roots []string, mountinfo, group io.Reader, gid uint32, self string, noNewPrivs bool) []string {
	var out []string
	var table []byte
	if mountinfo != nil {
		table, _ = io.ReadAll(io.LimitReader(mountinfo, 4<<20))
	}
	for _, root := range roots {
		if len(table) == 0 {
			out = append(out, "the mount table could not be read, so ServerDock cannot tell whether the bind root "+root+" is on a nosuid,nodev mount; mount it that way")
			continue
		}
		mf, err := policy.MountOf(bytes.NewReader(table), root)
		switch {
		case err != nil:
			out = append(out, "the mount of the bind root "+root+" could not be found, so ServerDock cannot tell whether it is mounted nosuid,nodev; mount it that way")
		case !mf.NoSuid && !noNewPrivs || !mf.NoDev:
			var missing []string
			if !mf.NoSuid && !noNewPrivs {
				missing = append(missing, "nosuid")
			}
			if !mf.NoDev {
				missing = append(missing, "nodev")
			}
			out = append(out, "the bind root "+root+" is on the filesystem mounted at "+mf.MountPoint+" without "+strings.Join(missing, " and ")+
				": a container with a writable bind mount can leave a setuid file or a device node there; put the bind root on a nosuid,nodev mount")
		}
		if noNewPrivs && err == nil {
			out = append(out, nosuidUnknown(root))
		}
	}
	if len(roots) > 0 {
		if group == nil {
			out = append(out, "the group file could not be read, so ServerDock cannot tell whether its group (and root's group) is private")
		} else {
			table, _ := io.ReadAll(io.LimitReader(group, 4<<20))
			var others []string
			if gid != 0 {
				for _, m := range policy.GroupMembers(bytes.NewReader(table), gid) {
					if m != self {
						others = append(others, m)
					}
				}
			}
			if len(others) > 0 {
				out = append(out, "ServerDock's group has other members ("+strings.Join(others, ", ")+"): each can write wherever the bind rules accept ServerDock's group; make the group private to ServerDock")
			}
			// The rules also trust group 0 (root's group) on every directory.
			var rootGroup []string
			for _, m := range policy.GroupMembers(bytes.NewReader(table), 0) {
				if m != "root" {
					rootGroup = append(rootGroup, m)
				}
			}
			if len(rootGroup) > 0 {
				out = append(out, "root's group (gid 0) lists other members ("+strings.Join(rootGroup, ", ")+"): the bind rules trust group 0 like root, so each can write where they accept it; remove them from that group")
			}
		}
	}
	return out
}
