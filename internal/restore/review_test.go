package restore

// One test for each protection of the restore that the reviews found untested (plan 0054).

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/audit"
	"github.com/Docker-Hunterpedia/serverdock/internal/jobs"
	"github.com/Docker-Hunterpedia/serverdock/internal/statebackup"
	"github.com/Docker-Hunterpedia/serverdock/internal/update"
)

// again replaces the rig's backup with one of the state as it is now.
func (g *webRig) again() {
	g.t.Helper()
	k, mac, err := statebackup.NewKey(pass, nil)
	if err != nil {
		g.t.Fatal(err)
	}
	c, err := statebackup.Create(context.Background(), statebackup.CreateConfig{Data: g.data, Pub: k, MACKey: mac, Version: "0.2.0", Snapshot: g.st.Snapshot,
		Now: func() time.Time { return time.Now().Add(time.Hour) }})
	if err != nil {
		g.t.Fatal(err)
	}
	g.archive = c.Name
}

// ready is a practice run that passed and the confirmation that fits it.
func (g *webRig) ready() RestoreIn {
	g.t.Helper()
	v := g.tried("s1", TryIn{Source: SourceServer, Name: g.archive, Passphrase: pass})
	if v.State != "ok" {
		g.t.Fatalf("%+v", v)
	}
	return RestoreIn{Try: v.ID, Name: "panel.example.com", Code: "123456", Passphrase: pass, OpenApps: true}
}

func (g *webRig) confirm(in RestoreIn) (int64, error) {
	return g.web.Restore(context.Background(), "s1", "1", in, false)
}

func service(g *webRig, id int, name string) {
	exec(g.t, g.st, `INSERT INTO services(id, project_id, name, image_ref, health_kind, health_timeout_s, health_passes, strategy, drain_s, stop_grace_s, created_at, updated_at)
		VALUES (?, 1, ?, 'nginx:1', 'tcp', 60, 3, 'blue_green', 10, 10, 'x', 'x')`, id, name)
}

// queued makes a confirmed restore a job row, as the scheduler does.
func (g *webRig) queued() {
	g.web.cfg.Enqueue = func(context.Context, json.RawMessage) (int64, error) {
		res, err := g.st.W.Exec(`INSERT INTO jobs(kind, lock_key, state, actor_kind, actor_id, actor_blob, enqueued_at, payload_json, run_after, timeout_s, created_at)
			VALUES ('state_restore', 'install:state_restore', 'queued', 'system', 'system', '{}', 'x', '{}', 'x', 1, 'x')`)
		if err != nil {
			return 0, err
		}
		return res.LastInsertId()
	}
}

func refused(t *testing.T, err error, words string) {
	t.Helper()
	if err == nil || !strings.Contains(err.Error(), words) {
		t.Errorf("want %q, got %v", words, err)
	}
}

