package previews

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strconv"
	"strings"

	"github.com/Docker-Hunterpedia/serverdock/internal/actions"
	"github.com/Docker-Hunterpedia/serverdock/internal/agent"
	"github.com/Docker-Hunterpedia/serverdock/internal/build"
)

// The previews as a person sees them, and what he asks of one: the list, the approval of a
// fork's commit, and Rebuild (plan 0045, "Who may do what"). Each writes only the row;
// Settle does the work.

// maxListed bounds previews.list.
const maxListed = 200

// ListIn narrows previews.list to one project.
type ListIn struct {
	Project string `json:"project,omitempty"`
}

// Validate implements actions.Validator.
func (in ListIn) Validate() error {
	if in.Project == "" {
		return nil
	}
	return validProject(in.Project)
}

// PreviewOut is one preview. It holds no variable, log or setting.
type PreviewOut struct {
	Project string `json:"project" doc:"the project that is copied"`
	Number  int    `json:"number" doc:"the pull or merge request"`
	State   string `json:"state" doc:"waiting, limit, creating, active, failed, removing or closed"`
	// ReasonCode says how a removing or closed preview ended, or step_failed.
	ReasonCode string `json:"reason_code,omitempty"`
	Reason     string `json:"reason,omitempty"`
	// StatusError: why the provider does not know where the preview stands.
	StatusError string `json:"status_error,omitempty" doc:"why the last commit status could not be sent"`
	Fork        bool   `json:"fork" doc:"from a fork or a bot: each commit needs an approval"`
	Branch      string `json:"branch" doc:"written by whoever opened the pull request"`
	Commit      string `json:"commit" doc:"the newest commit"`
	Approved    string `json:"approved_commit,omitempty"`
	// NeedsApproval: the newest commit of a fork waits for one.
	NeedsApproval bool     `json:"needs_approval"`
	Applied       string   `json:"applied_commit,omitempty" doc:"the commit the preview's settings were made from"`
	Preview       string   `json:"preview,omitempty" doc:"the preview's own project"`
	Addresses     []string `json:"addresses"`
	Server        string   `json:"server,omitempty" doc:"the server the preview is on, or will be made on; empty: this one"`
	// BehindLogin: every address asks for a login.
	BehindLogin bool `json:"behind_login"`
	// LoginPending: a changed login has not reached the proxy.
	LoginPending bool   `json:"login_pending,omitempty"`
	ExpiresAt    string `json:"expires_at"`
	CreatedAt    string `json:"created_at"`
	ClosedAt     string `json:"closed_at,omitempty"`
}

// ListOut is what previews.list answers.
type ListOut struct {
	Previews []PreviewOut `json:"previews"`
}

const previewColumns = `v.base_project, v.number, v.state, ifnull(v.reason_code, ''), ifnull(v.reason, ''), v.fork, v.head_ref, v.head_sha,
	ifnull(v.approved_sha, ''), ifnull(v.applied_sha, ''), ifnull(p.name, ''), ifnull(v.project_id, 0), v.expires_at, v.created_at, ifnull(v.closed_at, ''),
	ifnull(v.status_error, ''),
	CASE WHEN v.project_id IS NOT NULL THEN ifnull(p.server_name, '')
		ELSE ifnull((SELECT x.server_name FROM preview_settings x JOIN projects b ON b.id = x.project_id WHERE b.name = v.base_project), '') END, v.login_pending`

