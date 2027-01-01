package loads

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"strings"

	"github.com/Docker-Hunterpedia/serverdock/internal/actions"
)

// BeginIn is the input of loads.begin.
type BeginIn struct {
	Service string `json:"service" doc:"<project>/<service>"`
	Volume  string `json:"volume,omitempty" doc:"a volume of the app, to load files into; empty for a database"`
	Name    string `json:"name" doc:"the file's name, shown on the page"`
	Bytes   int64  `json:"bytes" doc:"the file's exact size"`
}

// Validate implements actions.Validator.
func (in BeginIn) Validate() error {
	if !strings.Contains(in.Service, "/") || len(in.Service) > 200 || len(in.Volume) > 128 || len(in.Name) > 1000 {
		return errors.New("service must look like <project>/<service>")
	}
	if in.Bytes < 1 || in.Bytes > MaxBytes {
		return errors.New("a file of 1 byte to 20 GB can be loaded")
	}
	return nil
}

// BeginOut is the output of loads.begin. The file is sent with PUT /api/v1/loads/{upload}.
type BeginOut struct {
	Upload string `json:"upload"`
}

// IDIn names one upload.
type IDIn struct {
	Upload string `json:"upload" doc:"the id loads.begin gave"`
}

// Validate implements actions.Validator.
func (in IDIn) Validate() error {
	if !validID(in.Upload) {
		return errors.New("upload is an upload's id")
	}
	return nil
}

// CancelOut is the output of loads.cancel.
type CancelOut struct {
	Cancelled bool `json:"cancelled"`
}

// GetIn is the input of loads.get.
type GetIn struct {
	Service string `json:"service" doc:"<project>/<service>"`
	Volume  string `json:"volume,omitempty" doc:"the volume, for loaded files; empty for a database"`
}

// Validate implements actions.Validator.
func (in GetIn) Validate() error {
	if !strings.Contains(in.Service, "/") || len(in.Service) > 200 || len(in.Volume) > 128 {
		return errors.New("service must look like <project>/<service>")
	}
	return nil
}

// View is the newest load of a database or a volume. The upload's id is not a secret: it is of
// use only to the session that began it.
type View struct {
	Upload  string `json:"upload"`
	State   string `json:"state" doc:"waiting, arriving, ready, running, done, incomplete or failed"`
	Stage   string `json:"stage,omitempty"`
	Name    string `json:"name"`
	Bytes   int64  `json:"bytes"`
	Format  string `json:"format,omitempty"`
	Message string `json:"message,omitempty"`
	// Mine: this session uploaded the file, so it can load or cancel it.
	Mine     bool            `json:"mine,omitempty"`
	Findings json.RawMessage `json:"findings,omitempty"`
	Result   json.RawMessage `json:"result,omitempty"`
	// Outside is what access from outside was before the load turned it off.
	Outside json.RawMessage `json:"outside,omitempty"`
	// Stopped are the apps the load stopped that are still stopped by it.
	Stopped json.RawMessage `json:"stopped,omitempty"`
	// PutBack is when the backup was taken that was put back since the load ended.
	PutBack string `json:"put_back,omitempty"`
	// Waiting: the new volume of the load is beside the one in use, not switched to.
	Waiting    bool   `json:"waiting,omitempty"`
	Job        int64  `json:"job,omitempty"`
	PreBackup  int64  `json:"pre_backup,omitempty"`
	CreatedAt  string `json:"created_at"`
	FinishedAt string `json:"finished_at,omitempty"`
}

// GetOut is the output of loads.get.
type GetOut struct {
	Load *View `json:"load,omitempty"`
}

// Volumes says whether files can be loaded into a volume of a service; nil: they cannot.
type Volumes func(ctx context.Context, service int64, volume string) error

