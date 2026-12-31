package main

import (
	"bufio"
	"bytes"
	"context"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/actions"
	"github.com/Docker-Hunterpedia/serverdock/internal/alerts"
	"github.com/Docker-Hunterpedia/serverdock/internal/api"
	"github.com/Docker-Hunterpedia/serverdock/internal/audit"
	"github.com/Docker-Hunterpedia/serverdock/internal/auth"
	"github.com/Docker-Hunterpedia/serverdock/internal/datadir"
	"github.com/Docker-Hunterpedia/serverdock/internal/jobs"
	"github.com/Docker-Hunterpedia/serverdock/internal/metrics"
	"github.com/Docker-Hunterpedia/serverdock/internal/secretbox"
	"github.com/Docker-Hunterpedia/serverdock/internal/statebackup"
	"github.com/Docker-Hunterpedia/serverdock/internal/store"
	"github.com/Docker-Hunterpedia/serverdock/internal/update"
)

// `serverdock admin reset-login <name>` (plan 0055): a new password and authenticator for one
// person. Nobody else is touched and no app stops. With the server running it leaves a
// request (auth.LoginApplier carries it out); with it stopped it does the work itself.

const resetLoginUsage = "usage: serverdock admin reset-login <name> [--data DIR]"

// serverTerminalEnv marks a shell that ServerDock's own terminal started.
const serverTerminalEnv = "SERVERDOCK_TERMINAL"

// resetLoginEnv is what a test replaces.
type resetLoginEnv struct {
	in       io.Reader
	tty      bool // input AND output are terminals
	euid     int
	terminal func() bool // inside a ServerDock terminal
	now      func() time.Time
	wait     time.Duration // how long to wait for a running server
}

func defaultResetLoginEnv(stdin io.Reader) resetLoginEnv {
	return resetLoginEnv{in: stdin, tty: stdinIsTerminal() && stdoutIsTerminal(), euid: os.Geteuid(), now: time.Now, wait: 10 * time.Second,
		terminal: func() bool { return inServerDockTerminal(os.Getenv(serverTerminalEnv), "/proc", os.Getppid()) }}
}

func stdoutIsTerminal() bool {
	st, err := os.Stdout.Stat()
	return err == nil && st.Mode()&os.ModeCharDevice != 0
}

// inServerDockTerminal looks at the marker and, because sudo drops the environment, at the
// parent processes for the terminal's host-shell service.
func inServerDockTerminal(marker, proc string, pid int) bool {
	if marker != "" {
		return true
	}
	for range 32 {
		if pid <= 1 {
			return false
		}
		dir := filepath.Join(proc, strconv.Itoa(pid))
		cmdline, err := os.ReadFile(filepath.Join(dir, "cmdline"))
		if err != nil {
			return false
		}
		args := strings.Split(string(cmdline), "\x00")
		if len(args) > 1 && filepath.Base(args[0]) == "serverdock" && (args[1] == "host-shell" || args[1] == hostShellSession) {
			return true
		}
		stat, err := os.ReadFile(filepath.Join(dir, "stat"))
		if err != nil {
			return false
		}
		// "pid (name) state ppid ...": the name may hold spaces and brackets.
		f := strings.Fields(string(stat[bytes.LastIndexByte(stat, ')')+1:]))
		if len(f) < 2 {
			return false
		}
		if pid, err = strconv.Atoi(f[1]); err != nil {
			return false
		}
	}
	return false
}

// stoppedJobs cancels a person's jobs when no scheduler runs.
type stoppedJobs struct{ s *jobs.Store }

func (j stoppedJobs) CancelPersonJobsTx(ctx context.Context, tx *sql.Tx, user int64, running bool, reason string) (func(), error) {
	_, _, err := j.s.CancelPersonJobsTx(ctx, tx, user, running, reason)
	return nil, err
}

// recordLoginReset writes the alert in the reset's transaction.
func recordLoginReset(now func() time.Time) func(context.Context, *sql.Tx, int64, string, int64) error {
	return func(ctx context.Context, tx *sql.Tx, user int64, name string, asked int64) error {
		return alerts.Record(ctx, tx, alerts.LoginReset(user, name, asked), now())
	}
}

// loginTarget is what the command shows before it asks.
type loginTarget struct {
	name, role        string
	sessions, keys    int
	tokens            []string
	channels, updates int
}

var errNoSuchPerson = errors.New("no such person")

