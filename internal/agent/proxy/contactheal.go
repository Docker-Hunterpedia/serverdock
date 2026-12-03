package proxy

import (
	"os"
	"path/filepath"
)

// healEmptyDefaultAccounts removes an EMPTY acme/<ca>/users/default folder of the Caddy
// storage (plan 0006 step 11, finding F1). A first registration that did not finish leaves
// that folder with nothing in it; certmagic then reads the folder's name as the contact
// and registers "mailto:default", which the CA refuses, on every start. os.Remove (never
// RemoveAll) only succeeds on an empty directory, so it can never delete an account key
// or a registration. It runs at start, only when no contact e-mail is set, and starts no
// goroutine. It returns how many folders it removed.
func healEmptyDefaultAccounts(dataDir string) int {
	if dataDir == "" {
		return 0
	}
	dirs, err := filepath.Glob(filepath.Join(dataDir, "caddy", "acme", "*", "users", "default"))
	if err != nil {
		return 0
	}
	n := 0
	for _, d := range dirs {
		if fi, err := os.Lstat(d); err != nil || !fi.IsDir() {
			continue
		}
		if os.Remove(d) == nil {
			n++
		}
	}
	return n
}
