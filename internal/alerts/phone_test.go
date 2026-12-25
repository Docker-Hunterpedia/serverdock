package alerts

import (
	"context"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/notify"
	"github.com/Docker-Hunterpedia/serverdock/internal/store"
)

// fakePhones stands for the devices. log, when set, takes the order of pushes and mails.
type fakePhones struct {
	mu     sync.Mutex
	fail   bool
	none   bool // no device may get this alert
	pushed []string
	onPush func(Alert)
}

func (p *fakePhones) Gets(context.Context, string) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	return !p.none
}
func (p *fakePhones) Push(_ context.Context, a Alert, thread string) bool {
	if p.onPush != nil {
		p.onPush(a)
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	p.pushed = append(p.pushed, a.Key)
	return !p.fail && thread != ""
}
func (p *fakePhones) count() int { p.mu.Lock(); defer p.mu.Unlock(); return len(p.pushed) }

type delivery struct {
	state, sentTo, sendErr string
	sent, pushed           bool
}

func delivered(t *testing.T, st *store.Store, key string) delivery {
	t.Helper()
	var d delivery
	var state, to, errText *string
	var sent, pushed *int64
	if err := st.R.QueryRow(`SELECT send_state, sent_to, send_error, last_sent_at, push_sent_at FROM alerts WHERE key = ?`, key).Scan(&state, &to, &errText, &sent, &pushed); err != nil {
		t.Fatal(err)
	}
	for p, v := range map[*string]*string{&d.state: state, &d.sentTo: to, &d.sendErr: errText} {
		if v != nil {
			*p = *v
		}
	}
	d.sent, d.pushed = sent != nil, pushed != nil
	return d
}

func phoneRig(t *testing.T, channel bool) (*Engine, *fakeSender, *fakePhones, *clock, *store.Store) {
	t.Helper()
	e, f, c, st := rig(t)
	if !channel {
		f.chans = nil
	}
	p := &fakePhones{}
	e.SetPhones(p)
	return e, f, p, c, st
}

var down = Alert{Key: "disk_low:1", Kind: KindDiskLow, Title: "Disk low", Detail: "x"}

func raise(e *Engine, a Alert) { e.Raise(a); e.Wait() }

// Each row of plan 0047's delivery table, and the occurrence after it.
func TestTheDeliveryTable(t *testing.T) {
	later := DedupeWindow + time.Minute
	for name, tc := range map[string]struct {
		channel, mailFails, pushFails bool
		first                         delivery
		mails, pushes                 int // after the second occurrence
	}{
		"only push, accepted":           {first: delivery{state: SendSent, sentTo: "phone", sent: true, pushed: true}, pushes: 1},
		"only push, failed":             {pushFails: true, first: delivery{state: SendFailed, sendErr: "phone: not delivered"}, pushes: 2},
		"both accepted":                 {channel: true, first: delivery{state: SendSent, sentTo: "ops", sent: true, pushed: true}, mails: 1, pushes: 1},
		"mail accepted, push failed":    {channel: true, pushFails: true, first: delivery{state: SendSent, sentTo: "ops", sent: true}, mails: 1, pushes: 2},
		"push accepted, channel failed": {channel: true, mailFails: true, first: delivery{state: SendFailed, sendErr: "ops: down", pushed: true}, mails: 2, pushes: 1},
		"all failed":                    {channel: true, mailFails: true, pushFails: true, first: delivery{state: SendFailed, sendErr: "ops: down"}, mails: 2, pushes: 2},
	} {
		e, f, p, c, st := phoneRig(t, tc.channel)
		f.fail, p.fail = tc.mailFails, tc.pushFails
		tries := 0
		counting := &countingSender{Sender: f, n: &tries}
		e.Sender = counting
		raise(e, down)
		if got := delivered(t, st, down.Key); got != tc.first {
			t.Errorf("%s: %+v, want %+v", name, got, tc.first)
		}
		c.add(later)
		raise(e, down)
		mails := tries
		if mails != tc.mails || p.count() != tc.pushes {
			t.Errorf("%s, the next occurrence: %d mails and %d pushes, want %d and %d", name, mails, p.count(), tc.mails, tc.pushes)
		}
	}
}

type countingSender struct {
	Sender
	n *int
}

func (s *countingSender) SendTo(ctx context.Context, c notify.Channel, m notify.Message) error {
	*s.n++
	return s.Sender.SendTo(ctx, c, m)
}

func TestNoDeviceForTheAlertIsNoPush(t *testing.T) {
	e, _, p, _, st := phoneRig(t, false)
	p.none = true
	raise(e, down)
	if got := delivered(t, st, down.Key); got.state != SendNoChannels || p.count() != 0 {
		t.Fatalf("%+v %d", got, p.count())
	}
}

func TestOnlyLoudAlertsArePushed(t *testing.T) {
	e, _, p, _, _ := phoneRig(t, true)
	quiet := down
	quiet.Key, quiet.Quiet = "quiet", true
	every := down
	every.Key, every.Every = "every", true
	handled := down
	handled.Key, handled.Handled = "handled", true
	for _, a := range []Alert{quiet, every, handled} {
		raise(e, a)
	}
	if p.count() != 0 {
		t.Fatal(p.pushed)
	}
}

func TestPushHasItsOwnCapAndTakesNoMailSlot(t *testing.T) {
	// Only push: beyond its cap the alert is "capped", and pushed when there is room again.
	e, _, p, c, st := phoneRig(t, false)
	for i := range PushHourlyCap + 1 {
		a := down
		a.Key = fmt.Sprintf("k%d", i)
		raise(e, a)
	}
	last := fmt.Sprintf("k%d", PushHourlyCap)
	if got := delivered(t, st, last); got.state != SendCapped || got.pushed || p.count() != PushHourlyCap {
		t.Fatalf("%+v %d", got, p.count())
	}
	c.add(time.Hour + time.Minute)
	again := down
	again.Key = last
	raise(e, again)
	if got := delivered(t, st, last); got.state != SendSent || !got.pushed {
		t.Fatalf("%+v", got)
	}
	// Mail works, push is down, one app flaps: another app's mail still goes out.
	e, f, p, c, _ := phoneRig(t, true)
	p.fail = true
	for range 40 {
		raise(e, down)
		c.add(time.Minute)
	}
	other := down
	other.Key = "disk_low:2"
	raise(e, other)
	if f.count() != 2 {
		t.Fatalf("%d mails, want the flapping one's and the other's", f.count())
	}
}

// A push that hangs delays no mail that is already queued: phones come after the queue.
func TestMailDoesNotWaitForAPhone(t *testing.T) {
	e, f, p, _, _ := phoneRig(t, true)
	var mailsAtFirstPush int
	var once sync.Once
	p.onPush = func(Alert) { once.Do(func() { mailsAtFirstPush = f.count() }) }
	release := make(chan struct{})
	e.enqueue(func(context.Context) { <-release }) // so that all twenty are queued together
	for i := range 20 {
		a := down
		a.Key = fmt.Sprintf("k%d", i)
		e.Raise(a)
	}
	close(release)
	e.Wait()
	if mailsAtFirstPush != 20 || p.count() != 20 {
		t.Fatalf("%d mails before the first push, %d pushes", mailsAtFirstPush, p.count())
	}
}

// Of one alert only the newest push waits.
func TestOnePushPerAlertWaits(t *testing.T) {
	e, _, p, _, _ := phoneRig(t, false)
	var got []string
	p.onPush = func(a Alert) { got = append(got, a.Detail) }
	release := make(chan struct{})
	e.enqueue(func(context.Context) { <-release })
	for _, detail := range []string{"first", "second"} {
		a := down
		a.Every, a.Event, a.Detail = false, true, detail
		e.Raise(a)
	}
	close(release)
	e.Wait()
	if len(got) != 1 || got[0] != "second" {
		t.Fatal(got)
	}
}

// A new record of an alert is due for the phones again.
func TestRecordForgetsThePush(t *testing.T) {
	e, _, _, c, st := phoneRig(t, false)
	raise(e, down)
	tx, err := st.W.Begin()
	if err != nil {
		t.Fatal(err)
	}
	if err := Record(context.Background(), tx, down, c.Now()); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	if got := delivered(t, st, down.Key); got.pushed {
		t.Fatal(got)
	}
}
