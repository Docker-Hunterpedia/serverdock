package restore

import (
	"context"
	"errors"

	"github.com/Docker-Hunterpedia/serverdock/internal/actions"
)

// The actions of the restore page. Administrators with a signed-in session only: no API
// token, no MCP, no webhook, no member.
const (
	ActionSources     = "state.restore_sources"
	ActionStatus      = "state.restore_status"
	ActionUploadBegin = "state.upload_begin"
	ActionTry         = "state.restore_try"
	ActionRestore     = "state.restore"
	ActionBack        = "state.restore_back"
)

// NoIn is the input of an action that takes none.
type NoIn struct{}

// Validate implements actions.Validator.
func (NoIn) Validate() error { return nil }

// StatusIn asks for the status.
type StatusIn struct {
	Outside bool `json:"outside,omitempty" doc:"also ask Docker which apps run outside the restored state"`
}

// Validate implements actions.Validator.
func (StatusIn) Validate() error { return nil }

// UploadBeginIn announces a file.
type UploadBeginIn struct {
	Size int64 `json:"size" doc:"the file's size in bytes, at most 512 MiB"`
}

// Validate implements actions.Validator.
func (in UploadBeginIn) Validate() error {
	if in.Size < 1 || in.Size > MaxUpload {
		return errors.New("a backup file has at most 512 MiB")
	}
	return nil
}

// UploadBeginOut is where to send it.
type UploadBeginOut struct {
	ID string `json:"id" doc:"send the file with PUT /api/v1/state-archive/{id}"`
}

// TryOut names the practice run.
type TryOut struct {
	ID string `json:"id"`
}

// RestoreOut names the job.
type RestoreOut struct {
	Job int64 `json:"job"`
}

// Register adds the restore actions.
func Register(reg *actions.Registry, w *Web) {
	actions.Register(reg, actions.Def[NoIn, Sources]{
		Name: ActionSources, Summary: "List the state backups that can be restored: the copies in storage and on this server.",
		Risk: actions.RiskRead, Scope: actions.ScopeAdmin, SessionOnly: true,
		Execute: func(ctx context.Context, _ actions.Call, _ NoIn) (Sources, error) { return w.Sources(ctx) },
	})
	actions.Register(reg, actions.Def[StatusIn, Status]{
		Name: ActionStatus, Summary: "The restore page's state: your practice run, the running restore, the last one, what going back would return to, and apps that run outside the restored state.",
		Risk: actions.RiskRead, Scope: actions.ScopeAdmin, SessionOnly: true,
		Execute: func(ctx context.Context, c actions.Call, in StatusIn) (Status, error) {
			return w.Status(ctx, c.Actor.SessionID(), in.Outside)
		},
	})
	actions.Register(reg, actions.Def[UploadBeginIn, UploadBeginOut]{
		Name: ActionUploadBegin, Summary: "Announce a state backup file that is uploaded next with PUT /api/v1/state-archive/{id}.",
		Risk: actions.RiskMutate, Scope: actions.ScopeAdmin, Sensitive: true, SessionOnly: true,
		Target: func(UploadBeginIn) string { return "state backup upload" },
		Execute: func(_ context.Context, c actions.Call, in UploadBeginIn) (UploadBeginOut, error) {
			id, err := w.UploadBegin(c.Actor.SessionID(), in.Size)
			return UploadBeginOut{ID: id}, err
		},
	})
	actions.Register(reg, actions.Def[TryIn, TryOut]{
		Name: ActionTry, Summary: "Try a state backup first: open it on a copy, check it and compare it with today. Changes nothing. The result is read with state.restore_status.",
		Risk: actions.RiskMutate, Scope: actions.ScopeAdmin, Sensitive: true, SessionOnly: true,
		Target: func(in TryIn) string { return in.Source },
		Execute: func(_ context.Context, c actions.Call, in TryIn) (TryOut, error) {
			id, err := w.Try(c.Actor.SessionID(), in)
			return TryOut{ID: id}, err
		},
	})
	for _, a := range []struct {
		name, summary string
		back          bool
	}{
		{ActionRestore, "Restore ServerDock's own state from a backup that was tried. ServerDock restarts. Takes the typed name, a one-time code each time and the passphrase.", false},
		{ActionBack, "Go back to the state from before the last restore, which was tried first. ServerDock restarts. Takes the typed name and a one-time code.", true},
	} {
		actions.Register(reg, actions.Def[RestoreIn, RestoreOut]{
			Name: a.name, Summary: a.summary,
			Risk: actions.RiskDestructive, Scope: actions.ScopeAdmin, SessionOnly: true, OwnCode: true,
			// The typed name is what the person confirms; Restore compares it with this server's.
			Target: func(in RestoreIn) string { return in.Name },
			Execute: func(ctx context.Context, c actions.Call, in RestoreIn) (RestoreOut, error) {
				job, err := w.Restore(ctx, c.Actor.SessionID(), c.Actor.ID(), in, a.back)
				return RestoreOut{Job: job}, err
			},
		})
	}
}
