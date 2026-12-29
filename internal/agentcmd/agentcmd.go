// Package agentcmd is the agent command: the flags, `run`, `enroll`, the enrolled ops wiring
// and the memory limit. Both mains call it: the full serverdock (`serverdock agent`, which
// can also run the edge proxy) and the slim worker agent (cmd/serverdock-agent, no Caddy).
// It imports no proxy: the full binary supplies the edge through Agent.StartEdge (plan 0032 D1).
package agentcmd

import (
	"context"
	"crypto/tls"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"net"
	"os"
	"os/signal"
	"path/filepath"
	"regexp"
	"runtime/debug"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/agent"
	"github.com/Docker-Hunterpedia/serverdock/internal/agent/dockerapi"
	"github.com/Docker-Hunterpedia/serverdock/internal/agentops"
	"github.com/Docker-Hunterpedia/serverdock/internal/netprobe"
	"github.com/Docker-Hunterpedia/serverdock/internal/policy"
)

// The soft memory limits of plan 0031 D7: a worker-only agent and one that runs the edge
// proxy (Caddy's certificate cache and TLS state), each below the unit's MemoryHigh.
const (
	agentMemLimit      = 20 << 20
	agentProxyMemLimit = 80 << 20
)

// ExitConfig is the exit code for a refusal a restart cannot fix (systemd's
// RestartPreventExitStatus lists it).
const ExitConfig = 78

// Agent is one agent command: the program's name for messages, its version, and, in the
// full binary only, how to start the edge proxy. A nil StartEdge is the slim worker
// agent: it has no --proxy flag and runs no Caddy.
type Agent struct {
	Prog    string // "serverdock agent" or "serverdock-agent"
	Version string
	Floor   string // this build's security floor (for the agent's own upgrade checks)
	// StartEdge starts the edge proxy for cfg and returns what the ops need and a stop func.
	StartEdge func(cfg Config, log *slog.Logger) (*Edge, func(), error)
}

// MemLimitFor is the soft memory limit by mode.
func MemLimitFor(proxy bool) int64 {
	if proxy {
		return agentProxyMemLimit
	}
	return agentMemLimit
}

// Config is the parsed agent command line.
type Config struct {
	Server        string
	CAFingerprint string // sha256:<hex> of the hub CA; required for wss
	ID            string
	DockerSocket  string
	Data          string
	// Proxy runs the embedded Caddy in edge mode for this server's own app domains (plan 0031
	// D1); HTTPListen and HTTPSListen are its listen addresses (default :80 and :443).
	Proxy       bool
	HTTPListen  string
	HTTPSListen string
	// AppIPv6 is --app-ipv6=on (plan 0043, E).
	AppIPv6 bool
	// DockerPage is --docker-page (plan 0046 C): what the panel may see and remove of this
	// server's Docker. Only root on this server sets it, in the unit file.
	DockerPage string
	// Cert is the enrolled identity (DATA/identity, plan 0028); when set no token is used.
	Cert *tls.Certificate
}

