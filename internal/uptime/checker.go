package uptime

import (
	"context"
	"database/sql"
	"log/slog"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/alerts"
	"github.com/Docker-Hunterpedia/serverdock/internal/probe"
	"github.com/Docker-Hunterpedia/serverdock/internal/secretbox"
	"github.com/Docker-Hunterpedia/serverdock/internal/store"
)

// Alerts is what the checker tells: *alerts.Engine.
type Alerts interface {
	Raise(alerts.Alert)
	Resolve(key string)
}

// ProbeFunc asks the checks from a server ("" is the panel's own). unknownReason is ""
// when the results hold; otherwise nothing was asked, and it says why.
type ProbeFunc func(ctx context.Context, server string, reqs []probe.Request) (results []probe.Result, unknownReason string)

// Config is what New needs.
type Config struct {
	DB     *store.Store
	Box    *secretbox.Box
	Probe  ProbeFunc
	Alerts Alerts
	Log    *slog.Logger
	Now    func() time.Time
	// Changed, if set, is told after a change of a state and at each rollup (the status
	// pages are written again). It must not block.
	Changed func()
}

// check is one check as it is held in memory.
type check struct {
	Settings
	ID        int64
	project   string
	projectID int64
	service   int64 // the app whose domain the address has, 0 for none
	Live
	certLevel int
	certEnd   int64
	lastMS    int

	nextDue, lastAsked int64
	inFlight           bool
	gen                int // changes with the settings: an older answer is dropped

	dirty bool
	slots map[int64]*sum
	days  map[string]*sum
}

type outageOp struct {
	check      int64
	start, end int64 // end 0: it opened
	reason     string
}

// Checker asks the checks and keeps their state.
type Checker struct {
	cfg Config

	mu      sync.Mutex
	checks  map[int64]*check
	busy    map[string]bool // asking servers with a call running
	down    map[string]bool // servers whose checks all fail: one alert stands for them
	outages []outageOp
	meta    map[string]string // uptime_meta to write ("" removes)
	closed  bool
	held    func(checkID int64, now time.Time) bool

	flushMu sync.Mutex
	rounds  sync.WaitGroup
	ctx     context.Context
	cancel  context.CancelFunc
}

// New returns a checker. Call Load before the first Tick.
func New(cfg Config) *Checker {
	if cfg.Log == nil {
		cfg.Log = slog.New(slog.DiscardHandler)
	}
	if cfg.Now == nil {
		cfg.Now = time.Now
	}
	ctx, cancel := context.WithCancel(context.Background())
	return &Checker{cfg: cfg, checks: map[int64]*check{}, busy: map[string]bool{}, down: map[string]bool{}, meta: map[string]string{}, ctx: ctx, cancel: cancel}
}

// SetHeld installs "the alerts of this check wait" (a planned maintenance).
func (k *Checker) SetHeld(f func(checkID int64, now time.Time) bool) {
	k.mu.Lock()
	defer k.mu.Unlock()
	k.held = f
}

func maxGap(c *check) int64 { return int64(lateAfter * c.IntervalS) }

// Tick asks what is due. It never waits: each server's call runs on its own goroutine,
// and a server whose last call still runs is left alone this time.
func (k *Checker) Tick(t time.Time) {
	now := t.Unix()
	k.mu.Lock()
	defer k.mu.Unlock()
	if k.closed || len(k.checks) == 0 {
		return
	}
	due := map[string][]*check{}
	late := false
	for _, c := range k.checks {
		if c.Paused {
			continue
		}
		step := int64(c.IntervalS)
		if c.nextDue-now > step { // the clock went back
			c.nextDue, c.lastAsked = now, now
		}
		if now-c.lastAsked > lateAfter*step && c.Reason != ReasonLate {
			k.record(c, unknown, probe.Result{Reason: ReasonLate}, now)
			late = true
		}
		// Half a tick of slack: the ticker is not exact to the millisecond.
		if !c.inFlight && c.nextDue <= now+int64(Tick/time.Second)/2 {
			due[c.Server] = append(due[c.Server], c)
		}
	}
	for server, cs := range due {
		if k.busy[server] {
			continue
		}
		slices.SortFunc(cs, func(a, b *check) int {
			if a.nextDue != b.nextDue {
				return int(a.nextDue - b.nextDue)
			}
			return int(a.ID - b.ID)
		})
		cs = cs[:min(len(cs), probe.MaxChecks)]
		b := k.take(cs, now)
		k.busy[server] = true
		k.rounds.Add(1)
		go k.round(server, b)
	}
	if late {
		k.rounds.Add(1)
		go func() {
			defer k.rounds.Done()
			k.flush(k.ctx, false)
			k.changed()
		}()
	}
}

