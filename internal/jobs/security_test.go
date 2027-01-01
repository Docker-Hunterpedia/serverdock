package jobs

import (
	"context"
	"testing"
)

// Two waiting jobs of one key become one, which does as much as both, and waits behind
// what a person started.
func TestSecurityAndDependencyJobsAreMerged(t *testing.T) {
	e := newEnv(t)
	s, err := NewScheduler(Config{Store: e.js, Run: func(context.Context, Job) error { return nil }})
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	for _, download := range []bool{false, true, false} {
		if err := s.EnqueueSecurity(ctx, SecurityPayload{Download: download}); err != nil {
			t.Fatal(err)
		}
	}
	for _, read := range []bool{true, false} {
		if err := s.EnqueueDeps(ctx, DepsPayload{Service: 7, Read: read}); err != nil {
			t.Fatal(err)
		}
	}
	for kind, want := range map[string]string{KindSecurityCheck: `{"download":true}`, KindDepsCheck: `{"service":7,"read":true}`} {
		var n, low int
		var payload string
		if err := e.st.R.QueryRow(`SELECT count(*), max(payload_json), min(low_priority) FROM jobs WHERE kind = ?`, kind).Scan(&n, &payload, &low); err != nil {
			t.Fatal(err)
		}
		if n != 1 || payload != want || low != 1 {
			t.Errorf("%s: %d jobs, %s, low %d", kind, n, payload, low)
		}
	}
}
