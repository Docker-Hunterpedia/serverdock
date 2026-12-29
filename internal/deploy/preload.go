package deploy

// The libraries a PostgreSQL database's start loads for its slow queries (plan 0064 A6).
// databases.slow_queries holds only what a deploy of the database has started with. A list
// that is being tried reaches its own deploy alone, through the context of the request that
// queues it: no other deploy can carry it, and a restart of ServerDock loses it.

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
// may be empty, in place of the stored one.
func WithPreload(ctx context.Context, service int64, list string) context.Context {
	return context.WithValue(ctx, preloadKey{service}, list)
}

// PreloadFor is the list a deploy queued under ctx loads.
func PreloadFor(ctx context.Context, service int64, stored string) string {
	if list, ok := ctx.Value(preloadKey{service}).(string); ok {
		return list
	}
	return stored
}

// LivePreload is the list the live version of the service was started with, read from its
// snapshot; empty: none of ServerDock's.
func LivePreload(ctx context.Context, q queryer, service int64) (string, error) {
	var raw sql.NullString
	err := q.QueryRowContext(ctx, `SELECT d.snapshot_json FROM services s JOIN deploys d ON d.id = s.active_deploy_id WHERE s.id = ?`, service).Scan(&raw)
	if errors.Is(err, sql.ErrNoRows) || err == nil && !raw.Valid {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	var snap struct {
		Command []string `json:"command"`
	}
	if err := json.Unmarshal([]byte(raw.String), &snap); err != nil {
		return "", errors.New("the live deploy's snapshot cannot be read")
	}
	// ServerDock's own pair of settings, as argv writes them.
	for i := 0; i+2 < len(snap.Command); i++ {
		if list, ok := strings.CutPrefix(snap.Command[i], "shared_preload_libraries="); ok && snap.Command[i+2] == "pg_stat_statements.track_utility=off" {
			return list, nil
		}
	}
	return "", nil
}

// Unapplied names what of the service is saved and not in its live version, leaving the
// libraries of slow queries out: a redeploy would apply it.
func Unapplied(ctx context.Context, st *store.Store, service int64) ([]string, error) {
	live, err := LivePreload(ctx, st.R, service)
	if err != nil {
		return nil, err
	}
	f, err := loadFrozen(WithPreload(ctx, service, live), st.R, service)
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