func TestARestoreIsRefused(t *testing.T) {
	for name, c := range map[string]struct {
		words string
		set   func(g *webRig, in *RestoreIn)
	}{
		"nothing starts it again": {"nothing would start ServerDock again", func(g *webRig, _ *RestoreIn) { g.web.cfg.Supervised = false }},
		"the practice run is old": {"30 minutes", func(g *webRig, _ *RestoreIn) {
			g.web.cfg.Now = func() time.Time { return time.Now().Add(31 * time.Minute) }
		}},
		"an adoption": {"an adoption is under way", func(g *webRig, _ *RestoreIn) {
			exec(g.t, g.st, `INSERT INTO adoptions(project_name, source_name, digest, choices_json, state, created_at) VALUES ('p', 's', 'd', '{}', 'stopping', 'x')`)
		}},
		"a move": {"a move of an app is under way", func(g *webRig, _ *RestoreIn) {
			exec(g.t, g.st, `INSERT INTO app_moves(mode, from_ref, to_ref, to_server, to_instance, to_cert_serial, state, choices_json, actor_kind, actor_id, created_at)
				VALUES ('move', 'a/b', 'a/c', 'web2', 'i', 's', 'running', '{}', 'user', '1', 'x')`)
		}},
		"a load": {"a load of data is under way", func(g *webRig, _ *RestoreIn) {
			exec(g.t, g.st, `INSERT INTO jobs(id, kind, lock_key, state, actor_kind, actor_id, actor_blob, enqueued_at, payload_json, run_after, timeout_s, created_at)
				VALUES (3, 'database_load', 'service:1', 'queued', 'system', 'system', '{}', 'x', '{}', 'x', 1, 'x')`)
		}},
		// Its job is over and ServerDock is still putting the database right.
		"a load being settled": {"a load of data is under way", func(g *webRig, _ *RestoreIn) {
			exec(g.t, g.st, `INSERT INTO projects(id, name, created_at) VALUES (90, 'lp', 'x')`)
			exec(g.t, g.st, `INSERT INTO services(id, project_id, name, image_ref, health_kind, health_timeout_s, health_passes, strategy, drain_s, stop_grace_s, created_at, updated_at)
				VALUES (90, 90, 'db', 'postgres:17', 'tcp', 60, 3, 'blue_green', 10, 10, 'x', 'x')`)
			exec(g.t, g.st, `INSERT INTO loads(id, service_id, kind, state, name, bytes, created_by, session_id, created_at) VALUES ('a', 90, 'database', 'running', 'f', 1, '1', 's', 'x')`)
		}},
		"an update on trial": {"an update of ServerDock has not ended", func(g *webRig, _ *RestoreIn) {
			if err := update.Write(g.data, &update.State{Format: 1, From: "0.1.0", To: "0.2.0", Phase: update.PhaseTrial, Snapshot: "x.db", StartedAt: time.Now()}); err != nil {
				g.t.Fatal(err)
			}
		}},
		"an update file that cannot be read": {"could not be read", func(g *webRig, _ *RestoreIn) {
			if err := os.WriteFile(update.Path(g.data), []byte("{"), 0o600); err != nil {
				g.t.Fatal(err)
			}
		}},
		"a system update": {"a system update has not ended", func(g *webRig, _ *RestoreIn) {
			g.web.cfg.SystemUpdate = func() (bool, error) { return true, nil }
		}},
		"a restore was just taken back": {"try again at", func(g *webRig, _ *RestoreIn) {
			if err := statebackup.WriteJournal(g.data, &statebackup.Journal{Format: statebackup.JournalFormat, ID: "0123456789abcdef", Kind: statebackup.KindRestore,
				Phase: statebackup.PhaseReturned, Source: SourceServer, Kept: "pre-restore-20260101T000000.000Z", Started: time.Now(), Ended: time.Now().Add(-9 * time.Minute)}); err != nil {
				g.t.Fatal(err)
			}
		}},
	} {
		t.Run(name, func(t *testing.T) {
			g := newWebRig(t)
			in := g.ready()
			c.set(g, &in)
			_, err := g.confirm(in)
			refused(t, err, c.words)
		})
	}
}

// Ten minutes after the last one was taken back, restores and updates go on again.
func TestTooSoonEnds(t *testing.T) {
	data := t.TempDir()
	now := time.Date(2026, 1, 1, 12, 0, 30, 0, time.UTC)
	s := &update.State{Format: 1, From: "0.1.0", To: "0.2.0", Phase: update.PhaseRolledBack, Snapshot: "x.db", StartedAt: now, EndedAt: now}
	if err := update.Archive(data, s); err != nil {
		t.Fatal(err)
	}
	refused(t, TooSoon(data, now.Add(Cooldown-time.Second)), "try again at 12:11 UTC")
	if err := TooSoon(data, now.Add(Cooldown)); err != nil {
		t.Error(err)
	}
}

