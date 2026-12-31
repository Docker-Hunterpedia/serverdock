package alerts

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/notify"
	"github.com/Docker-Hunterpedia/serverdock/internal/store"
)

// spy also notes which channel got what.
type spy struct {
	*fakeSender
	got []string
	// hangs names what gets no answer until the work's context ends.
	hangs func(c notify.Channel, m notify.Message) bool
}

func (s *spy) SendTo(ctx context.Context, c notify.Channel, m notify.Message) error {
	if s.hangs != nil && s.hangs(c, m) {
		<-ctx.Done()
		return ctx.Err()
	}
	if err := s.fakeSender.SendTo(ctx, c, m); err != nil {
		return err
	}
	s.got = append(s.got, c.Name+" "+m.Kind+": "+m.Text)
	return nil
}

// take is what was sent since the last call.
func (s *spy) take() string {
	out := strings.Join(s.got, "\n")
	s.got = nil
	return out
}

// told is shop/api (seedService) with one channel that asks, "ops".
func told(t *testing.T) (*Engine, *spy, *clock, *store.Store) {
	t.Helper()
	e, f, c, st := rig(t)
	seedService(t, st)
	f.chans[0].Deploys = true
	s := &spy{fakeSender: f}
	e.Sender = s
	e.SettleDeploys() // as the server does at its start
	e.Wait()
	return e, s, c, st
}

// begin adds a running deploy of shop/api and tells the engine. The row's id is its number.
func begin(t *testing.T, e *Engine, st *store.Store, number int, kind string) {
	t.Helper()
	exec(t, st, `INSERT INTO deploys(id, service_id, number, kind, snapshot_json, status, actor_kind, actor_id, created_at) VALUES (?, 1, ?, ?, '{}', 'running', 'user', '1', 'x')`, number, number, kind)
	e.DeployStarted(1, int64(number), number, kind)
	e.Wait()
}

// end writes the final status of a deploy, as the runner or the queue does.
func end(t *testing.T, e *Engine, st *store.Store, number int, status string) {
	t.Helper()
	exec(t, st, `UPDATE deploys SET status = ?, finished_at = ? WHERE id = ?`, status, e.now().UTC().Format(time.RFC3339Nano), number)
}

// finish is end plus the runner's hook.
func finish(t *testing.T, e *Engine, st *store.Store, number int, status string) {
	t.Helper()
	end(t, e, st, number, status)
	e.DeployFinished(1, number, status, "health", "health_failed", true)
	e.Wait()
}

