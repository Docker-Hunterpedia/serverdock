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
	"strings"

	"github.com/Docker-Hunterpedia/serverdock/internal/audit"
	"github.com/Docker-Hunterpedia/serverdock/internal/datadir"
	"github.com/Docker-Hunterpedia/serverdock/internal/secretbox"
	"github.com/Docker-Hunterpedia/serverdock/internal/store"
	"github.com/Docker-Hunterpedia/serverdock/internal/update"
)

// `serverdock admin rekey-master [--data DIR] [--yes] [--resume]` (plan 0033 D7, ADR 0033): the
// console command that re-seals every secret with a new master key, or, with --resume, re-seals a
// database restored from before a re-key with the current key. Exit codes: 0 done (or nothing to
// resume), 1 refused or failed, 2 usage.

const actRekeyMaster = "admin.rekey_master"

type rekeyIn struct {
	Resume bool `json:"resume"`
}

func (rekeyIn) Validate() error { return nil }

type rekeyOut struct {
	OldKeyID string `json:"old_key_id"`
	NewKeyID string `json:"new_key_id"`
	Rows     int    `json:"rows"`
}

// errKeyIDRead marks a database error of recoverKeyFiles, which says nothing about the files.
var errKeyIDRead = errors.New("the master key id could not be read from the database")

// recoverKeyFiles runs secretbox.Recover against the open database's recorded key id. With apply
// false it only reports (doctor).
func recoverKeyFiles(ctx context.Context, st *store.Store, data string, apply bool, log *slog.Logger) (secretbox.Recovery, error) {
	id, have, err := secretbox.SQLMeta{R: st.R, W: st.W}.KeyID(ctx)
	if err != nil {
		return secretbox.Recovery{}, fmt.Errorf("%w: %w", errKeyIDRead, err)
	}
	rec, err := secretbox.Recover(data, id, have, apply)
	if err != nil {
		return rec, err
	}
	if rec.Note != "" && log != nil {
		log.Warn("master key files: " + rec.Note)
	}
	return rec, nil
}

func adminRekey(args []string, stdin io.Reader, tty bool, euid int, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("admin rekey-master", flag.ContinueOnError)
	fs.SetOutput(stderr)
	data := fs.String("data", "/var/lib/serverdock", "data directory")
	yes := fs.Bool("yes", false, "do not ask for confirmation")
	resume := fs.Bool("resume", false, "re-seal a database restored from before a re-key with the current master key")
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		return 2
	}
	if fs.NArg() != 0 {
		fmt.Fprintf(stderr, "serverdock admin rekey-master: unexpected arguments: %v\n", fs.Args())
		return 2
	}
	if !*yes && !tty {
		fmt.Fprintln(stderr, "serverdock admin rekey-master: this is not a terminal, so it cannot ask for confirmation; run it from a terminal, or pass --yes")
		return 2
	}
	st, err := os.Stat(*data)
	if err != nil {
		fmt.Fprintf(stderr, "serverdock admin rekey-master: no data directory at %s: %v\n", *data, err)
		return 1
	}
	if refuseRootOnForeignData("admin rekey-master", *data, st, euid, stderr) {
		return 1
	}
	if err := datadir.Prepare(*data); err != nil {
		fmt.Fprintln(stderr, "serverdock admin rekey-master:", err)
		return 1
	}
	if refuseUnfinishedRestore("admin rekey-master", *data, stderr) {
		return 1
	}
	// An ADR 0018 update trial that is not over: its rollback would bring back a database
	// sealed with the old key.
	if s, err := update.Read(*data); err != nil {
		fmt.Fprintln(stderr, "serverdock admin rekey-master: update.json cannot be read:", err)
		return 1
	} else if s != nil && !s.Terminal() {
		fmt.Fprintf(stderr, "serverdock admin rekey-master: an update to %s is in its trial (phase %s); a rollback would bring back a database sealed with the old key. Wait until it is done or rolled back\n", s.To, s.Phase)
		return 1
	}
	ctx := context.Background()
	log := slog.New(slog.NewTextHandler(stderr, &slog.HandlerOptions{Level: slog.LevelWarn}))
	stor, err := store.Open(ctx, *data)
	if err != nil {
		if errors.Is(err, store.ErrLocked) {
			fmt.Fprintln(stderr, "serverdock admin rekey-master: ServerDock is running; stop it first (systemctl stop serverdock, or stop its container)")
		} else {
			fmt.Fprintln(stderr, "serverdock admin rekey-master:", err)
		}
		return 1
	}
	defer stor.Close()
	if !*yes {
		what := "This re-seals every secret in the database (environment variables, registry and git credentials, webhook and GitHub App secrets, stored certificate keys, the S3 target, notification channels, two-factor seeds) with a new master key, and keeps the old key in DATA/keys/retired/."
		if *resume {
			what = "This re-seals every secret in this database, which was sealed with a retired key, with the current master key."
		}
		fmt.Fprintln(stdout, what)
		fmt.Fprint(stdout, "Type rekey to continue: ")
		line, _ := bufio.NewReader(stdin).ReadString('\n')
		if strings.TrimSpace(line) != "rekey" {
			fmt.Fprintln(stderr, "serverdock admin rekey-master: not confirmed; nothing was changed")
			return 1
		}
	}
	return runRekey(ctx, stor, *data, *resume, log, stdout, stderr)
}

