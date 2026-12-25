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
