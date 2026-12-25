package github

import (
	"context"

	"github.com/Docker-Hunterpedia/serverdock/internal/sources/webhook"
)

// pull turns a verified pull_request delivery into one previews.event for each project that
// has previews of that repository through that installation (plan 0045). It writes nothing
// and takes no place of the quota pushes use: previews.event records the delivery, under a
// quota of its own, with the preview's row.
func (a *App) pull(ctx context.Context, actor, delivery string, body []byte) ([]webhook.Call, error) {
	p, ok, err := webhook.ReadGitHubPull(body)
	if err != nil || !ok {
		return nil, err
	}
	rows, err := a.DB.R.QueryContext(ctx, `SELECT j.name FROM preview_settings x JOIN projects j ON j.id = x.project_id
		WHERE x.provider = 'github' AND x.github_repo = ? AND x.github_installation = ? ORDER BY j.name`, p.Repo, p.Installation)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	ids := webhook.DeliveryIDs(delivery, body)
	var calls []webhook.Call
	for rows.Next() {
		var project string
		if err := rows.Scan(&project); err != nil {
			return nil, err
		}
		call, err := webhook.PullCall(actor, project, "github", p, ids)
		if err != nil {
			return nil, err
		}
		calls = append(calls, call)
	}
	return calls, rows.Err()
}
