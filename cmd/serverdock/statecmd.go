package main

import (
	"bufio"
	"context"
	"database/sql"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/user"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/adopt"
	"github.com/Docker-Hunterpedia/serverdock/internal/datadir"
	"github.com/Docker-Hunterpedia/serverdock/internal/secretbox"
	"github.com/Docker-Hunterpedia/serverdock/internal/statebackup"
	"github.com/Docker-Hunterpedia/serverdock/internal/store"
	"github.com/Docker-Hunterpedia/serverdock/internal/update"
	"golang.org/x/term"
)

// `serverdock state restore [--rehearse] ARCHIVE` (plan 0002 M7b; plan 0010 D9): the
// console-only recovery from an encrypted state archive, a recorded CLI exception
// like `admin reset`. It does not go through the server's registry. A restore holds
// the data-directory lock, so it refuses while the server runs; a rehearsal does not
// take it and never touches the live data.

const stateUsage = "usage: serverdock state restore [--data DIR] [--rehearse] [--yes] ARCHIVE\n" +
	"       serverdock state back [--data DIR] [--yes] [NAME]"

// actStateRestored is the audit row of a restore, written into the restored database while
// it is prepared.
const actStateRestored = statebackup.ActionRecorded

func stateMain(args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	restrictUmask()
	if len(args) > 0 && args[0] == "back" {
		return stateBack(args[1:], stdin, stdinIsTerminal(), os.Geteuid(), stdout, stderr)
	}
	return stateRestore(args, stdin, stdinIsTerminal(), os.Geteuid(), stdout, stderr)
}

