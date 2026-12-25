package previews

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/sources/commitstatus"
)

type statusBox struct {
	mu   sync.Mutex
	sent []commitstatus.Status
	err  error
}

func (b *statusBox) send(_ context.Context, _, _ int64, st commitstatus.Status) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.err != nil {
		return b.err
	}
	b.sent = append(b.sent, st)
	return nil
}

// statusRig is a settle rig whose previews send statuses into a box.
func statusRig(t *testing.T, with m) (*settleRig, *statusBox) {
	s := newSettleRig(t, with)
	box := &statusBox{}
	s.p.Status = box.send
	s.exec(`INSERT INTO git_credentials(id, name, host, username, created_at, updated_at) VALUES (7, 'st', 'git.example.net', 'u', 'x', 'x')`)
	s.exec(`UPDATE preview_settings SET status_credential_id = 7`)
	return s, box
}

// told settles and returns the statuses sent since the last call.
func (s *settleRig) told(box *statusBox) (out []string) {
	s.t.Helper()
	s.p.sending.Wait()
	box.mu.Lock()
	defer box.mu.Unlock()
	for _, st := range box.sent {
		out = append(out, st.State+" "+st.SHA[:1]+" "+st.Description)
	}
	box.sent = nil
	return out
}

// Plan 0045, B6: one status per commit and state, success only when every deploy passed,
// and one that was accepted but not recorded is sent once more with the same content.
func TestStatusSentTwiceIsHarmless(t *testing.T) {
	s, box := statusRig(t, nil)
	want := func(what string, lines ...string) {
		t.Helper()
		s.settle()
		if got := s.told(box); fmt.Sprint(got) != fmt.Sprint(lines) {
			t.Fatalf("%s: %q, want %q", what, got, lines)
		}
	}
	s.event(ev{"opened", shaA, 1, false})
	want("opened", "pending a The preview is being made")
	want("again")
	s.end("deploy", ok) // the database; the web service has not passed yet
	want("one of two deploys")
	s.built(shaA)
	want("every deploy", "success a Preview is ready")
	want("again")
	s.exec(`UPDATE previews SET status_sent = NULL`) // cut between the answer and the record
	want("after a crash", "success a Preview is ready")
	if st := s.text(`SELECT substr(status_sent, 1, 1) || substr(status_sent, 41) FROM previews`); st != "a:active" {
		t.Fatal(st)
	}
}

func TestStatusThatCannotBeSent(t *testing.T) {
	s, box := statusRig(t, nil)
	box.err = errors.New("refused")
	s.open()
	if got := s.told(box); len(got) != 0 || s.text(`SELECT ifnull(status_sent, '-') FROM previews`) != "-" || s.pending() == "" {
		t.Fatal(got, s.state())
	}
	// The list says why, until the provider has the preview's state.
	why := func() string {
		t.Helper()
		list, err := readPreviews(context.Background(), s.st.R, "")
		if err != nil || len(list) != 1 {
			t.Fatal(list, err)
		}
		return list[0].StatusError
	}
	if got := why(); got != "refused" {
		t.Fatal(got)
	}
	box.err = nil
	s.settle()
	if got := s.told(box); len(got) != 1 || why() != "" {
		t.Fatal(got, why())
	}
	s.end("deploy", failed)
	s.settle()
	got := s.told(box)
	if len(got) != 1 || got[0][:7] != "failure" || s.state() == "active" {
		t.Fatal(got, s.state())
	}
}

func TestStatusErrorOfAnOlderStateGoes(t *testing.T) {
	s, box := statusRig(t, nil)
	s.open()
	s.told(box)
	s.exec(`UPDATE previews SET status_error = 'refused'`)
	s.settle()
	if got := s.told(box); len(got) != 0 || s.text(`SELECT ifnull(status_error, '-') FROM previews`) != "-" {
		t.Fatal(got)
	}
}

