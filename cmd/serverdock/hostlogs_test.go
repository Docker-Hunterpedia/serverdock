package main

import (
	"context"
	"encoding/base64"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Docker-Hunterpedia/serverdock/internal/deploy"
	"github.com/Docker-Hunterpedia/serverdock/internal/store"
)

func TestJournalHider(t *testing.T) {
	ctx := context.Background()
	data := newData(t)
	st, err := store.Open(ctx, data)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	const token = "setup-token-value-1234567890"
	if err := os.WriteFile(filepath.Join(data, "setup-token"), []byte(token), 0o600); err != nil {
		t.Fatal(err)
	}
	hide := journalHider(st.R, &deploy.Secrets{DB: st}, data)
	lines := []string{"the token is " + token, "plain", "as base64 " + base64.StdEncoding.EncodeToString([]byte(token))}
	got, err := hide(ctx, lines)
	if err != nil || len(got) != len(lines) || got[1] != "plain" || strings.Contains(strings.Join(got, " "), token) ||
		strings.Contains(got[2], base64.StdEncoding.EncodeToString([]byte(token))) {
		t.Fatalf("%q %v", got, err)
	}
	// A secret that cannot be read: no lines at all.
	if err := os.WriteFile(filepath.Join(data, "setup-token"), make([]byte, 65<<10), 0o600); err != nil {
		t.Fatal(err)
	}
	if got, err := hide(ctx, lines); err == nil || got != nil {
		t.Errorf("%q %v", got, err)
	}
}
