package alerts

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/actions"
	"github.com/Docker-Hunterpedia/serverdock/internal/audit"
	"github.com/Docker-Hunterpedia/serverdock/internal/notify"
	"github.com/Docker-Hunterpedia/serverdock/internal/store"
	"github.com/Docker-Hunterpedia/serverdock/internal/store/storetest"
)

type fakeSender struct {
	mu    sync.Mutex
	chans []notify.Channel
	sent  []notify.Message
	fail  bool
}

func (f *fakeSender) Enabled(context.Context) ([]notify.Channel, error) { return f.chans, nil }
func (f *fakeSender) SendTo(_ context.Context, _ notify.Channel, m notify.Message) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.fail {
		return errors.New("down")
	}
	f.sent = append(f.sent, m)
	return nil
}
func (f *fakeSender) count() int { f.mu.Lock(); defer f.mu.Unlock(); return len(f.sent) }

type clock struct {
	mu sync.Mutex
	t  time.Time
}

func (c *clock) Now() time.Time      { c.mu.Lock(); defer c.mu.Unlock(); return c.t }
func (c *clock) add(d time.Duration) { c.mu.Lock(); c.t = c.t.Add(d); c.mu.Unlock() }

func rig(t *testing.T) (*Engine, *fakeSender, *clock, *store.Store) {
	t.Helper()
	st := storetest.Open(t)
	f := &fakeSender{chans: []notify.Channel{{ID: 1, Name: "ops", Kind: notify.KindWebhook, Sealed: true}}}
	c := &clock{t: time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)}
	e := &Engine{DB: st, Sender: f, Now: c.Now}
	t.Cleanup(e.Close)
	return e, f, c, st
}

func exec(t *testing.T, st *store.Store, q string, args ...any) {
	t.Helper()
	if _, err := st.W.Exec(q, args...); err != nil {
		t.Fatal(err)
	}
}

// seedService makes project shop, service api (id 1) with an active deploy (id 1).
func seedService(t *testing.T, st *store.Store) {
	t.Helper()
	ts := "2026-12-10T12:00:00.000Z"
	exec(t, st, `INSERT INTO projects(id, name, created_at) VALUES (1, 'shop', ?)`, ts)
	exec(t, st, `INSERT INTO services(id, project_id, name, image_ref, health_kind, health_timeout_s, health_passes, strategy, drain_s, stop_grace_s, created_at, updated_at, memory_mb)
		VALUES (1, 1, 'api', 'nginx:1', 'running', 60, 3, 'blue_green', 10, 10, ?, ?, 100)`, ts, ts)
	exec(t, st, `INSERT INTO deploys(id, service_id, number, kind, snapshot_json, status, actor_kind, actor_id, created_at) VALUES (1, 1, 1, 'deploy', '{}', 'succeeded', 'user', '1', ?)`, ts)
	exec(t, st, `UPDATE services SET active_deploy_id = 1 WHERE id = 1`)
}

// An open loud alert is sent once, then as a reminder after 24 hours (plan 0026 B).
func TestDedupeOnePerKeyPerHour(t *testing.T) {
	e, f, c, st := rig(t)
	a := Alert{Key: "disk_low:data", Kind: KindDiskLow, Title: "Disk space low", Detail: "x"}
	for i := 0; i < 5; i++ {
		e.Raise(a)
	}
	e.Wait()
	if f.count() != 1 {
		t.Fatalf("sent %d, want 1", f.count())
	}
	c.add(61 * time.Minute)
	e.Raise(a)
	e.Wait()
	if f.count() != 1 {
		t.Fatalf("after an hour: sent %d, want 1 (still open)", f.count())
	}
	c.add(24 * time.Hour)
	e.Raise(a)
	e.Wait()
	if f.count() != 2 {
		t.Fatalf("after a day: sent %d, want 2", f.count())
	}
	var count, supp int
	if err := st.R.QueryRow(`SELECT count, suppressed FROM alerts WHERE key = 'disk_low:data'`).Scan(&count, &supp); err != nil || count != 7 || supp != 5 {
		t.Fatalf("count %d suppressed %d %v", count, supp, err)
	}
}

