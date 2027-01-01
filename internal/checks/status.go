package checks

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"path"
	"strconv"
	"strings"
	"time"
)

// `serverdock status` (plan 0009 D14): what systemd says about the service, the
// installed program checked against its signed manifests (F3), a read-only look at the
// database and the lifecycle events that wait for a start. It changes nothing, never
// contacts the control socket and runs only what the Runner is given.

// StatusFormat is the "format" of `status --json`.
const StatusFormat = 1

// Exit codes of `status` (D14).
const (
	ExitRunning = 0
	ExitStopped = 3
	ExitUnknown = 4
)

// Time limits (D7a): `systemctl show` 5 s; any other systemctl action 30 s.
const (
	showTimeout   = 5 * time.Second
	actionTimeout = 30 * time.Second
)

// JobInfo is a job as `status` lists it.
type JobInfo struct {
	ID        int64  `json:"id"`
	Kind      string `json:"kind"`
	StartedAt string `json:"started_at,omitempty"`
}

// StatusDB is what a read-only look at the database found.
type StatusDB struct {
	Schema       string
	Refused      string // why a start would refuse this database ("" when it would not)
	Unclean      bool   // the last run did not close the database (an unmerged -wal, no server): nothing else was read
	AdminSetUp   bool
	SetupPending bool
	Running      int
	Queued       int       // queued and due now
	Scheduled    int       // queued for a later time (the daily housekeeping, the next backup)
	RunningJobs  []JobInfo // at most 20
	Services     int
	Domains      int
	PanelDomain  string
	JobsSince    int // jobs queued, started or finished at or after the `since` time asked for
	Shield       ShieldDB
	// AutoUpdate is the automatic update policies (plan 0021 D16); Known is false when
	// the database predates them (nothing is then printed).
	AutoUpdate AutoUpdateDB
}

// AutoUpdateDB is the auto-update policies as the read-only look found them.
type AutoUpdateDB struct {
	Known    bool
	Policies []AutoUpdateInfo // at most MaxStatusAutoUpdates, enabled ones first
	Total    int
}

// MaxStatusAutoUpdates caps the policies `status` lists.
const MaxStatusAutoUpdates = 20

// AutoUpdateInfo is one policy as `status` lists it.
type AutoUpdateInfo struct {
	Service     string `json:"service"`
	Level       string `json:"level"`
	State       string `json:"state" doc:"on, paused, running or off"`
	Candidate   string `json:"candidate,omitempty"`
	LastOutcome string `json:"last_outcome,omitempty"`
	LastAt      string `json:"last_at,omitempty"`
}

// ShieldDB is ShieldDock's stored state as the read-only look found it (plan 0018 N-3).
type ShieldDB struct {
	Allowlist    string // off, active, trial or unreadable
	Entries      int    // the active list
	Pending      int    // the list on trial
	Deadline     string // RFC 3339, while a list is on trial
	HooksStrict  bool
	Episodes     []ShieldEpisode
	ResetCommand string
}

// ShieldEpisode is an open ShieldDock alert as `status` lists it.
type ShieldEpisode struct {
	Source      string `json:"source"`
	Title       string `json:"title"`
	OpenedAt    string `json:"opened_at"`
	NeedsAction bool   `json:"needs_action"`
	Handled     bool   `json:"handled"`
}

// PendingEvent is an event in DATA/lifecycle.json that no start has recorded yet.
type PendingEvent struct {
	Kind string `json:"kind"`
	From string `json:"from"`
	To   string `json:"to"`
	Time string `json:"time"`
}

// LifecycleState is DATA/lifecycle.json as `status` sees it (read-only: a bad file is
// reported, never renamed).
type LifecycleState struct {
	Events  []PendingEvent
	Skipped int  // entries that did not validate
	Dropped int  // events the installer dropped to stay within its cap
	Newer   bool // a format above the one this program knows
}

func (e Env) now() time.Time {
	if e.Now != nil {
		return e.Now()
	}
	return time.Now()
}

func (e Env) sleep(ctx context.Context, d time.Duration) error {
	if e.Sleep != nil {
		return e.Sleep(ctx, d)
	}
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}

// showService runs `systemctl show serverdock` for some properties, within 5 s.
func showService(ctx context.Context, env Env, props ...string) (map[string]string, error) {
	if env.Run == nil {
		return nil, errors.New("no program runner")
	}
	ctx, cancel := context.WithTimeout(ctx, showTimeout)
	defer cancel()
	out, err := env.Run.Run(ctx, "systemctl", "show", "serverdock", "--property="+strings.Join(props, ","))
	if err != nil && len(out) == 0 {
		return nil, err
	}
	show := ParseShow(out)
	if len(show) == 0 {
		return nil, errors.New("systemctl show printed nothing")
	}
	return show, nil
}

