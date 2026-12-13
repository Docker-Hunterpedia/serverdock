package agentupgrade

import (
	"fmt"
	"os"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/release"
)

// Guard is `upgrade-guard`: the OLD program, run as ExecStartPre before every start while .prev
// exists. It acts only on an upgrade.json whose From is own, and it never fails the start (the
// unit's ExecStartPre has a "-"): a guard that cannot decide leaves things as they are.
//
//   - phase trial or kept_below_floor_risk: it counts the start (only starts within CountWindow of the
//     last counted one); at the fourth start (three failed attempts recorded) it rolls back;
//   - phase hub_timeout: it rolls back when the verified floor is not above own's version, and
//     otherwise keeps the new program and records kept_below_floor_risk (crashes still roll back).
//
// A swap that never finished (the current program is still the old file) is recorded and the
// leftovers are removed; nothing is counted.
func Guard(l Layout, own string, h Hooks) (State, bool, error) {
	s, ok, err := ReadState(l)
	if err != nil || !ok || s.From != own {
		return State{}, false, err
	}
	if !IsLive(s.Phase) {
		return s, false, nil
	}
	unlock, skip, err := tryLock(l)
	if skip || err != nil {
		return s, false, err
	}
	defer unlock()
	if s, ok, err = ReadState(l); err != nil || !ok || s.From != own || !IsLive(s.Phase) {
		return s, false, err
	}
	pst, perr := os.Stat(l.Prev())
	cst, cerr := os.Stat(l.Binary)
	if perr != nil {
		return s, false, nil // no .prev: nothing to roll back to
	}
	if cerr == nil && os.SameFile(pst, cst) {
		// The swap was cut off before the rename: the old program is still the program.
		if err := restoreProxyState(l); err != nil {
			return s, false, err
		}
		removeLeftovers(l)
		s.Phase, s.Reason, s.At = PhaseRolledBack, "the swap did not finish; the old program was never replaced", stamp(h.now())
		return s, true, WriteState(l, s)
	}
	switch s.Phase {
	case PhaseHubTimeout:
		below := floorAbove(s.Floor, own)
		if !below {
			return rollback(l, s, "ServerDock did not answer within five minutes of the start", h)
		}
		// Kept: the count of failed starts begins again from here.
		s.Phase, s.At, s.Attempts, s.LastAttemptAt = PhaseKeptBelow, stamp(h.now()), 0, ""
		s.Reason = "no session with ServerDock within five minutes; kept, because the old version " + own + " is below the security floor " + s.Floor
		return s, true, WriteState(l, s)
	}
	// Only starts that follow each other closely are failures of one program: a start long after the
	// last counted one begins a new count.
	now := h.now()
	if s.Attempts > 0 {
		if at, err := time.Parse(time.RFC3339, s.LastAttemptAt); err != nil || now.Sub(at) > CountWindow {
			s.Attempts = 0
		}
	}
	if s.Attempts >= MaxAttempts {
		reason := fmt.Sprintf("the new program failed to start %d times", MaxAttempts)
		if floorAbove(s.Floor, own) {
			reason += "; the old version " + own + " is below the security floor " + s.Floor
		}
		return rollback(l, s, reason, h)
	}
	s.Attempts++
	s.LastAttemptAt = stamp(now)
	return s, false, WriteState(l, s)
}

func floorAbove(floor, own string) bool {
	if floor == "" {
		return false
	}
	c, err := release.CompareVersions(floor, own)
	return err == nil && c > 0
}

// rollback puts the old program back and records why. The proxy state of the old program comes
// first and the rename of the program second, each repeatable: a kill between them leaves a state
// that the next guard run (or the old program's own start, see Reconcile) finishes.
func rollback(l Layout, s State, reason string, h Hooks) (State, bool, error) {
	if err := restoreProxyState(l); err != nil {
		return s, false, err
	}
	if err := h.step(StepRollbackProxyState); err != nil {
		return s, false, err
	}
	if err := os.Rename(l.Prev(), l.Binary); err != nil {
		return s, false, fmt.Errorf("putting the old program back: %w", err)
	}
	if err := syncDir(parent(l.Binary)); err != nil {
		return s, true, err
	}
	// Only now does the proxy-state copy go, with the other leftovers.
	removeLeftovers(l)
	if err := h.step(StepRollbackBinary); err != nil {
		return s, true, err
	}
	s.Phase, s.Reason, s.At = PhaseRolledBack, reason, stamp(h.now())
	return s, true, WriteState(l, s)
}
