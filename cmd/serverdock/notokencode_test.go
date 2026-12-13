package main

import (
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestNoTokenCodeLeft: the shared agent token path is gone from the code (plan 0031 D13). The
// names below must not come back in non-test code. SD_AGENT_TOKEN and agent.token may appear
// only where the leftovers are reported or kept secret: the start-up warning, doctor and the
// secret lists.
func TestNoTokenCodeLeft(t *testing.T) {
	banned := []string{
		"ValidateToken(", "LoadOrCreateToken", "tokenNameFree", "resolveAgentToken", "readAgentTokenFile",
	}
	legacyOK := map[string]bool{
		"cmd/serverdock/tokenfile.go":    true, // the start-up warning
		"cmd/serverdock/server.go":       true, // reads SD_AGENT_TOKEN for that warning only
		"internal/checks/doctor.go":      true, // doctor lists the leftovers
		"internal/datadir/datadir.go":    true, // the secret list
		"internal/bundle/bundle.go":      true, // the support bundle's excluded names
		"cmd/serverdock/doctorbundle.go": true,
		"cmd/serverdock/installstart.go": true, // the install summary names the files of a copy
		"cmd/serverdock/uninstall.go":    true,
	}
	root := "../.."
	for _, dir := range []string{"cmd", "internal"} {
		_ = filepath.WalkDir(filepath.Join(root, dir), func(p string, d fs.DirEntry, err error) error {
			if err != nil || d.IsDir() || !strings.HasSuffix(p, ".go") || strings.HasSuffix(p, "_test.go") {
				return nil
			}
			b, rerr := os.ReadFile(p)
			if rerr != nil {
				t.Error(rerr)
				return nil
			}
			rel, _ := filepath.Rel(root, p)
			rel = filepath.ToSlash(rel)
			s := string(b)
			for _, w := range banned {
				if strings.Contains(s, w) {
					t.Errorf("%s still holds %q", rel, w)
				}
			}
			for _, w := range []string{"SD_AGENT_TOKEN", "agent-token-file", "agent.token"} {
				if strings.Contains(s, w) && !legacyOK[rel] {
					t.Errorf("%s mentions %q", rel, w)
				}
			}
			return nil
		})
	}
}
