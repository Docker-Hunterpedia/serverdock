package backup

import (
	"context"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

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
	if _, err := g.call(admin(), "backups.target_set", map[string]any{"endpoint": "http://minio.test:" + port, "region": "us-east-1", "bucket": "bkt",
		"access_key": "AKID", "secret_key": secretSentinel, "path_style": true, "allow_http": true, "allow_private": true}); err != nil {
		g.t.Fatal(err)
	}
	g.ops.onRun = func(key string) { bucket.Lock(); bucket.Objects[key] = []byte("x"); bucket.Unlock() }
	return bucket
}

func (g *rig) addCopy(bucket *s3test.Fake, n int, inBucket bool) string {
	g.t.Helper()
	key := fmt.Sprintf("serverdock/shop-db/c%03d.sdbk", n)
	if _, err := g.st.W.Exec(`INSERT INTO backups(service_id, service_ref, engine, kind, state, object_key, started_at) VALUES (1, 'shop/db', 'postgres', 'manual', 'verified', ?, '2026-12-09T12:00:00.000Z')`, key); err != nil {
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
	var id int64
	g.st.R.QueryRow(`SELECT id FROM backups WHERE object_key = ?`, k).Scan(&id)
	// A restore that meets the 404 on the download: marked and told why.
	g.run.openKeyFn = func(context.Context, target, string) ([]byte, error) {
		return nil, &stream.StatusError{Op: "get object", Status: http.StatusNotFound, Code: "NoSuchKey"}
	}
	q, err := g.call(admin(), "backups.restore", map[string]any{"service": "shop/db", "backup": id}, "shop/db")
	if err != nil {
		t.Fatal(err)
	}
	err = g.runJob(q.(QueuedOut).Job)
	if err == nil || !strings.Contains(err.Error(), "no longer in the S3 target") {
		t.Fatalf("restore: %v", err)
	}
	if s := g.states()[k]; !strings.HasPrefix(s, "deleted/2") {
		t.Fatalf("not marked: %q", s)
	}
	// Now it is refused up front.
	_, err = g.call(admin(), "backups.restore", map[string]any{"service": "shop/db", "backup": id}, "shop/db")
	if err == nil || !strings.Contains(err.Error(), "gone from the S3 target") {
		t.Fatalf("second restore: %v", err)
	}
}