var statusProps = []string{"LoadState", "ActiveState", "SubState", "Result", "ExecMainStatus", "MainPID", "NRestarts", "StatusText", "ActiveEnterTimestamp", "InvocationID"}

func atoi(s string) int {
	n, err := strconv.Atoi(strings.TrimSpace(s))
	if err != nil || n < 0 || n > 1<<30 {
		return 0
	}
	return n
}

// Service states, as `status` names them.
const (
	SvcRunning      = "running"
	SvcStarting     = "starting"
	SvcRestarting   = "restarting"
	SvcStopping     = "stopping"
	SvcStopped      = "stopped"
	SvcFailed       = "failed"
	SvcNotInstalled = "not-installed"
	SvcMasked       = "masked"      // LoadState=masked: systemd will not start it
	SvcBadSetting   = "bad-setting" // LoadState=bad-setting: a drop-in or the unit holds a setting systemd refuses
	SvcLoadError    = "load-error"  // LoadState=error: systemd could not load the unit
	SvcUnknown      = "unknown"
)

// ServiceView is the service as systemd reports it, in words.
type ServiceView struct {
	State          string `json:"state"`
	ActiveState    string `json:"active_state,omitempty"`
	SubState       string `json:"sub_state,omitempty"`
	Result         string `json:"result,omitempty"`
	ExecMainStatus int    `json:"exec_main_status"`
	MainPID        int    `json:"main_pid"`
	NRestarts      int    `json:"restarts"`
	InvocationID   string `json:"-"` // changes at every start; `start` tells its own outcome by it
	Job            string `json:"-"` // id of the job queued for the unit, if any
	Since          string `json:"since,omitempty"`
	StatusText     string `json:"status_text,omitempty"`
	Meaning        string `json:"meaning"`
	Fix            string `json:"fix,omitempty"`
}

// interpretService turns systemctl's properties into a state and what it means.
func interpretService(show map[string]string) ServiceView {
	v := ServiceView{
		ActiveState:    clean(show["ActiveState"], 20),
		SubState:       clean(show["SubState"], 20),
		Result:         clean(show["Result"], 30),
		ExecMainStatus: atoi(show["ExecMainStatus"]),
		MainPID:        atoi(show["MainPID"]),
		NRestarts:      atoi(show["NRestarts"]),
		StatusText:     clean(show["StatusText"], 120),
		InvocationID:   clean(show["InvocationID"], 64),
		Job:            clean(show["Job"], 20),
	}
	if v.ActiveState == "active" {
		v.Since = clean(show["ActiveEnterTimestamp"], 60)
	}
	const journal = "See why: sudo journalctl -u serverdock -n 50 --no-pager"
	switch {
	case show["LoadState"] == "not-found":
		v.State = SvcNotInstalled
		v.Meaning = "ServerDock is not installed as a service on this host: systemd has no serverdock.service."
	case show["LoadState"] == "masked":
		v.State = SvcMasked
		v.Meaning = "The serverdock service is masked, so systemd will not start it."
		v.Fix = "Unmask it: sudo systemctl unmask serverdock. Then: sudo serverdock start"
	case show["LoadState"] == "bad-setting":
		v.State = SvcBadSetting
		v.Meaning = "systemd refuses a setting in the serverdock service or in one of its drop-in files, so it cannot start it."
		v.Fix = "Check the settings, drop-ins included: systemctl cat serverdock. " + journal
	case show["LoadState"] == "error":
		v.State = SvcLoadError
		v.Meaning = "systemd could not load the serverdock service, so it cannot start it."
		v.Fix = "Check the unit and its drop-ins: systemctl cat serverdock. " + journal
	case v.ActiveState == "active" || v.ActiveState == "reloading":
		v.State = SvcRunning
		v.Meaning = "ServerDock is running (" + v.SubState + ")."
	case v.ActiveState == "activating" && strings.HasPrefix(v.SubState, "auto-restart"):
		// systemd shows Result=timeout only while it waits to restart after a start timeout
		// (spike 04b): once the next start begins, Result reads "success" again.
		if v.Result == "timeout" {
			v.State = SvcStarting
			again := ""
			if v.NRestarts > 0 {
				again = fmt.Sprintf(" (restart number %d)", v.NRestarts)
			}
			v.Meaning = "The start timed out and systemd keeps retrying" + again + ". ServerDock never reports that it is ready, and systemd does not give up on this kind of failure by itself, so it stays in this loop until you stop it."
			v.Fix = journal + ". To stop the retries: sudo serverdock stop"
		} else {
			v.State = SvcRestarting
			v.Meaning = fmt.Sprintf("ServerDock ended (result: %s) and systemd is starting it again (restart number %d).", orWord(v.Result), v.NRestarts)
			v.Fix = journal
		}
	case v.ActiveState == "activating" && v.NRestarts > 0:
		// The result of the earlier run is gone by now, so nothing here can say why it ended.
		v.State = SvcRestarting
		v.Meaning = fmt.Sprintf("ServerDock is starting again after %d restarts; if this keeps going, the start is hanging or crashing.", v.NRestarts)
		v.Fix = journal + ". To stop the retries: sudo serverdock stop"
	case v.ActiveState == "activating":
		v.State = SvcStarting
		v.Meaning = "ServerDock is starting and has not said that it is ready yet. Do not treat it as running."
	case v.ActiveState == "deactivating":
		v.State = SvcStopping
		v.Meaning = "ServerDock is stopping."
	case v.ActiveState == "failed" && v.Result == "start-limit-hit":
		v.State = SvcFailed
		v.Meaning = "systemd gave up: ServerDock was started too many times in a short while and failed each time, so systemd will not start it again by itself."
		v.Fix = journal + ". When the cause is fixed: sudo systemctl reset-failed serverdock, then sudo serverdock start"
	case v.ActiveState == "failed" && v.ExecMainStatus == 78:
		v.State = SvcFailed
		v.Meaning = "ServerDock refused to start (exit status 78) and systemd will not retry, because a retry would refuse again."
		v.Fix = journal + ". Fix the cause it names, then: sudo serverdock start"
	case v.ActiveState == "failed" && v.NRestarts > 0:
		// As many fast failures as the start limit allows end as failed with the last result (exit-code), not start-limit-hit (spike 04).
		v.State = SvcFailed
		v.Meaning = fmt.Sprintf("systemd gave up restarting it: ServerDock failed again after %d automatic restarts (result: %s, exit status %d), and systemd will not start it again by itself.", v.NRestarts, orWord(v.Result), v.ExecMainStatus)
		v.Fix = journal + ". When the cause is fixed: sudo systemctl reset-failed serverdock, then sudo serverdock start"
	case v.ActiveState == "failed":
		v.State = SvcFailed
		v.Meaning = fmt.Sprintf("ServerDock failed (result: %s, exit status %d).", orWord(v.Result), v.ExecMainStatus)
		v.Fix = journal + ". Then: sudo serverdock start (if systemd refuses, run sudo systemctl reset-failed serverdock first)"
	case v.ActiveState == "inactive":
		v.State = SvcStopped
		v.Meaning = "ServerDock is stopped. Your apps' containers keep running, but nothing serves them until ServerDock starts."
		v.Fix = "Start it: sudo serverdock start"
	default:
		v.State = SvcUnknown
		v.Meaning = "systemd did not say what state ServerDock is in."
	}
	return v
}

