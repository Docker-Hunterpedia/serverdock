package bundle

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
)

func unpack(t *testing.T, b []byte) map[string]string {
	t.Helper()
	gz, err := gzip.NewReader(bytes.NewReader(b))
	if err != nil {
		t.Fatal(err)
	}
	tr := tar.NewReader(gz)
	out := map[string]string{}
	for {
		h, err := tr.Next()
		if err == io.EOF {
			return out
		}
		if err != nil {
			t.Fatal(err)
		}
		body, _ := io.ReadAll(tr)
		out[h.Name] = string(body)
	}
}

func TestBundlePatternRedaction(t *testing.T) {
	r := NewRedactor(nil)
	cases := []struct{ in, secret string }{
		{"pulling https://deploy:S3cretPw@registry.example.com/img", "S3cretPw"},
		{"pulling https://ghp_TOKENONLY12345@github.com/x/y", "ghp_TOKENONLY12345"},
		{"Authorization: Basic dXNlcjpwYXNzd29yZA==", "dXNlcjpwYXNzd29yZA"},
		{`"authorization": "Bearer abcdef0123456789"`, "abcdef0123456789"},
		{"curl -H 'X: y' got Bearer eyJhbGciOiJIUzI1NiJ9.payload.sig", "eyJhbGciOiJIUzI1NiJ9"},
		{"-----BEGIN PRIVATE KEY-----\nMIIEvQIBADANBgkqhkiG9w0BAQEFAASC\nline2\n-----END PRIVATE KEY-----", "MIIEvQIBADANBgkqhkiG9w0BAQEFAASC"},
		{"-----BEGIN OPENSSH PRIVATE KEY-----\nb3BlbnNzaC1rZXktdjEAAAAA\n(cut by the journal limit)", "b3BlbnNzaC1rZXktdjEAAAAA"},
		{"created token sd_AbCdEf0123456789xyz for ci", "sd_AbCdEf0123456789xyz"},
		{"setup sd_setup_ZZZZ1234abcd", "sd_setup_ZZZZ1234abcd"},
		{"login failed token=tok-12345-abc", "tok-12345-abc"},
		{"docker login password=hunter2hunter2 ok", "hunter2hunter2"},
		{`{"secret": "shhh-its-secret"}`, "shhh-its-secret"},
		{"AGENT_TOKEN=abc123def456 and DB_PASSWORD='pw-with-dash'", "abc123def456"},
		{"AGENT_TOKEN=abc123def456 and DB_PASSWORD='pw-with-dash'", "pw-with-dash"},
	}
	for _, c := range cases {
		got := r.Text(c.in)
		if strings.Contains(got, c.secret) {
			t.Errorf("%q still holds %q: %q", c.in, c.secret, got)
		}
		if !strings.Contains(got, "[redacted") {
			t.Errorf("%q: no placeholder in %q", c.in, got)
		}
	}
	// Ordinary text is left alone.
	plain := "ServerDock is running. The setup token is in a file. host registry.example.com port 443"
	if got := r.Text(plain); got != plain {
		t.Errorf("over-redacted: %q", got)
	}
}

func TestBundleExactSecretsAndShortOnesIgnored(t *testing.T) {
	r := NewRedactor([]string{"correct-horse-battery", "abc"})
	got := r.Text("a correct-horse-battery b abc c")
	if strings.Contains(got, "correct-horse-battery") || !strings.Contains(got, "abc") {
		t.Fatalf("%q", got)
	}
}

func TestBundleDropInsNamesOnly(t *testing.T) {
	out := DropInNames([]DropIn{
		{Name: "10-env.conf", Body: "[Service]\nEnvironment=\"API_KEY=SENTINELDROPIN\"\nEnvironmentFile=/root/secrets\nExecStart=\nExecStart=/bin/x --token SENTINELDROPIN\nRestartSec=9\n# comment SENTINELDROPIN\nnot a directive SENTINELDROPIN\n"},
		{Name: "05-a.conf", Body: "[Unit]\nDescription=SENTINELDROPIN\n"},
	})
	if strings.Contains(out, "SENTINELDROPIN") || strings.Contains(out, "/root/secrets") || strings.Contains(out, "/bin/x") {
		t.Fatalf("a value leaked:\n%s", out)
	}
	for _, want := range []string{"10-env.conf", "05-a.conf", "[Service]", "Environment=", "EnvironmentFile=", "ExecStart=", "RestartSec=", "Description="} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %q:\n%s", want, out)
		}
	}
	if strings.Index(out, "05-a.conf") > strings.Index(out, "10-env.conf") {
		t.Error("not sorted by name")
	}
	if got := DropInNames(nil); !strings.Contains(got, "No drop-ins") {
		t.Error(got)
	}
}

