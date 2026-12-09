package sdnotify

import (
	"sync"
	"time"
)

// HeartbeatConfig sets the start-time heartbeat (plan 0009 D8).
type HeartbeatConfig struct {
	N *Notifier
	// Interval is how often EXTEND_TIMEOUT_USEC is sent (20 s) and Window the
	// extension each message asks for (60 s).
	Interval, Window time.Duration
	// Cap is the longest the migration may run and Tail the grace after it: the
	// heartbeat stops on its own at start + Cap + Tail even if nothing stops it.
	// systemd then ends the start within Window, so a runner that ignores its
	// cancellation cannot keep the service "starting" for ever.
	Cap, Tail time.Duration
	// AfterRunner is how long the heartbeat may go on once the runner has returned
	// (Window + the health deadline, about 90 s): the end moves to that long after
	// RunnerReturned, so a start that hangs after the migration (the panel never
	// comes up) times out near TimeoutStartSec instead of at Cap + Tail. Zero keeps
	// the end at Cap + Tail.
	AfterRunner time.Duration
}

// Heartbeat is one start-up-only goroutine. It proves the process is alive, not
// that the work makes progress. Stop it (it is idempotent) to join the goroutine.
type Heartbeat struct {
	cfg  HeartbeatConfig
	stop chan struct{}
	done chan struct{}
	once sync.Once

	returned     chan struct{}
	returnedOnce sync.Once
}

// StartHeartbeat begins sending. With a nil or disabled notifier it starts nothing.
func StartHeartbeat(cfg HeartbeatConfig) *Heartbeat {
	h := &Heartbeat{cfg: cfg, stop: make(chan struct{}), done: make(chan struct{}), returned: make(chan struct{})}
	if !cfg.N.Enabled() {
		close(h.done)
		return h
	}
	_ = cfg.N.ExtendTimeout(cfg.Window)
	go h.run()
	return h
}

func (h *Heartbeat) run() {
	defer close(h.done)
	tick := time.NewTicker(h.cfg.Interval)
	defer tick.Stop()
	end := time.NewTimer(h.cfg.Cap + h.cfg.Tail)
	defer end.Stop()
	returned := h.returned
	for {
		select {
		case <-returned:
			returned = nil
			if h.cfg.AfterRunner > 0 {
				if !end.Stop() {
					select {
					case <-end.C:
					default:
					}
				}
				end.Reset(h.cfg.AfterRunner)
			}
		case <-tick.C:
			_ = h.cfg.N.ExtendTimeout(h.cfg.Window)
		case <-end.C:
			return
		case <-h.stop:
			return
		}
	}
}

// RunnerReturned sends one more extension now: the work the heartbeat covered
// is over and the remaining start-up steps get a fresh window. The heartbeat
// keeps going until Stop (or its own end, which moves to AfterRunner from now).
func (h *Heartbeat) RunnerReturned() {
	_ = h.cfg.N.ExtendTimeout(h.cfg.Window)
	h.returnedOnce.Do(func() { close(h.returned) })
}

// Stop ends the heartbeat and waits for its goroutine.
func (h *Heartbeat) Stop() {
	h.once.Do(func() { close(h.stop) })
	<-h.done
}