func orWord(s string) string {
	if s == "" {
		return "not reported"
	}
	return s
}

func exitFor(state string) int {
	switch state {
	case SvcRunning:
		return ExitRunning
	case SvcStarting, SvcRestarting, SvcStopping, SvcStopped, SvcFailed:
		return ExitStopped
	}
	return ExitUnknown
}

// ProgramView is the installed program.
type ProgramView struct {
	Version       string `json:"version,omitempty"`      // from the signed manifest the program matches; "" when none does
	Binary        State  `json:"binary"`                 // ok, refuse, unknown, skipped
	BinaryDetail  string `json:"binary_detail"`          // what the hash check found
	RunningIs     string `json:"running_is_installed"`   // yes, no, unknown, not-running
	RunningDetail string `json:"running_detail"`         //
	ThisProgram   string `json:"this_program,omitempty"` // the version of the program that printed this
}

// DatabaseView is the read-only look at the database.
type DatabaseView struct {
	State        State  `json:"state"` // ok, refuse, unknown, skipped
	Detail       string `json:"detail"`
	Schema       string `json:"schema,omitempty"`
	AdminSetUp   bool   `json:"admin_set_up"`
	SetupPending bool   `json:"setup_pending"`
	Services     int    `json:"services"`
	Domains      int    `json:"domains"`
	PanelDomain  string `json:"panel_domain,omitempty"`
}

// JobsView lists the jobs that are running or queued.
type JobsView struct {
	Known   bool `json:"known"` // false when the database could not be read
	Running int  `json:"running"`
	Queued  int  `json:"queued"`
	// Scheduled is the queued jobs waiting for a later time; they are not work in hand.
	Scheduled int       `json:"scheduled"`
	Stale     bool      `json:"stale"` // running jobs while the service is not running: left over from before it stopped
	List      []JobInfo `json:"list"`
	Meaning   string    `json:"meaning"`
}

