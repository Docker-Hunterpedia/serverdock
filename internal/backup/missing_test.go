package backup

import (
	"context"
	"fmt"
	"net"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/backup/stream"
	"github.com/Docker-Hunterpedia/serverdock/internal/backup/stream/s3test"
)

// bucketTarget wires a fake bucket as the S3 target; the fake ops upload into it.
func (g *rig) bucketTarget() *s3test.Fake {
	g.t.Helper()
	bucket := s3test.New()
	srv := httptest.NewServer(bucket)
	g.t.Cleanup(srv.Close)
	g.deps.S3Dial = func(bool) stream.DialFunc {
		return func(ctx context.Context, n, _ string) (net.Conn, error) {
			return (&net.Dialer{}).DialContext(ctx, n, srv.Listener.Addr().String())
		}
	}
	_, port, _ := net.SplitHostPort(srv.Listener.Addr().String())
	// A target of its own, made the default: one with copies cannot be moved.
	out, err := g.call(admin(), "backups.target_set", map[string]any{"name": "minio", "endpoint": "http://minio.test:" + port, "region": "us-east-1", "bucket": "bkt",
		"access_key": "AKID", "secret_key": secretSentinel, "path_style": true, "allow_http": true, "allow_private": true})
	if err != nil {
		g.t.Fatal(err)
	}
	if _, err := g.call(admin(), "backups.target_default", map[string]any{"id": out.(TargetOut).ID}); err != nil {
		g.t.Fatal(err)
	}
	g.ops.onRun = func(key string) { bucket.Lock(); bucket.Objects[key] = []byte("x"); bucket.Unlock() }
	return bucket
}

// addCopy records a verified copy taken since the target was saved (at = the rig's clock).
func (g *rig) addCopy(bucket *s3test.Fake, n int, inBucket bool) string {
	return g.addCopyAt(bucket, n, inBucket, g.now.UTC().Format(timeLayout))
}

func (g *rig) addCopyAt(bucket *s3test.Fake, n int, inBucket bool, at string) string {
	g.t.Helper()
	g.t.Helper()
	key := fmt.Sprintf("serverdock/shop-db/c%03d.sdbk", n)
	if _, err := g.st.W.Exec(`INSERT INTO backups(service_id, service_ref, engine, kind, state, object_key, started_at, target_id) VALUES (1, 'shop/db', 'postgres', 'manual', 'verified', ?, ?, (SELECT id FROM backup_targets WHERE is_default = 1))`, key, at); err != nil {
		g.t.Fatal(err)
	}
	if inBucket {
		bucket.Lock()
		bucket.Objects[key] = []byte("x")
		bucket.Unlock()
	}
	return key
}

func (g *rig) manualBackup() {
	g.t.Helper()
	out, err := g.call(admin(), "backups.run", map[string]any{"service": "shop/db"})
	if err != nil {
		g.t.Fatal(err)
	}
	if err := g.runJob(out.(QueuedOut).Job); err != nil {
		g.t.Fatal(err)
	}
}

func (g *rig) states() map[string]string {
	g.t.Helper()
	rows, err := g.st.R.Query(`SELECT object_key, state || '/' || COALESCE(missing_at, '') FROM backups`)
	if err != nil {
		g.t.Fatal(err)
	}
	defer rows.Close()
	m := map[string]string{}
	for rows.Next() {
		var k, s string
		rows.Scan(&k, &s)
		m[k] = s
	}
	return m
}