// batch is one call: the requests and which settings they were made from.
type batch struct {
	reqs []probe.Request
	gens []int
}

// take marks the checks as asked. The caller holds mu.
func (k *Checker) take(cs []*check, now int64) batch {
	var b batch
	for _, c := range cs {
		step := int64(c.IntervalS)
		c.nextDue += step
		if c.nextDue <= now {
			c.nextDue = now + step
		}
		c.lastAsked, c.inFlight = now, true
		b.reqs = append(b.reqs, c.request())
		b.gens = append(b.gens, c.gen)
	}
	return b
}

func (c *check) request() probe.Request {
	r := probe.Request{ID: c.ID, Kind: c.Kind, Address: c.Address, Private: c.AllowPrivate}
	if c.Kind == probe.KindHTTP {
		r.StatusMin, r.StatusMax, r.Word = c.StatusMin, c.StatusMax, c.Word
	}
	return r
}

// answered is one check's answer within a round.
type answered struct {
	c      *check
	gen    int
	o      outcome
	came   bool  // an outage ended
	lasted int64 // its length
}

// ask makes one call and records the answers.
func (k *Checker) ask(server string, b batch) (got []answered, changed bool) {
	ctx, cancel := context.WithTimeout(k.ctx, 75*time.Second)
	defer cancel()
	res, why := k.cfg.Probe(ctx, server, b.reqs)
	if why == "" && len(res) != len(b.reqs) {
		why = ReasonNoAnswer
	}
	now := k.cfg.Now().Unix()
	k.mu.Lock()
	defer k.mu.Unlock()
	for i, req := range b.reqs {
		c := k.checks[req.ID]
		if c == nil {
			continue
		}
		c.inFlight = false
		if k.closed || c.gen != b.gens[i] || c.Paused {
			continue
		}
		r, o := probe.Result{Reason: why}, unknown
		if why == "" {
			r = res[i]
			switch {
			case r.OK:
				o = good
			case !probe.NotAsked(r.Reason):
				o = failed
			}
		}
		ch := k.record(c, o, r, now)
		changed = changed || ch.state
		if o != unknown && k.certificate(c, r, now) {
			changed = true
		}
		got = append(got, answered{c: c, gen: c.gen, o: o, came: ch.closed, lasted: ch.lasted})
	}
	return got, changed
}

// record applies one answer to a check and its sums. The caller holds mu.
func (k *Checker) record(c *check, o outcome, r probe.Result, now int64) change {
	ch := c.apply(o, r.Reason, now, c.FailAfter, maxGap(c))
	planned := k.held != nil && k.held(c.ID, time.Unix(now, 0))
	s := sum{}
	switch o {
	case good:
		s.Good, s.MSSum, s.MSMax = 1, r.MS, r.MS
		c.lastMS = r.MS
	case failed:
		s.Failed = 1
	default:
		s.Unknown = 1
	}
	c.slot(now - now%slotSecs).add(s)
	d := c.day(dayOf(now))
	d.add(s)
	d.Planned = d.Planned || planned && o == failed
	byDay(ch.downFrom, ch.downTo, func(day string, secs int64) {
		x := c.day(day)
		x.DownS += int(secs)
		x.Planned = x.Planned || planned
	})
	if ch.opened > 0 {
		k.outages = append(k.outages, outageOp{check: c.ID, start: ch.opened, reason: r.Reason})
	}
	if ch.closed {
		k.outages = append(k.outages, outageOp{check: c.ID, end: now})
	}
	c.dirty = true
	return ch
}