// StatusReport is `serverdock status --json`.
type StatusReport struct {
	Format  int            `json:"format"`
	Exit    int            `json:"exit"`
	Service ServiceView    `json:"service"`
	Program ProgramView    `json:"program"`
	DB      DatabaseView   `json:"database"`
	Jobs    JobsView       `json:"jobs"`
	Events  []PendingEvent `json:"pending_events"`
	Shield  ShieldView     `json:"shield"`
	// AutoUpdate lists the services with an automatic update policy (omitted when the
	// database has none or predates them).
	AutoUpdate     []AutoUpdateInfo `json:"auto_update,omitempty"`
	AutoUpdateMore int              `json:"auto_update_more,omitempty"`
	Host           HostView         `json:"host"`
	Notes          []string         `json:"notes"`
}

// HostView is the host part of the report: whether a restart is needed (plan 0023 D5).
type HostView struct {
	Restart  string   `json:"restart" doc:"needed, not_needed (Ubuntu), kernel_current (Debian: only the kernel is known) or not_checked"`
	Packages []string `json:"packages" doc:"the packages that asked for a restart, at most 5"`
	More     int      `json:"more" doc:"packages beyond the ones listed"`
	Kernel   string   `json:"newer_kernel,omitempty" doc:"an installed kernel newer than the running one"`
	Reason   string   `json:"reason,omitempty" doc:"why the restart was not checked"`
	// Updates is server (Linux) updates from the panel (plan 0030 D11): counts and states, no package name and no output.
	Updates HostUpdatesView `json:"updates"`
}

// HostUpdatesView is the state of server updates from the panel.
type HostUpdatesView struct {
	Panel       string              `json:"panel" doc:"on, off, not_set_up or unavailable"`
	Readable    bool                `json:"readable" doc:"root's status file could be read by this user"`
	LastCheckAt string              `json:"last_check_at,omitempty" doc:"RFC 3339"`
	Pending     int                 `json:"pending"`
	Security    int                 `json:"security"`
	Run         *HostUpdatesRunView `json:"run,omitempty"`
	Dpkg        bool                `json:"dpkg_interrupted"`
}

// HostUpdatesRunView is the latest run: fixed words only.
type HostUpdatesRunView struct {
	Kind        string `json:"kind"`
	State       string `json:"state"`
	Reason      string `json:"reason,omitempty"`
	Interrupted bool   `json:"interrupted"`
}

func hostUpdatesView(env Env) HostUpdatesView {
	fsys := env.fs()
	v := HostUpdatesView{Panel: HostUpdatesAvailability(fsys)}
	if v.Panel != HostUpdatesOn || env.ServiceGID == 0 {
		return v
	}
	names, err := fsys.ReadDir(DpkgUpdatesDir)
	v.Dpkg = err == nil && len(names) > 0
	h, err := ReadHostUpdates(fsys, HostUpdatesDir, env.ServiceGID)
	if errors.Is(err, ErrNoHostUpdates) {
		v.Readable = true
		return v
	}
	if err != nil {
		return v
	}
	v.Readable = true
	if c := h.LastCheck; c != nil {
		v.LastCheckAt, v.Pending, v.Security = c.At.UTC().Format(time.RFC3339), c.Pending, c.Security
	}
	if r := h.Run; r != nil {
		rv := &HostUpdatesRunView{Kind: r.Kind, State: r.State, Reason: r.Reason}
		if b, err := fsys.ReadFile("/proc/sys/kernel/random/boot_id", 64); err == nil {
			rv.Interrupted = !r.Terminal() && strings.TrimSpace(string(b)) != r.BootID
		}
		v.Run = rv
	}
	return v
}

func hostUpdatesText(u HostUpdatesView) string {
	var b strings.Builder
	b.WriteString("Server updates from the panel: ")
	switch u.Panel {
	case HostUpdatesOn:
		b.WriteString("on")
	case HostUpdatesOff:
		b.WriteString("off (turn on: sudo serverdock host-updates enable)")
	case HostUpdatesNotSetUp:
		b.WriteString("not set up (run: sudo serverdock upgrade)")
	default:
		b.WriteString("not available on this system")
	}
	if u.Panel != HostUpdatesOn {
		return b.String()
	}
	if !u.Readable {
		b.WriteString("; the last result is not readable by this user (try sudo)")
		return b.String()
	}
	if u.LastCheckAt != "" {
		if t, err := time.Parse(time.RFC3339, u.LastCheckAt); err == nil {
			fmt.Fprintf(&b, "; last check %s: %d pending, %d security", t.UTC().Format("2006-01-02 15:04 UTC"), u.Pending, u.Security)
		}
	}
	if r := u.Run; r != nil && r.Interrupted {
		fmt.Fprintf(&b, "; the last %s was interrupted: the server stopped during the run", r.Kind)
		if u.Dpkg {
			b.WriteString(". Run `sudo dpkg --configure -a`")
		}
	} else if r != nil && r.State == RunFailed {
		fmt.Fprintf(&b, "; the last %s failed", r.Kind)
		if u.Dpkg {
			b.WriteString(". Run `sudo dpkg --configure -a`")
		}
	}
	return b.String()
}

