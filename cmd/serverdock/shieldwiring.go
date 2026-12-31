package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"syscall"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/alerts"
	"github.com/Docker-Hunterpedia/serverdock/internal/audit"
	"github.com/Docker-Hunterpedia/serverdock/internal/checks"
	"github.com/Docker-Hunterpedia/serverdock/internal/shield"
	"github.com/Docker-Hunterpedia/serverdock/internal/store"
)

// newShield builds ShieldDock's Phase 1 parts for the server (plan 0015 P1-1 to P1-3):
// the alert episodes, the panel allowlist and the host checks. None of them starts a
// goroutine or a timer.
func newShield(ctx context.Context, cfg *serverConfig, st *store.Store, auditLog audit.Appender, log *slog.Logger, notify shield.Notifier, firewall func() string) shield.Deps {
	eps := shield.NewEpisodes(ctx, shield.EpisodesDeps{Store: st, Audit: auditLog, Log: log, Notify: notify})
	// Hooks: the server always serves the signed webhook routes (buildwiring.go).
	acc := shield.NewAccess(ctx, shield.AccessDeps{Store: st, Audit: auditLog, Log: log, Episodes: eps, RunDir: filepath.Join(cfg.Data, "run"), Hooks: true})
	hc := shield.NewHostChecks(shield.HostChecksDeps{
		FS: checks.OSFS{}, StatusPath: checks.HostStatusPath, InContainer: checks.RunningInContainer(checks.OSFS{}),
		ExpectedPorts: func(ctx context.Context) []int { return expectedPorts(ctx, cfg, st) },
		FirewallState: firewall,
	})
	return shield.Deps{Checks: hc, Access: acc, Episodes: eps, Surge: &shield.Surge{}, Now: time.Now,
		AlertsDelivered: func(ctx context.Context) bool { return channelsEnabled(ctx, st) }}
}

// channelsEnabled says at least one notification channel is on (a cheap count: no
// secret is opened).
func channelsEnabled(ctx context.Context, st *store.Store) bool {
	var on bool
	return st.R.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM notify_channels WHERE enabled = 1)`).Scan(&on) == nil && on
}

// expectedPorts are the TCP ports ServerDock itself listens on publicly: its HTTP and
// HTTPS listeners, the agent listener, and every service's public port.
func expectedPorts(ctx context.Context, cfg *serverConfig, st *store.Store) []int {
	var out []int
	l := cfg.listeners()
	for _, addr := range []string{l.HTTP, l.HTTPS, l.Agent} {
		if addr == "" {
			continue
		}
		if _, p, err := net.SplitHostPort(addr); err == nil {
			if n, err := strconv.Atoi(p); err == nil {
				out = append(out, n)
			}
		}
	}
	rows, err := st.R.QueryContext(ctx, `SELECT public_port FROM services WHERE public_port IS NOT NULL`)
	if err != nil {
		return out
	}
	defer rows.Close()
	for rows.Next() {
		var p int
		if rows.Scan(&p) == nil {
			out = append(out, p)
		}
	}
	return out
}

// accessMain implements `serverdock access reset [--data DIR]` (plan 0015 D9): the
// console way back in when the panel allowlist locks every admin out. Unlike `admin
// reset` it does not need the server stopped. With the data directory free it clears the
// list in the database itself; while a server holds the directory it leaves
// DATA/run/access-reset, which the server acts on at the next refused request (within a
// second). Exit codes: 0 done, 1 refused or failed, 2 usage.
func accessMain(args []string, stdout, stderr io.Writer) int {
	return accessReset(args, os.Geteuid(), stdout, stderr)
}

func accessReset(args []string, euid int, stdout, stderr io.Writer) int {
	if len(args) == 0 || args[0] != "reset" {
		fmt.Fprintln(stderr, "usage: serverdock access reset [--data DIR]")
		return 2
	}
	fs := flag.NewFlagSet("access reset", flag.ContinueOnError)
	fs.SetOutput(stderr)
	data := fs.String("data", "/var/lib/serverdock", "data directory")
	if err := fs.Parse(args[1:]); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		return 2
	}
	if fs.NArg() != 0 {
		fmt.Fprintf(stderr, "serverdock access reset: unexpected arguments: %v\n", fs.Args())
		return 2
	}
	st, err := os.Stat(*data)
	if err != nil {
		fmt.Fprintf(stderr, "serverdock access reset: no data directory at %s: %v\n", *data, err)
		return 1
	}
	// As root against a directory the service user owns, print the right command instead
	// of leaving root-owned files in DATA.
	if refuseRootOnForeignData("access reset", *data, st, euid, stderr) {
		return 1
	}
	if refuseUnfinishedRestore("access reset", *data, stderr) {
		return 1
	}
	ctx := context.Background()
	log := slog.New(slog.NewTextHandler(stderr, &slog.HandlerOptions{Level: slog.LevelWarn}))
	stor, err := store.Open(ctx, *data)
	if errors.Is(err, store.ErrLocked) {
		return accessResetFile(*data, stdout, stderr)
	}
	if err != nil {
		fmt.Fprintln(stderr, "serverdock access reset:", err)
		return 1
	}
	defer stor.Close()
	auditLog, err := audit.New(stor, log)
	if err != nil {
		fmt.Fprintln(stderr, "serverdock access reset: audit log:", err)
		return 1
	}
	defer func() { _ = auditLog.Flush(context.WithoutCancel(ctx)) }()
	eps := shield.NewEpisodes(ctx, shield.EpisodesDeps{Store: stor, Audit: auditLog, Log: log})
	acc := shield.NewAccess(ctx, shield.AccessDeps{Store: stor, Audit: auditLog, Log: log, Episodes: eps})
	if err := acc.Reset(ctx, "console (serverdock access reset)"); err != nil {
		fmt.Fprintln(stderr, "serverdock access reset: failed:", err)
		return 1
	}
	fmt.Fprintln(stdout, "The panel IP allowlist is cleared: every address can reach the sign-in page again. This is in the audit log.")
	return 0
}