// A copy removed outside ServerDock is marked (state deleted and missing_at in one
// write) BEFORE retention, so keep = 3 keeps three copies that really exist.
func TestMissingCopyIsMarkedBeforeRetentionAndKeepsN(t *testing.T) {
	g := newRig(t)
	g.database("postgres")
	bucket := g.bucketTarget()
	if _, err := g.call(admin(), "backups.schedule_set", map[string]any{"service": "shop/db", "schedule": "30 3 * * *", "timezone": "UTC", "keep": 3}); err != nil {
		t.Fatal(err)
	}
	k1 := g.addCopy(bucket, 1, true)
	k2 := g.addCopy(bucket, 2, true)
	k3 := g.addCopy(bucket, 3, true)
	bucket.Lock()
	delete(bucket.Objects, k2) // removed outside ServerDock
	bucket.Unlock()
	g.manualBackup()
	st := g.states()
	if !strings.HasPrefix(st[k2], "deleted/2026-12-10T12:00") {
		t.Fatalf("the missing copy: %q", st[k2])
	}
	// Four verified rows before the pass, three real ones after it: nothing else is
	// retained away, and every verified row's object is in the bucket.
	verified := 0
	for k, s := range st {
		if strings.HasPrefix(s, "verified/") {
			verified++
			if len(bucket.Object(k)) == 0 {
				t.Errorf("%s is verified but not in the bucket", k)
			}
		}
	}
	if verified != 3 || !strings.HasPrefix(st[k1], "verified/") || !strings.HasPrefix(st[k3], "verified/") {
		t.Fatalf("states %v", st)
	}
	lo, _ := g.call(admin(), "backups.list", map[string]any{"service": "shop/db"})
	missing := 0
	for _, b := range lo.(ListOut).Backups {
		if b.State == "missing" {
			missing++
		}
	}
	if missing != 1 {
		t.Fatalf("list shows %d missing", missing)
	}
}

// A 500 (or any answer but a 404) marks nothing and stops the pass.
func TestHeadErrorMarksNothingAndStops(t *testing.T) {
	g := newRig(t)
	g.database("postgres")
	bucket := g.bucketTarget()
	k1 := g.addCopy(bucket, 1, false)
	k2 := g.addCopy(bucket, 2, false)
	// The newest copy (the first asked) answers 500; the older ones are gone.
	bucket.HeadStatus = map[string]int{k2: 500}
	g.manualBackup()
	st := g.states()
	if st[k1] != "verified/" || st[k2] != "verified/" {
		t.Fatalf("a failed check marked something: %v", st)
	}
	// The new backup (newest id) was asked first and exists; then k2 answered 500.
	if len(bucket.Heads) != 2 {
		t.Fatalf("heads %v: the pass should stop at the 500", bucket.Heads)
	}
}

func TestHeadCountIsBounded(t *testing.T) {
	g := newRig(t)
	g.database("postgres")
	bucket := g.bucketTarget()
	for i := 1; i <= 60; i++ {
		g.addCopy(bucket, i, true)
	}
	g.manualBackup()
	if len(bucket.Heads) != maxHeads {
		t.Fatalf("%d HEADs, want %d", len(bucket.Heads), maxHeads)
	}
}

// A missing copy cannot be restored, and a restore that meets a 404 marks the copy.
func TestRestoreOfAMissingCopy(t *testing.T) {
	g := newRig(t)
	g.database("postgres")
	bucket := g.bucketTarget()
	k := g.addCopy(bucket, 1, false)
	g.ops.runs = nil
	var id int64
	g.st.R.QueryRow(`SELECT id FROM backups WHERE object_key = ?`, k).Scan(&id)
	// The copy is asked for before the pre-restore backup, so a missing one fails fast.
	q, err := g.call(admin(), "backups.restore", map[string]any{"service": "shop/db", "backup": id}, "shop/db")
	if err != nil {
		t.Fatal(err)
	}
	err = g.runJob(q.(QueuedOut).Job)
	if err == nil || !strings.Contains(err.Error(), "no longer in the backup target") {
		t.Fatalf("restore: %v", err)
	}
	if s := g.states()[k]; !strings.HasPrefix(s, "deleted/2") {
		t.Fatalf("not marked: %q", s)
	}
	if len(g.ops.runs) != 0 {
		t.Fatalf("a pre-restore backup was taken for a copy that is gone: %d runs", len(g.ops.runs))
	}
	// Now it is refused up front.
	_, err = g.call(admin(), "backups.restore", map[string]any{"service": "shop/db", "backup": id}, "shop/db")
	if err == nil || !strings.Contains(err.Error(), "gone from its backup target") {
		t.Fatalf("second restore: %v", err)
	}
}

// A bucket that answers 404 to everything (the new backup is not found either) marks
// nothing, and the new backup stays verified.
func TestAllNotFoundMarksNothing(t *testing.T) {
	g := newRig(t)
	g.database("postgres")
	bucket := g.bucketTarget()
	g.ops.onRun = nil // the new object is "not found" too
	k1 := g.addCopy(bucket, 1, false)
	k2 := g.addCopy(bucket, 2, false)
	g.manualBackup()
	st := g.states()
	if st[k1] != "verified/" || st[k2] != "verified/" {
		t.Fatalf("marked on an all-404 answer: %v", st)
	}
	for k, s := range st {
		if !strings.HasPrefix(s, "verified/") {
			t.Fatalf("%s is %q", k, s)
		}
	}
	if len(bucket.Heads) != 1 {
		t.Fatalf("heads %v: the pass should stop at the new backup", bucket.Heads)
	}
}

