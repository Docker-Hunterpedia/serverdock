package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/audit"
	"github.com/Docker-Hunterpedia/serverdock/internal/datadir"
	"github.com/Docker-Hunterpedia/serverdock/internal/pki"
	"github.com/Docker-Hunterpedia/serverdock/internal/servers"
	"github.com/Docker-Hunterpedia/serverdock/internal/store"
	"github.com/Docker-Hunterpedia/serverdock/internal/update"
)

// serversMain implements `serverdock servers list | add NAME | revoke NAME` (plan
// 0028 D8). list reads the database read-only, so it works beside a running
// server. add and revoke write it, so they need the server stopped (it holds the
// data-directory lock): with the server running, the panel's Settings › Servers
// page does the same. Exit codes: 0 done, 1 refused or failed, 2 usage.
func serversMain(args []string, stdout, stderr io.Writer) int {
	const use = "usage: serverdock servers list [--data DIR] | add NAME [--expires 1h] [--reenroll] [--server URL] [--data DIR] | revoke NAME [--data DIR] | install --ssh USER@HOST --server URL --ca-fingerprint FP --enroll-token-file FILE [--host-key SHA256:...] [--proxy]"
	if len(args) == 0 {
		fmt.Fprintln(stderr, use)
		return 2
	}
	cmd := args[0]
	if cmd == "install" {
		// Over SSH from this machine, with the admin's own OpenSSH: no data directory, no database.
		return serversInstallMain(args[1:], stdout, stderr)
	}
	fs := flag.NewFlagSet("servers "+cmd, flag.ContinueOnError)
	fs.SetOutput(stderr)
	data := fs.String("data", "/var/lib/serverdock", "data directory")
	var expires *time.Duration
	var reenroll *bool
	var serverURL *string
	switch cmd {
	case "list":
	case "add":
		expires = fs.Duration("expires", servers.DefaultTTL, "how long the token works (5m to 24h)")
		reenroll = fs.Bool("reenroll", false, "issue a token for an enrolled server; whoever uses it replaces that server's certificate")
		serverURL = fs.String("server", "", "the URL the new server dials, wss://HOST:PORT/agent/connect (one of --agent-san and the --agent-listen port)")
	case "revoke":
	default:
		fmt.Fprintln(stderr, use)
		return 2
	}
	// The name comes first (add NAME --flags) or last; both read naturally.
	rest := args[1:]
	name := ""
	if cmd != "list" && len(rest) > 0 && !strings.HasPrefix(rest[0], "-") {
		name, rest = rest[0], rest[1:]
	}
	if err := fs.Parse(rest); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		return 2
	}
	if cmd != "list" && name == "" && fs.NArg() == 1 {
		name = fs.Arg(0)
	} else if fs.NArg() != 0 {
		fmt.Fprintln(stderr, use)
		return 2
	}
	if cmd != "list" && !servers.ValidName(name) {
		fmt.Fprintln(stderr, "serverdock servers:", servers.ErrBadName)
		return 2
	}
	st, err := os.Stat(*data)
	if err != nil {
		fmt.Fprintf(stderr, "serverdock servers: no data directory at %s: %v\n", *data, err)
		return 1
	}
	ctx := context.Background()
	if cmd == "list" {
		ro, err := store.OpenReadOnly(*data, readOnlyOptions(*data))
		if err != nil {
			fmt.Fprintln(stderr, "serverdock servers list:", err)
			return 1
		}
		defer ro.DB.Close()
		rows, err := servers.ListDB(ctx, ro.DB)
		if err != nil {
			fmt.Fprintln(stderr, "serverdock servers list:", err)
			return 1
		}
		printServers(stdout, rows)
		return 0
	}
	if refuseRootOnForeignData("servers "+cmd, *data, st, os.Geteuid(), stderr) {
		return 1
	}
	if err := datadir.Prepare(*data); err != nil {
		fmt.Fprintln(stderr, "serverdock servers:", err)
		return 1
	}
	if refuseUnfinishedRestore("servers "+cmd, *data, stderr) {
		return 1
	}
	log := slog.New(slog.NewTextHandler(stderr, &slog.HandlerOptions{Level: slog.LevelWarn}))
	stor, err := store.Open(ctx, *data)
	if err != nil {
		if errors.Is(err, store.ErrLocked) {
			fmt.Fprintf(stderr, "serverdock servers %s: ServerDock is running; use Settings > Servers in the panel, or stop the server first\n", cmd)
		} else {
			fmt.Fprintln(stderr, "serverdock servers:", err)
		}
		return 1
	}
	defer stor.Close()
	al, err := audit.New(stor, log)
	if err != nil {
		fmt.Fprintln(stderr, "serverdock servers: audit log:", err)
		return 1
	}
	reg := &servers.Registry{DB: stor}
	entry := audit.Entry{ActorKind: "system", ActorID: "console", Action: "servers." + cmd, Target: name, Risk: "mutate", Phase: audit.PhaseIntent, Result: audit.ResultPending}
	switch cmd {
	case "add":
		fp, err := readCAFingerprint(*data)
		if err != nil {
			fmt.Fprintln(stderr, "serverdock servers add:", err)
			return 1
		}
		id, err := al.Append(ctx, entry)
		if err != nil {
			fmt.Fprintln(stderr, "serverdock servers add: audit log:", err)
			return 1
		}
		a, err := reg.Add(ctx, name, *expires, *reenroll)
		outcome(ctx, al, entry, id, err)
		switch {
		case errors.Is(err, servers.ErrEnrolled):
			fmt.Fprintf(stderr, "serverdock servers add: %s is enrolled; pass --reenroll to issue a token that replaces its certificate\n", name)
			return 1
		case err != nil:
			fmt.Fprintln(stderr, "serverdock servers add:", err)
			return 1
		}
		fmt.Fprintf(stdout, "Server %s: a one-time enrollment token, valid until %s. It is shown only now.\n", a.Name, a.ExpiresAt.Format(time.RFC3339))
		if *serverURL == "" {
			fmt.Fprintln(stdout, "Replace HUB_ADDRESS below with this server's --agent-san name and the port with its --agent-listen port (or pass --server next time).")
		}
		fmt.Fprintf(stdout, "Run this on the new server, as the user the agent runs as:\n\n%s\n", servers.EnrollCommand(*serverURL, fp, a.Token, a.Reenroll))
		return 0
	case "revoke":
		id, err := al.Append(ctx, entry)
		if err != nil {
			fmt.Fprintln(stderr, "serverdock servers revoke: audit log:", err)
			return 1
		}
		stored, err := reg.Revoke(ctx, name)
		outcome(ctx, al, entry, id, err)
		if err != nil {
			fmt.Fprintln(stderr, "serverdock servers revoke:", err)
			return 1
		}
		fmt.Fprintf(stdout, "Revoked %s: its certificate and any unused token stop working when ServerDock starts.\n", stored)
		// A trial that fails puts the database from before the update back.
		if u, err := update.Read(*data); err != nil || u != nil && (u.Phase == update.PhaseTrial || u.Phase == update.PhaseRollingBack) {
			_, _ = fmt.Fprintf(stdout, "An update is on trial: if it is rolled back, this revoke is undone. Check the server's state after ServerDock has started, and revoke it again if needed.\n")
		}
		return 0
	}
	return 2
}