const maxStatusPackages = 5

func hostView(env Env) HostView {
	r := RebootRequiredAt(env.fs(), RunningInContainer(env.fs()), env.now())
	v := HostView{Packages: []string{}, Updates: hostUpdatesView(env)}
	switch r.State {
	case TriOn:
		v.Restart = "needed"
		for i, p := range r.Packages {
			if i == maxStatusPackages {
				break
			}
			v.Packages = append(v.Packages, terminalSafe(p, 100))
		}
		v.More = len(r.Packages) - len(v.Packages) + r.More
		if r.Newer != "" {
			v.Kernel = terminalSafe(r.Newer, 100)
		}
	case TriOff:
		// Debian does not flag every update (libc, for example): only the kernel was checked there.
		v.Restart = "kernel_current"
		if r.Ubuntu {
			v.Restart = "not_needed"
		}
	default:
		v.Restart, v.Reason = "not_checked", terminalSafe(r.Reason, 200)
	}
	return v
}

// maxStatusEpisodes caps the open alerts `status` lists.
const maxStatusEpisodes = 10

// ShieldView is ShieldDock's part of the report: the panel allowlist, "webhooks must also
// pass the allowlist", the open alerts and the command that clears the list.
type ShieldView struct {
	Known        bool            `json:"known"` // false when the database could not be read
	Allowlist    string          `json:"allowlist,omitempty" doc:"off, active, trial or unreadable"`
	Entries      int             `json:"entries"`
	Pending      int             `json:"pending_entries"`
	Deadline     string          `json:"deadline,omitempty"`
	HooksStrict  bool            `json:"hooks_strict"`
	Alerts       []ShieldEpisode `json:"alerts"`
	ResetCommand string          `json:"reset_command,omitempty"`
	Meaning      string          `json:"meaning"`
}

// terminalSafe replaces the characters that could move a terminal's cursor or change its
// title (C0, C1, ESC and DEL become "?") and then cleans the text.
func terminalSafe(s string, max int) string {
	return clean(strings.Map(func(r rune) rune {
		if r < 0x20 || r == 0x7f || (r >= 0x80 && r <= 0x9f) {
			return '?'
		}
		return r
	}, s), max)
}

func shieldView(db StatusDB, known bool, unclean bool) ShieldView {
	v := ShieldView{Alerts: []ShieldEpisode{}}
	switch {
	case unclean:
		v.Meaning = "Not known: " + uncleanText
		return v
	case !known:
		v.Meaning = "Not known: the database could not be read."
		return v
	}
	s := db.Shield
	v.Known, v.Allowlist, v.Entries, v.Pending, v.Deadline, v.HooksStrict = true, terminalSafe(s.Allowlist, 12), s.Entries, s.Pending, terminalSafe(s.Deadline, 40), s.HooksStrict
	for i, e := range s.Episodes {
		if i >= maxStatusEpisodes {
			break
		}
		v.Alerts = append(v.Alerts, ShieldEpisode{Source: terminalSafe(e.Source, 40), Title: terminalSafe(e.Title, 160), OpenedAt: terminalSafe(e.OpenedAt, 40), NeedsAction: e.NeedsAction, Handled: e.Handled})
	}
	switch s.Allowlist {
	case "active":
		v.Meaning = fmt.Sprintf("Panel allowlist on: %d entries.", s.Entries)
	case "trial":
		v.Meaning = fmt.Sprintf("Panel allowlist on trial until %s: a new list of %d entries applies now and reverts unless it is kept.", v.Deadline, s.Pending)
	case "unreadable":
		v.Meaning = "Panel allowlist unreadable: only an SSH tunnel reaches the panel."
	default:
		v.Meaning = "Panel allowlist off: every address can reach the sign-in page."
	}
	if s.Allowlist != "off" {
		v.ResetCommand = terminalSafe(s.ResetCommand, 120)
	}
	return v
}

