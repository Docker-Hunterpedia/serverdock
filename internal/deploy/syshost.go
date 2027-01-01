package deploy

import (
	"context"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/actions"
	"github.com/Docker-Hunterpedia/serverdock/internal/agent"
	"github.com/Docker-Hunterpedia/serverdock/internal/checks"
)

// SystemHostTTL is how long system.host keeps its answer: lazy, like system.checks (the
// age is checked on read, there is no timer).
const SystemHostTTL = 5 * time.Second

const (
	hostNameMax = 64
	meminfoMax  = 64 << 10
	osNameMax   = 64
	osReleaseRd = 4 << 10 // the most of /etc/os-release that is read
	procSmallRd = 4 << 10 // /proc/loadavg, /proc/uptime and the CPU list
)

// SystemHostOut is the output of system.host (plan 0016 D14). It is the same for every
// caller. Every field is optional: one that could not be read is left out. Errors
// carry paths, so none is ever returned.
type SystemHostOut struct {
	Hostname          string  `json:"hostname,omitempty" doc:"the host's name, cleaned and at most 64 characters; left out when ServerDock runs in a container (the name there is the container's id)"`
	MemTotalBytes     *uint64 `json:"mem_total_bytes,omitempty" doc:"memory in the host, in bytes; present together with mem_available_bytes or not at all"`
	MemAvailableBytes *uint64 `json:"mem_available_bytes,omitempty" doc:"memory that can be used without swapping (MemAvailable), in bytes"`
	DiskTotalBytes    *uint64 `json:"disk_total_bytes,omitempty" doc:"size of the file system holding ServerDock's data, in bytes; present together with disk_free_bytes or not at all"`
	DiskFreeBytes     *uint64 `json:"disk_free_bytes,omitempty" doc:"bytes an unprivileged writer may use on that file system"`

	SampledAt      time.Time   `json:"sampled_at" doc:"when this answer was read (it is kept for 5 seconds); the UI's updated and since times use it"`
	OSName         string      `json:"os_name,omitempty" doc:"the distribution's PRETTY_NAME (else NAME), cleaned and at most 64 characters; left out when ServerDock runs in a container"`
	TimeZone       string      `json:"time_zone,omitempty" doc:"the zone of the server's clock, such as Europe/Berlin; left out when ServerDock runs in a container or when it cannot be read"`
	UptimeSeconds  *int64      `json:"uptime_seconds,omitempty" doc:"seconds since the host started (/proc/uptime)"`
	CPUCount       *int        `json:"cpu_count,omitempty" doc:"online CPUs (/sys/devices/system/cpu/online)"`
	CPUUsedPct     *float64    `json:"cpu_used_pct,omitempty" doc:"share of all CPUs in use, 0 to 100 with one decimal, averaged over cpu_window_ms; present together with cpu_window_ms or not at all; absent for the first 15 seconds after start"`
	CPUWindowMS    *int64      `json:"cpu_window_ms,omitempty" doc:"how long the cpu_used_pct average covers, in milliseconds (about 15000)"`
	LoadAvg        *[3]float64 `json:"load_avg,omitempty" doc:"the 1, 5 and 15 minute load averages"`
	SwapTotalBytes *uint64     `json:"swap_total_bytes,omitempty" doc:"swap in the host, in bytes; 0 means no swap is set up; present together with swap_free_bytes or not at all"`
	SwapFreeBytes  *uint64     `json:"swap_free_bytes,omitempty" doc:"swap not in use, in bytes (never more than the total)"`
}

// SystemHostDeps are what system.host needs. It touches no Docker and no agent: one
// hostname call, one read of /proc/meminfo and one statfs of DATA, at most once per 30 s.
type SystemHostDeps struct {
	// FS is the file system the two reads go through (checks.OSFS{} in production).
	FS checks.FS
	// Data is DATA itself (never a parent).
	Data string
	// InContainer was worked out once at start (checks.RunningInContainer).
	InContainer bool
	// Hostname is os.Hostname by default.
	Hostname func() (string, error)
	// LocalTime is what /etc/localtime points at, by default.
	LocalTime func() (string, error)
	Now       func() time.Time
	// HostCPU is the metrics collector's host CPU figure (Collector.HostCPU). nil, or ok
	// false, leaves the CPU fields out: system.host never waits and never samples.
	HostCPU func() (pct float64, window time.Duration, ok bool)
}

type sysHost struct {
	SystemHostDeps
	mu  sync.Mutex // guards at, val and ok; never held across the reads
	at  time.Time
	val SystemHostOut
	ok  bool
	sem chan struct{} // one reader at a time; the others wait in a select against their own context
}