func readLoginTarget(ctx context.Context, db *sql.DB, name string, now time.Time) (loginTarget, error) {
	var t loginTarget
	var scope string
	var id int64
	err := db.QueryRowContext(ctx, `SELECT id, username, scope FROM users WHERE username = ? AND removed_at IS NULL
		AND password_hash IS NOT NULL AND totp_confirmed_at IS NOT NULL`, name).Scan(&id, &t.name, &scope)
	if errors.Is(err, sql.ErrNoRows) {
		return t, errNoSuchPerson
	}
	if err != nil {
		return t, err
	}
	t.role = auth.RoleName(auth.RoleOf(scope))
	if err := db.QueryRowContext(ctx, `SELECT (SELECT count(*) FROM sessions WHERE user_id = ?1 AND idle_expires_at > ?2 AND abs_expires_at > ?2),
		(SELECT count(*) FROM passkeys WHERE user_id = ?1),
		(SELECT count(*) FROM notify_channels WHERE enabled = 1),
		(SELECT count(*) FROM auto_update_policies WHERE enabled = 1 AND set_by_kind = 'user' AND set_by_id = CAST(?1 AS TEXT))`, id, now.Unix()).
		Scan(&t.sessions, &t.keys, &t.channels, &t.updates); err != nil {
		return t, err
	}
	rows, err := db.QueryContext(ctx, `SELECT name FROM api_tokens WHERE user_id = ? AND revoked_at IS NULL AND expires_at > ? ORDER BY id`, id, now.Unix())
	if err != nil {
		return t, err
	}
	defer rows.Close()
	for rows.Next() {
		var n string
		if err := rows.Scan(&n); err != nil {
			return t, err
		}
		t.tokens = append(t.tokens, strconv.QuoteToGraphic(n))
	}
	return t, rows.Err()
}

func peopleNames(ctx context.Context, db *sql.DB) string {
	rows, err := db.QueryContext(ctx, `SELECT username, scope FROM users WHERE removed_at IS NULL AND password_hash IS NOT NULL AND totp_confirmed_at IS NOT NULL ORDER BY id`)
	if err != nil {
		return "(could not be read)"
	}
	defer rows.Close()
	var out []auth.RemovedPerson
	for rows.Next() {
		var p auth.RemovedPerson
		var scope string
		if rows.Scan(&p.Username, &scope) != nil {
			return "(could not be read)"
		}
		p.Role = auth.RoleName(auth.RoleOf(scope))
		out = append(out, p)
	}
	if len(out) == 0 {
		return "(none: ServerDock has no administrator yet; use the setup token)"
	}
	return peopleList(out)
}

// resetAccess is one look at the data: the open store, which holds the data lock, or a
// read-only handle beside a running server.
type resetAccess struct {
	stor  *store.Store // nil: a server holds the lock
	db    *sql.DB
	close func() // safe to call twice
}

// startingOrOld is said when the lock is held and the database is not yet one to read.
const startingOrOld = "ServerDock is starting, or older than this program. Wait a minute and try again; if it stays, restart it (systemctl restart serverdock)"

