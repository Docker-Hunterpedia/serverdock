package deploy

import (
	"context"
	"database/sql"
	"fmt"
	"strconv"
	"time"
)

// This file is plan 0067, part 2: a memory limit below what the app recently used gives a
// warning. It never stops anything.

// WarnMemoryBelowUse is the warning code of services.get and services.set_resources.
const WarnMemoryBelowUse = "memory_below_use"

const (
	// recentWindow is what "recently" means (D7).
	recentWindow = 7 * 24 * time.Hour
	// recentMinRows is one hour of running: with fewer 10-minute figures nothing is said.
	recentMinRows = 6
)

// memoryUse is the most one container of an app held in recentWindow, without what the
// kernel can take back (metrics_10m.mem_peak_bytes).
type memoryUse struct {
	mb  int // whole MB, rounded down
	day time.Time
}

// recentMemory is the app's memory use of the last 7 days. false: too little is measured,
// the app is a static site or runs on another server, or the query failed; a failed query
// says nothing and fails nothing.
func recentMemory(ctx context.Context, q rowQuerier, service int64, now time.Time) (memoryUse, bool) {
	var n int
	var peak, ts sql.NullInt64
	// SQLite takes ts from the row of the MAX.
	err := q.QueryRowContext(ctx, `SELECT COUNT(m.mem_peak_bytes), MAX(m.mem_peak_bytes), m.ts FROM metrics_10m m
		JOIN services s ON s.id = m.service_id JOIN projects p ON p.id = s.project_id
		WHERE m.service_id = ? AND m.ts > ? AND p.server_name IS NULL AND s.static_json IS NULL`,
		service, now.Add(-recentWindow).Unix()).Scan(&n, &peak, &ts)
	if err != nil || n < recentMinRows || !peak.Valid {
		return memoryUse{}, false
	}
	return memoryUse{mb: int(peak.Int64 >> 20), day: time.Unix(ts.Int64, 0).UTC()}, true
}

// below reports whether a limit in MB is lower than what was used (D8); 0 is no limit.
func (u memoryUse) below(limitMB int) bool { return limitMB > 0 && limitMB < u.mb }

func (u memoryUse) dayText() string { return u.day.Format("2 January") }

// megabytes writes a number of MB as the panel does: 1,412 MB.
func megabytes(n int) string {
	s := strconv.Itoa(n)
	for i := len(s) - 3; i > 0; i -= 3 {
		s = s[:i] + "," + s[i:]
	}
	return s + " MB"
}

// warning is the full sentence (D8).
func (u memoryUse) warning(limitMB int) string {
	return fmt.Sprintf("The limit is %s, and this app used up to %s on %s. With this limit it may be stopped for using too much memory.", megabytes(limitMB), megabytes(u.mb), u.dayText())
}

// short is the line of the check stage's detail, which is cut at 256 bytes (D11).
func (u memoryUse) short(limitMB int) string {
	return fmt.Sprintf("limit %s, used up to %s on %s", megabytes(limitMB), megabytes(u.mb), u.dayText())
}

// fillMemoryUse adds what services.get and services.set_resources say about memory: the
// recent use, and the warning when the saved limit is below it (D9, D10). The saved limit is
// the panel's: a lower one in serverdock.toml is judged by the deploy.
func (d *svcDeps) fillMemoryUse(ctx context.Context, o *ServiceOut, service int64) {
	u, ok := recentMemory(ctx, d.DB.R, service, d.Now())
	if !ok {
		return
	}
	o.RecentMemoryMB = u.mb
	if u.below(o.MemoryMB) {
		o.Warnings = append(o.Warnings, Warning{Code: WarnMemoryBelowUse, Message: u.warning(o.MemoryMB)})
	}
}