func owed(t *testing.T, st *store.Store) (n int) {
	t.Helper()
	if err := st.R.QueryRow(`SELECT count(*) FROM deploys WHERE start_told IS NOT NULL`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func expect(t *testing.T, s *spy, want ...string) {
	t.Helper()
	if got := s.take(); got != strings.Join(want, "\n") {
		t.Fatalf("sent:\n%s\nwant:\n%s", got, strings.Join(want, "\n"))
	}
}

const (
	start = "ops deploy_started: "
	done  = "ops deploy_finished: "
)

func TestAStartAndItsEndAreToldToAChannelThatAsks(t *testing.T) {
	e, s, _, st := told(t)
	begin(t, e, st, 2, "deploy")
	expect(t, s, start+"Deploy #2 started.")
	finish(t, e, st, 2, "succeeded")
	expect(t, s, done+"Deploy #2 is live.")
	a, b := s.sent[0], s.sent[1]
	if a.Title != "Deploy started: shop/api" || b.Title != "Deploy finished: shop/api" || a.Service != "shop/api" || !a.Quiet || !b.Quiet || a.Thread == "" || a.Thread != b.Thread {
		t.Fatalf("messages: %+v %+v", a, b)
	}
	var rows int
	if err := st.R.QueryRow(`SELECT count(*) FROM alerts`).Scan(&rows); err != nil || rows != 0 || owed(t, st) != 0 {
		t.Fatalf("alert rows %d, owed %d, %v", rows, owed(t, st), err)
	}
	begin(t, e, st, 3, "rollback")
	finish(t, e, st, 3, "succeeded")
	expect(t, s, start+"Rollback #3 started.", done+"Rollback #3 is live.")
	if s.sent[2].Title != "Rollback started: shop/api" || s.sent[2].Thread == a.Thread {
		t.Fatalf("rollback: %+v", s.sent[2])
	}
}

func TestOnlyWhoAsksHearsAStart(t *testing.T) {
	e, s, _, st := told(t)
	s.chans[0].Deploys = false // the default
	begin(t, e, st, 2, "deploy")
	finish(t, e, st, 2, "succeeded")
	s.chans[0].Deploys, s.chans[0].Limited, s.chans[0].Services = true, true, []int64{99}
	begin(t, e, st, 3, "deploy")
	finish(t, e, st, 3, "succeeded")
	expect(t, s)
	s.chans[0].Limited, s.chans[0].Services = false, nil
	begin(t, e, st, 4, "auto_update")
	finish(t, e, st, 4, "succeeded")
	expect(t, s)
	// Switched off, or narrowed, between the start and the end: no end.
	begin(t, e, st, 5, "deploy")
	s.take()
	s.chans[0].Deploys = false
	finish(t, e, st, 5, "succeeded")
	s.chans[0].Deploys = true
	begin(t, e, st, 6, "deploy")
	s.take()
	s.chans[0].Limited, s.chans[0].Services = true, []int64{99}
	finish(t, e, st, 6, "succeeded")
	expect(t, s)
	if owed(t, st) != 0 {
		t.Fatal("still owed")
	}
}

func TestAPreviewIsNotAnnounced(t *testing.T) {
	e, s, _, st := told(t)
	ts := "2026-12-10T12:00:00.000Z"
	exec(t, st, `INSERT INTO previews(id, base_project, number, project_id, state, fork, head_ref, head_sha, event_at, provider, status_host, status_repo, expires_at, created_at, updated_at)
		VALUES (1, 1, 7, 1, 'active', 0, 'f', ?, ?, 'gitea', 'h', 'r', ?, ?, ?)`, strings.Repeat("a", 40), ts, ts, ts, ts)
	begin(t, e, st, 2, "deploy")
	finish(t, e, st, 2, "succeeded")
	expect(t, s)
}

// The ends no hook reports: a deploy that was replaced or cancelled while it waited to be
// tried again, or whose second try was refused early.
func TestAnEndTheHookNeverReportsStillArrives(t *testing.T) {
	e, s, c, st := told(t)
	begin(t, e, st, 2, "deploy")
	s.take()
	end(t, e, st, 2, "superseded")
	begin(t, e, st, 3, "deploy")
	expect(t, s, done+"Deploy #2 was replaced by a newer one.", start+"Deploy #3 started.")
	finish(t, e, st, 3, "succeeded")
	expect(t, s, done+"Deploy #3 is live.")

	begin(t, e, st, 4, "deploy")
	s.take()
	end(t, e, st, 4, "cancelled")
	e.Rollup(nil) // the 10-minute hook, with no app running
	e.Wait()
	expect(t, s, done+"Deploy #4 was cancelled.")

	begin(t, e, st, 5, "deploy")
	s.take()
	end(t, e, st, 5, "failed") // no hook: the job was refused
	e.Rollup(nil)
	e.Wait()
	expect(t, s) // a fresh failure waits for its own app's hook
	c.add(10 * time.Minute)
	e.Rollup(nil)
	e.Wait()
	expect(t, s, done+"Deploy #5 failed.")

	begin(t, e, st, 6, "deploy")
	s.take()
	end(t, e, st, 6, "superseded")
	e.DeployFinished(1, 6, "failed", "health", "health_failed", false) // the hook lost a race
	e.Wait()
	expect(t, s, done+"Deploy #6 was replaced by a newer one.")
	if owed(t, st) != 0 {
		t.Fatal("still owed")
	}
}

func TestAFailureIsHeardOnce(t *testing.T) {
	e, s, _, st := told(t)
	begin(t, e, st, 2, "deploy")
	s.take()
	finish(t, e, st, 2, "failed")
	got := s.take()
	if !strings.HasPrefix(got, "ops deploy_failed: Deploy #2 of shop/api failed") || strings.Contains(got, "\n") || owed(t, st) != 0 {
		t.Fatalf("sent %q", got)
	}
	// The alerts' limit is full: the loud alert is not sent, the end is.
	for range HourlyCap {
		e.takeSlot(e.now(), true)
	}
	begin(t, e, st, 3, "deploy")
	s.take()
	finish(t, e, st, 3, "failed")
	expect(t, s, done+"Deploy #3 failed.")
}

// An alert about deploy #12 is not one about deploy #1.
func TestAFailureOfAnotherDeployDoesNotCount(t *testing.T) {
	e, s, c, st := told(t)
	finishOnly := func(number int) {
		e.DeployFinished(1, number, "failed", "health", "health_failed", true)
		e.Wait()
	}
	exec(t, st, `UPDATE services SET active_deploy_id = NULL`)
	exec(t, st, `DELETE FROM deploys`) // seedService's row has the id that is needed
	begin(t, e, st, 1, "deploy")
	finishOnly(12)
	s.take()
	end(t, e, st, 1, "failed")
	c.add(2 * time.Minute)
	e.SettleDeploys()
	e.Wait()
	expect(t, s, done+"Deploy #1 failed.")
}

func TestEndsOwedAfterAStopOfServerDock(t *testing.T) {
	e, s, c, st := told(t)
	begin(t, e, st, 2, "deploy")
	s.take()
	end(t, e, st, 2, "succeeded") // ServerDock stops before the hook
	e.Close()
	next := &Engine{DB: st, Sender: s, Now: c.Now}
	t.Cleanup(next.Close)
	next.SettleDeploys()
	next.Wait()
	expect(t, s, done+"Deploy #2 is live.")

	// A day later it is old news: emptied without a message.
	begin(t, next, st, 3, "deploy")
	s.take()
	end(t, next, st, 3, "succeeded")
	c.add(25 * time.Hour)
	next.SettleDeploys()
	next.Wait()
	expect(t, s)
	if owed(t, st) != 0 {
		t.Fatal("still owed")
	}
}

func TestTheProgressLimitKeepsStartsAndEndsTogether(t *testing.T) {
	e, s, c, st := told(t)
	n := ProgressHourlyCap / 2
	for i := 2; i < 2+n; i++ {
		begin(t, e, st, i, "deploy")
	}
	begin(t, e, st, 50, "deploy")
	if got := strings.Count(s.take(), "started."); got != n {
		t.Fatalf("starts: %d, want %d", got, n)
	}
	finish(t, e, st, 50, "succeeded")
	expect(t, s) // no start, so no end
	for i := 2; i < 2+n; i++ {
		finish(t, e, st, i, "succeeded") // never refused
	}
	if got := strings.Count(s.take(), "is live"); got != n {
		t.Fatalf("ends: %d, want %d", got, n)
	}
	c.add(time.Hour)
	begin(t, e, st, 51, "deploy")
	expect(t, s, start+fmt.Sprintf("Deploy #%d started.", 51))
}

// running adds a told deploy of an app; the row's id is id.
func running(t *testing.T, e *Engine, st *store.Store, service int64, id int) {
	t.Helper()
	exec(t, st, `INSERT INTO deploys(id, service_id, number, kind, snapshot_json, status, actor_kind, actor_id, created_at) VALUES (?, ?, ?, 'deploy', '{}', 'running', 'user', '1', 'x')`, id, service, id)
	e.DeployStarted(service, int64(id), id, "deploy")
	e.Wait()
}

func secondApp(t *testing.T, st *store.Store) {
	t.Helper()
	exec(t, st, `INSERT INTO services(id, project_id, name, image_ref, health_kind, health_timeout_s, health_passes, strategy, drain_s, stop_grace_s, created_at, updated_at)
		VALUES (2, 1, 'web', 'nginx:1', 'running', 60, 3, 'blue_green', 10, 10, 'x', 'x')`)
}

// Two apps were deploying when ServerDock stopped, and it was away for minutes.
func TestFailuresOfAStopAreHeardOnceEach(t *testing.T) {
	e, s, c, st := told(t)
	secondApp(t, st)
	running(t, e, st, 1, 2)
	running(t, e, st, 2, 3)
	s.take()
	end(t, e, st, 2, "failed")
	end(t, e, st, 3, "failed")
	e.Close()
	c.add(2 * time.Minute)
	next := &Engine{DB: st, Sender: s, Now: c.Now}
	t.Cleanup(next.Close)
	next.DeployFinished(1, 2, "failed", "", codeShutdown, true)
	next.DeployFinished(2, 3, "failed", "", codeShutdown, true)
	next.SettleDeploys()
	next.Wait()
	if got := s.take(); strings.Count(got, "\n") != 1 || strings.Count(got, "deploy_failed") != 2 || owed(t, st) != 0 {
		t.Fatalf("sent:\n%s", got)
	}
}

// Another app's end waits behind a slow channel for longer than the minute.
func TestASlowQueueDoesNotTellAFailureTwice(t *testing.T) {
	e, s, c, st := told(t)
	secondApp(t, st)
	running(t, e, st, 1, 2)
	running(t, e, st, 2, 3)
	s.take()
	release := make(chan struct{})
	e.enqueue(func(context.Context) { <-release })
	end(t, e, st, 2, "succeeded")
	end(t, e, st, 3, "failed")
	e.DeployFinished(1, 2, "succeeded", "", "", true)
	e.DeployFinished(2, 3, "failed", "health", "health_failed", true)
	c.add(90 * time.Second)
	close(release)
	e.Wait()
	got := s.take()
	if strings.Count(got, "\n") != 1 || !strings.Contains(got, "Deploy #2 is live.") || !strings.Contains(got, "deploy_failed") {
		t.Fatalf("sent:\n%s", got)
	}
}

// ServerDock stops while a failure is being sent: the row still holds what became of the
// failure before, which must not count for this one.
func TestAFailureCutByAStopIsSentAtTheNextStart(t *testing.T) {
	e, s, c, st := told(t)
	running(t, e, st, 1, 2)
	finish(t, e, st, 2, "failed")
	running(t, e, st, 1, 4)
	s.take()
	sending := make(chan struct{})
	s.hangs = func(notify.Channel, notify.Message) bool { close(sending); return true }
	end(t, e, st, 4, "failed")
	e.DeployFinished(1, 4, "failed", "", codeShutdown, true)
	<-sending
	e.Close()
	s.hangs = nil
	c.add(time.Minute)
	next := &Engine{DB: st, Sender: s, Now: c.Now}
	t.Cleanup(next.Close)
	next.DeployFinished(1, 4, "failed", "", codeShutdown, true)
	next.SettleDeploys()
	next.Wait()
	if got := s.take(); strings.Contains(got, "\n") || !strings.HasPrefix(got, "ops deploy_failed: Deploy #4 of shop/api failed") {
		t.Fatalf("sent:\n%s", got)
	}
}

// A channel that never answers does not make the others hear an end again and again.
func TestADeadChannelDoesNotRepeatAnEnd(t *testing.T) {
	e, s, _, st := told(t)
	s.chans = append(s.chans, notify.Channel{ID: 2, Name: "dead", Kind: notify.KindWebhook, Sealed: true, Deploys: true})
	running(t, e, st, 1, 2)
	s.take()
	s.hangs = func(c notify.Channel, _ notify.Message) bool { return c.Name == "dead" }
	e.itemTimeout = 300 * time.Millisecond
	end(t, e, st, 2, "succeeded")
	for range 4 {
		e.SettleDeploys()
		e.Wait()
	}
	expect(t, s, done+"Deploy #2 is live.")
	if owed(t, st) != 0 {
		t.Fatal("still owed")
	}
}

// A retry reports its start again; it is said once and takes its places once.
func TestAStartIsSaidOnceForAllTries(t *testing.T) {
	e, s, _, st := told(t)
	running(t, e, st, 1, 2)
	e.DeployStarted(1, 2, 2, "deploy")
	e.Wait()
	expect(t, s, start+"Deploy #2 started.")
	if len(e.progress) != 2 {
		t.Fatalf("places taken: %d", len(e.progress))
	}
}

// Two tries wait behind slow work while the deploy goes live: the second try's settling
// sends the end and empties the row, and must not say "started" again.
func TestTwoQueuedTriesAreToldOnce(t *testing.T) {
	e, s, _, st := told(t)
	release := make(chan struct{})
	e.enqueue(func(context.Context) { <-release })
	exec(t, st, `INSERT INTO deploys(id, service_id, number, kind, snapshot_json, status, actor_kind, actor_id, created_at) VALUES (2, 1, 2, 'deploy', '{}', 'running', 'user', '1', 'x')`)
	e.DeployStarted(1, 2, 2, "deploy")
	e.DeployStarted(1, 2, 2, "deploy")
	exec(t, st, `UPDATE deploys SET status = 'succeeded', finished_at = ? WHERE id = 2`, e.now().UTC().Format(time.RFC3339Nano))
	close(release)
	e.Wait()
	expect(t, s, start+"Deploy #2 started.", done+"Deploy #2 is live.")
}