func openForReset(ctx context.Context, data string, log *slog.Logger) (resetAccess, error) {
	a := resetAccess{close: func() {}}
	// An ADR 0018 update trial that is not over: its rollback puts back the database from
	// before the reset, and the old login with it. Read before the store is opened (which may
	// migrate) and again under its lock.
	if msg := unfinishedWork(data); msg != "" {
		return a, errors.New(msg)
	}
	// store.Open first: after a kill the database has a log that only a writer may merge, and
	// reading it would fail. Only a held lock means that a server runs.
	stor, err := store.Open(ctx, data)
	if errors.Is(err, store.ErrLocked) {
		ro, err := store.OpenReadOnly(data, store.ReadOnlyOptions{})
		if err != nil {
			return a, fmt.Errorf("%s: %w", startingOrOld, err)
		}
		var has bool
		if err := ro.DB.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM sqlite_master WHERE name = 'login_resets')`).Scan(&has); err != nil || !has {
			_ = ro.Close()
			return a, errors.Join(errors.New(startingOrOld), err)
		}
		a.db, a.close = ro.DB, sync.OnceFunc(func() { _ = ro.Close() })
		return a, nil
	}
	if err != nil {
		return a, err
	}
	closeStore := sync.OnceFunc(func() { _ = stor.Close() })
	if msg := unfinishedWork(data); msg != "" {
		closeStore()
		return a, errors.New(msg)
	}
	if rec, err := recoverKeyFiles(ctx, stor, data, true, log); err != nil {
		closeStore()
		return a, err
	} else if rec.Row == 5 {
		closeStore()
		return a, errors.New(rec.Note)
	}
	a.stor, a.db, a.close = stor, stor.R, closeStore
	return a, nil
}

// unfinishedWork says why a reset must wait, or "": an update or a restore that is not over
// puts another database in place at the next start, and with it the old login.
func unfinishedWork(data string) string {
	if msg := unfinishedUpdate(data); msg != "" {
		return msg
	}
	j, err := statebackup.ReadJournal(data)
	switch {
	case err != nil:
		return err.Error() + "; nothing was changed. Run `sudo -u serverdock serverdock state back`, or `sudo -u serverdock serverdock state restore` with a backup"
	case j != nil && !j.Finished():
		return "a restore of ServerDock is not finished; nothing was changed. Start ServerDock so that it finishes, then reset the login"
	}
	return ""
}

// unfinishedUpdate says why a reset must wait for an update, or "".
func unfinishedUpdate(data string) string {
	s, err := update.Read(data)
	if err != nil {
		return "update.json cannot be read: " + err.Error()
	}
	if s != nil && !s.Terminal() {
		return fmt.Sprintf("an update to %s is in its trial (phase %s); a rollback would undo the reset. Start ServerDock, wait until the update is done or rolled back, and run this again", s.To, s.Phase)
	}
	return ""
}

func adminResetLogin(args []string, env resetLoginEnv, stdout, stderr io.Writer) int {
	say := func(format string, a ...any) { _, _ = fmt.Fprintf(stdout, format+"\n", a...) }
	fail := func(format string, a ...any) int {
		_, _ = fmt.Fprintf(stderr, "serverdock admin reset-login: "+format+"\n", a...)
		return 1
	}
	fs := flag.NewFlagSet("admin reset-login", flag.ContinueOnError)
	fs.SetOutput(stderr)
	data := fs.String("data", "/var/lib/serverdock", "data directory")
	var names []string
	// The name may stand before or after the flags.
	for rest := args; ; {
		if err := fs.Parse(rest); err != nil {
			if errors.Is(err, flag.ErrHelp) {
				return 0
			}
			return 2
		}
		if fs.NArg() == 0 {
			break
		}
		names, rest = append(names, fs.Arg(0)), fs.Args()[1:]
	}
	if len(names) != 1 {
		_, _ = fmt.Fprintln(stderr, resetLoginUsage)
		return 2
	}
	name := names[0]
	if !env.tty {
		// No --yes: the code must not end up in a pipe, a cron mail or a CI log.
		_, _ = fmt.Fprintln(stderr, "serverdock admin reset-login: run it in a terminal; input and output must both be one")
		return 2
	}
	if env.terminal() {
		return fail("this is a ServerDock terminal. The reset can end it before you see the code: use SSH or the server's own console")
	}
	st, err := os.Stat(*data)
	if err != nil {
		return fail("no data directory at %s: %v", *data, err)
	}
	if refuseRootOnForeignData("admin reset-login "+shellQuote(name), *data, st, env.euid, stderr) {
		return 1
	}
	if err := datadir.Prepare(*data); err != nil {
		return fail("%v", err)
	}
	ctx := context.Background()
	log := slog.New(slog.NewTextHandler(stderr, &slog.HandlerOptions{Level: slog.LevelWarn}))

	acc, err := openForReset(ctx, *data, log)
	if err != nil {
		return fail("%v", err)
	}
	defer func() { acc.close() }()
	db := acc.db
	key, err := secretbox.CheckKey(ctx, *data, secretbox.SQLMeta{R: db})
	if err != nil {
		return fail("checking the master key: %v", err)
	}
	if key != secretbox.KeyOK {
		return fail("the master key is missing, damaged or not this database's, so no new authenticator could be stored. Restore it from a backup, or see `serverdock admin reset` (it removes everyone)")
	}

	target, err := readLoginTarget(ctx, db, name, env.now())
	if errors.Is(err, errNoSuchPerson) {
		return fail("nobody who can sign in is called %q. People: %s", name, peopleNames(ctx, db))
	}
	if err != nil {
		return fail("%v", err)
	}
	// Never hold the data lock while a person reads: a server that restarts would fail on it
	// until systemd gives up.
	acc.close()
	tokens := "none"
	if len(target.tokens) > 0 {
		tokens = strings.Join(target.tokens, ", ")
	}
	say("Reset the login of %s (%s).", target.name, target.role)
	say("This ends, at once:")
	say("  the password, the authenticator, the recovery codes and %d passkey(s)", target.keys)
	say("  %d session(s), their terminals and phone notifications", target.sessions)
	say("  their API tokens (AI clients and CI that use them stop working): %s", tokens)
	say("  their queued and running jobs, and invitations they made")
	if target.updates > 0 {
		say("  %d automatic-update rule(s) they turned on stop until somebody turns them on again", target.updates)
	}
	say("The account, its role and its history stay. Nobody else is touched and no app stops.")
	_, _ = fmt.Fprintf(stdout, "Type %s to continue: ", target.name)
	line, _ := bufio.NewReader(env.in).ReadString('\n')
	if strings.TrimSpace(line) != target.name {
		return fail("not confirmed; nothing was changed")
	}

	// Nothing stayed open while the person read: a server that started meanwhile has the lock
	// now, and an update may have begun.
	if acc, err = openForReset(ctx, *data, log); err != nil {
		return fail("%v", err)
	}
	running := acc.stor == nil

	code, hash, err := auth.NewResetCode()
	if err != nil {
		return fail("%v", err)
	}
	in := auth.LoginResetArgs{Username: target.name, CodeHash: hash, RequestedAt: env.now().UnixNano()}
	var state resetState
	if running {
		acc.close()
		state, err = requestReset(ctx, *data, in, env.wait, log)
	} else {
		state, err = resetStopped(ctx, acc.stor, in, env.now, log)
		acc.close()
	}
	if err != nil {
		return fail("It failed; nothing was changed: %v", err)
	}
	switch state {
	case resetDone:
		say("\nDone. The old login of %s no longer works.", target.name)
	case resetWaiting:
		say("\nRequested, NOT DONE YET: the old login of %s still works. It is carried out when the code is used, within 10 minutes, or when ServerDock starts.", target.name)
	case resetFailed:
		return fail("It failed; nothing was changed. See the server's log")
	case resetUnknown:
		say("\nThe request was taken, but whether it was carried out could not be read. Try the code; if it is refused, see the server's log.")
	}
	say("\nThe reset code, shown only now:\n\n  %s\n", code)
	say("On the sign-in page open \"Can't sign in?\", choose \"I have a reset code\" (or open /reset), and paste it.")
	say("It works once, for one hour. Run this command again for a new one.")
	say("If the panel refuses your address, see `serverdock access reset`.")
	say("A reset does not undo what was done with the old login: deploy hooks, webhooks, notification channels and changes to apps stay. Check Activity.")
	if target.channels == 0 {
		say("No notification channel is set up, so the alert about this reset is only in the panel and the activity log.")
	}
	if !running {
		say("ServerDock is stopped: start it to use the code (systemctl start serverdock).")
	}
	return 0
}

type resetState int

const (
	resetDone resetState = iota
	resetWaiting
	resetFailed
	resetUnknown
)

// resetStopped does the work itself, under the data lock the open store holds.
func resetStopped(ctx context.Context, stor *store.Store, in auth.LoginResetArgs, now func() time.Time, log *slog.Logger) (resetState, error) {
	auditLog, err := audit.New(stor, log)
	if err != nil {
		return resetFailed, fmt.Errorf("audit log: %w", err)
	}
	defer func() { _ = auditLog.Flush(context.WithoutCancel(ctx)) }()
	as := auth.NewStore(stor, nil, nil, auth.Options{Log: log, Now: now})
	reg := actions.New(auditLog, log)
	auth.RegisterLoginReset(reg, as, auth.LoginResetHooks{Jobs: stoppedJobs{jobs.NewStore(stor, now)}, Stopped: true, Record: recordLoginReset(now)})
	raw, err := json.Marshal(in)
	if err != nil {
		return resetFailed, err
	}
	res, err := reg.SystemInvoker().Invoke(ctx, auth.LoginResetAction, raw, actions.Options{})
	out, _ := res.Out.(auth.LoginResetResult)
	if err != nil && !errors.Is(err, audit.ErrAuditOutcome) {
		return resetFailed, err
	}
	if err == nil && !out.Applied {
		return resetFailed, errors.New("a newer reset of this person was found")
	}
	return resetDone, nil
}

// requestReset leaves the request for the running server, wakes it, and looks for up to wait
// whether it was carried out. It looks at the file FIRST and at the row SECOND: the server
// removes the file only after the commit.
func requestReset(ctx context.Context, data string, in auth.LoginResetArgs, wait time.Duration, log *slog.Logger) (resetState, error) {
	f, err := auth.WriteLoginRequest(data, in)
	if err != nil {
		return resetFailed, fmt.Errorf("the request could not be left: %w", err)
	}
	hash, err := hex.DecodeString(in.CodeHash)
	if err != nil {
		return resetFailed, err
	}
	applied := func() (bool, error) {
		// A new handle each time: it then sees what the server has committed since.
		ro, err := store.OpenReadOnly(data, store.ReadOnlyOptions{})
		if err != nil {
			return false, err
		}
		defer func() { _ = ro.Close() }()
		var ok bool
		err = ro.DB.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM login_resets WHERE token_hash = ?)`, hash).Scan(&ok)
		return ok, err
	}
	client := controlClient(filepath.Join(data, "run", "cp.sock"))
	defer client.CloseIdleConnections()
	var poked time.Time
	for deadline := time.Now().Add(wait); ; {
		waiting := f.Waiting()
		ok, err := applied()
		switch {
		case ok:
			return resetDone, nil
		case err == nil && !waiting:
			return resetFailed, nil
		}
		if !time.Now().Before(deadline) {
			if waiting {
				return resetWaiting, nil
			}
			log.Warn("the reset could not be checked", "err", err.Error())
			return resetUnknown, nil
		}
		// Ask again after a second: the server looks at most once a second.
		if time.Since(poked) > 1100*time.Millisecond {
			poked = time.Now()
			pokeReset(ctx, client)
		}
		time.Sleep(100 * time.Millisecond)
	}
}

