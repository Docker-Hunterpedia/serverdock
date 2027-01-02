package deploy

// The proof that pushes deploy an app (plan 0066 E1): git_sources.push_proven_at. The
// database ends it with a change of the source or the webhook (migration 0045), a restore
// ends it, and so does a long absence, here.

import (
	"context"
	"database/sql"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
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

// signsOfLife are times that only the running server writes. Console commands on a stopped
// server (reset-login, servers add and revoke, rekey-master) write the audit log and end
// jobs, so neither of those counts.
var signsOfLife = []string{
	`SELECT strftime('%Y-%m-%dT%H:%M:%SZ', MAX(ts), 'unixepoch') FROM metrics_10m`,
	`SELECT MAX(enqueued_at) FROM jobs`,
	`SELECT MAX(started_at) FROM jobs`,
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

// staleProofs is the file in the data directory that says a start could not end the proofs.
const staleProofs = "push-proofs-stale"

// EndStaleProofs ends every proof when ServerDock was away for more than 24 hours, or when
// that cannot be told. It runs once a start, before the start writes anything else, and in
// one transaction: a start that is killed leaves the old sign of life or no proof.
//
// A start that cannot write that leaves a file in data, because it goes on to write fresh
// signs of life: the next start that can write ends every proof, whatever the signs say.
func EndStaleProofs(ctx context.Context, db *store.Store, data string, now time.Time) error {
	mark := filepath.Join(data, staleProofs)
	_, serr := os.Lstat(mark)
	due := !errors.Is(serr, fs.ErrNotExist)
	err := db.WriteTx(ctx, func(tx *sql.Tx) error {
		if !due {
			last, err := lastSign(ctx, tx)
			if err == nil && now.Sub(last) <= awayAfter && last.Sub(now) <= clockAhead {
				return nil
			}
		}
		_, err := tx.ExecContext(ctx, `UPDATE git_sources SET push_proven_at = NULL WHERE push_proven_at IS NOT NULL`)
		return err
	})
	switch {
	case err != nil:
		return errors.Join(err, os.WriteFile(mark, nil, 0o600))
	case due:
		return os.Remove(mark)
	}
	return nil
}
