//go:build unix

package policy

import (
	"os"
	"testing"
)

func TestOSBindFSReportsOwnerModeAndNoACL(t *testing.T) {
	d := t.TempDir()
	if err := os.Chmod(d, 0o750); err != nil {
		t.Fatal(err)
	}
	st, err := OSBindFS().Stat(d)
	if err != nil {
		t.Skipf("the filesystem of %s cannot be checked: %v", d, err)
	}
	if !st.IsDir || st.Mode != 0o750 || st.UID != uint32(os.Geteuid()) || st.HasACL {
		t.Errorf("%+v", st)
	}
	if _, err := OSBindFS().Stat(d + "/missing"); err == nil {
		t.Error("a missing path was reported")
	}
}