func (a Agent) ParseFlags(args []string, stderr io.Writer) (Config, error) {
	var c Config
	fs := flag.NewFlagSet(a.Prog, flag.ContinueOnError)
	fs.SetOutput(stderr)
	fs.StringVar(&c.Server, "server", "", "hub URL, wss://host:7443/agent/connect (ws:// only for loopback)")
	fs.StringVar(&c.CAFingerprint, "ca-fingerprint", "", "sha256:<hex> of the hub CA, printed by the server at startup (required for wss)")
	fs.StringVar(&c.ID, "id", "", "optional: this server's name; it comes from the certificate and must match it if given")
	fs.StringVar(&c.DockerSocket, "docker-socket", dockerapi.DefaultSocket, "Docker socket path")
	fs.StringVar(&c.Data, "data", "/data", "data directory: the enrolled identity (identity/) and Caddy storage when the proxy is enabled")
	appIPv6 := fs.String("app-ipv6", "off", AppIPv6Help)
	fs.StringVar(&c.DockerPage, "docker-page", agentops.DockerPageOwn, "what the panel may see of this server's Docker: own (ServerDock's objects), view (everything, nothing of others removable) or clean (also remove others' unused objects, without anybody here confirming it)")
	if a.StartEdge != nil {
		fs.BoolVar(&c.Proxy, "proxy", false, "serve this server's own app domains from an embedded Caddy on :80 and :443 (an enrolled server; the full serverdock binary)")
		fs.StringVar(&c.HTTPListen, "http-listen", ":80", "with --proxy: the HTTP listen address (ACME HTTP-01 and the redirect to https)")
		fs.StringVar(&c.HTTPSListen, "https-listen", ":443", "with --proxy: the HTTPS listen address")
	}
	if err := fs.Parse(args); err != nil {
		if a.StartEdge == nil && strings.Contains(err.Error(), "flag provided but not defined: -proxy") {
			return c, errors.New("--proxy is not part of the worker agent: a server that serves domains runs the full serverdock binary as `serverdock agent --proxy`")
		}
		return c, err
	}
	if fs.NArg() != 0 {
		return c, fmt.Errorf("unexpected arguments: %v", fs.Args())
	}
	var err error
	if c.AppIPv6, err = ParseAppIPv6(*appIPv6); err != nil {
		return c, err
	}
	switch c.DockerPage {
	case agentops.DockerPageOwn, agentops.DockerPageView, agentops.DockerPageClean:
	default:
		return c, errors.New("--docker-page is own, view or clean")
	}
	if err := (&agent.ClientConfig{URL: c.Server, CAFingerprint: c.CAFingerprint}).Validate(); err != nil {
		return c, fmt.Errorf("--server: %w", err)
	}
	set := map[string]bool{}
	fs.Visit(func(f *flag.Flag) { set[f.Name] = true })
	if !c.Proxy && (set["http-listen"] || set["https-listen"]) {
		return c, errors.New("--http-listen and --https-listen need --proxy")
	}
	if c.Proxy {
		for _, l := range []struct{ flag, addr string }{{"--http-listen", c.HTTPListen}, {"--https-listen", c.HTTPSListen}} {
			if _, port, err := net.SplitHostPort(l.addr); err != nil {
				return c, fmt.Errorf("%s %q: %w", l.flag, l.addr, err)
			} else if n, err := strconv.Atoi(port); err != nil || n < 1 || n > 65535 {
				return c, fmt.Errorf("%s %q: the port must be 1 to 65535", l.flag, l.addr)
			}
		}
		if c.HTTPListen == c.HTTPSListen {
			return c, errors.New("--http-listen and --https-listen are the same address")
		}
	}
	return c, nil
}

// Main runs the agent command: `enroll`, or the agent itself (also spelled `run`).
func (a Agent) Main(args []string, stderr io.Writer) int {
	// The helper of a connection test runs this program (plan 0053).
	if len(args) > 0 && args[0] == "net-probe" {
		return netprobe.Main(args[1:], os.Stdout)
	}
	if len(args) > 0 && args[0] == "enroll" {
		return a.enrollMain(args[1:], stderr)
	}
	if len(args) > 0 && args[0] == "install" {
		return a.Install(args[1:], stderr)
	}
	if len(args) > 0 && args[0] == "upgrade" {
		return a.upgradeMain(args[1:], os.Stdout, stderr)
	}
	if len(args) > 0 && args[0] == "builder" {
		return a.builderMain(args[1:], os.Stdout, stderr, os.Geteuid())
	}
	if len(args) > 0 && args[0] == "upgrade-guard" {
		return a.guardMain(args[1:], stderr)
	}
	if len(args) > 0 && args[0] == "run" {
		args = args[1:]
	}
	cfg, err := a.ParseFlags(args, stderr)
	if err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		fmt.Fprintln(stderr, a.Prog+":", err)
		return 2
	}
	if !agent.HasIdentity(cfg.Data) {
		// The shared agent token was removed (plan 0031 D13): a server connects with the
		// certificate it was enrolled with, and a restart cannot fix a missing one.
		fmt.Fprintf(stderr, "%s: this server is not enrolled: run %s enroll (the shared token was removed in %s)\n", a.Prog, a.Prog, a.Version)
		return ExitConfig
	}
	// An enrolled server connects with its certificate (plan 0028 D9).
	cert, name, err := agent.LoadIdentity(cfg.Data, os.Geteuid(), time.Now())
	if err != nil {
		fmt.Fprintln(stderr, a.Prog+":", err)
		return ExitConfig
	}
	if cfg.ID != "" && !strings.EqualFold(cfg.ID, name) {
		fmt.Fprintf(stderr, a.Prog+": --id %s does not match this server's certificate (%s); leave --id out\n", cfg.ID, name)
		return 2
	}
	cfg.ID, cfg.Cert = name, cert
	return a.startProcess(cfg, stderr)
}

