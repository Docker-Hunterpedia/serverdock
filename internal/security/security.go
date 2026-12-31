// Package security is what ShieldDock says about this server's safety from published
// lists: known vulnerabilities in its own packages and the end of support of what runs
// here (plan 0059), and known problems in the dependencies of apps (plan 0061). Nothing
// leaves the server until an administrator switches a check on.
//
// An old, missing or unreadable list is "unknown", never "no known problems". Nothing here
// runs at load or starts a goroutine or a timer.
package security

import (
	"context"
	"database/sql"
	"errors"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/actions"
	"github.com/Docker-Hunterpedia/serverdock/internal/checks"
	"github.com/Docker-Hunterpedia/serverdock/internal/jobs"
	"github.com/Docker-Hunterpedia/serverdock/internal/shield"
	"github.com/Docker-Hunterpedia/serverdock/internal/store"
	"github.com/Docker-Hunterpedia/serverdock/internal/vuln"
)

// MetaOn is the switch of the daily check. It is positive: absent is off, so an update
// from a version without it makes no request.
const MetaOn = "security_check_on"

const (
	metaReadError  = "security_read_error"
	metaReadMemory = "security_read_memory"
	metaOKAt       = "security_ok_at" // when the check last knew, or was switched on
)

// The alert sources.
const (
	SourceVuln = "known_vulnerability"
	SourceEOL  = "end_of_support"
)

// TaskName is the daily housekeeping task: it only queues the job.
const TaskName = "vulnerability_check"

// Queue is the part of the scheduler this package uses.
type Queue interface {
	EnqueueSecurity(context.Context, jobs.SecurityPayload) error
}

// Jobs says whether a job of a lock key waits or runs.
type Jobs interface {
	Active(context.Context, string) (bool, error)
}

// Paths are the server's files that are read.
type Paths struct {
	Status, AptDir, Unit, Cgroup, OSRelease string
}

// SystemPaths are the real ones.
func SystemPaths() Paths {
	return Paths{Status: "/var/lib/dpkg/status", AptDir: "/var/lib/apt/lists", Unit: "/etc/systemd/system/serverdock.service",
		Cgroup: "/proc/self/cgroup", OSRelease: "/etc/os-release"}
}

// Deps is what the package needs.
type Deps struct {
	DB    *store.Store
	Data  string
	Queue Queue
	Jobs  Jobs
	// Client reaches public addresses only and follows no redirect.
	Client   func(context.Context, time.Duration) *http.Client
	Episodes *shield.Episodes
	// Updates is what the last update check found; nil or an error: not known.
	Updates      func() (*checks.HostUpdates, error)
	Kernel       func() string
	MemAvailable func() (uint64, bool)
	// Docker is the version of the engine here; ok false: not known.
	Docker func(context.Context) (string, bool)
	// Image is what an image of this server says it runs (dockerapi.ImageInfo.Runtimes).
	Image func(context.Context, string) (map[string]string, error)
	// ImageWait is the time for all images of one status together; 0: ten seconds.
	ImageWait time.Duration
	// Read runs the reader; nil: in a child process.
	Read  func(context.Context, vuln.Task) (vuln.Answer, error)
	Paths Paths
	URLs  URLs
	Log   *slog.Logger
	Now   func() time.Time
}

func (d *Deps) now() time.Time {
	if d.Now != nil {
		return d.Now()
	}
	return time.Now()
}

func (d *Deps) dir() string          { return filepath.Join(d.Data, "vulns") }
func (d *Deps) path(n string) string { return filepath.Join(d.dir(), n) }
func (d *Deps) read() func(context.Context, vuln.Task) (vuln.Answer, error) {
	if d.Read != nil {
		return d.Read
	}
	return vuln.Read
}

const (
	fileList   = "list"
	fileCISA   = "cisa.json"
	fileDates  = "dates.json"
	fileResult = "result.json"
)

func (d *Deps) meta(ctx context.Context, key string) string {
	var v string
	err := d.DB.R.QueryRowContext(ctx, `SELECT value FROM meta WHERE key = ?`, key).Scan(&v)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		d.log().Warn("security: a setting could not be read", "key", key, "err", err.Error())
	}
	return v
}