func outcome(ctx context.Context, al *audit.Logger, e audit.Entry, intent int64, err error) {
	e.Phase, e.IntentID, e.Result = audit.PhaseOutcome, intent, audit.ResultOK
	if err != nil {
		e.Result, e.Error = audit.ResultError, err.Error()
	}
	_, _ = al.Append(ctx, e)
}

// readCAFingerprint reads DATA/pki/ca.fingerprint (public), written at the first
// start with --agent-listen.
func readCAFingerprint(data string) (string, error) {
	b, err := os.ReadFile(filepath.Join(data, "pki", "ca.fingerprint"))
	if err != nil {
		return "", errors.New("there is no hub CA yet: start ServerDock once with --agent-listen and --agent-san, then add servers")
	}
	fp := strings.TrimSpace(string(b))
	if _, err := pki.ParseFingerprint(fp); err != nil {
		return "", fmt.Errorf("%s/pki/ca.fingerprint: %w", data, err)
	}
	return fp, nil
}

func printServers(w io.Writer, rows []servers.Server) {
	if len(rows) == 0 {
		fmt.Fprintln(w, "No servers. Add one with: serverdock servers add NAME (or Settings > Servers in the panel).")
		return
	}
	tw := tabwriter.NewWriter(w, 0, 4, 2, ' ', 0)
	fmt.Fprintln(tw, "NAME\tSTATE\tCERTIFICATE EXPIRES\tTOKEN EXPIRES\tENROLLED FROM")
	for _, s := range rows {
		fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\n", s.Name, s.State, dash(s.CertNotAfter), dash(s.TokenExpiresAt), dash(s.EnrolledFrom))
	}
	_ = tw.Flush()
}

func dash(s string) string {
	if s == "" {
		return "-"
	}
	return s
}
