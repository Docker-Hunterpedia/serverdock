package previews

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/Docker-Hunterpedia/serverdock/internal/actions"
	"github.com/Docker-Hunterpedia/serverdock/internal/jobs"
)

// backup gives the base project's database one backup that was read back.
func (s *settleRig) backup() {
	s.t.Helper()
	s.exec(`INSERT INTO backups(service_id, service_ref, engine, kind, state, object_key, dump_bytes, dump_sha256, raw_bytes, started_at)
		VALUES (?, 'shop/db', 'postgres', 'manual', 'verified', 'k', 1, 'x', 1, 'x')`, s.original())
}

// original is the id of the base project's database.
func (s *settleRig) original() (id int64) {
	s.t.Helper()
	if err := s.st.R.QueryRow(`SELECT v.id FROM services v JOIN projects p ON p.id = v.project_id WHERE p.name = 'shop' AND v.name = 'db'`).Scan(&id); err != nil {
		s.t.Fatal(err)
	}
	return id
}

// seedRig is a preview whose copy of the database is queued.
func seedRig(t *testing.T) (*settleRig, func() error) {
	s := newSettleRig(t, nil)
	s.p.NewestBackup = func(ctx context.Context, source int64) (id int64, err error) {
		err = s.st.R.QueryRowContext(ctx, `SELECT id FROM backups WHERE service_id = ? ORDER BY started_at DESC, id DESC LIMIT 1`, source).Scan(&id)
		return id, err
	}
	s.exec(`UPDATE preview_settings SET seed_json = '["db"]', login_user = 'u', login_hash = 'h'`)
	s.backup()
	s.open()
	s.end("deploy", ok)
	s.settle()
	if got := s.pending(); got != "preview_seed" {
		t.Fatal(got, s.state())
	}
	payload, err := json.Marshal(jobs.PreviewStep{Preview: 1, Commit: shaA})
	if err != nil {
		t.Fatal(err)
	}
	return s, func() error { return s.p.seed(context.Background(), actions.Call{}, jobs.Job{Payload: payload}) }
}

// Plan 0045, B7: the job copies the named databases from the original into the preview's,
// once; a fork, and an address without a login, get nothing.
func TestSeedCopiesOnce(t *testing.T) {
	s, run := seedRig(t)
	var copies []string
	var broken error = errors.New("the backup could not be opened")
	s.p.CopyData = func(_ context.Context, source, target, _ int64) error {
		copies = append(copies, fmt.Sprint(source == s.original(), target == s.id("db")))
		return broken
	}
	seeded := func() string { return s.text(`SELECT ifnull(seeded_at, '') <> '' FROM previews`) }
	if err := run(); err == nil || err.Error() != "db: the backup could not be opened" || seeded() != "0" {
		t.Fatal(err, seeded())
	}
	broken = nil
	for range 2 {
		if err := run(); err != nil {
			t.Fatal(err)
		}
	}
	if fmt.Sprint(copies) != "[true true true true]" || seeded() != "1" {
		t.Fatal(copies, seeded())
	}
	for what, change := range map[string]string{
		"a fork":   `UPDATE previews SET fork = 1, approved_sha = head_sha, approved_by = 1, approved_at = 'x', seeded_at = NULL`,
		"no login": `DELETE FROM site_logins`,
		"closed":   `UPDATE previews SET state = 'removing', seeded_at = NULL`,
	} {
		s, run := seedRig(t)
		s.p.CopyData = func(context.Context, int64, int64, int64) error { t.Fatal(what, ": copied"); return nil }
		s.exec(change)
		if err := run(); err == nil {
			t.Error(what)
		}
	}
}

// No backup that was read back fails the preview by name; a fork is not asked for one.
func TestSeedWithoutABackup(t *testing.T) {
	s := newSettleRig(t, nil)
	s.exec(`UPDATE preview_settings SET seed_json = '["db"]', login_user = 'u', login_hash = 'h'`)
	s.open()
	s.end("deploy", ok)
	s.settle()
	if got := s.state() + "|" + s.pending(); got != "failed: there is no backup of the database db that was read back|" {
		t.Fatal(got)
	}
}

