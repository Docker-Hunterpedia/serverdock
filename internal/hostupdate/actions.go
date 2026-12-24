package hostupdate

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/actions"
	"github.com/Docker-Hunterpedia/serverdock/internal/checks"
)

// RunOut is the latest run, as the status action tells it. No log text and no package name.
type RunOut struct {
	Seq           int64  `json:"seq"`
	Kind          string `json:"kind" doc:"check, upgrade or reboot"`
	State         string `json:"state" doc:"running, succeeded, failed or rebooting"`
	Reason        string `json:"reason,omitempty" doc:"a fixed code: changed, apt_failed, timeout or reboot_failed"`
	Message       string `json:"message,omitempty" doc:"the fixed text of the reason"`
	StartedAt     string `json:"started_at" doc:"RFC 3339"`
	FinishedAt    string `json:"finished_at,omitempty" doc:"RFC 3339"`
	Interrupted   bool   `json:"interrupted" doc:"the run never ended and the server booted since: it was stopped under the run"`
	RestartNeeded string `json:"restart_needed,omitempty" doc:"on, off or unknown: whether the run left a restart needed"`
}

// RefusalOut is why root refused the latest request.
type RefusalOut struct {
	Kind    string `json:"kind"`
	Reason  string `json:"reason" doc:"a fixed code: unsupported, deadman, stale, dpkg_interrupted, too_soon, low_disk, low_boot, too_many, upgrade_failed, dpkg_busy, bad_request or busy"`
	Message string `json:"message"`
	At      string `json:"at" doc:"RFC 3339"`
}

// NotifierOut is what Ubuntu's own update notifier says, shown until a check exists.
type NotifierOut struct {
	Pending  int `json:"pending"`
	Security int `json:"security"`
}

// JobOut is the newest server update job: the card follows it, and its text is fixed (never apt output).
type JobOut struct {
	ID    int64  `json:"id"`
	State string `json:"state" doc:"queued, running, succeeded, failed or another end state"`
	Error string `json:"error,omitempty" doc:"the fixed text a failed job ended with"`
}

// StatusOut is the output of host.updates_status.
type StatusOut struct {
	State           string       `json:"state" doc:"on, off, not_set_up or unavailable"`
	Hostname        string       `json:"hostname" doc:"the word to type to confirm an install or a restart"`
	BootID          string       `json:"boot_id" doc:"this boot's id; the page compares it after a restart"`
	UptimeS         int64        `json:"uptime_s" doc:"seconds since boot, 0 when unknown"`
	Checked         bool         `json:"checked" doc:"a check has succeeded"`
	LastCheckAt     string       `json:"last_check_at,omitempty" doc:"RFC 3339"`
	Pending         int          `json:"pending"`
	Security        int          `json:"security"`
	Docker          bool         `json:"docker" doc:"the list holds docker-ce, docker.io, containerd.io or containerd"`
	More            int          `json:"more,omitempty" doc:"updates not listed by host.updates_packages"`
	Automatic       string       `json:"automatic" doc:"unattended upgrades: on, off or unknown"`
	RestartNeeded   string       `json:"restart_needed" doc:"on, off or unknown"`
	DpkgInterrupted bool         `json:"dpkg_interrupted" doc:"dpkg was interrupted: run sudo dpkg --configure -a"`
	Busy            string       `json:"busy,omitempty" doc:"the fixed text of the reason a new request would be refused now"`
	ListSHA256      string       `json:"list_sha256,omitempty" doc:"the last check's list; an install must send it back"`
	Job             *JobOut      `json:"job,omitempty"`
	Run             *RunOut      `json:"run,omitempty"`
	LastRefusal     *RefusalOut  `json:"last_refusal,omitempty"`
	Notifier        *NotifierOut `json:"notifier,omitempty" doc:"the update notifier's counts, when no check exists"`
}

// PackagesOut is the output of host.updates_packages.
type PackagesOut struct {
	At       string                  `json:"at,omitempty" doc:"RFC 3339: when the list was made"`
	Pending  int                     `json:"pending"`
	Security int                     `json:"security"`
	Packages []checks.PendingPackage `json:"packages" doc:"at most 500"`
	More     int                     `json:"more" doc:"updates beyond the listed ones, or lines that could not be read"`
}

// LogOut is the output of host.updates_log.
type LogOut struct {
	Text    string `json:"text" doc:"the last 64 KiB of the latest run's output, cleaned (plain text, never HTML)"`
	Seq     int64  `json:"seq" doc:"the run's number"`
	Running bool   `json:"running"`
	Cut     bool   `json:"cut" doc:"the output is longer than what is shown"`
}

// EnqueueOut is the output of the three request actions: the request was queued, not done.
type EnqueueOut struct {
	Job    int64  `json:"job"`
	Kind   string `json:"kind" doc:"check, upgrade or reboot"`
	Status string `json:"status" doc:"queued: root has not started yet; follow host.updates_status"`
}