// Copies taken before the target was last saved are not asked (a deliberate change of
// bucket does not mark the old copies).
func TestCopiesBeforeATargetChangeAreNotAsked(t *testing.T) {
	g := newRig(t)
	g.database("postgres")
	bucket := g.bucketTarget()
	old := g.addCopyAt(bucket, 1, false, "2026-12-09T12:00:00.000Z") // before the target was saved at 2026-12-10T12:00
	g.manualBackup()
	if s := g.states()[old]; s != "verified/" {
		t.Fatalf("an old copy was marked: %q", s)
	}
	for _, h := range bucket.Heads {
		if h == old {
			t.Fatal("an old copy was asked for")
		}
	}
}

// A copy marked missing stays 90 days from when it was found missing, not from when it
// was taken; a retention-deleted row goes 90 days after it was taken.
func TestMissingRowsAreKeptByMissingAt(t *testing.T) {
	g := newRig(t)
	g.database("postgres")
	bucket := g.bucketTarget()
	day := func(n int) string { return g.now.Add(-time.Duration(n) * 24 * time.Hour).UTC().Format(timeLayout) }
	ins := func(key, started string, missing any) {
		if _, err := g.st.W.Exec(`INSERT INTO backups(service_id, service_ref, engine, kind, state, object_key, started_at, missing_at) VALUES (1, 'shop/db', 'postgres', 'manual', 'deleted', ?, ?, ?)`, key, started, missing); err != nil {
			t.Fatal(err)
		}
	}
	ins("recent-missing", day(120), day(10)) // taken long ago, found missing 10 days ago: stays
	ins("old-missing", day(120), day(100))   // found missing 100 days ago: goes
	ins("old-retention", day(100), nil)      // deleted by retention, taken 100 days ago: goes
	_ = bucket
	g.manualBackup()
	st := g.states()
	if _, ok := st["recent-missing"]; !ok {
		t.Fatal("a row found missing 10 days ago was purged")
	}
	if _, ok := st["old-missing"]; ok {
		t.Fatal("a row found missing 100 days ago stayed")
	}
	if _, ok := st["old-retention"]; ok {
		t.Fatal("an old retention row stayed")
	}
}

// The whole pass has a time limit: when it runs out, nothing is marked.
func TestHeadPassHasATotalLimit(t *testing.T) {
	g := newRig(t)
	g.database("postgres")
	bucket := g.bucketTarget()
	k := g.addCopy(bucket, 1, false)
	old := headPassLimit
	headPassLimit = time.Nanosecond
	defer func() { headPassLimit = old }()
	g.manualBackup()
	if s := g.states()[k]; s != "verified/" {
		t.Fatalf("marked after the limit: %q", s)
	}
	if old != 60*time.Second {
		t.Fatalf("limit %v", old)
	}
}

// A copy taken before the target was last saved may be at the old bucket: a restore that
// finds it missing fails the same way but leaves the row alone.
func TestRestoreOfACopyFromBeforeTheTargetChangeLeavesTheRow(t *testing.T) {
	g := newRig(t)
	g.database("postgres")
	bucket := g.bucketTarget()
	k := g.addCopyAt(bucket, 1, false, "2026-12-09T12:00:00.000Z")
	var id int64
	g.st.R.QueryRow(`SELECT id FROM backups WHERE object_key = ?`, k).Scan(&id)
	g.ops.runs = nil
	q, err := g.call(admin(), "backups.restore", map[string]any{"service": "shop/db", "backup": id}, "shop/db")
	if err != nil {
		t.Fatal(err)
	}
	err = g.runJob(q.(QueuedOut).Job)
	if err == nil || !strings.Contains(err.Error(), "no longer in the backup target") {
		t.Fatalf("restore: %v", err)
	}
	if s := g.states()[k]; s != "verified/" {
		t.Fatalf("the row was marked: %q", s)
	}
	if len(g.ops.runs) != 0 {
		t.Fatal("a pre-restore backup was taken")
	}
}