// What is checked when it is confirmed is checked again when the job has paused the
// scheduler; who asked must still be allowed; writes are closed when the server stops.
func TestTheJob(t *testing.T) {
	g := newWebRig(t)
	log, err := audit.New(g.st, slog.New(slog.DiscardHandler))
	if err != nil {
		t.Fatal(err)
	}
	var alerts []string
	g.web.cfg.Audit = log
	g.web.cfg.Alert = func(_ context.Context, _ int64, title, _ string) { alerts = append(alerts, title) }
	g.web.cfg.Exit = func() { t.Error("it restarted") }
	ctx := context.Background()
	g.queued()
	// As the scheduler does: the row ends with the run.
	run := func(job int64) error {
		err := g.web.Run(ctx, jobs.Job{ID: job})
		exec(t, g.st, `DELETE FROM jobs WHERE id = ?`, job)
		return err
	}

	job, err := g.confirm(g.ready())
	if err != nil {
		t.Fatal(err)
	}
	// A second one while this one waits; the files and a new run too.
	_, err = g.confirm(g.ready0())
	refused(t, err, "about to start")
	_, err = g.web.Try("s1", TryIn{Source: SourceServer, Name: g.archive, Passphrase: pass})
	refused(t, err, "about to start")
	_, err = g.web.UploadBegin("s1", 10)
	refused(t, err, "about to start")
	refused(t, g.web.Run(ctx, jobs.Job{ID: job + 1}), "Nothing was changed") // not this process's job
	g.web.cfg.SystemUpdate = func() (bool, error) { return true, nil }
	refused(t, run(job), "A system update has not ended")
	g.web.cfg.SystemUpdate = nil

	job, err = g.confirm(g.ready())
	if err != nil {
		t.Fatal(err)
	}
	g.web.cfg.StillAllowed = func(_ context.Context, session string) error {
		if session != "s1" {
			t.Error(session)
		}
		return errors.New("removed")
	}
	refused(t, run(job), "not signed in as an administrator")
	// A server that does not say how to ask restores nothing.
	job, err = g.confirm(g.ready())
	if err != nil {
		t.Fatal(err)
	}
	g.web.cfg.StillAllowed = nil
	refused(t, run(job), "cannot be checked")
	g.web.cfg.StillAllowed = stillSignedIn
	if g.run.paused != 0 || g.run.closed != 0 {
		t.Errorf("%+v", g.run)
	}
	var started int
	if err := g.st.R.QueryRow(`SELECT count(*) FROM audit_log WHERE action = 'state.restore_started' AND phase = 'outcome'`).Scan(&started); err != nil {
		t.Fatal(err)
	}
	if started != 3 || len(alerts) != 3 {
		t.Errorf("%d rows, alerts %v", started, alerts)
	}

	// No room left when the job runs.
	job, err = g.confirm(g.ready())
	if err != nil {
		t.Fatal(err)
	}
	g.web.cfg.FreeSpace = func(string) (uint64, error) { return 0, nil }
	refused(t, run(job), "not enough free space")
	g.web.cfg.FreeSpace = func(string) (uint64, error) { return 1 << 40, nil }

	job, err = g.confirm(g.ready())
	if err != nil {
		t.Fatal(err)
	}
	stopped, cancel := context.WithCancel(ctx)
	g.web.cfg.Exit = func() {
		if g.run.closed != 1 || g.run.paused != 1 {
			t.Errorf("writes or the scheduler are open at the exit: %+v", g.run)
		}
		cancel()
	}
	if err := g.web.Run(stopped, jobs.Job{ID: job}); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	j, err := statebackup.ReadJournal(g.data)
	if err != nil || j.Job != job {
		t.Fatalf("%+v %v", j, err)
	}
}

// ready0 is the confirmation of a run already made, for a refusal that comes before it matters.
func (g *webRig) ready0() RestoreIn {
	return RestoreIn{Try: g.web.try.ID, Name: "panel.example.com", Code: "123456", Passphrase: pass, OpenApps: true}
}

