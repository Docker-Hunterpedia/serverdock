package previews

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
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
	s.p.CopyData = func(_ context.Context, source, target int64) error {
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
		s.p.CopyData = func(context.Context, int64, int64) error { t.Fatal(what, ": copied"); return nil }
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
