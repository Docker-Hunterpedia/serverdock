package main

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"syscall"
	"testing"

	"github.com/Docker-Hunterpedia/serverdock/internal/checks"
	"github.com/Docker-Hunterpedia/serverdock/internal/domainstore"
	"github.com/Docker-Hunterpedia/serverdock/internal/secretbox"
	"github.com/Docker-Hunterpedia/serverdock/internal/store"
)

// Sentinels: one for each thing the bundle must never hold.
const (
	sentEnvSecret   = "SENTINEL-env-secret-9f3a1c"
	sentRegPassword = "SENTINEL-registry-pw-77b2d0"
	sentUploadedKey = "SENTINELuploadedkeybytes0a1b2c3d"
	sentSetupToken  = "sd_setup_SENTINELsetuptoken55aa"
	sentAgentToken  = "SENTINEL-agent-token-c4d5e6f7"
	sentMasterKey   = "SENTINEL-master-key-0011223344"
	sentAPIToken    = "sd_SENTINELapitoken1234567890"
	sentDropIn      = "SENTINEL-dropin-secret-aa11bb"
	sentUserinfo    = "SENTINEL-userinfo-pw-5566cc"
	sentDBBytes     = "SENTINEL-database-content"
	sentLog         = "SENTINEL-deploy-log-content"
	sentLifecycle   = "SENTINEL-lifecycle-content"
	sentBackup      = "SENTINEL-backup-content"
	sentCaddy       = "SENTINEL-caddy-content"
	sentPKI         = "SENTINEL-pki-content"
)

type journalRun struct{ text string }

func (j journalRun) Run(ctx context.Context, name string, args ...string) ([]byte, error) {
	if name != "journalctl" {
		return nil, errors.New("unexpected " + name)
	}
	return []byte(j.text), nil
}

// sentTunnel stands for the tunnel's secret.
const sentTunnel = "SENTINEL-TUNNEL-SECRET"

func bundleRoot(t *testing.T) (bundleHost, string) {
	t.Helper()
	root := t.TempDir()
	w := func(rel, body string, mode os.FileMode) {
		p := filepath.Join(root, rel)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(body), mode); err != nil {
			t.Fatal(err)
		}
	}
	w(instData+"/keys/master.key", sentMasterKey+"\n", 0o600)
	w(instData+"/agent.token", sentAgentToken, 0o600)
	w(instData+"/setup-token", sentSetupToken, 0o600)
	w(instData+"/pki/panel.key", "-----BEGIN PRIVATE KEY-----\n"+sentPKI+"\n-----END PRIVATE KEY-----\n", 0o600)
	w(instData+"/caddy/certificates/a/a.key", sentCaddy, 0o600)
	w(instData+"/backups/pre-migrate-v5.db", sentBackup, 0o600)
	w(instData+"/deploy-logs/42.log", sentLog+" "+sentEnvSecret, 0o600)
	w(instData+"/lifecycle.json", sentLifecycle, 0o600)
	w(instData+"/serverdock.db", sentDBBytes, 0o600)
	w(instData+"/serverdock.db-wal", sentDBBytes, 0o600)
	w(instData+"/run/tunnel/credentials.json", sentTunnel, 0o600) // plan 0041
	w(instUnit, unitText("docker"), 0o644)
	w(instDropIns+"/10-secret.conf", "[Service]\nEnvironment=\"TOKEN="+sentDropIn+"\"\nExecStart=/x --key "+sentDropIn+"\n", 0o644)
	w(instServerEnv, "# no secrets here\nOTHER="+sentDropIn+"\nSERVERDOCK_FLAGS=--panel-host p.example.com\n", 0o600)
	journal := strings.Join([]string{
		"2026-12-08T10:00:00+0000 h serverdock[1]: ServerDock is ready",
		"2026-12-08T10:00:01+0000 h serverdock[1]: deploy env DB_URL=postgres://app:" + sentUserinfo + "@db.internal/app",
		"2026-12-08T10:00:02+0000 h serverdock[1]: registry login failed password=" + sentRegPassword,
		"2026-12-08T10:00:03+0000 h serverdock[1]: uploaded key -----BEGIN OPENSSH PRIVATE KEY-----\n" + sentUploadedKey + "\n-----END OPENSSH PRIVATE KEY-----",
		"2026-12-08T10:00:04+0000 h serverdock[1]: api call Authorization: Bearer " + sentAPIToken,
		"2026-12-08T10:00:05+0000 h serverdock[1]: env_set value " + sentEnvSecret,
		"2026-12-08T10:00:06+0000 h serverdock[1]: setup " + sentSetupToken + " agent " + sentAgentToken + " master " + sentMasterKey,
	}, "\n") + "\n"
	return bundleHost{
		Root: root, Run: journalRun{journal},
		StatusJSON: func(context.Context) string { return `{"format":1}` + "\n" },
		Docker:     func(context.Context) string { return "engine: 29.0.0\n" },
		Database:   func(string) (checks.DBState, error) { return checks.DBState{Schema: "v6"}, nil },
		// The fake root's database is not a real one; the real read is tested on a real database below.
		AppSecrets: func(string) ([]string, error) {
			return []string{sentEnvSecret, sentRegPassword, sentUploadedKey}, nil
		},
	}, journal
}