// Wrong passphrases at the confirmation count and end in the same limit as at the tries.
func TestThePassphraseLimitAtTheConfirmation(t *testing.T) {
	g := newWebRig(t)
	in := g.ready()
	bad := in
	bad.Passphrase = "wrong wrong wrong wrong"
	for range failLimit {
		_, err := g.confirm(bad)
		refused(t, err, "passphrase is wrong")
	}
	_, err := g.confirm(in)
	refused(t, err, "too many wrong passphrases")
}

// Every reason an app opens to more people is named, needs the tick, and is computed again.
func TestWhatOpensToMorePeople(t *testing.T) {
	g := newWebRig(t)
	names := []string{"", "protected", "ended", "password", "removed", "allowed", "switched"}
	for id, name := range names {
		if id > 0 {
			service(g, id, name)
		}
	}
	exec(t, g.st, `INSERT INTO app_guard(service_id, enabled, created_at, updated_at) VALUES (1, 0, 1, 1)`)
	exec(t, g.st, `INSERT INTO guard_rules(service_id, name, action, match_json, until, created_at, updated_at) VALUES (1, 'o', 'only', '{}', NULL, 1, 1), (2, 'o', 'only', '{}', 1000, 1, 1),
		(5, 'a', 'allow', '{}', NULL, 1, 1), (NULL, 'g', 'allow', '{}', NULL, 1, 1)`)
	exec(t, g.st, `INSERT INTO site_logins(service_id, username, password_hash, created_at, updated_at) VALUES (3, 'u', 'leaked', 1, 1), (4, 'gone', 'x', 1, 1), (4, 'u', 'x', 1, 1)`)
	exec(t, g.st, `INSERT INTO app_guard(service_id, cloudflare_only, created_at, updated_at) VALUES (6, 0, 1, 1)`)
	g.again()
	exec(t, g.st, `UPDATE app_guard SET enabled = 1, cloudflare_only = 1`)
	exec(t, g.st, `UPDATE guard_rules SET until = NULL`)
	exec(t, g.st, `DELETE FROM guard_rules WHERE action = 'allow'`)
	exec(t, g.st, `UPDATE site_logins SET password_hash = 'new' WHERE service_id = 3`)
	exec(t, g.st, `DELETE FROM site_logins WHERE username = 'gone'`)

	in := g.ready()
	got := map[string]string{}
	for _, o := range g.web.try.Comparison.Opens {
		got[o.Name] = o.Why
	}
	for app, why := range map[string]string{
		"shop/protected": "only these", "shop/ended": "only these", "shop/password": "earlier site login password",
		"shop/removed": "removed site login", "shop/allowed": "allow rule", "shop/switched": "Cloudflare", "all apps": "allow rule",
	} {
		if !strings.Contains(got[app], why) {
			t.Errorf("%s: %q, want %q", app, got[app], why)
		}
	}
	without := in
	without.OpenApps = false
	_, err := g.confirm(without)
	refused(t, err, "tick that you accept")

	// Something more opens between the practice run and the job: it stops.
	job, err := g.confirm(in)
	if err != nil {
		t.Fatal(err)
	}
	exec(t, g.st, `INSERT INTO site_logins(service_id, username, password_hash, created_at, updated_at) VALUES (6, 'late', 'x', 1, 1)`)
	g.web.cfg.Exit = func() { t.Error("it restarted") }
	refused(t, g.web.Run(limited(t), jobs.Job{ID: job}), "changed since the practice run")
}

// Who can sign in, with which role, and who no longer can.
func TestWhoCanSignIn(t *testing.T) {
	g := newWebRig(t)
	add := func(id int, name, scope string) {
		exec(t, g.st, `INSERT INTO users(id, username, password_hash, totp_confirmed_at, scope, created_at) VALUES (?, ?, 'x', 1, ?, 1)`, id, name, scope)
	}
	add(1, "owner", "admin")
	add(2, "demoted", "admin")
	g.again()
	exec(t, g.st, `UPDATE users SET scope = 'read' WHERE id = 2`)
	add(3, "newer", "admin")
	g.ready()
	c := g.web.try.Comparison
	if len(c.SignIn) != 2 || c.SignIn[1].Name != "owner" || !slices.Equal(c.Lost, []string{"newer"}) ||
		len(c.RoleChanges) != 1 || c.RoleChanges[0].Why != "read now, admin after" {
		t.Errorf("sign in %v, lost %v, roles %v", c.SignIn, c.Lost, c.RoleChanges)
	}
}

