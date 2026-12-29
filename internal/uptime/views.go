package uptime

import (
	"context"
	"strings"
)

// Day is one UTC day of a check. A day with nothing has no data.
type Day struct {
	Day     string `json:"day"`
	Good    int    `json:"good"`
	Failed  int    `json:"failed"`
	Unknown int    `json:"unknown"`
	DownS   int    `json:"down_s"`
	Planned bool   `json:"planned,omitempty"`
}

// A bar is one day in one letter.
const (
	BarNone    = '-' // no data
	BarUp      = 'u'
	BarDown    = 'd' // there was an outage
	BarPlanned = 'p' // down during planned work
	BarUnknown = '?' // asked nothing
)

func (d Day) bar() byte {
	switch {
	case d.DownS > 0 && d.Planned:
		return BarPlanned
	case d.DownS > 0:
		return BarDown
	case d.Good > 0 || d.Failed > 0:
		return BarUp
	case d.Unknown > 0:
		return BarUnknown
	}
	return BarNone
}

// history is the last 90 days, oldest first, of the checks asked for (0: all), with what
// is not written yet.
func (k *Checker) history(ctx context.Context, id int64) (map[int64][]Day, error) {
	now := k.cfg.Now().Unix()
	names := make([]string, keepDays)
	at := map[string]int{}
	for i := range names {
		names[i] = dayOf(now - int64(keepDays-1-i)*daySecs)
		at[names[i]] = i
	}
	blank := func() []Day {
		out := make([]Day, keepDays)
		for i := range out {
			out[i].Day = names[i]
		}
		return out
	}
	k.flushMu.Lock()
	defer k.flushMu.Unlock()
	rows, err := k.cfg.DB.R.QueryContext(ctx, `SELECT check_id, day, good, failed, unknown, down_s, planned FROM uptime_days WHERE ? IN (0, check_id) AND day >= ?`, id, names[0])
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[int64][]Day{}
	for rows.Next() {
		var cid int64
		var d Day
		if err := rows.Scan(&cid, &d.Day, &d.Good, &d.Failed, &d.Unknown, &d.DownS, &d.Planned); err != nil {
			return nil, err
		}
		if i, ok := at[d.Day]; ok {
			if out[cid] == nil {
				out[cid] = blank()
			}
			out[cid][i] = d
		}
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	k.mu.Lock()
	defer k.mu.Unlock()
	for cid, c := range k.checks {
		if id != 0 && cid != id {
			continue
		}
		if out[cid] == nil {
			out[cid] = blank()
		}
		for day, s := range c.days {
			if i, ok := at[day]; ok {
				d := &out[cid][i]
				d.Good, d.Failed, d.Unknown, d.DownS = d.Good+s.Good, d.Failed+s.Failed, d.Unknown+s.Unknown, d.DownS+s.DownS
				d.Planned = d.Planned || s.Planned
			}
		}
	}
	return out, nil
}

// bars is the days as letters, and the share of good answers over them.
func bars(days []Day) (string, *float64) {
	var b strings.Builder
	g, f := 0, 0
	for _, d := range days {
		b.WriteByte(d.bar())
		g, f = g+d.Good, f+d.Failed
	}
	if v, ok := Share(g, f); ok {
		return b.String(), &v
	}
	return b.String(), nil
}