func TestServerEnvKeepsOnlyTheFlagsLine(t *testing.T) {
	got := ServerEnvLine("# c\nOTHER=secretvalue\nSERVERDOCK_FLAGS=--panel-host a.example.com\r\nMORE=x\n")
	if got != "SERVERDOCK_FLAGS=--panel-host a.example.com\n" {
		t.Fatalf("%q", got)
	}
	if !strings.Contains(ServerEnvLine("A=b"), "No SERVERDOCK_FLAGS") {
		t.Fatal("missing line")
	}
}

func TestBuildLeavesJournalOutWithoutKnownSecrets(t *testing.T) {
	called := false
	var buf bytes.Buffer
	err := Build(&buf, Source{Time: time.Now(), SecretsErr: errors.New("permission denied"),
		Journal: func() (string, error) { called = true; return "SENTINELJ", nil }})
	if err != nil || called {
		t.Fatalf("%v called=%v", err, called)
	}
	files := unpack(t, buf.Bytes())
	if _, ok := files["journal.txt"]; ok {
		t.Fatal("journal present")
	}
	if !strings.Contains(files["README.txt"], "journal is left out") {
		t.Fatalf("the bundle must say so:\n%s", files["README.txt"])
	}
}

func TestBuildRemovesKnownSecretsFromEveryPart(t *testing.T) {
	const sec = "0123456789abXYZ"
	var buf bytes.Buffer
	src := Source{KnownSecrets: []string{sec}, VersionJSON: sec, StatusJSON: sec, DoctorText: sec, Unit: sec,
		DropIns: []DropIn{{Name: "a.conf", Body: "K=" + sec}}, ServerEnv: "SERVERDOCK_FLAGS=" + sec, Docker: sec,
		DataListing: sec, DatabaseFacts: sec, Journal: func() (string, error) { return sec, nil }}
	if err := Build(&buf, src); err != nil {
		t.Fatal(err)
	}
	files := unpack(t, buf.Bytes())
	if len(files) < 10 {
		t.Fatalf("%d parts", len(files))
	}
	for name, body := range files {
		if strings.Contains(body, sec) {
			t.Errorf("%s holds the secret", name)
		}
	}
}

func TestCleanJournalKeepsLastLinesAndCutsLongOnes(t *testing.T) {
	var b strings.Builder
	for i := 0; i < 2500; i++ {
		b.WriteString("line\n")
	}
	b.WriteString(strings.Repeat("z", 5000) + "\x1b[31m\n")
	got := CleanJournal(b.String())
	if n := strings.Count(got, "\n"); n != MaxJournalLines {
		t.Fatalf("%d lines", n)
	}
	if strings.Contains(got, "\x1b") || !strings.Contains(got, "[cut]") {
		t.Fatal("not cleaned")
	}
}

func TestCreateIsNewNoFollow0600(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "b.tgz")
	f, err := Create(p)
	if err != nil {
		t.Fatal(err)
	}
	f.Close()
	if st, _ := os.Stat(p); st.Mode().Perm() != 0o600 {
		t.Fatalf("mode %v", st.Mode())
	}
	if _, err := Create(p); !errors.Is(err, os.ErrExist) {
		t.Fatalf("an existing file must be refused: %v", err)
	}
	target := filepath.Join(dir, "target")
	link := filepath.Join(dir, "link")
	os.Symlink(target, link)
	if _, err := Create(link); err == nil {
		t.Fatal("a link must be refused")
	}
	if _, err := os.Lstat(target); err == nil {
		t.Fatal("the link's target was created")
	}
	_ = syscall.O_NOFOLLOW
}

func buildFiles(t *testing.T, s Source) map[string]string {
	t.Helper()
	var buf bytes.Buffer
	if err := Build(&buf, s); err != nil {
		t.Fatal(err)
	}
	return unpack(t, buf.Bytes())
}

