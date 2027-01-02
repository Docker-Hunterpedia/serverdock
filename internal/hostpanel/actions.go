package hostpanel

import (
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/actions"
	"github.com/Docker-Hunterpedia/serverdock/internal/checks"
	. "github.com/Docker-Hunterpedia/serverdock/internal/hostjob"
)

// The actions of the server's pages (plan 0049 D4 to D7 and D11). All are for a signed-in
// administrator only. A change is audited before it runs and queues one host_job; a read
// asks the read helper and runs in the request. An action asks for a code or does not for
// all its inputs, so a job that does both (D4) is two actions.

// readLimit bounds one read in the request (D3); followAge is how long a follow of the logs
// may pause before they have to be opened, and audited, again.
const (
	readLimit = 10 * time.Second
	followAge = 10 * time.Minute
)

// ask sends one read to the read helper and returns its data.
func (d *Deps) ask(ctx context.Context, read string, values map[string]string, into any) error {
	socket := d.ReadSocket
	if socket == "" {
		socket = checks.HostReadSocket
	}
	return d.askAt(ctx, socket, read, values, into)
}

// askRoot is ask for what only root can read: it is asked of the job socket.
func (d *Deps) askRoot(ctx context.Context, read string, into any) error {
	return d.askAt(ctx, d.socket(), read, nil, into)
}

func (d *Deps) askAt(ctx context.Context, socket, read string, values map[string]string, into any) error {
	switch checks.HostJobsAvailability(d.FS) {
	case checks.HostJobsOn:
	case checks.HostJobsOff:
		return actions.Conflict("%s", TextConsoleOff)
	default:
		return actions.Conflict("%s", TextNotOn)
	}
	b := make([]byte, 16)
	if _, err := rand.Read(b); err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(ctx, readLimit)
	defer cancel()
	res, err := Call(ctx, socket, Request{ID: hex.EncodeToString(b), Job: read, Values: Values(values)}, nil)
	switch {
	case errors.Is(err, ErrNotReached):
		return actions.Unavailable(TextReadFailed)
	case err != nil:
		return actions.RateLimited(TextReadBusy)
	case res.State != StateSucceeded:
		return actions.Conflict("%s", reasonText(read, res.Reason))
	}
	if json.Unmarshal(res.Data, into) != nil {
		return actions.Unavailable(TextReadFailed)
	}
	return nil
}

// ---- the logs ----

// LogsIn opens a source of the logs.
type LogsIn struct {
	Source string `json:"source" doc:"serverdock, docker, signins, kernel or service"`
	Unit   string `json:"unit,omitempty" doc:"the service, when the source is service"`
	Range  string `json:"range,omitempty" doc:"15m, 1h, 24h (the default), 7d, 30d or all"`
	Level  string `json:"level,omitempty" doc:"all (the default), warning or error"`
	// Search is never in the activity log (D11).
	Search string `json:"search,omitempty" sd:"secret" doc:"a plain text to look for, not a pattern; at most 200 bytes"`
}

func (in LogsIn) values() map[string]string {
	v := map[string]string{"source": in.Source, "range": in.Range, "level": in.Level}
	if in.Range == "" {
		v["range"] = "24h"
	}
	if in.Level == "" {
		v["level"] = "all"
	}
	if in.Unit != "" {
		v["unit"] = in.Unit
	}
	if in.Search != "" {
		v["wide"] = Yes
	}
	return v
}

func validRead(read string, v map[string]string) bool {
	_, _, err := CheckRead(Request{Job: read, Values: Values(v)})
	return err == nil
}

// Validate implements actions.Validator.
func (in LogsIn) Validate() error {
	if !validRead(ReadJournal, in.values()) || !ValidSearch(in.Search) {
		return errors.New("not a source, range, level or search of the logs")
	}
	return nil
}

func (in LogsIn) target() string {
	if in.Unit != "" {
		return in.Unit
	}
	return in.Source
}

