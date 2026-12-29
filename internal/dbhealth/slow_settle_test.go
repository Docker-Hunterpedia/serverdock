package dbhealth

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/agentops"
)

// The stored library list says what the database has been started with: it is never a promise
// written before a deploy (review of plan 0064, R1 to R4).

const loads = "pg_stat_statements"

// read is the slow queries' card of one reading, as it goes out.
func (r *rig) card(state string) (Out, string) {
	r.t.Helper()
	r.agent.read = agentops.DBHealthResult{SlowState: state}
	out, err := r.h.read(ctx, "shop/pg", false)
	if err != nil {
		r.t.Fatal(err)
	}
	raw, _ := json.Marshal(out.Slow)
	return out, string(raw)
}

// storedAndLive is a database that runs with the list, turned on by ServerDock.
func storedAndLive(r *rig) {
	r.deployOf(90, "succeeded", loads)
	r.live(90)
	r.sql(`UPDATE databases SET slow_queries = ? WHERE service_id = 1`, loads)
}

func TestAStoredListCanAlwaysBeTurnedOff(t *testing.T) {
	r := newRig(t)
	storedAndLive(r)
	for _, state := range []string{agentops.SlowOn, agentops.SlowOff, agentops.SlowUnavailable} {
		if _, card := r.card(state); !strings.Contains(card, `"can_turn_off":true`) {
			t.Errorf("%s: %s", state, card)
		}
	}
	// A database that does not answer: the card is still there.
	r.agent.fail = &fakeTimeout
	out, card := r.card("")
	if out.Unread == "" || !strings.Contains(card, `"can_turn_off":true`) {
		t.Errorf("unread: %q %s", out.Unread, card)
	}
}

func TestOffOnlyClearsWhatTheLiveVersionDoesNotLoad(t *testing.T) {
	r := newRig(t)
	r.sql(`UPDATE databases SET slow_queries = ? WHERE service_id = 1`, loads)
	r.agent.fail = &fakeTimeout // and no question to the database is needed
	if _, err := r.set(false); err != nil || r.stored() != "" || len(r.redeploys) != 0 {
		t.Fatalf("%v, stored %q, redeploys %q", err, r.stored(), r.redeploys)
	}
}

func TestOnThatFailsLeavesWhatRunsStored(t *testing.T) {
	r := newRig(t)
	r.sql(`UPDATE databases SET slow_queries = 'broken' WHERE service_id = 1`)
	r.statuses = []string{"failed:yes"}
	_, err := r.set(true)
	wantErr(t, err, "started as before")
	if r.stored() != "" {
		t.Errorf("stored %q", r.stored())
	}
}

func TestTheAnswerNamesWhatHappened(t *testing.T) {
	for _, c := range []struct{ status, want string }{
		{"superseded", "replaced by a newer"},
		{"cancelled", "was cancelled"},
		{"failed", "does not know that it runs"},
		{"failed:unknown", "does not know that it runs"},
	} {
		r := newRig(t)
		r.statuses = []string{c.status}
		_, err := r.set(true)
		wantErr(t, err, c.want)
		if err != nil && strings.Contains(err.Error(), "as before") {
			t.Errorf("%s: %v", c.status, err)
		}
		if r.stored() != "" {
			t.Errorf("%s: stored %q", c.status, r.stored())
		}
	}
}

func TestAWaitThatEndsWhileTheDeployIsQueuedCancelsIt(t *testing.T) {
	r := newRig(t)
	r.h.limit = 50 * time.Millisecond
	r.statuses = []string{"queued"}
	_, err := r.set(true)
	wantErr(t, err, "waited behind other work")
	if r.cancels != 1 || r.stored() != "" {
		t.Errorf("cancels %d, stored %q", r.cancels, r.stored())
	}
}

func TestAWaitThatEndsWhileTheDeployRunsChangesNothingUntilItEnds(t *testing.T) {
	r := newRig(t)
	r.h.limit = 50 * time.Millisecond
	r.statuses = []string{"running"}
	_, err := r.set(true)
	wantErr(t, err, "Still working: see deploy #2")
	if r.cancels != 0 || r.stored() != "" {
		t.Errorf("cancels %d, stored %q", r.cancels, r.stored())
	}
	// No other deploy carries the list while it is only tried.
	if _, card := r.card(agentops.SlowOff); strings.Contains(card, "can_turn") || !strings.Contains(card, "under way") {
		t.Error(card)
	}
	r.sql(`UPDATE deploys SET status = 'succeeded' WHERE number = 2`)
	r.live(2)
	r.card(agentops.SlowOn)
	if r.stored() != loads {
		t.Errorf("after it ended: stored %q", r.stored())
	}
}

