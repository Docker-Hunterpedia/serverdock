package cfanalytics

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/netip"
	"slices"
	"strings"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/cloudflare"
)

// The fixed limits. Cloudflare allows 300 GraphQL queries in 5 minutes per user
// (developers.cloudflare.com/analytics/graphql-api/limits/).
const (
	PerMinute = 20
	Quiet     = 5 * time.Minute // after Cloudflare said "too many"
	MaxEvents = 100
	// fewEvents is asked for when the answer to MaxEvents is longer than can be read: paths
	// are a visitor's, and long ones must not blind the lookup.
	fewEvents = 10
	// limitsTTL is how long the zone's limits are believed.
	limitsTTL = 24 * time.Hour
	// margin keeps a range clear of "older than", with the two clocks a little apart.
	margin = time.Minute
	// DefaultRange is looked at when no time is given.
	DefaultRange = 24 * time.Hour
)

// The kinds of lookup.
const (
	KindRay     = "ray"     // Value: a Ray ID, with or without "-XXX"
	KindAddress = "address" // Value: a visitor's IP address
	KindBlocked = "blocked" // Value: a domain
)

// The words that belong beside an answer.
const (
	// Sampled goes beside every answer (developers.cloudflare.com/fundamentals/reference/cloudflare-ray-id/).
	Sampled = "Sampled by Cloudflare."
	// Scope says what these events are (developers.cloudflare.com/waf/analytics/security-events/).
	Scope = "Only requests that a Cloudflare security product acted on or flagged have an event. This is not a log of all requests."
	// NoneForRay is what an empty Ray ID lookup means. The screen links the request log.
	NoneForRay = "Cloudflare has no security event for this Ray ID in that time (the last 24 hours when no time is given). That does not prove that the request reached your server."
	// None is the same for an address or a domain.
	None = "Cloudflare has no security event for this in that time (the last 24 hours when no time is given). That does not prove that no request was made."
)

// blockedActions are the actions that stop a visitor, at least until a check is passed. The
// action names are those of
// developers.cloudflare.com/logs/logpush/logpush-job/datasets/zone/firewall_events/. The
// dashboard writes "managed_challenge" where Logpush writes "managedchallenge", and which one
// this dataset uses is NOT CONFIRMED: a name it does not have matches nothing, so both are asked.
var blockedActions = []string{"block", "challenge", "jschallenge", "managedchallenge", "managed_challenge", "connectionclose"}

// The failures of this package; Cloudflare's own are the kinds of internal/cloudflare. No
// message holds anything Cloudflare or a visitor wrote.
var (
	ErrNoZone       = errors.New("there is no such Cloudflare zone here")
	ErrNoToken      = errors.New("this zone has no token; enter it again")
	ErrTooManyZones = errors.New("8 Cloudflare zones can be set up for lookups")
	ErrNotEnabled   = errors.New("Cloudflare does not give security events for this zone to this token; its plan or the token's permission does not include them")
	ErrRange        = errors.New("Cloudflare does not keep events that far back for this zone, or not for so long a time at once")
	ErrNoRayField   = errors.New("Cloudflare does not offer a search by Ray ID for this zone; search by the address around that time")
)

// InputError is a refused input: the field and ServerDock's words.
type InputError struct{ Field, Why string }

func (e *InputError) Error() string { return e.Field + ": " + e.Why }

// Limits is the zone's settings node for the dataset
// (developers.cloudflare.com/analytics/graphql-api/features/discovery/settings/). The names
// are Cloudflare's; times are in seconds.
type Limits struct {
	Enabled           bool     `json:"enabled"`
	MaxDuration       int64    `json:"maxDuration"`
	MaxNumberOfFields int      `json:"maxNumberOfFields"`
	MaxPageSize       int      `json:"maxPageSize"`
	NotOlderThan      int64    `json:"notOlderThan"`
	AvailableFields   []string `json:"availableFields"`
}

// RaySearch reports whether a lookup by Ray ID can be offered.
func (l Limits) RaySearch() bool { return slices.Contains(l.AvailableFields, fieldRay) }

// Query is one lookup. A zero From or To means the last DefaultRange up to now.
type Query struct {
	Kind, Value string
	From, To    time.Time
}

// Result is the answer to a lookup: always a list, because a Ray ID is not certain to be
// unique and one request has one event per rule that matched.
type Result struct {
	Events []Event `json:"events"`
	// From and To are what was really asked. Cut: shorter than what the person asked for,
	// because of the zone's limits.
	From time.Time `json:"from"`
	To   time.Time `json:"to"`
	Cut  bool      `json:"cut"`
	// More: there may be older events. The list is full, or it was cut to 10 because the
	// whole answer was too long to read.
	More bool `json:"more"`
}

