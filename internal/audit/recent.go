package audit

import (
	"context"
	"slices"
	"time"
)

// Recent are the times, newest first and at most limit of them, of the calls of the
// actions that the log holds since `since`: one for each intent row and each denied row.
// The log is read from its newest row back and no further than `since`, so it costs what
// was written since then, not what the log holds.
func (l *Logger) Recent(ctx context.Context, since time.Time, limit int, actions ...string) ([]time.Time, error) {
	rows, err := l.st.R.QueryContext(ctx, `SELECT ts, action, phase FROM audit_log ORDER BY id DESC`)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []time.Time
	for len(out) < limit && rows.Next() {
		var ts, action, phase string
		if err := rows.Scan(&ts, &action, &phase); err != nil {
			return nil, err
		}
		at, err := time.Parse(time.RFC3339Nano, ts)
		if err != nil {
			return nil, err
		}
		if at.Before(since) {
			break
		}
		if phase != PhaseOutcome && slices.Contains(actions, action) {
			out = append(out, at)
		}
	}
	return out, rows.Err()
}