// B5: each alert records what became of its last send: sent (to which channels, when),
// no channels, failed (with the channels' fixed reasons) or held back by the hourly cap;
// alerts.recent returns it. A deduplicated occurrence leaves the outcome as it was.
func TestAlertRecordsItsDeliveryOutcome(t *testing.T) {
	e, f, c, st := rig(t)
	state := func(key string) (st8, to, errText string, sent int64) {
		t.Helper()
		var s, tt, et *string
		var at *int64
		if err := st.R.QueryRow(`SELECT send_state, sent_to, send_error, last_sent_at FROM alerts WHERE key = ?`, key).Scan(&s, &tt, &et, &at); err != nil {
			t.Fatal(err)
		}
		deref := func(p *string) string {
			if p == nil {
				return ""
			}
			return *p
		}
		if at != nil {
			sent = *at
		}
		return deref(s), deref(tt), deref(et), sent
	}
	a := Alert{Key: "disk_low:data", Kind: KindDiskLow, Title: "Disk space low"}
	e.Raise(a)
	e.Wait()
	if s, to, et, at := state(a.Key); s != SendSent || to != "ops" || et != "" || at != c.Now().Unix() {
		t.Fatalf("sent: %q %q %q %d", s, to, et, at)
	}
	e.Raise(a) // deduplicated: the outcome stands
	e.Wait()
	if s, _, _, _ := state(a.Key); s != SendSent {
		t.Fatalf("dedupe changed the outcome to %q", s)
	}
	f.fail = true
	b := Alert{Key: "cert:x", Kind: KindCertExpiring, Title: "Certificate expiring"}
	e.Raise(b)
	e.Wait()
	if s, to, et, at := state(b.Key); s != SendFailed || to != "" || et != "ops: down" || at != 0 {
		t.Fatalf("failed: %q %q %q %d", s, to, et, at)
	}
	f.chans = nil
	e.Resolve(a.Key) // it healed and came back: a new occurrence, past the 1 h guard
	e.Wait()
	c.add(61 * time.Minute)
	e.Raise(a)
	e.Wait()
	if s, to, _, at := state(a.Key); s != SendNoChannels || to != "" || at == 0 {
		t.Fatalf("no channels: %q %q %d (the earlier send time stays)", s, to, at)
	}
	al, err := audit.New(st, slog.New(slog.DiscardHandler))
	if err != nil {
		t.Fatal(err)
	}
	reg := actions.New(al, slog.New(slog.DiscardHandler))
	Register(reg, st)
	res, err := reg.Invoke(context.Background(), actions.UserActor("1", actions.RoleAdmin, actions.ScopeRead, time.Now().Add(time.Hour)), "alerts.recent", []byte(`{}`), actions.Options{})
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]AlertOut{}
	for _, r := range res.Out.(RecentOut).Alerts {
		got[r.Title] = r
	}
	if r := got["Disk space low"]; r.SendState != SendNoChannels || r.LastSentAt == "" || len(r.SentTo) != 0 {
		t.Fatalf("recent: %+v", r)
	}
	if r := got["Certificate expiring"]; r.SendState != SendFailed || r.SendError != "ops: down" {
		t.Fatalf("recent: %+v", r)
	}
}

func TestHourlyCapSuppressesTheRest(t *testing.T) {
	e, f, _, st := rig(t)
	for i := 0; i < HourlyCap+10; i++ {
		e.Raise(Alert{Key: fmt.Sprintf("k:%d", i), Kind: KindDiskLow, Title: "t"})
	}
	e.Wait()
	if f.count() != HourlyCap {
		t.Fatalf("sent %d, want %d", f.count(), HourlyCap)
	}
	var capped int
	if err := st.R.QueryRow(`SELECT count(*) FROM alerts WHERE send_state = 'capped' AND last_sent_at IS NULL`).Scan(&capped); err != nil || capped != 10 {
		t.Fatalf("capped %d %v", capped, err)
	}
}

