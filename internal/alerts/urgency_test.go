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

// Plan 0018 N-2: loud by default, quiet and handled alerts, the reserved loud slots and
// the daily digest.

func sendState(t *testing.T, st *store.Store, key string) (state string, quiet int, digested *int64) {
	t.Helper()
	var s *string
	if err := st.R.QueryRow(`SELECT send_state, quiet, digested_at FROM alerts WHERE key = ?`, key).Scan(&s, &quiet, &digested); err != nil {
		t.Fatal(err)
	}
	if s != nil {
		state = *s
	}
	return state, quiet, digested
}

// The zero value of Alert goes out as a loud message.
func TestPlainAlertIsLoud(t *testing.T) {
	e, f, _, st := rig(t)
	e.Raise(Alert{Key: "x:1", Kind: KindDiskLow, Title: "t"})
	e.Wait()
	if f.count() != 1 || f.sent[0].Quiet {
		t.Fatalf("a plain alert went out quiet: %+v", f.sent)
	}
	if s, q, _ := sendState(t, st, "x:1"); s != SendSent || q != 0 {
		t.Fatalf("recorded %q quiet=%d", s, q)
	}
	var zero notify.Message
	if zero.Quiet {
		t.Fatal("notify.Message{} is quiet")
	}
}

// Every alert kind that does not say otherwise stays loud and is sent at once. The one
// exception is update_available, quiet on purpose since plan 0026 B (the wiring sets it;
// here it is raised as the wiring does).
func TestExistingKindsStayLoud(t *testing.T) {
	e, f, _, st := rig(t)
	seedService(t, st)
	e.DeployFinished(1, 2, "failed", "build", "x", true)
	e.BackupFinished(1, true, true, 0)
	e.Disks([]Disk{{Name: "data", Label: "ServerDock's data directory", Free: 1 << 20, Total: 1 << 30}})
	e.Certs([]Cert{{Domain: "a.example.com", NotAfter: time.Date(2026, 12, 11, 0, 0, 0, 0, time.UTC)}})
	e.Notice(Alert{Key: "cleanup_failed:x", Kind: KindCleanupFailed, Title: "c"})
	e.Notice(Alert{Key: "update_available:1", Kind: KindUpdateAvailable, Title: "u", Quiet: true})
	e.ShieldEpisode("host_check:ssh:1", "ShieldDock: ssh", "d")
	e.Wait()
	if f.count() != 7 {
		t.Fatalf("sent %d, want 7: %+v", f.count(), f.sent)
	}
	loud := 0
	for _, m := range f.sent {
		if m.Kind == KindUpdateAvailable {
			if !m.Quiet {
				t.Errorf("update_available went out loud")
			}
			continue
		}
		loud++
		if m.Quiet {
			t.Errorf("%s went out quiet", m.Kind)
		}
	}
	if loud != 6 {
		t.Errorf("%d loud, want 6", loud)
	}
}

func TestQuietIsSentSilently(t *testing.T) {
	e, f, _, st := rig(t)
	e.ShieldEpisodeWith("sign_in_surge::1", "ShieldDock: surge", "d", true, false)
	e.Wait()
	if f.count() != 1 || !f.sent[0].Quiet {
		t.Fatalf("%+v", f.sent)
	}
	if _, q, _ := sendState(t, st, KindShield+":sign_in_surge::1"); q != 1 {
		t.Fatalf("quiet column %d", q)
	}
}

// A handled alert is recorded as held for the digest and never sent on its own. This
// runs against the real migrated schema, so migration 0012's CHECK accepts 'digest'.
func TestHandledRowWritesSendStateDigest(t *testing.T) {
	e, f, _, st := rig(t)
	e.ShieldEpisodeWith("allowlist_reverted::1", "ShieldDock: reverted", "d", false, true)
	e.Wait()
	if f.count() != 0 {
		t.Fatalf("a handled alert was sent on its own: %+v", f.sent)
	}
	if s, _, d := sendState(t, st, KindShield+":allowlist_reverted::1"); s != "digest" || d != nil {
		t.Fatalf("send_state %q digested_at %v", s, d)
	}
}