func (a Agent) startProcess(cfg Config, stderr io.Writer) int {
	applyMemLimit(MemLimitFor(cfg.Proxy))
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGTERM, syscall.SIGINT)
	defer stop()
	log := slog.New(slog.NewTextHandler(stderr, nil))
	if err := a.Run(ctx, cfg, log); err != nil {
		log.Error("agent stopped", "err", err)
		return exitCode(err) // 78: enroll again; 75: the guard decides (plan 0032 D5)
	}
	return 0
}

// Run dials out to the server and reconnects until ctx is cancelled. With --proxy it
// first starts the edge proxy and applies the routes it saved, so a server whose hub is
// down serves its apps again; the agent's listening ports are those of that proxy only.
func (a Agent) Run(ctx context.Context, cfg Config, log *slog.Logger) error {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	var timedOut atomic.Bool
	if cfg.Proxy && cfg.Cert == nil {
		return errors.New("--proxy needs an enrolled server")
	}
	// The agent's own instance id (plan 0031 D3): made once, kept across enrollments,
	// never read from a request. Every ownership rule uses it, `logs` included.
	instance, err := agent.LoadOrCreateInstance(cfg.Data, os.Geteuid())
	if err != nil {
		return fmt.Errorf("%w: %w", errIdentityUnusable, err)
	}
	docker := dockerapi.New(cfg.DockerSocket)
	defer docker.Close()
	LogDockerVersion(ctx, docker, log)
	var edge *Edge
	if cfg.Proxy {
		if a.StartEdge == nil {
			return errors.New("--proxy is not part of the worker agent")
		}
		e, stop, err := a.StartEdge(cfg, log)
		if err != nil {
			return fmt.Errorf("start the edge proxy: %w", err)
		}
		defer stop()
		edge = e
		log.Info("edge proxy listening", "http", cfg.HTTPListen, "https", cfg.HTTPSListen)
	}
	cc := agent.ClientConfig{
		URL: cfg.Server, CAFingerprint: cfg.CAFingerprint, Cert: cfg.Cert, ID: cfg.ID, Log: log,
		Logs: dockerapi.NewOwnedLogs(docker, instance), Version: a.Version,
	}
	if cfg.Cert != nil {
		deps := RemoteDeps(docker, instance, cfg.Data, a.Version, log, edge)
		deps.AppIPv6, deps.DockerPage = cfg.AppIPv6, cfg.DockerPage
		// The renewal's key and certificate files (plan 0033): the agent serves identity_csr and
		// identity_install, and its dial loop dials with a complete renewal pair first.
		renew := &agent.Renewer{Data: cfg.Data, Euid: os.Geteuid(), CAFingerprint: cfg.CAFingerprint}
		deps.Identity = renew
		cc.ReloadNext = func() *tls.Certificate { return agent.LoadNext(cfg.Data, os.Geteuid(), time.Now(), cfg.ID) }
		cc.PromoteNext = func() error { return agent.PromoteNext(cfg.Data, os.Geteuid()) }
		cc.DropNext = func() { agent.DropNext(cfg.Data, os.Geteuid()) }
		up, trial := a.startUpgrade(cfg.Data, log, cancel, &timedOut)
		defer trial.Stop()
		deps.Upgrade = up
		if trial != nil {
			cc.OnHello = trial.Hello
		}
		ops, err := agentops.Handlers(deps)
		if err != nil {
			return err
		}
		cc.Ops = ops
		beforeDial(ctx, ops, edge, log)
		// What a build left that an earlier process of the agent was running goes (plan 0045,
		// crash point 12); on a server that is no builder (any more), the caches go too.
		if deps.Builder != nil {
			go sweepBuilder(ctx, cfg.Data, deps.Builder, log)
		}
		cc.Reload = func() (*tls.Certificate, string, error) {
			cert, name, err := agent.LoadIdentity(cfg.Data, os.Geteuid(), time.Now())
			if err != nil {
				return nil, "", fmt.Errorf("%w: %w", errIdentityUnusable, err)
			}
			return cert, name, nil
		}
	}
	notifyReady(log) // READY=1: everything above (identity, edge proxy, handlers) is up
	err = agent.RunClient(ctx, cc)
	if timedOut.Load() {
		return errHubTimeout
	}
	return err
}

