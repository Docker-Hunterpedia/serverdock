package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/agent"
	"github.com/Docker-Hunterpedia/serverdock/internal/agent/dockerapi"
	"github.com/Docker-Hunterpedia/serverdock/internal/agent/proxy"
	"github.com/Docker-Hunterpedia/serverdock/internal/hub"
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
}

func parseAgentFlags(args []string, stderr io.Writer) (agentConfig, error) {
	var c agentConfig
	fs := flag.NewFlagSet("agent", flag.ContinueOnError)
	fs.SetOutput(stderr)
	fs.StringVar(&c.Server, "server", "", "hub URL, wss://host:7443/agent/connect (ws:// only for loopback)")
	fs.StringVar(&c.CAFingerprint, "ca-fingerprint", "", "sha256:<hex> of the hub CA, printed by the server at startup (required for wss)")
	fs.StringVar(&c.ID, "id", "", "agent id (letters, digits, _ . -)")
	fs.StringVar(&c.DockerSocket, "docker-socket", dockerapi.DefaultSocket, "Docker socket path")
	fs.StringVar(&c.Data, "data", "/data", "data directory (Caddy storage when the proxy is enabled)")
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
	if c.ID == "" {
		return c, errors.New("--id is required")
	}
	if (c.ProxyListen == "") != (c.ProxyUpstream == "") {
		return c, errors.New("--proxy-listen and --proxy-upstream go together")
	}
	return c, nil
}

func agentMain(args []string, stderr io.Writer) int {
	cfg, err := parseAgentFlags(args, stderr)
	if err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		fmt.Fprintln(stderr, "serverdock agent:", err)
		return 2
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
	applyMemLimit(agentMemLimit)
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGTERM, syscall.SIGINT)
	defer stop()
	log := slog.New(slog.NewTextHandler(stderr, nil))
	if err := runAgent(ctx, cfg, log); err != nil {
		log.Error("agent stopped", "err", err)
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
	docker := dockerapi.New(cfg.DockerSocket)
	defer docker.Close()
	logDockerVersion(ctx, docker, log)
	return agent.RunClient(ctx, agent.ClientConfig{
		URL: cfg.Server, CAFingerprint: cfg.CAFingerprint, Token: cfg.Token, ID: cfg.ID, Log: log,
		Logs: docker, Version: version,
	})
}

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
