package jobs

import (
	"slices"
	"testing"
)

// Plan 0040: netdata_refresh is a system job with its own lock, in the long slot.
func TestNetdataRefreshIsALongSystemKind(t *testing.T) {
	if !IsSystemKind(KindNetdataRefresh) || systemLockKey(KindNetdataRefresh) != NetdataLockKey || !slices.Contains(LongKinds, KindNetdataRefresh) {
		t.Error("netdata_refresh")
	}
}
