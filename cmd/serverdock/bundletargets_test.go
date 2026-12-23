package main

import (
	"context"
	"os"
	"slices"
	"testing"

	"github.com/Docker-Hunterpedia/serverdock/internal/secretbox"
	"github.com/Docker-Hunterpedia/serverdock/internal/store"
)

// Plan 0042: the bundle looks for a backup target's password and key in the journal.
func TestBundleLooksForBackupTargetSecrets(t *testing.T) {
	a := seedAdmin(t)
	key, err := os.ReadFile(secretbox.KeyPath(a.data))
	if err != nil {
		t.Fatal(err)
	}
	box, err := secretbox.New(key)
	if err != nil {
		t.Fatal(err)
	}
	st, err := store.Open(context.Background(), a.data)
	if err != nil {
		t.Fatal(err)
	}
	for id, doc := range map[string]string{
		"3": `{"kind":"sftp","password":"target-password-sentinel"}`,
		"4": `{"kind":"sftp","private_key":"-----BEGIN KEY-----\ntargetkeysentinel0123456789\n-----END KEY-----\n"}`,
		"5": `{"kind":"s3","secret_key":"target-s3-sentinel"}`,
	} {
		sealed, err := box.Seal("backup_targets/"+id+"/secret", []byte(doc))
		if err != nil {
			t.Fatal(err)
		}
		if _, err := st.W.Exec(`INSERT INTO backup_targets(id, name, kind, settings_json, secret, marker, place_since, created_at, updated_at)
			VALUES (?, ?, 'sftp', '{}', ?, '', 'x', 'x', 'x')`, id, "t"+id, sealed); err != nil {
			t.Fatal(err)
		}
	}
	st.Close()
	vals, err := appSecretValues(a.data)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"target-password-sentinel", "targetkeysentinel0123456789", "target-s3-sentinel"} {
		if !slices.Contains(vals, want) {
			t.Errorf("%s is not looked for: %q", want, vals)
		}
	}
}

// A new sealed column must be given to the bundle. The ones below were sealed before this test
// and are not looked for: a gap of its own, not to grow.
func TestEverySealedColumnIsKnownToTheBundle(t *testing.T) {
	known := map[string]bool{
		"git_credentials.token": true, "webhooks.secret": true, "backup_target.secret": true, "notify_channels.secret": true,
		"github_app.private_key": true, "github_app.webhook_secret": true, "github_app.client_secret": true,
	}
	for _, s := range bundleSources() {
		known[s.table+"."+s.column] = true
	}
	for _, c := range secretbox.AppColumns() {
		if !known[c.Table+"."+c.Column] {
			t.Errorf("%s.%s is sealed but the support bundle does not look for it", c.Table, c.Column)
		}
	}
}