func TestBundleReadmeStatesWhatIsAndIsNotCovered(t *testing.T) {
	files := buildFiles(t, Source{Time: time.Now()})
	r := files["README.txt"]
	for _, want := range []string{
		"decrypted", "in memory only", "never written to the bundle",
		"shorter than 8 bytes", "not marked secret", "TOTP seeds", "JSON-escaped",
	} {
		if !strings.Contains(r, want) {
			t.Errorf("the README does not say %q:\n%s", want, r)
		}
	}
	if strings.Contains(r, "are not decrypted by doctor") {
		t.Error("the README still says the old, false thing")
	}
}

func TestBundleRedactsKnownSecretBeforeTheLineCut(t *testing.T) {
	const secret = "STRADDLE-secret-value-0123456789abcdef"
	// The secret starts 8 bytes before the 2048-byte cut, so the cut would keep a piece of it.
	line := "2026-12-08T10:00:00 h serverdock[1]: " + strings.Repeat("a", maxLineBytes-8-len("2026-12-08T10:00:00 h serverdock[1]: ")) + secret + strings.Repeat("b", 100)
	if i := strings.Index(line, secret); i != maxLineBytes-8 {
		t.Fatalf("the test line is not built right: %d", i)
	}
	files := buildFiles(t, Source{
		Time:         time.Now(),
		KnownSecrets: []string{secret},
		Journal:      func() (string, error) { return line + "\nnext line\n", nil },
	})
	j, ok := files["journal.txt"]
	if !ok {
		t.Fatal("no journal")
	}
	for i := 0; i+minSecret <= len(secret); i++ {
		if piece := secret[i : i+minSecret]; strings.Contains(j, piece) {
			t.Fatalf("a piece of the secret (%q) is in the journal", piece)
		}
	}
	// The placeholder stands where the secret was (the cut may then shorten the placeholder).
	if !strings.Contains(j, "[redacte") {
		t.Fatalf("expected a placeholder:\n%s", j[len(j)-300:])
	}
}

func TestBundleLeavesJournalOutAboveTheKnownSecretCap(t *testing.T) {
	var secrets []string
	for i := 0; i < MaxKnownSecrets+1; i++ {
		secrets = append(secrets, "known-secret-number-"+strings.Repeat("x", 3)+"-"+itoa(i))
	}
	called := false
	files := buildFiles(t, Source{
		Time: time.Now(), KnownSecrets: secrets,
		Journal: func() (string, error) { called = true; return "line\n", nil },
	})
	if _, ok := files["journal.txt"]; ok || called {
		t.Fatal("the journal must be left out above the cap")
	}
	if r := files["README.txt"]; !strings.Contains(r, "journal is left out") || !strings.Contains(r, "more than 5000 known secrets") {
		t.Fatalf("it must say why:\n%s", r)
	}
	// Above the cap the other parts are still cleaned of every known secret, the last ones included.
	last := secrets[MaxKnownSecrets]
	files = buildFiles(t, Source{
		Time: time.Now(), KnownSecrets: secrets, StatusJSON: `{"note":"` + last + `"}`,
	})
	if strings.Contains(files["status.json"], last) {
		t.Fatal("a known secret past the cap must still be removed from the other parts")
	}
	// At the cap it is still checked.
	files = buildFiles(t, Source{
		Time: time.Now(), KnownSecrets: secrets[:MaxKnownSecrets],
		Journal: func() (string, error) { return "line\n", nil },
	})
	if _, ok := files["journal.txt"]; !ok {
		t.Fatal("at the cap the journal is included")
	}
}

func itoa(i int) string {
	if i == 0 {
		return "0"
	}
	var b []byte
	for ; i > 0; i /= 10 {
		b = append([]byte{byte('0' + i%10)}, b...)
	}
	return string(b)
}

func TestBundleUnitVerbatimOnlyWhenStock(t *testing.T) {
	const unit = "[Unit]\nDescription=x\n[Service]\nEnvironment=SMTP_PASS=SENTINEL-unit-secret\nExecStart=/bin/x\n"
	files := buildFiles(t, Source{Time: time.Now(), Unit: unit})
	u := files["unit.txt"]
	if strings.Contains(u, "SENTINEL-unit-secret") || !strings.Contains(u, "Environment=") || !strings.Contains(u, "ExecStart=") {
		t.Fatalf("a unit that is not ours is reduced to names:\n%s", u)
	}
	files = buildFiles(t, Source{Time: time.Now(), Unit: "[Unit]\nDescription=stock\n", UnitStock: true})
	if !strings.Contains(files["unit.txt"], "Description=stock") {
		t.Fatalf("a stock unit is included as it is:\n%s", files["unit.txt"])
	}
}
