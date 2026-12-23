package deploy

import (
	"context"
	"database/sql"
	"errors"
	"net/netip"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/domains"
	"github.com/Docker-Hunterpedia/serverdock/internal/store"
)

// A browser keeps the cookie of a name the panel was reached by, and sends it to whatever gets
// that name next: an app under a wildcard, or one given exactly that name (plan 0041). So the
// sessions end when the panel leaves a name.

const (
	// metaPanelLeft is "<unix seconds>|<kept session>": the panel left a name and the proxy
	// has not yet committed the change, so people can still sign in at the old name.
	metaPanelLeft = "panel_left_name"
	// metaPanelHosts are the --panel-host names of the last start.
	metaPanelHosts = "panel_hosts_seen"
)

// endSessionsTx signs people out. The cookies are the session and the pending second step; API
// tokens are never sent by a browser on its own. The session keep stays ("": none does).
func endSessionsTx(ctx context.Context, tx *sql.Tx, keep string) error {
	if _, err := tx.ExecContext(ctx, `DELETE FROM sessions WHERE public_id <> ?`, keep); err != nil {
		return err
	}
	_, err := tx.ExecContext(ctx, `DELETE FROM auth_pending`)
	return err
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

// markPanelLeftTx remembers when the panel left a name. A change that is still not committed
// keeps its own, earlier time.
func markPanelLeftTx(ctx context.Context, tx *sql.Tx, at time.Time, keep string) error {
	since := strconv.FormatInt(at.Unix(), 10)
	old, ok, err := metaTx(ctx, tx, metaPanelLeft)
	if err != nil {
		return err
	}
	if ok {
		since, _, _ = strings.Cut(old, "|")
	}
	return setMetaTx(ctx, tx, metaPanelLeft, since+"|"+keep)
}

// endLateSessions runs once the proxy has committed the stored panel name: the sessions made
// since the panel left the old name, which it may still have answered, end now.
func endLateSessions(ctx context.Context, db *store.Store) error {
	var mark string
	err := db.R.QueryRowContext(ctx, `SELECT value FROM meta WHERE key = ?`, metaPanelLeft).Scan(&mark)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	return db.WriteTx(ctx, func(tx *sql.Tx) error {
		mark, ok, err := metaTx(ctx, tx, metaPanelLeft)
		if err != nil || !ok {
			return err
		}
		since, keep, _ := strings.Cut(mark, "|")
		at, err := strconv.ParseInt(since, 10, 64)
		if err != nil {
			at = 0 // unreadable: every session but the kept one
		}
		if _, err := tx.ExecContext(ctx, `DELETE FROM sessions WHERE created_at >= ? AND public_id <> ?`, at, keep); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `DELETE FROM auth_pending`); err != nil {
			return err
		}
		_, err = tx.ExecContext(ctx, `DELETE FROM meta WHERE key = ?`, metaPanelLeft)
		return err
	})
}

// endSessionsForDroppedHosts is the same rule for a --panel-host that is gone since the last
// start. An IP address is left out: no app can be given it.
func endSessionsForDroppedHosts(ctx context.Context, db *store.Store, hosts []string) error {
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
	return db.WriteTx(ctx, func(tx *sql.Tx) error {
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
				if err := endSessionsTx(ctx, tx, ""); err != nil {
					return err
				}
				break
			}
		}
		return setMetaTx(ctx, tx, metaPanelHosts, strings.Join(now, ","))
	})
}