// None is the input of the read actions and of check.
type None = actions.None

// UpgradeIn is the input of the install: the list the admin looked at. The server refuses when the last check no longer has it.
type UpgradeIn struct {
	ListSHA256 string `json:"list_sha256" doc:"list_sha256 of host.updates_status, the list the admin reviewed"`
}

// Validate implements actions.Validator.
func (in UpgradeIn) Validate() error {
	if len(in.ListSHA256) != 64 {
		return errors.New("list_sha256 must be the list's SHA-256 from host.updates_status")
	}
	return nil
}

// ConfirmedIn is the input of upgrade and reboot (the typed hostname goes in the request's confirm field).
type ConfirmedIn struct{}

// Validate implements actions.Validator.
func (ConfirmedIn) Validate() error { return nil }

func iso(t time.Time) string {
	if t.IsZero() {
		return ""
	}
	return t.UTC().Format(time.RFC3339)
}

func (d *Deps) status(ctx context.Context) (StatusOut, error) {
	out := StatusOut{State: checks.HostUpdatesAvailability(d.FS), Hostname: d.Hostname, BootID: d.CurrentBootID(), Automatic: string(checks.TriUnknown), RestartNeeded: string(checks.TriUnknown)}
	if up, ok := checks.Uptime(d.FS); ok {
		out.UptimeS = int64(up / time.Second)
	}
	u := checks.UpdatesFromFiles(d.FS)
	out.Automatic = string(u.Automatic)
	out.RestartNeeded = string(checks.RebootRequired(d.FS, d.InContainer).State)
	out.DpkgInterrupted = d.DpkgInterrupted()
	h, err := d.Status()
	if err != nil {
		// A file that is not root's, or not readable: say what is known, not what root wrote.
		h = &checks.HostUpdates{Format: checks.HostUpdatesFormat}
	}
	if c := h.LastCheck; c != nil {
		out.Checked, out.LastCheckAt = true, iso(c.At)
		out.Pending, out.Security, out.Docker, out.More = c.Pending, c.Security, c.Docker, c.More
		out.ListSHA256 = c.ListSHA256
	} else if u.Known {
		out.Notifier = &NotifierOut{Pending: u.Pending, Security: u.Security}
	}
	if r := h.Run; r != nil {
		ro := &RunOut{Seq: r.Seq, Kind: r.Kind, State: r.State, Reason: r.Reason, StartedAt: iso(r.StartedAt), FinishedAt: iso(r.FinishedAt),
			Interrupted: d.gone(r), RestartNeeded: string(r.RestartNeeded)}
		if r.State == checks.RunFailed {
			ro.Message = d.reasonText(r.Reason)
		}
		out.Run = ro
	}
	if f := h.LastRefusal; f != nil {
		out.LastRefusal = &RefusalOut{Kind: f.Kind, Reason: f.Reason, Message: refusalText(f.Reason), At: iso(f.At)}
	}
	if d.Jobs != nil {
		if j, ok, err := d.Jobs.LatestHostUpdate(ctx); err == nil && ok {
			out.Job = &JobOut{ID: j.ID, State: j.State, Error: j.Error}
		}
	}
	if out.State == checks.HostUpdatesOn {
		out.Busy = d.Refuse(ctx, checks.UpdateCheck, 0)
	}
	return out, nil
}

func (d *Deps) enqueue(ctx context.Context, c actions.Call, kind, listSHA string) (EnqueueOut, error) {
	if d.Queue == nil {
		return EnqueueOut{}, actions.Unavailable("server updates are not available on this server")
	}
	if kind != checks.UpdateCheck && d.Hostname == "" {
		return EnqueueOut{}, actions.Conflict("%s", TextNoName)
	}
	if text := d.Refuse(ctx, kind, 0); text != "" {
		return EnqueueOut{}, actions.Conflict("%s", text)
	}
	h, err := d.Status()
	if err != nil {
		return EnqueueOut{}, actions.Conflict("The status file of server updates is not what root writes, so its answers cannot be trusted. Run `sudo serverdock upgrade` on the server.")
	}
	if kind == checks.UpdateUpgrade && (h.LastCheck == nil || h.LastCheck.ListSHA256 != listSHA) {
		return EnqueueOut{}, actions.Conflict("The list of updates changed since you looked at it. Check again, review the list and install again.")
	}
	raw, _ := json.Marshal(Payload{Kind: kind, SeqBefore: h.Seq, BootID: d.CurrentBootID(), RequestedBy: c.Actor.ID()})
	id, inserted, err := d.Queue.EnqueueHostUpdate(ctx, raw)
	if err != nil {
		return EnqueueOut{}, err
	}
	if !inserted {
		return EnqueueOut{}, actions.Conflict("%s", TextAlreadyActive)
	}
	return EnqueueOut{Job: id, Kind: kind, Status: "queued"}, nil
}

