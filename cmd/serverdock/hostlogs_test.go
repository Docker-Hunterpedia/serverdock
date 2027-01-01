package main

import (
	"context"
	"encoding/base64"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/deploy"
	"github.com/Docker-Hunterpedia/serverdock/internal/secretbox"
	"github.com/Docker-Hunterpedia/serverdock/internal/store"
)

func TestJournalHider(t *testing.T) {
	ctx := context.Background()
	a := seedAdmin(t)
	key, err := os.ReadFile(secretbox.KeyPath(a.data))
	if err != nil {
		t.Fatal(err)
	}
	box, err := secretbox.New(key)
	if err != nil {
		t.Fatal(err)
	}
	st, err := store.Open(ctx, a.data)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	seal := func(id, token string) {
		sealed, err := box.Seal("git_credentials/"+id+"/token", []byte(token))
		if err != nil {
			t.Fatal(err)
		}
		if _, err := st.W.Exec(`INSERT INTO git_credentials(id, name, host, username, token, created_at, updated_at) VALUES (?, ?, 'h', 'u', ?, 'x', 'x')`,
			id, "n"+id, sealed); err != nil {
			t.Fatal(err)
		}
	}
	const setup = "setup-token-value-1234567890"
	const git = "git-token-sentinel-abcdef"
	if err := os.WriteFile(filepath.Join(a.data, "setup-token"), []byte(setup), 0o600); err != nil {
		t.Fatal(err)
	}
	seal("1", git)
	clock := time.Unix(1000000, 0)
	j := &journalSecrets{db: st.R, secrets: &deploy.Secrets{DB: st, Box: box}, data: a.data, now: func() time.Time { return clock }}
	lines := []string{"the token is " + setup, "plain " + git, "as base64 " + base64.StdEncoding.EncodeToString([]byte(setup))}
	got, err := j.hide(ctx, lines, false)
	all := strings.Join(got, " ")
	if err != nil || len(got) != len(lines) || !strings.HasPrefix(got[1], "plain ") || strings.Contains(all, setup) || strings.Contains(all, git) ||
		strings.Contains(all, base64.StdEncoding.EncodeToString([]byte(setup))) {
		t.Fatalf("%q %v", got, err)
	}

	// A follow uses what was read for a minute; opening reads anew, and so does an old cache.
	const later = "a-token-saved-later-123456"
	seal("2", later)
	hidden := func(follow bool) bool {
		t.Helper()
		out, err := j.hide(ctx, []string{later}, follow)
		if err != nil {
			t.Fatal(err)
		}
		return out[0] != later
	}
	clock = clock.Add(journalSecretsAge - time.Second)
	if hidden(true) {
		t.Error("a follow read the secrets again")
	}
	if !hidden(false) {
		t.Error("opening did not")
	}
	seal("3", "third-token-sentinel-999999")
	clock = clock.Add(journalSecretsAge)
	if out, err := j.hide(ctx, []string{"third-token-sentinel-999999"}, true); err != nil || strings.Contains(out[0], "sentinel") {
		t.Errorf("an old cache was used: %q %v", out, err)
	}

	// A secret that cannot be read: no lines at all, and nothing is kept.
	if _, err := st.W.Exec(`UPDATE git_credentials SET token = x'00112233' WHERE id = 1`); err != nil {
		t.Fatal(err)
	}
	if got, err := j.hide(ctx, lines, false); err == nil || got != nil || j.held != nil {
		t.Errorf("%q %v", got, err)
	}
}
