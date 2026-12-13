package agentupgrade

import (
	"errors"
	"fmt"
	"os"

	"github.com/Docker-Hunterpedia/serverdock/internal/release"
)

// Guard is `upgrade-guard`: the OLD program, run as ExecStartPre before every start while .prev
// exists. It acts only on an upgrade.json whose From is own, and it never fails the start (the
// unit's ExecStartPre has a "-"): a guard that cannot decide leaves things as they are.
//
//   - phase trial or kept_below_floor_risk: it counts the start; at the fourth start (three failed
//     attempts recorded) it rolls back;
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
	switch s.Phase {
	case PhaseTrial, PhaseHubTimeout, PhaseKeptBelow:
	default:
		return s, false, nil
	}
	pst, perr := os.Stat(l.Prev())
	cst, cerr := os.Stat(l.Binary)
	if perr != nil {
		return s, false, nil // no .prev: nothing to roll back to
	}
	if cerr == nil && os.SameFile(pst, cst) {
		// The swap was cut off before the rename: the old program is still the program.
		_ = os.Remove(l.Prev())
		_ = os.Remove(l.New())
		s.Phase, s.Reason, s.At = PhaseRolledBack, "the swap did not finish; the old program was never replaced", stamp(h.now())
		return s, true, WriteState(l, s)
	}
	switch s.Phase {
	case PhaseHubTimeout:
		below := floorAbove(s.Floor, own)
		if !below {
			return rollback(l, s, "the hub did not answer within five minutes of the start", h)
		}
		s.Phase, s.At = PhaseKeptBelow, stamp(h.now())
		s.Reason = "no hub session within five minutes; kept, because the old version " + own + " is below the security floor " + s.Floor
		return s, true, WriteState(l, s)
	}
	if s.Attempts >= MaxAttempts {
		reason := fmt.Sprintf("the new program failed to start %d times", MaxAttempts)
		if floorAbove(s.Floor, own) {
			reason += "; the old version " + own + " is below the security floor " + s.Floor
		}
		return rollback(l, s, reason, h)
	}
	s.Attempts++
	return s, false, WriteState(l, s)
}

func floorAbove(floor, own string) bool {
	if floor == "" {
		return false
	}
	c, err := release.CompareVersions(floor, own)
	return err == nil && c > 0
}

// rollback puts .prev back as the program, restores the proxy state the old program wrote and
// records why. The rename comes first: with it done the old program is the one that starts.
func rollback(l Layout, s State, reason string, h Hooks) (State, bool, error) {
	if err := os.Rename(l.Prev(), l.Binary); err != nil {
		return s, false, fmt.Errorf("putting the old program back: %w", err)
	}
	if err := syncDir(parent(l.Binary)); err != nil {
		return s, true, err
	}
	prevState := l.Data + "/" + ProxyStatePrev
	if _, err := os.Lstat(prevState); err == nil {
		if err := os.Rename(prevState, l.Data+"/"+ProxyStateFile); err != nil {
			return s, true, fmt.Errorf("restoring the proxy state: %w", err)
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return s, true, err
	}
	s.Phase, s.Reason, s.At = PhaseRolledBack, reason, stamp(h.now())
	_ = os.Remove(l.New())
	return s, true, WriteState(l, s)
}