// Edge is what an agent started with --proxy wires into its handlers.
type Edge struct {
	Applier     agentops.RouteApplier
	HTTP, HTTPS string
	Store       *agentops.ProxyStateStore
	// NewTunnel makes what runs this server's tunnel (plan 0041). The full binary sets it, so
	// the worker agent does not carry that code.
	NewTunnel func(docker *dockerapi.Client, instance, data string, log *slog.Logger) agentops.TunnelRunner
	// Guard protects the apps (plan 0040). The full binary sets it, for the same reason.
	Guard agentops.Guard
	// SiteCerts keeps the certificates made on this server (plan 0046 D). The full binary
	// sets it; its files are read before the saved routes are applied.
	SiteCerts agentops.SiteCerts
}

// beforeDial is what an enrolled agent does for its apps before it reaches the hub. The routes
// come first: a slow Docker must not leave every app of the server without them.
func beforeDial(ctx context.Context, ops map[string]agent.Handler, edge *Edge, log *slog.Logger) {
	if edge != nil {
		// The last saved route list, so the apps are served whether or not the hub is
		// reachable (plan 0031 D7). Plan 0040: the saved policies first, so no app is served
		// without its own.
		if edge.Guard != nil {
			edge.Guard.Load(ctx)
		}
		agentops.RestoreProxyState(ctx, edge.Store, ops[agent.OpProxyApply], log)
	}
	// An app that a cut-off volume copy left stopped is started.
	agentops.RecoverCopies(ctx, ops[agent.OpContainerList], log)
}

// RemoteOps builds the handlers an enrolled agent serves (plan 0031 D2). The agent serves
// only the EnrolledOK and RemoteOK ops from this map, whatever it holds: its serving mode
// leaves every local-only op out of the table. edge is nil without --proxy.
func RemoteOps(docker *dockerapi.Client, instance, data, version string, log *slog.Logger, edge *Edge) (map[string]agent.Handler, error) {
	return agentops.Handlers(RemoteDeps(docker, instance, data, version, log, edge))
}

