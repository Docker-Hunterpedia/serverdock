package main

import (
	"context"
	"testing"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/auth"
	"github.com/Docker-Hunterpedia/serverdock/internal/store"
)

// A restore that waits for other jobs is stopped by signing its person out, removing them or
// taking their administrator role (security review of plan 0054, point 4).
func TestStillAdminForARestore(t *testing.T) {
	ctx := context.Background()
	st, err := store.Open(ctx, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	run := func(q string, args ...any) {
		t.Helper()
		if _, err := st.W.ExecContext(ctx, q, args...); err != nil {
			t.Fatal(err)
		}
	}
	later := time.Now().Add(time.Hour).Unix()
	now := time.Now().Unix()
	run(`INSERT INTO users(id,username,password_hash,totp_confirmed_at,scope,created_at) VALUES (1,'owner','x',1,'admin',1)`)
	session := func() {
		run(`INSERT OR REPLACE INTO sessions(id_hash, public_id, user_id, created_at, last_seen_at, idle_expires_at, abs_expires_at, mfa_fresh_until, ip_key, user_agent)
			VALUES (x'01', 's1', 1, ?, ?, ?, ?, ?, 'ip', 'ua')`, now, now, later, later, later)
	}
	session()
	allowed := stillAdmin(auth.NewStore(st, nil, nil, auth.Options{}), st)
	if err := allowed(ctx, "s1"); err != nil {
		t.Fatal("an administrator with a session is refused:", err)
	}
	for name, q := range map[string]string{
		"signed out":                 `DELETE FROM sessions`,
		"session ended":              `UPDATE sessions SET idle_expires_at = 1, abs_expires_at = 1`,
		"no longer an administrator": `UPDATE users SET scope = 'write'`,
		"removed":                    `UPDATE users SET scope = 'write', removed_at = 5, removed_name = 'owner'`,
	} {
		run(`UPDATE users SET scope = 'admin', removed_at = NULL, removed_name = NULL`)
		session()
		run(q)
		if err := allowed(ctx, "s1"); err == nil {
			t.Error(name, ": still allowed")
		}
	}
}
