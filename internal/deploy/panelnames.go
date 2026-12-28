package deploy

import (
	"context"
	"database/sql"
	"errors"
	"net/netip"
	"slices"
	"strings"

	"github.com/Docker-Hunterpedia/serverdock/internal/auth"
	"github.com/Docker-Hunterpedia/serverdock/internal/domains"
	"github.com/Docker-Hunterpedia/serverdock/internal/jobs"
	"github.com/Docker-Hunterpedia/serverdock/internal/store"
)

// A browser keeps the cookie of a name the panel was reached by, and sends it to whatever gets
// that name next: an app under a wildcard, or one given exactly that name (plan 0041). So the
// sessions end when the panel leaves a name.

const (
	// metaPanelLeft is the kept session ("": none): the panel left a name and the proxy has
	// not yet committed the change, so people can still sign in at the old name.
	metaPanelLeft = "panel_left_name"
	// metaPanelHosts are the --panel-host names of the last start.
	metaPanelHosts = "panel_hosts_seen"
)

// endSessionsTx signs people out. The cookies are the session and the pending second step; API
// tokens are never sent by a browser on its own. The session keep stays ("": none does). The
// jobs those sessions queued are cancelled (jc may be nil); run after once the commit is done.
func endSessionsTx(ctx context.Context, tx *sql.Tx, keep string, jc auth.JobCanceller) (after func(), err error) {
	var runs []func()
	after = func() {
		for _, f := range runs {
			f()
		}
	}
	if jc != nil {
		ids, err := sessionsButTx(ctx, tx, keep)
		if err != nil {
			return after, err
		}
		for chunk := range slices.Chunk(ids, jobs.MaxSessionsPerCancel) {
			f, err := jc.CancelSessionJobsTx(ctx, tx, chunk, auth.SessionRevokedJobReason)
			if err != nil {
				return after, err
			}
			runs = append(runs, f)
		}
	}
	// Plan 0047: their browsers get no more push messages.
	if _, err := tx.ExecContext(ctx, `DELETE FROM push_subscriptions WHERE session_ref IN (SELECT public_id FROM sessions WHERE public_id <> ?)`, keep); err != nil {
		return after, err
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM sessions WHERE public_id <> ?`, keep); err != nil {
		return after, err
	}
	_, err = tx.ExecContext(ctx, `DELETE FROM auth_pending`)
	return after, err
}

func sessionsButTx(ctx context.Context, tx *sql.Tx, keep string) ([]string, error) {
	rows, err := tx.QueryContext(ctx, `SELECT public_id FROM sessions WHERE public_id <> ?`, keep)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var ids []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		ids = append(ids, id)
	}
	return ids, rows.Err()
}

// dropDevicesTx deletes every push subscription made on a name the panel has left, whatever its
// session (plan 0047): the app that may get the name owns the browser's service worker.
func dropDevicesTx(ctx context.Context, tx *sql.Tx, name string) error {
	for _, host := range []string{name, name + "."} {
		origin := "https://" + host
		if _, err := tx.ExecContext(ctx, `DELETE FROM push_subscriptions WHERE origin = ? OR instr(origin, ?) = 1`, origin, origin+":"); err != nil {
			return err
		}
	}
	return nil
}

func metaTx(ctx context.Context, tx *sql.Tx, key string) (value string, ok bool, err error) {
	err = tx.QueryRowContext(ctx, `SELECT value FROM meta WHERE key = ?`, key).Scan(&value)
	if errors.Is(err, sql.ErrNoRows) {
		return "", false, nil
	}
	return value, err == nil, err
}

func setMetaTx(ctx context.Context, tx *sql.Tx, key, value string) error {
	_, err := tx.ExecContext(ctx, `INSERT INTO meta(key, value) VALUES (?, ?) ON CONFLICT(key) DO UPDATE SET value = excluded.value`, key, value)
	return err
}

// endLateSessions runs once the proxy has committed the stored panel name: the sessions made
// while it may still have answered the old one end now. No time is compared (a clock that was
// set back would hide them): all go but the one that was kept.
func endLateSessions(ctx context.Context, db *store.Store, jc auth.JobCanceller) (kept string, ended bool, err error) {
	var keep string
	err = db.R.QueryRowContext(ctx, `SELECT value FROM meta WHERE key = ?`, metaPanelLeft).Scan(&keep)
	if errors.Is(err, sql.ErrNoRows) {
		return "", false, nil
	}
	if err != nil {
		return "", false, err
	}
	after := func() {}
	err = db.WriteTx(ctx, func(tx *sql.Tx) error {
		keep, ok, err := metaTx(ctx, tx, metaPanelLeft)
		if err != nil || !ok {
			return err
		}
		if after, err = endSessionsTx(ctx, tx, keep, jc); err != nil {
			return err
		}
		kept, ended = keep, true
		_, err = tx.ExecContext(ctx, `DELETE FROM meta WHERE key = ?`, metaPanelLeft)
		return err
	})
	if err == nil {
		after()
	}
	return kept, ended && err == nil, err
}

// endSessionsForDroppedHosts is the same rule for a --panel-host that is gone since the last
// start. An IP address is left out: no app can be given it.
func endSessionsForDroppedHosts(ctx context.Context, db *store.Store, hosts []string, jc auth.JobCanceller) (ended bool, err error) {
	var now []string
	for _, h := range hosts {
		k, ok := domains.NormaliseHost(h)
		if !ok {
			n, err := domains.ParseName(h) // a --panel-host may be written in Unicode
			k, ok = n.ASCII, err == nil
		}
		if _, err := netip.ParseAddr(strings.Trim(k, "[]")); ok && err != nil {
			now = append(now, k)
		}
	}
	slices.Sort(now)
	after := func() {}
	err = db.WriteTx(ctx, func(tx *sql.Tx) error {
		before, _, err := metaTx(ctx, tx, metaPanelHosts)
		if err != nil {
			return err
		}
		var panel string
		if err := tx.QueryRowContext(ctx, `SELECT name FROM domains WHERE kind = 'panel'`).Scan(&panel); err != nil && !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		for name := range strings.SplitSeq(before, ",") {
			if name != "" && name != panel && !slices.Contains(now, name) {
				if err := dropDevicesTx(ctx, tx, name); err != nil {
					return err
				}
				ended = true
			}
		}
		if ended {
			if after, err = endSessionsTx(ctx, tx, "", jc); err != nil {
				return err
			}
		}
		return setMetaTx(ctx, tx, metaPanelHosts, strings.Join(now, ","))
	})
	if err == nil {
		after()
	}
	return ended && err == nil, err
}

// sessionsEnded tells what runs for a signed-in person (plan 0047: the terminals) that
// every session but keep has ended. Called after the commit.
func (r *Routes) sessionsEnded(keep string) {
	if r.SessionsEnded != nil {
		r.SessionsEnded(keep)
	}
}

func (r *Routes) endLateSessions(ctx context.Context) {
	keep, ended, err := endLateSessions(ctx, r.db, r.CancelJobs)
	if err != nil {
		r.log.Warn("the sessions of the old panel name could not be ended", "err", err.Error())
	}
	if ended {
		r.sessionsEnded(keep)
	}
}
