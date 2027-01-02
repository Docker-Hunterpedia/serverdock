package main

import (
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"math/rand/v2"
	"net"
	"net/http"
	"net/netip"
	"os"
	"os/signal"
	"path/filepath"
	"runtime/debug"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/actions"
	"github.com/Docker-Hunterpedia/serverdock/internal/adopt"
	"github.com/Docker-Hunterpedia/serverdock/internal/agent"
	"github.com/Docker-Hunterpedia/serverdock/internal/agent/dockerapi"
	"github.com/Docker-Hunterpedia/serverdock/internal/agent/forward/ports"
	"github.com/Docker-Hunterpedia/serverdock/internal/agent/proxy"
	"github.com/Docker-Hunterpedia/serverdock/internal/agentcmd"
	"github.com/Docker-Hunterpedia/serverdock/internal/agentops"
	"github.com/Docker-Hunterpedia/serverdock/internal/agentupgrade"
	"github.com/Docker-Hunterpedia/serverdock/internal/alerts"
	"github.com/Docker-Hunterpedia/serverdock/internal/api"
	"github.com/Docker-Hunterpedia/serverdock/internal/audit"
	"github.com/Docker-Hunterpedia/serverdock/internal/auth"
	"github.com/Docker-Hunterpedia/serverdock/internal/autoupdate"
	"github.com/Docker-Hunterpedia/serverdock/internal/backup"
	"github.com/Docker-Hunterpedia/serverdock/internal/cfanalytics"
	"github.com/Docker-Hunterpedia/serverdock/internal/changes"
	"github.com/Docker-Hunterpedia/serverdock/internal/checks"
	"github.com/Docker-Hunterpedia/serverdock/internal/compose"
	"github.com/Docker-Hunterpedia/serverdock/internal/databases"
	"github.com/Docker-Hunterpedia/serverdock/internal/datadir"
	"github.com/Docker-Hunterpedia/serverdock/internal/deploy"
	appdeps "github.com/Docker-Hunterpedia/serverdock/internal/deps"
	"github.com/Docker-Hunterpedia/serverdock/internal/dockerview"
	"github.com/Docker-Hunterpedia/serverdock/internal/domainstore"
	"github.com/Docker-Hunterpedia/serverdock/internal/fetch"
	"github.com/Docker-Hunterpedia/serverdock/internal/guardops"
	"github.com/Docker-Hunterpedia/serverdock/internal/hostpanel"
	"github.com/Docker-Hunterpedia/serverdock/internal/hostupdate"
	"github.com/Docker-Hunterpedia/serverdock/internal/housekeeping"
	"github.com/Docker-Hunterpedia/serverdock/internal/hub"
	"github.com/Docker-Hunterpedia/serverdock/internal/jobs"
	"github.com/Docker-Hunterpedia/serverdock/internal/limits"
	"github.com/Docker-Hunterpedia/serverdock/internal/loads"
	"github.com/Docker-Hunterpedia/serverdock/internal/mcp"
	"github.com/Docker-Hunterpedia/serverdock/internal/metrics"
	notifych "github.com/Docker-Hunterpedia/serverdock/internal/notify"
	"github.com/Docker-Hunterpedia/serverdock/internal/pki"
	"github.com/Docker-Hunterpedia/serverdock/internal/policy"
	"github.com/Docker-Hunterpedia/serverdock/internal/previews"
	"github.com/Docker-Hunterpedia/serverdock/internal/registry"
	"github.com/Docker-Hunterpedia/serverdock/internal/release"
	"github.com/Docker-Hunterpedia/serverdock/internal/reqlog"
	"github.com/Docker-Hunterpedia/serverdock/internal/restore"
	"github.com/Docker-Hunterpedia/serverdock/internal/sdnotify"
	"github.com/Docker-Hunterpedia/serverdock/internal/secretbox"
	"github.com/Docker-Hunterpedia/serverdock/internal/security"
	"github.com/Docker-Hunterpedia/serverdock/internal/servers"
	"github.com/Docker-Hunterpedia/serverdock/internal/settingssum"
	"github.com/Docker-Hunterpedia/serverdock/internal/shield"
	"github.com/Docker-Hunterpedia/serverdock/internal/sources/github"
	"github.com/Docker-Hunterpedia/serverdock/internal/statebackup"
	"github.com/Docker-Hunterpedia/serverdock/internal/store"
	"github.com/Docker-Hunterpedia/serverdock/internal/templates"
	"github.com/Docker-Hunterpedia/serverdock/internal/terminal"
	"github.com/Docker-Hunterpedia/serverdock/internal/update"
	"github.com/Docker-Hunterpedia/serverdock/internal/uploads"
	catalogfiles "github.com/Docker-Hunterpedia/serverdock/templates"
	"github.com/Docker-Hunterpedia/serverdock/web"
)

const (
	serverMemLimit = 64 << 20
	shutdownGrace  = 10 * time.Second

	controlMaxConns    = 256 // one Caddy in front: no per-IP cap, every connection is ours
	agentMaxConns      = 128 // idle TLS connections are cheap; the per-IP cap does the real work
	agentHeaderTimeout = 5 * time.Second
	agentMaxConnsPerIP = 4
	// bootTimeout bounds the start-up network_ensure and first container list.
	bootTimeout = 30 * time.Second
)

type serverConfig struct {
	Data   string
	Listen string
	// HTTPSListen is the panel's HTTPS address served by the embedded proxy;
	// Listen then only redirects to it. PanelHosts are extra names the panel
	// certificate carries (and, from M2 step 6a, the Host allowlist accepts).
	HTTPSListen string
	PanelHosts  []string
	// ControlSocket is the control plane's unix socket (mode 0600 inside a 0700
	// directory). Empty means DATA/run/cp.sock. There is no TCP listener.
	ControlSocket string
	Proxy         bool
	// DebugSocket, if set, serves /debug/* on a unix socket (mode 0600 inside
	// a 0700 directory). There is no TCP debug listener.
	DebugSocket string
	// AgentListen, if set, serves GET /agent/connect over TLS 1.3 on its own
	// listener (ADR 0009). Off by default. AgentSANs are required with it.
	AgentListen string
	AgentSANs   []string
	// AgentMaxSessions caps remote agent sessions; 0 means hub.DefaultMaxSessions.
	AgentMaxSessions int
	// AgentTokenFile is --agent-token-file. The shared agent token was removed (plan 0031
	// D13): the flag is accepted and ignored for one release so an existing unit still starts,
	// with one warning. The file is never opened.
	AgentTokenFile string
	// DockerSocket is used by the in-process local agent for its Docker ops.
	DockerSocket string
	// AppSubnet is --app-subnet: the app network's subnet (/24 to /20), applied
	// at first start only. Empty means choose one clear of every network.
	AppSubnet string
	// AllowLoopbackRegistry is --allow-loopback-registry: image references may
	// name a registry on localhost, 127.0.0.0/8 or ::1 (homelab registries; the
	// integration tests). Link-local and metadata addresses stay refused.
	AllowLoopbackRegistry bool
	// BindRoots are the --bind-root directories: the only places a service's bind
	// mounts may come from (plan 0005, Policy: Bind mounts). None (the default)
	// means bind mounts are off.
	BindRoots []string
	// BackupRoots are the --backup-root directories: the only places, besides the default
	// one, a local backup target may be.
	BackupRoots []string
	// AllowedFolders are root's list of the backup folders allowed in the dashboard (plan
	// 0049 D10): backup roots that never stop a start.
	AllowedFolders []string
	// ProjectPool is --project-pool: where a project's network range (a /25) is chosen
	// for projects that have none yet. Empty means the first free /25 of 10.250.0.0/16.
	ProjectPool string
	// AppIPv6 is --app-ipv6=on (plan 0043, E).
	AppIPv6 bool
	// ACME holds the certificate-authority flags (plan 0006 step 8): --acme-directory,
	// --acme-ca-root and the hidden --tls-issuer. The contact e-mail is a setting.
	ACME acmeFlags
	// PanelKeepIP is --panel-keep-ip: the panel keeps working on the IP address even
	// when the panel domain has a trusted certificate (plan 0006 D14, break-glass).
	PanelKeepIP bool
	// ReleaseBaseURL is --release-base-url: where the self-update and the daily update
	// check fetch signed releases (https; http only for loopback). Empty means GitHub.
	ReleaseBaseURL string

	// Test-only (unexported, never set by flags): the service-manager socket, the
	// start-up durations, step hooks, and the store's injected migrations.
	notify *sdnotify.Notifier
	// supervised is worked out once at start from NOTIFY_SOCKET and INVOCATION_ID (the values are never kept);
	// system.checks reports it.
	supervised bool
	// restorePassed marks the start of a restore's trial as passed.
	restorePassed func(bool)
	tune          startTuning
	hooks         startHooks
	storeOpts     store.Options
	// update replaces parts of the self-update's world in tests (HTTP client, keys,
	// the root key directory, the self-check).
	update updateHooks
}

// updateHooks are the test seams of the self-update; zero in production.
type updateHooks struct {
	HTTP      *http.Client
	Keys      func() (*release.KeySet, error)
	RootKeys  string
	SelfCheck func(context.Context, string) (versionInfo, error)
	Wait      time.Duration
	Poll      time.Duration
	FreeSpace func(string) (uint64, error)
	GOOS      string
	GOARCH    string
	// BeforeSnapshot runs right before the rollback snapshot (tests: writes are closed).
	BeforeSnapshot func()
}

// policyOptions are the install-wide switches the policy validators take.
func (c serverConfig) policyOptions() policy.Options {
	return policy.Options{AllowLoopbackRegistry: c.AllowLoopbackRegistry}
}

// reservedPorts are ServerDock's own listen ports, which no app may be exposed
// on: --agent-listen, --listen and --https-listen (80 and 443 are refused by
// policy.ValidatePublicPort itself). It is the one list behind the agent's
// proxy_apply check and the service actions.
func (c serverConfig) reservedPorts() []int {
	var out []int
	for _, addr := range []string{c.AgentListen, c.Listen, c.HTTPSListen} {
		if addr == "" {
			continue
		}
		if _, port, err := net.SplitHostPort(addr); err == nil {
			// A named port (":https") is resolved, so none is silently dropped.
			if p, err := net.LookupPort("tcp", port); err == nil && p > 0 && p <= 65535 {
				out = append(out, p)
			}
		}
	}
	return out
}

// stringList is a repeatable string flag.
type stringList []string

func (l *stringList) String() string     { return strings.Join(*l, ",") }
func (l *stringList) Set(v string) error { *l = append(*l, v); return nil }

func parseServerFlags(args []string, stderr io.Writer) (serverConfig, error) {
	var c serverConfig
	var sans stringList
	fs := flag.NewFlagSet("server", flag.ContinueOnError)
	fs.SetOutput(stderr)
	fs.StringVar(&c.Data, "data", "/var/lib/serverdock", "data directory")
	fs.StringVar(&c.Listen, "listen", ":80", "public listen address (served by the embedded proxy)")
	var hosts, bindRoots, backupRoots stringList
	fs.StringVar(&c.HTTPSListen, "https-listen", ":443", "panel HTTPS listen address (served by the embedded proxy). --listen only redirects to it, using this port as seen inside the process: behind Docker port mapping (for example -p 8443:443) the redirect points at 443")
	fs.Var(&hosts, "panel-host", "extra DNS name or IP address of the panel, added to its certificate; repeatable")
	fs.StringVar(&c.ControlSocket, "control-socket", "", "control-plane unix socket (default DATA/run/cp.sock; 0600 inside a 0700 directory)")
	fs.BoolVar(&c.Proxy, "proxy", true, "run the embedded Caddy proxy in the local agent")
	fs.StringVar(&c.DebugSocket, "debug-socket", "", "serve /debug/* on this unix socket path (0600, inside a 0700 directory; off by default)")
	fs.StringVar(&c.AgentListen, "agent-listen", "", "accept remote (read-only, experimental) agents over TLS on this address, e.g. :7443 (off by default)")
	fs.Var(&sans, "agent-san", "DNS name or IP address agents dial the hub at; repeatable; required with --agent-listen")
	fs.IntVar(&c.AgentMaxSessions, "agent-max-sessions", hub.DefaultMaxSessions, "maximum concurrent remote agent sessions")
	fs.StringVar(&c.DockerSocket, "docker-socket", dockerapi.DefaultSocket, "Docker socket path for the local agent")
	fs.StringVar(&c.AppSubnet, "app-subnet", "", "subnet of the app network, /24 to /20 (default: the first free /24 in 10.250.0.0/16). Used at first start only; it is never changed afterwards")
	fs.BoolVar(&c.AllowLoopbackRegistry, "allow-loopback-registry", false, "allow image references that name a registry on localhost, 127.0.0.0/8 or ::1 (off by default; link-local and cloud metadata addresses are always refused)")
	fs.Var(&bindRoots, "bind-root", "a host directory that services may bind-mount from; repeatable (off by default: with no --bind-root there are no bind mounts). It must be an existing directory that only root and ServerDock's user can reach (chmod o-rwx) on a nosuid,nodev mount, and not inside ServerDock's data directory or Docker's; see docs/architecture.md, Bind mounts")
	fs.Var(&backupRoots, "backup-root", "a host directory local backup targets may be in; repeatable. The rules of --bind-root apply, and the two may not contain each other. One that cannot be used is left out until the next start. Under systemd it also needs ReadWritePaths=")
	fs.StringVar(&c.ProjectPool, "project-pool", "", "range the per-project networks (a /25 each) are chosen from, /16 to /25 in private space (default: the first free /25 of 10.250.0.0/16). Only projects that have no range yet are affected; it is never changed afterwards")
	appIPv6 := fs.String("app-ipv6", "off", agentcmd.AppIPv6Help)
	fs.StringVar(&c.ACME.Directory, "acme-directory", "", acmeDirectoryHelp)
	fs.StringVar(&c.ACME.CARootFile, "acme-ca-root", "", acmeCARootHelp)
	fs.StringVar(&c.ACME.Issuer, "tls-issuer", "", "for tests and the bench: internal issues certificates from a throwaway local CA that nothing trusts")
	fs.StringVar(&c.AgentTokenFile, "agent-token-file", "", "no longer used: the shared agent token was removed; enroll each server instead (docs/guides/add-a-server.md). The flag is ignored and will be removed in a later release")
	fs.StringVar(&c.ReleaseBaseURL, "release-base-url", "", "where the self-update and the daily update check download signed releases (an https URL laid out like GitHub's releases; http only for localhost). Default: GitHub")
	fs.BoolVar(&c.PanelKeepIP, "panel-keep-ip", false, "keep the panel working on the IP address: no redirect to the panel domain and no refused sign-in there, even when the domain has a trusted certificate (break-glass; the change is audited at start)")
	fs.Usage = func() { printUsage(fs, stderr) }
	if err := fs.Parse(args); err != nil {
		return c, err
	}
	if fs.NArg() != 0 {
		return c, fmt.Errorf("unexpected arguments: %v", fs.Args())
	}
	if c.ProjectPool != "" {
		if _, err := deploy.ParseProjectPool(c.ProjectPool); err != nil {
			return c, fmt.Errorf("--project-pool %q: %w", c.ProjectPool, err)
		}
	}
	for _, r := range bindRoots {
		if r == "" || r[0] != '/' {
			return c, fmt.Errorf("--bind-root %q must be an absolute path", r)
		}
	}
	var ipErr error
	if c.AppIPv6, ipErr = agentcmd.ParseAppIPv6(*appIPv6); ipErr != nil {
		return c, ipErr
	}
	c.BindRoots = bindRoots
	for _, r := range backupRoots {
		if r == "" || r[0] != '/' {
			return c, fmt.Errorf("--backup-root %q must be an absolute path", r)
		}
	}
	c.BackupRoots = backupRoots
	c.AgentSANs = sans
	c.PanelHosts = hosts
	if err := c.withDefaults(); err != nil {
		return c, err
	}
	if c.AgentMaxSessions < 1 {
		return c, errors.New("--agent-max-sessions must be at least 1")
	}
	if err := c.validateAppSubnet(); err != nil {
		return c, err
	}
	if err := c.validateTLSFlags(); err != nil {
		return c, err
	}
	return c, nil
}

