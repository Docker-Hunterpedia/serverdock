package dbhealth

import (
	"fmt"

	"github.com/Docker-Hunterpedia/serverdock/internal/agentops"
)

// Finding is one thing that stands out in a reading, with what to try.
type Finding struct {
	Text string `json:"text"`
	Try  string `json:"try"`
}

// The limits of the rules (plan 0064 A5).
const (
	connectionsPct = 80
	connectionsMin = 10 // used, below which a small limit does not warn until it is full
	longQueryS     = 5 * 60
	idleTxnS       = 15 * 60
	cacheHitPct    = 90
	cacheReadsMin  = 100_000
	findingsMax    = 5
)

func amount(b int64) string {
	if b >= 1<<30 {
		return fmt.Sprintf("%.1f GB", float64(b)/(1<<30))
	}
	return fmt.Sprintf("%d MB", (b+1<<20-1)>>20)
}

func lasted(s int64) string {
	if s >= 2*3600 {
		return fmt.Sprintf("%d hours", s/3600)
	}
	return fmt.Sprintf("%d minutes", s/60)
}

// Findings are at most five sentences from fixed rules. A number that is not known makes no
// finding. diskFree is the free room of this server's disk, nil when not known.
func Findings(r agentops.DBHealthResult, diskFree *int64) []Finding {
	out := []Finding{}
	add := func(try, format string, a ...any) {
		out = append(out, Finding{Text: fmt.Sprintf(format, a...), Try: try})
	}
	if diskFree != nil && r.SizeBytes != nil && *diskFree < *r.SizeBytes {
		add("Free disk space on the server. A copy or an upgrade of this database needs room.",
			"The disk has %s free, less than the database is large (%s).", amount(*diskFree), amount(*r.SizeBytes))
	}
	if used, limit := r.Connections, r.MaxConnections; used != nil && limit != nil && *limit > 0 &&
		*used*100 > *limit*connectionsPct && (*used >= connectionsMin || *used >= *limit) {
		add("Check for an app that opens many connections and does not close them.",
			"%d of %d connections are used.", *used, *limit)
	}
	if r.LongestS != nil && *r.LongestS > longQueryS {
		add("It can be a backup. If it is not expected, restart the app that sent it.", "A query has run for %s.", lasted(*r.LongestS))
	}
	if r.IdleTxnS != nil && *r.IdleTxnS > idleTxnS {
		add("Find the app that does not end its transactions. It can block other work.",
			"A transaction (a piece of work an app started and did not finish) has been open and idle for %s.", lasted(*r.IdleTxnS))
	}
	if r.Evicted != nil && *r.Evicted > 0 {
		add("Give it more memory, or store less in it.", "Redis has removed %d keys to make room.", *r.Evicted)
	}
	if r.CacheHitPct != nil && r.CacheReads != nil && *r.CacheReads >= cacheReadsMin && *r.CacheHitPct < cacheHitPct {
		add("Give the database more memory, or look for a query that reads a whole table.",
			"Only %.0f %% of reads were found in memory.", *r.CacheHitPct)
	}
	return out[:min(len(out), findingsMax)]
}
