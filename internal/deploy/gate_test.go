package deploy

import (
	"testing"

	"github.com/Docker-Hunterpedia/serverdock/internal/policy"
)

// Docker runs a first check one interval after the start: a gate shorter than that could
// never pass, so a service that sets the check gets at least interval + timeout.
func TestTheGateLastsAsLongAsTheCheckNeeds(t *testing.T) {
	s := Snapshot{Strategy: "stop_first", Health: SnapHealth{Kind: HealthContainer, TimeoutS: 60, Passes: 1},
		Run: &RunOptions{Healthcheck: &policy.HealthCheck{Shell: "true", IntervalS: 60, TimeoutS: 10}}}
	if got := s.Settings().HealthTimeoutS; got != 75 {
		t.Fatal(got)
	}
	if got := s.gated().TimeoutS; got != 75 {
		t.Fatal(got)
	}
	// The defaults: 30 + 30 + 5.
	s.Run.Healthcheck = &policy.HealthCheck{Shell: "true"}
	if got := s.gated().TimeoutS; got != 65 {
		t.Fatal(got)
	}
	// A longer gate stays, and another kind or an image's own check changes nothing.
	s.Health.TimeoutS = 200
	if got := s.gated().TimeoutS; got != 200 {
		t.Fatal(got)
	}
	s.Health = SnapHealth{Kind: "http", Path: "/", TimeoutS: 60}
	if got := s.Settings().HealthTimeoutS; got != 60 {
		t.Fatal(got)
	}
	s.Health, s.Run = SnapHealth{Kind: HealthContainer, TimeoutS: 60}, nil
	if got := s.Settings().HealthTimeoutS; got != 60 {
		t.Fatal(got)
	}
}