// ServerDock stopped in the middle: at its next start the list is what the live version loads.
func TestATryCutByARestartIsSettledAtStart(t *testing.T) {
	for _, ran := range []bool{false, true} {
		r := newRig(t)
		r.h.limit = 20 * time.Millisecond
		r.statuses = []string{"running"}
		_, _ = r.set(true)
		status, want := "failed", ""
		if ran {
			status, want = "succeeded", loads
			r.live(2)
		}
		r.sql(`UPDATE deploys SET status = ? WHERE number = 2`, status)
		New(r.h.c).Settle(context.Background())
		if r.stored() != want {
			t.Errorf("ran %v: stored %q", ran, r.stored())
		}
		var trying int
		if err := r.st.R.QueryRow(`SELECT slow_queries_trying FROM databases WHERE service_id = 1`).Scan(&trying); err != nil || trying != 0 {
			t.Error(trying, err)
		}
	}
}

func TestOtherWorkOfTheDatabaseRefusesTheChange(t *testing.T) {
	r := newRig(t)
	r.sql(`INSERT INTO jobs(kind, lock_key, state, actor_kind, actor_id, actor_blob, payload_json, enqueued_at, run_after, max_attempts, timeout_s, created_at) VALUES ('backup', 'service:1', 'running', 'user', '1', 'x', '{}', 'x', 'x', 1, 60, 'x')`)
	_, err := r.set(true)
	wantErr(t, err, "backup")
	if len(r.redeploys) != 0 || r.stored() != "" {
		t.Error(r.redeploys, r.stored())
	}
}

func TestSavedChangesThatAreNotDeployedRefuseTheChange(t *testing.T) {
	r := newRig(t)
	r.sql(`UPDATE services SET memory_mb = 256 WHERE id = 1`)
	_, err := r.set(true)
	wantErr(t, err, "not deployed (memory)")
	if len(r.redeploys) != 0 || r.stored() != "" {
		t.Error(r.redeploys, r.stored())
	}
	// And to turn off, when that needs a restart.
	r.sql(`UPDATE services SET memory_mb = NULL WHERE id = 1`)
	storedAndLive(r)
	r.sql(`UPDATE services SET memory_mb = 256 WHERE id = 1`)
	_, err = r.set(false)
	wantErr(t, err, "not deployed (memory)")
	if r.stored() != loads {
		t.Error(r.stored())
	}
}

func TestAnExtensionThatCannotBeMadeDeploysNothing(t *testing.T) {
	r := newRig(t)
	r.agent.blocked = true
	_, err := r.set(true)
	wantErr(t, err, "not set up")
	if len(r.redeploys) != 0 {
		t.Error(r.redeploys)
	}
}

func TestACheckThatFailsSaysItsOwnReason(t *testing.T) {
	r := newRig(t)
	r.agent.setupFails = 1 << 30
	_, err := r.set(true)
	wantErr(t, err, "started with it")
	wantErr(t, err, "did not answer")
	if r.stored() != "" || len(r.redeploys) != 2 {
		t.Error(r.stored(), r.redeploys)
	}
	// Taking it back cannot be queued: the database still runs with it, and that is stored.
	r = newRig(t)
	r.agent.setupFails, r.unqueueable = 1<<30, 2
	_, err = r.set(true)
	wantErr(t, err, "still runs with it")
	if r.stored() != loads {
		t.Errorf("stored %q", r.stored())
	}
}

// While a change runs, a reading says so; and changes do not use up the readings.
func TestAReadingDuringAChangeSaysSo(t *testing.T) {
	r := newRig(t)
	seen := ""
	r.agent.during = func() {
		out, err := r.h.read(ctx, "shop/pg", false)
		if err != nil {
			seen = err.Error()
			return
		}
		seen = out.Unread
		if _, err := r.h.take(2); err != nil {
			seen = err.Error()
		}
		if _, err := r.h.take(3); err != nil {
			seen = err.Error()
		}
	}
	_, _ = r.set(true)
	if !strings.Contains(seen, "being turned on or off") {
		t.Errorf("%q", seen)
	}
}

// Only a sentence that was written for a person reaches the browser.
func TestAnInnerErrorIsNotPartOfTheAnswer(t *testing.T) {
	r := newRig(t)
	r.agent.setupFails, r.unqueueable, r.queueError = 1<<30, 2, errors.New("SQL logic error: sentinel (1)")
	_, err := r.set(true)
	wantErr(t, err, "could not be queued, so it still runs with it")
	if err != nil && strings.Contains(err.Error(), "sentinel") {
		t.Error(err)
	}
}