// rekeyHook is set by tests to stop the re-key at a named point, as a crash would.
var rekeyHook func(point string) error

// runRekey runs the re-key (or the resume) on an open store under the data-directory lock, writes
// its audit rows (actor system/console: an intent row first, the outcome with the key ids and the
// row count after; never key bytes) and prints the honest summary.
func runRekey(ctx context.Context, stor *store.Store, data string, resume bool, log *slog.Logger, stdout, stderr io.Writer) int {
	auditLog, err := audit.New(stor, log)
	if err != nil {
		fmt.Fprintln(stderr, "serverdock admin rekey-master: audit log:", err)
		return 1
	}
	defer func() { _ = auditLog.Flush(context.WithoutCancel(ctx)) }()
	argsIn, _ := json.Marshal(rekeyIn{Resume: resume})
	intent := audit.Entry{ActorKind: "system", ActorID: "console", Action: actRekeyMaster, Target: "master key", Risk: "destructive",
		Phase: audit.PhaseIntent, Result: audit.ResultPending, ArgsJSON: string(argsIn)}
	intentID, err := auditLog.Append(ctx, intent)
	if err != nil {
		fmt.Fprintln(stderr, "serverdock admin rekey-master: the audit log could not be written, so nothing was changed:", err)
		return 1
	}
	result, err := secretbox.Rekey(ctx, secretbox.RekeyConfig{
		DataDir: data, DB: stor.W, Snapshot: stor.Snapshot, Resume: resume, Hook: rekeyHook,
		Progress: func(f string, a ...any) { fmt.Fprintf(stdout, f+"\n", a...) },
	})
	outcome := audit.Entry{ActorKind: "system", ActorID: "console", Action: actRekeyMaster, Target: "master key", Risk: "destructive",
		Phase: audit.PhaseOutcome, IntentID: intentID, Result: audit.ResultOK}
	switch {
	case errors.Is(err, secretbox.ErrNothingToResume):
		outcome.ArgsJSON = `{"nothing_to_resume":true}`
	case errors.Is(err, secretbox.ErrFinishedEarlier):
		out, _ := json.Marshal(map[string]any{"finished_earlier_rekey": true, "old_key_id": result.OldID, "new_key_id": result.NewID})
		outcome.ArgsJSON = string(out)
	case err != nil:
		outcome.Result, outcome.Error = audit.ResultError, strings.Join(strings.Fields(err.Error()), " ")
		if len(outcome.Error) > 300 {
			outcome.Error = outcome.Error[:300]
		}
	default:
		out, _ := json.Marshal(rekeyOut{OldKeyID: result.OldID, NewKeyID: result.NewID, Rows: result.Rows})
		outcome.ArgsJSON = string(out)
	}
	_, werr := auditLog.Append(context.WithoutCancel(ctx), outcome)
	if errors.Is(err, secretbox.ErrNothingToResume) {
		fmt.Fprintln(stdout, "Nothing to resume: this database already uses the current master key.")
		fmt.Fprintln(stdout, restoredCertsNote)
		return 0
	}
	if errors.Is(err, secretbox.ErrFinishedEarlier) {
		fmt.Fprintf(stdout, "An earlier re-key had committed but not finished (old key %s, new key %s); it has now been finished and the database uses the new master key. Nothing else was changed. Run the command again only to re-key once more. Audit row %d.\n", result.OldID, result.NewID, intentID)
		return 0
	}
	if err != nil {
		fmt.Fprintln(stderr, "serverdock admin rekey-master:", err)
		return 1
	}
	if werr != nil {
		fmt.Fprintln(stdout, "Warning: the audit outcome row could not be written.")
	}
	printRekeySummary(stdout, result, intentID)
	return 0
}

