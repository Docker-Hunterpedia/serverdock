package previews

// Telling the provider where a preview stands (plan 0045, B6): one commit status per commit,
// sent after settle has committed. status_sent is written after the provider accepted it, so
// one that was lost is sent again by the next settle. A status that cannot be sent changes
// nothing about the preview.

import (
	"context"
	"database/sql"
	"fmt"
	"strings"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/agent"
	"github.com/Docker-Hunterpedia/serverdock/internal/sources/commitstatus"
)

const (
	statusContext = "ServerDock preview"
	statusBound   = 10 * time.Second
)

// retryDelays are the waits before a status that could not be sent is tried again: six
// tries, then it waits for the next change, start or daily run. Nothing runs while nothing
// is unsent.
var retryDelays = [...]time.Duration{time.Minute, 5 * time.Minute, 30 * time.Minute, time.Hour, time.Hour, time.Hour}

type unsentStatus struct {
	key   string
	tries int
}

func (p *Previews) serverContext() context.Context {
	if p.Ctx != nil {
		return p.Ctx
	}
	return context.Background()
}

// reportSoon sends the preview's status without holding the caller. A preview that already
// waits its turn is not queued twice: the row is read when the turn comes, so a provider
// that hangs is not asked once for every job that ended.
func (p *Previews) reportSoon(id int64) {
	if p.Status == nil {
		return
	}
	p.retryMu.Lock()
	defer p.retryMu.Unlock()
	if p.waiting[id] {
		return
	}
	if p.waiting == nil {
		p.waiting = map[int64]bool{}
	}
	p.waiting[id] = true
	p.sending.Add(1)
	go func() {
		defer p.sending.Done()
		p.report(p.serverContext(), id)
	}()
}

// retry keeps what reportSoon's last send left: key is the status that could not be sent,
// empty when the preview has none.
func (p *Previews) retry(id int64, key string) {
	p.retryMu.Lock()
	defer p.retryMu.Unlock()
	u := p.unsent[id]
	switch {
	case key == "" || (u != nil && u.key == key && u.tries >= len(retryDelays)):
		delete(p.unsent, id)
	case u == nil || u.key != key:
		if p.unsent == nil {
			p.unsent = map[int64]*unsentStatus{}
		}
		p.unsent[id] = &unsentStatus{key: key}
	}
	p.armLocked()
}

// armLocked keeps the one timer armed exactly while something is unsent.
func (p *Previews) armLocked() {
	if len(p.unsent) == 0 {
		if p.stop != nil {
			p.stop()
			p.stop = nil
		}
		return
	}
	tries := len(retryDelays) - 1
	for _, u := range p.unsent {
		tries = min(tries, u.tries)
	}
	due := p.now().Add(retryDelays[tries])
	if p.stop != nil {
		if !due.Before(p.due) {
			return
		}
		p.stop() // a new failure does not wait out another's long wait
	}
	p.due = due
	after := p.after
	if after == nil {
		after = func(d time.Duration, f func()) func() bool { return time.AfterFunc(d, f).Stop }
	}
	p.stop = after(retryDelays[tries], p.retryUnsent)
}

func (p *Previews) retryUnsent() {
	p.retryMu.Lock()
	p.stop = nil
	var ids []int64
	if p.serverContext().Err() == nil {
		for id, u := range p.unsent {
			u.tries++
			ids = append(ids, id)
		}
	}
	p.retryMu.Unlock()
	for _, id := range ids {
		p.reportSoon(id)
	}
}

// report sends what the row says now, if the provider does not have it yet. One at a time,
// and the row is read inside, so an older state never follows a newer one.
func (p *Previews) report(ctx context.Context, id int64) {
	p.statusMu.Lock()
	defer p.statusMu.Unlock()
	p.retryMu.Lock()
	delete(p.waiting, id) // a later change asks again
	p.retryMu.Unlock()
	if ctx.Err() != nil {
		return // the server stops
	}
	server, unsent := ctx, ""
	defer func() { p.retry(id, unsent) }()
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
	case "removing", "closed":
		// The pull request is still open: the last status must not offer a dead address.
		if (code != reasonAge && code != reasonRemoved && code != reasonRestored) || strings.HasSuffix(sent, ":removed") {
			return
		}
		st.State, st.Description = commitstatus.Failure, "The preview was removed"
		if strings.HasSuffix(sent, ":active") {
			st.State = commitstatus.Success
		}
		state, project.Valid = "removed", false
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
		if server.Err() != nil {
			return
		}
		unsent = key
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
