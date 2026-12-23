package notify

import (
	"context"
	"database/sql"
	"encoding/json"
	"slices"
)

// AlsoCover adds project added to every channel that lists project listed (plan 0039: a new
// environment alerts where its production does), in the caller's transaction. covered are the
// channels that have it now; full are those that cannot name one more.
func AlsoCover(ctx context.Context, tx *sql.Tx, listed, added int64) (covered, full []string, err error) {
	rows, err := tx.QueryContext(ctx, `SELECT id, name, projects_json FROM notify_channels WHERE projects_json IS NOT NULL ORDER BY name`)
	if err != nil {
		return nil, nil, err
	}
	defer rows.Close()
	type channel struct {
		id        int64
		name, raw string
	}
	var all []channel
	for rows.Next() {
		var c channel
		if err := rows.Scan(&c.id, &c.name, &c.raw); err != nil {
			return nil, nil, err
		}
		all = append(all, c)
	}
	if err := rows.Err(); err != nil {
		return nil, nil, err
	}
	rows.Close()
	change := map[int64][]int64{}
	for _, c := range all {
		var ids []int64
		if json.Unmarshal([]byte(c.raw), &ids) != nil || !slices.Contains(ids, listed) {
			continue // a list that cannot be read gets every alert already
		}
		// Deleted projects stay in the stored list but do not count against the limit.
		live, _, err := liveProjects(ctx, tx, sql.NullString{String: c.raw, Valid: true})
		if err != nil {
			return nil, nil, err
		}
		if len(live) >= maxProjects {
			full = append(full, c.name)
			continue
		}
		live = append(live, added)
		slices.Sort(live)
		change[c.id], covered = live, append(covered, c.name)
	}
	for id, ids := range change {
		raw, err := json.Marshal(ids)
		if err != nil {
			return nil, nil, err
		}
		if _, err := tx.ExecContext(ctx, `UPDATE notify_channels SET projects_json = ? WHERE id = ?`, string(raw), id); err != nil {
			return nil, nil, err
		}
	}
	return covered, full, nil
}
