package restore

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/audit"
	"github.com/Docker-Hunterpedia/serverdock/internal/jobs"
	"github.com/Docker-Hunterpedia/serverdock/internal/secretbox"
	"github.com/Docker-Hunterpedia/serverdock/internal/statebackup"
	"github.com/Docker-Hunterpedia/serverdock/internal/store"
)

const pass = "correct horse battery staple 99"

// limited ends a job that went on to restart although it had to stop, so that the test fails
// with words and not by running out of time.
func limited(t *testing.T) context.Context {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	t.Cleanup(cancel)
	return ctx
}

func stillSignedIn(context.Context, string) error { return nil }

type fakeRun struct {
	paused, closed, exited int
	others                 []jobs.RunningJob
}

func (f *fakeRun) Pause()         { f.paused++ }
func (f *fakeRun) Resume()        { f.paused-- }
func (f *fakeRun) BootID() string { return "this-boot" }
func (f *fakeRun) Close()         { f.closed++ }
func (f *fakeRun) Open()          { f.closed-- }
func (f *fakeRun) OtherRunning(context.Context, string, int64) ([]jobs.RunningJob, error) {
	return f.others, nil
}
func (f *fakeRun) SettleRunning(context.Context, int64, string, string) (bool, error) {
	return true, nil
}

type webRig struct {
	t       *testing.T
	data    string
	st      *store.Store
	web     *Web
	run     *fakeRun
	archive string
}

func exec(t *testing.T, st *store.Store, q string, args ...any) {
	t.Helper()
	if _, err := st.W.ExecContext(context.Background(), q, args...); err != nil {
		t.Fatal(err)
	}
}

func project(t *testing.T, st *store.Store, name string) {
	exec(t, st, `INSERT INTO projects(name, created_at) VALUES (?, ?)`, name, "2026-01-01T00:00:00.000Z")
}

// newWebRig is a data directory with a project, an archive of it on this server, and a second
// project added afterwards.
func newWebRig(t *testing.T) *webRig {
	t.Helper()
	ctx := context.Background()
	g := &webRig{t: t, data: t.TempDir(), run: &fakeRun{}}
	g.open()
	if _, _, err := secretbox.LoadOrCreate(ctx, g.data, secretbox.SQLMeta{R: g.st.R, W: g.st.W}, func() (bool, error) { return false, nil }); err != nil {
		t.Fatal(err)
	}
	project(t, g.st, "shop")
	k, mac, err := statebackup.NewKey(pass, nil)
	if err != nil {
		t.Fatal(err)
	}
	c, err := statebackup.Create(ctx, statebackup.CreateConfig{Data: g.data, Pub: k, MACKey: mac, Version: "0.2.0", Snapshot: g.st.Snapshot})
	if err != nil {
		t.Fatal(err)
	}
	g.archive = c.Name
	project(t, g.st, "blog")
	return g
}

func (g *webRig) open() {
	g.t.Helper()
	st, err := store.Open(context.Background(), g.data)
	if err != nil {
		g.t.Fatal(err)
	}
	g.st = st
	g.t.Cleanup(func() { _ = st.Close() })
	g.web = NewWeb(Config{Data: g.data, DB: st, Supervised: true, KnownSchema: store.KnownSchema(), Poll: time.Millisecond,
		Name:         func(context.Context) string { return "panel.example.com" },
		StillAllowed: stillSignedIn,
		UseCode: func(_ context.Context, _, code string) error {
			if code != "123456" {
				return errors.New("wrong code")
			}
			return nil
		},
		Enqueue: func(context.Context, json.RawMessage) (int64, error) { return 7, nil },
		Jobs:    g.run, Sched: g.run, Gate: g.run})
}

func (g *webRig) tried(session string, in TryIn) TryView {
	g.t.Helper()
	if _, err := g.web.Try(session, in); err != nil {
		g.t.Fatal(err)
	}
	for range 3000 {
		s, err := g.web.Status(context.Background(), session, false)
		if err != nil {
			g.t.Fatal(err)
		}
		if s.Try != nil && s.Try.State != "running" {
			return *s.Try
		}
		time.Sleep(10 * time.Millisecond)
	}
	g.t.Fatal("the practice run did not end")
	return TryView{}
}

