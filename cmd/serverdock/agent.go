package main

import (
	"context"
	"crypto/tls"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/agent"
	"github.com/Docker-Hunterpedia/serverdock/internal/agent/dockerapi"
	"github.com/Docker-Hunterpedia/serverdock/internal/agent/proxy"
	"github.com/Docker-Hunterpedia/serverdock/internal/agentops"
	"github.com/Docker-Hunterpedia/serverdock/internal/hub"
	"github.com/Docker-Hunterpedia/serverdock/internal/policy"
	"github.com/Docker-Hunterpedia/serverdock/internal/servers"
)

const agentMemLimit = 20 << 20

type agentConfig struct {
	Server        string
	CAFingerprint string // sha256:<hex> of the hub CA; required for wss
	ID            string
	DockerSocket  string
	Data          string
	ProxyListen   string // optional: run an embedded Caddy (bench scenario 4 footprint preview)
	ProxyUpstream string
	Token         string // from --agent-token-file or SD_AGENT_TOKEN; never logged
	TokenFile     string // --agent-token-file
	// Cert is the enrolled identity (DATA/identity, plan 0028); when set no token is used.
	Cert *tls.Certificate
}

func parseAgentFlags(args []string, stderr io.Writer) (agentConfig, error) {
	var c agentConfig
	fs := flag.NewFlagSet("agent", flag.ContinueOnError)
	fs.SetOutput(stderr)
	fs.StringVar(&c.Server, "server", "", "hub URL, wss://host:7443/agent/connect (ws:// only for loopback)")
	fs.StringVar(&c.CAFingerprint, "ca-fingerprint", "", "sha256:<hex> of the hub CA, printed by the server at startup (required for wss)")
	fs.StringVar(&c.ID, "id", "", "agent id (letters, digits, _ . -); for an enrolled server it comes from the certificate and may be left out")
	fs.StringVar(&c.DockerSocket, "docker-socket", dockerapi.DefaultSocket, "Docker socket path")
	fs.StringVar(&c.Data, "data", "/data", "data directory: the enrolled identity (identity/) and Caddy storage when the proxy is enabled")
	fs.StringVar(&c.ProxyListen, "proxy-listen", "", "optional: run an embedded Caddy on this address")
	fs.StringVar(&c.ProxyUpstream, "proxy-upstream", "", "upstream host:port for the optional proxy")
	fs.StringVar(&c.TokenFile, "agent-token-file", "", "a file that holds the agent token, owned by the user the agent runs as with no group or other permission (instead of the SD_AGENT_TOKEN environment variable)")
	if err := fs.Parse(args); err != nil {
		return c, err
	}
	if fs.NArg() != 0 {
		return c, fmt.Errorf("unexpected arguments: %v", fs.Args())
	}
	if err := (&agent.ClientConfig{URL: c.Server, CAFingerprint: c.CAFingerprint}).Validate(); err != nil {
		return c, fmt.Errorf("--server: %w", err)
	}
	if c.ID == "" && !agent.HasIdentity(c.Data) {
		return c, errors.New("--id is required (or enroll this server first: serverdock agent enroll)")
	}
	if (c.ProxyListen == "") != (c.ProxyUpstream == "") {
		return c, errors.New("--proxy-listen and --proxy-upstream go together")
	}
	return c, nil
}