// Status builds the report. It never changes anything.
func Status(ctx context.Context, env Env) *StatusReport {
	rep := &StatusReport{Format: StatusFormat, Events: []PendingEvent{}, Notes: []string{}}
	rep.Program.ThisProgram = clean(env.Version, 40)
	show, err := showService(ctx, env, statusProps...)
	if err != nil {
		rep.Service = ServiceView{State: SvcUnknown, Meaning: "Could not ask systemd about the service (systemctl show failed), so its state is not known."}
	} else {
		rep.Service = interpretService(show)
	}
	rep.Exit = exitFor(rep.Service.State)
	r := &runner{ctx: ctx, env: env}
	data := r.dataDir()

	// The installed program against its signed manifests (F3).
	if rep.Service.State != SvcNotInstalled {
		bh := r.checkBinaryHash()[0]
		rep.Program.Binary, rep.Program.BinaryDetail, rep.Program.Version = bh.State, bh.Detail, r.installedVersion
		if bh.State == Refuse && bh.Fix != "" {
			rep.Program.BinaryDetail += " " + bh.Fix
		}
	} else {
		rep.Program.Binary, rep.Program.BinaryDetail = Skipped, "Not looked at: ServerDock is not installed as a service here."
	}
	rep.Program.RunningIs, rep.Program.RunningDetail = r.runningProgram(rep.Service)

	// The database, read-only.
	rep.DB = DatabaseView{State: Unknown, Detail: "The database was not opened."}
	var db StatusDB
	dbOK := false
	switch _, serr := env.fs().Lstat(path.Join(data, "serverdock.db")); {
	case serr != nil && isNotExist(serr):
		rep.DB.State, rep.DB.Detail = Skipped, "There is no database in "+clean(data, 120)+" yet."
	case serr != nil:
		rep.DB.Detail = "Could not look for the database."
	case env.Status == nil:
	default:
		var derr error
		if db, derr = env.Status(data, time.Time{}); derr != nil {
			rep.DB.Detail = "The database could not be read without writing to it: " + clean(derr.Error(), 160)
		} else if db.Unclean {
			rep.DB.Detail = "The database was not read: " + uncleanText
		} else if db.Refused != "" {
			rep.DB.State = Refuse
			rep.DB.Detail = "A start would refuse this database: " + clean(db.Refused, 160)
		} else {
			dbOK = true
			rep.DB = DatabaseView{State: Ok, Schema: clean(db.Schema, 40), AdminSetUp: db.AdminSetUp, SetupPending: db.SetupPending,
				Services: db.Services, Domains: db.Domains, PanelDomain: clean(db.PanelDomain, 120),
				Detail: "Database schema " + clean(db.Schema, 40) + " (read-only look)."}
		}
	}

	rep.Shield = shieldView(db, dbOK, db.Unclean)
	if dbOK && db.AutoUpdate.Known {
		for i, p := range db.AutoUpdate.Policies {
			if i >= MaxStatusAutoUpdates {
				break
			}
			rep.AutoUpdate = append(rep.AutoUpdate, AutoUpdateInfo{Service: terminalSafe(p.Service, 120), Level: terminalSafe(p.Level, 12), State: terminalSafe(p.State, 12),
				Candidate: terminalSafe(p.Candidate, 80), LastOutcome: terminalSafe(p.LastOutcome, 20), LastAt: terminalSafe(p.LastAt, 40)})
		}
		if db.AutoUpdate.Total > len(rep.AutoUpdate) {
			rep.AutoUpdateMore = db.AutoUpdate.Total - len(rep.AutoUpdate)
		}
	}
	rep.Host = hostView(env)
	rep.Jobs = JobsView{List: []JobInfo{}}
	if db.Unclean {
		rep.Jobs.Meaning = "Not known: " + uncleanText
	} else if dbOK {
		rep.Jobs.Known, rep.Jobs.Running, rep.Jobs.Queued, rep.Jobs.Scheduled = true, db.Running, db.Queued, db.Scheduled
		for _, j := range db.RunningJobs {
			rep.Jobs.List = append(rep.Jobs.List, JobInfo{ID: j.ID, Kind: clean(j.Kind, 30), StartedAt: clean(j.StartedAt, 40)})
		}
		switch {
		case db.Running > 0 && jobsAreStale(rep.Service):
			// ResolveInterrupted settles these at the next start (plan 0004); until then
			// the database still says "running".
			rep.Jobs.Stale = true
			rep.Jobs.Meaning = fmt.Sprintf("%d job(s) are still marked running in the database, but ServerDock is not running. They were cut off by a crash or a stop; the next start marks them as interrupted. Nothing is running them now.", db.Running)
		case db.Running > 0 && rep.Service.State != SvcRunning:
			why := "the state of ServerDock is not known"
			switch rep.Service.State {
			case SvcStopping:
				why = "ServerDock is stopping"
			case SvcStarting, SvcRestarting:
				why = "ServerDock is starting"
			}
			rep.Jobs.Meaning = fmt.Sprintf("%d job(s) are marked running in the database, and %s, so it is not known whether they are still running (%d queued).", db.Running, why, db.Queued)
		case db.Running > 0 || db.Queued > 0:
			rep.Jobs.Meaning = fmt.Sprintf("%d running, %d queued.", db.Running, db.Queued)
		default:
			rep.Jobs.Meaning = "No job is running or queued."
		}
		if db.Scheduled > 0 {
			rep.Jobs.Meaning += fmt.Sprintf(" %d scheduled for later.", db.Scheduled)
		}
	} else {
		rep.Jobs.Meaning = "Not known: the database could not be read."
	}

	// Lifecycle events that no start has recorded yet.
	if env.Lifecycle != nil {
		ls, lerr := env.Lifecycle(data)
		switch {
		case lerr != nil:
			rep.Notes = append(rep.Notes, "lifecycle.json could not be read: "+clean(lerr.Error(), 120)+". It was not changed.")
		default:
			for _, e := range ls.Events {
				rep.Events = append(rep.Events, PendingEvent{Kind: clean(e.Kind, 20), From: clean(e.From, 64), To: clean(e.To, 64), Time: clean(e.Time, 40)})
			}
			if ls.Skipped > 0 {
				rep.Notes = append(rep.Notes, fmt.Sprintf("lifecycle.json holds %d entries that were not understood and are ignored.", ls.Skipped))
			}
			if ls.Newer {
				rep.Notes = append(rep.Notes, "lifecycle.json has a newer format than this program knows; it was read as far as understood and is never rewritten.")
			}
		}
	}
	return rep
}

