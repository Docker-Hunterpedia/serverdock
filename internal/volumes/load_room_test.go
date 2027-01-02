package volumes

import (
	"archive/tar"
	"bytes"
	"context"
	"strings"
	"testing"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/actions"
	"github.com/Docker-Hunterpedia/serverdock/internal/loads"
)

// Files that do not fit on Docker's disk are refused before a volume is made, with what is
// needed and what is free.
func TestAnArchiveThatDoesNotFitIsRefused(t *testing.T) {
	ctx := context.Background()
	g := newRig(t)
	store := loads.New(loads.Config{DB: g.d.DB, Dir: t.TempDir(), Free: func(string) (uint64, error) { return 1 << 40, nil }, Now: g.d.Now,
		Analyze: func(ctx context.Context, l loads.Load, path string) (string, any, error) {
			return g.d.Analyze(ctx, l, path)
		}})
	store.Register(g.reg, g.d.LoadTarget)
	g.d.Loads = store
	g.d.DockerFree = func(context.Context) (uint64, error) { return 5 << 20, nil }
	for _, q := range []string{
		`INSERT OR IGNORE INTO users(id, username, scope, created_at) VALUES (1, 'alice', 'admin', 1)`,
		`INSERT INTO sessions(id_hash, public_id, user_id, created_at, last_seen_at, idle_expires_at, abs_expires_at, mfa_fresh_until, ip_key, user_agent) VALUES (x'01', 's1', 1, 1, 1, 4102444800, 4102444800, 4102444800, 'ip', 'ua')`,
	} {
		if _, err := g.d.DB.W.Exec(q); err != nil {
			t.Fatal(err)
		}
	}
	me := actions.UserSessionActor("1", "s1", actions.RoleAdmin, actions.ScopeAdmin, time.Now().AddDate(10, 0, 0))
	var files bytes.Buffer
	w := tar.NewWriter(&files)
	_ = w.WriteHeader(&tar.Header{Name: "a", Typeflag: tar.TypeReg, Mode: 0o600, Size: 3 << 20})
	_, _ = w.Write(make([]byte, 3<<20))
	_ = w.Close()
	out, err := g.call(me, "loads.begin", map[string]any{"service": "shop/web", "volume": "data", "name": "f.tar", "bytes": files.Len()})
	if err != nil {
		t.Fatal(err)
	}
	id := out.(loads.BeginOut).Upload
	if _, err := store.Receive(ctx, loads.Owner{User: "1", Session: "s1"}, id, strings.NewReader(files.String())); err != nil {
		t.Fatal(err)
	}
	q, err := g.call(me, "volumes.load", map[string]any{"service": "shop/web", "upload": id})
	if err != nil {
		t.Fatal(err)
	}
	job := q.(QueuedOut).Job
	g.d.DB.W.Exec(`UPDATE jobs SET state = 'running' WHERE id = ?`, job)
	err = g.run(job)
	l, _ := store.Get(ctx, id)
	if err == nil || l.State != loads.Failed {
		t.Fatal(err, l.State, l.Error)
	}
	for _, want := range []string{"need 1028 MB free", "4 MB unpacked", "and 5 MB are", "Nothing was changed"} {
		if !strings.Contains(l.Error, want) {
			t.Errorf("%q does not say %q", l.Error, want)
		}
	}
	var spares int
	g.d.DB.R.QueryRow(`SELECT count(*) FROM spare_volumes`).Scan(&spares)
	if spares != 0 {
		t.Error("a volume was begun")
	}
}
