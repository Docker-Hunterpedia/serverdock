// Package uptime keeps the uptime checks (plan 0063): which addresses are asked, from
// which server, how often, what each one's state is and what happened in the last 90 days.
//
// It has no timer. The metrics collector tells it "now" every 15 seconds (Checker.Tick),
// and its 10 minute rollup writes what is in memory (Checker.Rollup). Without checks it
// does nothing.
package uptime

import (
	"time"
)

// The states of a check. Unknown is never shown as up or down.
const (
	StateUnknown = "unknown"
	StateUp      = "up"
	StateDown    = "down"
)

// Why a state is unknown, besides the reasons of package probe for an address that was
// not asked.
const (
	ReasonLate          = "late"           // not asked for 3 of its intervals
	ReasonStopped       = "stopped"        // ServerDock was not running
	ReasonServerOffline = "server_offline" // the asking server is not connected
	ReasonAgentOld      = "agent_old"      // its agent cannot do checks
	ReasonNoAnswer      = "no_answer"      // the asking server did not answer the call
	ReasonAddressLost   = "address_lost"   // the master key was lost
)

// Tick is the collector's interval: the unit of the spreading and of the load cap.
const Tick = 15 * time.Second

// Intervals are the ones a check may have, in seconds.
var Intervals = [...]int{30, 60, 300, 600, 1800}

const (
	// MaxChecks is how many checks there may be.
	MaxChecks = 100
	// UpAfter good answers end an outage.
	UpAfter = 2
	// lateAfter intervals without being asked make a check unknown.
	lateAfter = 3
	slotSecs  = 1800
	daySecs   = 86400
	keepDays  = 90
)

// Outcome of one question.
type outcome int

const (
	good outcome = iota
	failed
	unknown
)

// Live is the state of one check. Times are unix seconds, 0 for none.
type Live struct {
	State       string
	Since       int64
	Reason      string
	Fails       int
	Goods       int
	FirstFail   int64
	OutageStart int64 // an outage is open
	Alerted     bool  // the open outage was sent
	LastAt      int64 // when the last answer (or unknown) was recorded
}

// change is what one answer did.
type change struct {
	state    bool  // the state, its reason or the outage changed
	opened   int64 // an outage opened that started then
	closed   bool  // the open outage ended now
	lasted   int64 // seconds, when closed
	downFrom int64 // seconds down to count: from .. to
	downTo   int64
}

// apply records one answer at now. maxGap bounds the time down that one answer can add.
func (l *Live) apply(o outcome, reason string, now int64, failAfter int, maxGap int64) change {
	var c change
	if l.State == StateDown && l.LastAt > 0 && now > l.LastAt {
		c.downFrom, c.downTo = max(l.LastAt, now-maxGap), now
	}
	l.LastAt = now
	state, why := l.State, l.Reason
	switch o {
	case good:
		l.Fails, l.FirstFail = 0, 0
		if l.OutageStart > 0 {
			l.Goods++
			if l.Goods >= UpAfter {
				c.closed, c.lasted = true, max(now-l.OutageStart, 0)
				l.OutageStart, l.Goods = 0, 0
				state, why = StateUp, ""
			} else {
				state = StateDown
			}
		} else {
			state, why = StateUp, ""
		}
	case failed:
		l.Goods = 0
		l.Fails++
		if l.Fails == 1 {
			l.FirstFail = now
		}
		switch {
		case l.OutageStart > 0:
			state, why = StateDown, reason
		case l.Fails >= failAfter:
			l.OutageStart = l.FirstFail
			c.opened = l.FirstFail
			state, why = StateDown, reason
		}
	case unknown:
		// A gap breaks "in a row". An open outage stays open.
		l.Fails, l.Goods, l.FirstFail = 0, 0, 0
		state, why = StateUnknown, reason
	}
	if state != l.State {
		l.Since = now
		c.state = true
	}
	if why != l.Reason || c.closed || c.opened > 0 {
		c.state = true
	}
	l.State, l.Reason = state, why
	return c
}

// sum is what a half hour or a day holds.
type sum struct {
	Good, Failed, Unknown int
	MSSum, MSMax          int
	DownS                 int
	Planned               bool
}

func (s *sum) add(o sum) {
	s.Good += o.Good
	s.Failed += o.Failed
	s.Unknown += o.Unknown
	s.MSSum += o.MSSum
	s.MSMax = max(s.MSMax, o.MSMax)
	s.DownS += o.DownS
	s.Planned = s.Planned || o.Planned
}

// dayOf is the UTC day of a unix time.
func dayOf(t int64) string { return time.Unix(t, 0).UTC().Format(time.DateOnly) }

// byDay cuts from..to at UTC midnights.
func byDay(from, to int64, each func(day string, secs int64)) {
	for from < to {
		end := min(to, (from/daySecs+1)*daySecs)
		each(dayOf(from), end-from)
		from = end
	}
}

// Share is the part of the answered questions that were good, in percent. false: there
// was no answer, so there is no figure.
func Share(goodN, failedN int) (float64, bool) {
	if goodN+failedN == 0 {
		return 0, false
	}
	return 100 * float64(goodN) / float64(goodN+failedN), true
}

// ticks is the interval in collector ticks.
func ticks(intervalS int) int { return max(intervalS/int(Tick/time.Second), 1) }

// maxPerTick is the load one asking server may be given, on average (plan 0063 D1).
const maxPerTick = 25

// fits reports whether checks with these intervals stay within the load of one server.
// Counted in 120ths of a check, the longest interval's ticks, so no rounding.
func fits(intervals []int) bool {
	n := 0
	for _, i := range intervals {
		n += 120 / ticks(i)
	}
	return n <= maxPerTick*120
}