func TestFailedSendIsRetriedOnTheNextOccurrence(t *testing.T) {
	e, f, _, _ := rig(t)
	f.fail = true
	a := Alert{Key: "x", Kind: KindDiskLow, Title: "t"}
	e.Raise(a)
	e.Wait()
	f.fail = false
	e.Raise(a)
	e.Wait()
	if f.count() != 1 {
		t.Fatalf("sent %d, want 1 (the failed send is not a dedupe)", f.count())
	}
}

func TestUnhealthyOnlyForTheLiveVersionOutsideAJob(t *testing.T) {
	e, f, _, st := rig(t)
	seedService(t, st)
	e.ContainerChanged(1, 2, "exited") // not the live deploy
	e.ContainerChanged(1, 1, "running")
	e.Wait()
	if f.count() != 0 {
		t.Fatalf("sent %d", f.count())
	}
	exec(t, st, `INSERT INTO jobs(kind, lock_key, state, actor_kind, actor_id, actor_blob, enqueued_at, payload_json, run_after, timeout_s, created_at)
		VALUES ('restart', 'service:1', 'running', 'user', '1', 'x', 'now', '{}', 'now', 60, 'now')`)
	e.ContainerChanged(1, 1, "exited") // a restart job stops it on purpose
	e.Wait()
	if f.count() != 0 {
		t.Fatalf("an alert during a job: %d", f.count())
	}
	exec(t, st, `UPDATE jobs SET state = 'succeeded'`)
	e.ContainerChanged(1, 1, "exited")
	e.Wait()
	if f.count() != 1 || !strings.Contains(f.sent[0].Title, "Service stopped: shop/api") {
		t.Fatalf("sent %+v", f.sent)
	}
	e.ContainerChanged(1, 1, "running")
	e.Wait()
	var resolved *int64
	_ = st.R.QueryRow(`SELECT resolved_at FROM alerts WHERE key = 'service_unhealthy:1'`).Scan(&resolved)
	if resolved == nil {
		t.Fatal("running again did not resolve the alert")
	}
}

func TestDeployFailureAlertsOnlyWhenFinal(t *testing.T) {
	e, f, _, st := rig(t)
	seedService(t, st)
	e.DeployFinished(1, 7, "failed", "pull", "pull_failed", false) // a retry follows
	e.Wait()
	if f.count() != 0 {
		t.Fatal("alerted before the last attempt")
	}
	e.DeployFinished(1, 7, "failed", "health", "health_failed", true)
	e.Wait()
	if f.count() != 1 || !strings.Contains(f.sent[0].Text, "Deploy #7 of shop/api failed at the health stage (health_failed)") {
		t.Fatalf("sent %+v", f.sent)
	}
}

func TestHighMemoryAgainstTheLimitAndUnknownNeverAlerts(t *testing.T) {
	e, f, _, st := rig(t)
	seedService(t, st)
	e.Rollup([]Usage{{Service: 1, CPU: math.NaN(), Mem: -1}}) // unknown: nothing
	e.Wait()
	if f.count() != 0 {
		t.Fatal("unknown usage alerted")
	}
	e.Rollup([]Usage{{Service: 1, CPU: math.NaN(), Mem: 95 << 20}}) // 95 % of the 100 MB limit
	e.Wait()
	if f.count() != 1 || !strings.Contains(f.sent[0].Title, "High memory: shop/api") {
		t.Fatalf("sent %+v", f.sent)
	}
}

func TestDiskLowAndUnreadableDisk(t *testing.T) {
	e, f, _, _ := rig(t)
	e.Disks([]Disk{{Name: "docker", Label: "Docker's data directory"}}) // unreadable: Total 0
	e.Disks([]Disk{{Name: "data", Label: "data", Free: 1 << 30, Total: 100 << 30}})
	e.Wait()
	if f.count() != 1 || !strings.Contains(f.sent[0].Text, "1.0 GiB free") {
		t.Fatalf("sent %+v", f.sent)
	}
}

