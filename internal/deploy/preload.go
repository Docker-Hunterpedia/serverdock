package deploy

// The libraries a PostgreSQL database's start loads for its slow queries (plan 0064 A6). They
// are not stored: the command in the live deploy's snapshot says them, so what the next deploy
// loads is what runs. A list that is being tried reaches its own deploy alone, through the
// context of the request that queues it. A service with no live deploy (never deployed, a
// copy, moved away) has none.

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"strings"

	"github.com/Docker-Hunterpedia/serverdock/internal/store"
)

type preloadKey struct{ service int64 }

// WithPreload makes the deploys of this service that are queued under ctx load list, which
// may be empty, in place of the live deploy's.
func WithPreload(ctx context.Context, service int64, list string) context.Context {
	return context.WithValue(ctx, preloadKey{service}, list)
}

// PreloadFor is the list a deploy queued under ctx loads; live is the live deploy's.
func PreloadFor(ctx context.Context, service int64, live string) string {
	if list, ok := ctx.Value(preloadKey{service}).(string); ok {
		return list
	}
	return live
}

// LivePreload is the list the live version of the service was started with, read from its
// snapshot; empty: none of ServerDock's.
func LivePreload(ctx context.Context, q queryer, service int64) (string, error) {
	var raw sql.NullString
	err := q.QueryRowContext(ctx, `SELECT d.snapshot_json FROM services s JOIN deploys d ON d.id = s.active_deploy_id WHERE s.id = ?`, service).Scan(&raw)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	return preloadOf(raw.String), nil
}

// preloadOf is the list in a snapshot's command: ServerDock's own pair of settings, as argv
// writes them. A snapshot that cannot be read has none.
func preloadOf(snapshot string) string {
	var snap struct {
		Command []string `json:"command"`
	}
	if json.Unmarshal([]byte(snapshot), &snap) != nil {
		return ""
	}
	for i := 0; i+2 < len(snap.Command); i++ {
		if list, ok := strings.CutPrefix(snap.Command[i], "shared_preload_libraries="); ok && snap.Command[i+2] == "pg_stat_statements.track_utility=off" {
			return list
		}
	}
	return ""
}

// Unapplied names what of the service is saved and not in its live version: a redeploy would
// apply it.
func Unapplied(ctx context.Context, st *store.Store, service int64) ([]string, error) {
	f, err := loadFrozen(ctx, st.R, service)
	if err != nil {
		return nil, err
	}
	var active sql.NullString
	err = st.R.QueryRowContext(ctx, `SELECT d.snapshot_json FROM services s JOIN deploys d ON d.id = s.active_deploy_id WHERE s.id = ?`, service).Scan(&active)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return nil, err
	}
	return pendingChanges(f, active), nil
}
