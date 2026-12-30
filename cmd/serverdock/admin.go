package main

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strings"

	"github.com/Docker-Hunterpedia/serverdock/internal/actions"
	"github.com/Docker-Hunterpedia/serverdock/internal/audit"
	"github.com/Docker-Hunterpedia/serverdock/internal/auth"
	"github.com/Docker-Hunterpedia/serverdock/internal/datadir"
	"github.com/Docker-Hunterpedia/serverdock/internal/secretbox"
	"github.com/Docker-Hunterpedia/serverdock/internal/store"
)

// adminMain implements `serverdock admin reset [--data DIR] [--forget-app-secrets] [--yes]`, the console
// recovery for a lost password or authenticator. Exit codes: 0 done, 1 refused or
// failed, 2 usage.
func adminMain(args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	if len(args) > 0 && args[0] == "rekey-master" {
		return adminRekey(args[1:], stdin, stdinIsTerminal(), os.Geteuid(), stdout, stderr)
	}
	if len(args) > 0 && args[0] == "reset-login" {
		return adminResetLogin(args[1:], defaultResetLoginEnv(stdin), stdout, stderr)
	}
	return adminReset(args, stdin, stdinIsTerminal(), os.Geteuid(), stdout, stderr)
}

func stdinIsTerminal() bool {
	st, err := os.Stdin.Stat()
	return err == nil && st.Mode()&os.ModeCharDevice != 0
}

// adminResetMain is the entry point of the reset process. The umask is set before
// anything is created (the migration backup, the master key, SQLite's sidecars).
func adminResetMain(args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	restrictUmask()
	return adminMain(args, stdin, stdout, stderr)
}

