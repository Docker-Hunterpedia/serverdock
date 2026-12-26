package agentops

import (
	"strings"
	"testing"

	"github.com/Docker-Hunterpedia/serverdock/internal/agent/dockerapi"
)

func TestAdoptHidesKnownSecretForms(t *testing.T) {
	var m masker
	for _, argv := range [][]string{
		{"x", "ghp_0123456789abcdefghijABCDEFGHIJ012345"}, {"x", "sk_live_0123456789abcdefghij"}, {"x", "--pwd=S3cretPass9"},
		{"x", "--db-cred", "S3cretPass9"}, {"x", "-----BEGIN PRIVATE KEY-----\nS3cretPass9"},
		{"x", "eyJhbGciOiJIUzI1NiJ9.eyJzdWIiOiIxIn0.S3cretPass9"},
	} {
		out, hidden := m.argv(argv)
		if joined := strings.Join(out, " "); len(hidden) == 0 || strings.Contains(joined, "S3cretPass9") || strings.Contains(joined, "0123456789abcdefghij") {
			t.Errorf("%q: %q", argv, out)
		}
	}
}

// The socket is also inside every folder above it (security L1).
func TestAdoptWarnsAboutFoldersAboveTheSocket(t *testing.T) {
	for _, s := range []string{"/var/run/docker.sock", "/run/", "/", "/var", "/run/docker.sock"} {
		p := dockerapi.AdoptPeer{ID: "x", Names: []string{"/peer"}, Mounts: []dockerapi.AdoptMount{{Type: "bind", Source: s, RW: true}}}
		if len(socketBy([]dockerapi.AdoptPeer{p}, nil)) != 1 {
			t.Errorf("%s: no warning", s)
		}
	}
}

func TestAdoptHidesPasswordsWithoutAName(t *testing.T) {
	var m masker
	for _, argv := range [][]string{
		{"mysqldump", "-pS3cretPass9", "db"}, {"/usr/bin/mariadb", "-uroot", "-pS3cretPass9"}, {"sh", "-c", "exec mysql -u root -pS3cretPass9 db"},
		{"curl", "-u", "admin:S3cretPass9", "http://x"}, {"curl", "--user=admin:S3cretPass9"}, {"sh", "-c", "curl -u admin:S3cretPass9 http://x"},
		{"x", `{"password":"S3cretPass9"}`}, {"x", `--config={"db":{"apiKey": "S3cretPass9"}}`},
	} {
		out, hidden := m.argv(argv)
		if len(hidden) == 0 || strings.Contains(strings.Join(out, " "), "S3cretPass9") {
			t.Errorf("%q: %q", argv, out)
		}
		spans := AdoptSpans(nil, argv)
		n := 0
		for _, s := range spans {
			n += len(s)
		}
		if n != len(hidden) {
			t.Errorf("%q: %d places for %d parts", argv, n, len(hidden))
		}
	}
	for _, argv := range [][]string{
		{"redis-cli", "-p", "6379"}, {"server", "-port8080"}, {"mysqld", "-pidfile=x"}, {"docker", "run", "-u", "1000:1000"}, {"sh", "-c", "chown -u app:1000 x"},
		{"x", "--user", "app"}, {"mysql", "-p$PASSWORD"},
	} {
		if out, hidden := m.argv(argv); len(hidden) != 0 {
			t.Errorf("%q hidden: %q", argv, out)
		}
	}
}