func untar(t *testing.T, b []byte) (map[string]string, []string) {
	t.Helper()
	gz, err := gzip.NewReader(bytes.NewReader(b))
	if err != nil {
		t.Fatal(err)
	}
	tr := tar.NewReader(gz)
	out := map[string]string{}
	var names []string
	for {
		h, err := tr.Next()
		if err == io.EOF {
			sort.Strings(names)
			return out, names
		}
		if err != nil {
			t.Fatal(err)
		}
		body, _ := io.ReadAll(tr)
		out[h.Name] = string(body)
		names = append(names, h.Name)
	}
}

func makeBundle(t *testing.T, h bundleHost) (string, []byte) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "bundle.tgz")
	rep := &checks.Report{Format: 1, Mode: checks.ModeDoctor}
	if err := writeBundleFile(path, h.source(context.Background(), rep)); err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return path, b
}

func TestBundleSentinels(t *testing.T) {
	h, journal := bundleRoot(t)
	all := []string{sentEnvSecret, sentRegPassword, sentUploadedKey, sentSetupToken, sentAgentToken, sentMasterKey, sentAPIToken, sentDropIn, sentUserinfo}
	for _, s := range all[:7] { // the shapes the test puts in the journal are really there
		if !strings.Contains(journal, s) {
			t.Fatalf("test setup: %s is not in the journal", s)
		}
	}
	_, b := makeBundle(t, h)
	files, _ := untar(t, b)
	if _, ok := files["journal.txt"]; !ok {
		t.Fatal("the journal should be in the bundle here")
	}
	var text strings.Builder
	for _, v := range files {
		text.WriteString(v)
	}
	for _, s := range append(all, sentDBBytes, sentLog, sentLifecycle, sentBackup, sentCaddy, sentPKI) {
		if strings.Contains(text.String(), s) {
			t.Errorf("the bundle holds %q", s)
		}
	}
	// And the raw compressed bytes do not hold them either (nothing is stored uncompressed).
	for _, s := range all {
		if bytes.Contains(b, []byte(s)) {
			t.Errorf("the file holds %q", s)
		}
	}
	// What should be there is there.
	if !strings.Contains(files["journal.txt"], "ServerDock is ready") || !strings.Contains(files["server.env.txt"], "SERVERDOCK_FLAGS=--panel-host p.example.com") {
		t.Errorf("useful content is missing:\n%s\n%s", files["journal.txt"], files["server.env.txt"])
	}
}

func TestBundleExcludesSecretPathsDeployLogsLifecycleAndDB(t *testing.T) {
	h, _ := bundleRoot(t)
	_, b := makeBundle(t, h)
	files, names := untar(t, b)
	want := []string{"README.txt", "data-listing.txt", "database.txt", "docker.txt", "doctor.txt", "dropins.txt", "journal.txt", "server.env.txt", "status.json", "unit.txt", "version.json"}
	if strings.Join(names, ",") != strings.Join(want, ",") {
		t.Fatalf("parts: %v", names)
	}
	for n, body := range files {
		for _, s := range []string{sentDBBytes, sentLog, sentLifecycle, sentBackup, sentCaddy, sentPKI, sentMasterKey, sentAgentToken, sentSetupToken, sentTunnel} {
			if strings.Contains(body, s) {
				t.Errorf("%s holds %q", n, s)
			}
		}
	}
	if !strings.Contains(files["README.txt"], "deploy-logs/ (contents)") || !strings.Contains(files["README.txt"], "lifecycle.json") {
		t.Errorf("the README must name what is left out:\n%s", files["README.txt"])
	}
}