// The restored log names who asked, and is not taken for somebody else with the same id.
func TestTheRecordedRestoreNamesWhoAsked(t *testing.T) {
	g := newWebRig(t)
	exec(t, g.st, `INSERT INTO users(id, username, password_hash, totp_confirmed_at, scope, created_at) VALUES (1, 'owner', 'x', 1, 'admin', 1)`)
	g.again()
	exec(t, g.st, `INSERT INTO users(id, username, password_hash, totp_confirmed_at, scope, created_at) VALUES (2, 'later', 'x', 1, 'admin', 2)`)
	for by, want := range map[string]struct{ kind, name string }{"1": {"user", "owner"}, "2": {"system", "later"}} {
		g.web.fails = nil
		job, err := g.web.Restore(context.Background(), "s1", by, g.ready(), false)
		if err != nil {
			t.Fatal(err)
		}
		g.restart(job)
		var kind, args string
		if err := g.st.R.QueryRow(`SELECT actor_kind, args_json FROM audit_log WHERE action = 'state.restore_recorded' AND phase = 'intent' ORDER BY id DESC LIMIT 1`).Scan(&kind, &args); err != nil {
			t.Fatal(err)
		}
		var rec struct{ By string }
		if err := json.Unmarshal([]byte(args), &rec); err != nil || kind != want.kind || rec.By != want.name {
			t.Errorf("by %s: %s %q %v", by, kind, rec.By, err)
		}
		// The restored state has no user 2; the next practice run is of the same backup.
		exec(t, g.st, `INSERT OR IGNORE INTO users(id, username, password_hash, totp_confirmed_at, scope, created_at) VALUES (2, 'later', 'x', 1, 'admin', 2)`)
	}
}

// The restored state has a user with the asker's id who is somebody else: the row is the
// system's, and says who asked by name.
func TestTheRecordedRestoreDoesNotNameSomebodyElse(t *testing.T) {
	for name, then := range map[string]string{
		"another name":                  `(2, 'other', 'x', 1, 'admin', 2)`,
		"the same name, another person": `(2, 'mallory', 'x', 1, 'admin', 999)`,
	} {
		t.Run(name, func(t *testing.T) {
			g := newWebRig(t)
			exec(t, g.st, `INSERT INTO users(id, username, password_hash, totp_confirmed_at, scope, created_at) VALUES (1, 'owner', 'x', 1, 'admin', 1)`)
			exec(t, g.st, `INSERT INTO users(id, username, password_hash, totp_confirmed_at, scope, created_at) VALUES `+then)
			g.again()
			exec(t, g.st, `DELETE FROM users WHERE id = 2`)
			exec(t, g.st, `INSERT INTO users(id, username, password_hash, totp_confirmed_at, scope, created_at) VALUES (2, 'mallory', 'x', 1, 'admin', 2)`)
			job, err := g.web.Restore(context.Background(), "s1", "2", g.ready(), false)
			if err != nil {
				t.Fatal(err)
			}
			g.restart(job)
			var kind, args string
			if err := g.st.R.QueryRow(`SELECT actor_kind, args_json FROM audit_log WHERE action = 'state.restore_recorded' AND phase = 'intent' ORDER BY id DESC LIMIT 1`).Scan(&kind, &args); err != nil {
				t.Fatal(err)
			}
			var rec struct{ By string }
			if err := json.Unmarshal([]byte(args), &rec); err != nil || kind != "system" || rec.By != "mallory" {
				t.Errorf("%s %q %v", kind, rec.By, err)
			}
		})
	}
}

