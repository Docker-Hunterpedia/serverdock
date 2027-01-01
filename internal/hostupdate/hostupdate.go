// Package hostupdate is the service side of server (Linux) updates from the panel (plan
// 0030, ADR 0028). Root runs three fixed operations behind static path units and writes
// status and output to files only the service's group can read. This package asks root by
// creating one empty file, follows what root writes, settles the job after a ServerDock
// restart or a reboot, and exposes it all as actions. It never runs a package manager and
// never reads a request back. Nothing here starts a goroutine, timer or cache: files are
// read when an action is called or while a job follows a run.
package hostupdate

import (
	"context"
	"encoding/json"
	"errors"
	"io/fs"
	"log/slog"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/actions"
	"github.com/Docker-Hunterpedia/serverdock/internal/checks"
	"github.com/Docker-Hunterpedia/serverdock/internal/jobs"
)

// Names.
const (
	ActionStatus   = "host.updates_status"
	ActionPackages = "host.updates_packages"
	ActionLog      = "host.updates_log"
	ActionCheck    = "host.updates_check"
	ActionUpgrade  = "host.updates_upgrade"
	ActionReboot   = "host.reboot"
	ActionRecorded = "host.update_recorded"

	bootIDPath = "/proc/sys/kernel/random/boot_id"
)

// The fixed texts a job fails with (plan 0030 D8). None of them holds package-manager output.
const (
	TextChanged       = "The list changed. Review the new list below and install again."
	TextAptFailed     = "The update failed. See the output of the run."
	TextTimeout       = "The update ran past its time limit and was stopped."
	TextRebootFailed  = "The server refused to restart (a program is blocking it, or systemctl failed)."
	TextNoRestart10   = "The server did not restart within 10 minutes."
	TextNoRestart     = "The server did not restart"
	TextRestarted     = "The server restarted"
	TextRestartedMid  = "ServerDock restarted during the run. The server's update went on by itself; its result shows in Settings › Updates."
	TextInterrupted   = "Interrupted: the server stopped during the run."
	TextJobTimeout    = "The server update ran past its time limit, and ServerDock stopped following it."
	TextDpkgInterr    = "The install was cut short and dpkg was interrupted."
	TextDpkgHint      = " Run `sudo dpkg --configure -a`."
	TextAlreadyAwait  = "A request for this operation is already waiting."
	TextAlreadyActive = "A server update is already running."
	TextSelfUpdate    = "ServerDock is updating itself."
	TextPaused        = "ServerDock is paused (an update or a restore is under way)."
	TextDeadman       = "A ShieldDock change is waiting for confirmation."
	TextOtherJobs     = "Another job is running. A restart would cut it short."
	TextAdopting      = "An app is being adopted. Try again when that has finished."
	TextNoName        = "The server name is unknown, so an install or a restart cannot be confirmed."
	TextNotOn         = "Server updates from the panel are not on for this server."
	TextServerJob     = "Another job on the server is running."
	TextNotEnabled    = "The server did not turn the buttons on."

	textBadStatus = "The status file of server updates is not what root writes, so its answers cannot be trusted. Run `sudo serverdock upgrade` on the server."
)

var hostnameRe = sync.OnceValue(func() *regexp.Regexp { return regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9.-]{0,252}$`) })

var bootIDRe = sync.OnceValue(func() *regexp.Regexp {
	return regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`)
})

// SafeHostname keeps the host's name when it is a plain name and returns "" otherwise. An
// unknown name is never replaced by a guess: install and restart are refused without it.
func SafeHostname(h string) string {
	if hostnameRe().MatchString(h) {
		return h
	}
	return ""
}

// Queue is what the service needs from the job store and the scheduler.
type Queue interface {
	EnqueueHostUpdate(ctx context.Context, payload json.RawMessage) (int64, bool, error)
}

