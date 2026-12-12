package main

import (
	"bytes"
	"context"
	"log/slog"
	"strings"
	"testing"

	"github.com/Docker-Hunterpedia/serverdock/internal/audit"
	"github.com/Docker-Hunterpedia/serverdock/internal/domainstore"
	"github.com/Docker-Hunterpedia/serverdock/internal/secretbox"
	"github.com/Docker-Hunterpedia/serverdock/internal/store"
)

// The start-up step of plan 0027: it moves what a pre-0017 database holds, writes one log line
// and one audit row (system actor, a count, no key), and a second start does nothing.
func TestMoveLegacyCertificatesAtStartLogsAndAudits(t *testing.T) {
	ctx := context.Background()
	st, err := store.Open(ctx, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	box, err := secretbox.New(bytes.Repeat([]byte{9}, 32))
	if err != nil {
		t.Fatal(err)
	}
	ct, err := box.Seal("domain_certificates/files.example.com/key", []byte(certKeySentinel))
	if err != nil {
		t.Fatal(err)
	}
	for _, q := range []string{
		`INSERT INTO projects(id, name, created_at) VALUES (1, 'demo', 'x')`,
		`INSERT INTO services(id, project_id, name, image_ref, health_kind, health_timeout_s, health_passes, strategy, drain_s, stop_grace_s, created_at, updated_at)
			VALUES (1, 1, 'web', 'nginx:1', 'running', 60, 3, 'blue_green', 10, 10, 'x', 'x')`,
		`INSERT INTO domains(id, name, kind, service_id, cert_source, created_at) VALUES (1, 'files.example.com', 'app', 1, 'upload', 'x')`,
	} {
		if _, err := st.W.Exec(q); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := st.W.Exec(`INSERT INTO domain_certificates(domain_id, chain_pem, key_ciphertext, sha256, issuer, sans_json, not_before, not_after, cloudflare_origin, actor_kind, actor_id, uploaded_at)
		VALUES (1, 'chain-text', ?, 'aa', 'Test CA', '["files.example.com"]', '2026-01-01T00:00:00.000Z', '2036-01-01T00:00:00.000Z', 0, 'user', '1', 'x')`, ct); err != nil {
		t.Fatal(err)
	}
	var logs bytes.Buffer
	log := slog.New(slog.NewTextHandler(&logs, nil))
	al, err := audit.New(st, log)
	if err != nil {
		t.Fatal(err)
	}
	ds := domainstore.New(st, box)
	if err := moveLegacyCertificates(ctx, ds, al, log); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(logs.String(), "moved uploaded certificates into stored certificates") || !strings.Contains(logs.String(), "count=1") {
		t.Errorf("log: %s", logs.String())
	}
	var n int
	var args string
	if err := st.R.QueryRow(`SELECT count(*), COALESCE(max(args_json), '') FROM audit_log WHERE action = 'certificates.moved' AND actor_kind = 'system'`).Scan(&n, &args); err != nil || n < 1 || !strings.Contains(args, `"count":1`) {
		t.Errorf("audit rows: %d %q %v", n, args, err)
	}
	if strings.Contains(logs.String()+args, certKeySentinel) {
		t.Error("the key reached the log or the audit row")
	}
	before := logs.Len()
	if err := moveLegacyCertificates(ctx, ds, al, log); err != nil || logs.Len() != before {
		t.Errorf("a second start did something: %v", err)
	}
	if _, err := ds.GetStored(ctx, "files.example.com"); err != nil {
		t.Error(err)
	}
}
