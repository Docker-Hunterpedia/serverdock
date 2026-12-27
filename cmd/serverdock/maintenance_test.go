package main

import (
	"context"
	"encoding/json"
	"errors"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/actions"
	"github.com/Docker-Hunterpedia/serverdock/internal/housekeeping"
	"github.com/Docker-Hunterpedia/serverdock/internal/jobs"
)

func admin() actions.Actor {
	return actions.UserActor("1", actions.RoleAdmin, actions.ScopeAdmin, time.Time{})
}

func maintStatus(t *testing.T, a serverAddrs) housekeeping.MaintenanceOut {
	t.Helper()
	res, err := a.reg.Invoke(context.Background(), admin(), "system.maintenance", json.RawMessage(`{}`), actions.Options{})
	if err != nil {
		t.Fatal(err)
	}
	return res.Out.(housekeeping.MaintenanceOut)
}

func hasItem(out housekeeping.MaintenanceOut, code string) bool {
	for _, it := range out.Attention {
		if it.Code == code {
			return true
		}
	}
	return false
}

// The housekeeping job: one queued row at start (no timer of its own); run now, it
// checks for an update and, once a passphrase is set, writes a verified archive; the
// local-only notice then shows, and "no state backup exists" before that.
func TestHousekeepingJobBacksUpAndChecksForUpdates(t *testing.T) {
	f := newRelFixture(t, suNew, newBinary, nil)
	data := installedData(t)
	withVersion(t, suOld)
	a, stop := startServer(t, suConfig(t, data, f, selfCheckOK(suNew)))
	defer stop()
	a.sched.OpenGate()
	waitFor(t, "the housekeeping row", func() bool {
		_, ok, _ := a.jobStore.QueuedSystem(context.Background(), jobs.KindHousekeeping)
		return ok
	})
	out := maintStatus(t, a)
	if out.Backup.PassphraseSet || !hasItem(out, "state_backup_none") || hasItem(out, "state_backup_local_only") {
		t.Fatalf("before a passphrase: %+v", out)
	}
	// A passphrase below the minimum is refused; a weak one is only set when accepted.
	if _, err := a.db.W.Exec(`DELETE FROM meta WHERE key = ?`, metaBackupKey); err != nil {
		t.Fatal(err)
	}
	// The passphrase action keeps the public key and the sealed MAC key (M1).
	if _, err := a.reg.Invoke(context.Background(), actions.UserActor("1", actions.RoleAdmin, actions.ScopeAdmin, time.Now().Add(time.Hour)).WithCode(time.Now().Add(time.Minute)), "state.set_passphrase", json.RawMessage(`{"passphrase":`+strconv.Quote(testPass)+`,"accept_weak":true}`), actions.Options{}); err != nil {
		t.Fatal(err)
	}
	var sealedMAC string
	if err := a.db.R.QueryRow(`SELECT value FROM meta WHERE key = ?`, metaBackupMAC).Scan(&sealedMAC); err != nil || sealedMAC == "" {
		t.Fatalf("the sealed MAC key was not kept: %v", err)
	}
	// M8's disk cleanup and image update check need Docker, which this test has not:
	// with their switches off (housekeeping.set) they run as "skipped" tasks of the job.
	for _, k := range []string{"housekeeping.auto_cleanup", "housekeeping.update_check"} {
		if _, err := a.db.W.Exec(`INSERT INTO meta(key, value) VALUES (?, '0') ON CONFLICT(key) DO UPDATE SET value = '0'`, k); err != nil {
			t.Fatal(err)
		}
	}
	res, err := a.reg.Invoke(context.Background(), admin(), "housekeeping.run_now", json.RawMessage(`{}`), actions.Options{})
	if err != nil {
		t.Fatal(err)
	}
	id := res.Out.(housekeeping.QueuedOut).JobID
	waitFor(t, "the housekeeping job", func() bool { st, _ := jobRow(t, data, id); return st == jobs.StateSucceeded })
	out = maintStatus(t, a)
	if len(out.Backup.Archives) != 1 || !hasItem(out, "state_backup_local_only") || hasItem(out, "state_backup_none") {
		t.Fatalf("after the run: %+v", out)
	}
	if out.Update.Latest != suNew || !out.Update.Newer {
		t.Fatalf("update check: %+v", out.Update)
	}
	for _, task := range []string{housekeeping.TaskDiskCleanup, housekeeping.TaskImageUpdates} {
		if r, ok, _ := housekeeping.Last(context.Background(), a.db.R, task); !ok || r.Outcome != housekeeping.Skipped {
			t.Fatalf("%s: %+v %v", task, r, ok)
		}
	}
	if r, ok, _ := housekeeping.Last(context.Background(), a.db.R, housekeeping.TaskCertificates); !ok || r.Outcome != housekeeping.OK {
		t.Fatalf("certificates: %+v %v", r, ok)
	}
	// The next run is queued 24 h later on the same timer.
	at, ok, _ := a.jobStore.QueuedSystem(context.Background(), jobs.KindHousekeeping)
	if !ok || time.Until(at) < 23*time.Hour {
		t.Fatalf("next run %v %v", at, ok)
	}
	// Turning the update check off works through the action.
	// (housekeeping.set_task needs a fresh two-factor code since plan 0018.)
	fresh := actions.UserActor("1", actions.RoleAdmin, actions.ScopeAdmin, time.Now().Add(time.Hour))
	if _, err := a.reg.Invoke(context.Background(), fresh, "housekeeping.set_task", json.RawMessage(`{"task":"update_check","on":false}`), actions.Options{}); err != nil {
		t.Fatal(err)
	}
	if on, _ := housekeeping.Enabled(context.Background(), a.db.R, housekeeping.TaskUpdateCheck); on {
		t.Fatal("the update check is still on")
	}
}

