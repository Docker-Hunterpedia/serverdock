package agentupgrade

import (
	"errors"
	"fmt"
	"os"
)

// Steps of the rollback, for Hooks.Step (a test kills the rollback there).
const (
	StepRollbackProxyState = 11 // the proxy state of the old program is back
	StepRollbackBinary     = 12 // the old program is the program again
)

// removeLeftovers removes what an upgrade that did not take leaves: the new program, the kept old
// one, and the proxy-state copy. A file that is not there is fine.
func removeLeftovers(l Layout) {
	for _, p := range []string{
		l.New(), l.Prev(), l.Prev() + ".tmp",
		l.Data + "/" + ProxyStatePrev, l.Data + "/" + ProxyStatePrev + ".tmp",
	} {
		_ = os.Remove(p)
	}
	_ = syncDir(parent(l.Binary))
}

// restoreProxyState puts proxy-state.prev.json back as proxy-state.json when the copy exists:
// the new program may have saved a file the old one cannot read. It is repeatable: with the copy
// gone it does nothing.
func restoreProxyState(l Layout) error {
	prev := l.Data + "/" + ProxyStatePrev
	if _, err := os.Lstat(prev); errors.Is(err, os.ErrNotExist) {
		return nil
	} else if err != nil {
		return err
	}
	if err := os.Rename(prev, l.Data+"/"+ProxyStateFile); err != nil {
		return fmt.Errorf("restoring the proxy state: %w", err)
	}
	return syncDir(l.Data)
}

// IsLive reports whether a phase is one an upgrade is still in (trial, hub_timeout, kept_below_floor_risk).
func IsLive(phase string) bool {
	return phase == PhaseTrial || phase == PhaseHubTimeout || phase == PhaseKeptBelow
}

// Reconcile runs when the agent program starts, before the proxy state is restored. An upgrade.json
// whose From is this program's own version and whose phase is still live describes a swap that did
// not take (the process was killed between the steps of the swap, or between the steps of a
// rollback): the program that is running is the old one. It puts the proxy state of the old
// program back, removes the leftovers and records rolled_back, so the next upgrade is accepted
// (plan 0032 D5). It returns true when it changed anything.
func Reconcile(l Layout, own string, h Hooks) (State, bool, error) {
	s, ok, err := ReadState(l)
	if err != nil || !ok || s.From != own || !IsLive(s.Phase) {
		return State{}, false, err
	}
	if err := restoreProxyState(l); err != nil {
		return s, false, err
	}
	removeLeftovers(l)
	s.Phase, s.Reason, s.At = PhaseRolledBack, "the swap did not take: the old program was never replaced", stamp(h.now())
	return s, true, WriteState(l, s)
}

// abortSwap undoes a swap that failed before the new program was put in place: the old program is
// still running (and may have saved newer proxy state, so that file is left alone), the leftovers
// go and upgrade.json says rolled_back. cause is returned wrapped.
func abortSwap(l Layout, from, to, floor string, h Hooks, cause error) error {
	removeLeftovers(l)
	now := stamp(h.now())
	s := State{From: from, To: to, Floor: floor, Phase: PhaseRolledBack, StartedAt: now, At: now,
		Reason: "the swap failed before the old program was replaced; nothing changed"}
	if err := WriteState(l, s); err != nil {
		return fmt.Errorf("%w (and upgrade.json could not be updated: %v)", cause, err)
	}
	return cause
}