func TestCertExpiry(t *testing.T) {
	e, f, c, _ := rig(t)
	now := c.Now()
	e.Certs([]Cert{
		{Domain: "ok.example.com", NotAfter: now.Add(60 * 24 * time.Hour)},
		{Domain: "soon.example.com", NotAfter: now.Add(5 * 24 * time.Hour)},
		{Domain: "unknown.example.com"},
	})
	e.Wait()
	if f.count() != 1 || !strings.Contains(f.sent[0].Title, "expires in 5 days: soon.example.com") {
		t.Fatalf("sent %+v", f.sent)
	}
}

func TestNoGoroutineWhenIdle(t *testing.T) {
	e, _, _, _ := rig(t)
	e.Raise(Alert{Key: "a", Kind: KindDiskLow, Title: "t"})
	e.Wait()
	e.mu.Lock()
	running := e.running
	e.mu.Unlock()
	if running {
		t.Fatal("the worker is still running with an empty queue")
	}
}

// A failed restore test alerts once per database with ServerDock's reason, apart from the
// alert of a failed backup; a test that passes clears it and sends nothing.
func TestRestoreTestFailureAlertsAndPassClears(t *testing.T) {
	e, f, _, st := rig(t)
	seedService(t, st)
	e.RestoreTestFinished(1, "passed", "42 tables")
	e.RestoreTestFinished(1, "failed", "the restore command failed (exit 1)")
	e.Wait()
	if f.count() != 1 || f.sent[0].Kind != KindRestoreTestFailed || !strings.Contains(f.sent[0].Text, "A test restore of a backup of shop/api failed: the restore command failed (exit 1). The live database was not touched") {
		t.Fatalf("sent %+v", f.sent)
	}
	e.BackupFinished(1, true, false, 0) // a good backup says nothing about the test
	e.Wait()
	resolved := func() (v any) {
		if err := st.R.QueryRow(`SELECT resolved_at FROM alerts WHERE key = 'restore_test_failed:1'`).Scan(&v); err != nil {
			t.Fatal(err)
		}
		return v
	}
	if resolved() != nil {
		t.Fatal("a backup cleared the alert of the test")
	}
	e.RestoreTestFinished(1, "passed", "42 tables")
	e.Wait()
	if resolved() == nil || f.count() != 1 {
		t.Fatalf("resolved %v, sent %+v", resolved(), f.sent)
	}
}

// A test that did not run is not told like a backup that cannot be restored, and does not
// touch the alert of one; a test that passes clears both.
func TestRestoreTestThatDidNotRun(t *testing.T) {
	e, f, c, st := rig(t)
	seedService(t, st)
	open := func() (n int) {
		_ = st.R.QueryRow(`SELECT count(*) FROM alerts WHERE resolved_at IS NULL`).Scan(&n)
		return n
	}
	e.RestoreTestFinished(1, "failed", "the restore command failed (exit 1)")
	e.RestoreTestFinished(1, "not_run", "not enough free memory: 312 MB are free")
	e.Wait()
	c.add(26 * time.Hour)
	e.RestoreTestFinished(1, "not_run", "not enough free memory: 298 MB are free") // the next night
	e.Wait()
	if f.count() != 2 || !f.sent[1].Quiet || strings.Contains(f.sent[1].Text, "312") || open() != 2 || !strings.Contains(f.sent[1].Title, "Restore test did not run") || !strings.Contains(f.sent[1].Text, "says nothing about the backup") || strings.Contains(f.sent[1].Text, "failed") {
		t.Fatalf("%d open, sent %+v", open(), f.sent)
	}
	e.RestoreTestFinished(1, "passed", "42 tables")
	e.Wait()
	if f.count() != 2 || open() != 0 {
		t.Fatalf("%d open, sent %+v", open(), f.sent)
	}
	e.RestoreTestFinished(1, "not_run", "the backup storage did not answer: s3: get object: HTTP 503 (SlowDown)")
	e.Wait()
	if f.count() != 3 || !strings.Contains(f.sent[2].Text, "was not tested: the backup storage did not answer. This says") {
		t.Fatalf("sent %+v", f.sent)
	}
}

