package mcp

import (
	"context"
	"errors"
	"maps"
	"slices"
	"sync"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/audit"
)

// Each log call adds to the audit log, which is never pruned, so the calls of a day are
// limited too: over all tokens, refused calls included, in any 24 hours, and one token gets
// at most half of it, so that one client in a loop does not block the others. The count is what
// the audit holds, read once after a start and kept in memory from then on.
const (
	dayLogCalls = 1000
	logDay      = 24 * time.Hour
)

type dayCount struct {
	mu     sync.Mutex
	limit  int
	seeded bool
	at     []audit.Call // the calls of the last day, oldest first; at most limit
}

// takeDay counts one call of token. When the day is full, or the token's half of it (own),
// it gives the time the next one is free.
func (s *Server) takeDay(ctx context.Context, token string) (free time.Time, own bool, err error) {
	now := time.Now()
	if s.cfg.Now != nil {
		now = s.cfg.Now()
	}
	d := &s.day
	d.mu.Lock()
	defer d.mu.Unlock()
	if !d.seeded {
		if s.cfg.LogCalls == nil {
			return free, false, errors.New("mcp: the log calls of the last day cannot be counted")
		}
		at, err := s.cfg.LogCalls(ctx, now.Add(-logDay), d.limit, slices.Collect(maps.Values(logActions))...)
		if err != nil {
			return free, false, err
		}
		slices.SortFunc(at, func(a, b audit.Call) int { return a.At.Compare(b.At) })
		d.at, d.seeded = at, true
	}
	old := 0
	for old < len(d.at) && !d.at[old].At.After(now.Add(-logDay)) {
		old++
	}
	d.at = slices.Delete(d.at, 0, old)
	if len(d.at) >= d.limit {
		return d.at[0].At.Add(logDay), false, nil
	}
	var mine int
	var first time.Time
	for _, c := range d.at {
		if c.ActorID != token {
			continue
		}
		if mine == 0 {
			first = c.At
		}
		mine++
	}
	if mine >= d.limit/2 {
		return first.Add(logDay), true, nil
	}
	d.at = append(d.at, audit.Call{At: now, ActorID: token})
	return free, false, nil
}