// withDefaults fills in the control socket path: DATA/run/cp.sock, made absolute
// (a socket path must be).
func (c *serverConfig) withDefaults() error {
	if c.HTTPSListen == "" {
		c.HTTPSListen = ":443"
	}
	if c.ControlSocket != "" {
		return nil
	}
	abs, err := filepath.Abs(c.Data)
	if err != nil {
		return fmt.Errorf("--data %q: %w", c.Data, err)
	}
	c.ControlSocket = filepath.Join(abs, "run", "cp.sock")
	return nil
}

// applyMemLimit sets a soft memory limit unless GOMEMLIMIT is set.
func applyMemLimit(limit int64) {
	if os.Getenv("GOMEMLIMIT") == "" {
		debug.SetMemoryLimit(limit)
	}
}

// serverMain runs `serverdock server`. Exit codes: 0 stopped cleanly, 78 refused to
// start for a reason a restart cannot fix (a bad flag, a bad token file, a
// refused data directory, a database this binary cannot use, the migration
// cap), 1 any other failure (systemd may retry).
func serverMain(args []string, stderr io.Writer) int {
	restrictUmask() // before any file is created: new files are 0600, new directories 0700
	cfg, err := parseServerFlags(args, stderr)
	if err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		fmt.Fprintln(stderr, "serverdock server:", err)
		return exitConfig
	}
	log := slog.New(slog.NewTextHandler(stderr, nil))
	cfg.supervised = checks.Supervised(os.Getenv)
	if cfg.notify, err = sdnotify.FromEnv(); err != nil {
		log.Warn("the service manager's notification socket is not usable; READY is not sent", "err", err.Error())
	}
	applyMemLimit(serverMemLimit)
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGTERM, syscall.SIGINT)
	defer stop()
	err = runServer(ctx, cfg, log, nil)
	switch code := serverExitCode(err); code {
	case 0:
		return 0
	case exitConfig:
		log.Error("server refused to start; a restart will not help, fix the cause first", "err", err)
		return code
	default:
		log.Error("server stopped", "err", err)
		return code
	}
}

// serverAddrs are the bound addresses, reported through the ready callback so
// tests can use random free ports.
type serverAddrs struct {
	Control string // control-plane unix socket path
	Debug   string // debug unix socket path; empty when off
	Listen  string // public HTTP (redirect-only) address; empty when --proxy=false
	HTTPS   string // panel HTTPS address; empty when --proxy=false
	Agent   string // agent TLS listener address; empty when off
	// CAFingerprint is the hub CA fingerprint ("sha256:<hex>"); empty when the
	// agent listener is off.
	CAFingerprint string

	// hub is the live hub, for tests that call ops on the local session; reg,
	// routes and booter are the registry and the app side, for the same reason.
	hub     *hub.Hub
	servers *servers.Registry // the enrolled-server registry, for tests that enroll an agent
	reg     *actions.Registry
	routes  *deploy.Routes
	booter  *deploy.Booter
	// terminals is the list of the open terminals, for the test of what ends them.
	terminals *terminal.Registry
	rec       *deploy.Reconciler
	// sched, jobStore and db are the job scheduler (the real one, wired to the
	// registry), its store and the database, for the tests of that wiring.
	sched    *jobs.Scheduler
	jobStore *jobs.Store
	db       *store.Store
}

func (c serverConfig) validateAppSubnet() error {
	if c.AppSubnet == "" {
		return nil
	}
	if _, err := deploy.ParseAppSubnet(c.AppSubnet); err != nil {
		return fmt.Errorf("--app-subnet %q: %w", c.AppSubnet, err)
	}
	return nil
}

// validate checks the agent flags and the token before anything is started.
func (c serverConfig) validate() error {
	if err := c.validateAppSubnet(); err != nil {
		return err
	}
	if err := c.validateTLSFlags(); err != nil {
		return err
	}
	if c.HTTPSListen != "" {
		if _, _, err := net.SplitHostPort(c.HTTPSListen); err != nil {
			return fmt.Errorf("--https-listen %q: %w", c.HTTPSListen, err)
		}
		if c.Proxy && c.HTTPSListen == c.Listen {
			return errors.New("--https-listen and --listen must be different addresses")
		}
	}
	// A listen port must be a number or a service name that resolves: reservedPorts
	// would otherwise leave an unresolvable one out of the list silently.
	for _, l := range []struct{ flag, addr string }{{"--listen", c.Listen}, {"--https-listen", c.HTTPSListen}, {"--agent-listen", c.AgentListen}} {
		if l.addr == "" {
			continue
		}
		if _, port, err := net.SplitHostPort(l.addr); err != nil {
			return fmt.Errorf("%s %q: %w", l.flag, l.addr, err)
		} else if _, err := net.LookupPort("tcp", port); err != nil {
			return fmt.Errorf("%s %q: the port %q is not a number or a known service name", l.flag, l.addr, port)
		}
	}
	if c.ControlSocket != "" && c.DebugSocket != "" && filepath.Clean(c.ControlSocket) == filepath.Clean(c.DebugSocket) {
		return errors.New("--control-socket and --debug-socket must be different paths")
	}
	if c.AgentListen == "" && len(c.AgentSANs) > 0 {
		return errors.New("--agent-san requires --agent-listen")
	}
	if c.AgentListen != "" {
		if _, _, err := net.SplitHostPort(c.AgentListen); err != nil {
			return fmt.Errorf("--agent-listen %q: %w", c.AgentListen, err)
		}
		if len(c.AgentSANs) == 0 {
			return errors.New("--agent-san is required with --agent-listen: name the DNS names or IP addresses agents dial the hub at (there is no default, because auto-detected addresses would include Docker bridge IPs)")
		}
	}
	if _, err := validateBaseURL(c.ReleaseBaseURL); err != nil {
		return fmt.Errorf("--release-base-url: %w", err)
	}
	return nil
}

// capMessage says exactly what the migration cap left behind. Each migration
// commits on its own, so the ones before the interrupted one stay; it names a
// backup only when the file exists.
func capMessage(limit time.Duration, mc *store.MigrationCanceled) string {
	var b strings.Builder
	if mc.Version == 0 {
		fmt.Fprintf(&b, "the migration did not finish within %s: it was still preparing (reading or backing up) and no migration had started; the schema is unchanged", limit)
	} else {
		kept := mc.Applied
		fmt.Fprintf(&b, "the migration did not finish within %s: migration %d of %d (%s) was rolled back; %d earlier %s in this start %s kept", limit, mc.Applied+1, mc.Total, mc.Name, kept, plural(kept, "migration", "migrations"), plural(kept, "was", "were"))
	}
	fmt.Fprintf(&b, "; the database is at schema %d", mc.Schema)
	if mc.Backup != "" {
		if _, err := os.Stat(mc.Backup); err == nil {
			fmt.Fprintf(&b, "; a backup from before this start is at %s", mc.Backup)
		}
	}
	b.WriteString("; see docs/install.md")
	return b.String()
}

// diskFullAction is what a person does about a full disk. reset-failed comes first: after
// the start limit was reached, a restart alone is refused.
const diskFullAction = "the disk is full: free disk space, then run: sudo systemctl reset-failed serverdock && sudo systemctl restart serverdock"

// errStillFull is the step of a wait for space.
var errStillFull = fmt.Errorf("less than %d bytes free: %w", diskFull, syscall.ENOSPC)

// retryFullDisk runs step again while the disk is full, for tune.DiskRetry: space may come back,
// and quick exits would reach the unit's start limit, which leaves ServerDock down for good.
// Starts that each wait this long never reach it.
func retryFullDisk(ctx context.Context, tune startTuning, notify *sdnotify.Notifier, log *slog.Logger, step func() error) error {
	status, extend := notify.Status, notify.ExtendTimeout
	end := time.Now().Add(tune.DiskRetry)
	for said := false; ; said = true {
		err := step()
		if !errors.Is(err, syscall.ENOSPC) || time.Now().After(end) {
			return err
		}
		_ = status(diskFullAction)
		_ = extend(tune.Window)
		if !said { // once: the status line stays, and a journal on a full disk needs no more
			log.Error("start: "+diskFullAction+" (ServerDock also tries again by itself)", "err", err.Error())
		}
		select {
		case <-ctx.Done():
			return err
		case <-time.After(tune.DiskPause):
		}
	}
}

// keyFilesError: key files that do not match are a refusal; an I/O error, and an error of the
// database while the key id is read, may pass.
func keyFilesError(err error) error {
	if errors.Is(err, errKeyIDRead) {
		return err
	}
	return refuseUnlessIO(err)
}

func plural(n int, one, many string) string {
	if n == 1 {
		return one
	}
	return many
}

// terminalNoticeGrace is how long a stop waits, only with a terminal open, before Caddy
// is stopped.
const terminalNoticeGrace = 300 * time.Millisecond