// FollowIn asks for what came after the lines that were given.
type FollowIn struct {
	Token  string `json:"token" sd:"secret" doc:"the token of the last answer"`
	Level  string `json:"level,omitempty" doc:"all (the default), warning or error"`
	Search string `json:"search,omitempty" sd:"secret"`
}

// Validate implements actions.Validator.
func (in FollowIn) Validate() error {
	if len(in.Token) > 2048 || !ValidSearch(in.Search) || in.Level != "" && !validRead(ReadJournal, LogsIn{Source: SourceKernel, Level: in.Level}.values()) {
		return errors.New("not a follow of the logs")
	}
	return nil
}

// LogsOut are lines of the journal, oldest first.
type LogsOut struct {
	Lines      []LogLine `json:"lines"`
	Token      string    `json:"token" doc:"give it to host.logs_follow to get what comes after"`
	Truncated  bool      `json:"truncated" doc:"the server stopped early: there are more lines than these"`
	Persistent bool      `json:"persistent" doc:"false: the server keeps its logs only until a restart"`
}

// followState is what a token holds: who opened what, and where it goes on.
type followState struct {
	Session string `json:"s"`
	Source  string `json:"r"`
	Unit    string `json:"u,omitempty"`
	Cursor  string `json:"c,omitempty"`
	Since   uint64 `json:"t,omitempty"`
	Issued  int64  `json:"i"`
}

func session(c actions.Call) string { return c.Actor.ID() + "\x00" + c.Actor.SessionID() }

func (d *Deps) sign(b []byte) []byte {
	m := hmac.New(sha256.New, d.followKey)
	_, _ = m.Write(b)
	return m.Sum(nil)
}

func (d *Deps) token(f followState) string {
	b, _ := json.Marshal(f)
	return base64.RawURLEncoding.EncodeToString(b) + "." + base64.RawURLEncoding.EncodeToString(d.sign(b))
}

// openToken reads a token of this process for this session that is not too old.
func (d *Deps) openToken(c actions.Call, token string) (followState, bool) {
	var f followState
	body, mac, ok := strings.Cut(token, ".")
	if !ok {
		return f, false
	}
	b, berr := base64.RawURLEncoding.DecodeString(body)
	m, merr := base64.RawURLEncoding.DecodeString(mac)
	if berr != nil || merr != nil || !hmac.Equal(m, d.sign(b)) || json.Unmarshal(b, &f) != nil {
		return f, false
	}
	age := d.now().Sub(time.Unix(f.Issued, 0))
	return f, f.Session == session(c) && age < followAge && age > -time.Minute
}

// logs reads a page, hides the known secrets in it, and only then searches it and cuts its
// lines. The helper never sees the search, so the cursor and truncated cannot tell what a
// hidden text holds.
func (d *Deps) logs(ctx context.Context, c actions.Call, values map[string]string, search string, follow bool) (LogsOut, error) {
	var data JournalData
	if err := d.ask(ctx, ReadJournal, values, &data); err != nil {
		return LogsOut{}, err
	}
	if len(data.Lines) > MaxLogRead || data.Cursor != "" && !ValidCursor(data.Cursor) {
		return LogsOut{}, actions.Unavailable(TextReadFailed)
	}
	out := LogsOut{Lines: []LogLine{}, Truncated: data.Truncated, Persistent: data.Persistent}
	if len(data.Lines) > 0 {
		text := make([]string, len(data.Lines))
		for i, l := range data.Lines {
			text[i] = l.Text
		}
		if d.Hide == nil {
			return LogsOut{}, actions.Unavailable(TextNoSecrets)
		}
		hidden, err := d.Hide(ctx, text, follow)
		if err != nil || len(hidden) != len(text) {
			return LogsOut{}, actions.Unavailable(TextNoSecrets)
		}
		needle := strings.ToLower(search)
		size := 0
		// From the newest back: the page holds the newest that match.
		for i := len(data.Lines) - 1; i >= 0; i-- {
			l := data.Lines[i]
			l.Text = cut(hidden[i], MaxLine)
			if needle != "" && !strings.Contains(strings.ToLower(l.Text), needle) && !strings.Contains(strings.ToLower(l.Source), needle) {
				continue
			}
			if size += len(l.Text) + len(l.Source); len(out.Lines) == MaxLogLines || size > MaxOutput {
				out.Truncated = true
				break
			}
			out.Lines = append(out.Lines, l)
		}
		slices.Reverse(out.Lines)
	}
	out.Token = d.token(followState{Session: session(c), Source: values["source"], Unit: values["unit"],
		Cursor: data.Cursor, Since: data.Since, Issued: d.now().Unix()})
	return out, nil
}

