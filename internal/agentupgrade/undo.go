package agentupgrade

import (
	"errors"
	"fmt"
	"log/slog"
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
// the new program may have saved a file the old one cannot read. It COPIES (temp file, fsync,
// rename onto proxy-state.json) and leaves proxy-state.prev.json where it is: removeLeftovers
// removes it only after the program is back, so a kill in between can run it again. With the copy
// gone it does nothing.
func restoreProxyState(l Layout) error {
	prev := l.Data + "/" + ProxyStatePrev
	if _, err := os.Lstat(prev); errors.Is(err, os.ErrNotExist) {
		return nil
	} else if err != nil {
		return err
	}
	dst := l.Data + "/" + ProxyStateFile
	tmp := dst + ".tmp"
	_ = os.Remove(tmp)
	if err := copyFile(prev, tmp, 0o600); err != nil {
		os.Remove(tmp)
		return fmt.Errorf("restoring the proxy state: %w", err)
	}
	if err := os.Rename(tmp, dst); err != nil {
		os.Remove(tmp)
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
	unlock, skip, err := tryLock(l)
	if skip || err != nil {
		return State{}, false, err
	}
	defer unlock()
	// What was read before the lock may have been settled by its holder.
	if s, ok, err = ReadState(l); err != nil || !ok || s.From != own || !IsLive(s.Phase) {
		return State{}, false, err
	}
	if err := restoreProxyState(l); err != nil {
		return s, false, err
	}
	removeLeftovers(l)
	s.Phase, s.Reason, s.At = PhaseRolledBack, "the old program is running again; the upgrade did not complete", stamp(h.now())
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

// tryLock takes DATA/upgrade.lock without waiting, for Reconcile and Guard: while it is held an
// upgrade (or the installer) is at work and the file is its, so they skip (skip is true, logged).
func tryLock(l Layout) (unlock func(), skip bool, err error) {
	unlock, err = l.lock()
	if err == nil {
		return unlock, false, nil
	}
	var ref *Refusal
	if errors.As(err, &ref) {
		slog.Warn("upgrade: the upgrade lock is held; leaving upgrade.json to its holder", "lock", l.Data+"/"+LockFile)
		return nil, true, nil
	}
	return nil, false, err
}

// Lock takes the upgrade lock without waiting, for the installer; a held lock is a *Refusal.
func (l Layout) Lock() (func(), error) { return l.lock() }