func TestHandledIsNotSentAlone(t *testing.T) {
	e, f, _, st := rig(t)
	handled(e, 3)
	if f.count() != 0 {
		t.Fatalf("sent %d", f.count())
	}
	var n int
	if err := st.R.QueryRow(`SELECT count(*) FROM alerts WHERE send_state = 'digest' AND last_sent_at IS NULL`).Scan(&n); err != nil || n != 3 {
		t.Fatalf("held rows %d %v", n, err)
	}
}

func TestRepeatClearsDigestedAt(t *testing.T) {
	e, _, c, st := rig(t)
	a := Alert{Key: "h:1", Kind: KindShield, Title: "reverted", Handled: true}
	e.Raise(a)
	e.Wait()
	if _, err := e.RunDigest(context.Background()); err != nil {
		t.Fatal(err)
	}
	if _, _, d := sendState(t, st, "h:1"); d == nil {
		t.Fatal("the digest did not mark the row")
	}
	c.add(time.Minute)
	e.Raise(a)
	e.Wait()
	if s, _, d := sendState(t, st, "h:1"); d != nil || s != "digest" {
		t.Fatalf("a repeat must clear digested_at: %q %v", s, d)
	}
}

// Of the 30 slots an hour, 25 are for any message and the last 5 only for loud ones.
func TestFiveSlotsReservedForLoud(t *testing.T) {
	e, _, c, _ := rig(t)
	now := c.Now()
	for i := range HourlyCap - LoudReserve {
		if !e.takeSlot(now, false) {
			t.Fatalf("quiet slot %d refused", i)
		}
	}
	if e.takeSlot(now, false) {
		t.Fatal("a quiet message took a reserved slot")
	}
	for i := range LoudReserve {
		if !e.takeSlot(now, true) {
			t.Fatalf("loud reserved slot %d refused", i)
		}
	}
	if e.takeSlot(now, true) {
		t.Fatal("more than 30 an hour")
	}
	// A quiet flood through raise leaves the reserve to a loud alert.
	e2, f2, _, _ := rig(t)
	for i := range 40 {
		e2.Raise(Alert{Key: fmt.Sprintf("q:%d", i), Kind: KindShield, Title: "q", Quiet: true})
	}
	e2.Raise(Alert{Key: "loud:1", Kind: KindDiskLow, Title: "loud"})
	e2.Wait()
	loud := 0
	for _, m := range f2.sent {
		if m.Kind == KindDiskLow {
			loud++
		}
	}
	if loud != 1 || f2.count() != HourlyCap-LoudReserve+1 {
		t.Fatalf("loud %d, total %d", loud, f2.count())
	}
}

func TestDigestWaitsForResult(t *testing.T) {
	e, f, _, _ := rig(t)
	res, err := e.SendDigest(context.Background(), notify.Message{Title: "d", Text: "x"})
	if err != nil || res != DigestSent {
		t.Fatalf("%v %v", res, err)
	}
	if f.count() != 1 || !f.sent[0].Quiet || f.sent[0].Kind != "digest" {
		t.Fatalf("sent %+v", f.sent)
	}
	f.fail = true
	if res, err := e.SendDigest(context.Background(), notify.Message{Title: "d"}); res != DigestFailed || err == nil {
		t.Fatalf("every channel failed: %v %v", res, err)
	}
	// A caller whose context ends does not hang.
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	e.Close()
	if res, err := e.SendDigest(ctx, notify.Message{}); res != DigestFailed || err == nil {
		t.Fatalf("closed engine: %v %v", res, err)
	}
}

func handled(e *Engine, n int) {
	for i := range n {
		e.Raise(Alert{Key: fmt.Sprintf("h:%d", i), Kind: KindShield, Title: fmt.Sprintf("Reverted %d", i), Handled: true})
	}
	e.Wait()
}