// RemoteDeps is the least-privilege wiring of an enrolled agent (plan 0031 D3): Remote on,
// no bind check (bind mounts off), no S3 dialer, no loopback registry, no uploads manager.
// The proxy applier is wired only with --proxy. TestRemoteDepsAreLeastPrivilege pins it.
func RemoteDeps(docker *dockerapi.Client, instance, data, version string, log *slog.Logger, edge *Edge) agentops.Deps {
	d := agentops.Deps{Docker: docker, Instance: instance, CheckCreate: policy.CheckCreateAgent, Remote: true, Version: version, Log: log,
		AppSubnet: ownAppSubnet(docker, instance)}
	if data != "" {
		d.PulledFile = filepath.Join(data, "pulled-images.json")
		d.Data = data // plan 0043, E: the record of Docker's filter
		d.Builder = newBuilder(docker, instance, data, log)
	}
	if edge != nil {
		d.SiteCerts = edge.SiteCerts // plan 0046 D
		d.Proxy = edge.Applier
		if edge.NewTunnel != nil { // only beside the proxy (plan 0041)
			d.Tunnel = edge.NewTunnel(docker, instance, data, log)
		}
		d.Guard = edge.Guard
		d.ProxyFacts = agentops.ProxyFacts{On: true, HTTP: edge.HTTP, HTTPS: edge.HTTPS}
		d.ProxyStore = edge.Store
	}
	return d
}

// ownAppSubnet reads the subnet of this agent's own app network, or "" while there is none
// (or it is not ours). proxy_apply checks every upstream against it; it reads on each call.
func ownAppSubnet(docker *dockerapi.Client, instance string) func(context.Context) (string, error) {
	return func(ctx context.Context) (string, error) {
		n, err := docker.NetworkInspect(ctx, agentops.NetworkName(instance))
		switch {
		case errors.Is(err, dockerapi.ErrNotFound):
			return "", nil
		case err != nil:
			return "", err
		case n.Labels[agentops.LabelInstance] != instance:
			return "", nil
		}
		return n.Subnet, nil
	}
}

// errIdentityUnusable: the enrolled identity can no longer be used (expired,
// damaged, removed); the agent exits with the configuration code.
var errIdentityUnusable = errors.New("this server's identity cannot be used")

// LogDockerVersion logs the engine and negotiated API once at startup. A
// missing or old Docker is reported, not fatal: the daemon may start later and
// negotiation is retried on the next call.
func LogDockerVersion(ctx context.Context, c *dockerapi.Client, log *slog.Logger) {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	engine, api, err := c.Info(ctx)
	if err != nil {
		log.Warn("docker not usable yet", "err", err)
		return
	}
	log.Info("docker engine", "version", engine, "api", api)
}

