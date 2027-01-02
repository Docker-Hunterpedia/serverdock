package dbhealth

import (
	"strings"
	"testing"

	"github.com/Docker-Hunterpedia/serverdock/internal/agentops"
)

func TestFindings(t *testing.T) {
	n := func(v int64) *int64 { return &v }
	f := func(v float64) *float64 { return &v }
	for name, c := range map[string]struct {
		r    agentops.DBHealthResult
		free *int64
		want []string
	}{
		"a new database":                  {r: agentops.DBHealthResult{Connections: n(1), MaxConnections: n(100), SizeBytes: n(8 << 20), CacheHitPct: f(20), CacheReads: n(500), LongestS: n(0), IdleTxnS: n(0), Evicted: n(0)}, free: n(1 << 30)},
		"nothing known":                   {},
		"80 of 100":                       {r: agentops.DBHealthResult{Connections: n(80), MaxConnections: n(100)}},
		"81 of 100":                       {r: agentops.DBHealthResult{Connections: n(81), MaxConnections: n(100)}, want: []string{"81 of 100 connections"}},
		"a very small limit":              {r: agentops.DBHealthResult{Connections: n(5), MaxConnections: n(6)}},
		"a small limit that is full":      {r: agentops.DBHealthResult{Connections: n(5), MaxConnections: n(5)}, want: []string{"5 of 5"}},
		"a query of 5 minutes":            {r: agentops.DBHealthResult{LongestS: n(300)}},
		"a query of 6 minutes":            {r: agentops.DBHealthResult{LongestS: n(360)}, want: []string{"run for 6 minutes"}},
		"idle for 16 minutes":             {r: agentops.DBHealthResult{IdleTxnS: n(960)}, want: []string{"idle for 16 minutes"}},
		"few reads, low hits":             {r: agentops.DBHealthResult{CacheHitPct: f(10), CacheReads: n(99_999)}},
		"many reads, low hits":            {r: agentops.DBHealthResult{CacheHitPct: f(75), CacheReads: n(100_000)}, want: []string{"75 %"}},
		"redis removed keys":              {r: agentops.DBHealthResult{Evicted: n(3)}, want: []string{"removed 3 keys"}},
		"a disk with less room":           {r: agentops.DBHealthResult{SizeBytes: n(3 << 30)}, free: n(1 << 30), want: []string{"1.0 GB free"}},
		"the free room is not known":      {r: agentops.DBHealthResult{SizeBytes: n(3 << 30)}},
		"at most five, the disk is first": {r: agentops.DBHealthResult{SizeBytes: n(2), Connections: n(100), MaxConnections: n(100), LongestS: n(999), IdleTxnS: n(9999), Evicted: n(1), CacheHitPct: f(1), CacheReads: n(1 << 30)}, free: n(1), want: []string{"disk", "100 of 100", "run for", "idle for", "removed"}},
	} {
		got := Findings(c.r, c.free)
		if len(got) != len(c.want) {
			t.Errorf("%s: %+v", name, got)
			continue
		}
		for i, w := range c.want {
			if !strings.Contains(got[i].Text, w) || got[i].Try == "" {
				t.Errorf("%s: %+v, want %q", name, got[i], w)
			}
		}
	}
}