// What is restored is the file that was tried, not another good one in its place.
func TestOnlyTheTriedFileIsRestored(t *testing.T) {
	g := newWebRig(t)
	g.queued()
	job, err := g.confirm(g.ready())
	if err != nil {
		t.Fatal(err)
	}
	tried := filepath.Join(g.data, statebackup.StateDir, g.archive)
	exec(t, g.st, `INSERT INTO projects(name, created_at) VALUES ('never-shown', 'x')`)
	g.again()
	other, err := os.ReadFile(filepath.Join(g.data, statebackup.StateDir, g.archive))
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(tried, other, 0o600); err != nil {
		t.Fatal(err)
	}
	g.web.cfg.Exit = func() { t.Error("it restarted") }
	refused(t, g.web.Run(limited(t), jobs.Job{ID: job}), "not the one that was tried")
}

// A prepared file with a name no server can have is refused before the names are read.
func TestAnEndlessNameIsRefused(t *testing.T) {
	g := newWebRig(t)
	exec(t, g.st, `INSERT INTO projects(name, created_at) VALUES (?, 'x')`, strings.Repeat("a", 100_000))
	g.again()
	exec(t, g.st, `DELETE FROM projects`)
	v := g.tried("s1", TryIn{Source: SourceServer, Name: g.archive, Passphrase: pass})
	if v.State != "failed" || !strings.Contains(v.Error, "longer than any server has") {
		t.Errorf("%+v", v)
	}
}

// A file that brings a trigger is refused at the practice run, which names it.
func TestABackupWithATriggerIsRefused(t *testing.T) {
	g := newWebRig(t)
	exec(t, g.st, `CREATE TRIGGER t_x AFTER INSERT ON audit_log BEGIN SELECT 1; END`)
	g.again()
	exec(t, g.st, `DROP TRIGGER t_x`)
	v := g.tried("s1", TryIn{Source: SourceServer, Name: g.archive, Passphrase: pass})
	if v.State != "failed" || !strings.Contains(v.Error, `trigger "t_x"`) {
		t.Fatalf("%+v", v)
	}
	_, err := statebackup.Stage(context.Background(), statebackup.RestoreConfig{Data: g.data, Archive: filepath.Join(g.data, statebackup.StateDir, g.archive),
		Passphrase: pass, KnownSchema: g.web.cfg.KnownSchema})
	refused(t, err, `trigger "t_x"`)
}

