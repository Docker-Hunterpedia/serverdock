package statebackup

import (
	"context"
	"errors"
	"path/filepath"
	"testing"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/domainstore"
	"github.com/Docker-Hunterpedia/serverdock/internal/store"
)

// Plans 0041 and 0042: a restored database is never in service without the hold on Cloudflare
// changes and the mark that keeps its volumes, wherever the restore stops.
func TestARestoreThatStopsAnywhereNeverLeavesARestoredDatabaseWithoutItsHolds(t *testing.T) {
	points := []string{stepPrepared, stepKeysMoved, stepKeysPlaced, stepBeforeDatabase, stepDone, ""}
	for _, stop := range points {
		t.Run("stop at "+stop, func(t *testing.T) {
			ctx := context.Background()
			dir, st := liveData(t)
			if _, err := st.W.Exec(`INSERT INTO dns_zones(name, cf_zone_id, cf_account_id, state, created_at, updated_at) VALUES ('example.com', 'z', 'a', 'refused', 'x', 'x')`); err != nil {
				t.Fatal(err)
			}
			// Plan 0042: a spare volume whose restore was running then may be the live one now.
			svc := addApp(t, st.W, "spare")
			if _, err := st.W.Exec(`INSERT INTO spare_volumes(service_id, volume, part, state, reason, target, created_at, since) VALUES (?, 'data', 'eeeeeeee', 'failed', 'restore', '/data', 'x', 'x')`, svc); err != nil {
				t.Fatal(err)
			}
			c, err := create(t, dir, st, testKey(t), time.Now(), nil)
			if err != nil {
				t.Fatal(err)
			}
			// What tells the live database from the restored one.
			if _, err := st.W.Exec(`UPDATE meta SET value = 'after the archive' WHERE key = 'marker'`); err != nil {
				t.Fatal(err)
			}
			st.Close()
			var seen []string
			now := time.Date(2026, 12, 23, 10, 0, 0, 0, time.UTC)
			res, err := Restore(ctx, RestoreConfig{Data: dir, Archive: filepath.Join(dir, StateDir, c.Name), Passphrase: pass, KnownSchema: store.KnownSchema(), FreeSpace: noLimit,
				Now: func() time.Time { return now },
				atStep: func(step string) error {
					seen = append(seen, step)
					if step == stop {
						return errors.New("killed")
					}
					return nil
				}})
			if (err != nil) != (stop != "") {
				t.Fatal(err, seen)
			}
			if stop == "" {
				if len(seen) != len(points)-1 {
					t.Fatal("not every point was passed:", seen)
				}
				if !res.Ended.CloudflareHold {
					t.Error("the result does not mention the hold")
				}
			}
			after := reopen(t, dir)
			var marker string
			if err := after.R.QueryRow(`SELECT value FROM meta WHERE key = 'marker'`).Scan(&marker); err != nil {
				t.Fatal(err)
			}
			since, held, err := domainstore.Hold(ctx, after.R)
			if err != nil {
				t.Fatal(err)
			}
			var spare string
			var kept bool
			if err := after.R.QueryRow(`SELECT state, EXISTS (SELECT 1 FROM meta WHERE key = ?) FROM spare_volumes`, VolumesRestoredKey).Scan(&spare, &kept); err != nil {
				t.Fatal(err)
			}
			if restored := marker == "live"; kept != restored || (spare == "found") != restored {
				t.Errorf("restored %v: spare volume %s, mark %v", restored, spare, kept)
			}
			// Plan 0046: the next start holds the apps of a restored database only.
			var marked bool
			if err := after.R.QueryRow(`SELECT EXISTS (SELECT 1 FROM meta WHERE key = ?)`, RestoredAtKey).Scan(&marked); err != nil || marked != (marker == "live") {
				t.Errorf("restored %v: marked %v (%v)", marker == "live", marked, err)
			}
			switch restored := marker == "live"; {
			case restored != (stop == stepDone || stop == ""):
				t.Errorf("restored: %v", restored)
			case restored && (!held || since != "2026-12-23T10:00:00.000Z"):
				t.Error("a restored database without the hold")
			case !restored && held:
				t.Error("the live database got a hold")
			}
		})
	}
}

// Without a zone or a tunnel there is no hold, also when the archive carried one.
func TestARestoreWithoutCloudflareDoesNotMentionTheHold(t *testing.T) {
	dir, st := liveData(t)
	if _, err := st.W.Exec(`INSERT INTO meta(key, value) VALUES ('cloudflare_hold', 'x')`); err != nil {
		t.Fatal(err)
	}
	c, err := create(t, dir, st, testKey(t), time.Now(), nil)
	if err != nil {
		t.Fatal(err)
	}
	st.Close()
	res, err := Restore(context.Background(), RestoreConfig{Data: dir, Archive: filepath.Join(dir, StateDir, c.Name), Passphrase: pass, KnownSchema: store.KnownSchema(), FreeSpace: noLimit})
	if err != nil {
		t.Fatal(err)
	}
	if res.Ended.CloudflareHold {
		t.Error("mentioned")
	}
	if _, held, err := domainstore.Hold(context.Background(), reopen(t, dir).R); held || err != nil {
		t.Error("held:", err)
	}
}
