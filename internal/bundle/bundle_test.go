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