// accessResetFile leaves the reset file for a running server: 0600, never through a link.
func accessResetFile(data string, stdout, stderr io.Writer) int {
	dir := filepath.Join(data, "run")
	if err := os.Mkdir(dir, 0o700); err != nil && !errors.Is(err, os.ErrExist) {
		fmt.Fprintln(stderr, "serverdock access reset:", err)
		return 1
	}
	p := filepath.Join(dir, shield.ResetFileName)
	f, err := os.OpenFile(p, os.O_WRONLY|os.O_CREATE|os.O_TRUNC|syscall.O_NOFOLLOW, 0o600)
	if err != nil {
		fmt.Fprintln(stderr, "serverdock access reset:", err)
		return 1
	}
	_, werr := f.WriteString(time.Now().UTC().Format(time.RFC3339) + "\n")
	cerr := f.Close()
	if werr != nil || cerr != nil {
		_ = os.Remove(p)
		fmt.Fprintln(stderr, "serverdock access reset: could not write the reset file")
		return 1
	}
	fmt.Fprintln(stdout, "ServerDock is running, so the reset is left for it: the list is cleared at the next refused request to the panel (open the panel now). Apps keep running.")
	return 0
}

// shieldNotifier delivers ShieldDock's alert episodes through the M8 notification
// channels (Phase 1 integration): an episode that opens is sent once (its key names
// the source, the key and when it opened); one that closes clears the alert without a
// notification.
func shieldNotifier(eng *alerts.Engine) shield.Notifier {
	return func(_ context.Context, t shield.Transition) {
		ep := t.Episode
		id := ep.Source + ":" + ep.Key + ":" + strconv.FormatInt(ep.OpenedAt.Unix(), 10)
		detail := ep.Title + ". Open ShieldDock in the panel for the details."
		if t.Escalated {
			// A quiet episode turned loud: one loud notification under its own key.
			eng.ShieldEpisodeWith(id+":escalated", "ShieldDock: "+ep.Title, detail, false, false)
			return
		}
		if !t.Opened {
			eng.Resolve(alerts.KindShield + ":" + id)
			return
		}
		// Urgency (plan 0018 E5): a trial that reverted by itself is handled (the digest
		// carries it); an episode marked quiet is sent silently; everything else is loud.
		eng.ShieldEpisodeWith(id, "ShieldDock: "+ep.Title, detail, ep.Quiet, ep.Source == shield.SourceAllowlistReverted)
	}
}

// shieldDigestTask is the `shield_digest` housekeeping task (plan 0018, the digest
// path): revert an expired trial that no request noticed (the same compare-and-swap as a
// request, so "reverted" is raised once), close quiet event episodes, then send the one
// daily digest of handled alerts.
func shieldDigestTask(d shield.Deps, eng *alerts.Engine) func(ctx context.Context) (string, error) {
	return func(ctx context.Context) (string, error) {
		if d.Access != nil {
			d.Access.SweepExpired(ctx)
		}
		if d.Episodes != nil {
			d.Episodes.Sweep(ctx)
		}
		return eng.RunDigest(ctx)
	}
}

// dailyWithRestartCheck adds the restart-needed observation to every daily run (plan 0023
// D3). The step runs first and is not a task with a switch, so turning the digest off
// does not silence it, and a failure of the certificate listing cannot skip it.
func dailyWithRestartCheck(next func(ctx context.Context), sd shield.Deps) func(ctx context.Context) {
	return func(ctx context.Context) {
		if sd.Checks != nil {
			sd.Checks.ObserveRestartNeeded(ctx, sd.Episodes)
		}
		next(ctx)
	}
}