func (c *check) slot(at int64) *sum {
	if c.slots == nil {
		c.slots = map[int64]*sum{}
	}
	if c.slots[at] == nil {
		c.slots[at] = &sum{}
	}
	return c.slots[at]
}

func (c *check) day(d string) *sum {
	if c.days == nil {
		c.days = map[string]*sum{}
	}
	if c.days[d] == nil {
		c.days[d] = &sum{}
	}
	return c.days[d]
}

// round is one server's turn.
func (k *Checker) round(server string, b batch) {
	defer k.rounds.Done()
	got, changed := k.ask(server, b)
	// A check reached its limit: before anyone is told, all other checks of this server are
	// asked once. All of them failing is one fact, not many.
	if k.reached(server, got) {
		rest := k.others(server, got)
		for len(rest) > 0 && k.ctx.Err() == nil {
			n := min(len(rest), probe.MaxChecks)
			k.mu.Lock()
			nb := k.take(rest[:n], k.cfg.Now().Unix())
			k.mu.Unlock()
			rest = rest[n:]
			more, ch := k.ask(server, nb)
			got, changed = append(got, more...), changed || ch
		}
		k.judgeServer(server, got)
	}
	if k.tell(server, got) {
		changed = true
	}
	k.mu.Lock()
	k.busy[server] = false
	k.mu.Unlock()
	if changed {
		k.flush(k.ctx, false)
		k.changed()
	}
}

func (k *Checker) changed() {
	if k.cfg.Changed != nil {
		k.cfg.Changed()
	}
}

// reached reports whether a check of this round is down and not yet told, while no alert
// stands for the whole server.
func (k *Checker) reached(server string, got []answered) bool {
	k.mu.Lock()
	defer k.mu.Unlock()
	if k.down[server] {
		return false
	}
	for _, a := range got {
		if a.o == failed && a.c.State == StateDown && !a.c.Alerted {
			return true
		}
	}
	return false
}

// others are the server's checks that this round has not asked.
func (k *Checker) others(server string, got []answered) []*check {
	k.mu.Lock()
	defer k.mu.Unlock()
	asked := map[int64]bool{}
	for _, a := range got {
		asked[a.c.ID] = true
	}
	var out []*check
	for _, c := range k.checks {
		if c.Server == server && !c.Paused && !asked[c.ID] && !c.inFlight {
			out = append(out, c)
		}
	}
	slices.SortFunc(out, func(a, b *check) int { return int(a.ID - b.ID) })
	return out
}

const atLeastForServer = 3

func serverName(server string) string {
	if server == "" {
		return "this server"
	}
	return server
}

func checkerKey(server string) string {
	return alerts.KindUptimeChecker + ":" + strings.ToLower(server)
}

// judgeServer raises the one alert when every answer of this server is a failure.
func (k *Checker) judgeServer(server string, got []answered) {
	fails := 0
	for _, a := range got {
		switch a.o {
		case good:
			return
		case failed:
			fails++
		}
	}
	if fails < atLeastForServer {
		return
	}
	k.mu.Lock()
	k.down[server] = true
	k.meta["checker:"+server] = "1"
	k.mu.Unlock()
	name := serverName(server)
	k.cfg.Alerts.Raise(alerts.Alert{Key: checkerKey(server), Kind: alerts.KindUptimeChecker,
		Title:  "All " + strconv.Itoa(fails) + " checks from " + name + " fail",
		Detail: "The addresses are down, or " + name + " has lost its network. No alert is sent for each check while this lasts."})
}

