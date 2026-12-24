package main

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/actions"
	"github.com/Docker-Hunterpedia/serverdock/internal/audit"
	"github.com/Docker-Hunterpedia/serverdock/internal/backup"
	"github.com/Docker-Hunterpedia/serverdock/internal/backup/stream"
	"github.com/Docker-Hunterpedia/serverdock/internal/backup/stream/s3test"
	"github.com/Docker-Hunterpedia/serverdock/internal/housekeeping"
	"github.com/Docker-Hunterpedia/serverdock/internal/jobs"
	"github.com/Docker-Hunterpedia/serverdock/internal/secretbox"
	"github.com/Docker-Hunterpedia/serverdock/internal/statebackup"
	"github.com/Docker-Hunterpedia/serverdock/internal/store"
)

const offSecret = "off-site-secret-key-sentinel-0123"

// offKeyOnce is a real stored public key (made once, when first needed: the KDF is slow on purpose).
var offKeyOnce = sync.OnceValue(func() string {
	k, mac, err := statebackup.NewKey("plum Kettle 7 river-orbit lantern", nil)
	if err != nil {
		panic(err)
	}
	clear(mac)
	b, _ := json.Marshal(k)
	return string(b)
})

type fakeSource struct {
	mu      sync.Mutex
	info    backup.TargetInfo
	ok      bool
	infoErr error
	openErr error
	s3      offsiteS3
	opens   int
}

func (f *fakeSource) Info(context.Context) (backup.TargetInfo, bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.info, f.ok, f.infoErr
}

func (f *fakeSource) Open(context.Context) (offsiteS3, backup.TargetInfo, func(error) string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.opens++
	if f.openErr != nil {
		return nil, backup.TargetInfo{}, nil, f.openErr
	}
	return noCloseS3{f.s3}, f.info, func(e error) string { return strings.ReplaceAll(e.Error(), offSecret, "[redacted]") }, nil
}

// noCloseS3 lets one client serve several uploads in a test.
type noCloseS3 struct{ offsiteS3 }

func (noCloseS3) Close() {}

type offRig struct {
	t    *testing.T
	m    *maintenance
	fake *s3test.Fake
	src  *fakeSource
	reg  *actions.Registry
	now  time.Time
	n    int
}