// Deps are what the actions, the job and the settle pass need.
type Deps struct {
	// EndOverdue ends a change of the server's protection that is past its time (nil:
	// nothing to end).
	EndOverdue func(context.Context)
	FS         checks.FS
	// Dir is the updates directory and Requests the request directory (the defaults are the
	// production paths; a test points them into a temporary root through its FS and these).
	Dir      string
	Requests string
	// GID is the group the files must have (the service's own); the request is written by this user.
	GID uint32
	// UID is the owner the files must have (0: root; a test uses its own).
	UID uint32
	// Hostname is the confirmation word, already safe (SafeHostname).
	Hostname string
	Queue    Queue
	// Jobs answers the questions the refusals ask.
	Jobs JobInfo
	// Paused says the scheduler is paused (a restore or an update holds it).
	Paused func() bool
	// SelfUpdating says ServerDock is updating itself: an update job is queued or running, or
	// update.json is in phase trial or rolling_back.
	SelfUpdating func(ctx context.Context) bool
	// BootID is the scheduler's boot id, for the "other jobs running" question.
	BootID func() string
	// RunnerAlive says a root runner holds its lock (RunnerAlive(checks.RunAlivePath)). Nil: the panel cannot tell and assumes it is alive.
	RunnerAlive func() bool
	// Act runs the system-only host.update_recorded (the SystemInvoker).
	Act ActionRunner
	// Alert raises the loud alert of a failed update (nil: none).
	Alert func(job int64)
	Log   *slog.Logger
	Now   func() time.Time
	// Sleep waits d or until ctx ends (nil: a timer that exists only while a job follows a run).
	Sleep func(ctx context.Context, d time.Duration) error
	// EnableOutcome is what root recorded about turning the server buttons on since a time
	// (plan 0049 D13).
	EnableOutcome func(since time.Time) (on bool, text string, found bool)
	// InContainer says ServerDock runs in a container (read once).
	InContainer bool
}

// JobInfo is the part of the jobs store the refusals use.
type JobInfo interface {
	HostUpdateActive(ctx context.Context) (bool, error)
	HostJobActive(ctx context.Context) (bool, error)
	AdoptionUnderWay(ctx context.Context) (bool, error)
	OtherRunning(ctx context.Context, bootID string, except int64) ([]jobs.RunningJob, error)
	LatestHostUpdate(ctx context.Context) (jobs.HostJob, bool, error)
}

// ActionRunner is the SystemInvoker's Invoke.
type ActionRunner interface {
	Invoke(ctx context.Context, name string, raw json.RawMessage, opts actions.Options) (actions.Result, error)
}

func (d *Deps) now() time.Time {
	if d.Now != nil {
		return d.Now()
	}
	return time.Now()
}

func (d *Deps) log() *slog.Logger {
	if d.Log != nil {
		return d.Log
	}
	return slog.New(slog.DiscardHandler)
}

func (d *Deps) dir() string {
	if d.Dir != "" {
		return d.Dir
	}
	return checks.HostUpdatesDir
}

func (d *Deps) requests() string {
	if d.Requests != "" {
		return d.Requests
	}
	return checks.HostRequestsDir
}

func (d *Deps) sleep(ctx context.Context, dur time.Duration) error {
	if d.Sleep != nil {
		return d.Sleep(ctx, dur)
	}
	t := time.NewTimer(dur)
	defer t.Stop()
	select {
	case <-t.C:
		return nil
	case <-ctx.Done():
		return context.Cause(ctx)
	}
}

// Status reads status.json; a missing file is an empty state.
func (d *Deps) Status() (*checks.HostUpdates, error) {
	h, err := checks.ReadHostUpdatesAs(d.FS, d.dir(), d.UID, d.GID)
	switch {
	case err == nil:
		return h, nil
	case errors.Is(err, checks.ErrNoHostUpdates):
		return &checks.HostUpdates{Format: checks.HostUpdatesFormat}, nil
	}
	return nil, err
}

// CurrentBootID is this boot's id, "" when it cannot be read.
func (d *Deps) CurrentBootID() string {
	b, err := d.FS.ReadFile(bootIDPath, 64)
	if err != nil {
		return ""
	}
	if id := strings.TrimSpace(string(b)); bootIDRe().MatchString(id) {
		return id
	}
	return ""
}

