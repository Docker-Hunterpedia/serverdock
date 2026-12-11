package housekeeping

import (
	"context"
	"errors"
	"strings"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/actions"
	"github.com/Docker-Hunterpedia/serverdock/internal/release"
)

// The actions behind the panel's Backups and Updates pages (plan 0010). The server
// supplies their work through ActionDeps; this package holds their inputs, outputs
// and policy, so the OpenAPI document and the SPA's types are built from them.

// SetPassphraseIn is the input of state.set_passphrase.
type SetPassphraseIn struct {
	Passphrase string `json:"passphrase" sd:"secret"`
	AcceptWeak bool   `json:"accept_weak,omitempty" doc:"set the passphrase even when it is weak (the warnings were shown)"`
}

// Validate implements actions.Validator.
func (i SetPassphraseIn) Validate() error {
	if i.Passphrase == "" {
		return errors.New("passphrase is required")
	}
	return nil
}

// SetPassphraseOut says whether the passphrase was set, and why not.
type SetPassphraseOut struct {
	Set      bool     `json:"set"`
	Warnings []string `json:"warnings"`
}

// SetTaskIn is the input of housekeeping.set_task.
type SetTaskIn struct {
	Task string `json:"task" doc:"update_check, state_backup or shield_digest"`
	On   bool   `json:"on"`
}

// Validate implements actions.Validator.
func (i SetTaskIn) Validate() error {
	if i.Task != TaskUpdateCheck && i.Task != TaskStateBackup && i.Task != TaskShieldDigest {
		return errors.New("task must be update_check, state_backup or shield_digest")
	}
	return nil
}

// TaskOut is the state of a housekeeping task.
type TaskOut struct {
	Task string `json:"task"`
	On   bool   `json:"on"`
}

// QueuedOut names a queued job.
type QueuedOut struct {
	JobID int64 `json:"job_id"`
}

// UpdateIn is the input of system.update.
type UpdateIn struct {
	Version string `json:"version,omitempty" doc:"the release to update to (X.Y.Z); default: the latest"`
}

// Validate implements actions.Validator.
func (i UpdateIn) Validate() error {
	if i.Version == "" {
		return nil
	}
	if _, err := release.ParseSemVer(i.Version); err != nil || strings.HasPrefix(i.Version, "v") {
		return errors.New("version must look like 0.2.0 (no leading v)")
	}
	return nil
}

// UpdateCheckOut is the result of system.update_check.
type UpdateCheckOut struct {
	Current   string    `json:"current"`
	Latest    string    `json:"latest"`
	Newer     bool      `json:"newer"`
	CheckedAt time.Time `json:"checked_at"`
}

// TaskResultOut is a task's last run.
type TaskResultOut struct {
	At      time.Time `json:"at"`
	Outcome string    `json:"outcome" doc:"ok, failed or skipped"`
	Message string    `json:"message"`
}

// ArchiveOut is one state archive.
type ArchiveOut struct {
	Name    string    `json:"name"`
	Size    int64     `json:"size"`
	Created time.Time `json:"created"`
}

// BackupStatusOut is the state backup part of system.maintenance.
type BackupStatusOut struct {
	PassphraseSet bool           `json:"passphrase_set"`
	DailyOn       bool           `json:"daily_on"`
	LocalOnly     bool           `json:"local_only" doc:"archives are stored only on this server (no remote target until M6)"`
	Directory     string         `json:"directory"`
	Archives      []ArchiveOut   `json:"archives"`
	Newest        *time.Time     `json:"newest,omitempty"`
	Stale         bool           `json:"stale" doc:"the newest archive is older than about 48 hours"`
	Last          *TaskResultOut `json:"last,omitempty"`
	NextRun       *time.Time     `json:"next_run,omitempty"`
}

// UpdateLastOut is the newest finished update.
type UpdateLastOut struct {
	From    string    `json:"from"`
	To      string    `json:"to"`
	Outcome string    `json:"outcome" doc:"succeeded or rolled_back"`
	At      time.Time `json:"at"`
	AuditID int64     `json:"audit_id,omitempty"`
}

// UpdateStatusOut is the update part of system.maintenance.
type UpdateStatusOut struct {
	Current       string         `json:"current"`
	CheckOn       bool           `json:"check_on"`
	Latest        string         `json:"latest,omitempty"`
	Newer         bool           `json:"newer"`
	CheckedAt     *time.Time     `json:"checked_at,omitempty"`
	LastCheck     *TaskResultOut `json:"last_check,omitempty"`
	Job           *UpdateJobOut  `json:"job,omitempty"`
	DeferredSince *time.Time     `json:"deferred_since,omitempty"`
	BlockedBy     string         `json:"blocked_by,omitempty"`
	Last          *UpdateLastOut `json:"last,omitempty"`
	StaleFile     bool           `json:"stale_file" doc:"DATA/update.json is addressed to another version and is ignored"`
	ReleasesURL   string         `json:"releases_url"`
	Writable      bool           `json:"self_update" doc:"this install can update itself (the binary is in DATA/bin)"`
}

// UpdateJobOut is the newest update job.
type UpdateJobOut struct {
	ID       int64      `json:"id"`
	State    string     `json:"state"`
	Error    string     `json:"error,omitempty"`
	Finished *time.Time `json:"finished_at,omitempty"`
}

// AttentionOut is one "needs attention" item for the Overview.
type AttentionOut struct {
	Code     string `json:"code"`
	Severity string `json:"severity" doc:"warning or info"`
	Text     string `json:"text"`
	Link     string `json:"link"`
}