// Phase 1 integration: a failed backup (M6) alerts once per database; a success clears
// it and sends nothing.
func TestBackupFailureAlertsAndSuccessClears(t *testing.T) {
	e, f, _, st := rig(t)
	seedService(t, st)
	e.BackupFinished(1, false, false, 0) // a good backup: nothing to send
	e.Wait()
	if f.count() != 0 {
		t.Fatalf("a good backup sent %+v", f.sent)
	}
	e.BackupFinished(1, true, true, 0)
	e.Wait()
	if f.count() != 1 || f.sent[0].Kind != KindBackupFailed || !strings.Contains(f.sent[0].Text, "The scheduled backup of shop/api failed") {
		t.Fatalf("sent %+v", f.sent)
	}
	e.BackupFinished(1, false, false, 0)
	e.Wait()
	var resolved any
	if err := st.R.QueryRow(`SELECT resolved_at FROM alerts WHERE key = 'backup_failed:1'`).Scan(&resolved); err != nil || resolved == nil {
		t.Fatalf("not resolved: %v %v", resolved, err)
	}
	if f.count() != 1 {
		t.Fatalf("the success sent a notification: %+v", f.sent)
	}
}

// Phase 1 integration: a ShieldDock episode is sent once, however often it is raised and
// however long it stays open; a new episode (another opening time) is sent again.
func TestShieldEpisodeIsSentOncePerEpisode(t *testing.T) {
	e, f, c, _ := rig(t)
	for i := 0; i < 3; i++ {
		e.ShieldEpisode("sign_in_surge:panel:1765368000", "ShieldDock: many failed sign-ins", "x")
		c.add(2 * time.Hour)
	}
	e.Wait()
	if f.count() != 1 || f.sent[0].Kind != KindShield {
		t.Fatalf("sent %+v", f.sent)
	}
	e.ShieldEpisode("sign_in_surge:panel:1765400000", "ShieldDock: many failed sign-ins", "x")
	e.Wait()
	if f.count() != 2 {
		t.Fatalf("a new episode was not sent: %d", f.count())
	}
}

// Close drops what is queued, cancels the item being handled and returns within
// CloseWait even if that item ignores its context.
func TestCloseIsBoundedAndDropsTheQueue(t *testing.T) {
	e := &Engine{}
	started := make(chan struct{})
	release := make(chan struct{})
	defer close(release)
	var ran atomic.Int32
	e.enqueue(func(ctx context.Context) { close(started); <-release })
	e.enqueue(func(context.Context) { ran.Add(1) })
	<-started
	old := CloseWait
	CloseWait = 100 * time.Millisecond
	t.Cleanup(func() { CloseWait = old })
	start := time.Now()
	e.Close()
	if d := time.Since(start); d > 2*time.Second {
		t.Fatalf("Close took %v", d)
	}
	e.enqueue(func(context.Context) { ran.Add(1) }) // after Close: refused
	if ran.Load() != 0 {
		t.Fatal("a queued fact ran after Close")
	}
	// An item that honours its context ends at once.
	e2 := &Engine{}
	started2 := make(chan struct{})
	e2.enqueue(func(ctx context.Context) { close(started2); <-ctx.Done() })
	<-started2
	CloseWait = 5 * time.Second
	start = time.Now()
	e2.Close()
	if d := time.Since(start); d > time.Second {
		t.Fatalf("Close of a cancellable item took %v", d)
	}
}