// restart runs the job to its exit, then boots twice as the server does: the trial and done.
func (g *webRig) restart(job int64) {
	g.t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	g.web.cfg.Exit = func() { g.run.exited++; cancel() }
	if err := g.web.Run(ctx, jobs.Job{ID: job}); !errors.Is(err, context.Canceled) {
		g.t.Fatal(err)
	}
	if err := g.st.Close(); err != nil {
		g.t.Fatal(err)
	}
	d := boot(g.t, g.data)
	if d.Mode != Trial {
		g.t.Fatalf("%+v", d.Journal)
	}
	if err := Done(g.data, d.Journal, time.Now()); err != nil {
		g.t.Fatal(err)
	}
	g.open()
}

func (g *webRig) projects() string {
	g.t.Helper()
	var s string
	if err := g.st.R.QueryRow(`SELECT group_concat(name, ' ') FROM (SELECT name FROM projects ORDER BY name)`).Scan(&s); err != nil {
		g.t.Fatal(err)
	}
	return s
}

// Backup, change, try, restore, go back.
func TestTryRestoreAndGoBack(t *testing.T) {
	g := newWebRig(t)
	ctx := context.Background()
	view := g.tried("s1", TryIn{Source: SourceServer, Name: g.archive, Passphrase: pass})
	if view.State != "ok" || view.Comparison == nil || strings.Join(view.Comparison.AddedProjects, ",") != "blog" || view.Created == nil {
		t.Fatalf("%+v %+v", view, view.Comparison)
	}
	if s, _ := g.web.Status(ctx, "another", false); s.Try != nil {
		t.Error("another session sees the practice run")
	}
	in := RestoreIn{Try: view.ID, Name: "panel.example.com", Code: "123456", Passphrase: pass}
	for name, bad := range map[string]func(RestoreIn) (string, RestoreIn){
		"another session": func(i RestoreIn) (string, RestoreIn) { return "s2", i },
		"the name":        func(i RestoreIn) (string, RestoreIn) { i.Name = "panel"; return "s1", i },
		"the code":        func(i RestoreIn) (string, RestoreIn) { i.Code = "000000"; return "s1", i },
		"the passphrase":  func(i RestoreIn) (string, RestoreIn) { i.Passphrase = "wrong wrong wrong wrong"; return "s1", i },
	} {
		session, i := bad(in)
		if _, err := g.web.Restore(ctx, session, "1", i, false); err == nil {
			t.Error("restored although wrong:", name)
		}
	}
	if _, err := g.web.Restore(ctx, "s1", "1", in, true); err == nil {
		t.Error("a backup's practice run was taken for going back")
	}
	job, err := g.web.Restore(ctx, "s1", "1", in, false)
	if err != nil {
		t.Fatal(err)
	}
	g.restart(job)
	if g.run.exited != 1 || g.projects() != "shop" {
		t.Fatalf("after the restore: %q", g.projects())
	}
	s, err := g.web.Status(ctx, "s1", false)
	if err != nil || s.Last == nil || s.Last.Source != SourceServer || s.Last.Phase != statebackup.PhaseDone || s.Back == nil {
		t.Fatalf("%+v %v", s, err)
	}

	view = g.tried("s3", TryIn{Source: SourceKept, Name: s.Back.Name})
	if view.State != "ok" || len(view.Comparison.DeletedSince) != 0 {
		t.Fatalf("%+v", view)
	}
	job, err = g.web.Restore(ctx, "s3", "1", RestoreIn{Try: view.ID, Name: "panel.example.com", Code: "123456"}, true)
	if err != nil {
		t.Fatal(err)
	}
	g.restart(job)
	if g.projects() != "blog shop" {
		t.Fatalf("after going back: %q", g.projects())
	}
	if s, _ := g.web.Status(ctx, "s3", false); s.Back != nil {
		t.Error("a second go back is offered")
	}
}

// A job that cannot wait any longer changes nothing and lets the server go on.
func TestARestoreThatStopsChangesNothing(t *testing.T) {
	g := newWebRig(t)
	view := g.tried("s1", TryIn{Source: SourceServer, Name: g.archive, Passphrase: pass})
	job, err := g.web.Restore(context.Background(), "s1", "1", RestoreIn{Try: view.ID, Name: "panel.example.com", Code: "123456", Passphrase: pass}, false)
	if err != nil {
		t.Fatal(err)
	}
	g.web.cfg.Wait = time.Millisecond
	g.run.others = []jobs.RunningJob{{ID: 3, Kind: "backup"}}
	err = g.web.Run(limited(t), jobs.Job{ID: job})
	if err == nil || !strings.Contains(err.Error(), "Nothing was changed") || !strings.Contains(err.Error(), "backup job 3") {
		t.Fatal(err)
	}
	if g.run.paused != 0 || g.run.closed != 0 || g.projects() != "blog shop" {
		t.Errorf("%+v %q", g.run, g.projects())
	}
	if _, err := os.Stat(statebackup.NewDir(g.data)); err == nil {
		t.Error("the prepared state was left")
	}
	if j, err := statebackup.ReadJournal(g.data); err != nil || j != nil {
		t.Error("a journal was written", j, err)
	}
}