// runServer runs the control plane until ctx is cancelled. Shutdown order:
// the local agent (and with it Caddy) stops first, then the control plane.
func runServer(ctx context.Context, cfg serverConfig, log *slog.Logger, ready func(serverAddrs)) (retErr error) {
	// The boot domain part (bootDomains, before NewApplier) checks every name with
	// proxy.ValidName, which refuses all names until the check is registered: register it
	// here, not only in main, so the base config never drops every domain.
	proxy.RegisterCertCheck()
	if err := cfg.withDefaults(); err != nil {
		return refuse(err)
	}
	if err := cfg.validate(); err != nil {
		return refuse(err)
	}
	tune := cfg.tune.withDefaults()
	// The service manager's start-time protocol (plan 0009 D7, D8): a heartbeat that
	// keeps systemd waiting while migrations run, up to the cap, then READY once
	// the server answers a health request. Without NOTIFY_SOCKET none of it sends.
	notify := cfg.notify
	_ = notify.Status("starting")
	beat := func() *sdnotify.Heartbeat {
		return sdnotify.StartHeartbeat(sdnotify.HeartbeatConfig{N: notify, Interval: tune.Interval, Window: tune.Window, Cap: tune.MigrationCap, Tail: tune.Tail, AfterRunner: tune.Window + tune.HealthDeadline})
	}
	hb := beat()
	defer func() { hb.Stop() }()
	// Startup order (plan 0003): Prepare, then the data-directory lock inside
	// store.Open, then keys, certificates and the agent token, then every
	// listener. Nothing writes under DATA before the lock, so a second server on
	// the same DATA fails here without touching the first one's files.
	if err := datadir.Prepare(cfg.Data); err != nil {
		return refuseUnlessIO(err)
	}
	// The self-update (plan 0002 M7b step 3): before anything else touches DATA, read
	// update.json; when it is addressed to this binary, count the attempt, roll back at
	// attempt 3, or finish an interrupted rollback (those exit so systemd starts the
	// old binary).
	var upd update.Decision
	boots := 0
	err := retryFullDisk(ctx, tune, notify, log, func() (err error) {
		boots++
		upd, err = update.Boot(cfg.Data, version)
		return err
	})
	if err != nil {
		if ctx.Err() != nil {
			return nil
		}
		// A full disk or another I/O error is not a refusal: exit 78 would keep ServerDock down.
		return refuseUnlessIO(fmt.Errorf("%s could not be used, so it is not known whether an update is under way (look at it, and see docs/install.md; after a full disk, free space, then run: sudo systemctl reset-failed serverdock && sudo systemctl restart serverdock): %w", update.Path(cfg.Data), err))
	}
	if upd.Mode == update.Exit {
		log.Warn("update: the trial failed; the previous version was put back and starts next", "from", upd.State.From, "to", upd.State.To, "attempts", upd.State.Attempts)
		return errRestartForRollback
	}
	trial := upd.Mode == update.Trial
	// The cap on the migration counts from here, not through a wait for space.
	if boots > 1 {
		hb.Stop()
		hb = beat()
	}
	// A start that fails with the disk full waits for space before it exits, wherever it
	// failed (opening the database, or anything after it): quick exits would reach the
	// unit's start limit. Deferred before the store opens, so it runs after all is closed.
	// A start that works on a nearly full disk is not delayed.
	parent := ctx
	// Plan 0054: not while a restore is on trial. The next start counts the try and, after
	// the second, returns the old state by renames alone; waiting would only keep it away.
	var restoreTrial bool
	var restorePassed atomic.Bool
	defer func() {
		var refusal *startRefusal
		if retErr == nil || parent.Err() != nil || errors.Is(retErr, errRestartForRollback) || errors.As(retErr, &refusal) || store.IsRefusal(retErr) || restoreTrial && !restorePassed.Load() {
			return
		}
		free := cfg.update.FreeSpace
		if free == nil {
			free = store.FreeSpace
		}
		cause := retErr
		_ = retryFullDisk(parent, tune, notify, log, func() error {
			if n, err := free(cfg.Data); err != nil || n >= diskFull {
				return nil
			}
			return fmt.Errorf("%w (the start failed: %v)", errStillFull, cause)
		})
		if parent.Err() != nil {
			retErr = nil // asked to stop while waiting: a stop, not a failure
		}
	}()
	if upd.Stale {
		log.Warn("update: update.json is addressed to another version and is ignored", "from", upd.State.From, "to", upd.State.To, "phase", upd.State.Phase)
	}
	if trial {
		log.Info("update: starting as the candidate (trial: no Docker actions until it passes)", "from", upd.State.From, "to", upd.State.To, "attempt", upd.State.Attempts)
		_ = notify.Status("update trial")
	}
	// Plan 0054: a restore that was asked for is finished before the database is opened; the
	// restored state is then on trial. Under the data-directory lock, which store.Open takes
	// again below.
	unlock, err := store.Lock(cfg.Data)
	if err != nil {
		return err
	}
	restored, err := restore.Boot(ctx, cfg.Data, time.Now(), log)
	unlock()
	switch {
	case errors.Is(err, statebackup.ErrJournal), errors.Is(err, restore.ErrStuck):
		return refuse(err) // it is not known what is in DATA
	case err != nil:
		return refuseUnlessIO(err) // a full disk may pass
	}
	restoreTrial = restored.Mode == restore.Trial
	if restoreTrial {
		log.Info("restore: starting on the restored state (trial: no Docker actions until it passes)", "attempt", restored.Journal.Attempts)
		_ = notify.Status("restore trial")
		// A start that would be refused is not repeated by the service manager, so the old
		// state would never return: give up now and ask to be started again (exit 75).
		cfg.restorePassed = restorePassed.Store
		defer func() {
			if !restorePassed.Load() && serverExitCode(retErr) == exitConfig {
				if err := restore.GiveUp(cfg.Data, restored.Journal, agent.CleanText(retErr.Error(), 200)); err != nil {
					// The next start still counts this try: ask to be started again.
					log.Error("restore: the old state could not be asked for", "err", err.Error())
				}
				log.Error("restore: ServerDock does not start on the restored state; the old one is returned", "err", retErr.Error())
				retErr = errRestartForRollback
			}
		}()
	}
	// The process stops itself after the update's swap (exit 0; systemd restarts it).
	ctx, stopForUpdate := context.WithCancel(ctx)
	defer stopForUpdate()
	// The migration runs under its own deadline, the cap: at the cap SQLite is
	// interrupted, the transaction rolls back, the backup's temporary file goes, and
	// the server exits 78 (systemd must not restart it into the same wall). A stop
	// request (SIGTERM) ends it the same way, cleanly.
	storeOpts := cfg.storeOpts
	storeOpts.Status = func(s string) { _ = notify.Status(s) }
	// The trial's rollback snapshot replaces the pre-migrate backup (plan 0002 M7b step 8).
	storeOpts.SkipPreMigrateBackup = restoreTrial || update.SkipPreMigrateBackup(upd.State, version)
	migCtx, migCancel := context.WithTimeout(ctx, tune.MigrationCap)
	st, err := store.OpenWith(migCtx, cfg.Data, storeOpts)
	migCancel()
	hb.RunnerReturned()
	if err != nil {
		var mc *store.MigrationCanceled
		switch {
		case ctx.Err() != nil:
			log.Info("stopped while the database was starting; a migration in progress was rolled back", "err", err.Error())
			return nil
		case trial && store.IsRefusal(err):
			// A candidate whose database step is refused (a migration that breaks a
			// foreign key, a schema it does not know) would exit 78 and stay stopped in
			// its trial: roll back now, as a failed trial does, and restart into the
			// previous version (exit 75).
			log.Error("update: the candidate's database step was refused; rolling back to the previous version", "err", err.Error())
			if rerr := retryFullDisk(ctx, tune, notify, log, func() error { return update.Rollback(cfg.Data, upd.State) }); rerr != nil {
				return refuseUnlessIO(fmt.Errorf("update: the candidate's database step was refused (%v) and the rollback failed: %w", err, rerr))
			}
			return errRestartForRollback
		case errors.As(err, &mc) && errors.Is(err, context.DeadlineExceeded):
			msg := capMessage(tune.MigrationCap, mc)
			log.Error(msg)
			return refuse(errors.New(msg))
		}
		return err
	}
	defer st.Close()
	// bg holds the short-lived start-up goroutines that use the store or Docker (the
	// BuildKit sweep, the follow-up of interrupted backups). Every one ends with the
	// scheduler's context and is joined here, before the store's final close: a query
	// still running at Close keeps a connection open, and the last close then cannot
	// merge the write-ahead log (a clean stop must leave none).
	var bg sync.WaitGroup
	defer bg.Wait()
	cfg.hooks.event("migrated")
	// Plan 0066 E1: how long ServerDock was away is judged before this start writes
	// anything, or a second quick restart would not see the absence.
	proofsErr := deploy.EndStaleProofs(ctx, st, cfg.Data, time.Now())
	if proofsErr != nil {
		log.Warn("the proofs of missed pushes could not be ended, so nothing is caught up by itself after this start", "err", proofsErr.Error())
	}
	installID, err := loadInstallID(ctx, st)
	if err != nil {
		return err
	}
	// The master key seals TOTP seeds; creating it (or refusing to start without
	// it) belongs to this point of the startup order.
	// Plan 0033 D7: finish or undo an interrupted re-key before the key is read.
	if rec, rerr := recoverKeyFiles(ctx, st, cfg.Data, true, log); rerr != nil {
		return keyFilesError(rerr)
	} else if rec.Row == 5 {
		return refuse(errors.New(rec.Note))
	}
	box, keyCreated, err := secretbox.LoadOrCreate(ctx, cfg.Data, secretbox.SQLMeta{R: st.R, W: st.W}, func() (bool, error) {
		return secretbox.CiphertextsExist(ctx, st.R, secretbox.Columns())
	})
	if err != nil {
		return err
	}
	if keyCreated {
		log.Info("master key created", "path", secretbox.KeyPath(cfg.Data))
	}
	if lvl := os.Getenv("SERVERDOCK_TEST_PROXY_LOG_LEVEL"); lvl != "" && lvl != "WARN" && lvl != "ERROR" {
		// Test-only knob: a verbose proxy log is not for production use.
		log.Warn("SERVERDOCK_TEST_PROXY_LOG_LEVEL is set: the embedded proxy logs at a verbose level, which is for tests only", "level", lvl)
	}
	// The panel leaf is only needed when the proxy serves the panel.
	var panel *pki.Panel
	if cfg.Proxy {
		if panel, err = pki.EnsurePanelLeaf(pki.PanelOptions{Dir: filepath.Join(cfg.Data, "pki"), Hosts: cfg.PanelHosts, Log: log}); err != nil {
			return err
		}
		// Logged at every start; browsers show the same value in the certificate
		// details. It is never shown on an unauthenticated page.
		log.Info("panel certificate", "sha256", panel.Fingerprint, "expires", panel.NotAfter.UTC().Format(time.DateOnly), "file", panel.CertFile)
	}
	warnLegacyAgentToken(log, cfg.AgentTokenFile, os.Getenv("SD_AGENT_TOKEN"), cfg.Data)
	var mgr *pki.Manager
	if cfg.AgentListen != "" {
		var err error
		pkiDir := filepath.Join(cfg.Data, "pki")
		if !pki.HasCA(pkiDir) {
			// A new CA would orphan every enrolled server: refuse instead (plan 0028).
			if n, err := servers.CountEnrolled(ctx, st.R); err != nil {
				return err
			} else if n > 0 {
				return refuse(fmt.Errorf("the hub CA in %s is missing but %d server(s) are enrolled with it: restore DATA/pki from the state backup, or revoke those servers (serverdock servers revoke NAME, with ServerDock stopped) to start over with a new CA", pkiDir, n))
			}
		}
		mgr, err = pki.Open(pki.Options{Dir: pkiDir, SANs: cfg.AgentSANs, Log: log})
		if err != nil {
			return err
		}
		log.Info("hub CA ready; agents pin this fingerprint with --ca-fingerprint", "fingerprint", mgr.CAFingerprint())
	}
	// The setup token (server, no admin yet only): written at every start while
	// no admin exists. Only its path is logged, never the token.
	hasher := auth.NewHasher() // one per process: every password check shares its semaphore
	authStore := auth.NewStore(st, box, hasher, auth.Options{Log: log})
	setup, err := authStore.PrepareSetup(ctx)
	if err != nil {
		return err
	}
	if setup != nil {
		fp := ""
		if panel != nil {
			fp = panel.Fingerprint
		}
		_, port, _ := net.SplitHostPort(cfg.HTTPSListen)
		log.Info(auth.StartupNotice(*setup, fp, port))
	}
	auditLog, err := audit.New(st, log)
	if err != nil {
		return err
	}
	if err := auditLog.LogHead(ctx); err != nil {
		return fmt.Errorf("audit log: %w", err)
	}
	defer func() { _ = auditLog.Flush(context.WithoutCancel(ctx)) }()
	// The boundary of the password step's own audit action (plan 0016 D21): stored once,
	// before any listener is open, so no row of the new kind can precede it. If it cannot
	// be stored every auth.login row is read as an older record, which is the safe way.
	if err := audit.EnsureLoginSplit(ctx, st); err != nil {
		log.Warn("could not store the sign-in audit boundary; earlier sign-in records show as older records", "err", err.Error())
	}
	cfg.hooks.event("login-split")

	// Open every listener first, so a failure leaves nothing half-started.
	var opened []io.Closer
	started := false
	defer func() {
		if !started {
			for _, c := range opened {
				_ = c.Close()
			}
		}
	}()
	addrs := serverAddrs{}
	rawControl, err := listenPrivateSocket(cfg.ControlSocket)
	if err != nil {
		return fmt.Errorf("--control-socket: %w", err)
	}
	// 256 connections in total; no per-IP cap here, because every connection
	// comes from our own Caddy.
	ln := limits.NewListener(rawControl, controlMaxConns, 0, nil)
	opened = append(opened, ln)
	addrs.Control = cfg.ControlSocket
	var agentLn, debugLn net.Listener
	if mgr != nil {
		raw, err := net.Listen("tcp", cfg.AgentListen)
		if err != nil {
			return fmt.Errorf("listen agent: %w", err)
		}
		opened = append(opened, raw)
		// Caps apply to the raw TCP connection, before any TLS work: 64 in total
		// and 4 per client IP (a connection over the cap is closed in Accept).
		// The agent listener asks for a client certificate (an enrolled server's identity,
		// verified by the hub, not the TLS layer, so a refusal is an honest 401). The panel's
		// listeners never do.
		agentLn = tls.NewListener(limits.NewListener(raw, agentMaxConns, agentMaxConnsPerIP, nil), mgr.ServerTLSConfig())
		addrs.Agent, addrs.CAFingerprint = raw.Addr().String(), mgr.CAFingerprint()
	}
	if cfg.DebugSocket != "" {
		if debugLn, err = listenPrivateSocket(cfg.DebugSocket); err != nil {
			return fmt.Errorf("--debug-socket: %w", err)
		}
		opened = append(opened, debugLn)
		addrs.Debug = cfg.DebugSocket
		log.Warn("debug socket enabled", "path", cfg.DebugSocket)
	}

	// cpCtx bounds the control plane (HTTP servers); it outlives the agent.
	// A retried server sync that is running is waited for, after its context has ended.
	waitSyncs := func() {}
	defer func() { waitSyncs() }()
	cpCtx, cpCancel := context.WithCancel(context.Background())
	defer cpCancel()
	// The agent, and Caddy with it, ends with ctx. With a terminal open it waits a moment
	// first, so that the page still hears that ServerDock restarts.
	terminals := &terminal.Registry{}
	agentCtx, agentCancel := context.WithCancel(context.WithoutCancel(ctx))
	defer agentCancel()
	defer context.AfterFunc(ctx, func() {
		if terminals.Open() > 0 {
			time.Sleep(terminalNoticeGrace)
		}
		agentCancel()
	})()

	maxSessions := cfg.AgentMaxSessions
	if maxSessions <= 0 {
		maxSessions = hub.DefaultMaxSessions
	}
	// Enrolled servers (plan 0028): the registry is always there (servers.list works with
	// the listener off); certificates and enrollment need the hub CA.
	serverReg := &servers.Registry{DB: st, Audit: auditLog}
	// The sync of an enrolled server runs on its session's hello goroutine (plan 0031 D6); the
	// hooks and the takeover signals are late-bound because they need the runner's locks and the
	// alert engine.
	var serverSync atomic.Pointer[deploy.ServerSync]
	var previewsLate atomic.Pointer[previews.Previews] // set below, for OnSynced
	hubOpts := []hub.Option{hub.WithMaxSessions(maxSessions), hub.WithLocalVersion(version)}
	if mgr != nil {
		serverReg.Signer = mgr // only a real CA: a nil *pki.Manager in the interface would not be nil
		hubOpts = append(hubOpts, hub.WithRegistry(serverReg, mgr), hub.WithSignals(func(sg hub.Signal) {
			if ss := serverSync.Load(); ss != nil {
				ss.SignalAlert(sg)
			}
		}))
	}
	// trialDone is closed when no update trial is pending (at once outside a trial): nothing acts
	// on Docker or on an enrolled server until then. A sync waits for it before it takes a slot.
	trialDone := make(chan struct{})
	if !trial && !restoreTrial { // a trial closes it when it passes (below)
		close(trialDone)
	}
	hubOpts = append(hubOpts, hub.WithHooks(hub.Hooks{
		Ready: trialDone, // nothing acts on a server during an update trial
		OnAttach: func(ctx context.Context, s *hub.Session) {
			if ss := serverSync.Load(); ss != nil {
				ss.OnAttach(ctx, s)
			}
		},
		OnDetach: func(s *hub.Session) {
			if ss := serverSync.Load(); ss != nil {
				ss.OnDetach(s)
			}
		},
	}))
	h := hub.New(cpCtx, log, hubOpts...)
	lim := api.NewLimits(nil)
	docker := dockerapi.New(cfg.DockerSocket)
	defer docker.Close()
	agentcmd.LogDockerVersion(ctx, docker, log)
	// The proxy's route applier: RunLocal starts it (the panel alone), and the
	// proxy_apply op adds app routes on top of it later.
	var applier *proxy.Applier // created after the domains are read (below): its base config carries them
	// One list of ServerDock's own ports, shared by the agent's proxy_apply and
	// the service actions: an app may never be exposed on one of them.
	reserved := cfg.reservedPorts()
	appNet, err := recordAppSubnet(ctx, st, docker, installID, cfg.AppSubnet, log)
	if err != nil {
		return err
	}
	// Bind mounts are off unless --bind-root names a directory (plan 0005 step 8): with
	// no roots the rules refuse every source. The agent asks them for one check per
	// create (Docker's data root is read once), and the control plane uses the same
	// rules at save and at the check stage.
	binds, bindWarnings, err := bindRules(cfg, docker, log)
	if err != nil {
		return err
	}
	// The app side talks to the local agent over its hub session. Routes is the
	// only code that sends proxy_apply; Booter runs network_ensure and then Sync
	// once the panel is up (below), and lazily again from the actions.
	// The ops resolver (plan 0031 D6): this server's ops are its in-process session, as before;
	// an enrolled server's are bound to one session and wait for its sync.
	resolver := deploy.NewResolver(deploy.ResolverConfig{Hub: h, Servers: serverReg, Log: log})
	opsClient := agentops.NewClient(resolver.LocalCaller())
	routes := deploy.NewRoutes(st, opsClient, log)
	// The job scheduler (plan 0004 step 8a): built here, wired to the registry's
	// session revoke below (so a revoked session's queued jobs end cancelled) and
	// started further down. It dispatches nothing until its start gate opens:
	// the reconciler opens it after its first resync (plan 0004 step 10).
	// runner and rec are set below, before the scheduler runs; a finished job asks the
	// reconciler for the per-service resync of its service.
	processStart := time.Now()
	jobStore := jobs.NewStore(st, nil)
	var runner *deploy.Runner
	var rec *deploy.Reconciler
	var sysInv *actions.SystemInvoker     // set below, before the scheduler runs
	var maint *maintenance                // set below, before the scheduler runs
	var restartWatch *deploy.RestartWatch // set below, before the scheduler runs (plan 0023)
	var hostUpd *hostupdate.Deps          // set below, before the scheduler runs (plan 0030)
	var hostJobs *hostpanel.Deps          // set below, before the scheduler runs (plan 0049)
	var secur *security.Deps              // set below, before the scheduler runs (plan 0059)
	var appDeps *appdeps.Deps             // as secur (plan 0061)
	gate := &writeGate{}
	// Builds (plan 0007): the builder, the GitHub App and the webhook verifier.
	builds := newBuildWiring(st, box, docker, installID, log)
	// Previews (plan 0045): one set of hooks for the runner and the builds, filled by 45-B.
	previewHooks := &deploy.PreviewHooks{Build: builds.engine.PreviewBuild}
	builds.engine.Preview = previewHooks
	var backupRunner *backup.Runner // set below, before the scheduler runs (plan 0008)
	tr := newTracks()               // plan 0042; wired below, before the scheduler runs
	// The S3 dialer of the backups (plan 0008): the outbound-URL rule on every dial.
	s3Dial := s3Dialer(st, docker)
	if cfg.AllowedFolders, err = checks.ReadHostFolders(checks.OSFS{}, 0); err != nil {
		log.Warn("the backup folders allowed in the dashboard are left out", "err", err.Error())
	}
	dirs, err := backupDirs(cfg, docker, binds)
	if err != nil {
		return err
	}
	for _, u := range dirs.Unusable {
		log.Warn("a --backup-root is left out until the next start", "root", u.Root, "reason", u.Reason)
	}
	var adoptRun *adopt.Runner     // made with the actions; the jobs run only after that
	var alertEngine *alerts.Engine // made below; a job that ends and the people actions raise through it
	// Plan 0046: one app is settled by the resync of the server it is on.
	resyncApp := func(server string, service int64) {
		if server == "" {
			rec.ResyncService(service)
		} else if ss := serverSync.Load(); ss != nil {
			bg.Go(func() { ss.AfterJob(context.Background(), server, service) })
		}
	}
	var webRestore *restore.Web      // made with the actions; the jobs run only after that
	var moveSched deploy.MoveCleaner // the scheduler, for the delete of a failed move's new app
	// Set below, once the loads exist; no job runs before.
	jobEndedLoads, sweepLoads := func() {}, func(context.Context) {}
	sched, err := jobs.NewScheduler(jobs.Config{Store: jobStore, Log: log, Run: func(ctx context.Context, j jobs.Job) error {
		switch j.Kind {
		case jobs.KindHousekeeping:
			sweepLoads(ctx)
			return maint.runHousekeeping(ctx)
		case jobs.KindUpdate:
			return maint.upd.run(ctx, j)
		case jobs.KindStateRestore:
			return webRestore.Run(ctx, j)
		case jobs.KindRestartCheck:
			return restartWatch.RunJob(ctx, j)
		case jobs.KindHostUpdate:
			return hostUpd.RunJob(ctx, j)
		case jobs.KindHostJob:
			return hostJobs.RunJob(ctx, j)
		case jobs.KindServerOffline:
			return serverSync.Load().RunOfflineCheck(ctx, j)
		case jobs.KindSecurityCheck:
			return secur.Run(ctx, j)
		case jobs.KindDepsCheck:
			return appDeps.Run(ctx, j)
		}
		if jobs.IsSystemKind(j.Kind) {
			return runSystemJob(ctx, sysInv, j)
		}
		switch j.Kind {
		case jobs.KindBuild:
			if j.Actor.Kind == string(actions.KindSystem) { // a preview's build (plan 0045)
				return runner.Run(ctx, j)
			}
			return builds.engine.Run(ctx, j)
		case jobs.KindBackup, jobs.KindRestore, jobs.KindDatabaseLoad, jobs.KindBackupScheduled, jobs.KindRestoreTest, jobs.KindRestoreTestScheduled:
			return backupRunner.Run(ctx, j)
		case jobs.KindVolumeBackup, jobs.KindVolumeBackupScheduled, jobs.KindVolumeRestore, jobs.KindVolumeLoad:
			return tr.VolumeJobs(ctx, j)
		case jobs.KindAdopt, jobs.KindAdoptReturn:
			return adoptRun.Run(ctx, j)
		}
		return runner.Run(ctx, j)
	},
		OnDone: func(j jobs.Job) {
			builds.engine.DeployDone(j) // a build's final commit status (non-blocking)
			// Previews are told after the resync below, also of a job that will be retried or
			// that a shutdown stopped; the hook must not block.
			defer func() {
				if previewHooks.JobDone != nil {
					previewHooks.JobDone(j)
				}
			}()
			if j.Kind == jobs.KindHostUpdate && secur != nil {
				secur.AfterUpdates(context.WithoutCancel(ctx)) // plan 0059 D5
			}
			if j.Kind == jobs.KindDeploy && appDeps != nil {
				appDeps.AfterDeploy(context.WithoutCancel(ctx), j.ID) // plan 0061 D2: it only queues
			}
			if j.Kind == jobs.KindAdoptReturn {
				sendAdoptionAlerts(context.WithoutCancel(ctx), alertEngine, log)
			}
			// Plan 0046: a move's job ends for two apps.
			if err := deploy.SettleMoves(context.WithoutCancel(ctx), st, moveSched, j.ID, time.Now()); err != nil {
				log.Warn("a failed move could not be settled", "job", j.ID, "err", err.Error())
			}
			if err := deploy.RecordMove(context.WithoutCancel(ctx), st, auditLog, j.ID, false); err != nil {
				log.Warn("the audit log could not be written for a move", "job", j.ID, "err", err.Error())
			}
			moved, err := deploy.MoveAppsOfJob(context.Background(), st, j.ID)
			if err != nil {
				log.Warn("the apps of a finished move could not be read; the next resync settles them", "job", j.ID, "err", err.Error())
			}
			for _, a := range moved {
				resyncApp(a.Server, a.Service)
			}
			if len(moved) > 0 && tr.Hooks.MoveSettle != nil {
				bg.Go(func() { tr.Hooks.MoveSettle(cpCtx) })
			}
			// Plan 0057: the file of a load goes with its job, however that ended.
			if j.Kind == jobs.KindDatabaseLoad || j.Kind == jobs.KindVolumeLoad {
				jobEndedLoads()
			}
			svc := deploy.ServiceOfJob(j)
			if runner == nil {
				rec.ResyncService(svc)
				return
			}
			// A remote service is settled by its own server's resync. Only a missing row means
			// this server; a read error settles nothing here (the next resync does).
			switch srv, err := runner.ServiceServer(context.Background(), svc); {
			case err != nil:
				log.Warn("a finished job's server could not be read; its service is not settled now", "job", j.ID, "err", agent.CleanText(err.Error(), 120))
			case srv.Local:
				rec.ResyncService(svc)
				if j.Kind == jobs.KindServiceDelete {
					// Plan 0046: what a failed move left here is queued again, also while the
					// events stream stays up and so no full resync asks.
					cleanupLaterHere(context.Background(), jobStore, rec, j.ID, svc, func() (bool, error) {
						if cpCtx.Err() != nil {
							return false, nil
						}
						return deploy.RetryMoveCleanup(cpCtx, st, moveSched, "")
					}, log)
				}
			case j.Kind == jobs.KindServiceDelete:
				// Plan 0046: what a failed move left is queued again after the server's next good
				// sync (OnSynced), which nothing else would ask for while its agent stays connected.
				if ss := serverSync.Load(); ss != nil {
					askAfterDelete(context.Background(), jobStore, ss, j.ID, srv.Name)
				}
			case settledAfterJob(j.Kind):
				// Plan 0052: a Stop or Start that never reached its run is settled by the server's resync.
				// Plan 0042 B7. Only now: while the job's row says running, a resync starts nothing
				// of its service. Deploys do this at their own end.
				if ss := serverSync.Load(); ss != nil {
					bg.Go(func() { ss.AfterJob(context.Background(), srv.Name, svc) })
				}
			}
		}})
	if err != nil {
		return err
	}
	moveSched = deploy.MoveCleaner{Scheduler: sched, LogRoot: filepath.Join(cfg.Data, "deploy-logs"), Ready: func(server string) bool {
		return server == "" || resolver.Check(cpCtx, deploy.RemoteServer(server)) == nil
	}}
	// The domain part of the routes (plan 0006): on only with the embedded proxy.
	domStore := domainstore.New(st, box)
	// Plan 0027: the one-way move of per-domain uploads into stored certificates. It needs the
	// master key (loaded above, which already refused to start without the right one) and runs
	// before the proxy starts, so before the boot put pass.
	if err := moveLegacyCertificates(ctx, domStore, auditLog, log); err != nil {
		return err
	}
	wireDomainJobs(domStore, jobStore, sched)
	if cfg.Proxy {
		if err := routes.SetDomains(domainConfig(st, domStore, opsClient, sched, cfg)); err != nil {
			return err
		}
	}
	// Settle the jobs a previous process left running (database only, before the
	// scheduler can start anything), so none holds its service's lock key forever.
	// Services whose job was cut off are looked at again after their grace time (read before
	// the jobs are settled).
	lateLooks, err := deploy.InterruptedStops(ctx, st, sched.BootID())
	if err != nil {
		return fmt.Errorf("reading the interrupted jobs: %w", err)
	}
	if n, err := deploy.ResolveInterrupted(ctx, st, sched.BootID(), time.Now(), auditLog); err != nil {
		return fmt.Errorf("resolving interrupted jobs: %w", err)
	} else if n > 0 {
		log.Warn("jobs interrupted by the last stop were settled", "jobs", n)
	}
	// Plan 0046: after a state restore, before anything can start an app.
	if n, err := deploy.HoldRestored(ctx, st, time.Now()); err != nil {
		return fmt.Errorf("holding the restored apps: %w", err)
	} else if n > 0 {
		log.Info("apps of the restored state wait until they are seen running or confirmed", "apps", n)
	}
	if n, err := deploy.SettleAutoUpdateMarkers(ctx, st, time.Now()); err != nil {
		return fmt.Errorf("settling automatic updates: %w", err)
	} else if n > 0 {
		log.Warn("automatic updates interrupted by the last stop were settled", "updates", n)
	}
	// Plan 0046: a move that the last stop cut ends here; its new app's delete waits for the scheduler.
	// The apps are not resynced here: the first sync does that.
	if _, err := deploy.SettleLostMoves(ctx, st, moveSched, auditLog, time.Now()); err != nil {
		log.Warn("a cut-off move could not be settled", "err", err.Error())
	}
	if err := deploy.SettleMoves(ctx, st, moveSched, 0, time.Now()); err != nil {
		log.Warn("a cut-off move could not be settled", "err", err.Error())
	}
	cfg.hooks.event("resolved")
	// panelUp is closed once the local agent has loaded the panel: the Booter does
	// not start (or join) a run before that, whether it is the start-up run or a
	// lazy one from an action that arrives early on the control socket.
	panelUp := make(chan struct{})
	booter := deploy.NewBooter(deploy.BootConfig{Instance: installID, AppNet: appNet, Net: opsClient, Routes: routes, SyncRoutes: cfg.Proxy, PanelUp: panelUp,
		// The first container list belongs to the reconciler; the Booter only asks for it.
		Sync: func(ctx context.Context) error { return rec.EnsureSynced(ctx) }, Log: log})
	// The action registry behind the REST handler: built-ins and the session-only
	// auth actions, never auth.admin_reset. The one-time system invoker is
	// deliberately not taken here, and the api package never receives it.
	// The engine's version and the host's totals (plan 0005 steps 10 and 11): read on every
	// events (re)connect, kept in memory, and the one place the limits are checked against.
	// oom turns the stream's oom events into services.last_oom_at (the reconciler) and
	// answers the health gate (the runner).
	engine := deploy.NewEngine(deploy.EngineConfig{DB: st, Read: docker.Facts, Log: log})
	oom := deploy.NewOOMTracker(nil)
	deps := actions.Deps{Version: version, Started: time.Now(), Audit: auditLog, Docker: docker, Engine: engine, DB: st.R,
		// What the start worked out about the bind roots (read once, kept in memory): system.docker shows it.
		BindFacts: func() actions.BindFacts { return actions.BindFacts{Enabled: binds.On(), Warnings: bindWarnings} }}
	if panel != nil {
		deps.PanelCert = func() actions.PanelCert {
			return actions.PanelCert{Fingerprint: panel.Fingerprint, Created: panel.NotBefore, NotAfter: panel.NotAfter,
				RenewSoon: time.Until(panel.NotAfter) < pki.PanelRenewBefore}
		}
	}
	reg := newServerRegistry(auditLog, log, deps, authStore, auth.ActionDeps{Hasher: hasher, PasswordGate: lim.AccountPassword, Jobs: sched, PersonJobs: sched, OnPromoted: func(id int64, name string) { promotedAlert(alertEngine)(id, name) }, OnReenrolled: routes.ReenrolledOn, OnReenrollBegun: routes.ReenrollBegun, PanelDomain: routes.PanelDomain})
	registerLifecycleAction(reg, st)
	if cfg.hooks.Registry != nil {
		cfg.hooks.Registry(reg)
	}
	// M7b: state backups, the housekeeping job and the self-update (plan 0010).
	reg.SetWriteGate(gate.Closed)
	maint = &maintenance{data: cfg.Data, version: version, st: st, jobs: jobStore, sched: sched, log: log, now: time.Now, boot: upd, markDone: cfg.hooks.MarkDone, box: box, backupRoots: dirs.Unusable, bindRoots: binds.Unusable(), portProblems: routes.PortProblems, missed: builds.engine.MissedNotice, started: processStart}
	maint.upd = &updater{Data: cfg.Data, Version: version, Floor: floor, BaseURL: cfg.ReleaseBaseURL, HTTP: cfg.update.HTTP, Keys: cfg.update.Keys,
		RootKeys: cfg.update.RootKeys, DB: st, Jobs: jobStore, Sched: sched, Gate: gate, Exit: stopForUpdate, Log: log,
		SelfCheck: cfg.update.SelfCheck, Wait: cfg.update.Wait, Poll: cfg.update.Poll, OnDeferred: maint.noteDeferred,
		FreeSpace: cfg.update.FreeSpace, beforeSnapshot: cfg.update.BeforeSnapshot, GOOS: cfg.update.GOOS, GOARCH: cfg.update.GOARCH}
	if maint.upd.Keys == nil {
		maint.upd.Keys = release.ProductionKeys
	}
	if maint.upd.RootKeys == "" {
		maint.upd.RootKeys = instKeys
	}
	if maint.upd.HTTP == nil {
		maint.upd.HTTP = newReleaseClient()
	}
	maint.register(reg)
	// The Settings home's status lines (plan 0027 D5): stored values only, one statfs, no network.
	settingssum.Register(reg, settingssum.Deps{DB: st, Log: log, Maintenance: maint.statusRaw, Disk: func() (uint64, uint64, bool) {
		total, free, err := checks.OSFS{}.DiskSize(cfg.Data)
		return total, free, err == nil
	}})
	// Environment variables and registry credentials (plan 0005 steps 5 to 7): the
	// actions, the resolver the runner asks for each pull, and the redactor of every
	// text a deploy records. All of them decrypt per call and cache nothing.
	secrets := &deploy.Secrets{DB: st, Box: box}
	registries := &deploy.RegistryResolver{DB: st, Box: box, AllowLoopback: cfg.AllowLoopbackRegistry}
	deploy.RegisterEnvActions(reg, deploy.EnvDeps{DB: st, Box: box, Log: log, Codes: authStore})
	deploy.RegisterRegistryActions(reg, deploy.RegistryDeps{Resolver: registries, Log: log, Servers: serverReg})
	// Notifications and alerts (plan 0011 step 2): channels sealed with the master key,
	// sends dialled through netpolicy, alerts raised where the facts arrive (no timer).
	notifyStore := newNotifyStore(st, box, docker, version, log)
	notifych.Register(reg, notifyStore)
	alertEngine = &alerts.Engine{DB: st, Sender: notifyStore, Log: log, Host: hostTotals(engine), Install: installID}
	// A change that weakens alert delivery is announced loudly first (plan 0018 E18).
	notifyStore.Announce = alertEngine.Announce
	maint.announce = alertEngine.Announce
	alerts.Register(reg, st)
	defer alertEngine.Close()
	// Auto-update (plan 0021): one hub for the policy actions, the daily check, the job
	// and the outcome recorder: where they send alerts and write system audit rows.
	autoHub := &autoupdate.Hub{Audit: auditLog, Log: log, Notify: autoUpdateNotifier(alertEngine)}
	var domainCheck deploy.DomainChecker // domains.check needs the embedded proxy: it asks the :80 handler's answer
	if cfg.Proxy {
		domainCheck = domainChecker(cfg, st, docker)
	}
	deploy.RegisterSystemChecks(reg, deploy.SystemChecksDeps{FS: checks.OSFS{}, Data: cfg.Data, Supervised: cfg.supervised})
	// system.host reads the host CPU figure from the metrics collector, which is built
	// below (plan 0017 D2); the closure reads the variable when asked, never earlier.
	var collector *metrics.Collector
	deploy.RegisterSystemHost(reg, deploy.SystemHostDeps{FS: checks.OSFS{}, Data: cfg.Data, InContainer: checks.RunningInContainer(checks.OSFS{}),
		HostCPU: func() (float64, time.Duration, bool) {
			if collector == nil {
				return 0, 0, false
			}
			return collector.HostCPU()
		}})
	deploy.RegisterActivityRecent(reg, deploy.ActivityDeps{DB: st})
	builds.engine.Jobs, builds.engine.PanelDomain = sched, routes.PanelDomain
	// builds.sweep(schedCtx) (a Docker stop of a BuildKit container left running) waits for
	// the end of an update trial, with the scheduler below: no Docker action in a trial.
	github.RegisterActions(reg, builds.github)
	// ShieldDock (plan 0015 Phase 1): host checks, the panel IP allowlist, alert episodes.
	shieldDeps := newShield(ctx, &cfg, st, auditLog, log, shieldNotifier(alertEngine), func() string {
		if hostJobs == nil {
			return ""
		}
		return hostJobs.FirewallState()
	})
	var guardSync atomic.Pointer[deploy.GuardDeps] // plan 0040, set below
	shieldDeps.AppProtection = func(ctx context.Context) string {
		if g := guardSync.Load(); g != nil {
			return g.AppProtection(ctx)
		}
		return "not_available"
	}
	shield.Register(reg, shieldDeps)
	// The daily digest (plan 0018 N-2) rides the housekeeping job: no timer of its own.
	maint.shieldDigest = shieldDigestTask(shieldDeps, alertEngine)
	// The scheduled jobs of the apps (plan 0037): one timer, armed only while a job is on. It
	// gets its runner below, once that exists.
	taskEnded := func(ev deploy.TaskEvent) {
		id := ev.Service
		if ev.Kind == deploy.TaskCron {
			id = ev.Cron
		}
		alertEngine.TaskFinished(deploy.TaskAlertKey(ev.Kind, id), ev.Service, ev.Name, ev.Reason, ev.Failed)
	}
	cronJobs := deploy.NewCron(deploy.CronConfig{Resolver: resolver, OnTask: taskEnded, Log: log})
	dnsSide := &deploy.DNS{DB: st, Box: box, Log: log, Now: time.Now, Install: installID, Notice: alertEngine.Notice, Resolve: alertEngine.Resolve, Servers: resolver, Life: cpCtx} // plan 0041
	// A hold after a restore with nothing to protect ends here; one that stands raises its alert.
	if err := dnsSide.AtStart(ctx); err != nil {
		log.Warn("the Cloudflare hold could not be checked", "err", err.Error())
	}
	var trackLocks *deploy.ServiceLocks // set below, with the runner's
	var liveLogs *deploy.LiveLogs       // made below; a terminal asks it which container to open
	// The files of "Load data" (plan 0057). The first reading of a dump asks the database, so
	// it is the backup runner's.
	dockerFree := func(ctx context.Context) (uint64, error) {
		root, err := docker.DataRoot(ctx)
		if err != nil {
			return 0, err
		}
		return agentupgrade.FreeBytes(root)
	}
	loadStore := loads.New(loads.Config{DB: st, Dir: filepath.Join(cfg.Data, "loads"), Free: agentupgrade.FreeBytes, Log: log,
		Docker: func(ctx context.Context) (uint64, bool, error) {
			free, err := dockerFree(ctx)
			if err != nil {
				return 0, false, err
			}
			root, err := docker.DataRoot(ctx)
			if err != nil {
				return 0, false, err
			}
			same, err := agentupgrade.SameDisk(cfg.Data, root)
			return free, same, err
		},
		Analyze: func(ctx context.Context, l loads.Load, path string) (string, any, error) {
			if l.Kind == loads.Volume {
				return tr.AnalyzeFiles(ctx, l, path)
			}
			return backupRunner.Analyze(ctx, l, path)
		}})
	// Plan 0047: what takes a person's access away ends their terminals at once.
	authStore.OnRevoked(func(r auth.Revoked) {
		loadStore.Revoked(r)
		terminals.EndFor(terminal.Of{Session: r.Session, User: r.User, ExceptSession: r.Except}, terminal.SignedOut)
	})
	authStore.CancelsJobs(sched)
	routes.CancelJobs = sched
	routes.SessionsEnded = func(keep string) {
		terminals.EndFor(terminal.Of{All: true, ExceptSession: keep}, terminal.SignedOut)
	}
	tr.DockerFree = dockerFree
	tr.wire(trackDeps{Stopping: ctx, DB: st, Box: box, Ops: opsClient, Jobs: sched, Reg: reg, Instance: installID, Log: log, S3Dial: s3Dial, Dirs: dirs, Refresh: authStore,
		OpenWrapped: func(aad string, ct []byte) ([]byte, error) { return secretbox.OpenBackup(cfg.Data, box, aad, ct) },
		Runner:      func() *deploy.Runner { return runner }, Locks: func() *deploy.ServiceLocks { return trackLocks },
		VolumeAlert: alertEngine.VolumeCopyFinished,
		Auth:        authStore, Hub: h, Terminals: terminals, Alerts: alertEngine, PanelHosts: cfg.PanelHosts, DockerRoot: docker.DataRoot, Outbound: notifyPolicy(st, docker),
		Loads:    loadStore,
		LiveLogs: func() *deploy.LiveLogs { return liveLogs }})
	proxy.SetDNS01(dnsSide) // the DNS checks of this server's certificates
	builds.engine.Servers = resolver
	previewKit := &deploy.PreviewKit{}
	var nets *deploy.Nets // made below, once the servers can be reached
	deploy.RegisterServiceActions(reg, deploy.ServiceDeps{Audit: auditLog, NetLook: func(ctx context.Context, server string) (agentops.NetworkSweepResult, error) {
		return nets.Look(ctx, server)
	}, ResyncApp: resyncApp, PreviewKit: previewKit, TemplateResets: templates.Resets(catalogfiles.FS), Hooks: tr.Hooks, DNS: dnsSide, Builds: builds.engine, Cron: cronJobs,
		DB: st, Routes: routes, Check: domainCheck, DomainStore: domStore, Boot: booter.Run, NoProxy: !cfg.Proxy, Policy: cfg.policyOptions(), ReservedPorts: reserved, Box: box,
		Exposure: opsClient, Binds: binds, Containers: opsClient, Images: opsClient, Host: engine, Jobs: sched, StreamUp: func() bool { return rec.Up() }, Kick: func() { rec.Kick() }, PanelAddrs: panelAddrs(cfg.HTTPSListen), Log: log, AutoUpdate: autoHub, ResolveAlert: alertEngine.Resolve, Gate: resolver, Servers: lateServers{&serverSync}, LogRoot: filepath.Join(cfg.Data, "deploy-logs"),
	})
	// "serverdock up" (plan 0044): the archives wait in DATA/uploads for their builds.
	ups := uploads.New(uploads.Config{Dir: filepath.Join(cfg.Data, "uploads"), Free: uploads.LowestFree(agentupgrade.FreeBytes, docker.DataRoot), InUse: deploy.UploadsInUse(st), Log: log})
	deploy.RegisterMissedPushes(reg, builds.engine) // plan 0066
	builds.engine.Started = processStart
	builds.engine.NoCatchUp = proofsErr != nil
	builds.engine.Again = func(ctx context.Context, at time.Time) error {
		err := jobStore.QueueAt(ctx, jobs.KindMissedPushes, at)
		sched.Notify()
		return err
	}
	builds.engine.Uploads = ups
	builds.engine.RegisterUploads(reg, ups)
	builds.engine.RegisterImageHooks(reg, func(a alerts.Alert) { // plan 0045: CI deploys
		alertEngine.Raise(a)
		alertEngine.Resolve(a.Key) // a notice, not a standing problem
	})
	// Compose stacks (plan 0008): compose.deploy calls the service actions above as the same actor.
	compose.Register(reg, compose.Deps{Registry: reg, DB: st, Box: box, ReservedPorts: reserved})
	deploy.RegisterPreviewGuard(reg, st) // plan 0045: previews and the servers of forks
	// Previews (plan 0045): their event and the preview hooks call Settle.
	previewRows := &previews.Previews{Ctx: ctx, DB: st, Jobs: sched, Kit: previewKit, Box: box, Log: log, Resolve: alertEngine.Resolve,
		Status: builds.engine.SendPreviewStatus, Caches: builds.builder,
		Images: docker,
		// backupRunner is made below: it is looked at when a copy is asked for.
		ReadFile: builds.engine.ReadPreviewFile,
		CopyData: func(ctx context.Context, source, target, id int64, begin func() error) error {
			return backupRunner.CopyInto(ctx, source, target, id, begin)
		},
		NewestBackup: func(ctx context.Context, source int64) (int64, error) {
			return backupRunner.NewestReadBack(ctx, source)
		},
		HostMemory: func() int64 {
			n, _ := memTotal()
			return int64(n)
		},
		PanelDockerID: func(ctx context.Context) (string, error) {
			f, err := docker.Facts(ctx)
			return f.ID, err
		},
		Alert: func(key, title, detail string) {
			alertEngine.Raise(alerts.Alert{Key: key, Kind: alerts.KindTaskFailed, Title: title, Detail: detail})
		}}
	previewRows.Hooks(previewHooks)
	previewsLate.Store(previewRows)
	previews.Register(reg, previews.Deps{DB: st, Box: box, Log: log, Settle: previewRows.Settle,
		Installation: builds.github.InstallationFor, PanelDockerID: previewRows.PanelDockerID,
		HostMemory: func() int64 {
			n, _ := memTotal()
			return int64(n)
		}})
	// Previews that a restart or an earlier day left behind (the scheduler has not started).
	previewRows.Boot(ctx)
	// Templates and adoption (plan 0044): their actions.
	templateWork := templates.NewBackground()
	defer templateWork.Stop() // before the store's close
	templateDeps := templates.Deps{Deps: compose.Deps{Registry: reg, DB: st, Box: box, ReservedPorts: reserved}, Files: catalogfiles.FS,
		Password: opsClient.AppPassword, Background: templateWork}
	templateDeployed := templates.Register(reg, templateDeps)
	adoptDeps := adopt.Deps{DB: st, Log: log, Ops: opsClient, Policy: cfg.policyOptions(), Auth: registries.ForPull, Instance: installID, Host: engine,
		Free: func(ctx context.Context) (uint64, error) {
			dir, err := docker.DataRoot(ctx)
			if err != nil {
				return 0, err
			}
			return agentupgrade.FreeBytes(dir)
		},
		Box: box, Jobs: jobStore, Notify: sched.Notify, Refresh: authStore, Data: cfg.Data, Audit: auditLog,
		Flagged: func() { sched.CancelFlagged(cpCtx) },
		Resolve: alertEngine.Resolve}
	adopt.Register(reg, adoptDeps)
	adoptRun = adopt.RegisterStart(reg, adoptDeps)
	// One-click databases (plan 0008): services made from pinned templates, through the same actions.
	databases.Register(reg, databases.Deps{DB: st, Registry: reg})
	databases.RegisterRegistration(reg, databases.Deps{DB: st, Registry: reg, Open: func(ctx context.Context, service int64) (bool, error) {
		return runner.DatabaseOpen(ctx, service)
	}})
	// Database backups (plan 0008): the actions, and the runner of the backup jobs. Locks is
	// the deploy runner's, set below once it exists.
	backupDeps := &backup.Deps{DB: st, Box: box, Ops: opsClient, Jobs: sched, S3Dial: s3Dial, Dirs: dirs, Refresh: authStore, Log: log, OnFinished: alertEngine.BackupFinished,
		OnTested: alertEngine.RestoreTestFinished, HoldDatabase: routes.HoldDatabase, MemAvailable: memAvailable, MemTotal: memTotal,
		OpenWrapped: func(aad string, ct []byte) ([]byte, error) { return secretbox.OpenBackup(cfg.Data, box, aad, ct) }}
	backupDeps.Replacing, backupDeps.Restored = templates.Restoring(templateDeps)
	lowest := uploads.LowestFree(agentupgrade.FreeBytes, docker.DataRoot)
	backupDeps.FreeDisk = func() (uint64, error) { return lowest(cfg.Data) }
	jobEndedLoads = loadStore.JobEnded
	sweepLoads = func(ctx context.Context) {
		if err := loadStore.Sweep(ctx); err != nil {
			log.Warn("an ended load could not be cleared away", "err", err.Error())
		}
	}
	loadStore.Register(reg, func(ctx context.Context, service int64, volume string) error {
		return tr.LoadTarget(ctx, service, volume)
	})
	backupDeps.Loads = loadStore
	backupDeps.DockerFree = dockerFree
	backupDeps.Stopping, backupDeps.CheckSignIn = ctx, routes.CheckSignIn
	backupRunner = backup.Register(reg, backupDeps)
	// The one system invoker serves the job runner (it runs each job as the actor that
	// queued it) and the reconciler (its two system-only actions).
	inv := reg.SystemInvoker()
	sysInv = inv
	adoptRun.SetInvoker(inv)
	if dnsSide != nil {
		dnsSide.Moves = func(ctx context.Context, name string) error {
			raw, err := json.Marshal(deploy.MovesIn{Name: name})
			if err != nil {
				return err
			}
			_, err = inv.Invoke(ctx, "domains.finish_moves", raw, actions.Options{})
			return err
		}
	}
	// Plan 0020: state archives are copied to this target; Getting started reads the first service.
	maint.offsite = backupOffsite{d: backupDeps}
	maint.panelDomain = routes.PanelDomain
	maint.firstService = func(ctx context.Context) (string, string, bool) {
		res, err := inv.Invoke(ctx, "services.list", json.RawMessage(`{}`), actions.Options{})
		if err != nil {
			return "", "", false
		}
		out, ok := res.Out.(deploy.ServicesOut)
		if !ok || len(out.Services) == 0 {
			return "", "", false
		}
		return out.Services[0].Service, out.Services[0].State, true
	}
	builds.engine.Inv, builds.engine.Refresh = inv, authStore
	backupRunner.SetInvoker(inv)
	tr.SetInvoker(inv)
	// What the installer noted about this version (DATA/lifecycle.json) becomes audit rows now, after migrations.
	recordLifecycle(ctx, cfg.Data, version, st, inv, log)
	// The update steps that need the database: record a rollback, finish a "done"
	// update, settle update jobs older boots left running (before the scheduler runs).
	maint.afterOpen(ctx, inv)
	// Server (Linux) updates from the panel (plan 0030): the actions, the job's dependencies, and the
	// settle pass for jobs an earlier process left running. Nothing here starts a goroutine or a timer.
	hostName, _ := os.Hostname()
	hostUpd = &hostupdate.Deps{FS: checks.OSFS{}, GID: uint32(os.Getegid()), Hostname: hostupdate.SafeHostname(hostName),
		Queue: sched, Jobs: jobStore, Paused: sched.Paused, SelfUpdating: maint.selfUpdating, BootID: sched.BootID, RunnerAlive: hostupdate.RunnerAlive(checks.RunAlivePath),
		Act: inv, Alert: alertEngine.HostUpdateFailed, Log: log, InContainer: checks.RunningInContainer(checks.OSFS{})}
	hostupdate.Register(reg, hostUpd)
	hostUpd.CleanLeftovers()
	if n := hostUpd.SettleInterrupted(ctx, jobStore, sched.BootID()); n > 0 {
		log.Warn("server updates interrupted by the last stop were settled", "jobs", n)
	}
	// The server buttons (plan 0049): the actions and the job's dependencies. A restart of
	// ServerDock ends here: its job is queued again and follows what root records.
	hostJobs = &hostpanel.Deps{FS: checks.OSFS{}, GID: uint32(os.Getegid()), Queue: sched, Hold: sched, Jobs: jobStore, Paused: sched.Paused,
		SelfUpdating: maint.selfUpdating, BootID: sched.BootID, Alive: hostupdate.RunnerAlive(checks.HostJobAlivePath),
		EnableUpdates: hostUpd.EnableServerButtons, Act: inv, Log: log, Hide: journalHider(st.R, secrets, cfg.Data),
		DiskFree: func() (uint64, error) { _, free, err := statfs(cfg.Data); return free, err },
		Codes:    authStore, Alert: alertEngine.ServerAccess, FolderInUse: folderInUse(st), FolderProblem: folderProblem(dirs), Own: ownChecks(cfg.Data)}
	wireHostAccess(hostJobs)
	hostJobs.SSHAlerts = alertEngine
	hostUpd.EndOverdue, maint.endOverdue = hostJobs.EndOverdue, hostJobs.EndOverdue
	go hostJobs.CheckSSHWayBack(ctx) // once: a way back may have failed while ServerDock was down
	hostJobs.FirewallAlert, hostJobs.PortApps = alertEngine.Firewall, firewallPortApps(st)
	hostJobs.FirewallPortsAlert = alertEngine.FirewallPorts
	hostUpd.EnableOutcome = hostJobs.EnableOutcome
	hostpanel.Register(reg, hostJobs)
	if n := hostJobs.SettleInterrupted(ctx, jobStore, sched.BootID()); n > 0 {
		log.Warn("server jobs interrupted by the last stop were looked after", "jobs", n)
	}
	// A trial closes writes until it has passed (plan 0010 D7): the API stays readable,
	// but no action, webhook or MCP call changes anything that a rollback would throw
	// away. The start-up steps above (lifecycle rows, the update bookkeeping) ran first.
	if trial || restoreTrial {
		gate.Close()
	}
	locks := &deploy.ServiceLocks{}
	trackLocks = locks
	backupDeps.Locks = locks
	// A load that was cut off holds its database until it is settled, so the lock is taken
	// before any job runs (plan 0057, D6).
	if err := loadStore.Boot(ctx); err != nil {
		log.Warn("the uploads of before could not be ended", "err", err.Error())
	}
	settleLoads, err := backupRunner.SettleLoads(ctx)
	if err != nil {
		return fmt.Errorf("settle the loads that were cut off: %w", err)
	}
	// Queue the next run of every backup schedule that has none (one pass at start).
	if err := backupDeps.EnsureSchedules(ctx); err != nil {
		log.Warn("backup schedules could not be queued", "err", err.Error())
	}
	if err := tr.VolumeStart(ctx); err != nil {
		log.Warn("the volume copy schedules could not be queued", "err", err.Error())
	}
	// One network per project (plan 0005 step 9): its range is chosen once from the pool,
	// the runner ensures it and joins each container to it at create, and the resync
	// removes a network whose project is gone. The runner and the reconciler share the
	// one project lock.
	pool := netip.Prefix{}
	if cfg.ProjectPool != "" {
		if pool, err = deploy.ParseProjectPool(cfg.ProjectPool); err != nil {
			return fmt.Errorf("--project-pool: %w", err)
		}
	}
	routes.ProjectPool = pool // plan 0040
	// Plan 0050: the firewall follows the public ports, once they were sent.
	routes.PortsSent = hostJobs.PortsSent
	hostJobs.StartFirewall(ctx)
	defer hostJobs.StopFirewall()
	// Plan 0043: ports that need a person, and no retry once the server stops.
	portAlerts(ctx, routes, alertEngine, log)
	sendAdoptionAlerts(ctx, alertEngine, log) // of a state restore, or a stop before they went out
	routes.DatabaseCheck = deploy.DatabaseCheck(st, box, routes.DatabaseAuthority, refusalChecks)
	defer routes.StopPorts()
	projects := deploy.NewProjectNets(deploy.ProjectNetsConfig{DB: st, Instance: installID, Ops: opsClient, Docker: docker, Pool: pool, Log: log, Made: routes.ResendPorts})
	projectLocks := &deploy.ProjectLocks{}
	// Own and shared networks (plan 0053): nothing runs unless a service has settings of
	// its own, and everything that starts a container applies them first.
	netHosts := deploy.NetHosts{DB: st, Resolver: resolver, Servers: serverReg, Log: log,
		Local: deploy.NetHost{Ops: opsClient, Instance: installID, Projects: projects},
		Engine: func(ctx context.Context) string {
			v, _, err := docker.Info(ctx)
			if err != nil {
				return ""
			}
			return v
		}}
	nets = deploy.NewNets(deploy.NetsConfig{DB: st, Audit: auditLog, Log: log, Host: netHosts.Host,
		Alert: func(server, why string) { alertEngine.Networks(server, why) }})
	defer nets.Close()
	startOps := nets.Ops(opsClient, projects, installID, "")
	deploy.RegisterNetworkActions(reg, deploy.NetworkDeps{Nets: nets, Box: box, Log: log})
	// Deploy logs (step 11): the tail of a container's output is kept before it is removed.
	logs := &deploy.DeployLogs{Root: filepath.Join(cfg.Data, "deploy-logs"), DB: st, Src: localLogs{h: h}, Log: log, Secrets: secrets.For}
	restartWatch = deploy.NewRestartWatch(deploy.RestartWatchDeps{FS: checks.OSFS{}, DB: st, Act: inv, Log: log,
		Routes: routes, Ops: opsClient, Up: func() bool { return rec != nil && rec.Up() },
		Queue: func(ctx context.Context, ev deploy.RestartEvent) error {
			_, _, err := sched.EnqueueRestartCheck(ctx, jobs.RestartPoint{What: ev.What, At: ev.At.UTC().Format(time.RFC3339), Unknown: ev.Unknown}, jobs.RestartCheckDelay)
			return err
		},
		Report: func(r deploy.RestartCheckReport) { alertEngine.RestartChecked(restartAlert(r)) }})
	gateOpen := make(chan struct{}) // closed once the agent has answered and the job queue runs
	rec = deploy.NewReconciler(deploy.ReconcilerConfig{DB: st, Ops: startOps, Routes: routes, Locks: locks, Act: inv, Proxy: cfg.Proxy,
		OpenGate: sync.OnceFunc(func() { sched.OpenGate(); close(gateOpen) }), PanelUp: panelUp, Since: processStart, Audit: auditLog, KeepLog: logs.Keep, SweepLogs: logs.Sweep,
		ServiceSecrets: secrets.ForService, Box: box, Projects: projects, ProjectLocks: projectLocks, OOM: oom, Engine: engine,
		OnContainer: alertEngine.ContainerChanged, OnStopped: alertEngine.Stopped, OnConnected: func(ctx context.Context, first, dockerEnded bool) {
			restartWatch.OnConnected(ctx, first, dockerEnded)
			nets.RepairSoon("") // not on the goroutine that handles container events
		}, Log: log, Instance: installID, Hooks: tr.Hooks, Late: lateLooks})
	deploy.RegisterReconcilerActions(reg, rec)
	var caPEM func() []byte
	if mgr != nil {
		caPEM = mgr.CAPEM
	}
	settleLostMoves := func(ctx context.Context) {
		apps, err := deploy.SettleLostMoves(ctx, st, moveSched, auditLog, time.Now())
		if err != nil {
			log.Warn("a move whose end was not written could not be settled", "err", err.Error())
		}
		for _, a := range apps {
			resyncApp(a.Server, a.Service)
		}
	}
	ss := deploy.NewServerSync(deploy.SyncConfig{Nets: nets, DNS: dnsSide, DB: st, Servers: serverReg, Resolver: resolver, Locks: locks, Audit: auditLog,
		Logs: logs, Registries: registries, ServiceSecrets: secrets.ForService, Instance: installID, Hooks: tr.Hooks, OnStopped: alertEngine.Stopped,
		Domains: domStore, DNS01: dnsSide, ACME: domainACME(st, cfg), PanelHosts: func() []string { return cfg.PanelHosts }, Slot: h.SyncSlot, Raise: alertEngine.Raise, Resolve: alertEngine.Resolve,
		Renew: serverReg, Disconnect: h.CloseSession, CAPEM: caPEM,
		QueueOffline: func(ctx context.Context, server string) error {
			_, _, err := sched.EnqueueServerOfflineCheck(ctx, server, jobs.ServerOfflineDelay)
			return err
		}, OnSynced: func(server string) {
			cronJobs.SweepServer(server)
			// Plan 0046: a move whose end was not written, and what a failed move left there.
			settleLostMoves(cpCtx)
			// The names of a moved app that wait for this server, after a disconnect or a
			// power cut. Apart: this call holds the sync's slot.
			startMoveSettle(cpCtx, &bg, tr.Hooks.MoveSettle)
			held, err := deploy.RetryMoveCleanup(cpCtx, st, moveSched, server)
			if held {
				if ss := serverSync.Load(); ss != nil {
					ss.LeftOpen(server, cleanupLeftOpen)
				}
			}
			if err != nil {
				log.Warn("what a failed move left on a server is not removed yet", "server", server, "err", err.Error())
			}
			if p := previewsLate.Load(); p != nil {
				p.ServerBack(server)
			}
		},
		QueueNetdata: func(ctx context.Context, server string) {
			if g := guardSync.Load(); g != nil {
				g.AfterSync(ctx, server)
			}
		}, Stopping: func() bool { return cpCtx.Err() != nil }, Life: cpCtx, Log: log})
	waitSyncs = ss.Wait
	serverSync.Store(ss)
	afterAutoUpdate := func(context.Context) {} // set below, once the housekeeping that queues the next update exists
	deploy.RegisterRestartActions(reg, restartWatch)
	runner = deploy.NewRunner(deploy.RunnerConfig{DB: st, Jobs: jobStore, Inv: inv, Refresh: authStore, Locks: locks, Log: log,
		Ops: startOps, Alloc: deploy.NewAllocator(st, opsClient, appNet), Tracker: routes, Routes: routes, Stopping: sched.Stopping, Net: booter, AppNet: appNet,
		DeleteSignal: sched.DeleteSignal, CancelWork: sched.CancelServiceWork, LogRoot: logs.Root,
		ServiceDeleted: func(service int64) {
			terminals.EndFor(terminal.Of{Service: service}, terminal.ContainerStopped)
		}, KeepLog: logs.Keep, KeepLogNote: logs.KeepWithNote, PruneLogs: logs.Prune,
		Instance: installID, Policy: cfg.policyOptions(),
		Secrets: secrets.For, ServiceSecrets: secrets.ForService, Registries: registries, Box: box,
		Projects: projects, Nets: nets, ProjectLocks: projectLocks, Binds: binds, Host: engine, OOM: oom, OnFinished: func(service int64, number int, status, stage, code string, final bool) {
			alertEngine.DeployFinished(service, number, status, stage, code, final)
			templateDeployed(service, status)
			if previewHooks.Deployed != nil {
				previewHooks.Deployed(service, status)
			}
		},
		AutoUpdate: autoHub, AfterAutoUpdate: func(ctx context.Context) { afterAutoUpdate(ctx) }, Servers: ss, OnTask: taskEnded, OnStop: func(service int64, ok bool, by string) {
			kind, id, _ := strings.Cut(by, ":")
			alertEngine.StopEnded(service, ok, kind, id)
		}, OnStarted: alertEngine.Stopped, OnDeployStarted: alertEngine.DeployStarted, HoldTasks: cronJobs.Hold, HoldNewTasks: cronJobs.HoldNew, Hooks: tr.Hooks,
		Preview: previewHooks})
	cronJobs.SetRunner(runner)
	deploy.WireMoveRunner(tr.Hooks, runner)
	// What a failed move left on this server is queued again once it was resynced.
	resynced := tr.Hooks.Resynced
	tr.Hooks.Resynced = func(ctx context.Context) {
		if resynced != nil {
			resynced(ctx)
		}
		settleLostMoves(ctx)
		if _, err := deploy.RetryMoveCleanup(ctx, st, moveSched, ""); err != nil {
			log.Warn("what a failed move left on this server is not removed yet", "err", err.Error())
		}
	}
	adoptRun.SetApps(adopt.Deploys{Queue: deploy.AdoptDeploys{DB: st, Queue: sched, Box: box, Hooks: tr.Hooks}, Runner: runner, Kick: rec.ResyncService})
	deploy.RegisterJobActions(reg, runner)
	deploy.RegisterOutsideActions(reg, runner)
	// Plan 0054: the restore from the dashboard. Nothing here runs until somebody asks.
	webRestore = restore.NewWeb(restore.Config{Data: cfg.Data, DB: st, Log: log, KnownSchema: store.KnownSchema(), Supervised: cfg.supervised, Base: ctx,
		Name: func(context.Context) string {
			if d := routes.PanelDomain(); d != "" {
				return d
			}
			return hostupdate.SafeHostname(hostName)
		},
		Storage: maint.restoreStorage, UseCode: authStore.UseCode, Alert: restoreAlert(alertEngine), Enqueue: sched.EnqueueStateRestore,
		Jobs: jobStore, Sched: sched, Gate: gate, Audit: auditLog, Exit: stopForUpdate, Outside: runner.OutsideApps, SystemUpdate: hostUpd.RunUnderWay, FirewallWaits: hostJobs.FirewallWaiting, SSHWaits: hostJobs.SSHWaiting,
		StillAllowed: stillAdmin(authStore, st)})
	restore.Register(reg, webRestore)
	if err := webRestore.Settle(ctx); err != nil {
		log.Warn("what the last restore left could not be settled; the next start tries again", "err", err.Error())
	}
	deploy.RegisterDeployReadActions(reg, deploy.DeployReadDeps{DB: st, Progress: runner.Progress, Logs: logs, Box: box})
	// Metrics (plan 0011): one 15 s ticker in the server process (never in agent mode).
	// Housekeeping (plan 0011 steps 3 and 4): disk cleanup and the image update check,
	// run daily as tasks of M7b's housekeeping job (no timer of its own), and live logs
	// and log search (nothing collected in the background).
	// The disk-use breakdown (plan 0019 Part B): lazy, nothing runs unless a page asks.
	dfGate := &deploy.DFGate{} // one volume walk at a time: housekeeping.disk and docker.volume_sizes
	diskUse := deploy.NewDiskUse(deploy.DiskUseDeps{DB: st, Data: cfg.Data, InContainer: checks.RunningInContainer(checks.OSFS{}),
		DockerRoot: docker.DataRoot, Usage: func(ctx context.Context) (agentops.DiskUsageResult, error) {
			return deploy.Gated(ctx, dfGate, opsClient.DiskUsage)
		}})
	builds.engine.Disk = diskUse
	var dailyHK *deploy.Housekeeping
	dailyCerts := func(ctx context.Context, server string, hosts []string) ([]agentops.HostCertStatus, error) {
		return dailyHK.DailyCertStatus(ctx, server, hosts)
	}
	dailyHK = &deploy.Housekeeping{Servers: resolver, Gate: dfGate, Hooks: tr.Hooks, DNS: dnsSide, DB: st, Ops: opsClient, Registries: registries, Run: inv, Log: log, Disk: diskUse,
		Tags: &registry.Client{Creds: registries, AllowLoopback: cfg.AllowLoopbackRegistry}, AutoUpdate: autoHub, Backups: backupRunner, Sched: sched, Queue: sched,
		Daily: dailyWithBuildSweep(dailyWithRestartCheck(dailyWithDNS(dailyHook(alertEngine, routes, st, domStore, dailyCerts, log), dnsSide, log), shieldDeps), builds.builder.Sweep, builds.engine.UntagLateImages, builds.engine.CleanBuiltImages), Notice: noticeHook(alertEngine), Resolve: alertEngine.Resolve}
	dailyHK.ServerCerts = ss.DailyServerCerts
	restOfDaily := dailyHK.Daily
	dailyHK.Daily = func(ctx context.Context) {
		if hostJobs != nil {
			hostJobs.DailySSH(ctx)
		}
		previewRows.Daily(ctx)
		restOfDaily(ctx)
	}
	dailyHK.SiteCerts = ss.CertStatus
	afterAutoUpdate = dailyHK.AfterAutoUpdate
	deploy.RegisterHousekeepingActions(reg, dailyHK)
	// The Docker page (plan 0022): a lazy read with a 45 s cache, nothing runs unless a page asks.
	dockerView := dockerview.New(dockerview.Deps{DB: st, Full: opsClient, Servers: resolver, Gate: dfGate, HK: dailyHK, Audit: auditLog, Life: ctx, Log: log, Install: installID,
		Managed: func(ctx context.Context) (map[string]string, error) { return deploy.ManagedImages(ctx, st.R) }})
	dailyHK.OnRemoved = dockerView.DropAfterRemoval // a cleanup or a version removal makes the Docker page's answers stale
	dockerview.Register(reg, dockerView)
	serverDeps := servers.Deps{Registry: serverReg, Resolve: alertEngine.Resolve, LocalIPv6: maint.appIPv6.Load, Disconnect: h.Disconnect, HubVersion: version, Live: func(name string, seq uint64) (servers.Live, bool) {
		st, ok := ss.Status(name)
		if !ok || st.Seq != seq {
			return servers.Live{}, false // none yet for this session: it is still being checked
		}
		return servers.Live{Synced: st.Synced, Failed: st.Err != "", Err: st.Err, TooOld: st.TooOld, Changed: st.Changed, Reason: st.Reason,
			OffsetS: float64(st.OffsetMS) / 1000}, true
	}, Gate: func() error {
		select {
		case <-trialDone:
			return nil
		default:
			return errors.New("an update trial is running; servers are not checked until it has passed")
		}
	}, Forget: func(name string) {
		ss.Forget(name)
		resolver.Forget(name)
		if err := deploy.ForgetRevokedMoves(cpCtx, st, moveSched.LogRoot, time.Now()); err != nil {
			log.Warn("what a failed move left on a revoked server is still listed", "server", name, "err", err.Error())
		}
	}, Sync: func(ctx context.Context, name string) (servers.SyncResult, error) {
		st, err := serverSync.Load().CheckNow(ctx, name)
		switch {
		case errors.Is(err, deploy.ErrServerOffline):
			return servers.SyncResult{}, servers.ErrSyncOffline
		case errors.Is(err, deploy.ErrSyncRunning):
			return servers.SyncResult{}, servers.ErrSyncRunning
		}
		return servers.SyncResult{Applied: st.Applied, Reason: st.Reason}, err
	}, Renewal: func(name string) (servers.RenewalInfo, bool) {
		r, ok := ss.Renewal(name)
		return servers.RenewalInfo{At: r.At, Done: r.Done, Failed: r.Failed, Skipped: r.Skipped}, ok
	}, Sessions: func() []servers.Session {
		var out []servers.Session
		for _, i := range h.List() {
			if i.ID != hub.LocalID {
				out = append(out, servers.Session{Name: i.ID, Serial: i.Serial, AgentVersion: i.AgentVersion, Since: i.Since, Seq: i.Seq, Synced: i.Synced})
			}
		}
		return out
	}}
	if mgr != nil {
		serverDeps.CAFingerprint, serverDeps.ServerURL = mgr.CAFingerprint(), agentConnectURL(cfg.AgentSANs, cfg.AgentListen)
		up := &deploy.AgentUpgrader{Resolver: resolver, HubVersion: version, Disconnect: h.Disconnect}
		serverDeps.Upgrade, serverDeps.Upgrading = up.Upgrade, resolver.Upgrading
		serverDeps.Renew = ss.RenewNow
	}
	serverDeps.Tunnel = dnsSide.RevokedTunnel
	serverDeps.Records = dnsSide.RevokedRecords // plan 0041
	servers.Register(reg, serverDeps)
	dockerview.RegisterReads(reg, dockerView)
	dockerview.RegisterPrune(reg, dockerView)
	maint.daily = dailyHK
	// Plan 0059: known vulnerabilities and end of support. Nothing is downloaded until an
	// administrator switches the daily check on.
	secur = &security.Deps{DB: st, Data: cfg.Data, Queue: sched, Jobs: jobStore, Episodes: shieldDeps.Episodes, Log: log,
		Client: func(ctx context.Context, timeout time.Duration) *http.Client {
			return fetch.Client(notifyPolicy(st, docker)(ctx), timeout)
		},
		Updates: hostUpd.Status, Kernel: kernelRelease, MemAvailable: memAvailable, Paths: security.SystemPaths(), URLs: security.Sources(),
		Docker: func(ctx context.Context) (string, bool) {
			f, err := engine.Facts(ctx)
			return f.Version, err == nil && f.Version != ""
		},
		Image: func(ctx context.Context, id string) (map[string]string, error) {
			// Docker here is asked directly: the runtimes are in no agent message.
			info, err := docker.ImageInspect(ctx, id)
			return info.Runtimes, err
		}}
	security.Register(reg, secur)
	maint.vulnerabilities = secur.Task
	// Plan 0061: the dependency check of an app, off until an administrator switches it on.
	appDeps = &appdeps.Deps{DB: st, Data: cfg.Data, Queue: sched, Episodes: shieldDeps.Episodes, Log: log,
		OSV:     &appdeps.OSV{Base: appdeps.Host, Client: fetch.Client(notifyPolicy(st, docker)(ctx), 30*time.Second)},
		Files:   builds.engine.ReadLockFiles,
		MayRead: func(context.Context) error { return secur.MayRead() },
		Used:    secur.UsedInAttacks}
	appdeps.Register(reg, appDeps)
	maint.dependencies = appDeps.Task
	liveLogs = &deploy.LiveLogs{DB: st, Routes: routes, Src: localLogs{h: h}, Secrets: secrets.ForService, Servers: ss, Deploys: logs}
	deploy.RegisterLogActions(reg, liveLogs)
	// Plan 0040: each registers nothing until its track fills it.
	guardDeps := &deploy.GuardDeps{DB: st, Box: box, Data: cfg.Data, Log: log, Routes: routes, Servers: ss, Ops: opsClient,
		Live: liveLogs, Jobs: sched, Alerts: alertEngine, Outbound: notifyPolicy(st, docker)}
	guardDeps.Episodes, guardDeps.Run = shieldDeps.Episodes, inv
	shieldDeps.Access.OnRefused(func(ctx context.Context) { go guardDeps.ApplyConsoleRequests(context.WithoutCancel(ctx)) })
	guardSync.Store(guardDeps)
	dailyHK.Guard = guardDeps
	deploy.RegisterGuardActions(reg, guardDeps)
	// Plan 0055: `admin reset-login` beside a running server. Console only, run by the one
	// applier: at a reset attempt, in the 10-minute look and at start. No timer of its own.
	auth.RegisterLoginReset(reg, authStore, auth.LoginResetHooks{Jobs: sched, Record: recordLoginReset(time.Now),
		After: func(r auth.LoginResetResult, asked int64) {
			alertEngine.Raise(alerts.LoginReset(r.UserID, r.Username, asked))
		}})
	resets := newLoginApplier(cfg.Data, authStore, inv, gate.Closed, log)
	deploy.RegisterRequestActions(reg, guardDeps)
	deploy.RegisterNetdataActions(reg, guardDeps)
	cfanalytics.Register(reg, cfanalytics.Deps{DB: st, Box: box, Log: log,
		HidePath: func(p string) string { return reqlog.HidePath(p, nil, false) }})
	collector = metrics.New(metrics.Config{Targets: routes.RunningTargets, DB: st.R, Exec: st.WriteTx, Log: log,
		OnRollup: withLoginResets(withGuardRead(rollupHook(alertEngine, engine, cfg.Data), guardDeps), resets)})
	deploy.RegisterMetricsActions(reg, deploy.MetricsDeps{DB: st, Collector: collector})
	deploy.RegisterRuntimeActions(reg, deploy.RuntimeDeps{DB: st, Routes: routes, Collector: collector, Inspect: opsClient.ContainerInspect, Servers: ss})
	// The base config of the proxy (plan 0006 D4): uploaded certificates first, the
	// certificate-event callback, the restart budget, then the part the database says
	// (every domain "not running" until the first route apply). No Docker call.
	var bootTLS proxy.TLSPart
	bootKeepIP := false
	if cfg.Proxy {
		bctx, bcancel := context.WithTimeout(ctx, bootTimeout)
		recordKeepIPFlag(bctx, st, inv, cfg.PanelKeepIP, log)
		bootTLS, bootKeepIP = bootDomains(bctx, st, cfg.ACME, routes, domStore, inv, log)
		bcancel()
		proxy.SetSiteRoot(filepath.Join(cfg.Data, "sites")) // plan 0043
		applier = proxy.NewApplier(proxy.Config{
			DataDir: cfg.Data, Listen: cfg.Listen, Upstream: proxy.UnixUpstream(cfg.ControlSocket), Panel: panelProxy(panel, cfg),
			TLS: bootTLS, KeepIP: bootKeepIP,
			// Read by the secret-sentinel test only (not a flag, not in --help).
			LogLevel: os.Getenv("SERVERDOCK_TEST_PROXY_LOG_LEVEL"),
		})
	}
	// Plan 0040: the guard of this server's apps, with its saved policies in force before any
	// route is applied.
	var guard agentops.Guard
	if applier != nil {
		if guard = guardops.New(cfg.Data, applier, log); guard != nil {
			guard.Load(ctx)
			defer guard.Close()
		}
	}
	ca, caCert := databaseCA(cfg.Data)
	routes.PrepareDatabaseCA = func() error { _, err := ca(); return err }
	forwarder := publicPorts(alertEngine, ports.Options{Log: log, CA: ca})
	defer forwarder.Close()
	// Nothing is open yet, so no database's port is still closing.
	if err := deploy.ForgetClosingMarks(ctx, st); err != nil {
		log.Warn("the database ports that were closing could not be forgotten", "err", err.Error())
	}
	ops, err := localOps(docker, installID, cfg.Data, cfg.AppIPv6, cfg.AllowLoopbackRegistry, applier, reserved, appNet.Recorded, binds.Checker, s3Dial, dirs, guard, agentForwarder(forwarder), projectRange(pool), caCert, func(ctx context.Context) (bool, error) { return deploy.DatabaseAccessOpen(ctx, st.R) }, maint.noteIPv6, binds.Copyable, log)
	if err != nil {
		return err
	}
	if applier != nil {
		// Plan 0046 D: a restored database may name certificates whose keys are not here
		// (an archive holds none). They are not installed, and the pages must say so.
		if err := domStore.DropMissingSiteCerts(ctx, proxy.HasSiteCert); err != nil {
			log.Warn("the certificates made on this server could not be checked", "err", err)
		}
	}
	asked, err := changes.New(ctx, st, reg, log, nil)
	if err != nil {
		return err
	}
	changes.Register(reg, asked)
	mcpConfig := mcp.Config{Actions: reg, Audit: auditLog, Version: version, Log: log, Changes: asked, LogCalls: auditLog.Recent}
	tr.MCP(&mcpConfig)
	// Reset requests left while no server ran, then every reset alert that a stop left unsent.
	resets.Apply(ctx)
	if err := alertEngine.SendRecorded(ctx, alerts.KindLoginReset); err != nil {
		log.Warn("alerts: a recorded alert could not be sent", "err", err.Error())
	}
	srv := api.New(api.Config{
		Loads: loadStore,
		SPA:   web.FS(), Sessions: authStore, Actions: reg, Tokens: api.NewTokenVerifier(authStore), PanelHosts: cfg.PanelHosts, Panel: routes,
		Auth:       api.NewAuthHandlers(api.AuthDeps{Auth: authStore, Hasher: hasher, Audit: auditLog, Limits: lim, Log: log, SignInFailed: shieldDeps.SignInFailed, PanelDomain: routes.PanelDomain, Joined: joinedAlert(alertEngine), Reset: loginResetDeps(resets, alertEngine)}),
		Access:     shieldDeps.Access,
		DebugExtra: []func(*http.ServeMux){h.DebugRoutes}, Log: log, WritesClosed: gate.Closed, Hooks: builds.hooks,
		RefusedPush: func(ctx context.Context, service, commit string) error {
			return deploy.NoteRefusedPush(ctx, st, service, commit, time.Now())
		},
		MCP:      mcp.New(mcpConfig),
		LiveLogs: liveLogs, Uploads: ups, StateUploads: webRestore, TerminalAttach: tr.TerminalAttach,
		TemplateLogo: func(id string) ([]byte, bool, error) { return templates.Logo(catalogfiles.FS, id) },
	})
	started = true
	cpErr := make(chan error, 3)
	cpRunning := 1
	// Only this listener is marked as "from our proxy": Caddy dials it, and its
	// X-Forwarded-For (exactly one value) is the client address.
	go func() { cpErr <- api.Serve(cpCtx, ln, srv.Handler(), shutdownGrace, api.WithTrustedProxy(log)) }()
	if agentLn != nil {
		// Only GET /agent/connect is served here; it is not behind Caddy, so a
		// proxy reload cannot drop agents (ADR 0009).
		mux := http.NewServeMux()
		mux.Handle("GET "+agent.ConnectPath, h)
		mux.Handle("POST "+hub.EnrollPath, h.EnrollHandler())
		cpRunning++
		// The only request is one upgrade: no keep-alives, and 5 s for the TLS
		// handshake plus headers (an idle or slow handshake is dropped quickly).
		go func() {
			cpErr <- api.Serve(cpCtx, agentLn, mux, shutdownGrace,
				api.WithReadHeaderTimeout(agentHeaderTimeout), api.WithoutKeepAlives())
		}()
		log.Info("agent listener (TLS 1.3; enrolled servers; remote agents are read-only)", "addr", addrs.Agent)
	}
	if debugLn != nil {
		cpRunning++
		go func() { cpErr <- api.Serve(cpCtx, debugLn, srv.DebugHandler(), shutdownGrace) }()
	}
	log.Info("control plane listening", "socket", addrs.Control)

	// In-process local agent; it owns the embedded Caddy when --proxy is set.
	if cfg.Proxy {
		addrs.Listen, addrs.HTTPS = cfg.Listen, cfg.HTTPSListen
	}
	addrs.hub, addrs.servers, addrs.reg, addrs.routes, addrs.booter, addrs.rec = h, serverReg, reg, routes, booter, rec
	addrs.sched, addrs.jobStore, addrs.db, addrs.terminals = sched, jobStore, st, terminals
	// The scheduler runs from here; its gate is closed until the boot succeeds.
	// It stops BEFORE the local agent (below): a deploy that is cancelled by the
	// shutdown removes its candidate through that agent.
	schedCtx, schedCancel := context.WithCancel(context.Background())
	defer schedCancel()
	schedDone := make(chan struct{})
	// trialDone gates everything that acts on Docker or runs jobs: the scheduler, the
	// reconciler and the boot run start only after the trial passed (plan 0002 M7b
	// step 4; plan 0010 D7). Outside a trial it is closed at once.
	go func() {
		defer close(schedDone)
		select {
		case <-trialDone:
		case <-schedCtx.Done():
			return
		}
		cfg.hooks.trial("scheduler-start")
		cfg.hooks.trial("buildkit-sweep")
		builds.sweep(schedCtx, &bg)
		bg.Go(func() {
			if err := ups.Sweep(schedCtx); err != nil && schedCtx.Err() == nil {
				log.Warn("the old uploads could not be swept", "err", err.Error())
			}
		})
		// The backups the boot pass ended: alerts, and their incomplete uploads aborted
		// (bounded, best effort; S3, so not during a trial).
		bg.Go(func() {
			bctx, cancel := context.WithTimeout(schedCtx, 2*time.Minute)
			defer cancel()
			backupDeps.SettleInterrupted(bctx, processStart)
			deploy.AlertInterrupted(bctx, st, processStart, alertEngine.DeployFinished)
			alertEngine.SettleDeploys() // plan 0067: after the interrupted deploys were ended
			tr.VolumeSettle(bctx, processStart)
			// The container of a restore test that was cut off is found by its label, once the
			// agent answers.
			select {
			case <-gateOpen:
				bg.Go(func() { settleLoads(schedCtx) })
				backupRunner.SweepRestoreTests(schedCtx)
				tr.Start(schedCtx)
			case <-schedCtx.Done():
			}
		})
		// One housekeeping row on the scheduler's timer (no new timer): queued only when
		// none is, so a restart never moves the daily run.
		if _, err := jobStore.EnsureRecurring(schedCtx, jobs.KindHousekeeping, time.Now().Add(housekeeping.FirstDelay)); err != nil {
			log.Warn("the daily housekeeping job could not be queued", "err", err.Error())
		}
		// Plan 0066: two to three minutes after each start, one look for pushes that were
		// missed. Set before the scheduler runs, or an overdue row would be picked first.
		if err := jobStore.QueueApart(schedCtx, jobs.KindMissedPushes, time.Now().Add(2*time.Minute+rand.N(time.Minute)), 10*time.Minute); err != nil {
			log.Warn("the look for missed pushes could not be queued", "err", err.Error())
		}
		sched.Run(schedCtx)
	}()
	// The metrics collector stops with the process; it holds no lock and no Docker stream.
	// Like the scheduler it starts once an update trial has passed (its rollup reads
	// Docker's facts and sends alerts).
	metricsCtx, metricsCancel := context.WithCancel(context.Background())
	var metricsRun sync.WaitGroup
	metricsRun.Go(func() {
		select {
		case <-trialDone:
		case <-metricsCtx.Done():
			return
		}
		collector.Run(metricsCtx)
	})
	defer func() { metricsCancel(); metricsRun.Wait() }()
	// The reconciler (the watcher, the resync and the start gate) stops right after
	// the scheduler and before the local agent: its container work goes through it.
	recCtx, recCancel := context.WithCancel(context.Background())
	defer recCancel()
	recDone := make(chan struct{})
	go func() {
		defer close(recDone)
		select {
		case <-trialDone:
		case <-recCtx.Done():
			return
		}
		cfg.hooks.trial("reconciler-start")
		rec.Run(recCtx)
	}()
	// The local agent registers with the hub over an in-memory pipe, so the
	// same session code path runs as for remote agents.
	// Both session goroutines are joined before runServer returns.
	var session sync.WaitGroup
	pipeHub, pipeAgent := net.Pipe()
	session.Go(func() { _ = h.Attach(cpCtx, hub.LocalID, pipeHub, 0) })
	session.Go(func() {
		_ = agent.Serve(agentCtx, pipeAgent, agent.Config{Logs: docker, Version: version, Mode: agent.ModeLocal, Ops: ops}, 0, log)
	})
	// Boot order: the panel alone first (RunLocal loads it), then network_ensure,
	// then Sync, which opens the route gate. One short-lived goroutine, joined
	// below; if Docker is down it logs and ends, and the actions retry it lazily.
	var boot sync.WaitGroup
	bootDone := make(chan struct{})
	// The scheduled jobs start after the boot run (or its failure): before that the local agent
	// may not answer yet. They stop after the scheduler (a delete holds them) and before the
	// local agent; the runs that are going stay, and the next start waits for them again.
	cronCtx, cronCancel := context.WithCancel(context.Background())
	defer cronCancel()
	cronDone := make(chan struct{})
	go func() {
		defer close(cronDone)
		select {
		case <-bootDone:
		case <-cronCtx.Done():
			return
		}
		cronJobs.Run(cronCtx)
	}()
	boot.Go(func() {
		defer close(bootDone)
		select {
		case <-panelUp:
		case <-agentCtx.Done():
			return
		}
		select {
		case <-trialDone:
		case <-agentCtx.Done():
			return
		}
		bctx, cancel := context.WithTimeout(agentCtx, bootTimeout)
		defer cancel()
		if err := booter.Run(bctx); err != nil && agentCtx.Err() == nil {
			log.Warn("app network and routes are not ready yet; they are retried when a service action needs them", "err", err.Error())
		}
		if cfg.Proxy { // this server's Cloudflare tunnel, in the background: it may pull an image
			boot.Go(func() {
				if err := dnsSide.EnsureTunnel(agentCtx, ""); err != nil && agentCtx.Err() == nil {
					log.Warn("the Cloudflare tunnel of this server is not as wanted", "err", err.Error())
				}
			})
		}
	})
	// The health request (D7) goes through the real path: the proxy on the loopback
	// HTTPS listener, or the control socket when the proxy is off.
	healthCheck, healthClose, err := healthChecker(cfg, panel)
	if err != nil {
		return refuse(err)
	}
	defer healthClose()
	startFail := make(chan error, 1)
	_ = notify.Status("starting the proxy")
	agentDone := make(chan error, 1)
	go func() {
		agentDone <- runLocalAgent(agentCtx, localAgentOptions{
			Panel: panelProxy(panel, cfg), Applier: applier,
			// Read by the secret-sentinel test only (not a flag, not in --help).
			ProxyLogLevel: os.Getenv("SERVERDOCK_TEST_PROXY_LOG_LEVEL"),
			DataDir:       cfg.Data, Listen: cfg.Listen, Upstream: proxy.UnixUpstream(cfg.ControlSocket), Proxy: cfg.Proxy,
		}, log, func() {
			// Start worked (this callback only runs then): tell the domain part whether the
			// base part is what the proxy serves, or Start fell back to the panel alone.
			// Before panelUp opens, so no route apply sees a stale applied set.
			if cfg.Proxy && applier != nil {
				bootLoaded(applier, routes, log)
			}
			close(panelUp)
			cfg.hooks.event("panel-up")
			// READY=1 only now: interrupted jobs settled and migrations done (above), the
			// panel loaded by the proxy, a database ping and one health request answered.
			// Docker being down does not hold it back. The call is made inline on the
			// local agent's goroutine, so no goroutine is added.
			if err := signalReady(agentCtx, notify, tune, cfg.hooks, st.R.PingContext, healthCheck); err != nil {
				startFail <- err
				return
			}
			healthClose()
			hb.Stop() // nothing runs in the background after READY
			// A restore's trial is over only once the journal says so: if that cannot be
			// written, nothing opens and this start counts as a failed try.
			if restoreTrial {
				testDieOnRestoreTrial()
				if err := restore.Done(cfg.Data, restored.Journal, time.Now()); err != nil {
					startFail <- fmt.Errorf("the end of the restore could not be written: %w", err)
					return
				}
				cfg.restorePassed(true)
			}
			// From here on this database says which server certificates are current. Not
			// sooner: after a start that failed, a second restore must still warn.
			if _, err := st.W.ExecContext(agentCtx, `DELETE FROM meta WHERE key = ?`, statebackup.ServersUncheckedKey); err != nil {
				log.Warn("the mark of a restore without a server check could not be cleared; the next start tries again", "err", err.Error())
			}
			if trial {
				// The trial passed: done, the snapshot deleted, the job settled, the file
				// archived; only then the scheduler, the reconciler and the boot run start.
				cfg.hooks.trial("trial-ready")
				if err := maint.finish(context.WithoutCancel(agentCtx), upd.State); err != nil {
					// Still in its trial: nothing opens, and this start is a failed try. A
					// later start would else count against an update that people work in.
					startFail <- err
					return
				}
			}
			if trial || restoreTrial {
				gate.Open()
				close(trialDone)
			}
			if ready != nil {
				ready(addrs)
			}
		})
	}()

	var first error
	agentExited := false
	select {
	case <-ctx.Done():
	case err := <-agentDone:
		agentExited, first = true, err
	case err := <-cpErr:
		cpRunning--
		first = err
	case err := <-startFail:
		if ctx.Err() == nil {
			log.Error("the server did not become ready", "err", err.Error())
			first = err
		}
	}
	_ = notify.Stopping()
	// Open terminals say "ServerDock restarted" through Caddy, which stops with the agent
	// below: give them a moment, or the page only sees its connection drop.
	if terminals.Open() > 0 {
		time.Sleep(terminalNoticeGrace)
	}
	schedCancel()
	select {
	case <-schedDone:
	case <-time.After(shutdownGrace):
		log.Error("the job scheduler did not stop in time")
	}
	cronCancel()
	select {
	case <-cronDone:
	case <-time.After(shutdownGrace):
		log.Error("the scheduled jobs did not stop in time")
	}
	recCancel()
	select {
	case <-recDone:
	case <-time.After(shutdownGrace):
		log.Error("the reconciler did not stop in time")
	}
	agentCancel()
	if !agentExited {
		if err := <-agentDone; err != nil && first == nil {
			first = err
		}
	}
	boot.Wait()
	cpCancel()
	for ; cpRunning > 0; cpRunning-- {
		if err := <-cpErr; err != nil && first == nil {
			first = err
		}
	}
	session.Wait()
	return first
}

