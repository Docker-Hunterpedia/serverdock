// Package shield is ShieldDock's Phase 1 part (plan 0015 P1-1 to P1-3, ADR 0019): the
// host checks the panel shows, the panel IP allowlist with its confirm-or-revert window
// and console reset, and the alert sources with "one alert per episode". It adds no
// timer and no goroutine that waits while the server is idle.
package shield

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"log/slog"
	"sort"
	"sync"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/agent"
	"github.com/Docker-Hunterpedia/serverdock/internal/audit"
	"github.com/Docker-Hunterpedia/serverdock/internal/redact"
	"github.com/Docker-Hunterpedia/serverdock/internal/store"
)

// Alert sources (plan 0015 D11). The later ones (deadman revert, ban storm, blind
// started, table full, add-on stopped, never-block out of sync) arrive with Phases 2
// and 3.
const (
	SourceHostCheck         = "host_check"
	SourceSignInSurge       = "sign_in_surge"
	SourceAllowlistReverted = "allowlist_reverted"
	SourceAllowlistReset    = "allowlist_reset"
	// SourceProtectionWeakened: a change made protection weaker (plan 0018 N-1).
	SourceProtectionWeakened = "protection_weakened"
)

// EpisodeQuiet is how long a source must stay good before its episode closes.
const EpisodeQuiet = time.Hour

// MetaEpisodes is the meta key that holds the open episodes (JSON). A meta row instead
// of a table keeps this track free of a schema migration; the set is small and bounded.
const MetaEpisodes = "shield_episodes"

const (
	maxEpisodes   = 64
	maxTitleRunes = 160
)

// Episode is one open stretch of trouble from one source and key.
type Episode struct {
	Source   string    `json:"source"`
	Key      string    `json:"key"`
	Title    string    `json:"title"`
	OpenedAt time.Time `json:"opened_at"`
	LastBad  time.Time `json:"last_bad"`
	// Event episodes come from one-off events (the allowlist reverted or reset): they
	// close an hour after the last event. The others close after an hour of good
	// observations.
	Event bool `json:"event,omitempty"`
	// Quiet marks an episode known not to need action at once. The zero value, and a
	// stored episode without the field, is loud (plan 0018 E5).
	Quiet     bool      `json:"quiet,omitempty"`
	GoodSince time.Time `json:"-"` // in memory only: a restart restarts the quiet hour
}

// Transition is what a notifier hears: an episode opened or closed.
type Transition struct {
	Episode Episode
	Opened  bool
	At      time.Time
	// Escalated: the episode was open and quiet, and a louder event turned it loud. The
	// notifier sends one loud notification under its own key.
	Escalated bool
}

// Notifier delivers alerts. Notification channels are M8's (plan 0011); until they
// exist the notifier is nil and an episode shows on the Overview and in the audit log.
type Notifier func(ctx context.Context, t Transition)

// Episodes keeps the open episodes. Its writes happen only on a transition: an episode
// opening or closing writes one meta row and an audit pair; a steady state writes nothing.
type Episodes struct {
	st     *store.Store
	audit  audit.Appender
	log    *slog.Logger
	now    func() time.Time
	notify Notifier

	mu   sync.Mutex
	open map[string]*Episode
}

// EpisodesDeps are what NewEpisodes needs. Store and Audit may be nil in tests that
// only look at the transitions.
type EpisodesDeps struct {
	Store  *store.Store
	Audit  audit.Appender
	Log    *slog.Logger
	Now    func() time.Time
	Notify Notifier
}

// NewEpisodes loads the open episodes from the store. A row it cannot read is dropped
// with a warning: episodes are a courtesy, never a gate.
func NewEpisodes(ctx context.Context, d EpisodesDeps) *Episodes {
	if d.Now == nil {
		d.Now = time.Now
	}
	if d.Log == nil {
		d.Log = slog.New(slog.DiscardHandler)
	}
	e := &Episodes{st: d.Store, audit: d.Audit, log: d.Log, now: d.Now, notify: d.Notify, open: map[string]*Episode{}}
	if d.Store == nil {
		return e
	}
	var raw string
	err := d.Store.R.QueryRowContext(ctx, `SELECT value FROM meta WHERE key = ?`, MetaEpisodes).Scan(&raw)
	if err != nil {
		if !errors.Is(err, sql.ErrNoRows) {
			d.Log.Warn("shield: could not read the open alert episodes", "err", err.Error())
		}
		return e
	}
	list, ok := ParseEpisodes(raw)
	if !ok {
		d.Log.Warn("shield: the stored alert episodes are not valid; starting with none")
		return e
	}
	for i := range list {
		ep := list[i]
		e.open[epKey(ep.Source, ep.Key)] = &ep
	}
	return e
}

