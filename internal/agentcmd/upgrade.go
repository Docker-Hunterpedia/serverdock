package agentcmd

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/signal"
	"strings"
	"sync/atomic"
	"syscall"

	"github.com/Docker-Hunterpedia/serverdock/internal/agent"
	"github.com/Docker-Hunterpedia/serverdock/internal/agentops"
	"github.com/Docker-Hunterpedia/serverdock/internal/agentupgrade"
	"github.com/Docker-Hunterpedia/serverdock/internal/release"
	"github.com/Docker-Hunterpedia/serverdock/internal/sdnotify"
)

// ExitHubTimeout is the exit status of a new program whose trial found no hub (plan 0032 D5).
const ExitHubTimeout = agentupgrade.ExitHubTimeout

var errHubTimeout = errors.New("no hub session within the upgrade trial")

// upgradeLayout is where this running program lives. It is the program's own path: the agent
// installed by serverdock has it in DATA/bin, and a development run does not (no upgrade then).
func upgradeLayout(data string) (agentupgrade.Layout, error) {
	exe, err := os.Executable()
	if err != nil {
		return agentupgrade.Layout{}, err
	}
	l := agentupgrade.Layout{Binary: strings.TrimSuffix(exe, " (deleted)"), Data: data}
	return l, l.Check()
}

// newUpgrader builds the upgrader of this program. Where the releases come from is the base URL
// recorded at install (SERVERDOCK_RELEASE_BASE_URL in agent.env, which only root can write); the
// hub names a version and nothing else.
func (a Agent) newUpgrader(l agentupgrade.Layout) (*agentupgrade.Upgrader, error) {
	base, err := release.ValidateBaseURL(os.Getenv(EnvBaseURL), release.DefaultBaseURL)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", EnvBaseURL, err)
	}
	f := release.Fetcher{UserAgent: "serverdock-agent-upgrade"}
	return &agentupgrade.Upgrader{
		Layout: l, Version: a.Version, Floor: a.Floor, Edge: a.StartEdge != nil,
		Source: func(v string) agentupgrade.Source { return agentupgrade.HTTPSource{Base: base, Version: v, Fetcher: f} },
		Keys:   release.ProductionKeys, FreeBytes: agentupgrade.FreeBytes,
	}, nil
}

// upgradeAdapter is agentops.Upgrader over an agentupgrade.Upgrader.
type upgradeAdapter struct {
	u       *agentupgrade.Upgrader
	restart func()
}

func (p upgradeAdapter) Upgrade(ctx context.Context, version string) (agent.UpgradeResult, bool, error) {
	r, err := p.u.Upgrade(ctx, agentupgrade.Request{Version: version})
	if err != nil {
		return agent.UpgradeResult{}, false, err
	}
	return agent.UpgradeResult{Accepted: r.Accepted, From: r.From, To: r.To}, !r.Noop, nil
}

func (p upgradeAdapter) Restart() { p.restart() }

func (p upgradeAdapter) Last() *agent.LastUpgrade {
	l := agentupgrade.LastFor(p.u.Layout, p.u.Version)
	if l == nil {
		return nil
	}
	return &agent.LastUpgrade{From: l.From, To: l.To, Phase: l.Phase, Reason: l.Reason, At: l.At}
}

var _ agentops.Upgrader = upgradeAdapter{}

// startUpgrade wires the upgrade of an enrolled agent that serverdock installed: the op, the
// last_upgrade report and the trial. cancel ends the process; timedOut is set when the trial found
// no hub. It returns what to add to the ops and the client.
func (a Agent) startUpgrade(data string, log *slog.Logger, cancel context.CancelFunc, timedOut *atomic.Bool) (agentops.Upgrader, *agentupgrade.Trial) {
	l, err := upgradeLayout(data)
	if err != nil {
		log.Debug("agent upgrade is off", "reason", err)
		return nil, nil
	}
	u, err := a.newUpgrader(l)
	if err != nil {
		log.Warn("agent upgrade is off", "err", err)
		return nil, nil
	}
	trial := agentupgrade.StartTrial(l, a.Version, log, agentupgrade.Hooks{}, agentupgrade.TrialWindow, func() {
		timedOut.Store(true)
		cancel()
	})
	return upgradeAdapter{u: u, restart: cancel}, trial
}