// target resolves what a load is of. New data goes only to this server's apps so far.
func (s *Store) target(ctx context.Context, ref, volume string) (int64, error) {
	project, name, _ := strings.Cut(ref, "/")
	var id int64
	var server sql.NullString
	err := s.cfg.DB.R.QueryRowContext(ctx, `SELECT s.id, p.server_name FROM services s JOIN projects p ON p.id = s.project_id WHERE p.name = ? AND s.name = ?`, project, name).Scan(&id, &server)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, actions.NotFound("no such service")
	}
	if err != nil {
		return 0, err
	}
	if server.Valid {
		return 0, actions.Conflict("loading works for apps on this server only so far")
	}
	if volume == "" {
		var is bool
		if err := s.cfg.DB.R.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM databases WHERE service_id = ?)`, id).Scan(&is); err != nil {
			return 0, err
		}
		if !is {
			return 0, actions.InvalidInput("%s is not a managed database", ref)
		}
	}
	return id, nil
}

func userError(err error) error {
	var refused *Refused
	switch {
	case errors.As(err, &refused):
		return actions.InvalidInput("%s", refused.Msg)
	case errors.Is(err, ErrNotFound):
		return actions.NotFound("%s", err.Error())
	case errors.Is(err, ErrBusy), errors.Is(err, ErrState), errors.Is(err, ErrNoSpace):
		return actions.Conflict("%s", err.Error())
	}
	return err
}

// Register adds loads.begin, loads.cancel and loads.get.
func (s *Store) Register(r *actions.Registry, volumes Volumes) {
	actions.Register(r, actions.Def[BeginIn, BeginOut]{
		Name: "loads.begin", Summary: "Start the upload of a dump into a managed database, or of files into a volume. Nothing is changed until databases.load or volumes.load. One upload or load at a time on this server; a file not used within an hour is deleted.",
		Risk: actions.RiskMutate, Scope: actions.ScopeAdmin, Sensitive: true, SessionOnly: true,
		Target: func(in BeginIn) string { return in.Service },
		Execute: func(ctx context.Context, c actions.Call, in BeginIn) (BeginOut, error) {
			id, err := s.target(ctx, in.Service, in.Volume)
			if err != nil {
				return BeginOut{}, err
			}
			kind := Database
			if in.Volume != "" {
				kind = Volume
				if volumes == nil {
					return BeginOut{}, actions.Unavailable("loading files is not available on this server")
				}
				if err := volumes(ctx, id, in.Volume); err != nil {
					return BeginOut{}, err
				}
			}
			upload, err := s.Begin(ctx, Owner{User: c.Actor.ID(), Session: c.Actor.SessionID()}, id, kind, in.Volume, in.Name, in.Bytes)
			if err != nil {
				return BeginOut{}, userError(err)
			}
			return BeginOut{Upload: upload}, nil
		},
	})
	actions.Register(r, actions.Def[IDIn, CancelOut]{
		Name: "loads.cancel", Summary: "Cancel an upload that is not being loaded yet, and delete its file.",
		Risk: actions.RiskMutate, Scope: actions.ScopeAdmin, Sensitive: true, SessionOnly: true,
		Target: func(in IDIn) string { return "upload" },
		Execute: func(ctx context.Context, c actions.Call, in IDIn) (CancelOut, error) {
			if err := s.Cancel(ctx, Owner{User: c.Actor.ID(), Session: c.Actor.SessionID()}, in.Upload); err != nil {
				return CancelOut{}, userError(err)
			}
			return CancelOut{Cancelled: true}, nil
		},
	})
	actions.Register(r, actions.Def[GetIn, GetOut]{
		Name: "loads.get", Summary: "The newest load of a database or a volume: how far it is, what the first reading found, and how it ended.",
		Risk: actions.RiskRead, Scope: actions.ScopeAdmin, SessionOnly: true,
		Target: func(in GetIn) string { return in.Service },
		Execute: func(ctx context.Context, c actions.Call, in GetIn) (GetOut, error) {
			id, err := s.target(ctx, in.Service, in.Volume)
			if err != nil {
				return GetOut{}, err
			}
			kind := Database
			if in.Volume != "" {
				kind = Volume
			}
			l, err := s.Last(ctx, id, kind, in.Volume)
			if errors.Is(err, ErrNotFound) {
				return GetOut{}, nil
			}
			if err != nil {
				return GetOut{}, err
			}
			v := &View{Upload: l.ID, State: l.State, Stage: l.Stage, Name: l.Name, Bytes: l.Bytes, Format: l.Format, Message: l.Error,
				Mine:     l.CreatedBy == c.Actor.ID() && l.Session == c.Actor.SessionID(),
				Findings: l.Findings, Result: l.Result, Outside: l.Outside, Job: l.Job, PreBackup: l.PreBackup, CreatedAt: l.CreatedAt, FinishedAt: l.FinishedAt}
			if err := s.asOfNow(ctx, l, v); err != nil {
				return GetOut{}, err
			}
			return GetOut{Load: v}, nil
		},
	})
}

// asOfNow adds what a load left, as far as it is still so: the page does not repeat a
// warning that a person has dealt with.
func (s *Store) asOfNow(ctx context.Context, l Load, v *View) error {
	r := s.cfg.DB.R
	var stopped, still []struct {
		Service int64  `json:"service"`
		Ref     string `json:"ref"`
		Job     int64  `json:"job,omitempty"`
	}
	if len(l.Stopped) > 0 {
		if err := json.Unmarshal(l.Stopped, &stopped); err != nil {
			return err
		}
	}
	for _, a := range stopped {
		var is bool
		if err := r.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM services WHERE id = ? AND stopped_at IS NOT NULL AND (stop_job_id = ? OR ? = 0))`, a.Service, a.Job, a.Job).Scan(&is); err != nil {
			return err
		}
		if is {
			still = append(still, a)
		}
	}
	if len(still) > 0 {
		b, err := json.Marshal(still)
		if err != nil {
			return err
		}
		v.Stopped = b
	}
	if l.FinishedAt == "" {
		return nil
	}
	if l.Kind == Volume {
		return r.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM spare_volumes WHERE service_id = ? AND volume = ? AND reason = 'load' AND state = 'ready')`, l.Service, l.Volume).Scan(&v.Waiting)
	}
	err := r.QueryRowContext(ctx, `SELECT b.started_at FROM restores x JOIN backups b ON b.id = x.backup_id
		WHERE x.service_id = ? AND x.state = 'succeeded' AND x.started_at >= ? ORDER BY x.id DESC LIMIT 1`, l.Service, l.FinishedAt).Scan(&v.PutBack)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	return err
}
