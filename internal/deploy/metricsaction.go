package deploy

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"math"
	"os"
	"sort"
	"strings"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/actions"
	"github.com/Docker-Hunterpedia/serverdock/internal/alerts"
	"github.com/Docker-Hunterpedia/serverdock/internal/checks"
	"github.com/Docker-Hunterpedia/serverdock/internal/metrics"
	"github.com/Docker-Hunterpedia/serverdock/internal/store"
)

// RunningTargets lists the running containers of the state map: what the metrics
// collector reads (plan 0011). A container being replaced and its candidate are both
// running during a switch; their figures add up, as both use the host.
func (r *Routes) RunningTargets() []metrics.Target {
	var out []metrics.Target
	for _, c := range r.state.snapshot() {
		if c.State == StateRunning || c.State == StateRestarting {
			out = append(out, metrics.Target{ID: c.ID, Service: c.Service, Process: c.Process})
		}
	}
	return out
}

// MetricsIn is the input of metrics.service.
type MetricsIn struct {
	Service string `json:"service" doc:"<project>/<service>"`
	Range   string `json:"range,omitempty" doc:"1h (default), 24h or 30d"`
}

// Validate implements actions.Validator.
func (in MetricsIn) Validate() error {
	if _, _, err := splitRef(in.Service); err != nil {
		return err
	}
	switch in.Range {
	case "", "1h", "24h", "30d":
		return nil
	}
	return errors.New("range must be 1h, 24h or 30d")
}

// MetricPoint is one sample; a figure that was not read is null, never 0.
type MetricPoint struct {
	T        time.Time `json:"t"`
	CPUPct   *float64  `json:"cpu_pct"`
	MemBytes *int64    `json:"mem_bytes"`
}

// MetricsOut is the output of metrics.service.
type MetricsOut struct {
	Service string `json:"service"`
	Range   string `json:"range"`
	StepS   int    `json:"step_s" doc:"15 for 1h, 60 for 24h, 600 for 30d"`
	// Collected is false when the collector is off or the service is over the series cap.
	Collected bool          `json:"collected"`
	Points    []MetricPoint `json:"points"`
	// Latest is the newest sample of the last minute, if any.
	Latest        *MetricPoint `json:"latest,omitempty"`
	MemLimitBytes *int64       `json:"mem_limit_bytes,omitempty"`
	Note          string       `json:"note,omitempty"`
}

// MetricsDeps are what metrics.service needs. Collector nil means metrics are off.
type MetricsDeps struct {
	DB        *store.Store
	Collector *metrics.Collector
	Now       func() time.Time
}

func toPoint(p metrics.Point) MetricPoint {
	mp := MetricPoint{T: time.Unix(p.T, 0).UTC()}
	if !math.IsNaN(float64(p.CPU)) {
		v := math.Round(float64(p.CPU)*10) / 10
		mp.CPUPct = &v
	}
	if p.Mem >= 0 {
		m := p.Mem
		mp.MemBytes = &m
	}
	return mp
}

