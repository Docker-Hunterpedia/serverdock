// Package terminal is the web terminal (docs/plans/0047). This file is the list of the
// terminals that are open in this process, so that whatever takes a person's access away can
// end them at once. It costs nothing while none is open: no goroutine, no timer.
package terminal

import "sync"

// Reason is why a terminal ended: the values of terminal_sessions.end_reason.
type Reason string

// Reasons.
const (
	Closed           Reason = "closed"
	Exited           Reason = "exited"
	Idle             Reason = "idle"
	TimeLimit        Reason = "time_limit"
	SignedOut        Reason = "signed_out"
	EndedByAdmin     Reason = "ended_by_admin"
	NotOpened        Reason = "not_opened"
	ContainerStopped Reason = "container_stopped"
	ConnectionLost   Reason = "connection_lost"
	PanelRestarted   Reason = "panel_restarted"
	Failed           Reason = "failed"
)

// Info is one open terminal. Service is 0 for the server's shell.
type Info struct {
	ID, Session   string // public ids of the terminal and of the session that opened it
	User, Service int64
}

// Of selects terminals: every field that is set has to match, and a zero Of matches none; All
// selects without another field.
// ExceptSession leaves one session's terminals out of what the other fields select.
type Of struct {
	ID, Session   string
	User, Service int64
	ExceptSession string
	All           bool // every terminal (but ExceptSession's)
}

func (o Of) matches(i Info) bool {
	if !o.All && o.ID == "" && o.Session == "" && o.User == 0 && o.Service == 0 {
		return false
	}
	return (o.ID == "" || o.ID == i.ID) && (o.Session == "" || o.Session == i.Session) &&
		(o.User == 0 || o.User == i.User) && (o.Service == 0 || o.Service == i.Service) &&
		(o.ExceptSession == "" || o.ExceptSession != i.Session)
}

// Registry holds the open terminals. The zero value is ready.
type Registry struct {
	mu   sync.Mutex
	open map[string]entry
}

type entry struct {
	info Info
	end  func(Reason)
}

// Add registers an open terminal; end is called at most once by EndFor and must not block.
// remove is called when the terminal is over, however it ended.
func (r *Registry) Add(i Info, end func(Reason)) (remove func()) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.open == nil {
		r.open = map[string]entry{}
	}
	r.open[i.ID] = entry{i, end}
	return func() {
		r.mu.Lock()
		defer r.mu.Unlock()
		delete(r.open, i.ID)
	}
}

// EndFor ends the selected terminals and says how many there were. A nil Registry has none.
func (r *Registry) EndFor(o Of, why Reason) int {
	if r == nil {
		return 0
	}
	var ends []func(Reason)
	r.mu.Lock()
	for id, e := range r.open {
		if o.matches(e.info) {
			ends = append(ends, e.end)
			delete(r.open, id)
		}
	}
	r.mu.Unlock()
	for _, end := range ends {
		end(why)
	}
	return len(ends)
}