func (d *Deps) followLogs(ctx context.Context, c actions.Call, in FollowIn) (LogsOut, error) {
	f, ok := d.openToken(c, in.Token)
	if !ok {
		return LogsOut{}, actions.Conflict("%s", TextFollowExpired)
	}
	v := LogsIn{Source: f.Source, Unit: f.Unit, Range: "all", Level: in.Level, Search: in.Search}.values()
	if f.Cursor != "" {
		v["after"] = f.Cursor
	} else {
		v["since"] = strconv.FormatUint(f.Since, 10)
	}
	return d.logs(ctx, c, v, in.Search, true)
}

// ---- the changes ----

// ServiceIn names a unit and what to do with it.
type ServiceIn struct {
	Unit string `json:"unit" doc:"a service or a timer, such as fail2ban.service"`
	Op   string `json:"op" doc:"start, stop or restart"`
}

var opJobs = map[string]string{OpStart: JobUnitStart, OpStop: JobUnitStop, OpRestart: JobUnitRestart}

// Validate implements actions.Validator.
func (in ServiceIn) Validate() error {
	if opJobs[in.Op] == "" || !ValidUnit(in.Unit) {
		return errors.New("op is start, stop or restart, and unit is the name of a service or a timer")
	}
	return nil
}

func (d *Deps) service(ctx context.Context, c actions.Call, in ServiceIn, coded bool) (EnqueueOut, error) {
	if r := Protected(in.Op, in.Unit); r != "" {
		return EnqueueOut{}, actions.Conflict("%s", reasonText("", r))
	}
	v := map[string]string{"unit": in.Unit}
	switch {
	case coded:
		v["allow"] = AllowImportant
	case Important(in.Unit):
		return EnqueueOut{}, actions.Conflict("%s", TextImportant)
	}
	return d.enqueue(ctx, c, opJobs[in.Op], v)
}

// TimeZoneIn is the input of host.timezone_set.
type TimeZoneIn struct {
	Zone string `json:"zone" doc:"one of the server's time zones, such as Europe/Berlin"`
}

// Validate implements actions.Validator.
func (in TimeZoneIn) Validate() error {
	if !ValidZone(in.Zone) {
		return errors.New("not a time zone's name")
	}
	return nil
}

// SwapIn is the input of host.swap_make.
type SwapIn struct {
	SizeGB int `json:"size_gb" doc:"1, 2 or 4"`
}

// Validate implements actions.Validator.
func (in SwapIn) Validate() error {
	if in.SizeGB != 1 && in.SizeGB != 2 && in.SizeGB != 4 {
		return errors.New("size_gb is 1, 2 or 4")
	}
	return nil
}

// AutoIn is the input of host.autoupdates_set.
type AutoIn struct {
	On      bool   `json:"on" doc:"install security updates by themselves"`
	Day     string `json:"day,omitempty" doc:"daily, mon, tue, wed, thu, fri, sat or sun (when on)"`
	Hour    int    `json:"hour,omitempty" doc:"0 to 23, in the server's time zone (when on)"`
	Restart bool   `json:"restart,omitempty" doc:"restart the server by itself when an update needs it (when on)"`
	// TakeOver: the settings were made by hand, and ServerDock's files are to override them.
	TakeOver bool `json:"take_over,omitempty" doc:"override settings that were made by hand on the server; those files are not changed"`
}

func yesNo(b bool) string {
	if b {
		return Yes
	}
	return No
}

