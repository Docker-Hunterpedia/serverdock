package changes

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/Docker-Hunterpedia/serverdock/internal/bundle"
)

// The redactor's patterns also decide what a change request may carry, so ordinary inputs
// that look a little like secrets must pass and the secret shapes must not.
func TestPlainInputWithRedactorPatterns(t *testing.T) {
	s := &Service{rd: bundle.NewRedactor(nil)}
	input := func(v string) json.RawMessage {
		b, err := json.Marshal(map[string]any{"env": []string{v}})
		if err != nil {
			t.Fatal(err)
		}
		return b
	}
	for _, v := range []string{
		"bypass=1", "BYPASS_CACHE=true", "PWD=/app", "npm test -- --grep 'PASS: login'", "cookie: true",
		"ghcr.io/example/high-pass:latest", "node:22@sha256:" + strings.Repeat("0a1b2c3d", 8),
		"3f2b8c1e-9d4a-4e7b-a1c2-0f9e8d7c6b5a", strings.Repeat("0a1b2c3d", 5), "compass=north",
	} {
		if err := s.plainInput(input(v)); err != nil {
			t.Errorf("%q: refused: %v", v, err)
		}
	}
	for _, v := range []string{
		"DB_PASS=Zz9fakevalue", "MYSQL_PWD=Zz9fakevalue", "Cookie: sid=Zz9fakevalue",
		"AKIA" + strings.Repeat("Z7", 8), "ghp_" + strings.Repeat("Fake0", 8), "sk_" + "live_" + strings.Repeat("Fake0", 5),
	} {
		if err := s.plainInput(input(v)); err == nil {
			t.Errorf("%q: accepted", v)
		}
	}
}