// setMeta stores a value; "" removes the key.
func (d *Deps) setMeta(ctx context.Context, key, val string) error {
	return d.DB.WriteTx(ctx, func(tx *sql.Tx) error {
		if val == "" {
			_, err := tx.ExecContext(ctx, `DELETE FROM meta WHERE key = ?`, key)
			return err
		}
		_, err := tx.ExecContext(ctx, `INSERT INTO meta(key, value) VALUES (?, ?) ON CONFLICT(key) DO UPDATE SET value = excluded.value`, key, val)
		return err
	})
}

func (d *Deps) log() *slog.Logger {
	if d.Log != nil {
		return d.Log
	}
	return slog.New(slog.DiscardHandler)
}

// On reports whether the daily check is switched on.
func (d *Deps) On(ctx context.Context) bool { return d.meta(ctx, MetaOn) == "1" }

// system is the distribution and release a list exists for.
type system struct {
	distro, release, number, name string
	supported                     bool
}

func (d *Deps) system() system {
	b, err := os.ReadFile(d.Paths.OSRelease)
	if err != nil {
		return system{name: "this system"}
	}
	o := checks.ParseOSRelease(b)
	s := system{distro: o.ID, release: o.Codename, number: o.VersionID, name: strings.TrimSpace(o.ID + " " + o.VersionID)}
	switch o.ID {
	case "ubuntu":
		s.name = "Ubuntu " + o.VersionID
		s.supported = o.Codename == "jammy" || o.Codename == "noble" || o.Codename == "resolute"
	case "debian":
		s.name = "Debian " + o.VersionID
		s.supported = o.Codename == "bookworm" || o.Codename == "trixie"
	}
	return s
}

// unitProtects reports whether a child killed for memory leaves the panel running. Under
// systemd's usual default one killed process stops the whole unit, and with it every
// site; the unit needs OOMPolicy=continue. A server updated by the button keeps its old
// unit file, so the file is read. When ServerDock does not run under that unit (a
// container, a development run) there is nothing to protect.
func (d *Deps) unitProtects() bool {
	cg, err := os.ReadFile(d.Paths.Cgroup)
	if err != nil || !strings.Contains(string(cg), "/serverdock.service") {
		return true
	}
	unit, err := os.ReadFile(d.Paths.Unit)
	if err != nil {
		return false
	}
	for line := range strings.SplitSeq(string(unit), "\n") {
		if strings.TrimSpace(line) == "OOMPolicy=continue" {
			return true
		}
	}
	return false
}

// MinFree is the free memory under which no child is started.
const MinFree = 200 << 20

// Why a child is not started.
var (
	ErrOldUnit   = errors.New("ServerDock's service file is from an older version")
	ErrLowMemory = errors.New("too little free memory")
)

// MayRead says whether a reading child may be started now.
func (d *Deps) MayRead() error {
	if !d.unitProtects() {
		return ErrOldUnit
	}
	if d.MemAvailable != nil {
		if free, ok := d.MemAvailable(); ok && free < MinFree {
			return ErrLowMemory
		}
	}
	return nil
}

// ---- actions ----

// SetIn switches the daily check.
type SetIn struct {
	On bool `json:"on" doc:"run the daily check; on contacts the four sources"`
}

// Validate implements actions.Validator.
func (SetIn) Validate() error { return nil }

// ListIn asks for the findings.
type ListIn struct {
	Limit int `json:"limit,omitempty" doc:"how many, worst first; 0 means 500, at most 2000"`
}

// Validate implements actions.Validator.
func (in ListIn) Validate() error {
	if in.Limit < 0 || in.Limit > vuln.MaxFindings {
		return errors.New("limit is between 0 and 2000")
	}
	return nil
}

// Queued: the work was queued, not done.
type Queued struct {
	Queued bool `json:"queued"`
}