func TestDigestOneMessageCountsNoAddresses(t *testing.T) {
	e, f, _, _ := rig(t)
	handled(e, 60)
	msg, err := e.RunDigest(context.Background())
	if err != nil || !strings.HasPrefix(msg, "Sent: 60 handled") {
		t.Fatalf("%q %v", msg, err)
	}
	if f.count() != 1 {
		t.Fatalf("%d messages, want 1", f.count())
	}
	m := f.sent[0]
	if !m.Quiet || m.Kind != "digest" || !strings.Contains(m.Text, "60 handled") || !strings.Contains(m.Text, "and 10 more") {
		t.Fatalf("%+v", m)
	}
	if n := strings.Count(m.Text, "\nHandled: "); n != 50 {
		t.Fatalf("%d lines, want 50", n)
	}
}

func TestDigestEmptySendsNothing(t *testing.T) {
	e, f, _, st := rig(t)
	msg, err := e.RunDigest(context.Background())
	if err != nil || msg != "Nothing to report." || f.count() != 0 {
		t.Fatalf("%q %v %d", msg, err, f.count())
	}
	var n int
	_ = st.R.QueryRow(`SELECT count(*) FROM meta WHERE key = ?`, MetaDigestLast).Scan(&n)
	if n != 0 {
		t.Fatal("an empty digest wrote alerts_digest_last")
	}
}

func TestDigestMarksOnlyKeptIdsAfterAccept(t *testing.T) {
	e, f, _, st := rig(t)
	handled(e, 2)
	// A row that arrives during the send is not marked by it.
	e.afterSendForTest = func() {
		exec(t, st, `INSERT INTO alerts(key, kind, title, first_at, last_at, count, send_state) VALUES ('late', 'shield', 'late', 1, 1, 1, 'digest')`)
	}
	if _, err := e.RunDigest(context.Background()); err != nil || f.count() != 1 {
		t.Fatalf("%v %d", err, f.count())
	}
	for _, k := range []string{"h:0", "h:1"} {
		if _, _, d := sendState(t, st, k); d == nil {
			t.Errorf("%s not marked", k)
		}
	}
	if _, _, d := sendState(t, st, "late"); d != nil {
		t.Error("a row that arrived during the send was marked")
	}
	var n int
	_ = st.R.QueryRow(`SELECT count(*) FROM meta WHERE key = ?`, MetaDigestLast).Scan(&n)
	if n != 0 {
		t.Fatal("the cursor moved although no resolved row was listed")
	}
	e.afterSendForTest = nil
	if _, err := e.RunDigest(context.Background()); err != nil || f.count() != 2 {
		t.Fatalf("the late row waits for the next digest: %v %d", err, f.count())
	}
}

func TestDigestNoChannelMarksAndSaysSo(t *testing.T) {
	e, f, _, st := rig(t)
	handled(e, 1)
	f.chans = nil
	msg, err := e.RunDigest(context.Background())
	if err != nil || !strings.Contains(msg, "shown in the panel only") || f.count() != 0 {
		t.Fatalf("%q %v", msg, err)
	}
	if _, _, d := sendState(t, st, "h:0"); d == nil {
		t.Fatal("not marked")
	}
}

func TestDigestCapOrFailureMarksNothing(t *testing.T) {
	e, f, c, st := rig(t)
	handled(e, 1)
	// The non-reserved slots are used up.
	for range HourlyCap - LoudReserve {
		e.takeSlot(c.Now(), false)
	}
	msg, err := e.RunDigest(context.Background())
	if err != nil || !strings.Contains(msg, "cap") || f.count() != 0 {
		t.Fatalf("cap: %q %v", msg, err)
	}
	if _, _, d := sendState(t, st, "h:0"); d != nil {
		t.Fatal("marked although nothing was sent")
	}
	c.add(2 * time.Hour)
	f.fail = true
	if _, err := e.RunDigest(context.Background()); err == nil {
		t.Fatal("every channel failed but the task reported success")
	}
	if _, _, d := sendState(t, st, "h:0"); d != nil {
		t.Fatal("marked although every channel failed")
	}
	f.fail = false
	if msg, err := e.RunDigest(context.Background()); err != nil || !strings.HasPrefix(msg, "Sent") {
		t.Fatalf("the next run sends it: %q %v", msg, err)
	}
}