// The attention items: no passphrase; newest archive older than about 48 h (the daily
// task turned off); a local archive is never called off-site.
func TestAttentionItems(t *testing.T) {
	now := time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)
	old := now.Add(-50 * time.Hour)
	o := housekeeping.MaintenanceOut{Backup: housekeeping.BackupStatusOut{PassphraseSet: true, Archives: []housekeeping.ArchiveOut{{Name: "a", Created: old}}, Newest: &old, Stale: true}}
	items := attention(o, now)
	codes := map[string]string{}
	for _, it := range items {
		codes[it.Code] = it.Text
	}
	if !strings.Contains(codes["state_backup_stale"], "more than 48 hours") {
		t.Errorf("stale: %v", codes)
	}
	if !strings.Contains(codes["state_backup_local_only"], "only on this server") {
		t.Errorf("local only: %v", codes)
	}
	for _, it := range items {
		if strings.Contains(strings.ToLower(it.Text), "off-site") {
			t.Errorf("a local archive was called off-site: %q", it.Text)
		}
	}
	since := now.Add(-time.Hour)
	o = housekeeping.MaintenanceOut{Update: housekeeping.UpdateStatusOut{DeferredSince: &since, BlockedBy: "deploy job 7 (service:3)", Last: &housekeeping.UpdateLastOut{From: "0.1.0", To: "0.2.0", Outcome: "rolled_back"}}}
	codes = map[string]string{}
	for _, it := range attention(o, now) {
		codes[it.Code] = it.Text
	}
	if !strings.Contains(codes["update_deferred"], "Update deferred since 2026-12-10 11:00 UTC, blocked by deploy job 7") {
		t.Errorf("deferred: %q", codes["update_deferred"])
	}
	if !strings.Contains(codes["update_rolled_back"], "discarded") || codes["state_backup_none"] == "" {
		t.Errorf("rolled back / no backup: %v", codes)
	}
}

// state.set_passphrase: a weak passphrase is not set unless accepted; tokens, stale sessions and
// sessions without a recent code are refused (ADR 0052).
func TestSetPassphraseRules(t *testing.T) {
	f := newRelFixture(t, suNew, newBinary, nil)
	withVersion(t, suOld)
	a, stop := startServer(t, suConfig(t, installedData(t), f, selfCheckOK(suNew)))
	defer stop()
	signedIn := actions.UserSessionActor("1", "sess", actions.RoleAdmin, actions.ScopeAdmin, time.Now().Add(time.Hour))
	fresh := signedIn.WithCode(time.Now().Add(time.Minute))
	inv := func(actor actions.Actor, raw string) (housekeeping.SetPassphraseOut, error) {
		res, err := a.reg.Invoke(context.Background(), actor, "state.set_passphrase", json.RawMessage(raw), actions.Options{})
		if err != nil {
			return housekeeping.SetPassphraseOut{}, err
		}
		return res.Out.(housekeeping.SetPassphraseOut), nil
	}
	if _, err := inv(fresh, `{"passphrase":"too short"}`); err == nil {
		t.Error("a short passphrase was accepted")
	}
	out, err := inv(fresh, `{"passphrase":"password1234"}`)
	if err != nil || out.Set || len(out.Warnings) == 0 {
		t.Fatalf("weak: %+v %v", out, err)
	}
	if out, err := inv(fresh, `{"passphrase":"password1234","accept_weak":true}`); err != nil || !out.Set {
		t.Fatalf("weak accepted: %+v %v", out, err)
	}
	if _, err := inv(actions.TokenActor("t", actions.RoleAdmin, actions.ScopeAdmin), `{"passphrase":"plum Kettle 7 river-orbit"}`); err == nil {
		t.Error("a token set the passphrase")
	}
	stale := actions.UserSessionActor("1", "sess", actions.RoleAdmin, actions.ScopeAdmin, time.Now().Add(-time.Minute))
	if _, err := inv(stale, `{"passphrase":"plum Kettle 7 river-orbit"}`); err == nil {
		t.Error("a session whose sign-in no longer counts set the passphrase")
	}
	for name, who := range map[string]actions.Actor{"no recent code": signedIn, "an old code": signedIn.WithCode(time.Now().Add(-time.Minute))} {
		var de *actions.DeniedError
		if _, err := inv(who, `{"passphrase":"plum Kettle 7 river-orbit"}`); !errors.As(err, &de) || de.Code != "mfa_required" {
			t.Errorf("%s: %v", name, err)
		}
	}
	if _, err := a.reg.Invoke(context.Background(), stale, "system.update", json.RawMessage(`{}`), actions.Options{}); err == nil {
		t.Error("a session without fresh 2FA started an update")
	}
}
