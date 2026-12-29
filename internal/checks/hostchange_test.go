package checks

import (
	"os"
	"path/filepath"
	"testing"
)

// A change waits when its file is there for this boot, or cannot be read; SSH's and the
// firewall's are both looked at (plan 0060 D2).
func TestHostChangeArmed(t *testing.T) {
	boot := "11111111-2222-3333-4444-555555555555"
	for _, path := range []string{HostSSHChange, HostFirewallChange} {
		for text, want := range map[string]bool{
			`{"boot_id":"` + boot + `"}`: true,
			`{"boot_id":"another"}`:      false,
			`not json`:                   true,
			`{}`:                         true,
		} {
			root := t.TempDir()
			for p, b := range map[string]string{path: text, "/proc/sys/kernel/random/boot_id": boot + "\n"} {
				full := filepath.Join(root, p)
				if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(full, []byte(b), 0o640); err != nil {
					t.Fatal(err)
				}
			}
			if got := HostChangeArmed(OSFS{Root: root}); got != want {
				t.Errorf("%s %s: %v", path, text, got)
			}
		}
	}
}
