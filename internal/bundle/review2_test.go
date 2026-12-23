package bundle

import (
	"strings"
	"testing"
)

// Every input of the second security review of plan 0047 step D1. F stands for the fake
// secret.
func TestSecondReviewInputs(t *testing.T) {
	const f = "Zz9Qfakevalue"
	r := NewRedactor(nil)
	for _, c := range []string{
		"X-Auth-Token: Bearer F", "api_key: Basic F", `{"name":"API_TOKEN","value":"Bearer F"}`,
		// Flags, also as a JSON list.
		"docker login --password F", "gh --token F x", "--api-key F", "--client-secret F", `--password "two F"`,
		`["--token","F"]`, `["login", "--password", "F"]`, `[\"--token\",\"F\"]`,
		"curl -u admin:F https://x", "curl --user admin:F", "curl --user=admin:F", `["curl","-u","admin:F"]`, "curl -s -u 'admin:F'", "curl -uadmin:F https://x",
		"HTTP basic password: F", `basic password="F"`, "invalid Bearer F: expired", `{"key":"Basic F=="}`,
		"DBPASS=F", "SSHPASS=F", "PGPASS=F", "export MYDBPASS=F", "DBPASS: F", `"sshpass": "F"`,
		"SECRET_KEY_PROD=F", "SECRET_KEY_DEV: F", "SECRET_KEY_BASE_PROD=F",
		"GET /reset?token%3DF", "password%3DF&x=1", "%26pass%3DF", "DB_PASS%3dF",
		"smtp://me@corp.example:F@mail.example:587",
		"client-key-data: F", "_auth=F", "//registry.npmjs.org/:_auth=F",
		"PASS: DB_PASS=F", "PASS: token=F",
	} {
		in := strings.ReplaceAll(c, "F", f)
		got := r.Text(in)
		if strings.Contains(got, f) {
			t.Errorf("leaks: %q -> %q", in, got)
		}
		if again := r.Text(got); again != got {
			t.Errorf("not stable: %q -> %q", got, again)
		}
	}
	for _, in := range []string{
		"COMPASS=north", "COMPASS: north", "bash: sshpass: command not found", "sshpass -V",
		"docker run -u 1000:1000 app", "--user 1000:1000", "docker run -u node:node app", "chown -u app:app /data", "rsync -u host:/srv .", "date -u +%H:%M:%S", "sort -u a.txt", "git push -u origin main:main",
		"my-user: admin", "curl -u https://x.example.com", "tokens=512", "max_tokens: 4096",
		"docker login --password-stdin", "docker build --secret id=npmrc,src=.npmrc .", "--no-pass --quiet", `"--secret", "id=GIT_AUTH_HEADER.github.com,env=X"`, `["--password", "--quiet"]`, "--token-file /run/t",
		"require_auth=true", "basic_auth: enabled", "SECRET_KEY_FILE=/run/secrets/key", "https://registry.example.com:443/@types/node",
	} {
		if got := r.Text(in); got != in {
			t.Errorf("over-redacted: %q -> %q", in, got)
		}
	}
}