// DpkgInterrupted says dpkg's updates directory is not empty (world-readable: the service reads it).
func (d *Deps) DpkgInterrupted() bool {
	names, err := d.FS.ReadDir(checks.DpkgUpdatesDir)
	return err == nil && len(names) > 0
}

// Interrupted says a run that never ended belongs to an earlier boot (root was stopped
// under it: a power loss, a kill, a reboot).
func Interrupted(r *checks.UpdateRun, bootID string) bool {
	return r != nil && !r.Terminal() && bootID != "" && r.BootID != bootID
}

// gone says the run is not going on any more although it never ended: it belongs to an
// earlier boot, or it is "running" and no root runner holds its lock (it was killed).
func (d *Deps) gone(r *checks.UpdateRun) bool {
	if r == nil {
		return false
	}
	if Interrupted(r, d.CurrentBootID()) {
		return true
	}
	return r.State == checks.RunRunning && d.RunnerAlive != nil && !d.RunnerAlive()
}

// RunUnderWay says that the last update of the system has not ended and is still going.
func (d *Deps) RunUnderWay() (bool, error) {
	h, err := d.Status()
	if err != nil || h == nil {
		return false, err
	}
	return h.Run != nil && !h.Run.Terminal() && !d.gone(h.Run), nil
}

// interruptedText is the fixed text of a run that was stopped under itself, with the dpkg hint when it applies.
func (d *Deps) interruptedText() string {
	if d.DpkgInterrupted() {
		return TextInterrupted + TextDpkgHint
	}
	return TextInterrupted
}

// reasonText is the fixed text of a failed run's reason.
func (d *Deps) reasonText(reason string) string {
	switch reason {
	case checks.ReasonChanged:
		return TextChanged
	case checks.ReasonTimeout:
		return TextTimeout
	case checks.ReasonRebootFailed:
		return TextRebootFailed
	case checks.ReasonStopped:
		return d.interruptedText()
	case checks.ReasonDpkgInterrupted:
		return TextDpkgInterr + TextDpkgHint
	}
	return TextAptFailed
}

// alertReason: the run started and ended badly (not "changed", not a refusal).
func alertReason(reason string) bool {
	switch reason {
	case checks.ReasonAptFailed, checks.ReasonTimeout, checks.ReasonStopped, checks.ReasonDpkgInterrupted:
		return true
	}
	return false
}

// refusalText is the fixed text of a refusal root recorded.
func refusalText(reason string) string {
	switch reason {
	case checks.ReasonUnsupported:
		return "This server cannot run that update from the panel."
	case checks.ReasonDeadman:
		return TextDeadman
	case checks.ReasonStale:
		return "The request was too old or came from the future, so root ignored it. Try again."
	case checks.ReasonDpkgInterrupted:
		return "dpkg was interrupted. Run `sudo dpkg --configure -a` on the server, then try again."
	case checks.ReasonTooSoon:
		return "Too soon: the package lists were refreshed less than 5 minutes ago, or the server started less than 10 minutes ago."
	case checks.ReasonLowDisk:
		return "Not enough free space on /var (500 MiB are needed)."
	case checks.ReasonLowBoot:
		return "Not enough free space on /boot (150 MiB are needed)."
	case checks.ReasonTooMany:
		return "The server was already restarted 3 times from the panel in the last 24 hours."
	case checks.ReasonUpgradeFailed:
		return "The last upgrade failed. Run a check first, and look at its output."
	case checks.ReasonDpkgBusy:
		return "Another program is using dpkg. Try again when it has finished."
	case checks.ReasonBusy:
		return "An install, an upgrade or another server update is running on the server."
	}
	return "The server refused the request."
}

// fsErr turns a missing file into the empty-state answer the callers want.
func isNotExist(err error) bool { return errors.Is(err, fs.ErrNotExist) }
