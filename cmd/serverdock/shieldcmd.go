package main

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"syscall"

	"github.com/Docker-Hunterpedia/serverdock/internal/audit"
	"github.com/Docker-Hunterpedia/serverdock/internal/deploy"
	"github.com/Docker-Hunterpedia/serverdock/internal/redact"
	"github.com/Docker-Hunterpedia/serverdock/internal/shield"
	"github.com/Docker-Hunterpedia/serverdock/internal/store"
)

// `serverdock shield off <project/app>` and `shield unban <address>` (plan 0040, section
// G). With the server running they only leave a request and say "requested".

const shieldUsage = "usage: serverdock shield off <project>/<app> [--data DIR]\n       serverdock shield unban <address> [--data DIR]"

func shieldMain(args []string, stdout, stderr io.Writer) int {
	return shieldCommand(args, os.Geteuid(), stdout, stderr)
}

func shieldCommand(args []string, euid int, stdout, stderr io.Writer) int {
	if len(args) < 2 || args[0] != "off" && args[0] != "unban" {
		fmt.Fprintln(stderr, shieldUsage)
		return 2
	}
	verb, what := args[0], args[1]
	fs := flag.NewFlagSet("shield "+verb, flag.ContinueOnError)
	fs.SetOutput(stderr)
	data := fs.String("data", "/var/lib/serverdock", "data directory")
	if err := fs.Parse(args[2:]); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		return 2
	}
	in := deploy.ShieldConsoleIn{Off: what}
	if verb == "unban" {
		in = deploy.ShieldConsoleIn{Unban: what}
	}
	if fs.NArg() != 0 || strings.HasPrefix(what, "-") {
		fmt.Fprintln(stderr, shieldUsage)
		return 2
	}
	if err := in.Validate(); err != nil {
		fmt.Fprintf(stderr, "serverdock shield %s: %v\n", verb, err)
		return 2
	}
	st, err := os.Stat(*data)
	if err != nil {
		fmt.Fprintf(stderr, "serverdock shield %s: no data directory at %s: %v\n", verb, *data, err)
		return 1
	}
	if refuseRootOnForeignData("shield "+verb, *data, st, euid, stderr) {
		return 1
	}
	if refuseUnfinishedRestore("shield "+verb, *data, stderr) {
		return 1
	}
	ctx := context.Background()
	log := slog.New(slog.NewTextHandler(stderr, &slog.HandlerOptions{Level: slog.LevelWarn}))
	stor, err := store.Open(ctx, *data)
	if errors.Is(err, store.ErrLocked) {
		return shieldRequest(*data, verb, in, stdout, stderr)
	}
	if err != nil {
		fmt.Fprintf(stderr, "serverdock shield %s: %v\n", verb, err)
		return 1
	}
	defer stor.Close()
	if verb == "unban" {
		fmt.Fprintln(stdout, "ServerDock is stopped. Bans are held in memory: this server has none now. A server connected to it keeps its bans until its agent restarts.")
		return 0
	}
	auditLog, err := audit.New(stor, log)
	if err != nil {
		fmt.Fprintln(stderr, "serverdock shield off: audit log:", err)
		return 1
	}
	defer func() { _ = auditLog.Flush(context.WithoutCancel(ctx)) }()
	args2, _ := json.Marshal(in)
	_, err = audit.Execute(ctx, auditLog, log, redact.New(), audit.Entry{ActorKind: "system", ActorID: "console", Action: "shield.console_apply",
		Target: what, Risk: "mutate", ArgsJSON: string(args2)}, func(ctx context.Context) (struct{}, error) {
		return struct{}{}, (&deploy.GuardDeps{DB: stor}).SwitchOff(ctx, what)
	})
	if err != nil {
		fmt.Fprintln(stderr, "serverdock shield off: failed:", err)
		return 1
	}
	(&deploy.GuardDeps{DB: stor, Data: *data, Log: log}).WriteRestricted(ctx)
	eps := shield.NewEpisodes(ctx, shield.EpisodesDeps{Store: stor, Audit: auditLog, Log: log})
	eps.Event(ctx, shield.SourceProtectionWeakened, "console", "The protection of "+what+" was switched off at the console")
	fmt.Fprintf(stdout, "The protection of %s is switched off; its settings are kept. Its server is told when ServerDock runs. This is in the audit log.\n", what)
	return 0
}

var renameRequest = os.Rename // a test looks at the file before it gets its name

// shieldRequest leaves the request for a running server: a new 0600 file, never through a
// link.
func shieldRequest(data, verb string, in deploy.ShieldConsoleIn, stdout, stderr io.Writer) int {
	fail := func(err error) int {
		fmt.Fprintf(stderr, "serverdock shield %s: the request could not be left: %v\n", verb, err)
		return 1
	}
	dir := filepath.Join(data, deploy.ConsoleDir)
	for _, d := range []string{filepath.Dir(dir), dir} {
		if err := os.Mkdir(d, 0o700); err != nil && !errors.Is(err, os.ErrExist) {
			return fail(err)
		}
	}
	b, err := json.Marshal(in)
	if err != nil {
		return fail(err)
	}
	var id [8]byte
	if _, err := rand.Read(id[:]); err != nil {
		return fail(err)
	}
	// Written under a name the server skips, then renamed: it never reads half a request.
	name := hex.EncodeToString(id[:])
	f, err := os.OpenFile(filepath.Join(dir, "."+name), os.O_WRONLY|os.O_CREATE|os.O_EXCL|syscall.O_NOFOLLOW, 0o600)
	if err != nil {
		return fail(err)
	}
	_, werr := f.Write(b)
	err = errors.Join(werr, f.Close())
	if err == nil {
		err = renameRequest(f.Name(), filepath.Join(dir, name))
	}
	if err != nil {
		_ = os.Remove(f.Name())
		return fail(err)
	}
	fmt.Fprintln(stdout, "Requested, not done yet. The running ServerDock carries it out within 10 minutes, or at the next refused request to the panel; the audit log says when.")
	return 0
}
