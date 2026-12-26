package previews

import (
	"context"
	"database/sql"
	"errors"
	"fmt"

	"github.com/Docker-Hunterpedia/serverdock/internal/actions"
	"github.com/Docker-Hunterpedia/serverdock/internal/compose"
)

// previews.compose_diff: what the Compose file at a preview's commit changes (plan 0045).
// It reads the file that was already fetched for the preview, sealed on its row. Nothing is
// fetched, built or queued here, so of a fork's commit that nobody approved there is
// nothing to read, and the answer says so.

// Why there is nothing to compare.
const (
	DiffNoFile      = "no_compose_file" // the project's previews use no Compose file
	DiffClosed      = "closed"
	DiffNotApproved = "not_approved"
	DiffNotRead     = "not_read"
	DiffUnreadable  = "unreadable"
	DiffRefused     = "refused"
)

var diffMessages = map[string]string{
	DiffNoFile:      "the previews of this project use no Compose file",
	DiffClosed:      "this preview is closed, and its copy of the file is gone",
	DiffNotApproved: "nothing of a fork is fetched before its commit is approved: look at the change at your Git host",
	DiffNotRead:     "the Compose file of this preview has not been read yet",
	DiffUnreadable:  "the stored copy of the Compose file cannot be read: press Rebuild",
	DiffRefused:     "the Compose file is refused or too large, so there is nothing to compare: the places are listed",
}

// ComposeDiffOut is what previews.compose_diff answers.
type ComposeDiffOut struct {
	Project string `json:"project"`
	Number  int    `json:"number"`
	Commit  string `json:"commit,omitempty" doc:"the commit the compared file is from"`
	// Stale: the pull request has a newer commit.
	Stale     bool              `json:"stale,omitempty"`
	Available bool              `json:"available"`
	Reason    string            `json:"reason,omitempty" doc:"when not available: no_compose_file, closed, not_approved, not_read, unreadable or refused"`
	Message   string            `json:"message,omitempty"`
	Refused   []string          `json:"refused,omitempty" doc:"of a refused file: the places in it, without what stands there"`
	Diff      *compose.DiffView `json:"diff,omitempty"`
}

// composeAAD is what previews.compose_file of a preview is sealed under.
func composeAAD(id int64) string { return fmt.Sprintf("previews/%d/compose_file", id) }

func (o ComposeDiffOut) no(reason string) (ComposeDiffOut, error) {
	o.Reason, o.Message = reason, diffMessages[reason]
	return o, nil
}

// readCommit is the audit row's: the commit of the file that is compared.
func (d Deps) readCommit(in NumberIn) map[string]any {
	var sha string
	if d.DB.R.QueryRow(`SELECT ifnull(read_sha, '') FROM previews WHERE base_project = ? AND number = ?`, in.Project, in.Number).Scan(&sha) != nil || sha == "" {
		return nil
	}
	return map[string]any{"commit": sha}
}

func (d Deps) composeDiff(ctx context.Context, reg *actions.Registry, c actions.Call, in NumberIn) (ComposeDiffOut, error) {
	out := ComposeDiffOut{Project: in.Project, Number: in.Number}
	if d.Box == nil {
		return out, actions.Unavailable("the master key is not available")
	}
	var id int64
	var state, head, read, path string
	var fork bool
	var sealed []byte
	err := d.DB.R.QueryRowContext(ctx, `SELECT v.id, v.state, v.head_sha, v.fork, ifnull(v.read_sha, ''), v.compose_file, ifnull(x.compose_path, '')
		FROM previews v LEFT JOIN projects b ON b.name = v.base_project LEFT JOIN preview_settings x ON x.project_id = b.id
		WHERE v.base_project = ? AND v.number = ?`, in.Project, in.Number).Scan(&id, &state, &head, &fork, &read, &sealed, &path)
	if errors.Is(err, sql.ErrNoRows) {
		return out, actions.NotFound("%s has no preview of pull request %d", in.Project, in.Number)
	}
	if err != nil {
		return out, err
	}
	switch {
	case state == "closed" || state == "removing":
		return out.no(DiffClosed)
	case path == "":
		return out.no(DiffNoFile)
	case read == "" && fork:
		var approved string
		if err := d.DB.R.QueryRowContext(ctx, `SELECT ifnull(approved_sha, '') FROM previews WHERE id = ?`, id).Scan(&approved); err != nil {
			return out, err
		}
		if approved != head {
			return out.no(DiffNotApproved)
		}
		return out.no(DiffNotRead)
	case read == "":
		return out.no(DiffNotRead)
	}
	out.Commit, out.Stale = read, read != head
	file, err := d.Box.Open(composeAAD(id), sealed)
	if err != nil {
		return out.no(DiffUnreadable)
	}
	view, refused, err := compose.Review(ctx, compose.Deps{Registry: reg, DB: d.DB, Box: d.Box}, c, in.Project, file)
	if err != nil {
		return out, err
	}
	if view == nil {
		out.Refused = refused
		return out.no(DiffRefused)
	}
	out.Available, out.Diff = true, view
	return out, nil
}
