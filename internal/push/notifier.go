package push

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"log/slog"
	"maps"
	"net"
	"net/netip"
	"net/url"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/alerts"
	"github.com/Docker-Hunterpedia/serverdock/internal/domains"
	"github.com/Docker-Hunterpedia/serverdock/internal/secretbox"
	"github.com/Docker-Hunterpedia/serverdock/internal/store"
)

const (
	atOnce = 4 // devices sent to at the same time
	// perDevice is shorter than perAlert, so that a service that hangs leaves time for the others.
	perDevice = 5 * time.Second
	// perAlert bounds all devices of one alert together.
	perAlert = 15 * time.Second
	// testsPerMinute is how often one person may send a test.
	testsPerMinute = 3
	// skipFor is how long a push service's host that did not answer in time is left alone.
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
	// PanelHosts are the --panel-host names.
	PanelHosts []string

	mu      sync.Mutex
	skipped map[string]time.Time  // host of a push service: until when
	tests   map[int64][]time.Time // person: the tests of the last minute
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

// devices are those that may get an alert of kind: their owner may see it, and they were made
// on an address the panel still has. Those whose last push arrived come first.
func (n *Notifier) devices(ctx context.Context, kind string) ([]device, error) {
	var panel string
	if err := n.DB.R.QueryRowContext(ctx, `SELECT name FROM domains WHERE kind = 'panel'`).Scan(&panel); err != nil && !errors.Is(err, sql.ErrNoRows) {
		return nil, err
	}
	rows, err := n.DB.R.QueryContext(ctx, `SELECT s.id, s.public_id, s.provider, s.sub_enc, s.show_names, u.scope = 'admin', s.origin
		FROM push_subscriptions s JOIN users u ON u.id = s.user_id AND u.removed_at IS NULL ORDER BY s.last_error IS NOT NULL, s.id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []device
	for rows.Next() {
		var d device
		var origin string
		if err := rows.Scan(&d.id, &d.publicID, &d.provider, &d.sealed, &d.names, &d.admin, &origin); err != nil {
			return nil, err
		}
		if (d.admin || membersGet(kind)) && n.stillAnAddress(origin, panel) {
			out = append(out, d)
		}
	}
	return out, rows.Err()
}

// stillAnAddress is the API's Host allowlist applied to the address a subscription was made on:
// an IP address, localhost, a --panel-host name or the panel's domain. A name the panel has left
// can be given to an app, which would then own the browser's service worker.
func (n *Notifier) stillAnAddress(origin, panel string) bool {
	host := strings.TrimPrefix(origin, "https://")
	if h, _, err := net.SplitHostPort(host); err == nil {
		host = h
	}
	host = strings.TrimSuffix(strings.Trim(host, "[]"), ".")
	if _, err := netip.ParseAddr(host); err == nil || host == "localhost" || (panel != "" && host == panel) {
		return true
	}
	return slices.ContainsFunc(n.PanelHosts, func(h string) bool {
		if name, err := domains.ParseName(h); err == nil && name.ASCII == host {
			return true
		}
		return strings.EqualFold(strings.TrimSuffix(h, "."), host)
	})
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
	sender := n.Sender.prepared(ctx)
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
			outcomes[i] = n.one(ctx, sender, key, d, thread, body, false)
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

// skip reports whether a host that did not answer in time is still left alone.
func (n *Notifier) skip(host string) bool {
	n.mu.Lock()
	defer n.mu.Unlock()
	return n.now().Before(n.skipped[host])
}

func (n *Notifier) leaveAlone(host string) {
	n.mu.Lock()
	defer n.mu.Unlock()
	if n.skipped == nil {
		n.skipped = map[string]time.Time{}
	}
	maps.DeleteFunc(n.skipped, func(_ string, until time.Time) bool { return !n.now().Before(until) })
	n.skipped[host] = n.now().Add(skipFor)
}

// one sends to one device. A test is a person's own try: it neither honours nor sets the skip,
// so that nobody can silence others' devices with it.
func (n *Notifier) one(ctx context.Context, sender *Sender, key *Key, d device, thread, body string, test bool) Outcome {
	// Not tried when the alert's time is over: that says nothing about the service.
	if ctx.Err() != nil {
		return Unreachable
	}
	var sub Subscription
	plain, err := n.Box.Open(SubAAD(d.publicID), d.sealed)
	if err != nil || json.Unmarshal(plain, &sub) != nil {
		return Refused
	}
	var host string
	if u, err := url.Parse(sub.Endpoint); err == nil {
		host = strings.ToLower(u.Hostname())
	}
	if !test && n.skip(host) {
		return Unreachable
	}
	topic := Topic(thread, d.publicID)
	payload, err := json.Marshal(map[string]string{"body": clip(body, 200), "tag": topic})
	if err != nil {
		return Refused
	}
	sctx, cancel := context.WithTimeout(ctx, perDevice)
	defer cancel()
	o := sender.Send(sctx, key, sub, topic, payload)
	if o == TimedOut && !test {
		n.leaveAlone(host)
	}
	return o
}

// mayTest counts a person's tests of the last minute.
func (n *Notifier) mayTest(userID int64) bool {
	n.mu.Lock()
	defer n.mu.Unlock()
	now := n.now()
	recent := slices.DeleteFunc(n.tests[userID], func(t time.Time) bool { return now.Sub(t) >= time.Minute })
	if len(recent) >= testsPerMinute {
		n.tests[userID] = recent
		return false
	}
	if n.tests == nil {
		n.tests = map[int64][]time.Time{}
	}
	n.tests[userID] = append(recent, now)
	return true
}

// Test sends the test message to one device of a person and records what became of it.
// It reports false when the person has no such device.
func (n *Notifier) Test(ctx context.Context, userID int64, publicID string) (Outcome, bool, error) {
	var d device
	err := n.DB.R.QueryRowContext(ctx, `SELECT id, public_id, provider, sub_enc FROM push_subscriptions WHERE public_id = ? AND user_id = ?`, publicID, userID).
		Scan(&d.id, &d.publicID, &d.provider, &d.sealed)
	if errors.Is(err, sql.ErrNoRows) {
		return "", false, nil
	}
	if err != nil {
		return "", false, err
	}
	key, err := n.Keys.Get(ctx)
	if err != nil {
		return "", true, err
	}
	ctx, cancel := context.WithTimeout(ctx, perAlert)
	defer cancel()
	o := n.one(ctx, n.Sender.prepared(ctx), key, d, "test", "This is a test from ServerDock.", true)
	n.record(context.WithoutCancel(ctx), []device{d}, []Outcome{o})
	if o == TimedOut {
		o = Unreachable
	}
	return o, true, nil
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
