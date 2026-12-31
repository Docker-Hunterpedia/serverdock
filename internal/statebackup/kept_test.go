package statebackup

import (
	"context"
	"os"
	"path/filepath"
	"testing"
)

// Restore, then go back: the earlier state is live again, its kept folder stays, and what was
// replaced by going back is kept too.
func TestGoingBack(t *testing.T) {
	data, cfg := archived(t)
	mark := filepath.Join(data, "keys", "original")
	if err := os.WriteFile(mark, []byte("only here"), 0o600); err != nil {
		t.Fatal(err)
	}
	first, err := Restore(context.Background(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(mark); err == nil {
		t.Fatal("the restore did not replace the keys")
	}
	list, err := ListKept(data)
	if err != nil || len(list) != 1 || filepath.Base(first.Kept) != list[0].Name {
		t.Fatalf("kept: %v %v", list, err)
	}
	second, err := Back(context.Background(), cfg, list[0].Name)
	if err != nil {
		t.Fatal(err)
	}
	if b, err := os.ReadFile(mark); err != nil || string(b) != "only here" {
		t.Errorf("going back did not bring the earlier keys: %v", err)
	}
	if _, err := os.Stat(filepath.Join(first.Kept, "keys", "original")); err != nil {
		t.Error("the folder that was gone back to changed:", err)
	}
	if list, _ := ListKept(data); len(list) != 2 || second.Kept == first.Kept {
		t.Errorf("kept after going back: %v", list)
	}
	if j := reread(t, data); j.Phase != PhaseDone || j.Kind != KindBack {
		t.Errorf("journal %+v", j)
	}
	m, err := ReadMarks(context.Background(), reopen(t, data).R)
	if err != nil || m.Deploy == 0 {
		t.Error("going back marks nothing", m, err)
	}
}
