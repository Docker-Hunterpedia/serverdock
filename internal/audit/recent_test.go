package audit

import (
	"testing"
	"time"
)

// HasOK stands for a repeat only for the same person, action and target, after since.
func TestHasOK(t *testing.T) {
	l := newLogger(t, newStore(t))
	e := entry("projects.layout_set")
	e.Phase, e.Result = PhaseOutcome, "ok"
	id, err := l.Append(ctx, entry("projects.layout_set"))
	if err != nil {
		t.Fatal(err)
	}
	e.IntentID = id
	before := time.Now().Add(-time.Minute)
	has := func(since time.Time, kind, actor, action, target string) bool {
		t.Helper()
		ok, err := l.HasOK(ctx, since, kind, actor, action, target)
		if err != nil {
			t.Fatal(err)
		}
		return ok
	}
	if has(before, "user", "u1", e.Action, e.Target) {
		t.Fatal("an intent without an ok outcome counts")
	}
	if _, err := l.Append(ctx, e); err != nil {
		t.Fatal(err)
	}
	if !has(before, "user", "u1", e.Action, e.Target) {
		t.Fatal("the ok row is not found")
	}
	for name, got := range map[string]bool{
		"another person":     has(before, "user", "u2", e.Action, e.Target),
		"another kind":       has(before, "token", "u1", e.Action, e.Target),
		"another target":     has(before, "user", "u1", e.Action, "app:web#arrange"),
		"another action":     has(before, "user", "u1", "projects.about_set", e.Target),
		"older than the win": has(time.Now().Add(time.Minute), "user", "u1", e.Action, e.Target),
	} {
		if got {
			t.Error(name)
		}
	}
}
