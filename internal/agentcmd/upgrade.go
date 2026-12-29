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
	"path/filepath"
	"strings"
	"sync/atomic"
	"syscall"

	"github.com/Docker-Hunterpedia/serverdock/internal/agent"
	"github.com/Docker-Hunterpedia/serverdock/internal/agentops"
	"github.com/Docker-Hunterpedia/serverdock/internal/agentupgrade"
	"github.com/Docker-Hunterpedia/serverdock/internal/release"
	"github.com/Docker-Hunterpedia/serverdock/internal/release/httpfetch"
	"github.com/Docker-Hunterpedia/serverdock/internal/sdnotify"
)

// ExitHubTimeout is the exit status of a new program whose trial found no hub (plan 0032 D5).
const ExitHubTimeout = agentupgrade.ExitHubTimeout

// executablePath and trialWindow are the seams of the tests: where this program is, and how long
// the trial waits for the hub.
var (
	executablePath = os.Executable
	trialWindow    = agentupgrade.TrialWindow
)

var errHubTimeout = errors.New("no hub session within the upgrade trial")

// upgradeLayout is where this running program lives. It is the program's own path: the agent
// installed by serverdock has it in DATA/bin, and a development run does not (no upgrade then).
func upgradeLayout(data string) (agentupgrade.Layout, error) {
	exe, err := executablePath()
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
	return a.upgraderFor(l, base), nil
}

func (a Agent) upgraderFor(l agentupgrade.Layout, base string) *agentupgrade.Upgrader {
	f := httpfetch.Fetcher{UserAgent: "serverdock-agent-upgrade"}
	return &agentupgrade.Upgrader{
		Layout: l, Version: a.Version, Floor: a.Floor, Edge: a.StartEdge != nil, RootKeys: KeysDir,
		Source: func(v string) agentupgrade.Source { return agentupgrade.HTTPSource{Base: base, Version: v, Fetcher: f} },
		Keys:   release.ProductionKeys, FreeBytes: agentupgrade.FreeBytes,
	}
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
	// Before anything else (the proxy state is restored after this): an upgrade.json that says this
	// very version is on trial is a swap that did not take, and would refuse every later upgrade.
	if st, acted, err := agentupgrade.Reconcile(l, a.Version, agentupgrade.Hooks{}); err != nil {
		log.Warn("upgrade: could not settle the last upgrade", "err", err)
	} else if acted {
		log.Warn("upgrade: the last upgrade did not take; the old program is running", "to", st.To, "reason", st.Reason)
	}
	u, err := a.newUpgrader(l)
	if err != nil {
		log.Warn("agent upgrade is off", "err", err)
		return nil, nil
	}
	trial := agentupgrade.StartTrial(l, a.Version, log, agentupgrade.Hooks{}, trialWindow, func() {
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
	baseURL := fs.String("base-url", "", "where to fetch the signed release files (https); needed by hand, because the address recorded at install is in the service's environment, which this command does not see")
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
	// By hand, as the user that owns the program (it replaces its own file): not root, not anyone else.
	if err := ownsBinDir(l, os.Geteuid(), a.StartEdge != nil); err != nil {
		fmt.Fprintf(stderr, "%s upgrade: %v\n", a.Prog, err)
		return 1
	}
	var u *agentupgrade.Upgrader
	switch {
	case *from != "":
		u = a.upgraderFor(l, release.DefaultBaseURL)
		u.Source = func(string) agentupgrade.Source { return agentupgrade.DirSource{Dir: *from} }
		fmt.Fprintf(stdout, "Reading the signed release files from %s\n", *from)
	default:
		// The recorded address is in agent.env (root's, read by systemd): not here. Take it from
		// --base-url, or from the environment when the caller put it there; never guess the official one.
		raw := *baseURL
		if raw == "" {
			raw = os.Getenv(EnvBaseURL)
		}
		if raw == "" {
			fmt.Fprintf(stderr, "%s upgrade: the release address is not known here (the address recorded at install is in %s, which only root can read). Give it with --base-url; the official one is %s. Nothing was changed.\n", a.Prog, EnvFile, release.DefaultBaseURL)
			return 2
		}
		base, err := release.ValidateBaseURL(raw, release.DefaultBaseURL)
		if err != nil {
			fmt.Fprintf(stderr, "%s upgrade: the release address: %v\n", a.Prog, err)
			return 2
		}
		u = a.upgraderFor(l, base)
		fmt.Fprintf(stdout, "Fetching the signed release from %s\n", base)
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
	exe, err := executablePath()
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

// ownsBinDir refuses a manual upgrade run by anyone but the user that owns the program's directory:
// it replaces the program's file and keeps its old one, which only that user may do, and a root
// run would leave files that user then cannot replace.
func ownsBinDir(l agentupgrade.Layout, euid int, edge bool) error {
	dir := filepath.Dir(l.Binary)
	st, err := os.Lstat(dir)
	if err != nil || !st.IsDir() {
		return fmt.Errorf("%s is not a directory: %v", dir, err)
	}
	sys, ok := st.Sys().(*syscall.Stat_t)
	if !ok || int(sys.Uid) != euid {
		cmd := l.Binary
		if edge {
			cmd += " agent"
		}
		return fmt.Errorf("run this as the agent user, which owns %s: sudo -u %s %s upgrade", dir, InstallUser, cmd)
	}
	return nil
}

// exitCode is the process's exit status for the error Run returned: a restart cannot fix an
// unusable identity (78), a trial that found no hub exits 75 so the guard decides (plan 0032 D5).
func exitCode(err error) int {
	switch {
	case errors.Is(err, errIdentityUnusable):
		return ExitConfig
	case errors.Is(err, errHubTimeout):
		return ExitHubTimeout
	}
	return 1
}