func newOffRig(t *testing.T) *offRig {
	t.Helper()
	ctx := context.Background()
	st, err := store.Open(ctx, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	box, err := secretbox.New(bytes.Repeat([]byte{7}, 32))
	if err != nil {
		t.Fatal(err)
	}
	g := &offRig{t: t, fake: s3test.New(), now: time.Date(2026, 12, 11, 12, 0, 0, 0, time.UTC)}
	srv := httptest.NewServer(g.fake)
	t.Cleanup(srv.Close)
	client, err := stream.NewS3(stream.S3Config{Endpoint: srv.URL, Region: "us-east-1", Bucket: "b", AccessKey: "AK", SecretKey: offSecret, PathStyle: true, AllowHTTP: true}, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(client.Close)
	g.src = &fakeSource{info: backup.TargetInfo{Endpoint: srv.URL, Bucket: "b", Prefix: "srv1/"}, ok: true, s3: client}
	data := t.TempDir()
	g.m = &maintenance{data: data, st: st, jobs: jobs.NewStore(st, func() time.Time { return g.now }), log: slog.New(slog.DiscardHandler),
		now: func() time.Time { return g.now }, box: box, offsite: g.src, version: "0.1.0"}
	al, err := audit.New(st, slog.New(slog.DiscardHandler))
	if err != nil {
		t.Fatal(err)
	}
	g.reg = actions.New(al, slog.New(slog.DiscardHandler))
	housekeeping.RegisterActions(g.reg, housekeeping.ActionDeps{Status: g.m.status, Dismiss: g.m.dismiss, Setup: g.m.setup,
		SetPassphrase: g.m.setPassphrase, SetTask: func(ctx context.Context, task string, on bool) error {
			return housekeeping.SetTask(ctx, st, task, on, nil)
		}, RunNow: func(context.Context) (int64, error) { return 0, nil },
		CheckUpdate: func(context.Context) (housekeeping.UpdateCheckOut, error) { return housekeeping.UpdateCheckOut{}, nil },
		StartUpdate: func(context.Context, string) (int64, error) { return 0, nil }})
	return g
}

// archive writes a fake local archive (the upload does not look inside it) and returns its name.
func (g *offRig) archive(size int) string {
	g.t.Helper()
	g.n++
	g.now = g.now.Add(time.Hour)
	name := "state-" + g.now.Format("20060102T150405.000Z") + statebackup.Ext
	dir := filepath.Join(g.m.data, statebackup.StateDir)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		g.t.Fatal(err)
	}
	b := bytes.Repeat([]byte{byte(g.n)}, size)
	if err := os.WriteFile(filepath.Join(dir, name), b, 0o600); err != nil {
		g.t.Fatal(err)
	}
	return name
}

// strong makes the stored key and strength as a strong passphrase would.
func (g *offRig) setStrength(v string) {
	g.t.Helper()
	ctx := context.Background()
	if err := g.m.setMeta(ctx, metaBackupKey, offKeyOnce()); err != nil {
		g.t.Fatal(err)
	}
	if v == "" {
		_ = g.m.delMeta(ctx, metaKeyStrength)
	} else if err := g.m.setMeta(ctx, metaKeyStrength, v); err != nil {
		g.t.Fatal(err)
	}
}

func (g *offRig) remote() []remoteEntry {
	l, err := g.m.loadRemote(context.Background())
	if err != nil {
		g.t.Fatal(err)
	}
	return l
}

func (g *offRig) up(name string) (string, error) {
	return g.m.uploadState(context.Background(), name, offKeyOnce())
}

func TestOffsiteUploadVerifyAndKeyLayout(t *testing.T) {
	g := newOffRig(t)
	g.setStrength(strengthStrong)
	name := g.archive(3 << 20)
	msg, err := g.up(name)
	if err != nil || !strings.Contains(msg, "Uploaded off-site and verified; 1 copy kept there.") {
		t.Fatalf("%q %v", msg, err)
	}
	key := "srv1/serverdock-state/" + name
	if !bytes.Equal(g.fake.Object(key), mustRead(t, filepath.Join(g.m.data, statebackup.StateDir, name))) {
		t.Fatal("the object is not the archive, byte for byte")
	}
	if g.fake.MaxPart > stream.PartSize {
		t.Fatalf("a part of %d bytes (one part of %d is in flight)", g.fake.MaxPart, stream.PartSize)
	}
	l := g.remote()
	if len(l) != 1 || l[0].Key != key || l[0].KeyFP != keyFingerprint(offKeyOnce()) || len(l[0].KeyFP) != 16 || l[0].Bucket != "b" || l[0].Prefix != "srv1/" || l[0].Endpoint == "" || l[0].Size != 3<<20 || len(l[0].SHA256) != 64 {
		t.Fatalf("%+v", l)
	}
	if g.fake.Pending() != 0 {
		t.Fatal("an upload stays open")
	}
}

func mustRead(t *testing.T, p string) []byte {
	t.Helper()
	b, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// The stop reasons: no target, switch off, a weak or unknown passphrase. Nothing is uploaded.
func TestOffsiteStopsAreSaidAndNothingIsSent(t *testing.T) {
	ctx := context.Background()
	for name, c := range map[string]struct {
		prep func(g *offRig)
		want string
	}{
		"no target": {func(g *offRig) { g.setStrength(strengthStrong); g.src.ok = false }, "stored on this server only"},
		"switch off": {func(g *offRig) {
			g.setStrength(strengthStrong)
			_ = housekeeping.SetEnabled(ctx, g.m.st.W, housekeeping.TaskStateBackupUpload, false)
		}, "switched off"},
		"weak":         {func(g *offRig) { g.setStrength(strengthWeak) }, "wait for a stronger backup passphrase"},
		"unknown":      {func(g *offRig) { g.setStrength("") }, "wait for a stronger backup passphrase"},
		"no offsite":   {func(g *offRig) { g.setStrength(strengthStrong); g.m.offsite = nil }, "stored on this server only"},
		"garbage flag": {func(g *offRig) { g.setStrength("maybe") }, "wait for a stronger backup passphrase"},
	} {
		t.Run(name, func(t *testing.T) {
			g := newOffRig(t)
			c.prep(g)
			msg, err := g.up(g.archive(1000))
			if err != nil || !strings.Contains(msg, c.want) || len(g.fake.Keys()) != 0 || g.src.opens != 0 {
				t.Fatalf("%q %v keys=%v opens=%d", msg, err, g.fake.Keys(), g.src.opens)
			}
		})
	}
}

// An eighth upload deletes the oldest recorded copy of this target, and nothing else.
func TestOffsiteRetentionDeletesOnlyRecordedKeys(t *testing.T) {
	g := newOffRig(t)
	g.setStrength(strengthStrong)
	g.fake.Objects["srv1/serverdock-state/stranger.sdstate"] = []byte("not ours to delete")
	g.fake.Objects["other/serverdock-state/x"] = []byte("another prefix")
	var names []string
	for range 8 {
		n := g.archive(500)
		names = append(names, n)
		if _, err := g.up(n); err != nil {
			t.Fatal(err)
		}
	}
	keys := g.fake.Keys()
	if len(keys) != statebackup.Keep+2 {
		t.Fatalf("%d objects: %v", len(keys), keys)
	}
	if g.fake.Object("srv1/serverdock-state/"+names[0]) != nil && len(g.fake.Object("srv1/serverdock-state/"+names[0])) > 0 {
		t.Fatal("the oldest copy was not deleted")
	}
	if len(g.fake.Deleted) != 1 || g.fake.Deleted[0] != "srv1/serverdock-state/"+names[0] {
		t.Fatalf("deletes: %v", g.fake.Deleted)
	}
	if string(g.fake.Object("srv1/serverdock-state/stranger.sdstate")) == "" || string(g.fake.Object("other/serverdock-state/x")) == "" {
		t.Fatal("an object that was not recorded was touched")
	}
	if len(g.remote()) != statebackup.Keep {
		t.Fatalf("list: %d", len(g.remote()))
	}
}

// A refused delete (lock, restricted key) marks the copy, is not retried and does not fail the
// task; any other error is retried at the next run.
func TestOffsiteLockedAndFailedDeletes(t *testing.T) {
	g := newOffRig(t)
	g.setStrength(strengthStrong)
	var names []string
	for range 7 {
		n := g.archive(400)
		names = append(names, n)
		if _, err := g.up(n); err != nil {
			t.Fatal(err)
		}
	}
	oldest := "srv1/serverdock-state/" + names[0]
	g.fake.DeleteStatus = map[string]int{oldest: 403}
	n := g.archive(400)
	msg, err := g.up(n)
	if err != nil || !strings.Contains(msg, "1 older copy is kept by the bucket's lock or lifecycle rule") {
		t.Fatalf("%q %v", msg, err)
	}
	marked := 0
	for _, e := range g.remote() {
		if e.KeptByBucket {
			marked++
			if e.Key != oldest {
				t.Fatalf("marked %s", e.Key)
			}
		}
	}
	if marked != 1 || len(g.fake.Deleted) != 1 {
		t.Fatalf("marked %d, deletes %v", marked, g.fake.Deleted)
	}
	// The next run does not try the marked copy again (and the next-oldest is deleted).
	n = g.archive(400)
	if _, err := g.up(n); err != nil {
		t.Fatal(err)
	}
	for _, d := range g.fake.Deleted[1:] {
		if d == oldest {
			t.Fatal("a marked copy was deleted again")
		}
	}
	// A server error is retried: the entry stays unmarked and the delete is sent again.
	second := "srv1/serverdock-state/" + names[1]
	before := len(g.fake.Deleted)
	g.fake.DeleteStatus = map[string]int{second: 500}
	// names[1] was deleted in the previous run; make a fresh victim: the next oldest unmarked.
	var victim string
	for _, e := range g.remote() {
		if !e.KeptByBucket {
			victim = e.Key // newest first, so this ends as the oldest unmarked
		}
	}
	g.fake.DeleteStatus = map[string]int{victim: 500}
	n = g.archive(400)
	if _, err := g.up(n); err != nil {
		t.Fatal(err)
	}
	g.fake.DeleteStatus = nil
	n = g.archive(400)
	if _, err := g.up(n); err != nil {
		t.Fatal(err)
	}
	if len(g.fake.Deleted) <= before || g.fake.Object(victim) != nil && len(g.fake.Object(victim)) > 0 {
		t.Fatalf("the failed delete was not retried: %v", g.fake.Deleted[before:])
	}
}

func TestOffsiteListIsCappedAndTargetChangeForgetsWithoutDeleting(t *testing.T) {
	g := newOffRig(t)
	g.setStrength(strengthStrong)
	// 40 locked copies: kept_by_bucket entries do not count toward the 7, so the list grows to its cap.
	for i := range 40 {
		g.fake.DeleteStatus = map[string]int{}
		n := g.archive(100)
		if _, err := g.up(n); err != nil {
			t.Fatal(err)
		}
		for _, e := range g.remote() {
			g.fake.DeleteStatus["srv1/serverdock-state/"+e.Name] = 403
		}
		_ = i
	}
	if l := g.remote(); len(l) > remoteMaxEntries {
		t.Fatalf("%d entries", len(l))
	}
	// Change the prefix: the entries of the old prefix leave the list, nothing is deleted for them.
	g.fake.DeleteStatus = nil
	before := len(g.fake.Deleted)
	oldCount := len(g.remote())
	g.src.info.Prefix = "srv2/"
	msg, err := g.up(g.archive(100))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(msg, fmt.Sprintf("The target changed: %d copies at the old target were left there and no longer tracked.", oldCount)) {
		t.Fatalf("%q", msg)
	}
	if len(g.fake.Deleted) != before {
		t.Fatalf("a delete was sent for the old target: %v", g.fake.Deleted[before:])
	}
	l := g.remote()
	if len(l) != 1 || l[0].Prefix != "srv2/" {
		t.Fatalf("%+v", l)
	}
	out := g.status(t, actions.UserActor("1", actions.RoleAdmin, actions.ScopeAdmin, time.Time{}))
	if r := out.Backup.Remote; r == nil || r.Copies != 1 || r.KeptByBucket != 0 || out.Backup.LocalOnly {
		t.Fatalf("%+v", out.Backup)
	}
}

// A copy that does not match what was sent is deleted and the upload fails; the message is
// honest and the outcome is "failed" through housekeeping.Run.
func TestOffsiteCorruptCopyFailsHonestly(t *testing.T) {
	g := newOffRig(t)
	g.setStrength(strengthStrong)
	g.fake.Corrupt = true
	name := g.archive(2000)
	_, err := g.up(name)
	var ue *uploadError
	if !errors.As(err, &ue) || !strings.Contains(err.Error(), "did not match") {
		t.Fatalf("%v", err)
	}
	if len(g.fake.Keys()) != 0 {
		t.Fatalf("the bad object stays: %v", g.fake.Keys())
	}
	if _, e := os.Stat(filepath.Join(g.m.data, statebackup.StateDir, name)); e != nil {
		t.Fatal("the local archive is gone")
	}
	if len(g.remote()) != 0 {
		t.Fatal("a failed copy was recorded")
	}
	if f, ok := g.m.remoteFailure(context.Background()); !ok || !strings.Contains(f.Message, "did not match") {
		t.Fatalf("%+v", f)
	}
}

// The task's recorded result on an upload failure: outcome failed, with the honest message.
func TestOffsiteFailureIsFailedWithTheHonestMessage(t *testing.T) {
	g := newOffRig(t)
	g.setStrength(strengthStrong)
	g.src.openErr = errors.New("dial tcp: " + offSecret)
	name := g.archive(10)
	task := func(ctx context.Context) (string, error) {
		msg := fmt.Sprintf("Archive %s written and verified on this server.", name)
		_, uerr := g.up(name)
		if uerr != nil {
			return msg + " Off-site upload failed; see Settings › Backups.", uerr
		}
		return msg, nil
	}
	err := housekeeping.Run(context.Background(), housekeeping.DB{R: g.m.st.R, W: g.m.st.W}, []housekeeping.Task{{Name: housekeeping.TaskStateBackup, Run: task}}, g.m.now, nil)
	if err == nil {
		t.Fatal("the job did not fail")
	}
	r, ok, _ := housekeeping.Last(context.Background(), g.m.st.R, housekeeping.TaskStateBackup)
	want := "Archive " + name + " written and verified on this server. Off-site upload failed; see Settings › Backups."
	if !ok || r.Outcome != housekeeping.Failed || r.Message != want {
		t.Fatalf("%+v", r)
	}
	if strings.Contains(r.Message, offSecret) {
		t.Fatal("the secret is in the message")
	}
}

type slowS3 struct{ offsiteS3 }

func (s slowS3) NewUpload(ctx context.Context, key string) (stream.ObjectWriter, error) {
	<-ctx.Done()
	return nil, ctx.Err()
}

func TestOffsiteTimeoutIsReportedAsTimedOut(t *testing.T) {
	g := newOffRig(t)
	g.setStrength(strengthStrong)
	g.src.s3 = slowS3{g.src.s3}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Millisecond)
	defer cancel()
	_, err := g.m.uploadState(ctx, g.archive(10), offKeyOnce())
	if err == nil || !strings.Contains(err.Error(), "timed out") {
		t.Fatalf("%v", err)
	}
}

// Status: local_only follows the verified copies of the current target; a read token or
// MCP client gets counts and times but not the location, the error or the fingerprints.
func (g *offRig) status(t *testing.T, who actions.Actor) housekeeping.MaintenanceOut {
	t.Helper()
	res, err := g.reg.Invoke(context.Background(), who, "system.maintenance", json.RawMessage(`{}`), actions.Options{})
	if err != nil {
		t.Fatal(err)
	}
	return res.Out.(housekeeping.MaintenanceOut)
}

func TestOffsiteStatusIsSplitByActorAndLeaksNoSecret(t *testing.T) {
	g := newOffRig(t)
	g.setStrength(strengthStrong)
	if _, err := g.up(g.archive(100)); err != nil {
		t.Fatal(err)
	}
	g.src.openErr = errors.New("boom " + offSecret)
	g.src.s3 = nil
	_, _ = g.up(g.archive(100)) // records last_error
	g.src.openErr = nil
	adminSess := actions.UserSessionActor("1", "s", actions.RoleAdmin, actions.ScopeAdmin, time.Time{})
	out := g.status(t, adminSess)
	r := out.Backup.Remote
	if r == nil || r.Copies != 1 || out.Backup.LocalOnly || r.Location != "s3://b/srv1/serverdock-state/" || r.LastError == "" || len(r.Items) != 1 || r.Items[0].KeyFP == "" || out.Backup.KeyFP == "" {
		t.Fatalf("admin: %+v", out.Backup)
	}
	for _, who := range []actions.Actor{actions.TokenActor("t", actions.RoleAdmin, actions.ScopeRead), actions.MCPActor("m", actions.RoleAdmin)} {
		o := g.status(t, who)
		r := o.Backup.Remote
		if r == nil || r.Copies != 1 || r.Newest == nil || r.Location != "" || r.LastError != "" || r.Items != nil || o.Backup.KeyFP != "" {
			t.Fatalf("%s: %+v", who.Kind(), o.Backup)
		}
		raw, _ := json.Marshal(o)
		for _, bad := range []string{"srv1/", "b/", "boom"} {
			if bytes.Contains(raw, []byte(`"`+bad)) || bytes.Contains(raw, []byte("s3://")) {
				t.Fatalf("%s leaks %q: %s", who.Kind(), bad, raw)
			}
		}
	}
	if o := g.status(t, actions.TokenActor("t", actions.RoleAdmin, actions.ScopeAdmin)); o.Backup.Remote.Location == "" {
		t.Fatal("an admin token does not get the location")
	}
	// No secret anywhere, for anyone.
	for _, who := range []actions.Actor{adminSess, actions.TokenActor("t", actions.RoleAdmin, actions.ScopeAdmin)} {
		raw, _ := json.Marshal(g.status(t, who))
		if strings.Contains(string(raw), offSecret) || strings.Contains(string(raw), "X-Amz") {
			t.Fatalf("a secret leaks: %s", raw)
		}
	}
}

// The attention items: generic text, warnings never dismissible.
func TestOffsiteAttentionItems(t *testing.T) {
	now := time.Date(2026, 12, 11, 12, 0, 0, 0, time.UTC)
	old := now.Add(-50 * time.Hour)
	fresh := now.Add(-time.Hour)
	mk := func(r housekeeping.RemoteOut) housekeeping.MaintenanceOut {
		return housekeeping.MaintenanceOut{Backup: housekeeping.BackupStatusOut{PassphraseSet: true, Archives: []housekeeping.ArchiveOut{{Name: "a", Created: fresh}}, Newest: &fresh, Remote: &r}}
	}
	cases := map[string]struct {
		r    housekeeping.RemoteOut
		code string
		sev  string
		key  string
	}{
		"no target":  {housekeeping.RemoteOut{Enabled: true, Strength: strengthStrong}, "state_backup_local_only", "info", "state_backup_local_only"},
		"off":        {housekeeping.RemoteOut{Enabled: false, TargetConfigured: true, Strength: strengthStrong}, "state_backup_remote_off", "info", "state_backup_remote_off"},
		"weak":       {housekeeping.RemoteOut{Enabled: true, TargetConfigured: true, Strength: strengthWeak}, "state_backup_passphrase_unverified", "warning", ""},
		"unknown":    {housekeeping.RemoteOut{Enabled: true, TargetConfigured: true, Strength: strengthUnknown}, "state_backup_passphrase_unverified", "warning", ""},
		"failed":     {housekeeping.RemoteOut{Enabled: true, TargetConfigured: true, Strength: strengthStrong, LastError: "HTTP 500 " + offSecret}, "state_backup_upload_failed", "warning", ""},
		"stale":      {housekeeping.RemoteOut{Enabled: true, TargetConfigured: true, Strength: strengthStrong, Copies: 1, Newest: &old}, "state_backup_remote_stale", "warning", ""},
		"fresh copy": {housekeeping.RemoteOut{Enabled: true, TargetConfigured: true, Strength: strengthStrong, Copies: 1, Newest: &fresh}, "", "", ""},
	}
	for name, c := range cases {
		items := attention(mk(c.r), now)
		var got []housekeeping.AttentionOut
		for _, it := range items {
			if strings.HasPrefix(it.Code, "state_backup_") && it.Code != "state_backup_none" {
				got = append(got, it)
			}
		}
		if c.code == "" {
			if len(got) != 0 {
				t.Errorf("%s: %+v", name, got)
			}
			continue
		}
		if len(got) != 1 || got[0].Code != c.code || got[0].Severity != c.sev || got[0].DismissKey != c.key || strings.Contains(got[0].Text, offSecret) || strings.Contains(got[0].Text, "HTTP") {
			t.Errorf("%s: %+v", name, got)
		}
	}
}

// QUX-1: the strength is written in the same transaction as the key and the MAC key.
func TestSetPassphraseWritesStrengthAtomically(t *testing.T) {
	g := newOffRig(t)
	ctx := context.Background()
	if out, err := g.m.setPassphrase(ctx, housekeeping.SetPassphraseIn{Passphrase: "password1234", AcceptWeak: true}); err != nil || !out.Set {
		t.Fatalf("%+v %v", out, err)
	}
	if g.m.keyStrength(ctx) != strengthWeak {
		t.Fatalf("strength %q", g.m.keyStrength(ctx))
	}
	if out, err := g.m.setPassphrase(ctx, housekeeping.SetPassphraseIn{Passphrase: "plum Kettle 7 river-orbit lantern"}); err != nil || !out.Set || len(out.Warnings) != 0 {
		t.Fatalf("%+v %v", out, err)
	}
	if g.m.keyStrength(ctx) != strengthStrong {
		t.Fatalf("a strong passphrase did not replace weak: %q", g.m.keyStrength(ctx))
	}
	// A failure while the rows are written leaves neither the new key nor the new strength.
	before, _, _ := g.m.getMeta(ctx, metaBackupKey)
	mustExec2(t, g.m.st.W, `CREATE TRIGGER fail_strength BEFORE INSERT ON meta WHEN NEW.key = 'state_backup_key_strength' BEGIN SELECT RAISE(ABORT, 'injected'); END`)
	mustExec2(t, g.m.st.W, `DELETE FROM meta WHERE key = 'state_backup_key_strength'`) // allowed: the trigger is for inserts
	_, err := g.m.setPassphrase(ctx, housekeeping.SetPassphraseIn{Passphrase: "another Plum Kettle 9 river-orbit"})
	if err == nil {
		t.Fatal("the injected failure did not surface")
	}
	if after, _, _ := g.m.getMeta(ctx, metaBackupKey); after != before {
		t.Fatal("the key was written although the transaction failed")
	}
	if _, ok, _ := g.m.getMeta(ctx, metaKeyStrength); ok {
		t.Fatal("the strength was written although the transaction failed")
	}
}

func mustExec2(t *testing.T, db *sql.DB, q string) {
	t.Helper()
	if _, err := db.Exec(q); err != nil {
		t.Fatal(err)
	}
}

// housekeeping.set_task state_backup_upload needs a fresh two-factor code and is audited
// like the other switches; tokens cannot.
func TestUploadSwitchNeedsFreshTwoFactor(t *testing.T) {
	g := newOffRig(t)
	ctx := context.Background()
	call := func(who actions.Actor) error {
		_, err := g.reg.Invoke(ctx, who, "housekeeping.set_task", json.RawMessage(`{"task":"state_backup_upload","on":false}`), actions.Options{})
		return err
	}
	if err := call(actions.UserActor("1", actions.RoleAdmin, actions.ScopeAdmin, time.Now().Add(-time.Minute))); err == nil {
		t.Fatal("a stale session turned the switch off")
	}
	if err := call(actions.TokenActor("t", actions.RoleAdmin, actions.ScopeAdmin)); err == nil {
		t.Fatal("a token turned the switch off")
	}
	if on, _ := housekeeping.Enabled(ctx, g.m.st.R, housekeeping.TaskStateBackupUpload); !on {
		t.Fatal("the switch is not on by default")
	}
	if err := call(actions.UserActor("1", actions.RoleAdmin, actions.ScopeAdmin, time.Now().Add(time.Hour))); err != nil {
		t.Fatal(err)
	}
	if on, _ := housekeeping.Enabled(ctx, g.m.st.R, housekeeping.TaskStateBackupUpload); on {
		t.Fatal("the switch is still on")
	}
	if _, err := g.reg.Invoke(ctx, actions.UserActor("1", actions.RoleAdmin, actions.ScopeAdmin, time.Now().Add(time.Hour)), "housekeeping.set_task", json.RawMessage(`{"task":"nonsense","on":false}`), actions.Options{}); err == nil {
		t.Fatal("an unknown task was accepted")
	}
}

// The task message never carries the reason (it can name the S3 host); a read token and an MCP client see only the
// generic line, even if an older or odd message with the reason is stored.
func TestOffsiteTaskMessageIsGenericForReadersAndTheReasonStaysAdminOnly(t *testing.T) {
	g := newOffRig(t)
	g.setStrength(strengthStrong)
	g.src.openErr = errors.New("dial tcp 10.9.8.7:9000: connection refused")
	name := g.archive(10)
	_, uerr := g.up(name)
	if uerr == nil {
		t.Fatal("no upload error")
	}
	for _, stored := range []string{
		"Archive x written and verified on this server. Off-site upload failed; see Settings › Backups.",
		"Archive x written and verified on this server. Off-site upload failed: dial tcp 10.9.8.7:9000: connection refused",
	} {
		task := func(ctx context.Context) (string, error) { return stored, uerr }
		_ = housekeeping.Run(context.Background(), housekeeping.DB{R: g.m.st.R, W: g.m.st.W}, []housekeeping.Task{{Name: housekeeping.TaskStateBackup, Run: task}}, g.m.now, nil)
		for _, who := range []actions.Actor{actions.TokenActor("t", actions.RoleAdmin, actions.ScopeRead), actions.MCPActor("m", actions.RoleAdmin)} {
			raw, _ := json.Marshal(g.status(t, who))
			if bytes.Contains(raw, []byte("10.9.8.7")) || bytes.Contains(raw, []byte("connection refused")) {
				t.Fatalf("%s sees the reason: %s", who.Kind(), raw)
			}
			if !bytes.Contains(raw, []byte("Off-site upload failed; see Settings")) {
				t.Fatalf("%s: no generic line: %s", who.Kind(), raw)
			}
		}
	}
	adminSess := actions.UserSessionActor("1", "s", actions.RoleAdmin, actions.ScopeAdmin, time.Time{})
	if r := g.status(t, adminSess).Backup.Remote; r == nil || r.LastError == "" {
		t.Fatalf("the admin does not get the reason: %+v", r)
	}
}

// A read-back object larger than what was sent is a mismatch and is removed (the read stops one byte past the size).
func TestOffsiteReadBackIsBounded(t *testing.T) {
	g := newOffRig(t)
	g.setStrength(strengthStrong)
	g.fake.Grow = 1 << 20
	_, err := g.up(g.archive(2000))
	if err == nil || !strings.Contains(err.Error(), "did not match") {
		t.Fatalf("%v", err)
	}
	if len(g.fake.Keys()) != 0 {
		t.Fatalf("the oversized object stays: %v", g.fake.Keys())
	}
}

func TestDismissKeyLengthIsBounded(t *testing.T) {
	if housekeeping.ValidDismissKey("update_rolled_back:" + strings.Repeat("a", 190)) {
		t.Fatal("a 208-character key was accepted")
	}
	if !housekeeping.ValidDismissKey("update_rolled_back:0.2.3:2026-12-09T09:14:00Z") {
		t.Fatal("a normal key was refused")
	}
}

// Plan 0026 C: a recorded copy that left the bucket is dropped from the list BEFORE the
// newest 7 are chosen, so the 7 kept are copies that exist, and the message says so.
func TestOffsiteListDropsCopiesThatLeftTheBucket(t *testing.T) {
	g := newOffRig(t)
	g.setStrength(strengthStrong)
	var names []string
	for range 7 {
		n := g.archive(200)
		names = append(names, n)
		if _, err := g.up(n); err != nil {
			t.Fatal(err)
		}
	}
	delete(g.fake.Objects, "srv1/serverdock-state/"+names[3]) // removed outside ServerDock
	g.fake.Heads = nil
	msg, err := g.up(g.archive(200))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(msg, "1 older copy was no longer in the bucket (removed outside ServerDock) and no longer listed.") {
		t.Fatalf("%q", msg)
	}
	l := g.remote()
	if len(l) != statebackup.Keep {
		t.Fatalf("%d listed, want %d", len(l), statebackup.Keep)
	}
	for _, e := range l {
		if e.Name == names[3] {
			t.Fatal("the missing copy is still listed")
		}
		if len(g.fake.Object("srv1/serverdock-state/"+e.Name)) == 0 {
			t.Fatalf("%s is listed but not in the bucket", e.Name)
		}
	}
	if len(g.fake.Heads) > offsiteMaxHeads {
		t.Fatalf("%d HEADs", len(g.fake.Heads))
	}
}

// An answer that is not a 404 stops the check and drops nothing.
func TestOffsiteHeadErrorKeepsTheList(t *testing.T) {
	g := newOffRig(t)
	g.setStrength(strengthStrong)
	var names []string
	for range 3 {
		n := g.archive(200)
		names = append(names, n)
		if _, err := g.up(n); err != nil {
			t.Fatal(err)
		}
	}
	delete(g.fake.Objects, "srv1/serverdock-state/"+names[0])
	g.fake.HeadStatus = map[string]int{"srv1/serverdock-state/" + names[2]: 500} // asked first (newest)
	if _, err := g.up(g.archive(200)); err != nil {
		t.Fatal(err)
	}
	if len(g.remote()) != 4 || len(g.fake.Heads) == 0 {
		t.Fatalf("list %d heads %v", len(g.remote()), g.fake.Heads)
	}
}

// If the copy just uploaded is not found by a HEAD, nothing older is dropped.
func TestOffsiteNewCopyNotFoundDropsNothing(t *testing.T) {
	g := newOffRig(t)
	g.setStrength(strengthStrong)
	var names []string
	for range 3 {
		n := g.archive(200)
		names = append(names, n)
		if _, err := g.up(n); err != nil {
			t.Fatal(err)
		}
	}
	delete(g.fake.Objects, "srv1/serverdock-state/"+names[0]) // really gone
	n := g.archive(200)
	g.fake.HeadStatus = map[string]int{"srv1/serverdock-state/" + n: 404} // the bucket "can't find" the new one either
	msg, err := g.up(n)
	if err != nil {
		t.Fatal(err)
	}
	if len(g.remote()) != 4 || strings.Contains(msg, "no longer in the bucket") {
		t.Fatalf("list %d msg %q", len(g.remote()), msg)
	}
}

// The check asks at most offsiteMaxHeads copies (the new one counts as one of them).
func TestOffsiteHeadCountIsBounded(t *testing.T) {
	g := newOffRig(t)
	g.setStrength(strengthStrong)
	for i := range 3 {
		g.fake.DeleteStatus = map[string]int{}
		n := g.archive(100)
		if _, err := g.up(n); err != nil {
			t.Fatal(err)
		}
		for _, e := range g.remote() {
			g.fake.DeleteStatus["srv1/serverdock-state/"+e.Name] = 403 // locked: entries pile up
		}
		_ = i
	}
	for range 20 {
		n := g.archive(100)
		if _, err := g.up(n); err != nil {
			t.Fatal(err)
		}
		for _, e := range g.remote() {
			g.fake.DeleteStatus["srv1/serverdock-state/"+e.Name] = 403
		}
	}
	g.fake.Heads = nil
	if _, err := g.up(g.archive(100)); err != nil {
		t.Fatal(err)
	}
	if len(g.fake.Heads) != offsiteMaxHeads {
		t.Fatalf("%d HEADs, want exactly %d", len(g.fake.Heads), offsiteMaxHeads)
	}
}