// filter checks the value and makes the dataset filter of q, without the times, and the test
// every event must then pass.
func (q Query) filter() (map[string]any, func(Event) bool, error) {
	bad := func(why string) (map[string]any, func(Event) bool, error) {
		return nil, nil, &InputError{"value", why}
	}
	switch q.Kind {
	case KindRay:
		id, ok := rayID(q.Value)
		if !ok {
			return bad("a Ray ID has 16 characters, 0-9 and a-f, with or without -XXX")
		}
		return map[string]any{fieldRay: id}, func(e Event) bool { return e.Ray == id }, nil
	case KindAddress:
		a, err := netip.ParseAddr(strings.TrimSpace(q.Value))
		if err != nil || a.Zone() != "" {
			return bad("not an IP address")
		}
		want := a.Unmap().String()
		return map[string]any{"clientIP": want}, func(e Event) bool { return e.Address == want }, nil
	case KindBlocked:
		d := strings.TrimSuffix(strings.ToLower(strings.TrimSpace(q.Value)), ".")
		if !domain(d) {
			return bad("not a domain name")
		}
		return map[string]any{"clientRequestHTTPHost": d, "action_in": blockedActions},
			func(e Event) bool { return strings.EqualFold(e.Host, d) }, nil
	}
	return nil, nil, &InputError{"kind", "ray, address or blocked"}
}

func domain(d string) bool {
	if len(d) > 253 || !strings.Contains(d, ".") {
		return false
	}
	for label := range strings.SplitSeq(d, ".") {
		if label == "" || len(label) > 63 || strings.Trim(label, "abcdefghijklmnopqrstuvwxyz0123456789-_") != "" {
			return false
		}
	}
	return true
}

// clamp cuts the range to what the zone can answer.
func clamp(from, to, now time.Time, l Limits) (f, t time.Time, cut bool, err error) {
	if to.IsZero() {
		to = now
	}
	if from.IsZero() {
		from = to.Add(-DefaultRange)
	}
	from, to = from.UTC().Truncate(time.Second), to.UTC().Truncate(time.Second)
	if !from.Before(to) || !from.Before(now) {
		return f, t, false, &InputError{"from", "the start must be before the end and in the past"}
	}
	if to.After(now) {
		to = now.UTC().Truncate(time.Second) // the future has no events: not a cut
	}
	if l.NotOlderThan > 0 {
		if oldest := now.Add(-time.Duration(l.NotOlderThan)*time.Second + margin).UTC().Truncate(time.Second); from.Before(oldest) {
			from, cut = oldest, true
		}
	}
	if d := time.Duration(l.MaxDuration) * time.Second; d > 0 && to.Sub(from) > d {
		from, cut = to.Add(-d), true
	}
	if !from.Before(to) {
		return f, t, false, ErrRange
	}
	return from, to, cut, nil
}

// fields is what is asked for. An optional one needs the zone to offer it and room under the
// zone's limit of fields; rayName goes first, as a lookup by Ray ID cannot do without it.
func fields(l Limits) []string {
	out := slices.Clone(baseFields)
	for _, f := range []string{fieldRay, fieldRule, fieldMethod} {
		if slices.Contains(l.AvailableFields, f) && (l.MaxNumberOfFields <= 0 || len(out) < l.MaxNumberOfFields) {
			out = append(out, f)
		}
	}
	return out
}

// Lookup asks Cloudflare what its security products did with a request. It runs only when a
// person asks: at most two queries, one of them for the zone's limits once a day.
func (s *Service) Lookup(ctx context.Context, zone int64, q Query) (Result, error) {
	filter, match, err := q.filter()
	if err != nil {
		return Result{}, err
	}
	r, err := s.row(ctx, zone)
	if err != nil {
		return Result{}, err
	}
	if r.token == nil {
		return Result{}, ErrNoToken
	}
	token, err := s.box.Open(tokenAAD(r.ID), r.token)
	if err != nil {
		return Result{}, ErrNoToken
	}
	client, err := s.api.Client(string(token))
	if err != nil {
		return Result{}, err
	}
	if err := s.admit(); err != nil {
		return Result{}, err
	}
	res, err := s.lookup(ctx, client, r, q, filter, match)
	var input *InputError
	// A call the person gave up, or a range they chose badly, says nothing about the token.
	if ctx.Err() == nil && !errors.As(err, &input) {
		s.used(ctx, r, err)
	}
	return res, err
}

