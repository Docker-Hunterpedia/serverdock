package adopt

import (
	"context"
	"database/sql"
	"fmt"
	"path/filepath"
	"strings"

	"github.com/Docker-Hunterpedia/serverdock/internal/actions"
	"github.com/Docker-Hunterpedia/serverdock/internal/agent"
	"github.com/Docker-Hunterpedia/serverdock/internal/jobs"
)

// Plan 0044, D6: what the screens and the CLI show of the adoptions. Names, states and times
// only: no variable, no command, nothing read from a container.

// maxListed is how many adoptions are listed, the newest first.
const maxListed = 50

// ListIn is the input of adopt.list.
type ListIn struct {
	Project string `json:"project,omitempty" doc:"only the adoptions of this project name"`
}

// Validate implements actions.Validator.
func (in ListIn) Validate() error {
	if in.Project == "" {
		return nil
	}
	return projectName(in.Project)
}

// Listed is one adoption.
type Listed struct {
	ID      int64  `json:"id"`
	Project string `json:"project"`
	Source  string `json:"source" doc:"the Compose project's or the container's name"`
	State   string `json:"state" enum:"queued,creating,stopping,copying,starting,adopted,returning,returned,attention,closed"`
	Stage   string `json:"stage" doc:"the state in plain words, with how far it is"`
	Working bool   `json:"working" doc:"ServerDock is changing something now; look again"`
	Reason  string `json:"reason,omitempty" doc:"why it did not go on, or what the way back left"`

	LimitMin   int    `json:"limit_min"`
	CreatedAt  string `json:"created_at"`
	StoppedAt  string `json:"stopped_at,omitempty" doc:"when the first old container was stopped; going back returns to the data of this moment"`
	FinishedAt string `json:"finished_at,omitempty"`

	// ByHandFile is where the commands that start the old app without ServerDock are kept.
	ByHandFile string `json:"by_hand_file,omitempty" doc:"in attention: the file on the server with the commands that start the old app by hand"`

	Services []ListedService `json:"services"`
	// Actions are what a signed-in admin can do with it now.
	Actions []string `json:"actions" doc:"go_back, close"`
}

// ListedService is one old container and the service made of it.
type ListedService struct {
	Container  string `json:"container" doc:"the old container's name"`
	Service    string `json:"service,omitempty" doc:"<project>/<service>; absent once deleted"`
	Deployed   bool   `json:"deployed" doc:"the new service has a live version"`
	WasRunning bool   `json:"was_running"`
	Gone       bool   `json:"gone,omitempty" doc:"the old container was not there when the way back looked"`
}

// ListOut is the output of adopt.list.
type ListOut struct {
	Adoptions []Listed `json:"adoptions"`
}

func registerList(r *actions.Registry, d Deps) {
	actions.Register(r, actions.Def[ListIn, ListOut]{
		Name: "adopt.list", Summary: "List the adoptions of containers that ran already, newest first: the state and how far it is, times, the old containers' names, the new services and what a person can do now. No variables, commands or environment.",
		Risk: actions.RiskRead, Scope: actions.ScopeAdmin,
		Execute: func(ctx context.Context, _ actions.Call, in ListIn) (ListOut, error) {
			return list(ctx, d, in)
		},
	})
}