func stateRestore(args []string, stdin io.Reader, tty bool, euid int, stdout, stderr io.Writer) int {
	if len(args) == 0 || args[0] != "restore" {
		fmt.Fprintln(stderr, stateUsage)
		return 2
	}
	fs := flag.NewFlagSet("state restore", flag.ContinueOnError)
	fs.SetOutput(stderr)
	data := fs.String("data", "/var/lib/serverdock", "data directory")
	rehearse := fs.Bool("rehearse", false, "check the archive on a copy in DATA/tmp (integrity, audit chain, migrations) and change nothing; the server may keep running")
	yes := fs.Bool("yes", false, "do not ask for confirmation (the passphrase is still read from standard input)")
	if err := fs.Parse(args[1:]); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		return 2
	}
	if !*rehearse && refusedInHostShell(stderr, ownProc, "state restore") {
		return 1
	}
	if fs.NArg() != 1 {
		fmt.Fprintln(stderr, stateUsage)
		return 2
	}
	archive := fs.Arg(0)
	// SQLite's file: URLs need an absolute path, and so does a command printed for later.
	abs, err := filepath.Abs(*data)
	if err != nil {
		fmt.Fprintln(stderr, "serverdock state restore:", err)
		return 1
	}
	*data = abs
	if !*rehearse && !*yes && !tty {
		fmt.Fprintln(stderr, "serverdock state restore: this is not a terminal, so it cannot ask for confirmation; run it from a terminal, or pass --yes")
		return 2
	}
	st, err := os.Stat(*data)
	if err != nil {
		fmt.Fprintf(stderr, "serverdock state restore: no data directory at %s: %v\n", *data, err)
		return 1
	}
	if refuseRootOnForeignData("state restore", *data, st, euid, stderr) {
		return 1
	}
	if err := datadir.Prepare(*data); err != nil {
		fmt.Fprintln(stderr, "serverdock state restore:", err)
		return 1
	}
	if !*rehearse && updateUnderWay("state restore", *data, stderr) {
		return 1
	}
	if fi, err := os.Stat(archive); err != nil || !fi.Mode().IsRegular() {
		fmt.Fprintf(stderr, "serverdock state restore: %s is not a readable archive file\n", archive)
		return 1
	}
	in := bufio.NewReader(stdin)
	pass, err := readPassphrase(in, tty, stdout)
	if err != nil {
		fmt.Fprintln(stderr, "serverdock state restore:", err)
		return 1
	}
	ctx := context.Background()
	if *rehearse {
		rep, err := statebackup.Rehearse(ctx, statebackup.RehearseConfig{Data: *data, Archive: archive, Passphrase: pass, KnownSchema: store.KnownSchema()})
		if err != nil {
			fmt.Fprintln(stderr, "serverdock state restore --rehearse:", err)
			return 1
		}
		printRehearsal(stdout, archive, rep)
		if !rep.OK() {
			return 1
		}
		return 0
	}

	unlock, err := store.Lock(*data)
	if err != nil {
		if errors.Is(err, store.ErrLocked) {
			fmt.Fprintln(stderr, "serverdock state restore: ServerDock is running; stop it first: sudo systemctl stop serverdock")
		} else {
			fmt.Fprintln(stderr, "serverdock state restore:", err)
		}
		return 1
	}
	if !*yes {
		printRestoreWarning(*data, stdout)
		line, _ := in.ReadString('\n')
		if strings.TrimSpace(line) != "restore" {
			unlock()
			fmt.Fprintln(stderr, "serverdock state restore: not confirmed; nothing was changed")
			return 1
		}
	}
	// An unfinished restore is returned first, so that what follows is asked about the state
	// that is really there. One that cannot be returned is set aside, and DATA is kept as it is.
	if err := statebackup.Abandon(*data, time.Now()); err != nil {
		if !setJournalAside(ctx, *data, err, stderr) {
			unlock()
			return 1
		}
	}
	// Plan 0040: the older database may not know which apps are restricted. --yes does not
	// answer this one.
	ask := func(question string) (string, bool) {
		fmt.Fprint(stdout, question)
		line, err := in.ReadString('\n')
		return strings.TrimSpace(line), err == nil || line != ""
	}
	if !confirmRestricted(*data, ask, stdout) {
		unlock()
		fmt.Fprintln(stderr, "serverdock state restore: not confirmed; nothing was changed")
		return 1
	}
	res, err := statebackup.Restore(ctx, statebackup.RestoreConfig{Data: *data, Archive: archive, Passphrase: pass, KnownSchema: store.KnownSchema()})
	unlock()
	if err != nil {
		fmt.Fprintln(stderr, "serverdock state restore:", err)
		if res.Kept != "" {
			fmt.Fprintf(stderr, "What was replaced is in %s.\n", res.Kept)
		}
		return 1
	}
	return afterRestore(ctx, *data, archive, res, stdout, stderr)
}

