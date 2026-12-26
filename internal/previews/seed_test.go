package previews

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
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
	s.p.CopyData = func(_ context.Context, source, target, _ int64, begin func() error) error {
		if err := begin(); err != nil {
			return err
		}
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
		s.p.CopyData = func(_ context.Context, _, _, _ int64, begin func() error) error {
			err := begin() // what loads asks right before it does
			if err == nil {
				t.Fatal(what, ": copied")
			}
			return err
		}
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
	s.p.CopyData = func(_ context.Context, _, _, id int64, begin func() error) error {
		if err := begin(); err != nil {
			return err
		}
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
		total, n, err := previewMemoryMB(context.Background(), s.st.R, id, limit, false)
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
// app does now. The preview goes on as before and says why it has no copy.
func TestSeedNotUnderAProgramThatRan(t *testing.T) {
	for what, then := range map[string]string{
		"live":    ``,
		"stopped": `UPDATE services SET active_deploy_id = NULL WHERE name = 'web' AND project_id IN (SELECT project_id FROM previews)`,
	} {
		s := newSettleRig(t, nil)
		s.activate()
		s.backup()
		if then != "" {
			s.exec(then)
		}
		s.exec(`UPDATE preview_settings SET seed_json = '["db"]', login_user = 'u', login_hash = 'h'`)
		s.settle()
		if got := s.state(); strings.Contains(s.pending(), "preview_seed") || strings.HasPrefix(got, "failed") {
			t.Error(what, got, s.pending())
		}
		if what == "live" && s.state() != "active: "+seedTooLate {
			t.Error(s.state())
		}
		s.event(ev{"updated", shaB, 2, false})
		s.settle()
		if got := s.pending(); !strings.Contains(got, "build") || strings.Contains(got, "preview_seed") {
			t.Error(what, "a push: ", got, s.state())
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
		s.p.CopyData = func(_ context.Context, _, _, _ int64, begin func() error) error {
			if err := begin(); err != nil {
				return err
			}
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

// Review M2: a database the settings no longer name, whose copy began and did not end,
// starts no program.
func TestSeedCutStartsNothing(t *testing.T) {
	s, run := seedRig(t)
	s.p.CopyData = func(_ context.Context, _, _, _ int64, begin func() error) error {
		if err := begin(); err != nil {
			return err
		}
		return errors.New("cut")
	}
	_ = run()
	s.end("preview_seed", failed)
	s.exec(`UPDATE preview_settings SET seed_json = '[]'`) // the login stays
	s.event(ev{"updated", shaB, 2, false})
	s.settle()
	if got := s.state() + "|" + s.pending(); got != "failed: "+seedCut+"|" {
		t.Fatal(got)
	}
	// So does a list that is only shorter than what was begun.
	s.exec(`UPDATE preview_settings SET seed_json = '["db"]'`)
	s.exec(`UPDATE previews SET seed_from = '{"db":1,"my":2}', state = 'creating', reason = NULL`)
	s.settle()
	if got := s.state() + "|" + s.pending(); got != "failed: "+seedCut+"|" {
		t.Fatal("shortened: ", got)
	}
}

// Review S3: the last write of the copy asks again for the preview and its project; the job
// for the server, and for previews still being on.
func TestSeedAsksAgain(t *testing.T) {
	for what, during := range map[string]string{
		"the project went": `UPDATE previews SET project_id = NULL`,
		"being removed":    `UPDATE previews SET state = 'removing'`,
	} {
		s, run := seedRig(t)
		s.p.CopyData = func(context.Context, int64, int64, int64, func() error) error { s.exec(during); return nil }
		if err := run(); err == nil || s.text(`SELECT ifnull(seeded_at, '') FROM previews`) != "" {
			t.Error(what, err)
		}
	}
	s, run := seedRig(t)
	s.p.CopyData = func(context.Context, int64, int64, int64, func() error) error { t.Fatal("copied"); return nil }
	s.exec(`UPDATE preview_settings SET enabled = 0`)
	if err := run(); err == nil {
		t.Error("previews are off")
	}
	r := newSettleRig(t, nil)
	r.imagesOnly()
	r.server("other", "D2")
	r.exec(`UPDATE preview_settings SET server_name = 'other'`)
	r.open()
	r.exec(`UPDATE preview_settings SET server_name = NULL, seed_json = '["db"]'`)
	r.p.NewestBackup = func(context.Context, int64) (int64, error) { return 1, nil }
	r.p.CopyData = func(context.Context, int64, int64, int64, func() error) error { t.Fatal("copied"); return nil }
	if err := r.p.seed(context.Background(), actions.Call{}, jobs.Job{Payload: []byte(`{"preview":1}`)}); err == nil || !strings.Contains(err.Error(), "stays on this server") {
		t.Error("remote: ", err)
	}
}

// Review S3: only a backup that was read back and is there counts.
func TestSeedWantsAVerifiedBackup(t *testing.T) {
	for _, spoil := range []string{`UPDATE backups SET state = 'failed'`, `UPDATE backups SET missing_at = 'x'`} {
		s := newSettleRig(t, nil)
		s.exec(`UPDATE preview_settings SET seed_json = '["db"]', login_user = 'u', login_hash = 'h'`)
		s.backup()
		s.exec(spoil)
		s.open()
		s.end("deploy", ok)
		s.settle()
		if got := s.state(); !strings.Contains(got, "there is no backup of the database db") {
			t.Error(spoil, got)
		}
	}
}

// Security L4: a login that changed under a live preview goes to the proxy at once.
func TestChangedLoginIsSent(t *testing.T) {
	s := newSettleRig(t, nil)
	s.exec(`UPDATE preview_settings SET login_user = 'u', login_hash = 'h'`)
	var sent []int64
	var down error
	s.p.Routes = func(_ context.Context, service int64) error { sent = append(sent, service); return down }
	s.p.run = func(f func()) { f() }
	s.activate()
	sent = nil
	s.settle()
	if len(sent) != 0 {
		t.Fatal("unchanged: ", sent)
	}
	s.exec(`UPDATE preview_settings SET login_hash = 'h2'`)
	s.event(ev{"updated", shaB, 2, false})
	s.settle()
	if len(sent) != 1 {
		t.Fatal(sent)
	}
	// A proxy that did not take it: the preview does not count as behind a login, and the
	// next settle tries again.
	protected := func() bool {
		t.Helper()
		out, err := readPreviews(context.Background(), s.st.R, "")
		if err != nil || len(out) != 1 || len(out[0].Addresses) == 0 {
			t.Fatal(out, err)
		}
		return out[0].BehindLogin
	}
	if !protected() {
		t.Fatal("sent and not counted")
	}
	down, sent = errors.New("the proxy could not apply the change"), nil
	s.exec(`UPDATE preview_settings SET login_hash = 'h3'`)
	s.event(ev{"updated", shaC, 3, false})
	s.settle()
	if out, _ := readPreviews(context.Background(), s.st.R, ""); len(sent) == 0 || protected() || !out[0].LoginPending {
		t.Fatal("counted as sent: ", sent)
	}
	down, sent = nil, nil
	s.settle()
	if len(sent) != 1 || !protected() {
		t.Fatal(sent)
	}
	// A change made while one is being sent stays to be sent.
	s.p.Routes = func(context.Context, int64) error {
		s.exec(`UPDATE previews SET login_pending = login_pending + 1`)
		return nil
	}
	s.exec(`UPDATE previews SET login_pending = 1`)
	s.p.sendRoutes(1)
	if got := s.text(`SELECT login_pending FROM previews`); got != "2" {
		t.Fatal(got)
	}
	s.p.Routes = func(_ context.Context, service int64) error { sent = append(sent, service); return down }
	// With nothing live there is nothing to send.
	s.exec(`UPDATE services SET active_deploy_id = NULL`)
	s.exec(`UPDATE previews SET login_pending = 1`)
	sent = nil
	s.p.sendRoutes(1)
	if len(sent) != 0 || s.text(`SELECT login_pending FROM previews`) != "0" {
		t.Fatal(sent)
	}
}

// Review S3: an approved fork is not given a copy.
func TestSettleNeverCopiesForAFork(t *testing.T) {
	s := newSettleRig(t, nil)
	s.imagesOnly()
	s.open()
	// The schema keeps forks and copies apart (forks need a build server, a copy none), so
	// only past it does the last check in settle show.
	s.exec(`PRAGMA ignore_check_constraints = ON`)
	s.exec(`UPDATE preview_settings SET forks = 1, seed_json = '["db"]', login_user = 'u', login_hash = 'h'`)
	s.exec(`UPDATE previews SET fork = 1, approved_sha = head_sha, approved_by = 1, approved_at = 'x'`)
	s.end("deploy", ok)
	s.settle()
	if got := s.pending() + "|" + s.state(); strings.Contains(got, "preview_seed") || strings.Contains(got, "failed") {
		t.Fatal(got)
	}
}

// Systems S2: a copy that failed before anything was loaded records nothing, so a newer
// backup is taken next time.
func TestSeedRefusedBeforeLoadingTakesTheNewerBackup(t *testing.T) {
	s, run := seedRig(t)
	var loaded []int64
	s.p.CopyData = func(_ context.Context, _, _, id int64, _ func() error) error {
		loaded = append(loaded, id)
		return errors.New("not enough free disk space")
	}
	_ = run()
	if got := s.text(`SELECT ifnull(seed_started_at, '') || ifnull(seed_from, '') FROM previews`); got != "" {
		t.Fatal("marked: ", got)
	}
	s.exec(`INSERT INTO backups(service_id, service_ref, engine, kind, state, object_key, dump_bytes, dump_sha256, raw_bytes, started_at)
		VALUES (?, 'shop/db', 'postgres', 'manual', 'verified', 'k2', 1, 'x', 1, 'y')`, s.original())
	_ = run()
	if fmt.Sprint(loaded) != "[1 2]" {
		t.Fatal(loaded)
	}
}

// Review S3: the mark is written durably, and asks itself whether the programs have run.
func TestSeedMarkIsDurableAndRefusesWhatRan(t *testing.T) {
	s, run := seedRig(t)
	s.exec(`CREATE TEMP TABLE synced(mode INTEGER)`)
	s.exec(`CREATE TEMP TRIGGER mark AFTER UPDATE OF seed_from ON main.previews BEGIN INSERT INTO synced SELECT synchronous FROM pragma_synchronous; END`)
	s.p.CopyData = func(_ context.Context, _, _, _ int64, begin func() error) error { return begin() }
	if err := run(); err != nil {
		t.Fatal(err)
	}
	var mode int // 2 is FULL
	if err := s.st.W.QueryRow(`SELECT min(mode) FROM synced`).Scan(&mode); err != nil || mode != 2 {
		t.Error("synchronous ", mode, err)
	}

	s, run = seedRig(t)
	s.p.CopyData = func(_ context.Context, _, _, _ int64, begin func() error) error {
		s.exec(`INSERT INTO deploys(service_id, number, kind, snapshot_json, status, actor_kind, actor_id, created_at) VALUES (?, 9, 'deploy', '{}', 'succeeded', 'user', '1', 'x')`, s.id("web"))
		return begin()
	}
	if err := run(); err == nil || err.Error() != "db: "+seedTooLate && err.Error() != seedTooLate {
		t.Error("ran: ", err)
	}
	if got := s.text(`SELECT ifnull(seed_from, '') FROM previews`); got != "" {
		t.Error("marked: ", got)
	}
}

// Review S3: a preview that is made again carries no record of the old copy, and the job
// has the limit of a restore.
func TestSeedRecordGoesWithThePreview(t *testing.T) {
	s, _ := seedRig(t)
	if got := s.text(`SELECT timeout_s FROM jobs WHERE kind = 'preview_seed'`); got != strconv.Itoa(jobs.BackupJobTimeoutS) {
		t.Error("limit ", got)
	}
	s.end("preview_seed", ok)
	s.exec(`UPDATE previews SET seed_started_at = 'x'`)
	s.event(ev{"closed", shaA, 2, false})
	for range 4 {
		s.settle()
		if strings.Contains(s.pending(), "delete") {
			s.end("service_delete", ok)
		}
	}
	if got := s.state() + "|" + s.text(`SELECT ifnull(seed_from, '') || ifnull(seed_started_at, '') || ifnull(seeded_at, '') FROM previews`); got != "closed|" {
		t.Error(got)
	}
}

// Security S1: a copy is not queued beside a program's first build or deploy, and one that
// broke off under a program that has run is failed, never active.
func TestSeedNotBesideARunningProgram(t *testing.T) {
	s := newSettleRig(t, nil)
	s.backup()
	s.open()
	s.end("deploy", ok)
	s.settle() // the web's build is queued
	s.exec(`UPDATE preview_settings SET seed_json = '["db"]', login_user = 'u', login_hash = 'h'`)
	s.settle()
	if got := s.pending() + "|" + s.state(); strings.Contains(got, "preview_seed") || !strings.HasSuffix(got, "|creating") {
		t.Fatal(got)
	}
	s.built(shaA)
	s.exec(`UPDATE previews SET seed_started_at = 'x', seed_from = '{"db":1}'`) // begun beside it all the same
	s.settle()
	if got := s.state(); got != "failed: "+seedCut {
		t.Fatal(got)
	}
}
