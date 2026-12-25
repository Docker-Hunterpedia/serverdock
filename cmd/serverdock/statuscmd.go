package main

import (
	"context"
	"database/sql"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"os/user"
	"path/filepath"
	"strconv"
	"syscall"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/checks"
	"github.com/Docker-Hunterpedia/serverdock/internal/jobs"
	"github.com/Docker-Hunterpedia/serverdock/internal/shield"
	"github.com/Docker-Hunterpedia/serverdock/internal/store"
	"github.com/Docker-Hunterpedia/serverdock/internal/update"
)

// `serverdock status | start | stop | bench` (plan 0009 D14, D17). status and bench read
// the database read-only and never open the control socket; start and stop only ask
// systemd. None of them runs anything in the background.

// serviceEnv is the host as status, start, stop and bench see it. systemctl actions get
// 30 s; `systemctl show` gets 5 s inside the checks package (D7a).
func serviceEnv(data string) (checks.Env, func()) {
	env, closeDocker := systemEnv(checks.ModeDoctor, data, "", nil)
	env.Run = checks.ExecRunner{Timeout: 30 * time.Second}
	env.Status = statusDatabase
	env.Lifecycle = statusLifecycle
	env.Version = version
	if g, err := user.LookupGroup(serviceUser); err == nil {
		if id, err := strconv.ParseUint(g.Gid, 10, 32); err == nil {
			env.ServiceGID = uint32(id)
		}
	}
	return env, closeDocker
}

// signalContext is cancelled by Ctrl-C, SIGTERM or a dropped session (SIGHUP).
func signalContext() (context.Context, context.CancelFunc) {
	return signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM, syscall.SIGHUP)
}

// readOnlyOptions are the options for reading DATA's database as this user. As root the
// database is in a directory the service user writes: its files must be plain files owned
// by the owner of DATA (a link or a file of another user is refused).
func readOnlyOptions(dir string) store.ReadOnlyOptions {
	if os.Geteuid() != 0 {
		return store.ReadOnlyOptions{}
	}
	st, err := os.Lstat(dir)
	if err != nil {
		return store.ReadOnlyOptions{}
	}
	if sys, ok := st.Sys().(*syscall.Stat_t); ok {
		return store.ReadOnlyOptions{RequireOwner: true, OwnerUID: sys.Uid}
	}
	return store.ReadOnlyOptions{}
}