// tell sends what this round's answers call for. It reports whether a stored mark changed.
func (k *Checker) tell(server string, got []answered) bool {
	var raise []alerts.Alert
	var resolve []string
	changed := false
	now := k.cfg.Now()
	k.mu.Lock()
	if k.down[server] && slices.ContainsFunc(got, func(a answered) bool { return a.o == good }) {
		delete(k.down, server)
		k.meta["checker:"+server] = ""
		resolve = append(resolve, checkerKey(server))
		changed = true
	}
	for _, a := range got {
		c := a.c
		if c.gen != a.gen {
			continue
		}
		id := strconv.FormatInt(c.ID, 10)
		switch {
		case a.came && c.Alerted:
			c.Alerted, c.dirty, changed = false, true, true
			resolve = append(resolve, alerts.KindUptimeDown+":"+id)
			al := c.alert(alerts.KindUptimeBack+":"+id, alerts.KindUptimeBack, c.Name+" is back",
				c.host()+" answers again. It was down for "+length(a.lasted)+", until "+clock(now.Unix())+".")
			al.Quiet, al.Event = true, true
			raise = append(raise, al)
		case a.o == failed && c.State == StateDown && !c.Alerted && !k.down[server] && (k.held == nil || !k.held(c.ID, now)):
			c.Alerted, c.dirty, changed = true, true, true
			raise = append(raise, c.alert(alerts.KindUptimeDown+":"+id, alerts.KindUptimeDown, c.Name+" is down",
				ReasonText(c.Reason)+": "+c.host()+", since "+clock(c.OutageStart)+", asked from "+serverName(server)+"."))
		}
	}
	k.mu.Unlock()
	for _, key := range resolve {
		k.cfg.Alerts.Resolve(key)
	}
	for _, a := range raise {
		k.cfg.Alerts.Raise(a)
	}
	return changed
}

// certificate raises the alerts of a certificate close to its end. The caller holds mu.
func (k *Checker) certificate(c *check, r probe.Result, now int64) bool {
	if r.CertDays == nil {
		return false
	}
	days := *r.CertDays
	c.certEnd = now + int64(days)*daySecs
	level := 0
	switch {
	case days <= 3:
		level = 3
	case days <= 14:
		level = 14
	}
	if level == c.certLevel {
		return false
	}
	was := c.certLevel
	c.certLevel, c.dirty = level, true
	key := alerts.KindUptimeCertificate + ":" + strconv.FormatInt(c.ID, 10) + ":"
	switch {
	case level == 0:
		k.cfg.Alerts.Resolve(key + "14")
		k.cfg.Alerts.Resolve(key + "3")
	case was == 0 || level < was:
		k.cfg.Alerts.Raise(c.alert(key+strconv.Itoa(level), alerts.KindUptimeCertificate,
			"The certificate of "+c.Name+" ends in "+strconv.Itoa(max(days, 0))+" days",
			c.host()+": the certificate ends on "+time.Unix(c.certEnd, 0).UTC().Format(time.DateOnly)+"."))
	}
	return true
}

// alert carries the check's name and scheme and host only: it goes to outside services.
func (c *check) alert(key, kind, title, detail string) alerts.Alert {
	return alerts.Alert{Key: key, Kind: kind, Title: title, Detail: detail, Service: c.service, Project: c.projectID}
}

func (c *check) host() string { return Display(c.Kind, c.Address, ShowHost) }

func clock(t int64) string { return time.Unix(t, 0).UTC().Format("15:04 UTC on 2 January") }

func length(secs int64) string {
	d := time.Duration(secs) * time.Second
	switch {
	case d < time.Minute:
		return strconv.Itoa(int(d/time.Second)) + " seconds"
	case d < time.Hour:
		return plural(int(d/time.Minute), "minute")
	case d < 48*time.Hour:
		return plural(int(d/time.Hour), "hour") + " " + plural(int(d%time.Hour/time.Minute), "minute")
	}
	return plural(int(d/(24*time.Hour)), "day")
}