// restoredCertsNote goes with --resume, which is run on a database from before (ADR 0032).
const restoredCertsNote = "A restored database also brings back server certificates that were revoked or replaced after it was made. Before you start the server, check `serverdock servers list` and revoke what should not be there: `serverdock servers revoke NAME`."

func printRekeySummary(w io.Writer, r secretbox.RekeyResult, auditID int64) {
	if r.Resumed {
		fmt.Fprintf(w, "Re-sealed %d value(s) from retired key %s to the current key %s. Audit row %d.\n", r.Rows, r.OldID, r.NewID, auditID)
		fmt.Fprintln(w, restoredCertsNote)
	} else {
		fmt.Fprintf(w, "Re-sealed %d value(s) with a new master key (%s). The old key %s is kept in DATA/keys/retired/%s.key. Audit row %d.\n", r.Rows, r.NewID, r.OldID, r.OldID, auditID)
	}
	fmt.Fprintf(w, "A copy of the database from before is in %s.\n\n", r.Snapshot)
	fmt.Fprintln(w, "What this protects: a copy of the old key file taken without the database no longer opens future copies of the database.")
	fmt.Fprintln(w, "What it does not protect: whoever had the old key and a copy of the database or a state archive already has those secrets. So:")
	fmt.Fprintln(w, "  1. rotate the secrets themselves: registry passwords, git tokens, webhook secrets, the GitHub App's key and secrets, notification channel secrets, the S3 key and API tokens;")
	fmt.Fprintln(w, "  2. set up two-factor sign-in again (serverdock admin reset clears it);")
	fmt.Fprintln(w, "  3. S3 backups and state archives made before now still open with the retired key: consider deleting them, and delete the pre-re-key copy above once a new state backup is verified. Upgrade copies (DATA/backups/pre-migrate-*.db) stay sealed with the old key too;")
	fmt.Fprintln(w, "  4. take a new state backup now.")
	fmt.Fprintln(w, "Start the server: sudo systemctl start serverdock")
}

// doctorKeyNotes prints what `doctor` knows about the master key files (plan 0033 D7). It only
// reads: it never repairs, and it prints ids and times, never key bytes. Nothing is printed when
// the files are normal and no key is retired.
func doctorKeyNotes(data string, stdout io.Writer) {
	ids, _ := secretbox.ListRetired(data)
	var note string
	if ro, err := store.OpenReadOnly(data, store.ReadOnlyOptions{}); err == nil {
		defer ro.Close()
		id, have, kerr := secretbox.SQLMeta{R: ro.DB, W: ro.DB}.KeyID(context.Background())
		if kerr == nil {
			if rec, rerr := secretbox.Recover(data, id, have, false); rerr != nil {
				note = rerr.Error()
			} else if !rec.Normal() && rec.Row != 6 {
				note = rec.Note
			}
		}
	}
	if note == "" && len(ids) == 0 {
		return
	}
	fmt.Fprintln(stdout, "\nMaster key")
	if note != "" {
		fmt.Fprintln(stdout, "  "+note)
	}
	for _, id := range ids {
		when := "unknown time"
		if p, err := secretbox.RetiredPath(data, id); err == nil {
			if fi, err := os.Stat(p); err == nil {
				when = fi.ModTime().UTC().Format("2006-01-02 15:04 UTC")
			}
		}
		fmt.Fprintf(stdout, "  retired key %s (kept since %s): S3 backups and state archives made before it cannot be restored without this file\n", id, when)
	}
	fmt.Fprintln(stdout, "  servers whose certificates were renewed after a restored backup was made must be enrolled again (docs/install.md#master-key-recovery)")
}