func (in AutoIn) values() map[string]string {
	v := map[string]string{"state": Off, "take_over": yesNo(in.TakeOver)}
	if in.On {
		v["state"], v["day"], v["reboot"] = On, in.Day, yesNo(in.Restart)
		v["hour"] = fmt.Sprintf("%02d", in.Hour)
	}
	return v
}

// Validate implements actions.Validator.
func (in AutoIn) Validate() error {
	if _, _, err := CheckJob(Request{Job: JobAutoUpdates, Values: Values(in.values())}); err != nil {
		return errors.New("day is daily or mon to sun, and hour is 0 to 23")
	}
	return nil
}

// change registers an action that queues a job: audited before it runs, and with code for
// those that D4 marks.
func change[In actions.Validator](r *actions.Registry, name, summary string, code bool, target func(In) string,
	run func(context.Context, actions.Call, In) (EnqueueOut, error)) {
	needs := " Needs a signed-in session."
	if code {
		needs = " Needs a signed-in session and a recent two-factor code."
	}
	actions.Register(r, actions.Def[In, EnqueueOut]{
		Name: name, Summary: summary + needs,
		Risk: actions.RiskMutate, Scope: actions.ScopeAdmin, Sensitive: true, SessionOnly: true, RecentCode: code,
		Target: target, Execute: run,
	})
}