func plural(n int, what string) string {
	if n != 1 {
		what += "s"
	}
	return strconv.Itoa(n) + " " + what
}

// ReasonText says a reason in words.
func ReasonText(reason string) string {
	switch reason {
	case "":
		return ""
	case probe.ReasonDNS:
		return "The name does not resolve"
	case probe.ReasonRefused:
		return "The connection is refused"
	case probe.ReasonUnreachable:
		return "The address cannot be reached"
	case probe.ReasonTimeout:
		return "No answer in 10 seconds"
	case probe.ReasonTLS:
		return "The certificate or TLS is not accepted"
	case probe.ReasonCertificateEnded:
		return "The certificate has ended"
	case probe.ReasonStatus:
		return "The answer has another status than expected"
	case probe.ReasonWordMissing:
		return "The word is not in the answer"
	case probe.ReasonBadResponse:
		return "The answer could not be read"
	case probe.ReasonAddressRefused:
		return "This address is not checked: it is not allowed, or it needs the tick for private networks"
	case probe.ReasonOwnPort:
		return "On the server's own address only port 80 and 443 are checked"
	case probe.ReasonNetworksUnknown:
		return "The server's networks could not be read"
	case ReasonLate:
		return "Checks are running late"
	case ReasonStopped:
		return "ServerDock was not running"
	case ReasonServerOffline:
		return "The server that asks is not connected"
	case ReasonAgentOld:
		return "The server that asks needs an agent upgrade"
	case ReasonNoAnswer:
		return "The server that asks did not answer"
	case ReasonAddressLost:
		return "The address was lost with the master key; enter it again"
	}
	return "Unknown"
}

// Rollup writes what is in memory and the time of this round. Without checks it does
// nothing.
func (k *Checker) Rollup(ctx context.Context) {
	k.mu.Lock()
	n := len(k.checks)
	k.mu.Unlock()
	if n == 0 {
		return
	}
	k.flush(ctx, true)
	k.changed()
}

// Wait blocks until the calls that run have ended (tests).
func (k *Checker) Wait() { k.rounds.Wait() }

// Close ends the calls, then writes what is in memory.
func (k *Checker) Close(ctx context.Context) {
	k.mu.Lock()
	k.closed = true
	n := len(k.checks)
	k.mu.Unlock()
	k.cancel()
	k.rounds.Wait()
	if n > 0 {
		k.flush(ctx, true)
	}
}

