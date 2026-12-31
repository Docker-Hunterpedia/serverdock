package previews

import (
	"context"
	"strings"
	"testing"
)

// Plan 0052, D7: nothing is copied from a stopped database, and the preview says why.
func TestSeedingFromAStoppedDatabaseIsRefused(t *testing.T) {
	s, run := seedRig(t)
	s.p.CopyData = func(context.Context, int64, int64, int64, func() error) error {
		t.Error("data was copied from a stopped database")
		return nil
	}
	s.exec(`UPDATE services SET stopped_at = 'x', stop_job_id = 999999 WHERE id = ?`, s.original())
	err := run()
	if err == nil || !strings.Contains(err.Error(), "is stopped, so its data was not copied") {
		t.Fatal(err)
	}
}