func list(ctx context.Context, d Deps, in ListIn) (ListOut, error) {
	out := ListOut{Adoptions: []Listed{}}
	rows, err := d.DB.R.QueryContext(ctx, `SELECT id, project_name, source_name, state, coalesce(reason, ''), limit_min, created_at, coalesce(stopped_at, ''), coalesce(finished_at, '')
		FROM adoptions WHERE ?1 = '' OR project_name = ?1 ORDER BY id DESC LIMIT ?2`, in.Project, maxListed)
	if err != nil {
		return out, err
	}
	defer rows.Close()
	for rows.Next() {
		a := Listed{Services: []ListedService{}, Actions: []string{}}
		if err := rows.Scan(&a.ID, &a.Project, &a.Source, &a.State, &a.Reason, &a.LimitMin, &a.CreatedAt, &a.StoppedAt, &a.FinishedAt); err != nil {
			return out, err
		}
		a.Source, a.Reason = agent.CleanText(a.Source, 128), agent.CleanText(a.Reason, 500)
		out.Adoptions = append(out.Adoptions, a)
	}
	if err := rows.Err(); err != nil {
		return out, err
	}
	rows.Close()
	for i := range out.Adoptions {
		a := &out.Adoptions[i]
		if a.Services, err = listedServices(ctx, d.DB.R, a.ID); err != nil {
			return out, err
		}
		if a.Stage, err = stage(ctx, d.DB.R, a); err != nil {
			return out, err
		}
		if a.State == jobs.AdoptionAttention {
			if a.ByHandFile, err = filepath.Abs(byHandPath(d.Data, a.ID)); err != nil {
				return out, err
			}
		}
		switch a.State {
		case jobs.AdoptionQueued, jobs.AdoptionCreating, jobs.AdoptionStopping, jobs.AdoptionCopying, jobs.AdoptionStarting:
			a.Working, a.Actions = true, []string{"go_back"}
		case jobs.AdoptionReturning:
			a.Working = true
		case jobs.AdoptionAdopted, jobs.AdoptionAttention:
			a.Actions = []string{"go_back", "close"}
		case jobs.AdoptionReturned:
			var open bool
			if err := d.DB.R.QueryRowContext(ctx, `SELECT `+goneOpen+` FROM adoptions WHERE id = ?`, a.ID).Scan(&open); err != nil {
				return out, err
			}
			if open {
				a.Actions = []string{"close"}
			}
		}
	}
	return out, nil
}

func listedServices(ctx context.Context, db *sql.DB, adoption int64) ([]ListedService, error) {
	rows, err := db.QueryContext(ctx, `SELECT c.container_name, coalesce(p.name || '/' || s.name, ''), s.active_deploy_id IS NOT NULL, c.was_running, c.gone
		FROM adoption_containers c LEFT JOIN services s ON s.id = c.service_id LEFT JOIN projects p ON p.id = s.project_id
		WHERE c.adoption_id = ? ORDER BY c.position`, adoption)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []ListedService{}
	for rows.Next() {
		var s ListedService
		if err := rows.Scan(&s.Container, &s.Service, &s.Deployed, &s.WasRunning, &s.Gone); err != nil {
			return nil, err
		}
		s.Container = agent.CleanText(s.Container, 128)
		out = append(out, s)
	}
	return out, rows.Err()
}

var stages = map[string]string{
	jobs.AdoptionQueued:    "Waiting to start",
	jobs.AdoptionCreating:  "Making the new volumes",
	jobs.AdoptionStopping:  "Stopping the old app",
	jobs.AdoptionCopying:   "Copying the data",
	jobs.AdoptionStarting:  "Starting the new app",
	jobs.AdoptionAdopted:   "The new app runs; the old containers are stopped and kept",
	jobs.AdoptionReturning: "Bringing the old app back",
	jobs.AdoptionReturned:  "The old app is back",
	jobs.AdoptionAttention: "Waits for you: the old app may be stopped",
	jobs.AdoptionClosed:    "Finished",
}

// stage is the state in words, with how far the two long steps are.
func stage(ctx context.Context, db *sql.DB, a *Listed) (string, error) {
	text := stages[a.State]
	switch a.State {
	case jobs.AdoptionCopying:
		var done, all int
		if err := db.QueryRowContext(ctx, `SELECT count(*) FILTER (WHERE state = 'checked'), count(*) FROM adoption_mounts WHERE adoption_id = ?`, a.ID).Scan(&done, &all); err != nil {
			return "", err
		}
		text = fmt.Sprintf("%s: %d of %d done", text, done, all)
	case jobs.AdoptionStarting:
		n := 0
		for _, s := range a.Services {
			if s.Deployed {
				n++
			}
		}
		text = fmt.Sprintf("%s: %d of %d services run", text, n, len(a.Services))
	case jobs.AdoptionReturned:
		var gone []string
		for _, s := range a.Services {
			if s.Gone && s.WasRunning {
				gone = append(gone, s.Container)
			}
		}
		if len(gone) > 0 {
			text = "The old app is not fully back, these containers are gone: " + strings.Join(gone, ", ")
		}
	}
	return text, nil
}