// statusDatabase looks at the database with store.OpenReadOnly: it never writes, takes
// no lock and creates no file. since (when not zero) asks for the number of jobs queued,
// started or finished at or after that time.
func statusDatabase(dir string, since time.Time) (checks.StatusDB, error) {
	ro, err := store.OpenReadOnly(dir, readOnlyOptions(dir))
	if err != nil {
		if store.IsRefusal(err) {
			return checks.StatusDB{Refused: err.Error()}, nil
		}
		if store.IsUnmergedWAL(err) {
			return checks.StatusDB{Unclean: true}, nil
		}
		return checks.StatusDB{}, err
	}
	defer ro.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	out := checks.StatusDB{Schema: ro.Schema}
	q := ro.DB
	one := func(query string, dst any, args ...any) error {
		if err := q.QueryRowContext(ctx, query, args...).Scan(dst); err != nil && !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		return nil
	}
	if err := one(`SELECT EXISTS (SELECT 1 FROM users WHERE scope = 'admin' AND password_hash IS NOT NULL AND totp_confirmed_at IS NOT NULL)`, &out.AdminSetUp); err != nil {
		return checks.StatusDB{}, err
	}
	var setupRow bool
	if err := one(`SELECT EXISTS (SELECT 1 FROM setup_state)`, &setupRow); err != nil {
		return checks.StatusDB{}, err
	}
	out.SetupPending = setupRow && !out.AdminSetUp
	if err := one(`SELECT COUNT(*) FROM jobs WHERE state = 'running'`, &out.Running); err != nil {
		return checks.StatusDB{}, err
	}
	// A queued job whose run_after is still ahead (the daily housekeeping, the next
	// scheduled backup) is waiting for its time, not work in hand: count it apart.
	nowTS := jobs.FormatTime(time.Now())
	if err := one(`SELECT COUNT(*) FROM jobs WHERE state = 'queued' AND run_after <= ?`, &out.Queued, nowTS); err != nil {
		return checks.StatusDB{}, err
	}
	if err := one(`SELECT COUNT(*) FROM jobs WHERE state = 'queued' AND run_after > ?`, &out.Scheduled, nowTS); err != nil {
		return checks.StatusDB{}, err
	}
	if err := one(`SELECT COUNT(*) FROM services`, &out.Services); err != nil {
		return checks.StatusDB{}, err
	}
	if err := one(`SELECT COUNT(*) FROM domains`, &out.Domains); err != nil {
		return checks.StatusDB{}, err
	}
	var panel sql.NullString
	if err := one(`SELECT name FROM domains WHERE kind = 'panel'`, &panel); err != nil {
		return checks.StatusDB{}, err
	}
	out.PanelDomain = panel.String
	rows, err := q.QueryContext(ctx, `SELECT id, kind, COALESCE(started_at, '') FROM jobs WHERE state = 'running' ORDER BY id LIMIT 20`)
	if err != nil {
		return checks.StatusDB{}, err
	}
	defer rows.Close()
	for rows.Next() {
		var j checks.JobInfo
		if err := rows.Scan(&j.ID, &j.Kind, &j.StartedAt); err != nil {
			return checks.StatusDB{}, err
		}
		out.RunningJobs = append(out.RunningJobs, j)
	}
	if err := rows.Err(); err != nil {
		return checks.StatusDB{}, err
	}
	out.Shield = statusShield(ctx, q)
	out.AutoUpdate = statusAutoUpdate(ctx, q)
	if !since.IsZero() {
		ts := jobs.FormatTime(since)
		if err := one(`SELECT COUNT(*) FROM jobs WHERE enqueued_at >= ? OR started_at >= ? OR finished_at >= ?`, &out.JobsSince, ts, ts, ts); err != nil {
			return checks.StatusDB{}, err
		}
	}
	return out, nil
}

// statusShield reads ShieldDock's three meta rows through the read-only database: no
// server, no lock and no write (plan 0018 N-3). A row that cannot be read leaves the
// allowlist "unreadable", as the server treats it.
func statusShield(ctx context.Context, q *sql.DB) checks.ShieldDB {
	get := func(key string) (val string, found bool, err error) {
		err = q.QueryRowContext(ctx, `SELECT value FROM meta WHERE key = ?`, key).Scan(&val)
		if errors.Is(err, sql.ErrNoRows) {
			return "", false, nil
		}
		return val, err == nil, err
	}
	access, haveAccess, aerr := get(shield.MetaPanelAccess)
	hooks, _, _ := get(shield.MetaHooksStrict)
	eps, _, _ := get(shield.MetaEpisodes)
	sum := shield.Summarize(access, haveAccess, aerr != nil, hooks, eps, time.Now())
	out := checks.ShieldDB{Allowlist: sum.Allowlist, Entries: sum.Entries, Pending: sum.Pending, HooksStrict: sum.HooksStrict, ResetCommand: shield.ResetCommand}
	if !sum.Deadline.IsZero() {
		out.Deadline = sum.Deadline.UTC().Format(time.RFC3339)
	}
	for _, e := range sum.Episodes {
		needs, handled := e.Urgency()
		out.Episodes = append(out.Episodes, checks.ShieldEpisode{Source: e.Source, Title: e.Title, OpenedAt: e.OpenedAt.UTC().Format(time.RFC3339), NeedsAction: needs, Handled: handled})
	}
	return out
}

