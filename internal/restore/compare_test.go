package restore

import (
	"context"
	"strings"
	"testing"

	"github.com/Docker-Hunterpedia/serverdock/internal/store"
)

// What the practice run says would change, the people and the apps that open to more first.
func TestCompare(t *testing.T) {
	ctx := context.Background()
	open := func() *store.Store {
		st, err := store.Open(ctx, t.TempDir())
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = st.Close() })
		return st
	}
	back, live := open(), open()
	const then = "2026-01-01T00:00:00.000Z"
	for _, st := range []*store.Store{back, live} {
		exec(t, st, `INSERT INTO projects(id, name, created_at) VALUES (1, 'shop', ?)`, then)
	}
	exec(t, live, `INSERT INTO projects(id, name, created_at) VALUES (2, 'blog', ?)`, then)
	// A user who was removed after the backup comes back.
	exec(t, back, `INSERT INTO users(id, username, password_hash, totp_confirmed_at, scope, created_at) VALUES (5, 'gone', 'x', 1, 'admin', 1)`)
	c, err := Compare(ctx, live.R, back.R)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Join(c.AddedProjects, ",") != "blog" {
		t.Errorf("added: %v", c.AddedProjects)
	}
	if len(c.ComeBack) != 1 || c.ComeBack[0] != "gone" {
		t.Errorf("come back: %v (other install %v)", c.ComeBack, c.OtherInstall)
	}
}