// Register registers the actions of the server's buttons and pages.
func Register(r *actions.Registry, d *Deps) {
	d.followKey = make([]byte, 32)
	_, _ = rand.Read(d.followKey)

	actions.Register(r, actions.Def[actions.None, StatusOut]{
		Name: ActionStatus, Summary: "Server buttons: whether they are on, how to turn them on, and the latest job with what the server recorded about it. Session only.",
		Risk: actions.RiskRead, Scope: actions.ScopeAdmin, SessionOnly: true,
		Execute: func(ctx context.Context, _ actions.Call, _ actions.None) (StatusOut, error) {
			return d.status(ctx), nil
		},
	})
	actions.Register(r, actions.Def[actions.None, ServicesData]{
		Name: ActionServices, Summary: "The server's services and timers, and what may be done to each. Session only.",
		Risk: actions.RiskRead, Scope: actions.ScopeAdmin, SessionOnly: true,
		Execute: func(ctx context.Context, _ actions.Call, _ actions.None) (ServicesData, error) {
			var out ServicesData
			err := d.ask(ctx, ReadServices, nil, &out)
			return out, err
		},
	})
	actions.Register(r, actions.Def[LogsIn, LogsOut]{
		Name: ActionLogs, Summary: "Open a source of the server's logs. Lines of other programs can hold their secrets, so opening is in the activity log (without the search text) and the lines are not. Session only.",
		Risk: actions.RiskRead, Scope: actions.ScopeAdmin, Sensitive: true, AuditRead: true, SessionOnly: true,
		Target: LogsIn.target,
		Execute: func(ctx context.Context, c actions.Call, in LogsIn) (LogsOut, error) {
			return d.logs(ctx, c, in.values(), in.Search, false)
		},
	})
	actions.Register(r, actions.Def[FollowIn, LogsOut]{
		Name: ActionLogsFollow, Summary: "The lines that came after the last answer of an opened source of the server's logs. It needs that answer's token, which holds for this session and ten minutes. Session only.",
		Risk: actions.RiskRead, Scope: actions.ScopeAdmin, SessionOnly: true,
		Execute: d.followLogs,
	})
	actions.Register(r, actions.Def[actions.None, Settings]{
		Name: ActionSettings, Summary: "The server's time zone, swap, automatic updates and what cleaning the disk could free. Session only.",
		Risk: actions.RiskRead, Scope: actions.ScopeAdmin, SessionOnly: true,
		Execute: func(ctx context.Context, _ actions.Call, _ actions.None) (Settings, error) {
			return d.settings(ctx)
		},
	})

	unit := func(in ServiceIn) string { return in.Unit + " " + in.Op }
	change(r, ActionService, "Start, stop or restart a service or timer of the server that is not one of the important ones.", false, unit,
		func(ctx context.Context, c actions.Call, in ServiceIn) (EnqueueOut, error) {
			return d.service(ctx, c, in, false)
		})
	change(r, ActionServiceImportant, "Start, stop or restart an important service: Docker, ServerDock, SSH, a VPN or one that protects the server. Restarting Docker or ServerDock is refused while other jobs run.", true, unit,
		func(ctx context.Context, c actions.Call, in ServiceIn) (EnqueueOut, error) {
			return d.service(ctx, c, in, true)
		})
	change(r, ActionTimeZone, "Set the server's time zone. The server's clock and automatic updates follow it; ServerDock's own schedules (backups, scheduled tasks, update windows) each name their own time zone and do not.", false, func(in TimeZoneIn) string { return in.Zone },
		func(ctx context.Context, c actions.Call, in TimeZoneIn) (EnqueueOut, error) {
			return d.enqueue(ctx, c, JobTimeZone, map[string]string{"zone": in.Zone})
		})
	change(r, ActionCleanPackages, "Delete the downloaded packages apt keeps.", false, func(actions.None) string { return "downloaded packages" },
		func(ctx context.Context, c actions.Call, _ actions.None) (EnqueueOut, error) {
			return d.enqueue(ctx, c, JobDiskClean, map[string]string{"what": CleanPackages})
		})
	change(r, ActionCleanLogs, "Delete the server's logs that are older than 14 days.", true, func(actions.None) string { return "old logs" },
		func(ctx context.Context, c actions.Call, _ actions.None) (EnqueueOut, error) {
			return d.enqueue(ctx, c, JobDiskClean, map[string]string{"what": CleanLogs})
		})
	change(r, ActionSwapMake, "Make a swap file of 1, 2 or 4 GB. 2 GB of disk must stay free.", true,
		func(in SwapIn) string { return strconv.Itoa(in.SizeGB) + " GB swap" },
		func(ctx context.Context, c actions.Call, in SwapIn) (EnqueueOut, error) {
			return d.enqueue(ctx, c, JobSwapMake, map[string]string{"size": strconv.Itoa(in.SizeGB)})
		})
	change(r, ActionSwapRemove, "Remove ServerDock's swap file. Refused when what is in it would not fit in memory.", true,
		func(actions.None) string { return "swap" },
		func(ctx context.Context, c actions.Call, _ actions.None) (EnqueueOut, error) {
			return d.enqueue(ctx, c, JobSwapRemove, nil)
		})
	change(r, ActionAutoUpdates, "Turn automatic security updates on or off, with the day, the hour and whether the server may restart. Turning them on installs unattended-upgrades when it is missing.", true,
		func(in AutoIn) string { return "automatic updates " + in.values()["state"] },
		func(ctx context.Context, c actions.Call, in AutoIn) (EnqueueOut, error) {
			return d.enqueue(ctx, c, JobAutoUpdates, in.values())
		})
	change(r, ActionUpdatesSet, "Turn server updates and restarting from the dashboard on or off. What was turned off at the console only the console turns on.", true,
		func(in UpdatesIn) string { return "server updates from the dashboard " + in.state() },
		func(ctx context.Context, c actions.Call, in UpdatesIn) (EnqueueOut, error) {
			if in.On && d.updatesState() == updatesOffConsole {
				return EnqueueOut{}, actions.Conflict("%s", TextUpdatesConsole)
			}
			return d.enqueue(ctx, c, JobUpdatesSet, map[string]string{"state": in.state()})
		})
	change(r, ActionEnable, "Turn on the server buttons: the next check for updates adds two sockets that systemd holds (one runs a short list of jobs as root, one reads services and logs as a user of its own, serverdock-journal). Nothing of them uses memory while idle.", true,
		func(actions.None) string { return "server buttons" },
		func(ctx context.Context, c actions.Call, _ actions.None) (EnqueueOut, error) { return d.enable(ctx, c) })
	registerAccess(r, d)
	registerSSH(r, d)
	registerCheck(r, d)
	registerFirewall(r, d)

	actions.Register(r, actions.Def[RecordedIn, RecordedOut]{
		Name: ActionRecorded, Summary: "Record the outcome of a job on the server (only ServerDock itself can run this, as the system).",
		Risk: actions.RiskMutate, Scope: actions.ScopeAdmin, ConsoleOnly: true,
		System: "record the outcome of a job on the server that the admin started from the panel (plan 0049)",
		Target: func(in RecordedIn) string { return in.Job + " " + in.State },
		Execute: func(context.Context, actions.Call, RecordedIn) (RecordedOut, error) {
			return RecordedOut{Recorded: true}, nil
		},
	})
}