// ParseEpisodes decodes the stored open episodes (meta shield_episodes), tolerantly: a
// field it does not know is ignored, a missing "quiet" means loud, titles are cleaned
// and at most maxEpisodes are kept. ok is false when raw is not valid JSON.
func ParseEpisodes(raw string) (list []Episode, ok bool) {
	var in []Episode
	if json.Unmarshal([]byte(raw), &in) != nil {
		return nil, false
	}
	for _, ep := range in {
		if len(list) >= maxEpisodes {
			break
		}
		ep.Title = agent.CleanText(ep.Title, maxTitleRunes)
		list = append(list, ep)
	}
	return list, true
}

func epKey(source, key string) string { return source + "\x00" + key }

// Observe records a state source's current state: bad opens an episode (once), good
// for a full quiet hour closes it.
func (e *Episodes) Observe(ctx context.Context, source, key, title string, bad bool) {
	e.observe(ctx, source, key, title, bad, false, false)
}

// ObserveQuiet is Observe for a source known not to need action at once.
func (e *Episodes) ObserveQuiet(ctx context.Context, source, key, title string, bad bool) {
	e.observe(ctx, source, key, title, bad, false, true)
}

// Event records a one-off event: it opens an episode, or keeps an open one open. It is
// loud: an alert says so unless the caller chooses EventQuiet.
func (e *Episodes) Event(ctx context.Context, source, key, title string) {
	e.observe(ctx, source, key, title, true, true, false)
}

// EventQuiet is Event for an event known not to need action at once.
func (e *Episodes) EventQuiet(ctx context.Context, source, key, title string) {
	e.observe(ctx, source, key, title, true, true, true)
}

// observe records one observation. A louder bad observation than the open episode turns
// the episode loud and reports it as an escalation, so a quiet episode can never
// swallow a later loud event (plan 0018 E5).
func (e *Episodes) observe(ctx context.Context, source, key, title string, bad, event, quiet bool) {
	now := e.now()
	k := epKey(source, key)
	var tr *Transition
	e.mu.Lock()
	ep := e.open[k]
	switch {
	case bad && ep == nil:
		if len(e.open) >= maxEpisodes {
			e.mu.Unlock()
			e.log.Warn("shield: too many open alert episodes; this one is not recorded", "source", source)
			return
		}
		ep = &Episode{Source: source, Key: agent.CleanText(key, 64), Title: agent.CleanText(title, maxTitleRunes), OpenedAt: now, LastBad: now, Event: event, Quiet: bad && quiet}
		e.open[k] = ep
		tr = &Transition{Episode: *ep, Opened: true, At: now}
	case bad:
		ep.LastBad, ep.GoodSince = now, time.Time{}
		if ep.Quiet && !quiet {
			ep.Quiet = false
			ep.Title = agent.CleanText(title, maxTitleRunes)
			tr = &Transition{Episode: *ep, Escalated: true, At: now}
		}
	case ep != nil && !ep.Event:
		if ep.GoodSince.IsZero() {
			ep.GoodSince = now
		}
		if now.Sub(ep.GoodSince) >= EpisodeQuiet {
			delete(e.open, k)
			tr = &Transition{Episode: *ep, Opened: false, At: now}
		}
	}
	snapshot := e.snapshotLocked()
	e.mu.Unlock()
	if tr != nil {
		e.record(ctx, *tr, snapshot)
	}
}