// enrollMain implements `serverdock agent enroll` (plan 0028 D9): make a key on
// this server, send a certificate request with the one-time token from the hub
// admin, and store the certificate in DATA/identity. The token comes from a file
// (mode 0600, owned by this user) or SD_ENROLL_TOKEN, never from the command line.
func (a Agent) enrollMain(args []string, stderr io.Writer) int {
	fs := flag.NewFlagSet(a.Prog+" enroll", flag.ContinueOnError)
	fs.SetOutput(stderr)
	server := fs.String("server", "", "hub URL, wss://host:7443/agent/connect (the hub admin's servers add prints it)")
	fp := fs.String("ca-fingerprint", "", "sha256:<hex> of the hub CA (printed with the token)")
	data := fs.String("data", "/data", "data directory; the identity goes in its identity/ folder")
	tokenFile := fs.String("enroll-token-file", "", "a file holding the one-time enrollment token (owned by this user, mode 600); or set SD_ENROLL_TOKEN")
	force := fs.Bool("force", false, "replace this server's identity (kept if the new enrollment fails)")
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		return 2
	}
	if fs.NArg() != 0 {
		fmt.Fprintf(stderr, a.Prog+" enroll: unexpected arguments: %v (the token goes in --enroll-token-file, never on the command line)\n", fs.Args())
		return 2
	}
	env := os.Getenv("SD_ENROLL_TOKEN")
	var tok string
	switch {
	case *tokenFile != "" && env != "":
		fmt.Fprintln(stderr, a.Prog+" enroll: both --enroll-token-file and SD_ENROLL_TOKEN are set; use only the file")
		return 2
	case *tokenFile != "":
		var err error
		if tok, err = ReadTokenFile("--enroll-token-file", *tokenFile, os.Geteuid(), ValidEnrollToken); err != nil {
			fmt.Fprintln(stderr, a.Prog+" enroll:", err)
			return ExitConfig
		}
	case env != "":
		if err := ValidEnrollToken(env); err != nil {
			fmt.Fprintln(stderr, a.Prog+" enroll: SD_ENROLL_TOKEN:", err)
			return 2
		}
		tok = env
	default:
		fmt.Fprintln(stderr, a.Prog+" enroll: --enroll-token-file or SD_ENROLL_TOKEN is required")
		return 2
	}
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGTERM, syscall.SIGINT)
	defer stop()
	name, err := agent.Enroll(ctx, agent.EnrollConfig{URL: *server, CAFingerprint: *fp, Token: tok, Data: *data, Force: *force, Euid: os.Geteuid(), Warn: func(m string) { fmt.Fprintln(stderr, a.Prog+" enroll: warning:", m) }})
	if err != nil {
		fmt.Fprintln(stderr, a.Prog+" enroll:", err)
		return 1
	}
	removed, err := clearPolicies(*data)
	if removed {
		fmt.Fprintln(stderr, "Removed the protection rules and request logs saved for the hub before.")
	}
	if err != nil {
		fmt.Fprintln(stderr, a.Prog+" enroll: warning:", err)
	}
	fmt.Fprintf(stderr, "Enrolled as %s. The identity is in %s; the token is used up (delete its file).\nStart the agent: %s --server %s --ca-fingerprint %s --data %s\n",
		name, *data+"/"+agent.IdentityDir, a.Prog, shellQuote(*server), shellQuote(*fp), shellQuote(*data))
	return 0
}

// requestLogDir is reqlog.Dir (a test keeps the two the same): the worker agent does not link
// that package.
const requestLogDir = "requests"

// clearPolicies removes what was saved for another hub (plan 0040): the protection policies
// and the request logs. Its service numbers name other apps than the new one's, which could
// read another app's visitors. removed says whether there was anything.
func clearPolicies(data string) (removed bool, err error) {
	var failed []string
	for _, name := range []string{agentops.GuardDir, requestLogDir} {
		dir := filepath.Join(data, name)
		if _, serr := os.Lstat(dir); errors.Is(serr, os.ErrNotExist) {
			continue
		}
		if os.RemoveAll(dir) != nil {
			failed = append(failed, dir)
		} else {
			removed = true
		}
	}
	if failed != nil {
		return removed, fmt.Errorf("the protection rules or request logs saved for the hub before could not be removed: delete %s by hand", strings.Join(failed, " and "))
	}
	return removed, nil
}

// enrollTokenRE is the shape of an enrollment token (servers.ValidTokenFormat; a test keeps the
// two the same). The agent side does not import the control plane.
var enrollTokenRE = sync.OnceValue(func() *regexp.Regexp { return regexp.MustCompile(`^sde_[A-Za-z0-9_-]{43}$`) })

// ValidEnrollToken checks the shape of an enrollment token.
func ValidEnrollToken(tok string) error {
	if !enrollTokenRE().MatchString(tok) {
		return errors.New("this is not an enrollment token (sde_ followed by 43 characters)")
	}
	return nil
}

// applyMemLimit sets a soft memory limit unless GOMEMLIMIT is set.
func applyMemLimit(limit int64) {
	if os.Getenv("GOMEMLIMIT") == "" {
		debug.SetMemoryLimit(limit)
	}
}

// shellQuote returns s as one shell word: unchanged when it holds only [A-Za-z0-9/._-] (and
// is not empty), else in single quotes with each embedded quote written as '\”.
func shellQuote(s string) string {
	safe := s != ""
	for _, c := range s {
		if !(c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '/' || c == '.' || c == '_' || c == '-') {
			safe = false
			break
		}
	}
	if safe {
		return s
	}
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}