// afterRestore says what a restore or a go-back did, and records it in the database that is
// now in place.
func afterRestore(ctx context.Context, data, archive string, res statebackup.Restored, stdout, stderr io.Writer) int {
	// Said at once: it has happened, and what follows can fail.
	fmt.Fprintln(stdout, "Everyone was signed out, queued jobs were cancelled and open invitations deleted. Every API token was revoked: make new ones. Unused server enrolment tokens were cleared.")
	fmt.Fprintf(stdout, "Everyone has the password, authenticator, passkeys and recovery codes of %s. Changes and removals since then are undone: make them again. Do the same for webhook secrets, site logins, and git and registry credentials.\n",
		res.Facts.Created.UTC().Format("2006-01-02 15:04 UTC"))
	fmt.Fprintln(stdout, "Networks are as in the backup: a separation between services, or \"no internet\", set after it is undone. Check each project's Networks page.")
	printCertCheck(res, stdout)
	if res.Ended.CloudflareHold {
		fmt.Fprintln(stdout, "Cloudflare changes are on hold: if the old machine still runs, both would change the same DNS records. ServerDock changes nothing at Cloudflare until an administrator confirms in Settings > DNS that this machine replaces the old one.")
	}
	if res.Ended.Previews > 0 {
		_, _ = fmt.Fprintf(stdout, "Previews of pull requests: %d are removed when ServerDock starts, with their volumes. The next push, or Create preview, makes one again. A volume of a preview made after this backup is not in it and stays: see the previews guide.\n", res.Ended.Previews)
	}
	if res.Ended.Unclaimed > 0 {
		fmt.Fprintf(stdout, "Apps from templates whose first account was claimed: %d. All count as not claimed again: the archive has no volumes, so such an app can start empty, with its first account open to whoever comes first. In maintenance now, because they stood in public: %d. For each: add a site login, deploy, end maintenance, make or check your account, claim it on the project's page, and only then remove the login.\n", res.Ended.Unclaimed, res.Ended.Maintenance)
	}
	// What was restored is complete and recorded; only reading is left.
	ro, err := store.OpenReadOnly(data, readOnlyOptions(data))
	if err != nil {
		fmt.Fprintln(stderr, "serverdock state: the state was restored, but the database could not be read:", err)
		return 1
	}
	defer func() { _ = ro.Close() }()
	if err := printPeople(ctx, ro.DB, stdout); err != nil {
		fmt.Fprintln(stderr, "serverdock state: the state was restored, but the list of people could not be read:", err)
	}
	if err := printEnrolled(ctx, ro.DB, data, stdout); err != nil {
		fmt.Fprintln(stderr, "serverdock state: the state was restored, but the list of servers could not be read:", err)
	}
	if res.Facts.Version == "" {
		_, _ = fmt.Fprintf(stdout, "Went back to the state of %s. Audit row %d.\n", res.Facts.Created.UTC().Format("2006-01-02 15:04 UTC"), res.AuditID)
	} else {
		_, _ = fmt.Fprintf(stdout, "Restored the state archive from %s (ServerDock %s, schema %d, %d audit rows). Audit row %d.\n",
			res.Facts.Created.UTC().Format("2006-01-02 15:04 UTC"), res.Facts.Version, res.Facts.Schema, res.Facts.AuditRows, res.AuditID)
	}
	if res.Kept != "" {
		fmt.Fprintf(stdout, "What was replaced is in %s. It holds the old master key: delete it once you are sure.\n", res.Kept)
	}
	// An archive from before an adoption knows nothing of the old app that was stopped, and
	// takes the new one for an orphan (plan 0044, D).
	if err := adopt.PrintByHand(stdout, data); err != nil {
		fmt.Fprintln(stderr, "serverdock state restore: the commands of an adoption could not be read from DATA/adoptions:", err)
	}
	if res.RetireError != "" {
		_, _ = fmt.Fprintln(stderr, "serverdock state: the replaced master key could not be kept in DATA/keys/retired:", res.RetireError)
	} else if len(res.Retired) > 0 {
		_, _ = fmt.Fprintf(stdout, "The replaced master key(s) %s were copied to DATA/keys/retired, so S3 backups made with them still open.\n", strings.Join(res.Retired, ", "))
	}
	// A database from before a master key re-key names a retired key (Recover row 5, plan 0033 D7).
	rec, rerr := recoverRestoredKeys(ctx, data, stderr)
	switch {
	case rerr != nil:
		fmt.Fprintln(stderr, "serverdock state restore:", rerr)
		return 1
	case rec.Row == 5:
		fmt.Fprintln(stdout, rec.Note)
		fmt.Fprintln(stdout, "The server will not start until you run `serverdock admin rekey-master --resume`.")
		fmt.Fprintln(stdout, "Servers whose certificates were renewed after this archive was made must be enrolled again (their new certificates are not in it); see docs/install.md#master-key-recovery.")
		return 0
	}
	fmt.Fprintln(stdout, "Servers whose certificates were renewed after this archive was made must be enrolled again (their new certificates are not in it); see docs/install.md#master-key-recovery.")
	fmt.Fprintln(stdout, "Start the server: sudo systemctl start serverdock")
	return 0
}

// recoverRestoredKeys opens the restored database to see whether its master key is the one in
// DATA/keys.
func recoverRestoredKeys(ctx context.Context, data string, stderr io.Writer) (secretbox.Recovery, error) {
	st, err := store.Open(ctx, data)
	if err != nil {
		return secretbox.Recovery{}, err
	}
	defer func() { _ = st.Close() }()
	return recoverKeyFiles(ctx, st, data, true, slog.New(slog.NewTextHandler(stderr, &slog.HandlerOptions{Level: slog.LevelWarn})))
}