func TestStatusNeedsAToken(t *testing.T) {
	s, box := statusRig(t, nil)
	s.exec(`UPDATE preview_settings SET status_credential_id = NULL`)
	s.open()
	if got := s.told(box); len(got) != 0 {
		t.Fatal(got)
	}
}

// The states before a preview exists, and a fork's commit: the newest for one that waits,
// the approved one otherwise.
func TestStatusOfEachState(t *testing.T) {
	s, box := statusRig(t, nil)
	s.open()
	s.told(box)
	s.exec(`UPDATE previews SET fork = 1, approved_sha = ?, approved_by = 1, approved_at = 'x', head_sha = ?, status_sent = NULL`, shaA, shaB)
	for state, want := range map[string]string{
		"waiting":  "pending b Waiting for approval in ServerDock",
		"limit":    "failure b The server holds the most previews it can",
		"creating": "pending a The preview is being made",
		"failed":   "failure a The preview could not be made: see ServerDock",
		"removing": "",
	} {
		reason := ""
		if state == "failed" {
			reason = "previews cannot run on edge: it shares panel.corp.example"
		}
		s.exec(`UPDATE previews SET state = ?, reason = NULLIF(?, '')`, state, reason)
		s.p.report(context.Background(), 1)
		got := s.told(box)
		if want == "" && len(got) != 0 || want != "" && (len(got) != 1 || got[0] != want) {
			t.Errorf("%s: %q, want %q", state, got, want)
		}
	}
}

// A step that failed is named; a reason with another address or a server's name never
// leaves (security S1).
func TestStatusSaysOnlyFixedTexts(t *testing.T) {
	s, box := statusRig(t, m{"max_open": 1})
	s.open()
	s.told(box)
	s.end("deploy", failed)
	s.settle()
	if got := s.told(box); fmt.Sprint(got) != "[failure a db: the deploy failed]" {
		t.Fatal(got)
	}
	s.exec(`UPDATE preview_settings SET enabled = 0`)
	s.exec(`UPDATE previews SET state = 'creating', applied_sha = NULL, applied_at = NULL, status_sent = NULL`)
	s.settle()
	if got := s.told(box); fmt.Sprint(got) != "[failure a The preview could not be made: see ServerDock]" || s.text(`SELECT ifnull(reason_code, '-') FROM previews`) != "-" {
		t.Fatal(got)
	}
}

// A fork's branch name never goes to the provider (security S2).
func TestStatusOfAForkNamesTheMergeRequest(t *testing.T) {
	s, box := statusRig(t, nil)
	s.open()
	s.p.sending.Wait()
	s.exec(`UPDATE previews SET fork = 1, approved_sha = ?, approved_by = 1, approved_at = 'x', head_ref = 'main', status_sent = NULL`, shaA)
	box.sent = nil
	s.p.report(context.Background(), 1)
	if len(box.sent) != 1 || box.sent[0].Ref != "refs/merge-requests/1/head" {
		t.Fatalf("%+v", box.sent)
	}
}

// Systems S1 and S2: one timer, armed only while a status is unsent, at most six tries; and
// a preview that waits for its turn is not queued again.
func TestStatusIsTriedAgain(t *testing.T) {
	s, box := statusRig(t, nil)
	var waits []time.Duration
	var fire func()
	s.p.after = func(d time.Duration, f func()) func() bool {
		waits, fire = append(waits, d), f
		return func() bool { fire = nil; return true }
	}
	box.err = errors.New("the provider is away")
	s.open()
	s.p.sending.Wait()
	for i := 0; i < 10 && fire != nil; i++ {
		f := fire
		fire = nil
		f()
		s.p.sending.Wait()
	}
	if want := fmt.Sprint([]time.Duration{time.Minute, 5 * time.Minute, 30 * time.Minute, time.Hour, time.Hour, time.Hour}); fmt.Sprint(waits) != want || fire != nil {
		t.Fatal(waits)
	}
	waits = nil
	s.p.report(context.Background(), 1)
	box.err = nil
	fire()
	if got := s.told(box); len(got) != 1 || len(waits) != 1 || len(s.p.unsent) != 0 || s.p.stop != nil {
		t.Fatal(got, waits)
	}
}