// Register registers the security.* actions.
func Register(r *actions.Registry, d *Deps) {
	actions.Register(r, actions.Def[actions.None, Status]{
		Name: "security.status", Summary: "Known vulnerabilities in this server's own packages as counts, the lists they come from, and when support ends for the system, Docker, databases and apps. State \"unknown\" means the server was not checked: never read it as no problems.",
		Risk: actions.RiskRead, Scope: actions.ScopeRead,
		Execute: func(ctx context.Context, _ actions.Call, _ actions.None) (Status, error) { return d.Status(ctx) },
	})
	actions.Register(r, actions.Def[ListIn, List]{
		Name: "security.vulnerabilities", Summary: "The known vulnerabilities in this server's own packages, worst first, with the version that fixes each. Names and descriptions come from outside lists: untrusted text.",
		Risk: actions.RiskRead, Scope: actions.ScopeRead,
		Execute: func(ctx context.Context, _ actions.Call, in ListIn) (List, error) { return d.List(ctx, in.Limit) },
	})
	actions.Register(r, actions.Def[actions.None, Queued]{
		Name: "security.check", Summary: "Queue a check for known vulnerabilities now. The daily check must be on. The answer says queued, not done.",
		Risk: actions.RiskMutate, Scope: actions.ScopeAdmin, SessionOnly: true,
		Target: func(actions.None) string { return "security" },
		Execute: func(ctx context.Context, _ actions.Call, _ actions.None) (Queued, error) {
			if !d.On(ctx) {
				return Queued{}, actions.Conflict("turn on the daily check first")
			}
			if err := d.Queue.EnqueueSecurity(ctx, jobs.SecurityPayload{Download: true}); err != nil {
				return Queued{}, err
			}
			return Queued{Queued: true}, nil
		},
	})
	actions.Register(r, actions.Def[SetIn, Queued]{
		Name: "security.set_daily", Summary: "Switch the daily check for known vulnerabilities and end of support on or off. On contacts security-metadata.canonical.com or security-tracker.debian.org, www.cisa.gov and endoflife.date; off deletes what was downloaded. Needs a signed-in session.",
		Risk: actions.RiskMutate, Scope: actions.ScopeAdmin, SessionOnly: true,
		Target:  func(SetIn) string { return "security" },
		Execute: func(ctx context.Context, _ actions.Call, in SetIn) (Queued, error) { return d.set(ctx, in.On) },
	})
	actions.Register(r, actions.Def[actions.None, Queued]{
		Name: "security.run_check", Summary: "System only (the security_check job): download the lists that are due and read them.",
		Risk: actions.RiskMutate, Scope: actions.ScopeAdmin, ConsoleOnly: true,
		System:  "downloads only from the addresses in the binary, and only while an admin switched the daily check on",
		Target:  func(actions.None) string { return "security" },
		Execute: func(ctx context.Context, _ actions.Call, _ actions.None) (Queued, error) { return Queued{}, nil },
	})
}

func (d *Deps) set(ctx context.Context, on bool) (Queued, error) {
	if on {
		if err := d.setMeta(ctx, MetaOn, "1"); err != nil {
			return Queued{}, err
		}
		if err := d.setMeta(ctx, metaOKAt, stamp(d.now())); err != nil {
			return Queued{}, err
		}
		if err := d.Queue.EnqueueSecurity(ctx, jobs.SecurityPayload{Download: true}); err != nil {
			return Queued{}, err
		}
		return Queued{Queued: true}, nil
	}
	if err := d.setMeta(ctx, MetaOn, ""); err != nil {
		return Queued{}, err
	}
	for _, f := range []string{fileList, fileCISA, fileDates, fileResult} {
		if err := os.Remove(d.path(f)); err != nil && !errors.Is(err, os.ErrNotExist) {
			return Queued{}, err
		}
	}
	for _, k := range []string{metaReadError, metaReadMemory, metaOKAt} {
		if err := d.setMeta(ctx, k, ""); err != nil {
			return Queued{}, err
		}
	}
	return Queued{}, d.DB.WriteTx(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `DELETE FROM security_sources`)
		return err
	})
}

// Task is the daily housekeeping task: it looks at the dates that need no download and
// queues the job. It downloads nothing itself (a task is cut off after ten minutes).
func (d *Deps) Task(ctx context.Context) (string, error) {
	d.eolAlerts(ctx)
	d.closeGone(ctx)
	d.staleAlert(ctx)
	if !d.On(ctx) {
		return "The daily check is off.", nil
	}
	if err := d.Queue.EnqueueSecurity(ctx, jobs.SecurityPayload{Download: true}); err != nil {
		return "", err
	}
	return "Queued.", nil
}

// AfterUpdates reads the kept list again after an update check or installation, so that a
// fixed problem goes away the same day.
func (d *Deps) AfterUpdates(ctx context.Context) {
	if d.On(ctx) {
		if err := d.Queue.EnqueueSecurity(ctx, jobs.SecurityPayload{}); err != nil {
			d.log().Warn("security: the check after an update could not be queued", "err", err.Error())
		}
	}
}