func (s *Service) lookup(ctx context.Context, client *cloudflare.Client, r row, q Query, filter map[string]any, match func(Event) bool) (Result, error) {
	now := s.clock()
	limits := r.Limits
	if limits == nil || now.Sub(r.LimitsAt) >= limitsTTL {
		l, err := s.readLimits(ctx, client, r.ZoneID)
		if err != nil {
			return Result{}, err
		}
		limits = &l
		s.saveLimits(ctx, r, l)
	}
	if !limits.Enabled {
		return Result{}, ErrNotEnabled
	}
	if q.Kind == KindRay && !slices.Contains(fields(*limits), fieldRay) {
		return Result{}, ErrNoRayField
	}
	from, to, cut, err := clamp(q.From, q.To, now, *limits)
	if err != nil {
		return Result{}, err
	}
	n := MaxEvents
	if limits.MaxPageSize > 0 {
		n = min(n, limits.MaxPageSize)
	}
	filter["datetime_geq"], filter["datetime_leq"] = from.Format(time.RFC3339), to.Format(time.RFC3339)
	vars := map[string]any{"zoneTag": r.ZoneID, "filter": filter}
	// The only thing put into the text is this number; the person's values are variables.
	ask := func(n int) (answer, error) {
		return s.query(ctx, client, fmt.Sprintf(eventsHead, n)+strings.Join(fields(*limits), " ")+eventsTail, vars)
	}
	a, err := ask(n)
	short := errors.Is(err, cloudflare.ErrTooLarge) && n > fewEvents
	if short {
		n = fewEvents
		a, err = ask(n)
	}
	if err != nil {
		return Result{}, err
	}
	z := a.Data.Viewer.Zones
	if len(z) == 0 {
		return Result{}, cloudflare.ErrRefused // the token no longer sees this zone
	}
	if len(z) != 1 || z[0].Events == nil {
		return Result{}, cloudflare.ErrBadAnswer
	}
	in := *z[0].Events
	all := events(in, n, s.hide)
	// Should Cloudflare ever leave a filter out, other people's events are not shown as the
	// answer.
	res := Result{Events: slices.DeleteFunc(all, func(e Event) bool { return !match(e) }), From: from, To: to, Cut: cut, More: short || len(in) >= n}
	return res, nil
}

// readLimits is the query that also checks a token.
func (s *Service) readLimits(ctx context.Context, client *cloudflare.Client, zoneID string) (Limits, error) {
	a, err := s.query(ctx, client, settingsQuery, map[string]any{"zoneTag": zoneID})
	if err != nil {
		return Limits{}, err
	}
	z := a.Data.Viewer.Zones
	if len(z) == 0 {
		return Limits{}, cloudflare.ErrRefused // the token does not see this zone
	}
	if len(z) != 1 || z[0].Settings == nil || z[0].Settings.Events == nil {
		return Limits{}, cloudflare.ErrBadAnswer
	}
	l := *z[0].Settings.Events
	if !l.Enabled {
		return Limits{}, ErrNotEnabled
	}
	// Bound what is kept, and keep numbers that can be multiplied into a time.
	const year = 366 * 24 * 3600
	l.MaxDuration, l.NotOlderThan = min(max(l.MaxDuration, 0), year), min(max(l.NotOlderThan, 0), year)
	if len(l.AvailableFields) > 200 {
		l.AvailableFields = l.AvailableFields[:200]
	}
	for i, f := range l.AvailableFields {
		l.AvailableFields[i] = clean(f, 64)
	}
	return l, nil
}

func (s *Service) saveLimits(ctx context.Context, r row, l Limits) {
	b, err := json.Marshal(l)
	if err == nil {
		err = s.db.WriteTx(ctx, func(tx *sql.Tx) error {
			_, err := tx.ExecContext(ctx, `UPDATE cf_analytics SET limits_json = ?, limits_at = ? WHERE id = ? AND token = ?`, string(b), s.clock().Unix(), r.ID, r.token)
			return err
		})
	}
	if err != nil && s.log != nil {
		s.log.Warn("cloudflare lookup: the zone's limits were not saved", "zone", r.ID, "err", err)
	}
}

// query sends one query and starts the quiet time when Cloudflare says "too many".
func (s *Service) query(ctx context.Context, client *cloudflare.Client, text string, vars map[string]any) (answer, error) {
	status, raw, err := client.GraphQL(ctx, text, vars)
	if err != nil {
		var e *cloudflare.Error
		if errors.As(err, &e) && e.Status == 429 {
			s.quiet()
		}
		return answer{}, err
	}
	a, err := parse(status, raw)
	if errors.Is(err, cloudflare.ErrRateLimited) {
		s.quiet()
	}
	return a, err
}

// admit counts one lookup, or refuses it without sending anything.
func (s *Service) admit() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	now := s.clock()
	if now.Before(s.quietUntil) {
		return cloudflare.ErrRateLimited
	}
	s.recent = slices.DeleteFunc(s.recent, func(t time.Time) bool { return now.Sub(t) >= time.Minute })
	if len(s.recent) >= PerMinute {
		return cloudflare.ErrRateLimited
	}
	s.recent = append(s.recent, now)
	return nil
}

func (s *Service) quiet() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.quietUntil = s.clock().Add(Quiet)
}