// flush writes the dirty checks, the sums since the last time and the outages, in one
// transaction. round also writes the time of the last completed round.
func (k *Checker) flush(ctx context.Context, round bool) {
	k.flushMu.Lock()
	defer k.flushMu.Unlock()
	type row struct {
		c     check
		slots map[int64]*sum
		days  map[string]*sum
	}
	now := k.cfg.Now().Unix()
	k.mu.Lock()
	var rows []row
	for _, c := range k.checks {
		if !c.dirty {
			continue
		}
		rows = append(rows, row{c: *c, slots: c.slots, days: c.days})
		c.dirty, c.slots, c.days = false, nil, nil
	}
	outages, meta := k.outages, k.meta
	k.outages, k.meta = nil, map[string]string{}
	k.mu.Unlock()
	if round {
		meta["last_round"] = strconv.FormatInt(now, 10)
	}
	if len(rows) == 0 && len(outages) == 0 && len(meta) == 0 {
		return
	}
	err := k.cfg.DB.WriteTx(context.WithoutCancel(ctx), func(tx *sql.Tx) error {
		exec := func(q string, args ...any) error {
			_, err := tx.ExecContext(ctx, q, args...)
			return err
		}
		for _, r := range rows {
			c := r.c
			if err := exec(`UPDATE uptime_checks SET state = ?, state_since = ?, reason = ?, fails = ?, goods = ?, first_fail = ?, alerted = ?,
				cert_level = ?, cert_end = ?, last_ms = ?, last_at = ? WHERE id = ?`,
				c.State, c.Since, c.Reason, c.Fails, c.Goods, c.FirstFail, c.Alerted, c.certLevel, c.certEnd, c.lastMS, c.LastAt, c.ID); err != nil {
				return err
			}
			for at, s := range r.slots {
				if err := exec(`INSERT INTO uptime_slots (check_id, slot, good, failed, unknown, ms_sum, ms_max)
					SELECT ?, ?, ?, ?, ?, ?, ? WHERE EXISTS (SELECT 1 FROM uptime_checks WHERE id = ?)
					ON CONFLICT(check_id, slot) DO UPDATE SET good = good + excluded.good, failed = failed + excluded.failed,
					unknown = unknown + excluded.unknown, ms_sum = ms_sum + excluded.ms_sum, ms_max = max(ms_max, excluded.ms_max)`,
					c.ID, at, s.Good, s.Failed, s.Unknown, s.MSSum, s.MSMax, c.ID); err != nil {
					return err
				}
			}
			for day, s := range r.days {
				if err := exec(`INSERT INTO uptime_days (check_id, day, good, failed, unknown, down_s, planned)
					SELECT ?, ?, ?, ?, ?, ?, ? WHERE EXISTS (SELECT 1 FROM uptime_checks WHERE id = ?)
					ON CONFLICT(check_id, day) DO UPDATE SET good = good + excluded.good, failed = failed + excluded.failed,
					unknown = unknown + excluded.unknown, down_s = down_s + excluded.down_s, planned = max(planned, excluded.planned)`,
					c.ID, day, s.Good, s.Failed, s.Unknown, s.DownS, s.Planned, c.ID); err != nil {
					return err
				}
			}
		}
		for _, o := range outages {
			var err error
			if o.end == 0 {
				err = exec(`INSERT INTO uptime_outages (check_id, started, reason) SELECT ?, ?, ? WHERE EXISTS (SELECT 1 FROM uptime_checks WHERE id = ?)`, o.check, o.start, o.reason, o.check)
			} else {
				err = exec(`UPDATE uptime_outages SET ended = ? WHERE check_id = ? AND ended IS NULL`, o.end, o.check)
			}
			if err != nil {
				return err
			}
		}
		for key, v := range meta {
			var err error
			if v == "" {
				err = exec(`DELETE FROM uptime_meta WHERE key = ?`, key)
			} else {
				err = exec(`INSERT INTO uptime_meta (key, value) VALUES (?, ?) ON CONFLICT(key) DO UPDATE SET value = excluded.value`, key, v)
			}
			if err != nil {
				return err
			}
		}
		return nil
	})
	if err == nil {
		return
	}
	k.cfg.Log.Warn("uptime: what the checks saw was not written; it is tried again", "err", err.Error())
	k.mu.Lock()
	defer k.mu.Unlock()
	for _, r := range rows {
		c := k.checks[r.c.ID]
		if c == nil {
			continue
		}
		c.dirty = true
		for at, s := range r.slots {
			c.slot(at).add(*s)
		}
		for d, s := range r.days {
			c.day(d).add(*s)
		}
	}
	k.outages = append(outages, k.outages...)
	for key, v := range meta {
		if _, newer := k.meta[key]; !newer {
			k.meta[key] = v
		}
	}
}

// Prune removes what is older than what is shown (the daily run).
func (k *Checker) Prune(ctx context.Context) {
	now := k.cfg.Now().Unix()
	err := k.cfg.DB.WriteTx(ctx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, `DELETE FROM uptime_slots WHERE slot < ?`, now-daySecs-slotSecs); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `DELETE FROM uptime_days WHERE day < ?`, dayOf(now-(keepDays-1)*daySecs)); err != nil {
			return err
		}
		_, err := tx.ExecContext(ctx, `DELETE FROM uptime_outages WHERE ended < ?`, now-keepDays*daySecs)
		return err
	})
	if err != nil {
		k.cfg.Log.Warn("uptime: old results were not removed", "err", err.Error())
	}
}