// setJournalAside says that an unfinished restore cannot be returned, and where what it moved
// is, and renames its journal so that the console can go on. Nothing in DATA/backups changes.
func setJournalAside(ctx context.Context, data string, why error, stderr io.Writer) bool {
	_, _ = fmt.Fprintln(stderr, "serverdock state: the unfinished restore cannot be undone:", why)
	listIncomplete(data, stderr)
	if err := statebackup.SetAsideJournal(data); err != nil {
		_, _ = fmt.Fprintln(stderr, "serverdock state: its journal could not be set aside:", err)
		return false
	}
	_, _ = fmt.Fprintln(stderr, "Its journal was renamed to "+filepath.Join(statebackup.RestoreDir(data), "journal.json.unreadable")+". What is in DATA now is kept in a new folder by this command.")
	return true
}

// listIncomplete names the kept folders without a database: a restore that stopped while it
// moved files leaves the keys of the state it was replacing in one.
func listIncomplete(data string, w io.Writer) {
	names, err := statebackup.ListIncomplete(data)
	if err != nil {
		_, _ = fmt.Fprintln(w, "serverdock state:", err)
	}
	for _, n := range names {
		_, _ = fmt.Fprintf(w, "  %s is incomplete: it holds the keys of the state that was being replaced\n", filepath.Join(data, "backups", n))
	}
}

// updateUnderWay refuses while an update is in its trial: its rollback would put the snapshot
// from before the update over the restored database, beside the keys of the backup.
func updateUnderWay(what, data string, stderr io.Writer) bool {
	s, err := update.Read(data)
	switch {
	case err != nil:
		_, _ = fmt.Fprintf(stderr, "serverdock %s: update.json cannot be read, so nothing was changed: %v\n", what, err)
	case s != nil && !s.Terminal():
		_, _ = fmt.Fprintf(stderr, "serverdock %s: an update to %s is not over (phase %s); nothing was changed. Start ServerDock, so that the update ends or rolls back, then run this again\n", what, s.To, s.Phase)
	default:
		return false
	}
	return true
}

// printPeople names everyone who can sign in to the restored database, with their
// role: the archive may hold somebody who was removed after it was made, and only
// the operator knows that.
func printPeople(ctx context.Context, db *sql.DB, w io.Writer) error {
	rows, err := db.QueryContext(ctx, `SELECT username, scope FROM users
		WHERE password_hash IS NOT NULL AND totp_confirmed_at IS NOT NULL AND removed_at IS NULL ORDER BY scope <> 'admin', username`)
	if err != nil {
		return err
	}
	defer func() { _ = rows.Close() }()
	var people []string
	for rows.Next() {
		var name, scope string
		if err := rows.Scan(&name, &scope); err != nil {
			return err
		}
		role := "member"
		if scope == "admin" {
			role = "administrator"
		}
		people = append(people, fmt.Sprintf("  %s (%s)", name, role))
	}
	if err := rows.Err(); err != nil {
		return err
	}
	if len(people) == 0 {
		fmt.Fprintln(w, "Nobody in the restored database can sign in.")
		return nil
	}
	fmt.Fprintf(w, "People who can sign in:\n%s\nIf anyone should not be here, remove them in Settings › People right after you start the server.\n", strings.Join(people, "\n"))
	return nil
}

// printRestoreWarning says what a restore changes and asks for the confirming word.
func printRestoreWarning(data string, w io.Writer) {
	fmt.Fprintf(w, "This replaces the database, DATA/keys and DATA/pki in %s with the archive's. What is replaced is kept in %s/backups/pre-restore-<time>/.\n", data, strings.TrimSuffix(data, "/"))
	fmt.Fprintln(w, "Apps added or deployed after the archive was made keep running. ServerDock does not remove their containers: deploy them again, or for an app the archive does not know, add it again.")
	fmt.Fprintln(w, "It signs everyone out, cancels queued jobs, deletes open invitations and revokes every API token: tokens have to be made again, and scripts that use one stop working until then.")
	fmt.Fprintln(w, "People removed after this backup was made can sign in again with their old password and authenticator. Remove them again as soon as the server starts.")
	fmt.Fprint(w, "Type restore to continue: ")
}