// noLogs is used where no Docker socket is wanted (tests).
type noLogs struct{}

func (noLogs) Logs(context.Context, string, int, io.Writer) error {
	return errors.New("docker logs are not available")
}

// panelProxy is the proxy's HTTPS panel part, nil when there is no panel leaf.
func panelProxy(p *pki.Panel, cfg serverConfig) *proxy.Panel {
	if p == nil {
		return nil
	}
	return &proxy.Panel{Listen: cfg.HTTPSListen, CertFile: p.CertFile, Hosts: cfg.PanelHosts}
}

// newServerRegistry is the server's action registry: the built-ins only. It never
// gets auth.admin_reset: that action is console-only and exists solely in the
// registry `serverdock admin reset` builds (TestServerRegistryHasNoAdminReset).
func newServerRegistry(sink actions.Sink, log *slog.Logger, deps actions.Deps, as *auth.Store, ad auth.ActionDeps) *actions.Registry {
	reg := actions.New(sink, log)
	actions.RegisterBuiltins(reg, deps)
	auth.RegisterAuthActions(reg, as, ad)
	return reg
}

// agentConnectURL is the URL a new server dials: the first --agent-san and the
// --agent-listen port ("" when either is missing).
func agentConnectURL(sans []string, listen string) string {
	_, port, err := net.SplitHostPort(listen)
	if err != nil || len(sans) == 0 || port == "" {
		return ""
	}
	return "wss://" + net.JoinHostPort(sans[0], port) + agent.ConnectPath
}