// RegisterMetricsActions adds metrics.service (plan 0011): a plain read with read
// scope, so read tokens and MCP see it too (CPU and memory are not secret).
func RegisterMetricsActions(r *actions.Registry, d MetricsDeps) {
	if d.Now == nil {
		d.Now = time.Now
	}
	registerMetricsTop(r, d)
	actions.Register(r, actions.Def[MetricsIn, MetricsOut]{
		Name: "metrics.service", Summary: "A service's CPU (% of one core) and memory over the last hour, day or 30 days. Unknown samples are null.",
		Risk: actions.RiskRead, Scope: actions.ScopeRead,
		Execute: func(ctx context.Context, _ actions.Call, in MetricsIn) (MetricsOut, error) {
			project, name, _ := splitRef(in.Service)
			var id int64
			var memMB sql.NullInt64
			var server, snapshot sql.NullString
			err := d.DB.R.QueryRowContext(ctx, `SELECT s.id, s.memory_mb, p.server_name, d.snapshot_json FROM services s JOIN projects p ON p.id = s.project_id
				LEFT JOIN deploys d ON d.id = s.active_deploy_id WHERE p.name = ? AND s.name = ?`, project, name).Scan(&id, &memMB, &server, &snapshot)
			if errors.Is(err, sql.ErrNoRows) {
				return MetricsOut{}, actions.NotFound("no service %s/%s", project, name)
			}
			if err != nil {
				return MetricsOut{}, err
			}
			if server.Valid {
				// Samples come from this server's own Docker only: a remote service has none, and
				// "no samples" must never read as zero (plan 0031 D6).
				return MetricsOut{}, actions.Conflict("metrics are not available for servers other than this one yet (%s runs on %s)", project+"/"+name, server.String)
			}
			if err := refuseStatic(ctx, d.DB.R, id); err != nil {
				return MetricsOut{}, err
			}
			rng := in.Range
			if rng == "" {
				rng = "1h"
			}
			out := MetricsOut{Service: project + "/" + name, Range: rng, StepS: 15, Points: []MetricPoint{}}
			out.MemLimitBytes = serviceMemLimit(memMB, snapshot.String)
			if d.Collector == nil {
				out.Note = "Metrics are not collected on this server."
				return out, nil
			}
			now := d.Now()
			fine, collected := d.Collector.Fine(id, now.Add(-time.Minute))
			if !collected {
				out.Note = fmt.Sprintf("Not collected: ServerDock collects at most %d services.", metrics.MaxSeries)
				return out, nil
			}
			out.Collected = true
			if len(fine) > 0 {
				lp := toPoint(fine[len(fine)-1])
				out.Latest = &lp
			}
			var pts []metrics.Point
			switch rng {
			case "30d":
				out.StepS = 600
				if pts, err = d.Collector.Coarse(ctx, id, now.Add(-30*24*time.Hour)); err != nil {
					return MetricsOut{}, err
				}
			case "24h":
				// One point a minute (every 4th sample) keeps the answer near 100 KB.
				out.StepS = 60
				all, _ := d.Collector.Fine(id, now.Add(-24*time.Hour))
				for i := len(all) - 1; i >= 0; i -= 4 {
					pts = append(pts, all[i])
				}
				for a, b := 0, len(pts)-1; a < b; a, b = a+1, b-1 {
					pts[a], pts[b] = pts[b], pts[a]
				}
			default:
				pts, _ = d.Collector.Fine(id, now.Add(-time.Hour))
			}
			for _, p := range pts {
				out.Points = append(out.Points, toPoint(p))
			}
			if len(out.Points) == 0 {
				out.Note = "No samples yet: the service has not run in this period, or ServerDock started less than 15 seconds ago."
			}
			return out, nil
		},
	})
}

// serviceMemLimit is the memory limit the usage is compared with, in bytes: the service's own,
// or for a live version of several containers the sum of theirs (nil when one has none).
func serviceMemLimit(memMB sql.NullInt64, snapshot string) *int64 {
	if sum, _, containers := alerts.VersionLimits(snapshot); containers > 1 {
		memMB = sql.NullInt64{Int64: sum, Valid: sum > 0}
	}
	if !memMB.Valid {
		return nil
	}
	b := memMB.Int64 << 20
	return &b
}

// topMax is how many services metrics.top returns unless all are asked for.
const topMax = 5

const procMeminfo = "/proc/meminfo"

// TopIn is the input of metrics.top.
type TopIn struct {
	All bool `json:"all,omitempty" doc:"true: every service that is measured, and each of their containers, instead of the five busiest"`
}

// Validate implements actions.Validator.
func (TopIn) Validate() error { return nil }

// TopContainer is one running container of a service in metrics.top.
type TopContainer struct {
	ID            string   `json:"id" doc:"the container's full id"`
	CPUPct        *float64 `json:"cpu_pct,omitempty" doc:"CPU as a percentage of one core, one decimal; left out when not read"`
	MemBytes      *int64   `json:"mem_bytes,omitempty" doc:"memory without the page cache, in bytes; left out when not read"`
	MemLimitBytes *int64   `json:"mem_limit_bytes,omitempty" doc:"the service's memory limit, in bytes, when it has one; left out for an extra process"`
}

// TopItem is one service in metrics.top. A figure that was not read is left out, never 0.
type TopItem struct {
	Service       string   `json:"service" doc:"<project>/<service>"`
	CPUPct        *float64 `json:"cpu_pct,omitempty" doc:"CPU as a percentage of one core, one decimal; left out when not read"`
	MemBytes      *int64   `json:"mem_bytes,omitempty" doc:"memory without the page cache, in bytes; left out when not read"`
	MemLimitBytes *int64   `json:"mem_limit_bytes,omitempty" doc:"the service's memory limit, in bytes, when it has one"`
}

// TopOut is the output of metrics.top.
type TopOut struct {
	Collected bool      `json:"collected" doc:"false when the collector is off"`
	Note      string    `json:"note,omitempty"`
	Items     []TopItem `json:"items" doc:"by CPU (highest first, unknown last), then memory: at most 5 services, or all measured ones with all"`
	// Containers is filled only when all are asked for.
	Containers []TopContainer `json:"containers,omitempty" doc:"with all: the running containers of these services"`
	// MemTotalBytes is what a service without a limit can be measured against.
	MemTotalBytes *int64 `json:"mem_total_bytes,omitempty" doc:"with all: the server's memory, in bytes; left out when not read"`
}