// readPreviews answers the rows of where, the open ones first, then the last changed.
func readPreviews(ctx context.Context, q querier, where string, args ...any) ([]PreviewOut, error) {
	rows, err := q.QueryContext(ctx, `SELECT `+previewColumns+` FROM previews v LEFT JOIN projects p ON p.id = v.project_id
		`+where+` ORDER BY v.state = 'closed', v.updated_at DESC, v.id DESC LIMIT `+strconv.Itoa(maxListed), args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []PreviewOut{}
	var projects []int64
	var unsent []bool // a login the proxy does not have yet
	for rows.Next() {
		var p PreviewOut
		var project, pending int64
		if err := rows.Scan(&p.Project, &p.Number, &p.State, &p.ReasonCode, &p.Reason, &p.Fork, &p.Branch, &p.Commit,
			&p.Approved, &p.Applied, &p.Preview, &project, &p.ExpiresAt, &p.CreatedAt, &p.ClosedAt, &p.StatusError, &p.Server, &pending); err != nil {
			return nil, err
		}
		p.Branch = agent.CleanText(p.Branch, 255)
		p.Reason = agent.CleanText(p.Reason, 500)           // it can quote names and errors
		p.StatusError = agent.CleanText(p.StatusError, 200) // it can quote the provider
		p.NeedsApproval = p.Fork && p.Approved != p.Commit && p.State != "closed" && p.State != "removing"
		p.Addresses = []string{}
		out, projects, unsent = append(out, p), append(projects, project), append(unsent, pending > 0)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	rows.Close()
	for i, project := range projects {
		if project == 0 {
			continue
		}
		if err := addresses(ctx, q, project, &out[i]); err != nil {
			return nil, err
		}
		out[i].LoginPending = out[i].BehindLogin && unsent[i]
		out[i].BehindLogin = out[i].BehindLogin && !unsent[i]
	}
	return out, nil
}

func addresses(ctx context.Context, q querier, project int64, p *PreviewOut) error {
	rows, err := q.QueryContext(ctx, `SELECT d.name, EXISTS (SELECT 1 FROM site_logins l WHERE l.service_id = s.id)
		FROM domains d JOIN services s ON s.id = d.service_id WHERE s.project_id = ? ORDER BY d.name`, project)
	if err != nil {
		return err
	}
	defer rows.Close()
	behind := true
	for rows.Next() {
		var name string
		var login bool
		if err := rows.Scan(&name, &login); err != nil {
			return err
		}
		p.Addresses, behind = append(p.Addresses, name), behind && login
	}
	p.BehindLogin = behind && len(p.Addresses) > 0
	return rows.Err()
}

func (d Deps) list(ctx context.Context, in ListIn) (ListOut, error) {
	where, args := "", []any{}
	if in.Project != "" {
		where, args = "WHERE v.base_project = ?", []any{in.Project}
	}
	out, err := readPreviews(ctx, d.DB.R, where, args...)
	return ListOut{Previews: out}, err
}

// NumberIn names one preview by its project and pull request.
type NumberIn struct {
	Project string `json:"project"`
	Number  int    `json:"number"`
}

// Validate implements actions.Validator.
func (in NumberIn) Validate() error {
	if err := validProject(in.Project); err != nil {
		return err
	}
	if in.Number < 1 || in.Number > 999999999 {
		return errors.New("number: the pull request's number")
	}
	return nil
}

// name is the preview as it is called and typed.
func (in NumberIn) name() string { return fmt.Sprintf("%s-pr-%d", in.Project, in.Number) }

// ApproveIn names one commit of a fork's preview.
type ApproveIn struct {
	Project string `json:"project"`
	Number  int    `json:"number"`
	SHA     string `json:"sha" doc:"the commit that was looked at; refused when it is no longer the newest"`
}

// Validate implements actions.Validator.
func (in ApproveIn) Validate() error {
	if err := (NumberIn{in.Project, in.Number}).Validate(); err != nil {
		return err
	}
	if build.ValidCommit(in.SHA) != nil || in.SHA != strings.ToLower(in.SHA) {
		return errors.New("sha: the whole commit, 40 characters")
	}
	return nil
}

// row is what approve, rebuild and remove read of a preview and its project's settings.
type row struct {
	id                                  int64
	base, state, reason, head, approved string
	fork, hasProject, hasRead           bool
	enabled, forks                      bool
	server, baseDomain                  string
	maxAgeDays                          int
}

func (in NumberIn) read(ctx context.Context, tx *sql.Tx) (row, error) {
	var r row
	err := tx.QueryRowContext(ctx, `SELECT v.id, v.base_project, v.state, ifnull(v.reason_code, ''), v.head_sha, ifnull(v.approved_sha, ''), v.fork,
		v.project_id IS NOT NULL, v.read_sha IS NOT NULL, ifnull(x.enabled, 0), ifnull(x.forks, 0), ifnull(x.server_name, ''), ifnull(x.base_domain, ''), ifnull(x.max_age_days, 0)
		FROM previews v LEFT JOIN projects b ON b.name = v.base_project LEFT JOIN preview_settings x ON x.project_id = b.id
		WHERE v.base_project = ? AND v.number = ?`, in.Project, in.Number).
		Scan(&r.id, &r.base, &r.state, &r.reason, &r.head, &r.approved, &r.fork, &r.hasProject, &r.hasRead,
			&r.enabled, &r.forks, &r.server, &r.baseDomain, &r.maxAgeDays)
	if errors.Is(err, sql.ErrNoRows) {
		return r, actions.NotFound("%s has no preview of pull request %d", in.Project, in.Number)
	}
	return r, err
}

// change runs fn on the preview's row in a write transaction, moves the preview on and
// answers it.
func (d Deps) change(ctx context.Context, in NumberIn, fn func(*sql.Tx, row) error) (PreviewOut, error) {
	var id int64
	err := d.DB.WriteTx(ctx, func(tx *sql.Tx) error {
		r, err := in.read(ctx, tx)
		if err != nil {
			return err
		}
		id = r.id
		return fn(tx, r)
	})
	if err != nil {
		return PreviewOut{}, err
	}
	// After the commit. A failure leaves the row; Settle runs again at a start and daily.
	if d.Settle != nil {
		if err := d.Settle(context.WithoutCancel(ctx), id); err != nil {
			d.log().Warn("a preview could not be moved on", "preview", id, "err", agent.CleanText(err.Error(), 200))
		}
	}
	out, err := readPreviews(ctx, d.DB.R, "WHERE v.id = ?", id)
	if err != nil || len(out) == 0 {
		return PreviewOut{}, cmpErr(err, errors.New("previews: the row is gone"))
	}
	return out[0], nil
}

// usable: the settings still allow this preview to be built. Forks can be switched off
// after its row was made.
func (r row) usable() error {
	switch {
	case !r.enabled:
		return actions.Conflict("previews are switched off for %s", r.base)
	case r.fork && !r.forks:
		return actions.Conflict("previews of forks are switched off for %s", r.base)
	}
	return nil
}

// approve allows one commit of a fork or bot. The server and the cookie rule are asked
// again: both may have changed since the settings were saved.
func (d Deps) approve(ctx context.Context, actor actions.Actor, in ApproveIn) (PreviewOut, error) {
	user, err := strconv.ParseInt(actor.ID(), 10, 64)
	if err != nil {
		return PreviewOut{}, actions.Unavailable("who is signed in could not be read")
	}
	var panelID string
	if d.PanelDockerID != nil {
		panelID, _ = d.PanelDockerID(ctx) // empty refuses the server
	}
	return d.change(ctx, NumberIn{in.Project, in.Number}, func(tx *sql.Tx, r row) error {
		switch {
		case !r.fork:
			return actions.Conflict("this preview is of a branch of the project's own repository: it needs no approval")
		case r.state == "removing" && r.reason == reasonReopened:
			return actions.Conflict("the earlier preview is still being removed: approve when that is done")
		case r.state == "closed" || r.state == "removing":
			return actions.Conflict("this preview is %s: reopen the pull request first", r.state)
		case r.head != in.SHA:
			return actions.Conflict("there is a newer commit, %.7s: look at it and approve that one", r.head)
		}
		if err := r.usable(); err != nil {
			return err
		}
		if _, err := checkServer(ctx, tx, r.server, panelID, true); err != nil {
			return err
		}
		if shared, err := SharedSite(ctx, tx, r.baseDomain); err != nil {
			return err
		} else if shared != "" {
			return actions.Conflict("previews of forks need a domain of their own: %s now shares it with %s", r.baseDomain, shared)
		}
		now := d.stamp()
		// The same commit again changes nothing that Settle looks at.
		_, err := tx.ExecContext(ctx, `UPDATE previews SET approved_sha = ?1, approved_by = ?2, approved_at = ?3, updated_at = ?3,
			retries = CASE WHEN approved_sha = ?1 THEN retries ELSE 0 END,
			reason = CASE WHEN approved_sha = ?1 THEN reason END,
			state = CASE WHEN approved_sha = ?1 AND state <> 'waiting' THEN state ELSE 'creating' END
			WHERE id = ?4`, in.SHA, user, now, r.id)
		return err
	})
}

// rebuild makes the preview's commit again: what was applied is forgotten. It also brings
// back one that ended by age or by the button, not one closed at the provider.
func (d Deps) rebuild(ctx context.Context, in NumberIn) (PreviewOut, error) {
	return d.change(ctx, in, func(tx *sql.Tx, r row) error {
		if err := r.usable(); err != nil {
			return err
		}
		now := d.stamp()
		expires := d.now().UTC().AddDate(0, 0, r.maxAgeDays).Format(timeLayout)
		if r.state == "closed" || r.state == "removing" {
			switch r.reason {
			case reasonAge, reasonRemoved, reasonRestored:
			case reasonReopened:
				return nil // it starts again already
			default:
				return actions.Conflict("this pull request was closed: reopen it first")
			}
		}
		if r.state == "removing" {
			_, err := tx.ExecContext(ctx, `UPDATE previews SET reason_code = ?, expires_at = ?, updated_at = ? WHERE id = ?`, reasonReopened, expires, now, r.id)
			return err
		}
		state := "creating"
		if r.fork && (r.state == "closed" || r.approved != r.head) {
			switch {
			case r.state == "closed":
				state = "waiting"
				// An approval does not come back with the preview.
				if !r.hasProject {
					if _, err := tx.ExecContext(ctx, `UPDATE previews SET approved_sha = NULL, approved_by = NULL, approved_at = NULL WHERE id = ?`, r.id); err != nil {
						return err
					}
				}
			case r.approved == "":
				return actions.Conflict("approve the commit first")
			default:
				state = "waiting" // the approved one is made again; the newer one still waits
			}
		}
		if r.state != "closed" {
			expires = "" // age counts from the last push
		}
		_, err := tx.ExecContext(ctx, `UPDATE previews SET state = ?1, reason_code = NULL, reason = NULL, closed_at = NULL, applied_sha = NULL, applied_at = NULL,
			read_sha = NULL, compose_file = NULL, retries = 0, expires_at = CASE WHEN ?2 = '' THEN expires_at ELSE ?2 END, updated_at = ?3 WHERE id = ?4`, state, expires, now, r.id)
		return err
	})
}
