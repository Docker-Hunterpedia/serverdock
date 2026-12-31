package alerts

import (
	"context"
	"database/sql"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/notify"
)

// Plan 0047 E3: alerts on phones, beside the channels. A push waits until no alert is left
// in the queue, so that mail never waits for a phone; of one alert only the newest waits.
// Push has its own hourly cap and takes no slot of the channels'; like the channels' cap it
// keeps its last places (LoudReserve) from what is not the first word of a loud matter.

// PushHourlyCap is how many alerts an hour are pushed.
const PushHourlyCap = 30

// phoneName is how a push stands in alerts.sent_to and send_error.
const phoneName = "phone"

// Phones delivers to the subscribed devices: *push.Notifier.
type Phones interface {
	// Gets reports whether any device may get an alert of this kind.
	Gets(ctx context.Context, kind string) bool
	// Push sends a to every device that may get it and reports whether at least one push
	// service accepted it. thread is one id for all occurrences of the alert.
	Push(ctx context.Context, a Alert, thread string) bool
}

type phoneJob struct {
	alert Alert
	only  bool // there is no channel: the push's outcome is the alert's
	later bool // not the first of its app's failed deploys: it leaves the reserve alone
}

// SetPhones connects the phones. Without it nothing is pushed.
func (e *Engine) SetPhones(p Phones) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.phones = p
}

func (e *Engine) phoneSender() Phones {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.phones
}

// queuePhone runs on the worker, which takes it when the queue is empty.
func (e *Engine) queuePhone(j phoneJob) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.closed {
		return
	}
	old, waits := e.waiting[j.alert.Key]
	if waits {
		j.later = j.later && old.later // the one it replaces was not sent: its right goes on
	} else {
		if len(e.order) >= maxQueue {
			return
		}
		e.order = append(e.order, j.alert.Key)
	}
	if e.waiting == nil {
		e.waiting = map[string]phoneJob{}
	}
	e.waiting[j.alert.Key] = j
}

// nextPhone takes the oldest waiting push; the caller holds e.mu and len(e.order) > 0.
func (e *Engine) nextPhone() func(context.Context) {
	key := e.order[0]
	e.order = e.order[1:]
	j := e.waiting[key]
	delete(e.waiting, key)
	return func(ctx context.Context) { e.sendPhone(ctx, j) }
}

// takePhoneSlot applies push's own cap.
func (e *Engine) takePhoneSlot(now time.Time, loud bool) bool {
	e.mu.Lock()
	defer e.mu.Unlock()
	cut := now.Add(-time.Hour)
	i := 0
	for i < len(e.pushed) && !e.pushed[i].After(cut) {
		i++
	}
	e.pushed = e.pushed[i:]
	limit := PushHourlyCap
	if !loud {
		limit -= LoudReserve
	}
	if len(e.pushed) >= limit {
		return false
	}
	e.pushed = append(e.pushed, now)
	return true
}

func (e *Engine) sendPhone(ctx context.Context, j phoneJob) {
	a, now := j.alert, e.now()
	phones := e.phoneSender()
	if phones == nil {
		return
	}
	if !e.takePhoneSlot(now, !j.later) {
		if j.only {
			e.suppress(ctx, a.Key)
			e.outcome(ctx, a.Key, SendCapped, nil, nil, 0)
		}
		e.log().Warn("alerts: hourly cap of push messages reached", "kind", a.Kind)
		return
	}
	if !phones.Push(ctx, a, e.thread(a.Key)) {
		if j.only {
			e.outcome(ctx, a.Key, SendFailed, nil, []string{phoneName + ": not delivered"}, 0)
		}
		return
	}
	if j.only {
		e.outcome(ctx, a.Key, SendSent, []string{phoneName}, nil, now.Unix())
	}
	// The write is made also when the context of the send has ended meanwhile.
	err := e.DB.WriteTx(context.WithoutCancel(ctx), func(tx *sql.Tx) error {
		_, err := tx.ExecContext(context.WithoutCancel(ctx), `UPDATE alerts SET push_sent_at = ? WHERE key = ?`, now.Unix(), a.Key)
		return err
	})
	if err != nil {
		e.log().Warn("alerts: the outcome of a push was not recorded", "err", err.Error())
	}
}

// thread is one id for all occurrences of an alert, different on every installation.
func (e *Engine) thread(key string) string { return notify.ThreadID(e.Install + "\x00" + key) }