// RegisterSystemHost registers system.host (plan 0016 D14): read scope, the same answer
// for every actor, kept for 5 seconds.
func RegisterSystemHost(r *actions.Registry, deps SystemHostDeps) {
	if deps.Now == nil {
		deps.Now = time.Now
	}
	if deps.Hostname == nil {
		deps.Hostname = os.Hostname
	}
	if deps.LocalTime == nil {
		deps.LocalTime = func() (string, error) { return os.Readlink("/etc/localtime") }
	}
	s := &sysHost{SystemHostDeps: deps, sem: make(chan struct{}, 1)}
	actions.Register(r, actions.Def[actions.None, SystemHostOut]{
		Name: "system.host", Summary: "The host's name, system, uptime, CPU use, load, memory, swap and the disk holding ServerDock's data, for the Overview. Any field that cannot be read is left out, never shown as 0. Kept for 5 seconds.",
		Risk: actions.RiskRead, Scope: actions.ScopeRead,
		Execute: func(ctx context.Context, _ actions.Call, _ actions.None) (SystemHostOut, error) { return s.get(ctx) },
	})
}

func (s *sysHost) cached() (SystemHostOut, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	now := s.Now()
	// A clock that went backwards (at is in the future) reads again.
	if s.ok && now.Sub(s.at) < SystemHostTTL && !s.at.After(now) {
		return s.val, true
	}
	return SystemHostOut{}, false
}

func (s *sysHost) get(ctx context.Context) (SystemHostOut, error) {
	if v, ok := s.cached(); ok {
		return v, nil
	}
	select {
	case s.sem <- struct{}{}:
	case <-ctx.Done():
		return SystemHostOut{}, actions.Unavailable("could not read the host facts")
	}
	defer func() { <-s.sem }()
	if v, ok := s.cached(); ok {
		return v, nil
	}
	var out SystemHostOut
	if !s.InContainer {
		if h, err := s.Hostname(); err == nil {
			out.Hostname = agent.CleanText(h, hostNameMax)
		}
		if to, err := s.LocalTime(); err == nil {
			out.TimeZone = zoneOf(to)
		}
	}
	var mi checks.Meminfo // read once; the swap fields come from it too
	if b, err := s.FS.ReadFile("/proc/meminfo", meminfoMax); err == nil {
		mi = checks.ParseMeminfo(b)
		if m := mi; m.HasMemTotal && m.HasMemAvailable && m.MemTotal > 0 {
			t, a := m.MemTotal, min(m.MemAvailable, m.MemTotal)
			out.MemTotalBytes, out.MemAvailableBytes = &t, &a
		}
	}
	if total, free, err := s.FS.DiskSize(s.Data); err == nil && total > 0 {
		f := min(free, total)
		out.DiskTotalBytes, out.DiskFreeBytes = &total, &f
	}
	s.readUsage(&out, mi)
	out.SampledAt = s.Now().UTC()
	s.mu.Lock()
	s.at, s.val, s.ok = out.SampledAt, out, true
	s.mu.Unlock()
	return out, nil
}

// zoneOf is the zone a link into the zone files names, or "" when it is not one.
func zoneOf(link string) string {
	_, zone, ok := strings.Cut(link, "/zoneinfo/")
	if !ok || len(zone) > osNameMax {
		return ""
	}
	for _, c := range zone {
		if (c < 'a' || c > 'z') && (c < 'A' || c > 'Z') && (c < '0' || c > '9') && !strings.ContainsRune("/_+-", c) {
			return ""
		}
	}
	return zone
}

// readUsage adds the plan 0017 fields. Each read that fails leaves out only its own.
func (s *sysHost) readUsage(out *SystemHostOut, m checks.Meminfo) {
	if !s.InContainer {
		if b, err := s.FS.ReadFile("/etc/os-release", osReleaseRd); err == nil {
			if n := agent.CleanText(checks.ParseOSRelease(b).OSName(), osNameMax); n != "" {
				out.OSName = n
			}
		}
	}
	if b, err := s.FS.ReadFile("/proc/uptime", procSmallRd); err == nil {
		if v, ok := checks.ParseUptime(b); ok && v < 1<<40 {
			u := int64(v)
			out.UptimeSeconds = &u
		}
	}
	if b, err := s.FS.ReadFile("/sys/devices/system/cpu/online", procSmallRd); err == nil {
		if n, ok := checks.ParseCPUList(b); ok {
			out.CPUCount = &n
		}
	}
	if b, err := s.FS.ReadFile("/proc/loadavg", procSmallRd); err == nil {
		if l, ok := checks.ParseLoadavg(b); ok {
			out.LoadAvg = &l
		}
	}
	if m.HasSwapTotal && m.HasSwapFree {
		t, f := m.SwapTotal, min(m.SwapFree, m.SwapTotal)
		out.SwapTotalBytes, out.SwapFreeBytes = &t, &f
	}
	if s.HostCPU != nil {
		if pct, win, ok := s.HostCPU(); ok && pct >= 0 && pct <= 100 && win > 0 {
			ms := win.Milliseconds()
			out.CPUUsedPct, out.CPUWindowMS = &pct, &ms
		}
	}
}