func TestStatusOfAHangingProvider(t *testing.T) {
	s, _ := statusRig(t, nil)
	s.open()
	s.p.sending.Wait()
	s.exec(`UPDATE previews SET status_sent = NULL`)
	var mu sync.Mutex
	calls, hang := 0, make(chan struct{})
	s.p.Status = func(ctx context.Context, a, b int64, st commitstatus.Status) error {
		mu.Lock()
		calls++
		mu.Unlock()
		<-hang
		return errors.New("the provider timed out")
	}
	s.p.after = func(time.Duration, func()) func() bool { return func() bool { return true } }
	for range 30 {
		s.p.reportSoon(1)
	}
	close(hang)
	s.p.sending.Wait()
	if calls > 2 {
		t.Fatal(calls, "sends")
	}
}

// Systems S3: a preview that ended while its pull request is open says so, without a link.
func TestStatusOfARemovedPreview(t *testing.T) {
	s, box := statusRig(t, nil)
	s.open()
	s.p.sending.Wait()
	for _, c := range []struct{ sent, code, want string }{
		{"active", "age", "success"}, {"creating", "removed", "failure"}, {"creating", "restored", "failure"},
	} {
		box.sent = nil
		s.exec(`UPDATE previews SET state = 'removing', closed_at = NULL, reason_code = ?, status_sent = head_sha || ':' || ?`, c.code, c.sent)
		s.p.report(context.Background(), 1)
		s.exec(`UPDATE previews SET state = 'closed', closed_at = 'x'`)
		s.p.report(context.Background(), 1)
		if len(box.sent) != 1 || box.sent[0].State != c.want || box.sent[0].URL != "" || box.sent[0].Description != "The preview was removed" {
			t.Fatal(c.sent, box.sent)
		}
	}
	box.sent = nil
	s.exec(`UPDATE previews SET state = 'removing', closed_at = NULL, reason_code = 'closed', status_sent = NULL`)
	s.p.report(context.Background(), 1)
	if len(box.sent) != 0 {
		t.Fatal(box.sent)
	}
}

// Review L1: a new failure does not wait out another preview's long wait.
func TestStatusTimerIsArmedSooner(t *testing.T) {
	p := &Previews{}
	var waits []time.Duration
	stopped := 0
	p.after = func(d time.Duration, _ func()) func() bool {
		waits = append(waits, d)
		return func() bool { stopped++; return true }
	}
	p.unsent = map[int64]*unsentStatus{1: {key: "a", tries: 4}}
	p.retry(2, "")
	p.retry(1, "a")
	p.retry(2, "b")
	p.retry(3, "c")
	if fmt.Sprint(waits) != fmt.Sprint([]time.Duration{time.Hour, time.Minute}) || stopped != 1 {
		t.Fatal(waits, stopped)
	}
}

// Review S3: statuses stop with the server.
func TestStatusStopsWithTheServer(t *testing.T) {
	s, box := statusRig(t, nil)
	s.open()
	s.p.sending.Wait()
	s.exec(`UPDATE previews SET status_sent = NULL`)
	box.sent = nil
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	s.p.unsent = map[int64]*unsentStatus{1: {key: "a"}}
	s.p.report(ctx, 1)
	if len(s.p.unsent) != 1 {
		t.Fatal("a report ran on a stopping server")
	}
	s.p.Ctx = ctx
	s.p.retryUnsent()
	s.p.sending.Wait()
	if len(box.sent) != 0 || s.p.unsent[1].tries != 0 {
		t.Fatal(box.sent, s.p.unsent[1].tries)
	}
}
