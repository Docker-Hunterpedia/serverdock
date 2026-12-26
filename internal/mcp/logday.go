package mcp

import (
	"context"
	"errors"
	"maps"
	"slices"
	"sync"
	"time"
)

// Each log call adds to the audit log, which is never pruned, so the calls of a day are
// limited too: over all tokens, refused calls included, in any 24 hours. The count is what
// the audit holds, read once after a start and kept in memory from then on.
const (
	dayLogCalls = 1000
	logDay      = 24 * time.Hour
)

type dayCount struct {
	mu     sync.Mutex
	limit  int
	seeded bool
	at     []time.Time // of the calls of the last day, oldest first; at most limit
}

// takeDay counts one call. When the day is full it gives the time the next one is free.
func (s *Server) takeDay(ctx context.Context) (free time.Time, err error) {
	now := time.Now()
	if s.cfg.Now != nil {
		now = s.cfg.Now()
	}
	d := &s.day
	d.mu.Lock()
	defer d.mu.Unlock()
	if !d.seeded {
		if s.cfg.LogCalls == nil {
			return free, errors.New("mcp: the log calls of the last day cannot be counted")
		}
		at, err := s.cfg.LogCalls(ctx, now.Add(-logDay), d.limit, slices.Collect(maps.Values(logActions))...)
		if err != nil {
			return free, err
		}
		slices.SortFunc(at, time.Time.Compare)
		d.at, d.seeded = at, true
	}
	old := 0
	for old < len(d.at) && !d.at[old].After(now.Add(-logDay)) {
		old++
	}
	d.at = slices.Delete(d.at, 0, old)
	if len(d.at) >= d.limit {
		return d.at[0].Add(logDay), nil
	}
	d.at = append(d.at, now)
	return free, nil
}
