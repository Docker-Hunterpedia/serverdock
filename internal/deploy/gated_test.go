package deploy

import (
	"testing"

	"github.com/Docker-Hunterpedia/serverdock/internal/policy"
)

// The gate waits as long as the service's own check may take to answer, and never less than
// the wait that was chosen.
func TestGateWaitsForTheCheck(t *testing.T) {
	for _, tc := range []struct {
		check        policy.HealthCheck
		chosen, want int
	}{
		{policy.HealthCheck{IntervalS: 60, TimeoutS: 30, Retries: 2}, 60, 180},
		{policy.HealthCheck{IntervalS: 60, TimeoutS: 30, Retries: 2}, 500, 500},
		{policy.HealthCheck{IntervalS: 10, TimeoutS: 5, Retries: 3, StartPeriodS: 120}, 60, 160},
		{policy.HealthCheck{IntervalS: 5, TimeoutS: 5, Retries: 1}, 60, 60},
		{policy.HealthCheck{IntervalS: 300, TimeoutS: 10, Retries: 10}, 60, policy.MaxHealthTimeoutS},
	} {
		s := Snapshot{Health: SnapHealth{Kind: HealthContainer, TimeoutS: tc.chosen}, Run: &RunOptions{Healthcheck: &tc.check}}
		if got := s.gated().TimeoutS; got != tc.want {
			t.Errorf("%+v chosen %d: %d, want %d", tc.check, tc.chosen, got, tc.want)
		}
	}
}
