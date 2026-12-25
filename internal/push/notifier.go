package push

import (
	"context"
	"database/sql"
	"encoding/json"
	"log/slog"
	"sync"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/alerts"
	"github.com/Docker-Hunterpedia/serverdock/internal/secretbox"
	"github.com/Docker-Hunterpedia/serverdock/internal/store"
)

const (
	atOnce = 4 // devices sent to at the same time
	// perAlert bounds all devices of one alert together.
	perAlert = 15 * time.Second
	// skipFor is how long a push service that did not answer in time is left alone.
	skipFor = 5 * time.Minute
)

// SubAAD is what a subscription's sealed value is bound to.
func SubAAD(publicID string) string { return "push_subscriptions/" + publicID + "/sub_enc" }

// Notifier delivers alerts to the subscribed devices; it is the engine's alerts.Phones.
// It holds no goroutine and no timer.
type Notifier struct {
	DB     *store.Store
	Box    *secretbox.Box
	Keys   *Keys
	Sender *Sender
	Log    *slog.Logger
	Now    func() time.Time

	mu      sync.Mutex
	skipped map[string]time.Time // provider: until when
}

var _ alerts.Phones = (*Notifier)(nil)

func (n *Notifier) now() time.Time {
	if n.Now != nil {
		return n.Now()
	}
	return time.Now()
}

func (n *Notifier) log() *slog.Logger {
	if n.Log == nil {
		return slog.New(slog.DiscardHandler)
	}
	return n.Log
}

// device is a subscription with its owner's role. It is never logged.
type device struct {
	id, publicID, provider string
	sealed                 []byte
	names, admin           bool
}

// devices are those that may get an alert of kind.
func (n *Notifier) devices(ctx context.Context, kind string) ([]device, error) {
	rows, err := n.DB.R.QueryContext(ctx, `SELECT s.id, s.public_id, s.provider, s.sub_enc, s.show_names, u.scope = 'admin'
		FROM push_subscriptions s JOIN users u ON u.id = s.user_id ORDER BY s.id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []device
	for rows.Next() {
		var d device
		if err := rows.Scan(&d.id, &d.publicID, &d.provider, &d.sealed, &d.names, &d.admin); err != nil {
			return nil, err
		}
		if d.admin || membersGet(kind) {
			out = append(out, d)
		}
	}
	return out, rows.Err()
}

// Gets implements alerts.Phones.
func (n *Notifier) Gets(ctx context.Context, kind string) bool {
	if _, _, ok := text(kind); !ok {
		return false
	}
	d, err := n.devices(ctx, kind)
	if err != nil {
		n.log().Warn("push: the devices could not be read", "err", err.Error())
	}
	return len(d) > 0
}

// Push implements alerts.Phones: each device once, no second try.
func (n *Notifier) Push(ctx context.Context, a alerts.Alert, thread string) bool {
	sentence, lead, ok := text(a.Kind)
	if !ok {
		return false
	}
	devices, err := n.devices(ctx, a.Kind)
	if err != nil || len(devices) == 0 {
		return false
	}
	key, err := n.Keys.Get(ctx)
	if err != nil {
		n.log().Warn("push: not sent", "err", err.Error()) // a fixed text or the database's
		return false
	}
	ctx, cancel := context.WithTimeout(ctx, perAlert)
	defer cancel()
	outcomes := make([]Outcome, len(devices))
	slots := make(chan struct{}, atOnce)
	var wg sync.WaitGroup
	for i, d := range devices {
		slots <- struct{}{}
		wg.Add(1)
		go func() {
			defer func() { <-slots; wg.Done() }()
			body := sentence
			if d.names && lead != "" && a.ServiceRef != "" {
				body = lead + a.ServiceRef
			}
			outcomes[i] = n.one(ctx, key, d, thread, body)
		}()
	}
	wg.Wait()
	n.record(context.WithoutCancel(ctx), devices, outcomes)
	for _, o := range outcomes {
		if o == Accepted {
			return true
		}
	}
	return false
}

func (n *Notifier) one(ctx context.Context, key *Key, d device, thread, body string) Outcome {
	n.mu.Lock()
	skip := n.now().Before(n.skipped[d.provider])
	n.mu.Unlock()
	// Also not tried when the alert's time is over: that says nothing about the service.
	if skip || ctx.Err() != nil {
		return Unreachable
	}
	var sub Subscription
	plain, err := n.Box.Open(SubAAD(d.publicID), d.sealed)
	if err != nil || json.Unmarshal(plain, &sub) != nil {
		return Refused
	}
	topic := Topic(thread, d.publicID)
	payload, err := json.Marshal(map[string]string{"body": clip(body, 200), "tag": topic})
	if err != nil {
		return Refused
	}
	o := n.Sender.Send(ctx, key, sub, topic, payload)
	if o == TimedOut {
		n.mu.Lock()
		if n.skipped == nil {
			n.skipped = map[string]time.Time{}
		}
		n.skipped[d.provider] = n.now().Add(skipFor)
		n.mu.Unlock()
	}
	return o
}

// record writes what became of each push on its device; one that is over is deleted.
func (n *Notifier) record(ctx context.Context, devices []device, outcomes []Outcome) {
	now := n.now().Unix()
	err := n.DB.WriteTx(ctx, func(tx *sql.Tx) error {
		for i, d := range devices {
			var err error
			switch o := outcomes[i]; o {
			case Accepted:
				_, err = tx.ExecContext(ctx, `UPDATE push_subscriptions SET last_ok_at = ?, last_error = NULL, last_error_at = NULL, failing_since = NULL WHERE id = ?`, now, d.id)
			case Gone:
				_, err = tx.ExecContext(ctx, `DELETE FROM push_subscriptions WHERE id = ?`, d.id)
			default:
				if o == TimedOut {
					o = Unreachable
				}
				_, err = tx.ExecContext(ctx, `UPDATE push_subscriptions SET last_error = ?, last_error_at = ?, failing_since = ifnull(failing_since, ?) WHERE id = ?`, string(o), now, now, d.id)
			}
			if err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		n.log().Warn("push: what became of a push was not recorded", "err", err.Error())
	}
}

// clip cuts s to at most n bytes on a character boundary.
func clip(s string, n int) string {
	if len(s) <= n {
		return s
	}
	for n > 0 && s[n]&0xc0 == 0x80 {
		n--
	}
	return s[:n]
}