func adminReset(args []string, stdin io.Reader, tty bool, euid int, stdout, stderr io.Writer) int {
	if len(args) == 0 || args[0] != "reset" {
		fmt.Fprintln(stderr, "usage: serverdock admin reset-login <name> [--data DIR] | serverdock admin reset [--data DIR] [--forget-app-secrets] [--yes] | serverdock admin rekey-master [--data DIR] [--yes] [--resume]")
		return 2
	}
	fs := flag.NewFlagSet("admin reset", flag.ContinueOnError)
	fs.SetOutput(stderr)
	data := fs.String("data", "/var/lib/serverdock", "data directory")
	yes := fs.Bool("yes", false, "do not ask for confirmation")
	forget := fs.Bool("forget-app-secrets", false, "if the master key is lost, delete the app environment variables, config files, registry credentials and stored certificate keys it protected (they are listed first)")
	if err := fs.Parse(args[1:]); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		return 2
	}
	if fs.NArg() != 0 {
		fmt.Fprintf(stderr, "serverdock admin reset: unexpected arguments: %v\n", fs.Args())
		return 2
	}
	if !*yes && !tty {
		fmt.Fprintln(stderr, "serverdock admin reset: this is not a terminal, so it cannot ask for confirmation; run it from a terminal, or pass --yes")
		return 2
	}

	// Owner only. Running as root against a data directory somebody else owns is
	// refused outright (no privilege dropping): it could leave root-owned files in
	// DATA that stop the service user's server from starting.
	st, err := os.Stat(*data)
	if err != nil {
		fmt.Fprintf(stderr, "serverdock admin reset: no data directory at %s: %v\n", *data, err)
		return 1
	}
	if refuseRootOnForeignData("admin reset", *data, st, euid, stderr) {
		return 1
	}
	if err := datadir.Prepare(*data); err != nil {
		fmt.Fprintln(stderr, "serverdock admin reset:", err)
		return 1
	}

	in := bufio.NewReader(stdin)
	ctx := context.Background()
	log := slog.New(slog.NewTextHandler(stderr, &slog.HandlerOptions{Level: slog.LevelWarn}))
	// store.Open takes the data-directory lock (a running server holds it) and runs
	// pending migrations, with the pre-migration backup, exactly as a server start would.
	stor, err := store.Open(ctx, *data)
	if err != nil {
		if errors.Is(err, store.ErrLocked) {
			fmt.Fprintln(stderr, "serverdock admin reset: ServerDock is running; stop it first (systemctl stop serverdock, or stop its container)")
		} else {
			fmt.Fprintln(stderr, "serverdock admin reset:", err)
		}
		return 1
	}
	defer stor.Close()
	if rec, err := recoverKeyFiles(ctx, stor, *data, true, log); err != nil {
		fmt.Fprintln(stderr, "serverdock admin reset:", err)
		return 1
	} else if rec.Row == 5 {
		fmt.Fprintln(stderr, "serverdock admin reset:", rec.Note)
		return 1
	}
	auditLog, err := audit.New(stor, log)
	if err != nil {
		fmt.Fprintln(stderr, "serverdock admin reset: audit log:", err)
		return 1
	}
	defer func() { _ = auditLog.Flush(context.WithoutCancel(ctx)) }()

	as := auth.NewStore(stor, nil, nil, auth.Options{Log: log})
	// App secrets: with the right key they are never touched. Without it they are
	// refused, or (with the flag) listed first and then deleted in the reset's own
	// transaction.
	// The CLI's decision here and AdminReset's own re-check run in this process
	// under the same data-directory lock (store.Open), so nothing can change between them.
	askForget := false
	rep, err := as.AppSecrets(ctx)
	if err != nil {
		fmt.Fprintln(stderr, "serverdock admin reset: checking the app secrets:", err)
		return 1
	}
	switch {
	case rep.Exist && rep.Key == secretbox.KeyUnusable:
		fmt.Fprintln(stderr, "serverdock admin reset:", auth.ErrKeyUnusable)
		return 1
	case rep.AtRisk() && !*forget:
		fmt.Fprintln(stderr, "serverdock admin reset:", auth.ErrAppSecretsAtRisk)
		return 1
	case rep.AtRisk():
		fmt.Fprintf(stdout, "The master key is %s. These app secrets can never be opened again and will be deleted:\n", keyStateWord(rep.Key))
		envs, files := false, false
		for _, l := range rep.Services {
			if l.Versions > 0 {
				envs = true
				fmt.Fprintf(stdout, "  service %s/%s: %d environment version(s), plain values included\n", l.Project, l.Service, l.Versions)
			}
			if l.FileVersions > 0 {
				files = true
				fmt.Fprintf(stdout, "  service %s/%s: %d version(s) of its config files, plain files included\n", l.Project, l.Service, l.FileVersions)
			}
		}
		for _, h := range rep.Registries {
			fmt.Fprintf(stdout, "  registry credential for %s\n", h)
		}
		for _, d := range rep.Certificates {
			fmt.Fprintf(stdout, "  uploaded certificate and private key for %s\n", d)
		}
		if rep.BackupTarget {
			fmt.Fprintln(stdout, "  the S3 backup target and its secret key (set it again in Settings > Backups)")
		}
		for _, n := range rep.Targets {
			fmt.Fprintf(stdout, "  credentials of the backup target %s (enter them again in Settings > Backups)\n", n)
		}
		for _, c := range rep.Channels {
			fmt.Fprintf(stdout, "  notification channel %s (its URL, token or password; the channel is disabled)\n", c)
		}
		for _, z := range rep.DNSZones {
			fmt.Fprintf(stdout, "  Cloudflare token for %s (save it again in Settings > DNS)\n", z)
		}
		for _, t := range rep.Tunnels {
			fmt.Fprintf(stdout, "  secret of the tunnel %s (create the tunnel again; the old one stays listed at Cloudflare)\n", t)
		}
		for _, n := range rep.Previews {
			fmt.Fprintf(stdout, "  preview variables, webhook secret and read Compose file of %s (previews are switched off until saved again)\n", n)
		}
		for _, n := range rep.ImageHooks {
			fmt.Fprintf(stdout, "  CI deploy hook of %s (make it again and store its new secret)\n", n)
		}
		for _, n := range rep.UptimeChecks {
			fmt.Fprintf(stdout, "  address of the uptime check %s (the check is paused; enter the address again)\n", n)
		}
		for _, n := range rep.InternalCAs {
			_, _ = fmt.Fprintf(stdout, "  key of the internal CA %s (it signs nothing any more; make a new one and remove the old root from every device)\n", n)
		}
		for _, z := range rep.Lookups {
			fmt.Fprintf(stdout, "  Cloudflare analytics token of the zone %s (add it again)\n", z)
		}
		if envs {
			fmt.Fprintln(stdout, "Each of those services will be flagged \"environment lost\" and cannot be deployed until its variables are saved again. Running containers keep running.")
		}
		if files {
			fmt.Fprintln(stdout, "A service with config files cannot be deployed until its files are saved again. Running containers keep running.")
		}
		if len(rep.Certificates) > 0 {
			fmt.Fprintln(stdout, "Each of those domains will serve a placeholder certificate (a browser warning) until you upload its certificate again or switch it to automatic HTTPS.")
		}
		askForget = true
	case rep.Exist && *forget:
		fmt.Fprintln(stdout, "The master key is present and matches, so --forget-app-secrets does nothing: app secrets are kept.")
	}
	people, err := as.ResetPeople(ctx)
	if err != nil {
		fmt.Fprintln(stderr, "serverdock admin reset: listing the people:", err)
		return 1
	}
	if len(people) > 0 {
		fmt.Fprintf(stdout, "These people will be removed: %s.\nSet up the first administrator again with the new setup token, then invite the others.\n", peopleList(people))
	}
	if !*yes {
		fmt.Fprint(stdout, "This clears the admin password, two-factor and recovery codes, removes everyone else, signs everyone out and revokes every API token.\nType reset to continue: ")
		line, _ := in.ReadString('\n')
		if strings.TrimSpace(line) != "reset" {
			fmt.Fprintln(stderr, "serverdock admin reset: not confirmed; the reset was not done (no sign-in data, tokens or app secrets were changed)")
			return 1
		}
	}
	if askForget && !*yes {
		fmt.Fprint(stdout, "Type forget to delete them: ")
		line, _ := in.ReadString('\n')
		if strings.TrimSpace(line) != "forget" {
			fmt.Fprintln(stderr, "serverdock admin reset: not confirmed; the reset was not done (no sign-in data, tokens or app secrets were changed)")
			return 1
		}
	}
	// A registry holding only auth.admin_reset (the server's never has it), run
	// through the one-time SystemInvoker: intent and outcome rows with actor system.
	reg := actions.New(auditLog, log)
	auth.RegisterAdminReset(reg, as)
	callArgs := json.RawMessage(`{}`)
	if *forget {
		callArgs = json.RawMessage(`{"forget_app_secrets":true}`)
	}
	res, err := reg.SystemInvoker().Invoke(ctx, "auth.admin_reset", callArgs, actions.Options{})
	if err != nil {
		fmt.Fprintln(stderr, "serverdock admin reset: failed:", err)
		return 1
	}
	out, _ := res.Out.(auth.ResetResult)
	// A stale setup token file from before the reset is of no use (its row is gone).
	if err := os.Remove(filepath.Join(*data, auth.SetupTokenFile)); err != nil && !errors.Is(err, os.ErrNotExist) {
		fmt.Fprintf(stderr, "serverdock admin reset: could not remove the stale setup token file: %v\n", err)
	}
	fmt.Fprintf(stdout, "Reset done: %d sessions deleted, %d pending sign-ins deleted, %d API tokens revoked", out.SessionsDeleted, out.PendingDeleted, out.TokensRevoked)
	if len(out.PeopleRemoved) > 0 {
		fmt.Fprintf(stdout, ", people removed: %s", peopleList(out.PeopleRemoved))
	}
	if out.AppSecretsKept {
		fmt.Fprint(stdout, ", app secrets kept")
	}
	if out.EnvVersionsDeleted+out.RegistriesCleared > 0 {
		fmt.Fprintf(stdout, ", %d environment version(s) deleted on %d service(s), %d registry credential(s) cleared", out.EnvVersionsDeleted, out.ServicesFlagged, out.RegistriesCleared)
	}
	if out.FileVersionsDeleted > 0 {
		fmt.Fprintf(stdout, ", %d config file version(s) deleted on %d service(s)", out.FileVersionsDeleted, out.FilesFlagged)
	}
	if out.CertificatesDeleted > 0 {
		fmt.Fprintf(stdout, ", %d uploaded certificate(s) deleted on %d domain(s)", out.CertificatesDeleted, out.DomainsFlagged)
	}
	if out.BackupTargetDeleted > 0 {
		fmt.Fprint(stdout, ", the S3 backup target deleted")
	}
	if out.BackupTargetsCleared > 0 {
		fmt.Fprintf(stdout, ", the credentials of %d backup target(s) cleared", out.BackupTargetsCleared)
	}
	if out.ChannelsCleared > 0 {
		fmt.Fprintf(stdout, ", %d notification channel secret(s) cleared", out.ChannelsCleared)
	}
	if out.DNSTokensCleared > 0 {
		fmt.Fprintf(stdout, ", %d Cloudflare token(s) cleared", out.DNSTokensCleared)
	}
	if len(out.TunnelsLost) > 0 {
		fmt.Fprintf(stdout, ", %d tunnel secret(s) cleared (delete these at Cloudflare: %s)", len(out.TunnelsLost), strings.Join(out.TunnelsLost, ", "))
	}
	if out.PushDevicesDeleted > 0 {
		fmt.Fprintf(stdout, ", %d phone(s) or browser(s) removed from notifications", out.PushDevicesDeleted)
	}
	if out.TerminalsEnded > 0 {
		fmt.Fprintf(stdout, ", %d terminal(s) ended", out.TerminalsEnded)
	}
	if out.DatabaseReadersDeleted > 0 {
		fmt.Fprintf(stdout, ", %d database explorer account(s) forgotten (turn the explorer on again)", out.DatabaseReadersDeleted)
	}
	if out.LookupTokensCleared > 0 {
		fmt.Fprintf(stdout, ", %d Cloudflare analytics token(s) cleared", out.LookupTokensCleared)
	}
	if out.PreviewsCleared > 0 {
		fmt.Fprintf(stdout, ", previews of %d project(s) switched off and their sealed values deleted", out.PreviewsCleared)
	}
	if out.ImageHooksDeleted > 0 {
		fmt.Fprintf(stdout, ", %d CI deploy hook(s) deleted", out.ImageHooksDeleted)
	}
	if out.InternalCAsLost > 0 {
		_, _ = fmt.Fprintf(stdout, ", the key of %d internal CA(s) deleted", out.InternalCAsLost)
	}
	if out.KeyCreated {
		fmt.Fprint(stdout, ", a new master key created")
	}
	fmt.Fprintf(stdout, ". Audit row %d (intent).\n", res.AuditIntentID)
	if !res.AuditOutcomeRecorded {
		fmt.Fprintln(stdout, "Warning: the audit outcome row could not be written.")
	}
	fmt.Fprintf(stdout, "Start the server; it will write a new setup token to %s/setup-token\n", strings.TrimSuffix(*data, "/"))
	return 0
}

// peopleList is "alice (admin), bob (member)". Names are letters, digits and . _ - @ only.
func peopleList(people []auth.RemovedPerson) string {
	names := make([]string, len(people))
	for i, p := range people {
		names[i] = p.Username + " (" + p.Role + ")"
	}
	return strings.Join(names, ", ")
}

func keyStateWord(k secretbox.KeyState) string {
	if k == secretbox.KeyMissing {
		return "missing"
	}
	return "not the one they were sealed with"
}