func agentMain(args []string, stderr io.Writer) int {
	if len(args) > 0 && args[0] == "enroll" {
		return agentEnrollMain(args[1:], stderr)
	}
	cfg, err := parseAgentFlags(args, stderr)
	if err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		fmt.Fprintln(stderr, "serverdock agent:", err)
		return 2
	}
	if agent.HasIdentity(cfg.Data) {
		// An enrolled server connects with its certificate (plan 0028 D9); no token.
		cert, name, err := agent.LoadIdentity(cfg.Data, os.Geteuid(), time.Now())
		if err != nil {
			fmt.Fprintln(stderr, "serverdock agent:", err)
			return exitConfig
		}
		if cfg.ID != "" && !strings.EqualFold(cfg.ID, name) {
			fmt.Fprintf(stderr, "serverdock agent: --id %s does not match this server's certificate (%s); leave --id out\n", cfg.ID, name)
			return 2
		}
		if cfg.TokenFile != "" || os.Getenv("SD_AGENT_TOKEN") != "" {
			fmt.Fprintln(stderr, "serverdock agent: warning: this server is enrolled; the shared agent token is ignored (remove it)")
		}
		cfg.ID, cfg.Cert = name, cert
		return startAgentProcess(cfg, stderr)
	}
	var warnings []string
	if cfg.Token, err = resolveAgentToken(cfg.TokenFile, os.Getenv("SD_AGENT_TOKEN"), os.Geteuid(), func(m string) { warnings = append(warnings, m) }); err != nil {
		fmt.Fprintln(stderr, "serverdock agent:", err)
		return exitConfig
	}
	for _, w := range warnings {
		fmt.Fprintln(stderr, "serverdock agent: warning:", w)
	}
	if cfg.Token == "" {
		fmt.Fprintln(stderr, "serverdock agent: --agent-token-file or SD_AGENT_TOKEN is required")
		return 2
	}
	if err := hub.ValidateToken(cfg.Token); err != nil {
		fmt.Fprintln(stderr, "serverdock agent: SD_AGENT_TOKEN:", err)
		return 2
	}
	return startAgentProcess(cfg, stderr)
}

func startAgentProcess(cfg agentConfig, stderr io.Writer) int {
	applyMemLimit(agentMemLimit)
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGTERM, syscall.SIGINT)
	defer stop()
	log := slog.New(slog.NewTextHandler(stderr, nil))
	if err := runAgent(ctx, cfg, log); err != nil {
		log.Error("agent stopped", "err", err)
		if errors.Is(err, errIdentityUnusable) {
			return exitConfig // restarting cannot help: enroll again
		}
		return 1
	}
	return 0
}

// runAgent dials out to the server and reconnects until ctx is cancelled. The
// agent opens no listening ports itself (the optional proxy is a footprint
// preview only).
func runAgent(ctx context.Context, cfg agentConfig, log *slog.Logger) error {
	if cfg.ProxyListen != "" {
		if err := proxy.Load(proxy.Config{DataDir: cfg.Data, Listen: cfg.ProxyListen, Upstream: cfg.ProxyUpstream}); err != nil {
			return err
		}
		defer proxy.Stop()
	}
	// The agent's own instance id (plan 0031 D3): made once, kept across enrollments,
	// never read from a request. Every ownership rule uses it, `logs` included.
	instance, err := agent.LoadOrCreateInstance(cfg.Data, os.Geteuid())
	if err != nil {
		return fmt.Errorf("%w: %w", errIdentityUnusable, err)
	}
	docker := dockerapi.New(cfg.DockerSocket)
	defer docker.Close()
	logDockerVersion(ctx, docker, log)
	cc := agent.ClientConfig{
		URL: cfg.Server, CAFingerprint: cfg.CAFingerprint, Token: cfg.Token, Cert: cfg.Cert, ID: cfg.ID, Log: log,
		Logs: dockerapi.NewOwnedLogs(docker, instance), Version: version,
	}
	if cfg.Cert != nil {
		ops, err := remoteOps(docker, instance, cfg.Data, log)
		if err != nil {
			return err
		}
		cc.Ops = ops
	}
	if cfg.Cert != nil {
		cc.Reload = func() (*tls.Certificate, string, error) {
			cert, name, err := agent.LoadIdentity(cfg.Data, os.Geteuid(), time.Now())
			if err != nil {
				return nil, "", fmt.Errorf("%w: %w", errIdentityUnusable, err)
			}
			return cert, name, nil
		}
	}
	return agent.RunClient(ctx, cc)
}

// remoteOps builds the handlers an enrolled agent serves (plan 0031 D2). The agent serves
// only the EnrolledOK and RemoteOK ops from this map, whatever it holds: its serving mode
// leaves every local-only op out of the table.
func remoteOps(docker *dockerapi.Client, instance, data string, log *slog.Logger) (map[string]agent.Handler, error) {
	return agentops.Handlers(remoteDeps(docker, instance, data, log))
}