// serverLine is a server with when and from where it enrolled.
func serverLine(name, enrolled, address string) string {
	var at []string
	if len(enrolled) >= 10 {
		at = append(at, "enrolled "+enrolled[:10])
	}
	if address != "" {
		at = append(at, "from "+address)
	}
	if len(at) == 0 {
		return "  " + name
	}
	return "  " + name + " (" + strings.Join(at, " ") + ")"
}

// printCertCheck says what became of the server certificates of the archive. It is said
// right after the restore: a later step can fail.
func printCertCheck(res statebackup.Restored, w io.Writer) {
	lines := func(servers []statebackup.RevokedServer) string {
		var out []string
		for _, s := range servers {
			out = append(out, serverLine(s.Name, s.Enrolled, s.Address))
		}
		return strings.Join(out, "\n")
	}
	if len(res.Revoked) > 0 {
		_, _ = fmt.Fprintf(w, "Revoked by this restore:\n%s\nThe database that was replaced did not have the certificate the archive has for them: they were revoked, removed, enrolled again or renewed since. Their old certificates are refused. A machine that is still yours has to be enrolled again (on the Servers page); its apps keep running meanwhile.\n", lines(res.Revoked))
	}
	if len(res.Unchecked) > 0 {
		_, _ = fmt.Fprintf(w, "Which server certificates are current could not be checked:\n%s\nA server removed, revoked or enrolled again since this archive is accepted with its old certificate.\n", lines(res.Unchecked))
	}
}

// printEnrolled names the enrolled servers of the restored database. The revoke command
// works while ServerDock is stopped.
func printEnrolled(ctx context.Context, db *sql.DB, data string, w io.Writer) error {
	rows, err := db.QueryContext(ctx, `SELECT name, COALESCE(enrolled_at, ''), COALESCE(enrolled_from, '') FROM servers WHERE state = 'enrolled' ORDER BY name`)
	if err != nil {
		return err
	}
	defer func() { _ = rows.Close() }()
	var names []string
	for rows.Next() {
		var n, at, from string
		if err := rows.Scan(&n, &at, &from); err != nil {
			return err
		}
		names = append(names, serverLine(n, at, from))
	}
	if err := rows.Err(); err != nil || len(names) == 0 {
		return err
	}
	// The command must run as the data's owner (refuseRootOnForeignData).
	sudo := "sudo "
	if st, err := os.Stat(data); err == nil {
		if sys, ok := st.Sys().(*syscall.Stat_t); ok && sys.Uid != 0 {
			who := "'#" + strconv.Itoa(int(sys.Uid)) + "'"
			if u, err := user.LookupId(strconv.Itoa(int(sys.Uid))); err == nil {
				who = u.Username
			}
			sudo = "sudo -u " + who + " "
		}
	}
	fmt.Fprintf(w, "Enrolled servers:\n%s\nRevoke any that should not be here before starting: %sserverdock servers revoke NAME --data %s\n",
		strings.Join(names, "\n"), sudo, shellQuote(data))
	return nil
}

// readPassphrase reads one line. On a terminal it prompts and reads with echo off
// (x/term turns echo off with an ioctl on fd 0; no child process is started, so no
// child is handed this process's stdin). Nothing has been read through in before,
// so reading the terminal directly loses no buffered input.
func readPassphrase(in *bufio.Reader, tty bool, stdout io.Writer) (string, error) {
	var line string
	if tty {
		fmt.Fprint(stdout, "Backup passphrase: ")
		b, err := term.ReadPassword(int(os.Stdin.Fd()))
		fmt.Fprintln(stdout)
		if err != nil {
			return "", errors.New("the passphrase could not be read from the terminal")
		}
		line = string(b)
	} else {
		var err error
		line, err = in.ReadString('\n')
		if err != nil && line == "" {
			return "", errors.New("no passphrase was given on standard input")
		}
	}
	p := strings.TrimRight(line, "\r\n")
	if p == "" {
		return "", errors.New("the passphrase is empty")
	}
	return p, nil
}

