package agentupgrade

import (
	"log/slog"
	"os"
	"sync"
	"time"
)

// Trial is the new program's side: it acts only on an upgrade.json whose To is its own version.
type Trial struct {
	l    Layout
	own  string
	log  *slog.Logger
	h    Hooks
	mu   sync.Mutex
	st   State
	over bool
	tm   *time.Timer
}

// StartTrial returns nil when there is nothing to do. In phase trial it starts the one timer of
// the trial: with no Hello within TrialWindow it records hub_timeout and calls onTimeout (the
// caller exits ExitHubTimeout so the guard decides). In phase kept_below_floor_risk there is no
// timer, but a Hello still completes the upgrade; so it does in hub_timeout (the timer ran out in
// an earlier start of this program and the guard has not rolled it back).
func StartTrial(l Layout, own string, log *slog.Logger, h Hooks, window time.Duration, onTimeout func()) *Trial {
	s, ok, err := ReadState(l)
	if err != nil || !ok || s.To != own {
		return nil
	}
	if s.Phase != PhaseTrial && s.Phase != PhaseKeptBelow && s.Phase != PhaseHubTimeout {
		return nil
	}
	t := &Trial{l: l, own: own, log: log, h: h, st: s}
	if s.Phase == PhaseTrial {
		t.tm = time.AfterFunc(window, func() {
			t.mu.Lock()
			if t.over {
				t.mu.Unlock()
				return
			}
			t.over = true
			t.st.Phase, t.st.At = PhaseHubTimeout, stamp(t.h.now())
			t.st.Reason = "no session with ServerDock within five minutes of the start"
			err := WriteState(t.l, t.st)
			t.mu.Unlock()
			if err != nil {
				t.log.Warn("upgrade: could not record the hub timeout", "err", err)
			}
			onTimeout()
		})
	}
	return t
}

// Hello is called when the hub's `hello` succeeded on an enrolled session: the upgrade is done.
// It records phase done and removes .prev and proxy-state.prev.json. Safe to call many times.
func (t *Trial) Hello() {
	if t == nil {
		return
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.over {
		return
	}
	done := t.st
	done.Phase, done.At, done.Reason = PhaseDone, stamp(t.h.now()), ""
	if err := WriteState(t.l, done); err != nil {
		// Not over: the timer still runs and the next hello tries again.
		t.log.Warn("upgrade: could not record that the upgrade is done", "err", err)
		return
	}
	t.over = true
	t.st = done
	if t.tm != nil {
		t.tm.Stop()
	}
	_ = os.Remove(t.l.Prev())
	_ = os.Remove(t.l.Data + "/" + ProxyStatePrev)
	_ = syncDir(parent(t.l.Binary))
	t.log.Info("agent upgrade done", "from", t.st.From, "to", t.st.To)
}

// Stop ends the timer (the process is shutting down).
func (t *Trial) Stop() {
	if t == nil {
		return
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.tm != nil {
		t.tm.Stop()
	}
}
