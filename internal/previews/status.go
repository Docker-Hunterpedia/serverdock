package previews

// Telling the provider where a preview stands (plan 0045, B6): one commit status per commit,
// sent after settle has committed. status_sent is written after the provider accepted it, so
// one that was lost is sent again by the next settle. A status that cannot be sent changes
// nothing about the preview.

import (
	"context"
	"database/sql"
	"fmt"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/agent"
	"github.com/Docker-Hunterpedia/serverdock/internal/sources/commitstatus"
)

const (
	statusContext = "ServerDock preview"
	statusBound   = 10 * time.Second
)

// reportSoon sends the preview's status without holding the caller.
func (p *Previews) reportSoon(id int64) {
	if p.Status == nil {
		return
	}
	p.sending.Add(1)
	go func() {
		defer p.sending.Done()
		p.report(context.Background(), id)
	}()
}

// report sends what the row says now, if the provider does not have it yet. One at a time,
// and the row is read inside, so an older state never follows a newer one.
func (p *Previews) report(ctx context.Context, id int64) {
	p.statusMu.Lock()
	defer p.statusMu.Unlock()
	ctx, cancel := context.WithTimeout(ctx, statusBound)
	defer cancel()
	var state, reason, code, head, approved, base, sent, failed, ref string
	var fork bool
	var number int
	var project, installation, credential, maxOpen sql.NullInt64
	var st commitstatus.Status
	err := p.DB.R.QueryRowContext(ctx, `SELECT v.state, ifnull(v.reason, ''), ifnull(v.reason_code, ''), v.head_sha, ifnull(v.approved_sha, ''), v.fork, v.head_ref, v.number, v.base_project,
		v.project_id, v.provider, v.status_host, v.status_repo, v.status_installation, ifnull(v.status_sent, ''), ifnull(v.status_error, ''), s.status_credential_id, s.max_open
		FROM previews v LEFT JOIN projects b ON b.name = v.base_project LEFT JOIN preview_settings s ON s.project_id = b.id WHERE v.id = ?`, id).
		Scan(&state, &reason, &code, &head, &approved, &fork, &ref, &number, &base, &project, &st.Provider, &st.Host, &st.Repo, &installation, &sent, &failed, &credential, &maxOpen)
	if err != nil {
		return
	}
	// A provider without a way to send has no statuses: GitLab and Gitea want a token.
	if st.Provider != "github" && !credential.Valid {
		return
	}
	st.SHA = head
	// Anyone who may see the repository reads a status: only fixed sentences go, never the
	// row's reason, which can name other addresses and servers.
	switch state {
	case "waiting":
		st.State, st.Description = commitstatus.Pending, "Waiting for approval in ServerDock"
	case "limit":
		var open int64
		if err := p.DB.R.QueryRowContext(ctx, `SELECT COUNT(*) FROM previews WHERE base_project = ? AND project_id IS NOT NULL`, base).Scan(&open); err != nil {
			return
		}
		st.State, st.Description = commitstatus.Failure, "The server holds the most previews it can"
		if open >= maxOpen.Int64 {
			st.Description = fmt.Sprintf("%d of %d previews are open", open, maxOpen.Int64)
		}
	case "creating":
		st.State, st.Description = commitstatus.Pending, "The preview is being made"
	case "active":
		st.State, st.Description = commitstatus.Success, "Preview is ready"
	case "failed":
		st.State, st.Description = commitstatus.Failure, "The preview could not be made: see ServerDock"
		if code == codeStepFailed {
			st.Description = reason
		}
	default:
		return
	}
	if fork && approved != "" && state != "waiting" && state != "limit" {
		st.SHA = approved
	}
	key := st.SHA + ":" + state
	if key == sent {
		if failed != "" {
			p.recordStatus(ctx, id, key, "") // the provider has what the row says
		}
		return
	}
	// GitLab makes a pipeline on the ref a status names, protected like the ref. A fork's
	// branch name is a stranger's and can be that of a protected branch here: a fork's
	// status names the merge request's own ref.
	if fork {
		ref = fmt.Sprintf("refs/merge-requests/%d/head", number)
	}
	st.Context, st.Ref = statusContext, ref
	if project.Valid {
		var name string
		if err := p.DB.R.QueryRowContext(ctx, `SELECT d.name FROM domains d JOIN services s ON s.id = d.service_id
			WHERE s.project_id = ? AND d.kind = 'app' ORDER BY s.id, d.id LIMIT 1`, project.Int64).Scan(&name); err == nil {
			st.URL = "https://" + name
		}
	}
	if err := p.Status(ctx, credential.Int64, installation.Int64, st); err != nil {
		why := agent.CleanText(err.Error(), 200)
		p.log().Warn("a preview's commit status could not be sent", "preview", id, "state", state, "err", why)
		p.recordStatus(ctx, id, sent, why)
		return
	}
	p.recordStatus(ctx, id, key, "")
}

// recordStatus writes what the provider has and why it has nothing newer. It outlives the
// send's bound, so that a provider that never answers is recorded too.
func (p *Previews) recordStatus(ctx context.Context, id int64, sent, why string) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), statusBound)
	defer cancel()
	if err := p.DB.WriteTx(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `UPDATE previews SET status_sent = NULLIF(?, ''), status_error = NULLIF(?, '') WHERE id = ?`, sent, why, id)
		return err
	}); err != nil {
		p.log().Warn("a preview's commit status could not be recorded", "preview", id, "err", agent.CleanText(err.Error(), 200))
	}
}
