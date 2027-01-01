package targets

import (
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

// The SSH keys ServerDock makes are for backup targets only (plan 0042, security notes):
// outside this package no code opens an SFTP session, and only the shown host key and
// fingerprint are read with x/crypto/ssh. The server's own SSH keys (plan 0049 D8) are public
// keys that are parsed and fingerprinted there too.
func TestOnlyThisPackageSpeaksSSH(t *testing.T) {
	allowed := map[string]bool{"internal/backup/target.go": true, "internal/hostssh/hostssh.go": true}
	root := "../../.."
	err := filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(root, p)
		rel = filepath.ToSlash(rel)
		if d.IsDir() {
			if rel != "." && strings.HasPrefix(d.Name(), ".") || d.Name() == "node_modules" || rel == "internal/backup/targets" {
				return fs.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(rel, ".go") || strings.HasSuffix(rel, "_test.go") {
			return nil
		}
		f, err := parser.ParseFile(token.NewFileSet(), p, nil, parser.ImportsOnly)
		if err != nil {
			return err
		}
		for _, i := range f.Imports {
			path, _ := strconv.Unquote(i.Path.Value)
			if path == "github.com/pkg/sftp" || path == "golang.org/x/crypto/ssh" && !allowed[rel] {
				t.Errorf("%s imports %s", rel, path)
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	// They read public keys: they never sign in.
	for file := range allowed {
		src, err := os.ReadFile(filepath.Join(root, file))
		if err != nil {
			t.Fatal(err)
		}
		for _, bad := range []string{"ssh.NewClient", "ssh.NewClientConn", "ssh.NewServerConn", "ssh.Dial", "ssh.ParsePrivateKey", "ssh.ParseRawPrivateKey", "ssh.Password"} {
			if strings.Contains(string(src), bad) {
				t.Errorf("%s uses %s", file, bad)
			}
		}
	}
}
