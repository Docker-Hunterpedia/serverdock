package statebackup

import (
	"path/filepath"
	"testing"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/front"
)

// Plan 0056 D2: DATA/front is a fact about the machine. A restore, of a state from before or
// after a finish, leaves the one that is there, so the listeners do not change.
func TestARestoreLeavesTheFrontFile(t *testing.T) {
	for _, c := range []struct{ atBackup, now front.Mode }{{front.Guest, front.Front}, {front.Front, front.Guest}} {
		dir, st := liveData(t)
		if err := front.Write(dir, c.atBackup); err != nil {
			t.Fatal(err)
		}
		made, err := create(t, dir, st, testKey(t), time.Now(), nil)
		if err != nil {
			t.Fatal(err)
		}
		_ = st.Close()
		if err := front.Write(dir, c.now); err != nil {
			t.Fatal(err)
		}
		restoreInto(t, dir, filepath.Join(dir, StateDir, made.Name), time.Now())
		if got, err := front.Read(dir); got != c.now || err != nil {
			t.Errorf("after restoring a state from %q onto %q: %q %v", c.atBackup, c.now, got, err)
		}
	}
}