// Crash point 5: a run after a cut one loads the backup the first began with, also when a
// newer one is there by then.
func TestSeedLoadsTheSameBackup(t *testing.T) {
	s, run := seedRig(t)
	var loaded []int64
	s.p.CopyData = func(_ context.Context, _, _, id int64) error {
		loaded = append(loaded, id)
		return errors.New("cut")
	}
	_ = run()
	s.exec(`INSERT INTO backups(service_id, service_ref, engine, kind, state, object_key, dump_bytes, dump_sha256, raw_bytes, started_at)
		VALUES (?, 'shop/db', 'postgres', 'manual', 'verified', 'k2', 1, 'x', 1, 'y')`, s.original())
	_ = run()
	if fmt.Sprint(loaded) != "[1 1]" || s.text(`SELECT seed_from FROM previews`) != `{"db":1}` {
		t.Fatal(loaded)
	}
}

// Every container of a preview is capped, a database not below what its engine needs, and a
// server too small for all of it gets no copy.
func TestPreviewMemory(t *testing.T) {
	s := newSettleRig(t, nil)
	s.exec(`UPDATE preview_settings SET seed_json = '["db"]', login_user = 'u', login_hash = 'h'`)
	s.backup()
	s.p.HostMemory = func() int64 { return 1000 << 20 }
	s.open()
	s.end("deploy", ok)
	s.settle()
	if got := s.state() + "|" + s.pending(); !strings.HasPrefix(got, "failed: a preview with a copy of a database may use") || !strings.HasSuffix(got, "no copy is made here|") {
		t.Fatal(got)
	}
	var id int64
	if err := s.st.R.QueryRow(`SELECT id FROM projects WHERE name = 'shop'`).Scan(&id); err != nil {
		t.Fatal(err)
	}
	for limit, want := range map[int]int{128: 256 + 128, 2048: 2048 * 2} {
		total, n, err := previewMemoryMB(context.Background(), s.st.R, id, limit)
		if err != nil || total != want || n != 2 {
			t.Error(limit, total, n, err)
		}
	}
	for engine, want := range map[string]int{"mysql": 1024, "mongodb": 1024, "postgres": 512, "redis": 512} {
		if got, err := databaseMemoryMB(context.Background(), s.st.R, s.original(), engine, 512); err != nil || got != want {
			t.Error(engine, got, err)
		}
	}
}

// Review M1: copies switched on for a preview that has run overwrite nothing, whatever the
// app does now.
func TestSeedNotUnderAProgramThatRan(t *testing.T) {
	for what, then := range map[string]string{
		"live":    ``,
		"stopped": `UPDATE services SET active_deploy_id = NULL`,
	} {
		s := newSettleRig(t, nil)
		s.activate()
		s.backup()
		if then != "" {
			s.exec(then)
		}
		s.exec(`UPDATE preview_settings SET seed_json = '["db"]'`) // no login either
		s.settle()
		if got := s.pending() + "|" + s.state(); strings.Contains(got, "preview_seed") || strings.Contains(got, seedNeedsLogin) {
			t.Error(what, got)
		}
		s.exec(`UPDATE preview_settings SET login_user = 'u', login_hash = 'h'`)
		s.event(ev{"updated", shaB, 2, false})
		s.settle()
		if got := s.pending(); strings.Contains(got, "preview_seed") {
			t.Error(what, got)
		}
	}
}

// Review M2: once a copy was begun, data may be there: the login stays, whether the copy
// failed or still runs when the settings drop the copy and the login.
func TestSeedBegunKeepsItsLogin(t *testing.T) {
	for _, during := range []bool{false, true} {
		s, run := seedRig(t)
		change := func() {
			s.exec(`UPDATE preview_settings SET seed_json = '[]', login_user = NULL, login_hash = NULL`)
			s.event(ev{"updated", shaB, 2, false})
			s.settle()
		}
		s.p.CopyData = func(context.Context, int64, int64, int64) error {
			if s.text(`SELECT ifnull(seed_started_at, '') FROM previews`) == "" {
				t.Fatal("copied before it was recorded")
			}
			if during {
				change()
			}
			return errors.New("out of memory")
		}
		if err := run(); err == nil {
			t.Fatal("no error")
		}
		if !during {
			s.end("preview_seed", failed)
			change()
		}
		if got := s.state(); got != "failed: "+seedNeedsLogin || strings.Contains(s.pending(), "build") {
			t.Error(during, got, s.pending())
		}
		if got := s.count("site_logins WHERE service_id = ?", s.id("web")); got != "1" {
			t.Error(during, "the login is gone: ", got)
		}
	}
}