// statusAutoUpdate lists the automatic update policies, read-only, at most 20. A
// database from before the feature has no table: nothing is reported (Known false).
func statusAutoUpdate(ctx context.Context, q *sql.DB) checks.AutoUpdateDB {
	var out checks.AutoUpdateDB
	if err := q.QueryRowContext(ctx, `SELECT COUNT(*) FROM auto_update_policies`).Scan(&out.Total); err != nil {
		return out
	}
	rows, err := q.QueryContext(ctx, `SELECT p.name || '/' || s.name, a.level,
		CASE WHEN a.enabled = 0 THEN 'off' WHEN a.last_outcome = 'running' THEN 'running' WHEN a.paused_at IS NOT NULL THEN 'paused' ELSE 'on' END,
		COALESCE(a.candidate_ref, ''), COALESCE(a.last_outcome, ''), COALESCE(a.last_at, 0)
		FROM auto_update_policies a JOIN services s ON s.id = a.service_id JOIN projects p ON p.id = s.project_id
		ORDER BY a.enabled DESC, p.name, s.name LIMIT ?`, checks.MaxStatusAutoUpdates)
	if err != nil {
		return out
	}
	defer rows.Close()
	for rows.Next() {
		var i checks.AutoUpdateInfo
		var at int64
		if err := rows.Scan(&i.Service, &i.Level, &i.State, &i.Candidate, &i.LastOutcome, &at); err != nil {
			return checks.AutoUpdateDB{}
		}
		if at > 0 {
			i.LastAt = time.Unix(at, 0).UTC().Format(time.RFC3339)
		}
		out.Policies = append(out.Policies, i)
	}
	out.Known = rows.Err() == nil
	return out
}

// statusLifecycle reads DATA/lifecycle.json without ever changing it (readLifecycle, the
// server's reader, renames a bad file; status must not).
func statusLifecycle(dir string) (checks.LifecycleState, error) {
	f, err := os.OpenFile(filepath.Join(dir, lifecycleFileName), os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if errors.Is(err, os.ErrNotExist) {
		return checks.LifecycleState{}, nil
	}
	if err != nil {
		return checks.LifecycleState{}, errors.New("it could not be opened")
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil || !st.Mode().IsRegular() {
		return checks.LifecycleState{}, errors.New("it is not a plain file")
	}
	b, err := io.ReadAll(io.LimitReader(f, lifecycleMaxBytes+1))
	if err != nil {
		return checks.LifecycleState{}, errors.New("it could not be read")
	}
	doc, skipped, err := parseLifecycle(b)
	if err != nil {
		return checks.LifecycleState{}, fmt.Errorf("it is not usable (%v); the server renames it at its next start", err)
	}
	out := checks.LifecycleState{Skipped: skipped, Dropped: doc.Dropped, Newer: doc.Format > lifecycleFormat}
	for _, e := range doc.Events {
		out.Events = append(out.Events, checks.PendingEvent{Kind: e.Kind, From: e.From, To: e.To, Time: e.Time})
	}
	return out, nil
}

// statusMain implements `serverdock status [--json] [--data DIR]`. Exit codes: 0 running,
// 3 not running, 4 unknown, 2 usage.
func statusMain(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("status", flag.ContinueOnError)
	fs.SetOutput(stderr)
	asJSON := fs.Bool("json", false, "print the report as JSON")
	data := fs.String("data", "/var/lib/serverdock", "data directory")
	if code, done := parseNoArgs(fs, "status", args, stderr); done {
		return code
	}
	env, closeDocker := serviceEnv(*data)
	defer closeDocker()
	code := printStatus(env, *asJSON, stdout, stderr)
	if !*asJSON {
		printUpdateState(*data, stdout)
	}
	return code
}

// printUpdateState adds the self-update's state to the text report (plan 0002 M7b):
// an update under way, or a stale update.json that no binary acts on.
func printUpdateState(data string, w io.Writer) {
	s, err := update.Read(data)
	switch {
	case err != nil:
		fmt.Fprintf(w, "Update: %s could not be read (%v); it is not known whether an update is under way.\n", update.Path(data), err)
	case s == nil:
	case s.Terminal():
		fmt.Fprintf(w, "Update: %s to %s ended %s; the server files it at its next start.\n", s.From, s.To, s.Phase)
	case s.To == version:
		fmt.Fprintf(w, "Update: %s to %s, phase %s, start %d of %d.\n", s.From, s.To, s.Phase, s.Attempts, update.MaxAttempts)
	default:
		fmt.Fprintf(w, "Update: stale update file (%s to %s, phase %s) addressed to another version than this one (%s); it is ignored. Look at %s.\n", s.From, s.To, s.Phase, version, update.Path(data))
	}
}

func printStatus(env checks.Env, asJSON bool, stdout, stderr io.Writer) int {
	ctx, stop := signalContext()
	defer stop()
	rep := checks.Status(ctx, env)
	if asJSON {
		if err := rep.WriteJSON(stdout); err != nil {
			fmt.Fprintln(stderr, "serverdock:", err)
			return 1
		}
	} else {
		rep.WriteText(stdout)
	}
	return rep.Exit
}

func parseNoArgs(fs *flag.FlagSet, name string, args []string, stderr io.Writer) (code int, done bool) {
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0, true
		}
		return 2, true
	}
	if fs.NArg() != 0 {
		fmt.Fprintf(stderr, "serverdock %s: unexpected arguments: %v\n", name, fs.Args())
		return 2, true
	}
	return 0, false
}