// Sweep closes event episodes that have been quiet for an hour. It runs when somebody
// looks (shield.status) or when a new event arrives: there is no timer.
func (e *Episodes) Sweep(ctx context.Context) {
	now := e.now()
	var closed []Transition
	e.mu.Lock()
	for k, ep := range e.open {
		if ep.Event && now.Sub(ep.LastBad) >= EpisodeQuiet {
			delete(e.open, k)
			closed = append(closed, Transition{Episode: *ep, At: now})
		}
	}
	snapshot := e.snapshotLocked()
	e.mu.Unlock()
	for i, tr := range closed {
		if i == len(closed)-1 {
			e.record(ctx, tr, snapshot)
		} else {
			e.record(ctx, tr, nil)
		}
	}
}

// Open lists the open episodes, oldest first.
func (e *Episodes) Open() []Episode {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.snapshotLocked()
}

func (e *Episodes) snapshotLocked() []Episode {
	out := make([]Episode, 0, len(e.open))
	for _, ep := range e.open {
		out = append(out, *ep)
	}
	sort.Slice(out, func(i, j int) bool {
		if !out[i].OpenedAt.Equal(out[j].OpenedAt) {
			return out[i].OpenedAt.Before(out[j].OpenedAt)
		}
		return epKey(out[i].Source, out[i].Key) < epKey(out[j].Source, out[j].Key)
	})
	return out
}

// record persists the open set (when given), writes the audit pair and tells the
// notifier. A failure is logged: the transition already happened in memory.
func (e *Episodes) record(ctx context.Context, tr Transition, snapshot []Episode) {
	ctx = context.WithoutCancel(ctx)
	if e.st != nil && snapshot != nil {
		b, _ := json.Marshal(snapshot)
		err := e.st.WriteTx(ctx, func(tx *sql.Tx) error {
			_, err := tx.ExecContext(ctx, `INSERT INTO meta(key, value) VALUES (?, ?) ON CONFLICT(key) DO UPDATE SET value = excluded.value`, MetaEpisodes, string(b))
			return err
		})
		if err != nil {
			e.log.Warn("shield: could not store the open alert episodes", "err", err.Error())
		}
	}
	if e.audit != nil {
		action := "shield.alert_closed"
		switch {
		case tr.Opened:
			action = "shield.alert_opened"
		case tr.Escalated:
			action = "shield.alert_escalated"
		}
		args, _ := json.Marshal(map[string]any{"source": tr.Episode.Source, "key": tr.Episode.Key, "title": tr.Episode.Title})
		_, err := audit.Execute(ctx, e.audit, e.log, redact.New(), audit.Entry{
			ActorKind: "system", ActorID: "shield", Action: action, Target: tr.Episode.Source, Risk: "read", ArgsJSON: string(args),
		}, func(context.Context) (struct{}, error) { return struct{}{}, nil })
		if err != nil {
			e.log.Warn("shield: could not write the alert audit rows", "source", tr.Episode.Source)
		}
	}
	if e.notify != nil {
		e.notify(ctx, tr)
	}
}

// SurgeThreshold and SurgeWindow define a sign-in failure surge (plan 0015 D11).
const (
	SurgeThreshold = 50
	SurgeWindow    = 10 * time.Minute
)

// Surge counts failed sign-ins in a ring of ten one-minute buckets (80 bytes). The ring
// moves forward lazily when it is touched: there is no ticker.
type Surge struct {
	mu      sync.Mutex
	buckets [10]uint32
	minute  int64 // the minute the newest bucket counts
}

func (s *Surge) advance(now time.Time) {
	m := now.Unix() / 60
	if s.minute == 0 || m-s.minute >= int64(len(s.buckets)) {
		s.buckets = [10]uint32{}
		s.minute = m
		return
	}
	for s.minute < m {
		s.minute++
		s.buckets[s.minute%int64(len(s.buckets))] = 0
	}
}

func (s *Surge) sum() int {
	n := 0
	for _, b := range s.buckets {
		n += int(b)
	}
	return n
}

// Add counts one failure and returns the count over the last ten minutes.
func (s *Surge) Add(now time.Time) int {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.advance(now)
	s.buckets[s.minute%int64(len(s.buckets))]++
	return s.sum()
}

// Count is the number of failures over the last ten minutes.
func (s *Surge) Count(now time.Time) int {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.advance(now)
	return s.sum()
}