// projectRange is the range project networks are made from: --project-pool or the default.
func projectRange(pool netip.Prefix) netip.Prefix {
	if pool.IsValid() {
		return pool
	}
	return netip.MustParsePrefix(deploy.DefaultPool)
}

// sendAdoptionAlerts sends the alerts that were recorded with an adoption's state.
func sendAdoptionAlerts(ctx context.Context, engine *alerts.Engine, log *slog.Logger) {
	if err := engine.SendRecorded(ctx, alerts.KindAdoption); err != nil {
		log.Warn("alerts: a recorded alert could not be sent", "err", err.Error())
	}
}

// startMoveSettle runs settle (deploy.DataHooks.MoveSettle, nil: none) apart and returns at
// once: a sync's callback holds that sync's slot. A stop waits for it through bg.
func startMoveSettle(ctx context.Context, bg *sync.WaitGroup, settle func(context.Context)) {
	if settle != nil {
		bg.Go(func() { settle(ctx) })
	}
}

// settledAfterJob is true of the jobs after which a service on another server is settled by
// that server's resync.
func settledAfterJob(kind string) bool {
	switch kind {
	case jobs.KindVolumeBackup, jobs.KindVolumeBackupScheduled, jobs.KindVolumeRestore, jobs.KindVolumeLoad, jobs.KindServiceStop, jobs.KindServiceStart:
		return true
	}
	return false
}
