package deploy

import (
	"context"
	"strings"
	"sync"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/actions"
	"github.com/Docker-Hunterpedia/serverdock/internal/checks"
)

// SystemChecksTTL is how long system.checks keeps its answer. The cache is lazy, like
// system.exposure's: the age is checked on read, and there is no timer.
const SystemChecksTTL = 30 * time.Second

// ServerChecksDocsURL is the docs link of every server check (plan 0009 Revision 11).
// It is a constant, never built from input; docs/install.md has a "Server checks"
// section for it (step 15).
const ServerChecksDocsURL = "https://github.com/Docker-Hunterpedia/serverdock/blob/main/docs/install.md#server-checks"

// SystemCheckOut is one server check. The detail has the advice joined into it.
type SystemCheckOut struct {
	ID     string `json:"id" doc:"supervised, disk-data or clock"`
	State  string `json:"state" doc:"ok, warning, problem (free space below 1 GiB) or unknown"`
	Title  string `json:"title"`
	Detail string `json:"detail"`
	// Command is what helps in a shell, kept out of Detail: the panel has its own button.
	Command string `json:"command,omitempty" doc:"a command that helps on the server, on a disk-data warning or problem; Settings › Housekeeping in the panel cleans up what ServerDock can free"`
	Docs    string `json:"docs" doc:"the documentation link for this check"`
}

// SystemChecksOut is the output of system.checks. It is the same for every caller.
type SystemChecksOut struct {
	Checks []SystemCheckOut `json:"checks"`
}

// SystemChecksDeps are what system.checks needs. It touches no Docker, no agent and no
// program: one statfs of DATA and one Lstat of the timesyncd file.
type SystemChecksDeps struct {
	// FS is the file system the two reads go through (checks.OSFS{} in production).
	FS checks.FS
	// Data is DATA itself (never a parent).
	Data string
	// Supervised was worked out once at start from the environment (checks.Supervised).
	// The environment values themselves are never kept or returned.
	Supervised bool
	Now        func() time.Time
}

type sysChecks struct {
	SystemChecksDeps
	mu  sync.Mutex // guards at, val and ok; never held across the reads
	at  time.Time
	val SystemChecksOut
	ok  bool
	sem chan struct{} // one caller at a time reads; the others wait in a select against their own context
}

// RegisterSystemChecks registers system.checks (plan 0009 D16a): read scope, the same
// answer for every actor, kept for 30 seconds.
func RegisterSystemChecks(r *actions.Registry, deps SystemChecksDeps) {
	if deps.Now == nil {
		deps.Now = time.Now
	}
	s := &sysChecks{SystemChecksDeps: deps, sem: make(chan struct{}, 1)}
	actions.Register(r, actions.Def[actions.None, SystemChecksOut]{
		Name: "system.checks", Summary: "Server checks for the Overview: whether ServerDock looks supervised, the free space where its data is kept, and the clock. Kept for 30 seconds.",
		Risk: actions.RiskRead, Scope: actions.ScopeRead,
		Execute: func(ctx context.Context, _ actions.Call, _ actions.None) (SystemChecksOut, error) { return s.get(ctx) },
	})
}

func (s *sysChecks) cached() (SystemChecksOut, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	now := s.Now()
	if s.ok && now.Sub(s.at) < SystemChecksTTL && !s.at.After(now) {
		return s.val, true
	}
	return SystemChecksOut{}, false
}

func (s *sysChecks) get(ctx context.Context) (SystemChecksOut, error) {
	if v, ok := s.cached(); ok {
		return v, nil
	}
	select {
	case s.sem <- struct{}{}:
	case <-ctx.Done():
		return SystemChecksOut{}, actions.Unavailable("could not read the server checks")
	}
	defer func() { <-s.sem }()
	if v, ok := s.cached(); ok {
		return v, nil
	}
	out := SystemChecksOut{Checks: []SystemCheckOut{
		toCheckOut(checks.SupervisionResult(s.Supervised)),
		s.disk(),
		toCheckOut(checks.ClockResult(s.FS)),
	}}
	s.mu.Lock()
	s.at, s.val, s.ok = s.Now(), out, true
	s.mu.Unlock()
	return out, nil
}

// disk reads the free space of DATA's own file system. A failed read is "unknown" with
// a fixed text: the error carries a path and is not passed on.
func (s *sysChecks) disk() SystemCheckOut {
	free, _, err := s.FS.FreeSpace(s.Data)
	if err != nil {
		return toCheckOut(checks.DiskUnknownResult())
	}
	return toCheckOut(checks.DataDiskResult(free))
}

func toCheckOut(r checks.Result) SystemCheckOut {
	fix, command := r.Fix, ""
	if r.State == checks.Ok {
		fix = ""
	} else if r.ID == checks.IDDiskData && fix != "" {
		fix, command = checks.DiskAdvice, checks.DiskCommand
	}
	return SystemCheckOut{ID: r.ID, State: apiState(r.State), Title: r.Title, Detail: strings.TrimSpace(r.Detail + " " + fix), Command: command, Docs: ServerChecksDocsURL}
}

// apiState maps the CLI's state words to the API's: a free-space level below 1 GiB is
// a "problem" (the CLI's "refuse"), a "warn" is a "warning".
func apiState(s checks.State) string {
	switch s {
	case checks.Ok:
		return "ok"
	case checks.Warn:
		return "warning"
	case checks.Refuse:
		return "problem"
	}
	return "unknown"
}
