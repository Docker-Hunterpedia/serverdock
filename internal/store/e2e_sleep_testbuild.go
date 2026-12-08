//go:build releasetestkeys

package store

import (
	"database/sql/driver"
	"time"

	"modernc.org/sqlite"
)

// e2e_sleep(ms) waits, for the install end-to-end job's "slow migration" release (plan 0009 step 11a):
// a migration that outlasts TimeoutStartSec=120s and still finishes needs a statement that takes a known
// time. It exists only in a build made with -tags releasetestkeys, the tag that already marks a test-only
// build (internal/release/keys_testkeys.go); a release build does not have this file.
func init() {
	sqlite.MustRegisterScalarFunction("e2e_sleep", 1, func(_ *sqlite.FunctionContext, args []driver.Value) (driver.Value, error) {
		ms, _ := args[0].(int64)
		if ms > 600_000 {
			ms = 600_000
		}
		time.Sleep(time.Duration(ms) * time.Millisecond)
		return int64(1), nil
	})
}