// registerMetricsTop adds metrics.top (plan 0017 D4): the busiest services in one call, so
// the Overview does not ask metrics.service once per service.
func registerMetricsTop(r *actions.Registry, d MetricsDeps) {
	actions.Register(r, actions.Def[TopIn, TopOut]{
		Name: "metrics.top", Summary: "The five busiest services right now: CPU (% of one core) and memory from the newest sample of the last minute. Unknown figures are left out. With all, every measured service and its containers.",
		Risk: actions.RiskRead, Scope: actions.ScopeRead,
		Execute: func(ctx context.Context, _ actions.Call, in TopIn) (TopOut, error) {
			out := TopOut{Items: []TopItem{}}
			if d.Collector == nil {
				out.Note = "Metrics are not collected on this server."
				return out, nil
			}
			out.Collected = true
			latest := d.Collector.Latest(d.Now().Add(-time.Minute))
			if len(latest) == 0 {
				return out, nil
			}
			ids := make([]int64, 0, len(latest))
			for id := range latest {
				ids = append(ids, id)
			}
			sort.Slice(ids, func(i, j int) bool { return ids[i] < ids[j] })
			args := make([]any, len(ids))
			for i, id := range ids {
				args[i] = id
			}
			rows, err := d.DB.R.QueryContext(ctx, `SELECT s.id, p.name, s.name, s.memory_mb, d.snapshot_json FROM services s JOIN projects p ON p.id = s.project_id
				LEFT JOIN deploys d ON d.id = s.active_deploy_id WHERE p.server_name IS NULL AND s.id IN (`+
				strings.TrimSuffix(strings.Repeat("?,", len(ids)), ",")+`)`, args...)
			if err != nil {
				return TopOut{}, err
			}
			defer rows.Close()
			var items []TopItem
			limits := map[int64]*int64{} // the services listed, with their memory limit
			for rows.Next() {            // an id with no row is a deleted service: it is skipped before the cap
				var id int64
				var project, name string
				var memMB sql.NullInt64
				var snapshot sql.NullString
				if err := rows.Scan(&id, &project, &name, &memMB, &snapshot); err != nil {
					return TopOut{}, err
				}
				mp := toPoint(latest[id])
				it := TopItem{Service: project + "/" + name, CPUPct: mp.CPUPct, MemBytes: mp.MemBytes}
				it.MemLimitBytes = serviceMemLimit(memMB, snapshot.String)
				limits[id] = it.MemLimitBytes
				items = append(items, it)
			}
			if err := rows.Err(); err != nil {
				return TopOut{}, err
			}
			sort.Slice(items, func(i, j int) bool { return topLess(items[i], items[j]) })
			if !in.All {
				out.Items = items[:min(len(items), topMax)]
				return out, nil
			}
			out.Items = append(out.Items, items...)
			if b, err := os.ReadFile(procMeminfo); err == nil {
				if m := checks.ParseMeminfo(b); m.HasMemTotal {
					total := int64(m.MemTotal)
					out.MemTotalBytes = &total
				}
			}
			for cid, b := range d.Collector.Boxes(d.Now().Add(-time.Minute)) {
				limit, listed := limits[b.Service]
				if !listed {
					continue
				}
				if b.Process {
					limit = nil
				}
				mp := toPoint(b.Point)
				out.Containers = append(out.Containers, TopContainer{ID: cid, CPUPct: mp.CPUPct, MemBytes: mp.MemBytes, MemLimitBytes: limit})
			}
			sort.Slice(out.Containers, func(i, j int) bool { return out.Containers[i].ID < out.Containers[j].ID })
			return out, nil
		},
	})
}

// topLess orders by CPU descending (unknown last), then memory descending (unknown last),
// then name, so the answer is the same every time.
func topLess(a, b TopItem) bool {
	switch {
	case (a.CPUPct == nil) != (b.CPUPct == nil):
		return a.CPUPct != nil
	case a.CPUPct != nil && *a.CPUPct != *b.CPUPct:
		return *a.CPUPct > *b.CPUPct
	case (a.MemBytes == nil) != (b.MemBytes == nil):
		return a.MemBytes != nil
	case a.MemBytes != nil && *a.MemBytes != *b.MemBytes:
		return *a.MemBytes > *b.MemBytes
	}
	return a.Service < b.Service
}