// notifyReady says READY=1 to systemd (the unit is Type=notify): the start-up checks are over.
func notifyReady(log *slog.Logger) {
	n, err := sdnotify.New(os.Getenv("NOTIFY_SOCKET"))
	if err != nil {
		log.Warn("NOTIFY_SOCKET is not usable", "err", err)
		return
	}
	if err := n.Ready(); err != nil {
		log.Warn("could not tell systemd that the agent is ready", "err", err)
	}
}

// upgradeMain is `upgrade [--version V] [--from DIR] [--downgrade-to V]`: run as the agent user.
func (a Agent) upgradeMain(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet(a.Prog+" upgrade", flag.ContinueOnError)
	fs.SetOutput(stderr)
	version := fs.String("version", "", "the release to install (default: the latest)")
	from := fs.String("from", "", "read the signed release files from this directory instead of the release server")
	down := fs.String("downgrade-to", "", "go back to this older release (by hand only; the hub never does this)")
	data := fs.String("data", DataDirDefault, "the agent's data directory")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if fs.NArg() != 0 {
		fmt.Fprintf(stderr, "%s upgrade: unexpected arguments\n", a.Prog)
		return 2
	}
	req := agentupgrade.Request{Version: *version}
	if *down != "" {
		if *version != "" && *version != *down {
			fmt.Fprintf(stderr, "%s upgrade: --version and --downgrade-to name different releases\n", a.Prog)
			return 2
		}
		req.Version, req.Downgrade = *down, true
	}
	l, err := upgradeLayout(*data)
	if err != nil {
		fmt.Fprintf(stderr, "%s upgrade: %v\n", a.Prog, err)
		return 1
	}
	u, err := a.newUpgrader(l)
	if err != nil {
		fmt.Fprintf(stderr, "%s upgrade: %v\n", a.Prog, err)
		return 1
	}
	if *from != "" {
		u.Source = func(string) agentupgrade.Source { return agentupgrade.DirSource{Dir: *from} }
	}
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGTERM, syscall.SIGINT)
	defer stop()
	res, err := u.Upgrade(ctx, req)
	if err != nil {
		fmt.Fprintf(stderr, "%s upgrade: %v. The running program is unchanged.\n", a.Prog, err)
		return 1
	}
	fmt.Fprintf(stdout, "The new program %s is in place (the old one, %s, is kept as %s.prev). Restart the agent to start it: sudo systemctl restart %s\nIt is on trial for %s: if it cannot start or reach the hub, the old one is put back.\n",
		res.To, res.From, l.Binary, UnitName, agentupgrade.TrialWindow)
	return 0
}

// guardMain is `upgrade-guard`: the OLD program, run before every start while .prev exists. It
// never fails the start.
func (a Agent) guardMain(args []string, stderr io.Writer) int {
	fs := flag.NewFlagSet(a.Prog+" upgrade-guard", flag.ContinueOnError)
	fs.SetOutput(stderr)
	data := fs.String("data", DataDirDefault, "the agent's data directory")
	if err := fs.Parse(args); err != nil || fs.NArg() != 0 {
		return 0
	}
	exe, err := os.Executable()
	if err != nil {
		return 0
	}
	l := agentupgrade.Layout{Binary: strings.TrimSuffix(exe, ".prev"), Data: *data}
	st, acted, err := agentupgrade.Guard(l, a.Version, agentupgrade.Hooks{})
	if err != nil {
		fmt.Fprintf(stderr, "%s upgrade-guard: %v\n", a.Prog, err)
		return 0
	}
	if acted {
		fmt.Fprintf(stderr, "%s upgrade-guard: %s -> %s: %s (%s)\n", a.Prog, st.From, st.To, st.Phase, st.Reason)
	}
	return 0
}

// DataDirDefault is the data directory of an installed agent, the default of the two commands.
const DataDirDefault = DataDir