// MaintenanceOut is system.maintenance.
type MaintenanceOut struct {
	Backup    BackupStatusOut `json:"backup"`
	Update    UpdateStatusOut `json:"update"`
	Attention []AttentionOut  `json:"attention"`
}

// ActionDeps is the work behind the actions, supplied by the server.
type ActionDeps struct {
	Status        func(ctx context.Context) (MaintenanceOut, error)
	SetPassphrase func(ctx context.Context, in SetPassphraseIn) (SetPassphraseOut, error)
	SetTask       func(ctx context.Context, task string, on bool) error
	RunNow        func(ctx context.Context) (int64, error)
	CheckUpdate   func(ctx context.Context) (UpdateCheckOut, error)
	StartUpdate   func(ctx context.Context, version string) (int64, error)
}

// RegisterActions adds system.maintenance, state.set_passphrase,
// housekeeping.set_task, housekeeping.run_now, system.update_check and system.update.
func RegisterActions(reg *actions.Registry, d ActionDeps) {
	actions.Register(reg, actions.Def[actions.None, MaintenanceOut]{
		Name: "system.maintenance", Summary: "State backups and self-update: the archives on this server, the update check, the newest update and the needs-attention items.",
		Risk: actions.RiskRead, Scope: actions.ScopeRead,
		Execute: func(ctx context.Context, _ actions.Call, _ actions.None) (MaintenanceOut, error) {
			return d.Status(ctx)
		},
	})
	actions.Register(reg, actions.Def[SetPassphraseIn, SetPassphraseOut]{
		Name: "state.set_passphrase", Summary: "Set or change the passphrase of the encrypted state archives. The server keeps only a public key; archives made before a change still need the passphrase they were made with.",
		Risk: actions.RiskMutate, Scope: actions.ScopeAdmin, Sensitive: true, SessionOnly: true,
		Target: func(SetPassphraseIn) string { return "state backup passphrase" },
		Execute: func(ctx context.Context, _ actions.Call, in SetPassphraseIn) (SetPassphraseOut, error) {
			return d.SetPassphrase(ctx, in)
		},
	})
	actions.Register(reg, actions.Def[SetTaskIn, TaskOut]{
		Name: "housekeeping.set_task", Summary: "Turn a daily housekeeping task (update_check, state_backup, shield_digest) on or off. Needs a fresh two-factor code from a signed-in session; tokens and MCP clients cannot.",
		Risk: actions.RiskMutate, Scope: actions.ScopeAdmin, Sensitive: true,
		Target: func(in SetTaskIn) string { return in.Task },
		Execute: func(ctx context.Context, _ actions.Call, in SetTaskIn) (TaskOut, error) {
			if err := d.SetTask(ctx, in.Task, in.On); err != nil {
				return TaskOut{}, err
			}
			return TaskOut{Task: in.Task, On: in.On}, nil
		},
	})
	actions.Register(reg, actions.Def[actions.None, QueuedOut]{
		Name: "housekeeping.run_now", Summary: "Run the daily housekeeping job now: the update check, the state backup, the certificate check, the disk cleanup and the image update check, each when turned on.",
		Risk: actions.RiskMutate, Scope: actions.ScopeAdmin,
		Target: func(actions.None) string { return "housekeeping" },
		Execute: func(ctx context.Context, _ actions.Call, _ actions.None) (QueuedOut, error) {
			id, err := d.RunNow(ctx)
			return QueuedOut{JobID: id}, err
		},
	})
	actions.Register(reg, actions.Def[actions.None, UpdateCheckOut]{
		Name: "system.update_check", Summary: "Check now for a newer signed release (one download of the release manifest and its signature).",
		Risk: actions.RiskMutate, Scope: actions.ScopeAdmin,
		Target: func(actions.None) string { return "update check" },
		Execute: func(ctx context.Context, _ actions.Call, _ actions.None) (UpdateCheckOut, error) {
			return d.CheckUpdate(ctx)
		},
	})
	actions.Register(reg, actions.Def[UpdateIn, QueuedOut]{
		Name: "system.update", Summary: "Update ServerDock to a newer signed release: it waits for running jobs, verifies the release, restarts into a trial and rolls back by itself if the trial fails. Apps keep running; the proxy is down for a few seconds.",
		Risk: actions.RiskMutate, Scope: actions.ScopeAdmin, Sensitive: true, SessionOnly: true,
		Target: func(in UpdateIn) string {
			if in.Version == "" {
				return "latest"
			}
			return in.Version
		},
		Execute: func(ctx context.Context, _ actions.Call, in UpdateIn) (QueuedOut, error) {
			id, err := d.StartUpdate(ctx, in.Version)
			return QueuedOut{JobID: id}, err
		},
	})
}

// StubDeps answers every action with empty results (tests, the OpenAPI golden).
func StubDeps() ActionDeps {
	return ActionDeps{
		Status: func(context.Context) (MaintenanceOut, error) { return MaintenanceOut{Attention: []AttentionOut{}}, nil },
		SetPassphrase: func(context.Context, SetPassphraseIn) (SetPassphraseOut, error) {
			return SetPassphraseOut{Warnings: []string{}}, nil
		},
		SetTask:     func(context.Context, string, bool) error { return nil },
		RunNow:      func(context.Context) (int64, error) { return 0, nil },
		CheckUpdate: func(context.Context) (UpdateCheckOut, error) { return UpdateCheckOut{}, nil },
		StartUpdate: func(context.Context, string) (int64, error) { return 0, nil },
	}
}
