package shield

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Docker-Hunterpedia/serverdock/internal/checks"
	"github.com/Docker-Hunterpedia/serverdock/internal/hostfw"
)

// rootFS says that root owns every file: the tests do not always run as root.
type rootFS struct{ checks.OSFS }

func (f rootFS) Lstat(name string) (checks.FileInfo, error) {
	st, err := f.OSFS.Lstat(name)
	st.UID = 0
	return st, err
}

// "On" is said only from what root last read, never from what was saved (security review 6).
func TestFirewallCheckSaysWhatWasRead(t *testing.T) {
	root := t.TempDir()
	dir := filepath.Join(root, hostfw.Dir)
	if err := os.MkdirAll(dir, 0o750); err != nil {
		t.Fatal(err)
	}
	p := filepath.Join(root, hostfw.Dir, hostfw.SettingsFile)
	if err := os.WriteFile(p, []byte(`{"format":1,"on":true,"ssh":"everybody"}`), 0o640); err != nil {
		t.Fatal(err)
	}
	for _, x := range []string{dir, p} {
		mode := os.FileMode(0o750)
		if x == p {
			mode = 0o640
		}
		if err := os.Chmod(x, mode); err != nil {
			t.Fatal(err)
		}
	}
	for read, want := range map[string][2]string{
		"":                        {"unknown", "open the Firewall tab"},
		hostfw.StateWaiting:       {"unknown", "open the Firewall tab"},
		hostfw.StateOn:            {"ok", "is on"},
		hostfw.StateRemoved:       {"warning", "not loaded"},
		hostfw.StateNotLoaded:     {"warning", "not loaded"},
		hostfw.StateRestoreFailed: {"warning", "not loaded"},
	} {
		h := NewHostChecks(HostChecksDeps{FS: rootFS{checks.OSFS{Root: root}}, FirewallState: func() string { return read }})
		c := h.firewall(HostCheck{State: "ok", Detail: "doctor says fine"})
		if c.State != want[0] || !strings.Contains(c.Detail, want[1]) {
			t.Errorf("%q: %+v", read, c)
		}
	}
}
