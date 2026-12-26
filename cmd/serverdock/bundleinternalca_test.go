package main

import (
	"context"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/internalca"
	"github.com/Docker-Hunterpedia/serverdock/internal/redact"
	"github.com/Docker-Hunterpedia/serverdock/internal/secretbox"
	"github.com/Docker-Hunterpedia/serverdock/internal/store"
)

// The key of the internal CA, as the panel makes and seals it, is found by the support bundle and
// removed from a journal that shows it, also line by line.
func TestBundleRemovesTheInternalCAKey(t *testing.T) {
	a := seedAdmin(t)
	seedAppSecrets(t, a.data)
	raw, err := os.ReadFile(secretbox.KeyPath(a.data))
	if err != nil {
		t.Fatal(err)
	}
	box, err := secretbox.New(raw)
	if err != nil {
		t.Fatal(err)
	}
	ca, err := internalca.New("home", []string{"corp.internal"}, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	sealed, err := box.Seal("internal_ca/7/issuer_key", ca.IssuerKey)
	if err != nil {
		t.Fatal(err)
	}
	st, err := store.Open(context.Background(), a.data)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = st.Close() }()
	if _, err := st.W.Exec(`INSERT INTO internal_ca(id, name, zones_json, root_pem, issuer_pem, issuer_key, state, not_after, created_at) VALUES (7, 'home', '["corp.internal"]', ?, ?, ?, 'active', 'x', 'x')`,
		ca.RootPEM, ca.IssuerPEM, sealed); err != nil {
		t.Fatal(err)
	}
	vals, err := appSecretValues(a.data)
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimSpace(string(ca.IssuerKey)), "\n")
	body := lines[1 : len(lines)-1]
	if len(body) == 0 || !slices.Contains(vals, body[0]) {
		t.Fatal("the key is not looked for")
	}
	journal := "oops " + string(ca.IssuerKey) + "one line: " + body[len(body)-1]
	got := redact.New(vals...).String(journal)
	for _, l := range body {
		if strings.Contains(got, l) {
			t.Fatal("a line of the key stays in the journal")
		}
	}
}
