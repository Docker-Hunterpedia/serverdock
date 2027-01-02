package deploy

// The proof that pushes deploy an app (plan 0066 E1): git_sources.push_proven_at. The
// database ends it with a change of the source or the webhook (migration 0045), a restore
// ends it, and so does a long absence, here.

import (
	"context"
	"database/sql"
	"errors"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/store"
)

const (
	// proofFor is how long a proof counts. A domain of a Git server that expired can be
	// taken over without the webhook's secret.
	proofFor = 30 * 24 * time.Hour
	// awayAfter is the absence that ends every proof, and clockAhead how far in the future
	// the last sign of life may be before the clock is not believed.
	awayAfter  = 24 * time.Hour
	clockAhead = 10 * time.Minute
)

// signsOfLife are the times a running ServerDock writes all the time.
var signsOfLife = []string{
	`SELECT strftime('%Y-%m-%dT%H:%M:%SZ', MAX(ts), 'unixepoch') FROM metrics_10m`,
	`SELECT MAX(enqueued_at) FROM jobs`,
	`SELECT MAX(started_at) FROM jobs`,
	`SELECT MAX(finished_at) FROM jobs`,
	`SELECT MAX(ts) FROM audit_log`,
}

func lastSign(ctx context.Context, tx *sql.Tx) (time.Time, error) {
	var last time.Time
	for _, q := range signsOfLife {
		var s sql.NullString
		if err := tx.QueryRowContext(ctx, q).Scan(&s); err != nil {
			return last, err
		}
		if !s.Valid {
			continue
		}
		t, err := time.Parse(time.RFC3339Nano, s.String)
		if err != nil {
			return last, err
		}
		if t.After(last) {
			last = t
		}
	}
	if last.IsZero() {
		return last, errors.New("no time")
	}
	return last, nil
}

// EndStaleProofs ends every proof when ServerDock was away for more than 24 hours, or when
// that cannot be told. It runs once a start, before the start writes anything else, and in
// one transaction: a start that is killed leaves the old sign of life or no proof.
func EndStaleProofs(ctx context.Context, db *store.Store, now time.Time) error {
	return db.WriteTx(ctx, func(tx *sql.Tx) error {
		last, err := lastSign(ctx, tx)
		if err == nil && now.Sub(last) <= awayAfter && last.Sub(now) <= clockAhead {
			return nil
		}
		_, err = tx.ExecContext(ctx, `UPDATE git_sources SET push_proven_at = NULL WHERE push_proven_at IS NOT NULL`)
		return err
	})
}