func openAlertKeys(t *testing.T, st *store.Store) string {
	t.Helper()
	rows, err := st.R.Query(`SELECT key FROM alerts WHERE resolved_at IS NULL ORDER BY key`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var keys []string
	for rows.Next() {
		var k string
		_ = rows.Scan(&k)
		keys = append(keys, k)
	}
	return strings.Join(keys, ",")
}

// Plan 0027, D12: a stored certificate in use raises one alert per certificate naming up to five
// domains; an unused one raises none; Let's Encrypt domains keep their per-domain key.
func TestStoredCertificateAlertsAndTheResolveRule(t *testing.T) {
	e, f, c, st := rig(t)
	now := c.Now()
	soon := now.Add(5 * 24 * time.Hour)
	var cs []Cert
	for _, d := range []string{"a.example.com", "b.example.com", "c.example.com", "d.example.com", "e.example.com", "f.example.com", "g.example.com"} {
		cs = append(cs, Cert{Domain: d, Upload: true, NotAfter: soon, StoredID: 7, StoredName: "wild"})
	}
	cs = append(cs, Cert{Domain: "le.example.com", NotAfter: soon}, Cert{Domain: "ok.example.com", Upload: true, NotAfter: now.Add(90 * 24 * time.Hour), StoredID: 8, StoredName: "fine"})
	// An alert from before the move, keyed by domain: the domain now uses a stored certificate.
	e.Raise(Alert{Key: "cert_expiring:a.example.com", Kind: KindCertExpiring, Title: "old"})
	e.Wait()
	f.sent = nil
	e.Certs(cs)
	e.Wait()
	if got := openAlertKeys(t, st); got != "cert_expiring:cert:7,cert_expiring:le.example.com" {
		t.Fatalf("open alerts: %s", got)
	}
	var detail string
	if err := st.R.QueryRow(`SELECT detail FROM alerts WHERE key = 'cert_expiring:cert:7'`).Scan(&detail); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(detail, "a.example.com, b.example.com, c.example.com, d.example.com, e.example.com and 2 more") ||
		!strings.Contains(detail, "It is a stored certificate: replace it in Settings > Certificates.") || strings.Contains(detail, "g.example.com") {
		t.Errorf("detail: %q", detail)
	}
	titles := ""
	for _, m := range f.sent {
		titles += m.Title + "|"
	}
	if !strings.Contains(titles, "Certificate expires in 5 days: wild") {
		t.Errorf("titles: %s", titles)
	}
	// An unused certificate is not in the input at all: no alert (and none is raised for 8, which is fine).
	// The certificate is detached: the next run has no entry for id 7, and the alert is resolved.
	e.Certs([]Cert{{Domain: "le.example.com", NotAfter: soon}})
	e.Wait()
	if got := openAlertKeys(t, st); got != "cert_expiring:le.example.com" {
		t.Fatalf("after the detach: %s", got)
	}
	// A deleted certificate's open alert is resolved by a run with nothing at all.
	e.Raise(Alert{Key: "cert_expiring:cert:9", Kind: KindCertExpiring, Title: "gone"})
	e.Wait()
	e.Certs(nil)
	e.Wait()
	if got := openAlertKeys(t, st); got != "cert_expiring:le.example.com" {
		t.Errorf("after an empty run: %s", got)
	}
	// Expired: the title and the browsers line.
	e.Certs([]Cert{{Domain: "x.example.com", Upload: true, NotAfter: now.Add(-48 * time.Hour), StoredID: 3, StoredName: "old"}})
	e.Wait()
	var title string
	if err := st.R.QueryRow(`SELECT title FROM alerts WHERE key = 'cert_expiring:cert:3'`).Scan(&title); err != nil || title != "Certificate expired: old" {
		t.Errorf("%q %v", title, err)
	}
}

// An upload domain with no stored certificate (its key was lost at the move) has no end date:
// the per-domain alert an older run raised is resolved, and an automatic domain with an unknown
// date keeps its alert untouched.
func TestUploadDomainWithoutAStoredCertificateResolvesItsOldAlert(t *testing.T) {
	e, _, _, st := rig(t)
	e.Raise(Alert{Key: "cert_expiring:lost.example.com", Kind: KindCertExpiring, Title: "old"})
	e.Raise(Alert{Key: "cert_expiring:auto.example.com", Kind: KindCertExpiring, Title: "old"})
	e.Wait()
	e.Certs([]Cert{{Domain: "lost.example.com", Upload: true}, {Domain: "auto.example.com"}})
	e.Wait()
	if got := openAlertKeys(t, st); got != "cert_expiring:auto.example.com" {
		t.Errorf("open alerts: %s", got)
	}
}

// Plan 0037: a failing scheduled job is one alert until it runs well again.
func TestFailedTaskAlertsOnceAndSuccessClears(t *testing.T) {
	e, f, _, st := rig(t)
	seedService(t, st)
	const key = "task_failed:cron:7"
	e.TaskFinished(key, 1, "nightly", "it ended with exit code 1", true)
	e.TaskFinished(key, 1, "nightly", "it ended with exit code 1", true)
	e.Wait()
	if f.count() != 1 || f.sent[0].Kind != KindTaskFailed || !strings.Contains(f.sent[0].Text, `"nightly" of shop/api failed: it ended with exit code 1`) {
		t.Fatalf("sent %+v", f.sent)
	}
	e.TaskFinished(key, 1, "nightly", "", false)
	e.TaskFinished("task_failed:after_deploy:1", 1, "", "it ran longer than 1m0s", true)
	e.Wait()
	var open int
	if err := st.R.QueryRow(`SELECT COUNT(*) FROM alerts WHERE resolved_at IS NULL`).Scan(&open); err != nil || open != 1 {
		t.Fatalf("%d open, %v", open, err)
	}
	if f.count() != 2 || !strings.Contains(f.sent[1].Text, "is live, but the command after its deploy failed") {
		t.Fatalf("sent %+v", f.sent)
	}
}

// Plan 0042: a volume copy's problem alerts once per volume, and a good copy clears only its
// own volume's alert and sends nothing.
func TestVolumeCopyProblemsAlertPerVolume(t *testing.T) {
	e, f, _, st := rig(t)
	seedService(t, st)
	open := func() (n int) {
		if err := st.R.QueryRow(`SELECT count(*) FROM alerts WHERE resolved_at IS NULL AND kind = ?`, KindBackupFailed).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	e.VolumeCopyFinished(1, "data", "") // a good copy: nothing to send
	e.VolumeCopyFinished(1, "data", "the upload made no progress")
	e.VolumeCopyFinished(1, "media", "the copy did not finish within its time limit")
	e.Wait()
	if f.count() != 2 || open() != 2 || f.sent[0].Kind != KindBackupFailed || !strings.Contains(f.sent[0].Text, "the upload made no progress") {
		t.Fatalf("%d open, sent %+v", open(), f.sent)
	}
	e.VolumeCopyFinished(1, "data", "")
	e.Wait()
	if open() != 1 || f.count() != 2 {
		t.Fatalf("%d open, sent %+v", open(), f.sent)
	}
}

// Where writes may be in a volume a person can delete, the alert says it.
func TestDeployFailureAlertSaysWhereTheWritesAre(t *testing.T) {
	e, f, _, st := rig(t)
	seedService(t, st)
	seedDeploy(t, st, 7, store.NewDataNote+"; it did not start")
	e.DeployFinished(1, 7, "failed", "health", "health_failed", true)
	e.Wait()
	if f.count() != 1 || !strings.Contains(f.sent[0].Text, "in its kept volume") {
		t.Fatalf("sent %+v", f.sent)
	}
}

func seedDeploy(t *testing.T, st *store.Store, number int, reason string) {
	t.Helper()
	exec(t, st, `INSERT INTO deploys(service_id, number, kind, snapshot_json, status, reason, actor_kind, actor_id, created_at) VALUES (1, ?, 'deploy', '{}', 'failed', ?, 'user', '1', 'x')`, number, reason)
}

// A notice of something done again on purpose is sent each time, also just after it was
// resolved, and leaves the slots kept for failures alone.
func TestEveryIsSentEachTimeAndSparesTheReserve(t *testing.T) {
	e, f, _, _ := rig(t)
	a := Alert{Key: "port_opened_by_token:tcp:5000", Kind: KindPortOpenedByToken, Title: "An API token opened tcp port 5000", Event: true, Every: true}
	for range 2 {
		e.Raise(a)
		e.Resolve(a.Key)
	}
	e.Raise(a)
	e.Raise(a) // the same again while open
	e.Wait()
	if f.count() != 4 {
		t.Fatalf("sent %d, want 4", f.count())
	}
	for range HourlyCap {
		e.Raise(a)
	}
	e.Wait()
	before := f.count()
	if before >= HourlyCap {
		t.Fatalf("it took the reserve: %d sent", before)
	}
	e.Raise(Alert{Key: "backup_failed:1", Kind: KindBackupFailed, Title: "Backup failed", Event: true})
	e.Wait()
	if f.count() != before+1 {
		t.Fatal("a failed backup is not sent")
	}
}

// A preview's app raises no alert (plan 0045).
func TestPreviewServiceRaisesNoAlert(t *testing.T) {
	e, f, _, st := rig(t)
	seedService(t, st)
	exec(t, st, `INSERT INTO previews(id, base_project, number, project_id, state, fork, head_ref, head_sha, event_at, provider, status_host, status_repo, expires_at, created_at, updated_at)
		VALUES (1, 'web', 1, 1, 'active', 0, 'b', ?, 'x', 'gitea', 'h', 'r', 'x', 'x', 'x')`, strings.Repeat("a", 40))
	e.BackupFinished(1, true, true, 0)
	e.TaskFinished("t", 1, "job", "why", true)
	e.DeployFinished(1, 1, "failed", "", "", true)
	e.Wait()
	if f.count() != 0 {
		t.Fatalf("sent %+v", f.sent)
	}
}

// A server that serves another certificate than recorded is said, also while the served one lasts long.
func TestCertDiffers(t *testing.T) {
	e, f, c, _ := rig(t)
	now := c.Now()
	e.Certs([]Cert{{Domain: "far.example.com", Upload: true, Differs: true, NotAfter: now.Add(200 * 24 * time.Hour)}})
	e.Wait()
	if f.count() != 1 || !strings.Contains(f.sent[0].Title, "Another certificate is served: far.example.com") {
		t.Fatalf("sent %+v", f.sent)
	}
	e.Certs([]Cert{{Domain: "old.example.com", Upload: true, Differs: true, NotAfter: now.Add(48 * time.Hour)}})
	e.Wait()
	last := f.sent[len(f.sent)-1]
	if !strings.Contains(last.Title, "expires in 2 days: old.example.com") || !strings.Contains(last.Text, "another certificate") {
		t.Fatalf("sent %+v", last)
	}
}

// The alert of a certificate made on a server says who can renew it: nobody uploads one.
func TestCertExpiryOfServerMadeCertificates(t *testing.T) {
	for want, c := range map[string]Cert{
		"make a new signing request":                  {Upload: true, Site: true},
		"The daily run could not sign it again":       {Upload: true, Site: true, Internal: true},
		"signed by the replaced authority Home: swit": {Upload: true, Site: true, Internal: true, Replaced: "Home"},
	} {
		e, f, clk, _ := rig(t)
		c.Domain, c.NotAfter = "a.example.com", clk.Now().Add(48*time.Hour)
		e.Certs([]Cert{c})
		e.Wait()
		if f.count() != 1 || !strings.Contains(f.sent[0].Text, want) || strings.Contains(f.sent[0].Text, "upload a new one") {
			t.Errorf("%s: %+v", want, f.sent)
		}
	}
}