func printRehearsal(w io.Writer, archive string, r statebackup.Report) {
	f := r.Facts
	fmt.Fprintf(w, "Archive %s: made %s by ServerDock %s, schema %d.\n", archive, f.Created.UTC().Format("2006-01-02 15:04 UTC"), f.Version, f.Schema)
	word := func(ok bool) string {
		if ok {
			return "ok"
		}
		return "PROBLEM"
	}
	fmt.Fprintf(w, "  authentic and complete: ok\n")
	if !r.Restorable {
		fmt.Fprintf(w, "  schema: PROBLEM: the archive is newer than this ServerDock (schema %d, this one knows %d); restore it with that version or a newer one\n", f.Schema, store.KnownSchema())
		return
	}
	fmt.Fprintf(w, "  database integrity_check: %s (%s)\n", word(r.Integrity == "ok"), r.Integrity)
	if r.AuditOK {
		fmt.Fprintf(w, "  audit chain: ok (%d rows)\n", r.AuditRows)
	} else {
		fmt.Fprintf(w, "  audit chain: PROBLEM (first broken row %d)\n", r.AuditBroken)
	}
	fmt.Fprintf(w, "  audit head matches the archive's record: %s\n", word(r.HeadMatches))
	if r.PrepareError != "" {
		fmt.Fprintf(w, "  preparing the database for a restore: PROBLEM: %s\n", r.PrepareError)
	} else if r.MigrateError != "" {
		fmt.Fprintf(w, "  migrations on a scratch copy: PROBLEM: %s\n", r.MigrateError)
	} else {
		fmt.Fprintf(w, "  migrations on a scratch copy: ok (to schema %d)\n", r.MigratedTo)
	}
	if r.OK() {
		fmt.Fprintln(w, "The rehearsal passed. The live data was not touched.")
	} else {
		fmt.Fprintln(w, "The rehearsal found a problem. The live data was not touched.")
	}
}