// A journal of an earlier restore says nothing about a later job that was cut off.
func TestSettleAfterACutOffAttempt(t *testing.T) {
	for _, phase := range []string{statebackup.PhaseDone, statebackup.PhaseReturned} {
		g := newWebRig(t)
		g.web.cfg.Jobs = jobs.NewStore(g.st, nil)
		exec(t, g.st, `INSERT INTO jobs(id, kind, lock_key, state, actor_kind, actor_id, actor_blob, enqueued_at, payload_json, run_after, timeout_s, boot_id, created_at)
			VALUES (12, 'state_restore', 'install:state_restore', 'running', 'system', 'system', '{}', 'x', '{}', 'x', 1, 'the-boot-before', 'x')`)
		if err := statebackup.WriteJournal(g.data, &statebackup.Journal{Format: statebackup.JournalFormat, ID: "0123456789abcdef", Kind: statebackup.KindRestore, Job: 9,
			Phase: phase, Source: SourceServer, Kept: "pre-restore-20260101T000000.000Z", Error: "the older reason", Started: time.Now()}); err != nil {
			t.Fatal(err)
		}
		if err := os.MkdirAll(g.web.inDir(), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := g.web.Settle(context.Background()); err != nil {
			t.Fatal(err)
		}
		var msg string
		if err := g.st.R.QueryRow(`SELECT error FROM jobs WHERE id = 12`).Scan(&msg); err != nil {
			t.Fatal(err)
		}
		if msg != "interrupted by restart; nothing was changed" {
			t.Errorf("%s: %q", phase, msg)
		}
		if _, err := os.Stat(g.web.inDir()); err == nil {
			t.Error("the files were left")
		}
	}
}

// A file lives with its practice run: a new run deletes it, its hour starts again, and one
// that a restore is about to use stays.
func TestTheFilesOfATry(t *testing.T) {
	g := newWebRig(t)
	raw, err := os.ReadFile(filepath.Join(g.data, statebackup.StateDir, g.archive))
	if err != nil {
		t.Fatal(err)
	}
	upload := func() string {
		t.Helper()
		id, err := g.web.UploadBegin("s1", int64(len(raw)))
		if err != nil {
			t.Fatal(err)
		}
		if err := g.web.Receive("s1", id, strings.NewReader(string(raw))); err != nil {
			t.Fatal(err)
		}
		return id
	}
	there := func(name string) bool {
		_, err := os.Stat(filepath.Join(g.web.inDir(), name))
		return err == nil
	}
	gone := func(name string) {
		t.Helper()
		for range 500 {
			if !there(name) {
				return
			}
			time.Sleep(10 * time.Millisecond)
		}
		t.Error("still there:", name)
	}
	id := upload()
	if v := g.tried("s1", TryIn{Source: SourceUpload, Name: id, Passphrase: pass}); v.State != "ok" {
		t.Fatalf("%+v", v)
	}
	g.tried("s1", TryIn{Source: SourceServer, Name: g.archive, Passphrase: pass})
	if there(id) {
		t.Error("the file of the run before stays")
	}
	_, err = g.web.Try("s1", TryIn{Source: SourceUpload, Name: id, Passphrase: pass})
	refused(t, err, "upload it again")
	if _, err := os.Stat(filepath.Join(g.data, statebackup.StateDir, g.archive)); err != nil {
		t.Fatal("a backup on this server was deleted:", err)
	}

	g.web.cfg.InKept = 100 * time.Millisecond
	id = upload()
	g.tried("s1", TryIn{Source: SourceUpload, Name: id, Passphrase: pass})
	gone(id)

	g.web.cfg.InKept = time.Hour
	id = upload()
	v := g.tried("s1", TryIn{Source: SourceUpload, Name: id, Passphrase: pass})
	g.queued()
	if _, err := g.confirm(RestoreIn{Try: v.ID, Name: "panel.example.com", Code: "123456", Passphrase: pass, OpenApps: true}); err != nil {
		t.Fatal(err)
	}
	g.web.expire(filepath.Join(g.web.inDir(), id))
	if !there(id) {
		t.Error("the file of a restore that is about to start was deleted")
	}
}

// An app whose running version changed since the backup is named: it is not reachable until
// it is deployed again.
func TestDeployedSince(t *testing.T) {
	g := newWebRig(t)
	service(g, 1, "web")
	g.again()
	exec(t, g.st, `INSERT INTO deploys(id, service_id, number, kind, snapshot_json, status, actor_kind, actor_id, created_at) VALUES (1, 1, 1, 'deploy', '{}', 'succeeded', 'user', '1', 'x')`)
	exec(t, g.st, `UPDATE services SET active_deploy_id = 1 WHERE id = 1`)
	g.ready()
	if got := g.web.try.Comparison.DeployedSince; !slices.Equal(got, []string{"shop/web"}) {
		t.Errorf("%v", got)
	}
}

// An app that is closed now and open in the backup is named: more people reach it.
func TestAnAppLeavingMaintenanceIsNamed(t *testing.T) {
	g := newWebRig(t)
	exec(t, g.st, `INSERT INTO projects(id, name, created_at) VALUES (1, 'shop', 'x') ON CONFLICT DO NOTHING`)
	service(g, 7, "admin")
	g.again()
	exec(t, g.st, `UPDATE services SET maintenance = 1 WHERE id = 7`)
	v := g.tried("s1", TryIn{Source: SourceServer, Name: g.archive, Passphrase: pass})
	if v.State != "ok" || len(v.Comparison.Opens) != 1 || !strings.Contains(v.Comparison.Opens[0].Why, "no longer in maintenance") {
		t.Errorf("%+v %+v", v, v.Comparison)
	}
}