const uncleanText = "the last run did not close the database (crash or kill); jobs it was running will be marked interrupted at the next start. The database cannot be read without writing to it until then."

// jobsAreStale says whether a job that the database still shows as running cannot be
// running: no process of the service exists. That holds when the service is stopped,
// failed or not installed, and while systemd waits to restart it (activating, auto-restart).
// A normal start (activating, start) is not stale: the new server settles interrupted jobs
// and then runs the Booter before it says READY, so until then it is not known whether a
// job is still running. The same goes for stopping and for a state that is not known.
func jobsAreStale(s ServiceView) bool {
	switch s.State {
	case SvcStopped, SvcFailed, SvcNotInstalled:
		return true
	case SvcStarting, SvcRestarting:
		return s.ActiveState == "activating" && strings.HasPrefix(s.SubState, "auto-restart")
	}
	return false
}

// runningProgram says whether the main process runs the installed program: its
// /proc/<pid>/exe must be DATA/bin/serverdock and not a deleted file. After an upgrade
// replaced the file, the old process still shows "(deleted)".
func (r *runner) runningProgram(s ServiceView) (state, detail string) {
	if s.State == SvcNotInstalled {
		return "not-running", "ServerDock is not installed as a service here."
	}
	if s.State != SvcRunning || s.MainPID <= 0 {
		return "not-running", "The service has no running main process to compare."
	}
	fsys := r.env.fs()
	target, err := fsys.Readlink(fmt.Sprintf("/proc/%d/exe", s.MainPID))
	if err != nil {
		return "unknown", "Could not read which program process " + strconv.Itoa(s.MainPID) + " runs (this needs root)."
	}
	want := path.Join(r.dataDir(), "bin", "serverdock")
	if base, deleted := strings.CutSuffix(target, " (deleted)"); deleted {
		return "no", "The running program is not the installed one: its file (" + clean(base, 120) + ") was replaced or removed after the service started. Stop and start the service to run the installed one: sudo serverdock stop, then sudo serverdock start."
	}
	if target == want {
		return "yes", "The running process is the installed program."
	}
	if real, eerr := fsys.EvalSymlinks(want); eerr == nil && real == target {
		return "yes", "The running process is the installed program."
	}
	return "no", "The running program is not the installed one: process " + strconv.Itoa(s.MainPID) + " runs " + clean(target, 120) + ", not " + want + ". Stop and start the service: sudo serverdock stop, then sudo serverdock start."
}

// WriteJSON writes the report as one indented JSON document.
func (s *StatusReport) WriteJSON(w io.Writer) error {
	enc := json.NewEncoder(w)
	enc.SetIndent("", "  ")
	return enc.Encode(s)
}

