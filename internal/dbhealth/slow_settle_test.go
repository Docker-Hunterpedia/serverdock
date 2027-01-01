package dbhealth

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/agentops"
	"github.com/Docker-Hunterpedia/serverdock/internal/deploy"
)

// Which libraries a database loads for its slow queries is said by its live deploy alone:
// nothing else stores it (reviews of plan 0064, R1 to R4 and N1).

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

// turnedOn is a database whose live version ServerDock started with the list.
func turnedOn(r *rig) {
	r.deployOf(90, "succeeded", loads)
	r.live(90)
}

func TestWhatRunsCanAlwaysBeTurnedOff(t *testing.T) {
	r := newRig(t)
	turnedOn(r)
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

func TestOffWithNothingLoadedHasNothingToDo(t *testing.T) {
	r := newRig(t)
	_, err := r.set(false)
	wantErr(t, err, "did not turn this on")
	if len(r.redeploys) != 0 || len(r.agent.slow) != 0 {
		t.Error(r.redeploys, r.agent.slow)
	}
}

// Another deploy, queued before the try ended, carries the list from before it. What it does
// is what is then said and offered, and it can be turned off or on again.
func TestAnotherDeployOfTheOldListIsWhatCounts(t *testing.T) {
	for before, on := range map[string]bool{loads: false, "": true} {
		r := newRig(t)
		if before != "" {
			turnedOn(r)
		}
		r.agent.followsDB = r.loaded
		if _, err := r.set(on); err != nil {
			t.Fatal(on, err)
		}
		r.deployOf(91, "succeeded", before)
		r.live(91)
		offered := `"can_turn_on":true`
		if before != "" {
			offered = `"can_turn_off":true`
		}
		state := agentops.SlowOff
		if before != "" {
			state = agentops.SlowOn
		}
		if _, card := r.card(state); !strings.Contains(card, offered) {
			t.Error(on, card)
		}
		if _, err := r.set(on); err != nil || (r.loaded() != "") != on {
			t.Error(on, err, r.loaded())
		}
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
		if r.loaded() != "" {
			t.Errorf("%s: live %q", c.status, r.loaded())
		}
	}
}

func TestAWaitThatEndsWhileTheDeployIsQueuedCancelsIt(t *testing.T) {
	r := newRig(t)
	r.h.limit = 50 * time.Millisecond
	r.statuses = []string{"queued"}
	_, err := r.set(true)
	wantErr(t, err, "waited behind other work")
	if r.cancels != 1 || r.loaded() != "" {
		t.Errorf("cancels %d, live %q", r.cancels, r.loaded())
	}
}

func TestAWaitThatEndsWhileTheDeployRunsChangesNothingUntilItEnds(t *testing.T) {
	r := newRig(t)
	r.h.limit = 50 * time.Millisecond
	r.statuses = []string{"running"}
	_, err := r.set(true)
	wantErr(t, err, "Still working: see deploy #2")
	if r.cancels != 0 || r.loaded() != "" {
		t.Errorf("cancels %d, live %q", r.cancels, r.loaded())
	}
	// While it runs, nothing is offered.
	if _, card := r.card(agentops.SlowOff); strings.Contains(card, "can_turn") || !strings.Contains(card, "under way") {
		t.Error(card)
	}
	// It ends with nobody looking: the next deploy loads it.
	r.sql(`UPDATE deploys SET status = 'succeeded' WHERE number = 2`)
	r.live(2)
	if got := deploy.PreloadFor(ctx, 1, r.loaded()); got != loads {
		t.Errorf("after it ended: %q", got)
	}
	if _, card := r.card(agentops.SlowOn); !strings.Contains(card, `"can_turn_off":true`) {
		t.Error(card)
	}
}

func TestOtherWorkOfTheDatabaseRefusesTheChange(t *testing.T) {
	r := newRig(t)
	r.sql(`INSERT INTO jobs(kind, lock_key, state, actor_kind, actor_id, actor_blob, payload_json, enqueued_at, run_after, max_attempts, timeout_s, created_at) VALUES ('backup', 'service:1', 'running', 'user', '1', 'x', '{}', 'x', 'x', 1, 60, 'x')`)
	_, err := r.set(true)
	wantErr(t, err, "backup")
	if len(r.redeploys) != 0 || r.loaded() != "" {
		t.Error(r.redeploys, r.loaded())
	}
}

func TestSavedChangesThatAreNotDeployedRefuseTheChange(t *testing.T) {
	r := newRig(t)
	r.sql(`UPDATE services SET memory_mb = 256 WHERE id = 1`)
	_, err := r.set(true)
	wantErr(t, err, "not deployed (memory)")
	if len(r.redeploys) != 0 || r.loaded() != "" {
		t.Error(r.redeploys, r.loaded())
	}
	// And to turn off, when that needs a restart.
	r.sql(`UPDATE services SET memory_mb = NULL WHERE id = 1`)
	turnedOn(r)
	r.sql(`UPDATE services SET memory_mb = 256 WHERE id = 1`)
	_, err = r.set(false)
	wantErr(t, err, "not deployed (memory)")
	if r.loaded() != loads {
		t.Error(r.loaded())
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
	if r.loaded() != "" || len(r.redeploys) != 2 {
		t.Error(r.loaded(), r.redeploys)
	}
	// Taking it back cannot be queued: the database still runs with it, and that is offered to turn off.
	r = newRig(t)
	r.agent.setupFails, r.unqueueable = 1<<30, 2
	_, err = r.set(true)
	wantErr(t, err, "still runs with it")
	if r.loaded() != loads {
		t.Errorf("live %q", r.loaded())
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

// Something saved while the try ran goes with the second deploy: that is not "as before".
func TestTakingItBackSaysWhenSavedChangesWentWithIt(t *testing.T) {
	r := newRig(t)
	r.agent.setupFails = 1 << 30
	r.agent.during = func() { r.sql(`UPDATE services SET memory_mb = 256 WHERE id = 1`) }
	_, err := r.set(true)
	wantErr(t, err, "saved meanwhile (memory)")
	if err != nil && strings.Contains(err.Error(), "as before") {
		t.Error(err)
	}
}

// Another deploy went live without the module, so taking it back cannot be queued: it is not
// said to run with it.
func TestAQueueRefusalDoesNotClaimWhatRuns(t *testing.T) {
	r := newRig(t)
	r.unqueueable = 2
	r.agent.during = func() {
		r.deployOf(91, "succeeded", "")
		r.live(91)
	}
	_, err := r.set(true)
	wantErr(t, err, "not started with it")
}

// "Still working" while turning off, and the try ends with nobody looking: the next deploy
// does not bring the module back.
func TestATurnOffThatOutlivesTheWaitStaysOff(t *testing.T) {
	r := newRig(t)
	turnedOn(r)
	r.h.limit = 30 * time.Millisecond
	r.statuses = []string{"running"}
	_, err := r.set(false)
	wantErr(t, err, "Still working: see deploy #2")
	r.sql(`UPDATE deploys SET status = 'succeeded' WHERE number = 2`)
	r.live(2)
	un, err := deploy.Unapplied(ctx, r.st, 1)
	if got := deploy.PreloadFor(ctx, 1, r.loaded()); got != "" || err != nil || len(un) != 0 {
		t.Errorf("next deploy %q, unapplied %v %v", got, un, err)
	}
}

// Why the check failed is said only when it was written for a person.
func TestAnInnerErrorOfTheCheckIsNotPartOfTheAnswer(t *testing.T) {
	r := newRig(t)
	r.agent.setupFails = 1 << 30
	r.agent.during = func() { r.targetError = errors.New("SQL logic error: sentinel (1)") }
	_, err := r.set(true)
	wantErr(t, err, "could not be checked")
	if err != nil && strings.Contains(err.Error(), "sentinel") {
		t.Error(err)
	}
}

// What cannot be read is called not known.
func TestWhatCannotBeReadIsNotClaimed(t *testing.T) {
	r := newRig(t)
	r.agent.setupFails, r.unqueueable = 1<<30, 2
	r.agent.during = func() { r.sql(`ALTER TABLE deploys RENAME COLUMN snapshot_json TO hidden`) }
	_, err := r.set(true)
	wantErr(t, err, "It is not known whether the running version was started with it")

	r = newRig(t)
	r.agent.setupFails = 1 << 30
	r.agent.during = func() { r.sql(`ALTER TABLE service_volumes RENAME TO hidden`) }
	_, err = r.set(true)
	wantErr(t, err, "could not be checked")
	if err != nil && (strings.Contains(err.Error(), "unknown") || strings.Contains(err.Error(), "as before")) {
		t.Error(err)
	}
}