func TestBundleListsDataWithoutContents(t *testing.T) {
	h, _ := bundleRoot(t)
	_, b := makeBundle(t, h)
	files, _ := untar(t, b)
	l := files["data-listing.txt"]
	for _, want := range []string{"serverdock.db ", "serverdock.db-wal ", "deploy-logs", "42.log", "lifecycle.json "} {
		if !strings.Contains(l, want) {
			t.Errorf("listing lacks %q:\n%s", want, l)
		}
	}
	for _, d := range []string{"keys", "pki", "caddy", "backups"} {
		if !strings.Contains(l, d+" ") && !strings.Contains(l, " "+d+" ") {
			t.Errorf("listing lacks the entry %s:\n%s", d, l)
		}
		if !strings.Contains(l, "(contents not listed)") {
			t.Errorf("a secret directory must say its contents are not listed")
		}
	}
	for _, hidden := range []string{"master.key", "panel.key", "a.key", "pre-migrate", "credentials.json"} {
		if strings.Contains(l, hidden) {
			t.Errorf("the listing enters a secret directory (%s):\n%s", hidden, l)
		}
	}
	if !strings.Contains(l, "owner ") {
		t.Errorf("owners are listed:\n%s", l)
	}
}

func TestBundleDropInsNamesOnlyOnTheHost(t *testing.T) {
	h, _ := bundleRoot(t)
	_, b := makeBundle(t, h)
	files, _ := untar(t, b)
	d := files["dropins.txt"]
	if !strings.Contains(d, "10-secret.conf") || !strings.Contains(d, "Environment=") || !strings.Contains(d, "ExecStart=") || strings.Contains(d, sentDropIn) {
		t.Fatalf("%s", d)
	}
}

func TestBundleFailsClosedWithoutSecrets(t *testing.T) {
	// The master key is not a plain file (a FIFO): the known secrets cannot be read.
	h, _ := bundleRoot(t)
	p := filepath.Join(h.Root, instData, "keys", "master.key")
	os.Remove(p)
	if err := syscall.Mkfifo(p, 0o600); err != nil {
		t.Skip("no FIFO here:", err)
	}
	_, b := makeBundle(t, h)
	files, _ := untar(t, b)
	if _, ok := files["journal.txt"]; ok {
		t.Fatal("the journal must be left out")
	}
	if !strings.Contains(files["README.txt"], "journal is left out") {
		t.Fatalf("it must say so:\n%s", files["README.txt"])
	}
	for _, s := range []string{sentUserinfo, sentRegPassword, sentEnvSecret, sentAPIToken} {
		if bytes.Contains(b, []byte(s)) || strings.Contains(strings.Join(mapVals(files), ""), s) {
			t.Errorf("holds %q", s)
		}
	}
	// A secret file that is too large counts the same.
	h2, _ := bundleRoot(t)
	os.WriteFile(filepath.Join(h2.Root, instData, "agent.token"), make([]byte, 70<<10), 0o600)
	_, b2 := makeBundle(t, h2)
	f2, _ := untar(t, b2)
	if _, ok := f2["journal.txt"]; ok {
		t.Fatal("an unreadable secret file must leave the journal out")
	}
}

func mapVals(m map[string]string) []string {
	var out []string
	for _, v := range m {
		out = append(out, v)
	}
	return out
}

func TestBundleOpenExclNoFollow0600(t *testing.T) {
	h, _ := bundleRoot(t)
	rep := &checks.Report{Format: 1, Mode: checks.ModeDoctor}
	src := h.source(context.Background(), rep)
	dir := t.TempDir()
	path := filepath.Join(dir, "b.tgz")
	if err := writeBundleFile(path, src); err != nil {
		t.Fatal(err)
	}
	if st, _ := os.Stat(path); st.Mode().Perm() != 0o600 {
		t.Fatalf("mode %v", st.Mode())
	}
	// An existing file is not overwritten.
	os.WriteFile(filepath.Join(dir, "keep"), []byte("old"), 0o600)
	if err := writeBundleFile(filepath.Join(dir, "keep"), src); !errors.Is(err, os.ErrExist) {
		t.Fatalf("%v", err)
	}
	if b, _ := os.ReadFile(filepath.Join(dir, "keep")); string(b) != "old" {
		t.Fatal("the existing file was changed")
	}
	// A link is not followed.
	target := filepath.Join(dir, "elsewhere")
	os.Symlink(target, filepath.Join(dir, "link"))
	if err := writeBundleFile(filepath.Join(dir, "link"), src); err == nil {
		t.Fatal("a link was followed")
	}
	if _, err := os.Lstat(target); err == nil {
		t.Fatal("the link's target was created")
	}
	// A path in a missing directory leaves nothing.
	if err := writeBundleFile(filepath.Join(dir, "missing", "b.tgz"), src); err == nil {
		t.Fatal("expected an error")
	}
}