func controlClient(socket string) *http.Client {
	return &http.Client{Timeout: 3 * time.Second, Transport: &http.Transport{DisableKeepAlives: true,
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			var d net.Dialer
			return d.DialContext(ctx, "unix", socket)
		}}}
}

// pokeReset is a reset attempt with an empty code: the server applies what waits first. A
// failure changes nothing: the server also looks every 10 minutes and at its start.
func pokeReset(ctx context.Context, client *http.Client) {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, "http://127.0.0.1/api/v1/reset/begin", strings.NewReader(`{"token":""}`))
	if err != nil {
		return
	}
	req.Host = "127.0.0.1"
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Forwarded-For", "127.0.0.1") // as Caddy does; loopback passes the panel's guards
	resp, err := client.Do(req)
	if err != nil {
		return
	}
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
	_ = resp.Body.Close()
}

// newLoginApplier is the running server's one applier.
func newLoginApplier(data string, as *auth.Store, inv *actions.SystemInvoker, closed func() bool, log *slog.Logger) *auth.LoginApplier {
	return &auth.LoginApplier{Data: data, Auth: as, Closed: closed, Now: time.Now, Log: log,
		Run: func(ctx context.Context, in auth.LoginResetArgs) error {
			raw, err := json.Marshal(in)
			if err != nil {
				return err
			}
			_, err = inv.Invoke(ctx, auth.LoginResetAction, raw, actions.Options{})
			return err
		}}
}

// withLoginResets carries waiting requests out in the 10-minute look.
func withLoginResets(next func(context.Context, []metrics.Average), a *auth.LoginApplier) func(context.Context, []metrics.Average) {
	return func(ctx context.Context, avg []metrics.Average) {
		next(ctx, avg)
		a.Apply(ctx)
	}
}

// loginResetDeps serves the two steps of /reset.
func loginResetDeps(a *auth.LoginApplier, eng *alerts.Engine) api.LoginResetDeps {
	record := func(ctx context.Context, tx *sql.Tx, user int64, name string) error {
		return alerts.Record(ctx, tx, alerts.NewLogin(user, name, time.Now().UnixNano()), time.Now())
	}
	return api.LoginResetDeps{Apply: a.ApplyThrottled, Retry: a.Retry, Record: record, Done: func(int64, string) {
		if err := eng.SendRecorded(context.Background(), alerts.KindLoginReset); err != nil {
			a.Log.Warn("alerts: a recorded alert could not be sent", "err", err.Error())
		}
	}}
}
