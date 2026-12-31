package secretbox

import (
	"bytes"
	"context"
	"database/sql"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	_ "modernc.org/sqlite"
)

var ctx0 = context.Background()

func newBox(t *testing.T, fill byte) *Box {
	t.Helper()
	b, err := New(bytes.Repeat([]byte{fill}, 32))
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func TestSecretboxRoundTrip(t *testing.T) {
	b := newBox(t, 1)
	for _, pt := range [][]byte{nil, []byte("x"), bytes.Repeat([]byte("seed"), 100)} {
		ct, err := b.Seal("users/1/totp_seed", pt)
		if err != nil {
			t.Fatal(err)
		}
		if ct[0] != 1 || len(ct) != 1+4+12+len(pt)+16 {
			t.Fatalf("format: version %d len %d", ct[0], len(ct))
		}
		if len(pt) > 3 && bytes.Contains(ct, pt[:4]) {
			t.Fatal("plaintext visible in the ciphertext")
		}
		got, err := b.Open("users/1/totp_seed", ct)
		if err != nil || !bytes.Equal(got, pt) {
			t.Fatalf("%q %v", got, err)
		}
	}
	// A fresh nonce each time.
	a, _ := b.Seal("x", []byte("same"))
	c, _ := b.Seal("x", []byte("same"))
	if bytes.Equal(a, c) {
		t.Fatal("two seals of the same value are identical")
	}
	if _, err := New(make([]byte, 31)); err == nil {
		t.Fatal("short key accepted")
	}
}

func TestSecretboxAADBinding(t *testing.T) {
	b := newBox(t, 1)
	ct, _ := b.Seal("users/1/totp_seed", []byte("secret"))
	for _, aad := range []string{"users/2/totp_seed", "users/1/totp_pending_seed", "setup_state/1/pending_seed", ""} {
		if _, err := b.Open(aad, ct); !errors.Is(err, ErrCorrupt) {
			t.Errorf("aad %q: %v", aad, err)
		}
	}
	// A flipped bit anywhere after the key id fails.
	for i := 1 + keyIDLen; i < len(ct); i++ {
		bad := append([]byte(nil), ct...)
		bad[i] ^= 1
		if _, err := b.Open("users/1/totp_seed", bad); !errors.Is(err, ErrCorrupt) {
			t.Fatalf("byte %d: %v", i, err)
		}
	}
	for _, bad := range [][]byte{nil, {1}, ct[:20], append([]byte{2}, ct[1:]...)} {
		if _, err := b.Open("users/1/totp_seed", bad); !errors.Is(err, ErrCorrupt) {
			t.Errorf("malformed %x: %v", bad, err)
		}
	}
}

func TestSecretboxWrongKeyIDRefused(t *testing.T) {
	ct, _ := newBox(t, 1).Seal("a/1/b", []byte("Zq9plain"))
	_, err := newBox(t, 2).Open("a/1/b", ct)
	if !errors.Is(err, ErrWrongKey) {
		t.Fatalf("%v", err)
	}
	if strings.Contains(err.Error(), "Zq9plain") {
		t.Fatal("error carries plaintext")
	}
}

func dataDir(t *testing.T) string {
	t.Helper()
	d := t.TempDir()
	os.Chmod(d, 0o700)
	return d
}

func TestKeyCreatedAndReloaded(t *testing.T) {
	d := dataDir(t)
	none := func() (bool, error) { return false, nil }
	b1, created, err := LoadOrCreate(ctx0, d, nil, none)
	if err != nil || !created {
		t.Fatalf("%v %v", created, err)
	}
	st, err := os.Stat(KeyPath(d))
	if err != nil || st.Mode().Perm() != 0o600 || st.Size() != 32 {
		t.Fatalf("key file: %v %v", st, err)
	}
	if ds, _ := os.Stat(filepath.Dir(KeyPath(d))); ds.Mode().Perm() != 0o700 {
		t.Fatalf("keys dir mode %v", ds.Mode().Perm())
	}
	// Atomic write: nothing but master.key in keys/.
	if ents, _ := os.ReadDir(filepath.Dir(KeyPath(d))); len(ents) != 1 {
		t.Fatalf("leftovers: %v", ents)
	}
	ct, _ := b1.Seal("a/1/b", []byte("v"))
	b2, created, err := LoadOrCreate(ctx0, d, nil, func() (bool, error) { t.Fatal("asked after the key exists"); return false, nil })
	if err != nil || created {
		t.Fatalf("%v %v", created, err)
	}
	if got, err := b2.Open("a/1/b", ct); err != nil || string(got) != "v" {
		t.Fatalf("reloaded key differs: %q %v", got, err)
	}
}

func TestMissingKeyWithCiphertextsRefusesStart(t *testing.T) {
	d := dataDir(t)
	_, _, err := LoadOrCreate(ctx0, d, nil, func() (bool, error) { return true, nil })
	if err == nil || !strings.Contains(err.Error(), "missing but encrypted data exists") || !strings.Contains(err.Error(), "admin reset") {
		t.Fatalf("%v", err)
	}
	if _, err := os.Stat(KeyPath(d)); err == nil {
		t.Fatal("a key was created anyway")
	}
	// A failing check also refuses (fail closed).
	if _, _, err := LoadOrCreate(ctx0, d, nil, func() (bool, error) { return false, errors.New("db down") }); err == nil {
		t.Fatal("check error ignored")
	}
	if _, err := os.Stat(KeyPath(d)); err == nil {
		t.Fatal("a key was created after a failed check")
	}
}

func TestSecretboxRefusesBadKeyFile(t *testing.T) {
	none := func() (bool, error) { return false, nil }
	cases := map[string]func(p string){
		"short":      func(p string) { os.WriteFile(p, make([]byte, 31), 0o600) },
		"long":       func(p string) { os.WriteFile(p, make([]byte, 33), 0o600) },
		"empty":      func(p string) { os.WriteFile(p, nil, 0o600) },
		"group":      func(p string) { os.WriteFile(p, make([]byte, 32), 0o640); os.Chmod(p, 0o640) },
		"other":      func(p string) { os.WriteFile(p, make([]byte, 32), 0o604); os.Chmod(p, 0o604) },
		"directory":  func(p string) { os.Mkdir(p, 0o700) },
		"symlink":    func(p string) { os.Symlink("/etc/hostname", p) },
		"unreadable": func(p string) { os.WriteFile(p, make([]byte, 32), 0o000); os.Chmod(p, 0o000) },
	}
	for name, mk := range cases {
		t.Run(name, func(t *testing.T) {
			if name == "unreadable" && os.Geteuid() == 0 {
				t.Skip("root reads everything")
			}
			d := dataDir(t)
			os.Mkdir(filepath.Join(d, "keys"), 0o700)
			p := KeyPath(d)
			mk(p)
			before, _ := os.Lstat(p)
			_, created, err := LoadOrCreate(ctx0, d, nil, none)
			if err == nil || created {
				t.Fatalf("accepted a %s key file", name)
			}
			after, lerr := os.Lstat(p)
			if lerr != nil || after.Mode() != before.Mode() || after.Size() != before.Size() {
				t.Fatal("the bad key file was replaced or changed")
			}
		})
	}
}

func TestLooseKeysDirRefused(t *testing.T) {
	d := dataDir(t)
	os.Mkdir(filepath.Join(d, "keys"), 0o755)
	os.Chmod(filepath.Join(d, "keys"), 0o755)
	if _, _, err := LoadOrCreate(ctx0, d, nil, nil); err == nil || !strings.Contains(err.Error(), "chmod 700") {
		t.Fatalf("%v", err)
	}
}

func TestCiphertextsExist(t *testing.T) {
	ctx := context.Background()
	db, err := sql.Open("sqlite", filepath.Join(t.TempDir(), "t.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	cols := []Column{{Table: "users", Column: "totp_seed"}, {Table: "setup_state", Column: "pending_seed"}}
	// No tables yet: empty.
	if ok, err := CiphertextsExist(ctx, db, cols); err != nil || ok {
		t.Fatalf("%v %v", ok, err)
	}
	db.Exec(`CREATE TABLE users (id INTEGER PRIMARY KEY, totp_seed BLOB)`)
	db.Exec(`CREATE TABLE setup_state (id INTEGER PRIMARY KEY, pending_seed BLOB)`)
	db.Exec(`INSERT INTO users (id) VALUES (1)`)
	if ok, err := CiphertextsExist(ctx, db, cols); err != nil || ok {
		t.Fatalf("NULL counted: %v %v", ok, err)
	}
	db.Exec(`INSERT INTO setup_state (id, pending_seed) VALUES (1, x'01')`)
	if ok, err := CiphertextsExist(ctx, db, cols); err != nil || !ok {
		t.Fatalf("%v %v", ok, err)
	}
	if _, err := CiphertextsExist(ctx, db, []Column{{Table: "users; DROP", Column: "x"}}); err == nil {
		t.Fatal("bad identifier accepted")
	}
	if len(Columns()) < 3 {
		t.Fatal("the M2 columns are not listed")
	}
}

type fakeMeta struct {
	id  string
	set bool
}

func (f *fakeMeta) KeyID(context.Context) (string, bool, error) { return f.id, f.set, nil }
func (f *fakeMeta) SetKeyID(_ context.Context, id string) error {
	f.id, f.set = id, true
	return nil
}

func TestKeyIDRecordedAndChecked(t *testing.T) {
	none := func() (bool, error) { return false, nil }
	d := dataDir(t)
	m := &fakeMeta{}
	b, created, err := LoadOrCreate(ctx0, d, m, none)
	if err != nil || !created || m.id != b.KeyID() || len(m.id) != 8 {
		t.Fatalf("%v %v %q", created, err, m.id)
	}
	// Same key, same id: fine.
	if _, created, err := LoadOrCreate(ctx0, d, m, none); err != nil || created {
		t.Fatalf("%v %v", created, err)
	}
	// Key present but the recorded id differs: refused, key untouched.
	other := &fakeMeta{id: "deadbeef", set: true}
	before, _ := os.ReadFile(KeyPath(d))
	if _, _, err := LoadOrCreate(ctx0, d, other, none); err == nil || !strings.Contains(err.Error(), "does not match") {
		t.Fatalf("%v", err)
	}
	if after, _ := os.ReadFile(KeyPath(d)); !bytes.Equal(before, after) {
		t.Fatal("key changed")
	}
	// Key missing but the id is recorded: refused, nothing created.
	os.Remove(KeyPath(d))
	if _, _, err := LoadOrCreate(ctx0, d, m, none); err == nil || !strings.Contains(err.Error(), "records its key") {
		t.Fatalf("%v", err)
	}
	if _, err := os.Stat(KeyPath(d)); err == nil {
		t.Fatal("a key was created although the DB records one")
	}
	// A key without a recorded id (an earlier version's) is adopted.
	d2 := dataDir(t)
	LoadOrCreate(ctx0, d2, nil, none)
	m2 := &fakeMeta{}
	b2, created, err := LoadOrCreate(ctx0, d2, m2, none)
	if err != nil || created || m2.id != b2.KeyID() {
		t.Fatalf("adopt: %v %v %q", created, err, m2.id)
	}
}

func TestSQLMetaRoundTrip(t *testing.T) {
	db, err := sql.Open("sqlite", filepath.Join(t.TempDir(), "t.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	db.Exec(`CREATE TABLE meta (key TEXT PRIMARY KEY, value TEXT NOT NULL)`)
	m := SQLMeta{R: db, W: db}
	if _, ok, err := m.KeyID(ctx0); ok || err != nil {
		t.Fatalf("%v %v", ok, err)
	}
	m.SetKeyID(ctx0, "00112233")
	m.SetKeyID(ctx0, "aabbccdd")
	if id, ok, err := m.KeyID(ctx0); id != "aabbccdd" || !ok || err != nil {
		t.Fatalf("%q %v %v", id, ok, err)
	}
}

func TestLeftoverTempKeyRemoved(t *testing.T) {
	d := dataDir(t)
	os.Mkdir(filepath.Join(d, "keys"), 0o700)
	tmp := filepath.Join(d, "keys", "master.key.tmp123")
	os.WriteFile(tmp, make([]byte, 32), 0o600)
	if _, _, err := LoadOrCreate(ctx0, d, nil, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(tmp); err == nil {
		t.Fatal("leftover temp key not removed")
	}
}

func TestCheckKeyStatesAndLostKeyMessages(t *testing.T) {
	none := func() (bool, error) { return false, nil }
	d := dataDir(t)
	m := &fakeMeta{}
	if st, err := CheckKey(ctx0, d, m); err != nil || st != KeyMissing {
		t.Fatalf("no key: %v %v", st, err)
	}
	if _, _, err := LoadOrCreate(ctx0, d, m, none); err != nil {
		t.Fatal(err)
	}
	if st, err := CheckKey(ctx0, d, m); err != nil || st != KeyOK {
		t.Fatalf("own key: %v %v", st, err)
	}
	if st, _ := CheckKey(ctx0, d, &fakeMeta{}); st != KeyOK {
		t.Errorf("a key with no recorded id: %v", st)
	}
	if st, _ := CheckKey(ctx0, d, &fakeMeta{id: "deadbeef", set: true}); st != KeyWrong {
		t.Errorf("a different recorded id: %v", st)
	}
	before, _ := os.ReadFile(KeyPath(d))
	os.WriteFile(KeyPath(d), before[:5], 0o600)
	if st, _ := CheckKey(ctx0, d, m); st != KeyUnusable {
		t.Errorf("a damaged key: %v", st)
	}
	os.WriteFile(KeyPath(d), before, 0o600)
	// Every lost-or-wrong-key refusal names the way out, including the app-secrets flag.
	_, _, err := LoadOrCreate(ctx0, d, &fakeMeta{id: "deadbeef", set: true}, none)
	os.Remove(KeyPath(d))
	_, _, err2 := LoadOrCreate(ctx0, d, m, none)
	_, _, err3 := LoadOrCreate(ctx0, dataDir(t), nil, func() (bool, error) { return true, nil })
	for i, e := range []error{err, err2, err3} {
		if e == nil || !strings.Contains(e.Error(), "restore the key from a backup") && !strings.Contains(e.Error(), "Restore the key from a backup") ||
			!strings.Contains(e.Error(), "--forget-app-secrets") || !strings.Contains(e.Error(), "serverdock admin reset") {
			t.Errorf("message %d: %v", i, e)
		}
	}
	// AppColumns are part of Columns, and Columns still has the admin ones. The uploaded
	// certificate keys (plan 0006) are an app column: the start and `admin reset` refusal counts them.
	if len(Columns()) != len(AdminColumns())+len(AppColumns()) || len(AppColumns()) != 28 { // M5 adds five build columns (plan 0007), M6 the backup target secret (plan 0008), M8 notify_channels.secret (plan 0011), stored certificates (plan 0027), config files (plan 0038), zone tokens and tunnel secrets (plan 0041), lookup tokens (plan 0040), backup targets (plan 0042), config files of a repository and applied stacks (plan 0044), previews and CI deploy hooks (plan 0045), the internal CA (plan 0046), explorer passwords and push (plan 0047), shared variables (plan 0051), moving in (plan 0056)
		t.Errorf("%v", Columns())
	}
	hasCertKey, hasLegacy := false, false
	for _, c := range AppColumns() {
		hasCertKey = hasCertKey || c.Table == "certificates" && c.Column == "key_ciphertext"
		hasLegacy = hasLegacy || c.Table == "domain_certificates" && c.Column == "key_ciphertext"
	}
	if !hasCertKey || !hasLegacy {
		t.Error("certificates.key_ciphertext and the old domain_certificates.key_ciphertext (kept until the next minor release) are both app columns")
	}
	for _, c := range AdminColumns() {
		if c.Table == "domain_certificates" || c.Table == "certificates" {
			t.Error("an uploaded key is not admin data: `admin reset` must not clear it")
		}
	}
}

func init() { Register("a"); Register("x") } // the tests' own AAD classes

func TestSealRefusesUnregisteredClass(t *testing.T) {
	b := newBox(t, 1)
	if _, err := b.Seal("nosuchclass/1/x", []byte("v")); !errors.Is(err, ErrUnregisteredClass) {
		t.Fatalf("an unregistered class was sealed: %v", err)
	}
	for _, aad := range []string{"users/1/totp_seed", "service_env_versions/3/v2", "meta/state_backup_mac", "backups/some/key"} {
		if _, err := b.Seal(aad, []byte("v")); err != nil {
			t.Errorf("%s: %v", aad, err)
		}
	}
}

// Every registered column builds the AAD its package seals with (spot-checked against the
// formats in the migrations' comments), and nothing sealed in the database is outside SealedValues.
func TestRegisteredAADFormats(t *testing.T) {
	want := map[string][]string{
		"service_env_versions.ciphertext":  {"service_env_versions/3/v2", "3", "2"},
		"service_file_versions.ciphertext": {"service_file_versions/3/v2", "3", "2"},
		"registries.secret":                {"registries/ghcr.io/secret", "ghcr.io"},
		"certificates.key_ciphertext":      {"certificates/9/key", "9"},
		"github_app.private_key":           {"github_app/12/private_key", "12"},
		"notify_channels.secret":           {"notify_channels/ops", "ops"},
		"backup_target.secret":             {"backup_target/secret"},
		"backup_targets.secret":            {"backup_targets/2/secret", "2"},
		"users.totp_seed":                  {"users/4/totp_seed", "4"},
		"preview_settings.env":             {"preview_settings/7/env", "7"},
		"preview_settings.hook_secret":     {"preview_settings/abc/hook_secret", "abc"},
		"previews.compose_file":            {"previews/5/compose_file", "5"},
		"image_hooks.secret":               {"image_hooks/abc/secret", "abc"},
		"database_readers.password_enc":    {"database_readers/6/password_enc", "6"},
		"push_keys.private_enc":            {"push_keys/1/private_enc", "1"},
		"push_subscriptions.sub_enc":       {"push_subscriptions/abc/sub_enc", "abc"},
	}
	for _, c := range SealedValues() {
		w, ok := want[c.Table+"."+c.Column]
		if !ok {
			continue
		}
		if got := c.AAD(w[1:]); got != w[0] {
			t.Errorf("%s.%s: AAD %q, want %q", c.Table, c.Column, got, w[0])
		}
		delete(want, c.Table+"."+c.Column)
	}
	if len(want) != 0 {
		t.Errorf("not registered: %v", want)
	}
}

func writeRetired(t *testing.T, dir string, b *Box, key []byte) {
	t.Helper()
	if err := os.MkdirAll(RetiredDir(dir), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(RetiredDir(dir), b.KeyID()+".key"), key, 0o600); err != nil {
		t.Fatal(err)
	}
}

// A retired key opens the backups class (and the re-key opener), and nothing else.
func TestRetiredKeyOpensOnlyBackups(t *testing.T) {
	dir := t.TempDir()
	oldKey := bytes.Repeat([]byte{1}, 32)
	old, _ := New(oldKey)
	cur := newBox(t, 2)
	writeRetired(t, dir, old, oldKey)

	wrapped, err := old.Seal("backups/2026/x", []byte("data key"))
	if err != nil {
		t.Fatal(err)
	}
	if pt, err := OpenBackup(dir, cur, "backups/2026/x", wrapped); err != nil || string(pt) != "data key" {
		t.Fatalf("an old backup did not open with its retired key: %q %v", pt, err)
	}
	// A database class sealed with the retired key does not open through the ring.
	sealed, _ := old.Seal("users/1/totp_seed", []byte("seed"))
	if _, err := OpenBackup(dir, cur, "users/1/totp_seed", sealed); err == nil {
		t.Error("a database class opened with a retired key")
	}
	if _, err := cur.Open("users/1/totp_seed", sealed); !errors.Is(err, ErrWrongKey) {
		t.Errorf("the current box opened a retired-key value: %v", err)
	}
	// A backup whose key was deleted says so.
	os.Remove(filepath.Join(RetiredDir(dir), old.KeyID()+".key"))
	if _, err := OpenBackup(dir, cur, "backups/2026/x", wrapped); !errors.Is(err, ErrWrongKey) {
		t.Errorf("without the file: %v", err)
	}
	// The re-key opener opens database classes with one named retired key.
	writeRetired(t, dir, old, oldKey)
	o, err := NewRekeyOpener(dir, old.KeyID())
	if err != nil {
		t.Fatal(err)
	}
	if pt, err := o.Open("users/1/totp_seed", sealed); err != nil || string(pt) != "seed" {
		t.Errorf("rekey opener: %q %v", pt, err)
	}
	ids, _ := ListRetired(dir)
	if len(ids) != 1 || ids[0] != old.KeyID() {
		t.Errorf("list %v", ids)
	}
	// A file whose content is not the key its name says is refused.
	os.WriteFile(filepath.Join(RetiredDir(dir), "deadbeef.key"), oldKey, 0o600)
	if _, err := NewRekeyOpener(dir, "deadbeef"); err == nil {
		t.Error("a retired key file with the wrong content was accepted")
	}
}

// Seal takes an AAD only when a registered column has its shape: a registered class with another
// column name, or with no key part, is refused, and each column's own AAD matches that column only.
func TestSealRefusesAShapeNoColumnHas(t *testing.T) {
	b := newBox(t, 1)
	for _, aad := range []string{"users/1/other", "users//totp_seed", "users/1", "service_env_versions/1/3", "service_env_versions//v3", "service_file_versions/1/3", "service_file_versions//v3",
		"registries/x", "meta/other", "backup_target/other", "github_app/1/other", "notify_channels/", "certificates/1"} {
		if _, err := b.Seal(aad, []byte("v")); !errors.Is(err, ErrUnregisteredClass) {
			t.Errorf("%q was sealed", aad)
		}
	}
	for _, aad := range []string{"users/1/totp_seed", "service_env_versions/4/v3", "registries/h/secret", "meta/state_backup_mac", "notify_channels/n", "backups/anything"} {
		if _, err := b.Seal(aad, []byte("v")); err != nil {
			t.Errorf("%q: %v", aad, err)
		}
	}
	for _, c := range SealedValues() {
		parts := make([]string, len(c.Key))
		for i := range parts {
			parts[i] = "7"
		}
		aad := c.AAD(parts)
		n := 0
		for _, d := range SealedValues() {
			if d.Match(aad) {
				n++
				if d.Table != c.Table || d.Column != c.Column {
					t.Errorf("%s.%s: its AAD %q also matches %s.%s", c.Table, c.Column, aad, d.Table, d.Column)
				}
			}
		}
		if n != 1 {
			t.Errorf("%s.%s: its AAD %q matches %d columns", c.Table, c.Column, aad, n)
		}
	}
}