// Register registers the seven actions (plan 0030 D7).
func Register(r *actions.Registry, d *Deps) {
	target := func(ConfirmedIn) string { return d.Hostname }
	actions.Register(r, actions.Def[actions.None, StatusOut]{
		Name: ActionStatus, Summary: "Server (Linux) updates: whether they can be run from the panel, the counts from the last check, whether a restart is needed, the latest run and the latest refusal. Counts and states only: no package name, version or output.",
		Risk: actions.RiskRead, Scope: actions.ScopeRead,
		Execute: func(ctx context.Context, _ actions.Call, _ actions.None) (StatusOut, error) { return d.status(ctx) },
	})
	actions.Register(r, actions.Def[actions.None, PackagesOut]{
		Name: ActionPackages, Summary: "The packages the last check found, at most 500, with their versions and whether each is a security update. Session only: package names are not shown to tokens or AI clients.",
		Risk: actions.RiskRead, Scope: actions.ScopeAdmin, SessionOnly: true,
		Execute: func(ctx context.Context, _ actions.Call, _ actions.None) (PackagesOut, error) {
			h, err := d.Status()
			if err != nil || h.LastCheck == nil {
				return PackagesOut{Packages: []checks.PendingPackage{}}, nil
			}
			c := h.LastCheck
			return PackagesOut{At: iso(c.At), Pending: c.Pending, Security: c.Security, Packages: c.Packages, More: c.More}, nil
		},
	})
	actions.Register(r, actions.Def[actions.None, LogOut]{
		Name: ActionLog, Summary: "The last 64 KiB of the latest server update's output, cleaned and with credentials in URLs hidden. Session only, shown as text.",
		Risk: actions.RiskRead, Scope: actions.ScopeAdmin, SessionOnly: true,
		Execute: func(ctx context.Context, _ actions.Call, _ actions.None) (LogOut, error) {
			out := LogOut{}
			if h, err := d.Status(); err == nil && h.Run != nil {
				out.Seq = h.Run.Seq
				out.Running = !h.Run.Terminal() && !d.gone(h.Run)
			}
			l, err := checks.ReadHostUpdatesLogAs(d.FS, d.dir(), d.UID, d.GID)
			if err != nil {
				return out, nil // not readable: say nothing rather than guess
			}
			out.Text, out.Cut = l.Text, l.Cut
			return out, nil
		},
	})
	actions.Register(r, actions.Def[actions.None, EnqueueOut]{
		Name: ActionCheck, Summary: "Check for server (Linux) updates: root refreshes the package lists and simulates an upgrade. It installs nothing. Needs fresh two-factor sign-in.",
		Risk: actions.RiskMutate, Scope: actions.ScopeAdmin, Sensitive: true, SessionOnly: true,
		Target: func(actions.None) string { return d.Hostname },
		Execute: func(ctx context.Context, c actions.Call, _ actions.None) (EnqueueOut, error) {
			return d.enqueue(ctx, c, checks.UpdateCheck, "")
		},
	})
	actions.Register(r, actions.Def[UpgradeIn, EnqueueOut]{
		Name: ActionUpgrade, Summary: "Install the server's pending (Linux) updates with apt upgrade. Root refreshes the lists first and stops when the list changed since the last check. Needs fresh two-factor sign-in and the server's name as the confirmation.",
		Risk: actions.RiskDestructive, Scope: actions.ScopeAdmin, Sensitive: true, SessionOnly: true, Target: func(UpgradeIn) string { return d.Hostname },
		Execute: func(ctx context.Context, c actions.Call, in UpgradeIn) (EnqueueOut, error) {
			return d.enqueue(ctx, c, checks.UpdateUpgrade, in.ListSHA256)
		},
	})
	actions.Register(r, actions.Def[ConfirmedIn, EnqueueOut]{
		Name: ActionReboot, Summary: "Restart the server. Every app stops, usually for a minute or two, and this panel goes away and comes back by itself. Refused while other jobs run. A MongoDB 8 database does not start on Linux 6.19 to 7.0.13. Needs fresh two-factor sign-in and the server's name as the confirmation.",
		Risk: actions.RiskDestructive, Scope: actions.ScopeAdmin, Sensitive: true, SessionOnly: true, Target: target,
		Execute: func(ctx context.Context, c actions.Call, _ ConfirmedIn) (EnqueueOut, error) {
			return d.enqueue(ctx, c, checks.UpdateReboot, "")
		},
	})
	actions.Register(r, actions.Def[RecordedIn, RecordedOut]{
		Name: ActionRecorded, Summary: "Record the outcome of a server update job (only ServerDock itself can run this, as the system).",
		Risk: actions.RiskMutate, Scope: actions.ScopeAdmin, ConsoleOnly: true,
		System: "record the outcome of a server update the admin started from the panel (plan 0030)",
		Target: func(in RecordedIn) string { return in.Kind + " " + in.State },
		Execute: func(ctx context.Context, _ actions.Call, in RecordedIn) (RecordedOut, error) {
			return RecordedOut{Recorded: true}, nil
		},
	})
}
