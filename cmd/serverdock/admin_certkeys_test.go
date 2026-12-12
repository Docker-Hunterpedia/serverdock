package main

import (
	"bytes"
	"context"
	"crypto/rand"
	"io"
	"log/slog"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/secretbox"
	"github.com/Docker-Hunterpedia/serverdock/internal/store"
)

// Uploaded certificate keys (plan 0006, step 3) are app secrets: they count for the start
// and `admin reset` refusal and are deleted, with the domains flagged, only by
// --forget-app-secrets with a lost key.

const (
	certKeySentinel = "uploaded-key-sentinel-material-0123456789"
	certDomain      = "files.example.com"
)

// seedUploadedCert adds one project, one service, one uploaded-certificate domain and its
// certificate, the key sealed under the directory's own master key. With neither an env
// version nor a registry credential, the uploaded key is the ONLY app ciphertext.
func seedUploadedCert(t *testing.T, data string) {
	t.Helper()
	ctx := context.Background()
	st, err := store.Open(ctx, data)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	key, err := os.ReadFile(secretbox.KeyPath(data))
	if err != nil {
		t.Fatal(err)
	}
	box, err := secretbox.New(key)
	if err != nil {
		t.Fatal(err)
	}
	ct, err := box.Seal("domain_certificates/"+certDomain+"/key", []byte(certKeySentinel))
	if err != nil {
		t.Fatal(err)
	}
	exec := func(q string, args ...any) {
		t.Helper()
		if _, err := st.W.ExecContext(ctx, q, args...); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
	exec(`INSERT INTO projects(id, name, created_at) VALUES (1, 'demo', ?)`, appTS)
	exec(`INSERT INTO services(id, project_id, name, image_ref, health_kind, health_timeout_s, health_passes, strategy, drain_s, stop_grace_s, created_at, updated_at)
		VALUES (1, 1, 'web', 'nginx:1', 'running', 60, 3, 'blue_green', 10, 10, ?, ?)`, appTS, appTS)
	exec(`INSERT INTO domains(id, name, kind, service_id, cert_source, created_at) VALUES (1, ?, 'app', 1, 'upload', ?)`, certDomain, appTS)
	exec(`INSERT INTO domains(id, name, kind, service_id, cert_source, created_at) VALUES (2, 'auto.example.com', 'app', 1, 'acme', ?)`, appTS)
	exec(`INSERT INTO domain_certificates(domain_id, chain_pem, key_ciphertext, sha256, issuer, sans_json, not_before, not_after, cloudflare_origin, actor_kind, actor_id, uploaded_at)
		VALUES (1, 'chain-text', ?, 'aa', 'Test CA', '[]', ?, '2036-01-01T00:00:00.000Z', 0, 'user', '1', ?)`, ct, appTS, appTS)
}

// dropAdminCiphertexts leaves the uploaded key as the ONLY ciphertext in the database: the
// admin's TOTP seeds are cleared and the recorded key id removed, as after `admin reset`
// on a server whose key was then lost. Without this the admin's own seed would trigger
// every check by itself and the test could not tell whether the uploaded key counts.
func dropAdminCiphertexts(t *testing.T, data string) {
	t.Helper()
	ctx := context.Background()
	st, err := store.Open(ctx, data)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	for _, q := range []string{`UPDATE users SET totp_seed = NULL, totp_pending_seed = NULL`, `DELETE FROM setup_state`, `DELETE FROM meta WHERE key = 'secretbox_key_id'`} {
		if _, err := st.W.ExecContext(ctx, q); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
	if ok, err := secretbox.CiphertextsExist(ctx, st.R, secretbox.AdminColumns()); err != nil || ok {
		t.Fatalf("admin ciphertexts remain: %v %v", ok, err)
	}
	if ok, err := secretbox.CiphertextsExist(ctx, st.R, secretbox.AppColumns()); err != nil || !ok {
		t.Fatalf("the uploaded key is not seen: %v %v", ok, err)
	}
}

// startRefused runs a server start that must be refused. A start that is NOT refused would
// run until its context ends, so the context has a short deadline: the test then sees a nil
// error instead of hanging.
func startRefused(t *testing.T, data string) error {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	return runServer(ctx, serverConfig{Data: data, ControlSocket: shortSock(t)}, slog.New(slog.NewTextHandler(io.Discard, nil)), nil)
}

func certCiphertext(t *testing.T, data string) string {
	t.Helper()
	return dbString(t, data, `SELECT hex(key_ciphertext) FROM domain_certificates`)
}

func noCertKeyIn(t *testing.T, outs ...string) {
	t.Helper()
	for _, o := range outs {
		if strings.Contains(o, certKeySentinel) || strings.Contains(o, "chain-text") {
			t.Errorf("the output contains certificate material: %q", o)
		}
	}
}

// With an uploaded key as the only app ciphertext, a start without the key file is
// refused and creates no key, whether the database records the key id or not.
func TestUploadedKeysCountForTheWrongKeyRefusalAtStart(t *testing.T) {
	// Variant A: the database still records the key id. Variant B: only the uploaded key
	// is left (no admin ciphertext, no recorded id), so ONLY the app column can refuse.
	for _, onlyUploaded := range []bool{false, true} {
		a := seedAdmin(t)
		seedUploadedCert(t, a.data)
		if onlyUploaded {
			dropAdminCiphertexts(t, a.data)
		}
		before := certCiphertext(t, a.data)
		if err := os.Remove(secretbox.KeyPath(a.data)); err != nil {
			t.Fatal(err)
		}
		err := startRefused(t, a.data)
		if err == nil || !strings.Contains(err.Error(), "is missing") || !strings.Contains(err.Error(), "--forget-app-secrets") ||
			!strings.Contains(err.Error(), "stored certificate keys") {
			t.Fatalf("only the uploaded key=%v: %v", onlyUploaded, err)
		}
		if onlyUploaded && !strings.Contains(err.Error(), "encrypted data exists") {
			t.Errorf("refused for another reason than the encrypted data: %v", err)
		}
		if _, err := os.Stat(secretbox.KeyPath(a.data)); err == nil {
			t.Error("a new key was created next to an uploaded certificate key")
		}
		if certCiphertext(t, a.data) != before {
			t.Error("the stored key changed")
		}
		noCertKeyIn(t, err.Error())
	}
}

// A WRONG key with no recorded key id (a restored database) is detected through the
// uploaded key's ciphertext header alone.
func TestWrongKeyIsDetectedFromAnUploadedKeyAlone(t *testing.T) {
	a := seedAdmin(t)
	seedUploadedCert(t, a.data)
	dropAdminCiphertexts(t, a.data)
	other := make([]byte, 32)
	if _, err := rand.Read(other); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(secretbox.KeyPath(a.data), other, 0o600); err != nil {
		t.Fatal(err)
	}
	err := startRefused(t, a.data)
	if err == nil || !strings.Contains(err.Error(), "does not match") {
		t.Fatalf("a wrong key was accepted: %v", err)
	}
	if got, _ := os.ReadFile(secretbox.KeyPath(a.data)); !bytes.Equal(got, other) {
		t.Error("the key file was replaced")
	}
	if got := dbString(t, a.data, `SELECT COALESCE((SELECT value FROM meta WHERE key = 'secretbox_key_id'), '<none>')`); got != "<none>" {
		t.Errorf("the wrong key was adopted: %q", got)
	}
}

func TestAdminResetRefusesWithUploadedKeysAndAWrongKey(t *testing.T) {
	for _, mode := range []string{"missing", "wrong"} {
		a := seedAdmin(t)
		seedUploadedCert(t, a.data)
		before := certCiphertext(t, a.data)
		recorded := dbString(t, a.data, `SELECT value FROM meta WHERE key = 'secretbox_key_id'`)
		other := make([]byte, 32)
		if _, err := rand.Read(other); err != nil {
			t.Fatal(err)
		}
		if mode == "missing" {
			if err := os.Remove(secretbox.KeyPath(a.data)); err != nil {
				t.Fatal(err)
			}
		} else if err := os.WriteFile(secretbox.KeyPath(a.data), other, 0o600); err != nil {
			t.Fatal(err)
		}
		code, out, errOut := runReset(t, a.data, "--yes")
		if code != 1 || !strings.Contains(errOut, "--forget-app-secrets") || !strings.Contains(errOut, "stored certificate keys") {
			t.Fatalf("%s: exit %d\n%s%s", mode, code, out, errOut)
		}
		if mode == "missing" {
			if _, err := os.Stat(secretbox.KeyPath(a.data)); err == nil {
				t.Error("a key was created")
			}
		} else if got, _ := os.ReadFile(secretbox.KeyPath(a.data)); !bytes.Equal(got, other) {
			t.Error("the key file was replaced")
		}
		if certCiphertext(t, a.data) != before || dbCount(t, a.data, `SELECT count(*) FROM domain_certificates`) != 1 {
			t.Errorf("%s: the uploaded key changed although the reset was refused", mode)
		}
		if dbCount(t, a.data, `SELECT count(*) FROM sessions`) != 1 || dbCount(t, a.data, `SELECT count(*) FROM api_tokens WHERE revoked_at IS NULL`) != 2 {
			t.Errorf("%s: the admin state was cleared although the reset was refused", mode)
		}
		if got := dbString(t, a.data, `SELECT value FROM meta WHERE key = 'secretbox_key_id'`); got != recorded {
			t.Errorf("%s: the recorded key id changed", mode)
		}
		if dbCount(t, a.data, `SELECT count(*) FROM domains WHERE cert_key_lost = 1`) != 0 {
			t.Errorf("%s: a domain was flagged by a refused reset", mode)
		}
		noCertKeyIn(t, out, errOut)
	}
}

func TestForgetAppSecretsDeletesUploadedKeysAndFlagsDomains(t *testing.T) {
	a := seedAdmin(t)
	seedAppSecrets(t, a.data) // an env version and a registry credential too: all three kinds go together
	st, err := store.Open(context.Background(), a.data)
	if err != nil {
		t.Fatal(err)
	}
	key, _ := os.ReadFile(secretbox.KeyPath(a.data))
	box, _ := secretbox.New(key)
	ct, _ := box.Seal("domain_certificates/"+certDomain+"/key", []byte(certKeySentinel))
	for _, q := range []string{
		`INSERT INTO domains(id, name, kind, service_id, cert_source, created_at) VALUES (1, '` + certDomain + `', 'app', 1, 'upload', '` + appTS + `')`,
		`INSERT INTO domains(id, name, kind, service_id, cert_source, created_at) VALUES (2, 'auto.example.com', 'app', 1, 'acme', '` + appTS + `')`,
		`INSERT INTO domains(id, name, kind, created_at) VALUES (3, 'panel.example.com', 'panel', '` + appTS + `')`,
	} {
		if _, err := st.W.Exec(q); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := st.W.Exec(`INSERT INTO domain_certificates(domain_id, chain_pem, key_ciphertext, sha256, issuer, sans_json, not_before, not_after, cloudflare_origin, actor_kind, actor_id, uploaded_at)
		VALUES (1, 'chain-text', ?, 'aa', 'Test CA', '[]', ?, '2036-01-01T00:00:00.000Z', 0, 'user', '1', ?)`, ct, appTS, appTS); err != nil {
		t.Fatal(err)
	}
	st.Close()
	if err := os.Remove(secretbox.KeyPath(a.data)); err != nil {
		t.Fatal(err)
	}
	// Declining the second question changes nothing, and the list names the domain first.
	var o, e bytes.Buffer
	if code := adminReset([]string{"reset", "--data", a.data, "--forget-app-secrets"}, strings.NewReader("reset\nno\n"), true, os.Geteuid(), &o, &e); code != 1 {
		t.Fatalf("declined: exit %d\n%s%s", code, o.String(), e.String())
	}
	if dbCount(t, a.data, `SELECT count(*) FROM domain_certificates`) != 1 || dbCount(t, a.data, `SELECT count(*) FROM domains WHERE cert_key_lost = 1`) != 0 {
		t.Fatal("something was deleted although the second question was declined")
	}
	if !strings.Contains(o.String(), "uploaded certificate and private key for "+certDomain) {
		t.Errorf("the list lacks the uploaded certificate:\n%s", o.String())
	}
	// Confirming deletes the keys and flags the domains.
	o.Reset()
	e.Reset()
	if code := adminReset([]string{"reset", "--data", a.data, "--forget-app-secrets"}, strings.NewReader("reset\nforget\n"), true, os.Geteuid(), &o, &e); code != 0 {
		t.Fatalf("exit %d\n%s%s", code, o.String(), e.String())
	}
	out := o.String()
	li, di := strings.Index(out, "uploaded certificate and private key for"), strings.Index(out, "Reset done")
	if li < 0 || di < 0 || li > di {
		t.Errorf("the list must come before the result:\n%s", out)
	}
	if !strings.Contains(out, "1 uploaded certificate(s) deleted on 1 domain(s)") {
		t.Errorf("the result lacks the certificate count:\n%s", out)
	}
	noCertKeyIn(t, out, e.String())
	if n := dbCount(t, a.data, `SELECT count(*) FROM domain_certificates`); n != 0 {
		t.Errorf("%d certificates left", n)
	}
	// Only the uploaded domain is flagged; it stays an upload domain; the others are untouched.
	if got := dbString(t, a.data, `SELECT group_concat(name || '/' || cert_source || '/' || cert_key_lost, ',') FROM (SELECT * FROM domains ORDER BY id)`); got !=
		certDomain+"/upload/1,auto.example.com/acme/0,panel.example.com/acme/0" {
		t.Errorf("domains after the forget: %q", got)
	}
	// The env versions and the registry credential went with them, as before.
	if dbCount(t, a.data, `SELECT count(*) FROM service_env_versions`) != 0 {
		t.Error("env versions left")
	}
	// A second reset has nothing to forget and succeeds without the flag.
	if code, out, errOut := runReset(t, a.data, "--yes"); code != 0 {
		t.Fatalf("second reset: exit %d\n%s%s", code, out, errOut)
	}
}

// With the right key, neither a plain reset nor the flag touches an uploaded key.
func TestAdminResetWithTheKeyKeepsUploadedKeys(t *testing.T) {
	for _, extra := range [][]string{{"--yes"}, {"--yes", "--forget-app-secrets"}} {
		a := seedAdmin(t)
		seedUploadedCert(t, a.data)
		before := certCiphertext(t, a.data)
		keyBefore, _ := os.ReadFile(secretbox.KeyPath(a.data))
		code, out, errOut := runReset(t, a.data, extra...)
		if code != 0 {
			t.Fatalf("%v: exit %d\n%s%s", extra, code, out, errOut)
		}
		if certCiphertext(t, a.data) != before {
			t.Errorf("%v: the uploaded key changed", extra)
		}
		if dbCount(t, a.data, `SELECT count(*) FROM domains WHERE cert_key_lost = 1`) != 0 {
			t.Errorf("%v: a domain was flagged although the key is present", extra)
		}
		if after, _ := os.ReadFile(secretbox.KeyPath(a.data)); !bytes.Equal(after, keyBefore) {
			t.Errorf("%v: the key changed", extra)
		}
		if !strings.Contains(out, "app secrets kept") {
			t.Errorf("%v: the output does not say the app secrets were kept:\n%s", extra, out)
		}
		noCertKeyIn(t, out, errOut)
	}
}

// seedStoredCert is what plan 0027 stores: a certificates row (key sealed under certificates/<id>/key)
// that one upload domain uses.
func seedStoredCert(t *testing.T, data string) {
	t.Helper()
	ctx := context.Background()
	st, err := store.Open(ctx, data)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	key, err := os.ReadFile(secretbox.KeyPath(data))
	if err != nil {
		t.Fatal(err)
	}
	box, err := secretbox.New(key)
	if err != nil {
		t.Fatal(err)
	}
	ct, err := box.Seal("certificates/5/key", []byte(certKeySentinel))
	if err != nil {
		t.Fatal(err)
	}
	for _, q := range []struct {
		q    string
		args []any
	}{
		{`INSERT INTO projects(id, name, created_at) VALUES (1, 'demo', ?)`, []any{appTS}},
		{`INSERT INTO services(id, project_id, name, image_ref, health_kind, health_timeout_s, health_passes, strategy, drain_s, stop_grace_s, created_at, updated_at)
			VALUES (1, 1, 'web', 'nginx:1', 'running', 60, 3, 'blue_green', 10, 10, ?, ?)`, []any{appTS, appTS}},
		{`INSERT INTO certificates(id, name, chain_pem, key_ciphertext, sha256, issuer, sans_json, not_before, not_after, cloudflare_origin, actor_kind, actor_id, uploaded_at)
			VALUES (5, 'files-cert', 'chain-text', ?, 'aa', 'Test CA', '[]', ?, '2036-01-01T00:00:00.000Z', 0, 'user', '1', ?)`, []any{ct, appTS, appTS}},
		{`INSERT INTO domains(id, name, kind, service_id, cert_source, certificate_id, created_at) VALUES (1, ?, 'app', 1, 'upload', 5, ?)`, []any{certDomain, appTS}},
		{`INSERT INTO domains(id, name, kind, service_id, cert_source, created_at) VALUES (2, 'auto.example.com', 'app', 1, 'acme', ?)`, []any{appTS}},
	} {
		if _, err := st.W.ExecContext(ctx, q.q, q.args...); err != nil {
			t.Fatalf("%s: %v", q.q, err)
		}
	}
}

// A stored certificate's key alone makes a start without the key file refuse, with the
// hint naming stored certificate keys (plan 0027, D6).
func TestStoredCertificateKeysCountForTheMissingKeyRefusalAtStart(t *testing.T) {
	a := seedAdmin(t)
	seedStoredCert(t, a.data)
	st, err := store.Open(context.Background(), a.data)
	if err != nil {
		t.Fatal(err)
	}
	for _, q := range []string{`UPDATE users SET totp_seed = NULL, totp_pending_seed = NULL`, `DELETE FROM setup_state`, `DELETE FROM meta WHERE key = 'secretbox_key_id'`} {
		if _, err := st.W.Exec(q); err != nil {
			t.Fatal(err)
		}
	}
	st.Close()
	before := dbString(t, a.data, `SELECT hex(key_ciphertext) FROM certificates`)
	if err := os.Remove(secretbox.KeyPath(a.data)); err != nil {
		t.Fatal(err)
	}
	err = startRefused(t, a.data)
	if err == nil || !strings.Contains(err.Error(), "is missing") || !strings.Contains(err.Error(), "stored certificate keys") || !strings.Contains(err.Error(), "--forget-app-secrets") {
		t.Fatalf("%v", err)
	}
	if _, err := os.Stat(secretbox.KeyPath(a.data)); err == nil {
		t.Error("a new key was created next to a stored certificate key")
	}
	if dbString(t, a.data, `SELECT hex(key_ciphertext) FROM certificates`) != before {
		t.Error("the stored key changed")
	}
	noCertKeyIn(t, err.Error())
}

// --forget-app-secrets clears both tables in one go: the stored certificates and the leftover
// old rows, detaches and flags the domains, and lists the names first.
func TestForgetAppSecretsDeletesStoredCertificatesAndOldRows(t *testing.T) {
	a := seedAdmin(t)
	seedStoredCert(t, a.data)
	st, err := store.Open(context.Background(), a.data)
	if err != nil {
		t.Fatal(err)
	}
	key, _ := os.ReadFile(secretbox.KeyPath(a.data))
	box, _ := secretbox.New(key)
	ct, _ := box.Seal("domain_certificates/other.example.com/key", []byte(certKeySentinel))
	for _, q := range []string{
		`INSERT INTO domains(id, name, kind, service_id, cert_source, created_at) VALUES (3, 'other.example.com', 'app', 1, 'upload', '` + appTS + `')`,
	} {
		if _, err := st.W.Exec(q); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := st.W.Exec(`INSERT INTO domain_certificates(domain_id, chain_pem, key_ciphertext, sha256, issuer, sans_json, not_before, not_after, cloudflare_origin, actor_kind, actor_id, uploaded_at)
		VALUES (3, 'chain-text', ?, 'bb', 'Test CA', '[]', ?, '2036-01-01T00:00:00.000Z', 0, 'user', '1', ?)`, ct, appTS, appTS); err != nil {
		t.Fatal(err)
	}
	st.Close()
	if err := os.Remove(secretbox.KeyPath(a.data)); err != nil {
		t.Fatal(err)
	}
	var o, e bytes.Buffer
	if code := adminReset([]string{"reset", "--data", a.data, "--forget-app-secrets"}, strings.NewReader("reset\nforget\n"), true, os.Geteuid(), &o, &e); code != 0 {
		t.Fatalf("exit %d\n%s%s", code, o.String(), e.String())
	}
	out := o.String()
	if !strings.Contains(out, "files-cert") || !strings.Contains(out, "other.example.com") {
		t.Errorf("the list lacks a certificate name:\n%s", out)
	}
	noCertKeyIn(t, out, e.String())
	if dbCount(t, a.data, `SELECT count(*) FROM certificates`) != 0 || dbCount(t, a.data, `SELECT count(*) FROM domain_certificates`) != 0 {
		t.Error("certificates left")
	}
	if got := dbString(t, a.data, `SELECT group_concat(name || '/' || cert_source || '/' || cert_key_lost || '/' || COALESCE(certificate_id, 'null'), ',') FROM (SELECT * FROM domains ORDER BY id)`); got !=
		certDomain+"/upload/1/null,auto.example.com/acme/0/null,other.example.com/upload/1/null" {
		t.Errorf("domains after the forget: %q", got)
	}
}