// startMain implements `serverdock start`. It prints that ServerDock is running only
// when systemd says the unit is active. Exit codes: 0 running, 1 not started, 4 unknown.
func startMain(args []string, stdout, stderr io.Writer) int {
	return serviceMain("start", args, stdout, stderr, checks.ServiceStart)
}

// stopMain implements `serverdock stop`. Exit codes: 0 stopped, 1 not stopped, 4 unknown.
func stopMain(args []string, stdout, stderr io.Writer) int {
	return serviceMain("stop", args, stdout, stderr, checks.ServiceStop)
}

func serviceMain(name string, args []string, stdout, stderr io.Writer, do func(context.Context, checks.Env, io.Writer) int) int {
	fs := flag.NewFlagSet(name, flag.ContinueOnError)
	fs.SetOutput(stderr)
	if code, done := parseNoArgs(fs, name, args, stderr); done {
		return code
	}
	// Before the check for root: "run it with sudo" would be the wrong advice in that shell.
	if name == "stop" && refusedInHostShell(stderr, ownProc, name) {
		return 1
	}
	if os.Geteuid() != 0 {
		fmt.Fprintf(stderr, "serverdock %s: this changes the system service, so it needs root. Run: sudo serverdock %s\n", name, name)
		return 1
	}
	env, closeDocker := serviceEnv("/var/lib/serverdock")
	defer closeDocker()
	ctx, stop := signalContext()
	defer stop()
	return do(ctx, env, stdout)
}

// benchMain implements `serverdock bench [--json] [--data DIR]`: 2 minutes of warm-up,
// then 5 minutes of samples. Exit codes: 0 a result (idle or not: the report says),
// 1 no result.
func benchMain(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("bench", flag.ContinueOnError)
	fs.SetOutput(stderr)
	asJSON := fs.Bool("json", false, "print the result as JSON")
	data := fs.String("data", "/var/lib/serverdock", "data directory")
	if code, done := parseNoArgs(fs, "bench", args, stderr); done {
		return code
	}
	env, closeDocker := serviceEnv(*data)
	defer closeDocker()
	ctx, stop := signalContext()
	defer stop()
	res := checks.Bench(ctx, env, checks.DefaultBench, stderr)
	if *asJSON {
		if err := res.WriteJSON(stdout); err != nil {
			fmt.Fprintln(stderr, "serverdock:", err)
			return 1
		}
	} else {
		res.WriteText(stdout)
	}
	if !res.Complete {
		return 1
	}
	return 0
}