// WriteText writes the report as plain text: no colour, no cursor movement.
func (s *StatusReport) WriteText(w io.Writer) {
	fmt.Fprintln(w, "ServerDock status")
	fmt.Fprintln(w)
	svc := s.Service
	line := svc.State
	if svc.ActiveState != "" {
		line += " (" + svc.ActiveState
		if svc.SubState != "" {
			line += ", " + svc.SubState
		}
		line += ")"
	}
	fmt.Fprintf(w, "Service:   %s\n", line)
	fmt.Fprintf(w, "           %s\n", svc.Meaning)
	if svc.MainPID > 0 {
		fmt.Fprintf(w, "           Main process %d.", svc.MainPID)
		if svc.Since != "" {
			fmt.Fprintf(w, " Running since %s.", svc.Since)
		}
		fmt.Fprintln(w)
	}
	if svc.StatusText != "" {
		fmt.Fprintf(w, "           Its own status line: %s\n", svc.StatusText)
	}
	if svc.Fix != "" {
		fmt.Fprintf(w, "           What to do: %s\n", svc.Fix)
	}

	p := s.Program
	ver := "not known"
	if p.Version != "" {
		ver = p.Version
	}
	fmt.Fprintf(w, "Program:   installed version %s\n", ver)
	fmt.Fprintf(w, "           Check of DATA/bin/serverdock against the signed manifests: %s. %s\n", binaryWord(p.Binary), p.BinaryDetail)
	fmt.Fprintf(w, "           %s\n", p.RunningDetail)

	d := s.DB
	fmt.Fprintf(w, "Database:  %s\n", d.Detail)
	if d.State == Ok {
		admin := "no administrator is set up yet"
		if d.AdminSetUp {
			admin = "an administrator is set up"
		}
		fmt.Fprintf(w, "           %s; %d services, %d domains.\n", admin, d.Services, d.Domains)
		if d.SetupPending {
			fmt.Fprintln(w, "           Setup is pending: the first sign-in has not been completed.")
		}
		if d.PanelDomain != "" {
			fmt.Fprintf(w, "           Panel domain: %s\n", d.PanelDomain)
		}
	}

	fmt.Fprintf(w, "Jobs:      %s\n", s.Jobs.Meaning)
	for _, j := range s.Jobs.List {
		fmt.Fprintf(w, "           job %d (%s), started %s\n", j.ID, j.Kind, orWord(j.StartedAt))
	}

	if len(s.AutoUpdate) > 0 {
		fmt.Fprintf(w, "Auto-update: %d service(s) with a policy\n", len(s.AutoUpdate)+s.AutoUpdateMore)
		for _, p := range s.AutoUpdate {
			line := fmt.Sprintf("           %s: %s (%s)", p.Service, p.State, p.Level)
			if p.Candidate != "" {
				line += ", next " + p.Candidate
			}
			if p.LastOutcome != "" {
				line += ", last " + p.LastOutcome
			}
			fmt.Fprintln(w, line)
		}
		if s.AutoUpdateMore > 0 {
			fmt.Fprintf(w, "           and %d more\n", s.AutoUpdateMore)
		}
	}

	sh := s.Shield
	fmt.Fprintf(w, "ShieldDock: %s\n", sh.Meaning)
	if sh.Known {
		hooks := "a signed webhook delivery passes on its signature"
		if sh.HooksStrict {
			hooks = "webhook deliveries must also come from an allowed address"
		}
		fmt.Fprintf(w, "           Webhooks: %s.\n", hooks)
		if len(sh.Alerts) == 0 {
			fmt.Fprintln(w, "           Alerts: none open.")
		}
		for _, a := range sh.Alerts {
			word := "needs action"
			switch {
			case a.Handled:
				word = "handled"
			case !a.NeedsAction:
				word = "quiet"
			}
			fmt.Fprintf(w, "           Alert (%s, %s): %s\n", word, a.Source, a.Title)
		}
		if sh.ResetCommand != "" {
			fmt.Fprintf(w, "           To clear the list from this server: %s\n", sh.ResetCommand)
		}
	}

	h := s.Host
	switch h.Restart {
	case "needed":
		by := "updates that need it"
		if len(h.Packages) > 0 {
			by = strings.Join(h.Packages, ", ")
			if h.More > 0 {
				by += fmt.Sprintf(" and %d more", h.More)
			}
		} else if h.Kernel != "" {
			by = "the newer kernel " + h.Kernel
		}
		fmt.Fprintf(w, "Host:      restart needed (requested by %s). See docs/guides/safe-server-updates.md\n", by)
	case "not_needed":
		fmt.Fprintln(w, "Host:      no restart needed")
	case "kernel_current":
		fmt.Fprintln(w, "Host:      no kernel restart needed (Debian does not flag other updates)")
	default:
		fmt.Fprintf(w, "Host:      restart not checked on this system (%s)\n", strings.TrimPrefix(h.Reason, "Not checked on this system: "))
	}
	fmt.Fprintf(w, "           %s\n", hostUpdatesText(h.Updates))

	if len(s.Events) == 0 {
		fmt.Fprintln(w, "Events:    none waiting to be recorded.")
	} else {
		fmt.Fprintln(w, "Events:    waiting to be recorded when the version they name starts:")
		for _, e := range s.Events {
			fmt.Fprintf(w, "           %s from %s to %s (%s)\n", e.Kind, e.From, e.To, e.Time)
		}
	}
	for _, n := range s.Notes {
		fmt.Fprintf(w, "Note:      %s\n", n)
	}
	switch s.Exit {
	case ExitRunning:
	case ExitStopped:
		fmt.Fprintf(w, "\nExit status %d: ServerDock is not running.\n", s.Exit)
	default:
		fmt.Fprintf(w, "\nExit status %d: the state could not be determined.\n", s.Exit)
	}
}

func binaryWord(s State) string {
	switch s {
	case Ok:
		return "matches"
	case Refuse:
		return "PROBLEM"
	case Skipped:
		return "not checked"
	}
	return "unknown"
}
