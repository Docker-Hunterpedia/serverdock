package deploy

import (
	"context"
	"database/sql"
	"errors"
	"slices"
	"strings"

	"github.com/Docker-Hunterpedia/serverdock/internal/actions"
	"github.com/Docker-Hunterpedia/serverdock/internal/policy"
)

// Card positions on the canvas of a project (plan 0051 D1): shared by everyone who sees the
// project, and only layout. A service with no row is placed by the page.

const (
	maxPositions = 100
	maxCoord     = 10000
)

// CardPosition is where one service's card stands.
type CardPosition struct {
	Service string `json:"service" doc:"the service's name, without its project"`
	X       int    `json:"x"`
	Y       int    `json:"y"`
}

// LayoutSetIn is the input of projects.layout_set.
type LayoutSetIn struct {
	Project   string         `json:"project" doc:"the project's name"`
	Positions []CardPosition `json:"positions,omitempty" doc:"at most 100; each coordinate is kept within -10000 and 10000"`
	Arrange   bool           `json:"arrange,omitempty" doc:"forget every position of the project, so the cards are arranged again"`
}

// Validate implements actions.Validator.
func (in LayoutSetIn) Validate() error {
	if err := policy.ValidateName(in.Project); err != nil {
		return err
	}
	if len(in.Positions) > maxPositions {
		return errors.New("at most 100 positions at a time")
	}
	if in.Arrange == (len(in.Positions) > 0) {
		return errors.New("give either positions or arrange")
	}
	for _, p := range in.Positions {
		if err := policy.ValidateName(p.Service); err != nil {
			return err
		}
	}
	return nil
}

// LayoutSetOut is the output of projects.layout_set.
type LayoutSetOut struct {
	Project string `json:"project"`
	Saved   int    `json:"saved" doc:"how many positions were kept"`
}

func clampCoord(v int) int { return max(-maxCoord, min(maxCoord, v)) }

func (e *envActions) layoutSet(ctx context.Context, in LayoutSetIn) (LayoutSetOut, error) {
	out := LayoutSetOut{Project: in.Project}
	tx, err := e.DB.W.BeginTx(ctx, nil)
	if err != nil {
		return out, e.fail(err, "layout_set")
	}
	defer func() { _ = tx.Rollback() }()
	var project int64
	err = tx.QueryRowContext(ctx, `SELECT id FROM projects WHERE name = ?`, in.Project).Scan(&project)
	if errors.Is(err, sql.ErrNoRows) {
		return out, actions.NotFound("no project %s", in.Project)
	}
	if err != nil {
		return out, e.fail(err, "layout_set")
	}
	if in.Arrange {
		if _, err := tx.ExecContext(ctx, `DELETE FROM service_positions WHERE service_id IN (SELECT id FROM services WHERE project_id = ?)`, project); err != nil {
			return out, e.fail(err, "layout_set")
		}
	}
	for _, p := range in.Positions {
		// Only services of this project: a name that is not one of them saves nothing.
		r, err := tx.ExecContext(ctx, `INSERT INTO service_positions(service_id, x, y)
			SELECT id, ?, ? FROM services WHERE project_id = ? AND name = ?
			ON CONFLICT(service_id) DO UPDATE SET x = excluded.x, y = excluded.y`,
			clampCoord(p.X), clampCoord(p.Y), project, p.Service)
		if err != nil {
			return out, e.fail(err, "layout_set")
		}
		n, _ := r.RowsAffected()
		if n == 0 {
			return LayoutSetOut{}, actions.NotFound("no service %s/%s", in.Project, p.Service)
		}
		out.Saved++
	}
	if err := tx.Commit(); err != nil {
		return LayoutSetOut{}, e.fail(err, "layout_set")
	}
	return out, nil
}

func (e *envActions) positions(ctx context.Context, project int64) ([]CardPosition, error) {
	rows, err := e.DB.R.QueryContext(ctx, `SELECT s.name, p.x, p.y FROM service_positions p JOIN services s ON s.id = p.service_id WHERE s.project_id = ?`, project)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []CardPosition{}
	for rows.Next() {
		var p CardPosition
		if err := rows.Scan(&p.Service, &p.X, &p.Y); err != nil {
			return nil, err
		}
		out = append(out, p)
	}
	slices.SortFunc(out, func(a, b CardPosition) int { return strings.Compare(a.Service, b.Service) })
	return out, rows.Err()
}
