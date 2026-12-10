package deploy

import (
	"context"
	"os"
	"sync"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/actions"
	"github.com/Docker-Hunterpedia/serverdock/internal/agent"
	"github.com/Docker-Hunterpedia/serverdock/internal/checks"
)

// SystemHostTTL is how long system.host keeps its answer: lazy, like system.checks (the
// age is checked on read, there is no timer).
const SystemHostTTL = 30 * time.Second

const (
	hostNameMax = 64
	meminfoMax  = 64 << 10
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
	Now      func() time.Time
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
// for every actor, kept for 30 seconds.
func RegisterSystemHost(r *actions.Registry, deps SystemHostDeps) {
	if deps.Now == nil {
		deps.Now = time.Now
	}
	if deps.Hostname == nil {
		deps.Hostname = os.Hostname
	}
	s := &sysHost{SystemHostDeps: deps, sem: make(chan struct{}, 1)}
	actions.Register(r, actions.Def[actions.None, SystemHostOut]{
		Name: "system.host", Summary: "The host's name, memory and the disk holding ServerDock's data, for the Overview. Any field that cannot be read is left out. Kept for 30 seconds.",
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
	}
	if b, err := s.FS.ReadFile("/proc/meminfo", meminfoMax); err == nil {
		if m := checks.ParseMeminfo(b); m.HasMemTotal && m.HasMemAvailable && m.MemTotal > 0 {
			t, a := m.MemTotal, min(m.MemAvailable, m.MemTotal)
			out.MemTotalBytes, out.MemAvailableBytes = &t, &a
		}
	}
	if total, free, err := s.FS.DiskSize(s.Data); err == nil && total > 0 {
		f := min(free, total)
		out.DiskTotalBytes, out.DiskFreeBytes = &total, &f
	}
	s.mu.Lock()
	s.at, s.val, s.ok = s.Now(), out, true
	s.mu.Unlock()
	return out, nil
}
