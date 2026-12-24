package agent

import (
	"testing"
	"time"
)

// The limits of the database helper ops are above what they wait for: a stop grace of 5
// minutes, and 15 minutes until a helper is ready.
func TestHelperOpTimeouts(t *testing.T) {
	min := map[string]time.Duration{OpConvertEnd: 6 * time.Minute, OpConvertStart: 16 * time.Minute, OpDBSetPassword: 16 * time.Minute,
		OpRestoreTestLoad: BackupOpTimeout, OpRestoreTestCheck: BackupOpTimeout}
	for _, op := range opSpecs {
		if want, ok := min[op.Name]; ok {
			if op.Timeout < want {
				t.Error(op.Name, op.Timeout)
			}
			delete(min, op.Name)
		}
	}
	if len(min) != 0 {
		t.Error("ops not found:", min)
	}
}
