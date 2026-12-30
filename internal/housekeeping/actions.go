package housekeeping

import (
	"context"
	"errors"
	"regexp"
	"strings"
	"sync"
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
	Task string `json:"task" doc:"update_check, state_backup, state_backup_upload or shield_digest"`
	On   bool   `json:"on"`
}

// Validate implements actions.Validator.
func (i SetTaskIn) Validate() error {
	if i.Task != TaskUpdateCheck && i.Task != TaskStateBackup && i.Task != TaskShieldDigest && i.Task != TaskStateBackupUpload {
		return errors.New("task must be update_check, state_backup, state_backup_upload or shield_digest")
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
	LocalOnly     bool           `json:"local_only" doc:"no verified copy off this server: the archives are stored only here"`
	Directory     string         `json:"directory"`
	Archives      []ArchiveOut   `json:"archives"`
	Newest        *time.Time     `json:"newest,omitempty"`
	Stale         bool           `json:"stale" doc:"the newest archive is older than about 48 hours"`
	Last          *TaskResultOut `json:"last,omitempty"`
	NextRun       *time.Time     `json:"next_run,omitempty"`
	// KeyFP names the current backup key (admin or session only; see RemoteOut).
	KeyFP  string     `json:"key_fp,omitempty" doc:"the first 16 hex characters of the SHA-256 of the stored backup public key; admin-scope tokens and signed-in sessions only"`
	Remote *RemoteOut `json:"remote,omitempty" doc:"the copies of state archives in the backup target chosen for them"`
}

// RemoteCopyOut is one copy of a state archive in the S3 target.
type RemoteCopyOut struct {
	Name         string    `json:"name"`
	UploadedAt   time.Time `json:"uploaded_at"`
	Size         int64     `json:"size"`
	KeptByBucket bool      `json:"kept_by_bucket,omitempty" doc:"the bucket's lock or lifecycle rule refused the delete: ServerDock no longer tries"`
	SHA256       string    `json:"sha256,omitempty" doc:"admin-scope tokens and signed-in sessions only"`
	KeyFP        string    `json:"key_fp,omitempty" doc:"which backup key (passphrase) opens this copy; admin-scope tokens and signed-in sessions only"`
}

// RemoteOut is the off-site part of the state backup status (plan 0020 D9). Counts and
// times are for every reader; the location, the last error and the per-copy details only
// for an admin-scope token or a signed-in session.
type RemoteOut struct {
	Enabled          bool            `json:"enabled" doc:"the switch: copy state backups to the S3 target (on by default)"`
	TargetConfigured bool            `json:"target_configured"`
	Strength         string          `json:"passphrase_strength" doc:"strong, weak or unknown: copies are only made for strong"`
	Copies           int             `json:"copies" doc:"verified copies in the current target"`
	Newest           *time.Time      `json:"newest,omitempty"`
	KeptByBucket     int             `json:"kept_by_bucket_count"`
	Location         string          `json:"location,omitempty" doc:"where the copies are (s3://bucket/prefix, or sftp://user@host:port/folder); admin-scope tokens and signed-in sessions only"`
	LastError        string          `json:"last_error,omitempty" doc:"why the newest copy failed; admin-scope tokens and signed-in sessions only"`
	Items            []RemoteCopyOut `json:"items,omitempty" doc:"the copies, newest first"`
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
	News          []string       `json:"news,omitempty" doc:"what is new in latest, from its signed news file; plain text"`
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
	Step     string     `json:"step,omitempty" doc:"how far a running update is, or where a failed one stopped: signature, download, jobs, backup, restart or checking"`
	Finished *time.Time `json:"finished_at,omitempty"`
}

// AttentionOut is one "needs attention" item for the Overview.
type AttentionOut struct {
	Code     string `json:"code"`
	Severity string `json:"severity" doc:"warning or info"`
	Text     string `json:"text"`
	Link     string `json:"link"`
	// DismissKey is set only on a notice (severity info): it names the instance, so a new
	// event shows again. A problem has none and cannot be hidden.
	DismissKey string `json:"dismiss_key,omitempty" doc:"set only on a notice (info); send it to attention.dismiss to hide that notice"`
}

// DismissIn is the input of attention.dismiss.
type DismissIn struct {
	Key   string `json:"key,omitempty" doc:"the dismiss_key of a notice that is shown now, or getting_started"`
	Clear bool   `json:"clear,omitempty" doc:"show every dismissed notice again, and the Getting started card"`
}

// Validate implements actions.Validator.
func (i DismissIn) Validate() error {
	switch {
	case i.Clear && i.Key != "":
		return errors.New("give a key or clear, not both")
	case !i.Clear && !ValidDismissKey(i.Key):
		return errors.New("key is not a valid notice key")
	}
	return nil
}

var dismissKeyRe = sync.OnceValue(func() *regexp.Regexp { return regexp.MustCompile(`^[a-z_]{1,40}(:[A-Za-z0-9._:+-]{1,80})*$`) })

// ValidDismissKey reports whether k looks like a notice key.
func ValidDismissKey(k string) bool { return len(k) <= 200 && dismissKeyRe().MatchString(k) }

// DismissOut is the result of attention.dismiss.
type DismissOut struct {
	Dismissed int `json:"dismissed" doc:"how many entries are in the dismissed list now"`
}

// SetupStepOut is one step of the Getting started checklist.
type SetupStepOut struct {
	ID   string `json:"id" doc:"first_service, panel_domain, s3_target, notification_channel or backup_passphrase"`
	Done bool   `json:"done"`
}

// SetupFactsOut are the few facts the checklist shows. Never a target's address, bucket,
// region or key.
type SetupFactsOut struct {
	Service      string `json:"service,omitempty" doc:"<project>/<service> of the first service"`
	ServiceState string `json:"service_state,omitempty"`
	Domain       string `json:"domain,omitempty"`
}

// SetupOut is the result of overview.setup.
type SetupOut struct {
	Hidden bool           `json:"hidden" doc:"the checklist was hidden"`
	Steps  []SetupStepOut `json:"steps"`
	Facts  *SetupFactsOut `json:"facts,omitempty"`
}

// MaintenanceOut is system.maintenance.
type MaintenanceOut struct {
	Backup    BackupStatusOut `json:"backup"`
	Update    UpdateStatusOut `json:"update"`
	Attention []AttentionOut  `json:"attention"`
}

// ActionDeps is the work behind the actions, supplied by the server.
type ActionDeps struct {
	// Status builds system.maintenance for the caller: who decides what the read-scope
	// split leaves out (the S3 location, the last error, the key fingerprints).
	Status        func(ctx context.Context, who actions.Actor) (MaintenanceOut, error)
	Dismiss       func(ctx context.Context, in DismissIn) (DismissOut, error)
	Setup         func(ctx context.Context) (SetupOut, error)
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
		Execute: func(ctx context.Context, c actions.Call, _ actions.None) (MaintenanceOut, error) {
			return d.Status(ctx, c.Actor)
		},
	})
	actions.Register(reg, actions.Def[DismissIn, DismissOut]{
		Name: "attention.dismiss", Summary: "Hide a notice (an info item of Needs attention) or the Getting started card, for every browser, or show them all again with clear. Problems cannot be hidden. Only a signed-in session can do this; tokens and MCP clients cannot.",
		Risk: actions.RiskMutate, Scope: actions.ScopeAdmin, SessionOnly: true,
		Target: func(in DismissIn) string {
			if in.Clear {
				return "all dismissed notices"
			}
			return in.Key
		},
		Execute: func(ctx context.Context, _ actions.Call, in DismissIn) (DismissOut, error) {
			return d.Dismiss(ctx, in)
		},
	})
	actions.Register(reg, actions.Def[actions.None, SetupOut]{
		Name: "overview.setup", Summary: "The Getting started checklist: which of five steps are done, and the first service and the panel domain. Never a backup target's address, bucket or keys. Only a signed-in session can read it.",
		Risk: actions.RiskRead, Scope: actions.ScopeRead, SessionOnly: true,
		Execute: func(ctx context.Context, _ actions.Call, _ actions.None) (SetupOut, error) {
			return d.Setup(ctx)
		},
	})
	actions.Register(reg, actions.Def[SetPassphraseIn, SetPassphraseOut]{
		Name: "state.set_passphrase", Summary: "Set or change the passphrase of the encrypted state archives. The server keeps only a public key; archives made before a change still need the passphrase they were made with. Asks for a two-factor code from the last 5 minutes.",
		Risk: actions.RiskMutate, Scope: actions.ScopeAdmin, Sensitive: true, SessionOnly: true, RecentCode: true,
		Target: func(SetPassphraseIn) string { return "state backup passphrase" },
		Execute: func(ctx context.Context, _ actions.Call, in SetPassphraseIn) (SetPassphraseOut, error) {
			return d.SetPassphrase(ctx, in)
		},
	})
	actions.Register(reg, actions.Def[SetTaskIn, TaskOut]{
		Name: "housekeeping.set_task", Summary: "Turn a daily housekeeping task (update_check, state_backup, shield_digest) or the copy of state backups to the S3 target (state_backup_upload) on or off. Needs a signed-in session; tokens and MCP clients cannot.",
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
		Status: func(context.Context, actions.Actor) (MaintenanceOut, error) {
			return MaintenanceOut{Attention: []AttentionOut{}}, nil
		},
		Dismiss: func(context.Context, DismissIn) (DismissOut, error) { return DismissOut{}, nil },
		Setup:   func(context.Context) (SetupOut, error) { return SetupOut{Steps: []SetupStepOut{}}, nil },
		SetPassphrase: func(context.Context, SetPassphraseIn) (SetPassphraseOut, error) {
			return SetPassphraseOut{Warnings: []string{}}, nil
		},
		SetTask:     func(context.Context, string, bool) error { return nil },
		RunNow:      func(context.Context) (int64, error) { return 0, nil },
		CheckUpdate: func(context.Context) (UpdateCheckOut, error) { return UpdateCheckOut{}, nil },
		StartUpdate: func(context.Context, string) (int64, error) { return 0, nil },
	}
}