func (d *Deps) enable(ctx context.Context, c actions.Call) (EnqueueOut, error) {
	if d.EnableUpdates == nil {
		return EnqueueOut{}, actions.Unavailable("server buttons are not available on this server")
	}
	switch checks.HostJobsAvailability(d.FS) {
	case checks.HostJobsOn:
		return EnqueueOut{}, actions.Conflict("%s", TextAlreadyOn)
	case checks.HostJobsOff:
		return EnqueueOut{}, actions.Conflict("%s", TextConsoleOff)
	case checks.HostJobsUnavailable:
		return EnqueueOut{}, actions.Conflict("%s", TextUnsupported)
	}
	if checks.HostUpdatesAvailability(d.FS) != checks.HostUpdatesOn {
		return EnqueueOut{}, actions.Conflict("%s", TextNeedUpdates)
	}
	id, err := d.EnableUpdates(ctx, c.Actor.ID())
	if err != nil {
		return EnqueueOut{}, err
	}
	return EnqueueOut{Job: id, Status: "queued"}, nil
}

// UpdatesIn is the input of host.updates_set.
type UpdatesIn struct {
	On bool `json:"on" doc:"let administrators install server updates and restart the server from the dashboard"`
}

// Validate implements actions.Validator.
func (in UpdatesIn) Validate() error { return nil }

func (in UpdatesIn) state() string {
	if in.On {
		return On
	}
	return Off
}

const (
	updatesOffConsole = "off_console"
	// diskFull is the free space under which the panel may not be able to clean.
	diskFull = 100 << 20
)

// cleanCommands are shown as they are when the disk is nearly full: nothing may be able to
// run from the panel then.
var cleanCommands = []string{"sudo journalctl --vacuum-time=14d", "sudo apt-get clean"}

// updatesState is checks.HostUpdatesAvailability, and who turned it off.
func (d *Deps) updatesState() string {
	state := checks.HostUpdatesAvailability(d.FS)
	if state != checks.HostUpdatesOff {
		return state
	}
	b, err := d.FS.ReadFile(checks.HostUpdatesOffMarker, 4<<10)
	if err == nil && strings.HasPrefix(string(b), checks.HostUpdatesPanelOff+"\n") {
		return state
	}
	return updatesOffConsole
}

// settings is what the server says, and what the panel knows itself. On a nearly full disk
// the helper may not start: the page still gets what it needs to say what to run.
func (d *Deps) settings(ctx context.Context) (Settings, error) {
	var out Settings
	err := d.ask(ctx, ReadSettings, nil, &out)
	read := err == nil
	if !read {
		out = Settings{TimeZones: []string{}, AutoUpdates: AutoState{Origins: []string{}, Masked: []string{}}}
	}
	out.Read, out.Updates, out.CleanCommands = read, d.updatesState(), cleanCommands
	out.Terminal, out.Folders = d.terminalSetting(), d.folders()
	out.DiskFreeBytes, out.DiskFull = 0, false
	if d.DiskFree != nil {
		if free, ferr := d.DiskFree(); ferr == nil {
			out.DiskFreeBytes, out.DiskFull = free, free < diskFull
		}
	}
	if !read && !out.DiskFull {
		return Settings{}, err
	}
	return out, nil
}