// A crash between the send and the mark leaves the rows unmarked, so the next run sends
// them again: a duplicate is possible, a skipped digest is not.
func TestRestartBetweenSendAndMarkDuplicatesNeverSkips(t *testing.T) {
	e, f, _, st := rig(t)
	handled(e, 1)
	// Simulate the crash by making the mark fail: the digest was sent, the rows stay unmarked.
	exec(t, st, `CREATE TRIGGER no_mark BEFORE UPDATE OF digested_at ON alerts BEGIN SELECT RAISE(ABORT, 'crash'); END`)
	if _, err := e.RunDigest(context.Background()); err == nil || !strings.Contains(err.Error(), "may repeat") {
		t.Fatalf("%v", err)
	}
	if f.count() != 1 {
		t.Fatalf("sent %d", f.count())
	}
	exec(t, st, `DROP TRIGGER no_mark`)
	if _, err := e.RunDigest(context.Background()); err != nil || f.count() != 2 {
		t.Fatalf("the next run must send it again: %v %d", err, f.count())
	}
	if _, _, d := sendState(t, st, "h:0"); d == nil {
		t.Fatal("marked after the successful second send")
	}
}

func TestDigestCarriesResolvedShieldAlerts(t *testing.T) {
	e, f, c, _ := rig(t)
	e.ShieldEpisode("host_check:ssh:1", "ShieldDock: SSH", "d")
	e.Wait()
	c.add(time.Hour)
	e.Resolve(KindShield + ":host_check:ssh:1")
	e.Wait()
	c.add(time.Second) // a row that cleared in the current second waits for the next
	if _, err := e.RunDigest(context.Background()); err != nil {
		t.Fatal(err)
	}
	last := f.sent[len(f.sent)-1]
	if last.Kind != "digest" || !strings.Contains(last.Text, "Resolved: ShieldDock: SSH") {
		t.Fatalf("%+v", last)
	}
	n := f.count()
	if _, err := e.RunDigest(context.Background()); err != nil || f.count() != n {
		t.Fatalf("the same resolved alert was reported twice: %v", err)
	}
}

// An announcement is loud, goes to every enabled channel, waits for the result and uses
// the reserved slots when the quiet ones are gone.
func TestAnnounceIsLoudAndUsesReservedSlot(t *testing.T) {
	e, f, c, st := rig(t)
	for range HourlyCap - LoudReserve {
		e.takeSlot(c.Now(), false)
	}
	if !e.Announce(context.Background(), "Alert channel 'ops' is being removed", "details") {
		t.Fatal("not sent")
	}
	if f.count() != 1 || f.sent[0].Quiet {
		t.Fatalf("%+v", f.sent)
	}
	var n int
	_ = st.R.QueryRow(`SELECT count(*) FROM alerts WHERE key LIKE 'shield:delivery:%' AND send_state = 'sent'`).Scan(&n)
	if n != 1 {
		t.Fatalf("rows %d", n)
	}
	f.fail = true
	if e.Announce(context.Background(), "again", "x") {
		t.Fatal("reported sent although every channel failed")
	}
	var failed int
	_ = st.R.QueryRow(`SELECT count(*) FROM alerts WHERE key LIKE 'shield:delivery:%' AND send_state = 'failed'`).Scan(&failed)
	if failed != 1 {
		t.Fatalf("a failed announcement must be recorded: %d", failed)
	}
}

// A caller waiting for queued work stops waiting when the engine closes: the queue is
// dropped at Close, and its work never runs.
func TestWaitingCallerReleasedByClose(t *testing.T) {
	e, _, _, _ := rig(t)
	started, release := make(chan struct{}), make(chan struct{})
	e.enqueue(func(context.Context) { close(started); <-release })
	<-started
	done := make(chan DigestResult, 1)
	go func() {
		res, _ := e.SendDigest(context.Background(), notify.Message{Title: "d"})
		done <- res
	}()
	time.Sleep(50 * time.Millisecond) // the digest is queued behind the blocked item
	CloseWait = 100 * time.Millisecond
	defer func() { CloseWait = 5 * time.Second }()
	e.Close()
	select {
	case res := <-done:
		if res != DigestFailed {
			t.Fatalf("%v", res)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("a caller was left waiting on work that was dropped")
	}
	close(release)
}
