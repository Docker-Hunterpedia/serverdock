package localops

import (
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/Docker-Hunterpedia/serverdock/internal/agent/dockerapi"
)

// A script longer than one environment entry holds is split between characters, and joins
// to what it was.
func TestSplitScript(t *testing.T) {
	for _, script := range []string{"", "SELECT 1", strings.Repeat("é€x", 2500), strings.Repeat("a", sqlPart*sqlParts)} {
		env, ok := splitScript([]string{"A=1", "SD_SQL=" + script})
		if !ok || env[0] != "A=1" {
			t.Fatalf("%d bytes: %v", len(script), ok)
		}
		var joined strings.Builder
		for _, e := range env[1:] {
			name, value, _ := strings.Cut(e, "=")
			if !strings.HasPrefix(name, "SD_SQL") || len(e) > dockerapi.MaxExecArg || !utf8.ValidString(value) {
				t.Errorf("%d bytes: part %s of %d", len(script), name, len(e))
			}
			joined.WriteString(value)
		}
		if joined.String() != script {
			t.Errorf("%d bytes do not join", len(script))
		}
	}
	if _, ok := splitScript([]string{"SD_SQL=" + strings.Repeat("a", sqlPart*sqlParts+1)}); ok {
		t.Error("too long is not refused")
	}
}
