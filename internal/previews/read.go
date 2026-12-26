package previews

// The Compose file of a preview (plan 0045, B8): the preview_read job. It reads the file at
// the wanted commit and keeps it sealed on the preview's row, for the comparison
// (diff.go). Nothing of a fork is fetched before its commit is approved.

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/Docker-Hunterpedia/serverdock/internal/actions"
	"github.com/Docker-Hunterpedia/serverdock/internal/agent"
	"github.com/Docker-Hunterpedia/serverdock/internal/compose"
	"github.com/Docker-Hunterpedia/serverdock/internal/deploy"
	"github.com/Docker-Hunterpedia/serverdock/internal/jobs"
	"github.com/Docker-Hunterpedia/serverdock/internal/sources/webhook"
)

func (p *Previews) read(ctx context.Context, _ actions.Call, j jobs.Job) error {
	if p.ReadFile == nil || p.Box == nil {
		return errors.New("reading a Compose file is not wired on this server")
	}
	var step jobs.PreviewStep
	if err := json.Unmarshal(j.Payload, &step); err != nil {
		return errors.New("the job names no preview")
	}
	var in deploy.PreviewRead
	var number int
	var provider, head, headRef, approved string
	var forks bool
	var installation, credential sql.NullInt64
	err := p.DB.R.QueryRowContext(ctx, `SELECT v.number, v.provider, v.head_sha, v.head_ref, ifnull(v.approved_sha, ''), v.fork, s.forks, b.id,
			ifnull(pr.server_name, ifnull(s.server_name, '')), s.repo_url, ifnull(s.github_repo, ''), s.github_installation, s.credential_id, ifnull(s.compose_path, '')
		FROM previews v JOIN projects b ON b.name = v.base_project JOIN preview_settings s ON s.project_id = b.id LEFT JOIN projects pr ON pr.id = v.project_id
		WHERE v.id = ? AND v.state NOT IN ('closed', 'removing') AND s.enabled = 1`, step.Preview).
		Scan(&number, &provider, &head, &headRef, &approved, &in.Fork, &forks, &in.Base, &in.Server, &in.Repo, &in.GitHubRepo, &installation, &credential, &in.Path)
	if errors.Is(err, sql.ErrNoRows) {
		return errors.New("the preview is not there any more")
	}
	if err != nil {
		return errors.New("the preview could not be read")
	}
	want := head
	if in.Fork {
		want = approved
		// Asked again here: what a stranger wrote is fetched only as approved.
		if !forks || in.Server == "" || approved != step.Commit {
			return errors.New("nothing of a fork is read before its commit is approved")
		}
	}
	if in.Path == "" || want != step.Commit {
		return nil // nothing to read, or another commit is wanted now: settle queues anew
	}
	in.Commit = step.Commit
	if in.Ref, err = pullRef(in.Fork, provider, headRef, number); err != nil {
		return err
	}
	if !in.Fork {
		in.Installation, in.Credential = installation.Int64, credential.Int64
		if installation.Int64 == 0 && credential.Int64 == 0 {
			if in.Credential, err = p.sourceCredential(ctx, in.Base, in.Repo); err != nil {
				return errors.New("the preview could not be read")
			}
		}
	}
	data, found, err := p.ReadFile(ctx, in)
	switch {
	case err != nil && strings.Contains(err.Error(), "is over 64 KiB"):
		return errors.New("the Compose file is over 64 KiB: then press Rebuild")
	case err != nil && (strings.Contains(err.Error(), "is not a plain file") || strings.Contains(err.Error(), "has a link or a file where")):
		return errors.New("the Compose path is not a plain file (a folder or a link): then press Rebuild")
	case err != nil:
		// What the builder said can quote the repository.
		p.log().Warn("a preview's Compose file could not be read", "preview", step.Preview, "err", agent.CleanText(err.Error(), 200))
		return errors.New("it could not be fetched from the repository: see the log of ServerDock, then press Rebuild")
	case !found:
		return errors.New("the commit has no file at the Compose path of the preview settings: then press Rebuild")
	}
	// A file too large to read is refused here, outside any transaction, and never kept:
	// settle reads what is kept while every other write waits.
	if err := compose.CheckBounds(data); err != nil {
		return fmt.Errorf("%w: then press Rebuild", err)
	}
	sealed, err := p.Box.Seal(composeAAD(step.Preview), data)
	if err != nil {
		return errors.New("the file could not be sealed")
	}
	// Only while the row still waits for this commit.
	if err := p.DB.WriteTx(context.WithoutCancel(ctx), func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `UPDATE previews SET read_sha = ?1, compose_file = ?2
			WHERE id = ?3 AND state NOT IN ('closed', 'removing') AND CASE WHEN fork THEN approved_sha ELSE head_sha END = ?1
			AND EXISTS (SELECT 1 FROM preview_settings s JOIN projects b ON b.id = s.project_id WHERE b.name = previews.base_project AND s.compose_path = ?4 AND s.repo_url = ?5)`,
			step.Commit, sealed, step.Preview, in.Path, in.Repo)
		return err
	}); err != nil {
		return errors.New("the file could not be recorded")
	}
	return nil
}

// sourceCredential is the git token the base project fetches this repository with, 0 none.
func (p *Previews) sourceCredential(ctx context.Context, base int64, repo string) (int64, error) {
	rows, err := p.DB.R.QueryContext(ctx, `SELECT g.repo_url, g.credential_id FROM git_sources g JOIN services s ON s.id = g.service_id
		WHERE s.project_id = ? AND g.kind = 'git' AND g.credential_id IS NOT NULL ORDER BY s.name`, base)
	if err != nil {
		return 0, err
	}
	defer rows.Close()
	for rows.Next() {
		var url string
		var id int64
		if err := rows.Scan(&url, &id); err != nil {
			return 0, err
		}
		if webhook.RepoKey(url) == webhook.RepoKey(repo) {
			return id, nil
		}
	}
	return 0, rows.Err()
}