func TestAppSecretValuesFromARealDatabase(t *testing.T) {
	a := seedAdmin(t)
	seedAppSecrets(t, a.data)
	vals, err := appSecretValues(a.data)
	if err != nil {
		t.Fatal(err)
	}
	got := strings.Join(vals, "\n")
	if !strings.Contains(got, "secret-sentinel-value") || !strings.Contains(got, appRegPass) || !slices.Contains(vals, "pass = file-sentinel-value") {
		t.Fatalf("secret values missing: %q", got)
	}
	if strings.Contains(got, "plain-sentinel-value") {
		t.Fatal("a plain variable or file is not a secret")
	}
	// The journal of that install is checked against them, end to end.
	journal := "x password ok " + "secret-sentinel-value" + " and " + appRegPass + ", read pass = file-sentinel-value\n"
	h := bundleHost{Run: journalRun{journal}, DataDir: a.data, Root: t.TempDir()}
	_, b := makeBundle(t, h)
	files, _ := untar(t, b)
	if _, ok := files["journal.txt"]; !ok || strings.Contains(files["journal.txt"], "secret-sentinel-value") || strings.Contains(files["journal.txt"], appRegPass) || strings.Contains(files["journal.txt"], "file-sentinel-value") {
		t.Fatalf("journal: %q", files["journal.txt"])
	}
	// Without the master key the sealed values cannot be checked for: the journal is left out.
	if err := os.Remove(secretbox.KeyPath(a.data)); err != nil {
		t.Fatal(err)
	}
	_, b = makeBundle(t, h)
	files, _ = untar(t, b)
	if _, ok := files["journal.txt"]; ok || bytes.Contains(b, []byte("secret-sentinel-value")) {
		t.Fatal("the journal must be left out when sealed values cannot be opened")
	}
	if !strings.Contains(files["README.txt"], "journal is left out") {
		t.Fatalf("%s", files["README.txt"])
	}
}

// A damaged old certificate row that the start-up move flagged cert_key_lost does not stop the
// bundle from checking its journal; the same row unflagged still fails closed.
func TestAppSecretValuesSkipsAFlaggedDamagedCertificateRow(t *testing.T) {
	a := seedAdmin(t)
	seedAppSecrets(t, a.data)
	ctx := context.Background()
	st, err := store.Open(ctx, a.data)
	if err != nil {
		t.Fatal(err)
	}
	ds := domainstore.New(st, nil)
	if _, err := ds.Add(ctx, domainstore.AddIn{Raw: "lost.example.com", ServiceID: 1, Source: domainstore.SourceUpload}); err != nil {
		t.Fatal(err)
	}
	if _, err := st.W.ExecContext(ctx, `INSERT INTO domain_certificates(domain_id, chain_pem, key_ciphertext, sha256, issuer, sans_json, not_before, not_after, cloudflare_origin, actor_kind, actor_id, uploaded_at)
		VALUES ((SELECT id FROM domains WHERE name = 'lost.example.com'), 'x', x'00112233445566778899aabbccddeeff00112233445566778899aabbccddeeff', 'h', 'i', '[]', 'a', 'b', 0, 'user', '1', 't')`); err != nil {
		t.Fatal(err)
	}
	st.Close()
	if _, err := appSecretValues(a.data); err == nil {
		t.Fatal("an unflagged damaged row must fail closed")
	}
	st, err = store.Open(ctx, a.data)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.W.ExecContext(ctx, `UPDATE domains SET cert_key_lost = 1 WHERE name = 'lost.example.com'`); err != nil {
		t.Fatal(err)
	}
	st.Close()
	vals, err := appSecretValues(a.data)
	if err != nil || !strings.Contains(strings.Join(vals, "\n"), "secret-sentinel-value") {
		t.Fatalf("%v", err)
	}
}