// Five wrong passphrases stop further tries for the whole server; an upload must be the
// announced file of the session that announced it.
func TestLimitsAndUpload(t *testing.T) {
	g := newWebRig(t)
	for range failLimit {
		if v := g.tried("s1", TryIn{Source: SourceServer, Name: g.archive, Passphrase: "wrong wrong wrong wrong"}); v.State != "failed" || !strings.Contains(v.Error, "passphrase") {
			t.Fatalf("%+v", v)
		}
	}
	if _, err := g.web.Try("s2", TryIn{Source: SourceServer, Name: g.archive, Passphrase: pass}); !errors.Is(err, errTooManyFails) {
		t.Fatal(err)
	}
	g.web.fails = nil

	raw, err := os.ReadFile(filepath.Join(g.data, statebackup.StateDir, g.archive))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := g.web.UploadBegin("s1", MaxUpload+1); err == nil {
		t.Error("too large was announced")
	}
	id, err := g.web.UploadBegin("s1", int64(len(raw)))
	if err != nil {
		t.Fatal(err)
	}
	if err := g.web.Receive("s2", id, bytes.NewReader(raw)); !errors.Is(err, ErrNoUpload) {
		t.Error("another session sent it", err)
	}
	if err := g.web.Receive("s1", id, bytes.NewReader(raw[:10])); err == nil {
		t.Error("a cut file was taken")
	}
	if _, err := g.web.Try("s1", TryIn{Source: SourceUpload, Name: id, Passphrase: pass}); err == nil {
		t.Error("a try of a file that did not arrive")
	}
	if err := g.web.Receive("s1", id, bytes.NewReader(raw)); err != nil {
		t.Fatal(err)
	}
	if v := g.tried("s1", TryIn{Source: SourceUpload, Name: id, Passphrase: pass}); v.State != "ok" {
		t.Fatalf("%+v", v)
	}
}

// After a return the interrupted job says why, and the old database gets one audit row.
func TestSettleAfterAReturn(t *testing.T) {
	g := newWebRig(t)
	ctx := context.Background()
	log, err := audit.New(g.st, slog.New(slog.DiscardHandler))
	if err != nil {
		t.Fatal(err)
	}
	g.web.cfg.Audit = log
	g.web.cfg.Jobs = jobs.NewStore(g.st, nil)
	exec(t, g.st, `INSERT INTO jobs(id, kind, lock_key, state, actor_kind, actor_id, actor_blob, enqueued_at, payload_json, run_after, timeout_s, boot_id, created_at)
		VALUES (9, 'state_restore', 'install:state_restore', 'running', 'system', 'system', '{}', 'x', '{}', 'x', 1, 'the-boot-before', 'x')`)
	if err := statebackup.WriteJournal(g.data, &statebackup.Journal{Format: statebackup.JournalFormat, ID: "0123456789abcdef", Kind: statebackup.KindRestore, Job: 9,
		Phase: statebackup.PhaseReturned, Source: SourceServer, Kept: "pre-restore-20260101T000000.000Z", Error: "it did not start", Started: time.Now()}); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if err := g.web.Settle(ctx); err != nil {
			t.Fatal(err)
		}
	}
	var state, msg string
	var rows int
	if err := g.st.R.QueryRow(`SELECT state, error FROM jobs WHERE id = 9`).Scan(&state, &msg); err != nil {
		t.Fatal(err)
	}
	if err := g.st.R.QueryRow(`SELECT count(*) FROM audit_log WHERE action = 'state.restore_returned'`).Scan(&rows); err != nil {
		t.Fatal(err)
	}
	if state != jobs.StateFailed || !strings.Contains(msg, "it did not start") || rows != 2 {
		t.Errorf("job %s %q, %d audit rows", state, msg, rows)
	}
}