// stateBack puts the state from before a restore in place again (plan 0054 D5), with the
// service stopped. An unfinished restore is undone by this: that is going back.
func stateBack(args []string, stdin io.Reader, tty bool, euid int, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("state back", flag.ContinueOnError)
	fs.SetOutput(stderr)
	data := fs.String("data", "/var/lib/serverdock", "data directory")
	yes := fs.Bool("yes", false, "do not ask for confirmation")
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		return 2
	}
	if fs.NArg() > 1 {
		_, _ = fmt.Fprintln(stderr, stateUsage)
		return 2
	}
	if refusedInHostShell(stderr, ownProc, "state back") {
		return 1
	}
	fail := func(err error) int {
		_, _ = fmt.Fprintln(stderr, "serverdock state back:", err)
		return 1
	}
	abs, err := filepath.Abs(*data)
	if err != nil {
		return fail(err)
	}
	*data = abs
	if !*yes && !tty {
		_, _ = fmt.Fprintln(stderr, "serverdock state back: this is not a terminal, so it cannot ask for confirmation; run it from a terminal, or pass --yes")
		return 2
	}
	st, err := os.Stat(*data)
	if err != nil {
		return fail(fmt.Errorf("no data directory at %s: %w", *data, err))
	}
	if refuseRootOnForeignData("state back", *data, st, euid, stderr) {
		return 1
	}
	if err := datadir.Prepare(*data); err != nil {
		return fail(err)
	}
	unlock, err := store.Lock(*data)
	if err != nil {
		if errors.Is(err, store.ErrLocked) {
			err = errors.New("ServerDock is running; stop it first: sudo systemctl stop serverdock")
		}
		return fail(err)
	}
	defer unlock()
	if updateUnderWay("state back", *data, stderr) {
		return 1
	}
	// A journal that cannot be read does not stop this command: a kept state is chosen by name.
	journal, jerr := statebackup.ReadJournal(*data)
	unfinished := jerr == nil && journal != nil && !journal.Finished()
	kept, err := statebackup.ListKept(*data)
	if err != nil {
		return fail(err)
	}
	name := fs.Arg(0)
	if unfinished && name != "" {
		return fail(errors.New("a restore is not finished, and going back returns what was there before it; run this without a name (nothing was changed)"))
	}
	if jerr != nil {
		_, _ = fmt.Fprintln(stdout, "The journal of the last restore cannot be read, so it is not known which state that restore replaced. Choose one by name.")
		listIncomplete(*data, stdout)
	}
	if !unfinished {
		if len(kept) == 0 {
			return fail(errors.New("there is no earlier state to go back to in " + filepath.Join(*data, "backups")))
		}
		_, _ = fmt.Fprintln(stdout, "Earlier states, newest first:")
		for _, k := range kept {
			_, _ = fmt.Fprintf(stdout, "  %s (replaced %s)\n", k.Name, k.At.Format("2006-01-02 15:04 UTC"))
		}
		if name == "" {
			if jerr != nil {
				return fail(errors.New("name the state to go back to: serverdock state back NAME (nothing was changed)"))
			}
			name = kept[0].Name
			if journal != nil && journal.Finished() {
				if prefer := journal.BackTarget(); prefer != "" && slices.ContainsFunc(kept, func(k statebackup.Kept) bool { return k.Name == prefer }) {
					name = prefer
				}
			}
		}
	}
	in := bufio.NewReader(stdin)
	if !*yes {
		if unfinished {
			_, _ = fmt.Fprintln(stdout, "A restore is not finished. This returns ServerDock to what it was before it.")
		} else {
			_, _ = fmt.Fprintf(stdout, "This replaces the database, DATA/keys and DATA/pki with %s. What is there now is kept too.\n"+
				"It signs everyone out, cancels queued jobs, deletes open invitations and revokes every API token.\n"+
				"People removed since then can sign in again with their old password and authenticator. Remove them again as soon as the server starts.\n", name)
		}
		_, _ = fmt.Fprint(stdout, "Type back to continue: ")
		line, _ := in.ReadString('\n')
		if strings.TrimSpace(line) != "back" {
			return fail(errors.New("not confirmed; nothing was changed"))
		}
	}
	ctx := context.Background()
	if unfinished {
		if err := statebackup.Abandon(*data, time.Now()); err != nil {
			return fail(fmt.Errorf("%w. `serverdock state restore` with a backup sets the journal aside and goes on", err))
		}
		_, _ = fmt.Fprintln(stdout, "ServerDock is as it was before the restore. Start it: sudo systemctl start serverdock")
		return 0
	}
	// The state gone back to does not have what was restricted since it was kept (plan 0040).
	// --yes does not answer this one. --yes says nothing about removed people, so it is said.
	if *yes {
		_, _ = fmt.Fprintln(stdout, "People removed since then can sign in again with their old password and authenticator. Remove them again as soon as the server starts.")
	}
	ask := func(question string) (string, bool) {
		_, _ = fmt.Fprint(stdout, question)
		line, err := in.ReadString('\n')
		return strings.TrimSpace(line), err == nil || line != ""
	}
	if !confirmRestricted(*data, ask, stdout) {
		return fail(errors.New("not confirmed; nothing was changed"))
	}
	if jerr != nil {
		// The console takes over: the unreadable journal is set aside, nothing is guessed from it.
		if err := statebackup.SetAsideJournal(*data); err != nil {
			return fail(err)
		}
	}
	res, err := statebackup.Back(ctx, statebackup.RestoreConfig{Data: *data, KnownSchema: store.KnownSchema()}, name)
	unlock()
	if err != nil {
		return fail(err)
	}
	return afterRestore(ctx, *data, name, res, stdout, stderr)
}