// remoteDeps is the least-privilege wiring of an enrolled agent (plan 0031 D3): Remote on,
// no bind check (bind mounts off), no S3 dialer, no loopback registry, no uploads manager.
// TestRemoteDepsAreLeastPrivilege pins it.
func remoteDeps(docker *dockerapi.Client, instance, data string, log *slog.Logger) agentops.Deps {
	d := agentops.Deps{Docker: docker, Instance: instance, CheckCreate: policy.CheckCreateAgent, Remote: true, Version: version, Log: log}
	if data != "" {
		d.PulledFile = filepath.Join(data, "pulled-images.json")
	}
	return d
}

// errIdentityUnusable: the enrolled identity can no longer be used (expired,
// damaged, removed); the agent exits with the configuration code.
var errIdentityUnusable = errors.New("this server's identity cannot be used")

// logDockerVersion logs the engine and negotiated API once at startup. A
// missing or old Docker is reported, not fatal: the daemon may start later and
// negotiation is retried on the next call.
func logDockerVersion(ctx context.Context, c *dockerapi.Client, log *slog.Logger) {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	engine, api, err := c.Info(ctx)
	if err != nil {
		log.Warn("docker not usable yet", "err", err)
		return
	}
	log.Info("docker engine", "version", engine, "api", api)
}

// agentEnrollMain implements `serverdock agent enroll` (plan 0028 D9): make a key on
// this server, send a certificate request with the one-time token from the hub
// admin, and store the certificate in DATA/identity. The token comes from a file
// (mode 0600, owned by this user) or SD_ENROLL_TOKEN, never from the command line.
func agentEnrollMain(args []string, stderr io.Writer) int {
	fs := flag.NewFlagSet("agent enroll", flag.ContinueOnError)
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
		fmt.Fprintf(stderr, "serverdock agent enroll: unexpected arguments: %v (the token goes in --enroll-token-file, never on the command line)\n", fs.Args())
		return 2
	}
	env := os.Getenv("SD_ENROLL_TOKEN")
	var tok string
	switch {
	case *tokenFile != "" && env != "":
		fmt.Fprintln(stderr, "serverdock agent enroll: both --enroll-token-file and SD_ENROLL_TOKEN are set; use only the file")
		return 2
	case *tokenFile != "":
		var err error
		if tok, err = readTokenFile("--enroll-token-file", *tokenFile, os.Geteuid(), validEnrollToken); err != nil {
			fmt.Fprintln(stderr, "serverdock agent enroll:", err)
			return exitConfig
		}
	case env != "":
		if err := validEnrollToken(env); err != nil {
			fmt.Fprintln(stderr, "serverdock agent enroll: SD_ENROLL_TOKEN:", err)
			return 2
		}
		tok = env
	default:
		fmt.Fprintln(stderr, "serverdock agent enroll: --enroll-token-file or SD_ENROLL_TOKEN is required")
		return 2
	}
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGTERM, syscall.SIGINT)
	defer stop()
	name, err := agent.Enroll(ctx, agent.EnrollConfig{URL: *server, CAFingerprint: *fp, Token: tok, Data: *data, Force: *force, Euid: os.Geteuid(), Warn: func(m string) { fmt.Fprintln(stderr, "serverdock agent enroll: warning:", m) }})
	if err != nil {
		fmt.Fprintln(stderr, "serverdock agent enroll:", err)
		return 1
	}
	fmt.Fprintf(stderr, "Enrolled as %s. The identity is in %s; the token is used up (delete its file).\nStart the agent: serverdock agent --server %s --ca-fingerprint %s --data %s\n",
		name, *data+"/"+agent.IdentityDir, shellQuote(*server), shellQuote(*fp), shellQuote(*data))
	return 0
}

func validEnrollToken(tok string) error {
	if !servers.ValidTokenFormat(tok) {
		return errors.New("this is not an enrollment token (sde_ followed by 43 characters)")
	}
	return nil
}