// A copy from storage counts only when it is the recorded one, and the passphrase is in no
// file of the data directory afterwards.
func TestTheStorageCopyAndThePassphrase(t *testing.T) {
	g := newWebRig(t)
	raw, err := os.ReadFile(filepath.Join(g.data, statebackup.StateDir, g.archive))
	if err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(raw)
	served := raw
	g.web.cfg.Storage = func(context.Context) (*Storage, error) {
		return &Storage{Label: "a bucket", Copies: []Copy{{Name: g.archive, Size: int64(len(raw))}}, SHA256: map[string]string{g.archive: hex.EncodeToString(sum[:])},
			Fetch: func(_ context.Context, _ string, w io.Writer) error {
				_, err := w.Write(served)
				return err
			}}, nil
	}
	in := TryIn{Source: SourceStorage, Name: g.archive, Passphrase: pass}
	served = append(bytes.Clone(raw[:len(raw)-1]), raw[len(raw)-1]^1)
	if v := g.tried("s1", in); v.State != "failed" || !strings.Contains(v.Error, "not the one that was uploaded") {
		t.Fatalf("%+v", v)
	}
	served = append(bytes.Clone(raw), 'x')
	if v := g.tried("s1", in); v.State != "failed" {
		t.Fatalf("%+v", v)
	}
	served = raw
	view := g.tried("s1", in)
	if view.State != "ok" {
		t.Fatalf("%+v", view)
	}
	job, err := g.web.Restore(context.Background(), "s1", "1", RestoreIn{Try: view.ID, Name: "panel.example.com", Code: "123456", Passphrase: pass}, false)
	if err != nil {
		t.Fatal(err)
	}
	g.restart(job)
	if err := filepath.WalkDir(g.data, func(path string, d fs.DirEntry, err error) error {
		if err != nil || !d.Type().IsRegular() {
			return err
		}
		b, err := os.ReadFile(path)
		if bytes.Contains(b, []byte(pass)) {
			t.Errorf("the passphrase is in %s", path)
		}
		return err
	}); err != nil {
		t.Fatal(err)
	}
}

// Neither a restore nor going back starts while a firewall change waits for Keep, also one
// that was made after the confirmation.
func TestNoRestoreWhileTheFirewallWaits(t *testing.T) {
	g := newWebRig(t)
	waits := true
	g.web.cfg.FirewallWaits = func() bool { return waits }
	view := g.tried("s1", TryIn{Source: SourceServer, Name: g.archive, Passphrase: pass})
	in := RestoreIn{Try: view.ID, Name: "panel.example.com", Code: "123456", Passphrase: pass}
	if _, err := g.web.Restore(context.Background(), "s1", "1", in, false); err == nil || !strings.Contains(err.Error(), "waiting for Keep") {
		t.Fatal(err)
	}
	waits = false
	job, err := g.web.Restore(context.Background(), "s1", "1", in, false)
	if err != nil {
		t.Fatal(err)
	}
	waits = true
	err = g.web.Run(limited(t), jobs.Job{ID: job})
	if err == nil || !strings.Contains(err.Error(), "waiting for Keep") || g.run.closed != 0 || g.projects() != "blog shop" {
		t.Fatal(err, g.run.closed, g.projects())
	}
}

// Nor while a change of SSH waits (plan 0060 D3), and it says which.
func TestNoRestoreWhileAnSSHChangeWaits(t *testing.T) {
	g := newWebRig(t)
	waits := true
	g.web.cfg.SSHWaits = func() bool { return waits }
	view := g.tried("s1", TryIn{Source: SourceServer, Name: g.archive, Passphrase: pass})
	in := RestoreIn{Try: view.ID, Name: "panel.example.com", Code: "123456", Passphrase: pass}
	if _, err := g.web.Restore(context.Background(), "s1", "1", in, false); err == nil || !strings.Contains(err.Error(), "SSH change is waiting for Keep") {
		t.Fatal(err)
	}
	waits = false
	job, err := g.web.Restore(context.Background(), "s1", "1", in, false)
	if err != nil {
		t.Fatal(err)
	}
	waits = true
	err = g.web.Run(limited(t), jobs.Job{ID: job})
	if err == nil || !strings.Contains(err.Error(), "SSH change is waiting for Keep") || g.run.closed != 0 || g.projects() != "blog shop" {
		t.Fatal(err, g.run.closed, g.projects())
	}
}
