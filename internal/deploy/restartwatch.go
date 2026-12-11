package deploy

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/actions"
	"github.com/Docker-Hunterpedia/serverdock/internal/checks"
	"github.com/Docker-Hunterpedia/serverdock/internal/store"
)

// The restart watch (plan 0023 D6, D7). At each successful Docker events (re)connect the
// reconciler calls OnConnected. It reads the identity of the host and of the Docker daemon
// from files only (nothing under /proc/<pid>, which ProtectProc=invisible hides), compares
// it with the one stored in the meta row restart_watch, and records a restart as a
// system-only action (audited, shown in Recent activity). No loop, timer or goroutine.

// What a restart was.
const (
	RestartDocker     = "docker"
	RestartServer     = "server"
	RestartConnection = "docker_connection" // the connection came back, and ServerDock cannot tell whether Docker restarted
)

// Names.
const (
	MetaRestartWatch      = "restart_watch"
	ActionRestartRecorded = "system.restart_recorded"

	pathBootID    = "/proc/sys/kernel/random/boot_id"
	pathDockerPID = "/var/run/docker.pid"
	pathProcStat  = "/proc/stat"

	restartPastLimit   = 30 * 24 * time.Hour
	restartFutureLimit = 5 * time.Minute
)

var restartPatterns = sync.OnceValue(func() *regexp.Regexp {
	return regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`)
})

// watchState is the identity of the host boot and of the Docker daemon. A zero field
// means unknown.
type watchState struct {
	BootID        string `json:"boot_id"`
	DockerPID     int64  `json:"docker_pid"`
	DockerIno     uint64 `json:"docker_ino"`
	DockerMtimeNS int64  `json:"docker_mtime_ns"`
}

func (s watchState) daemonKnown() bool {
	return s.DockerPID > 0 && s.DockerIno > 0 && s.DockerMtimeNS > 0
}

func (s watchState) daemon() watchState {
	return watchState{DockerPID: s.DockerPID, DockerIno: s.DockerIno, DockerMtimeNS: s.DockerMtimeNS}
}

// RestartEvent is a detected restart.
type RestartEvent struct {
	What string
	At   time.Time
}

// RestartWatchDeps are what the watch needs.
type RestartWatchDeps struct {
	FS  checks.FS
	DB  *store.Store
	Act ActionRunner // the SystemInvoker
	Log *slog.Logger
	Now func() time.Time
	// Queue, if set, is told each recorded restart (plan 0023 D8: it queues the restart check).
	Queue func(ctx context.Context, ev RestartEvent) error
	// The restart check (D8). Routes is the state map's owner, Up says Docker is answering
	// (Reconciler.Up), Ops runs the health checks, Sleep waits between tries (nil: a timer
	// that stops with ctx; it exists only while a check runs), and Report hears each finished
	// check (the alert).
	Routes *Routes
	Up     func() bool
	Ops    HealthChecker
	Sleep  func(ctx context.Context, d time.Duration) error
	Report func(RestartCheckReport)
}

// RestartWatch detects a restart of Docker or of the server.
type RestartWatch struct {
	d RestartWatchDeps

	mu      sync.Mutex
	pending *watchState // the state the next system.restart_recorded writes (set only around its Invoke)
	logOnce sync.Once
}

// NewRestartWatch returns the watch.
func NewRestartWatch(d RestartWatchDeps) *RestartWatch {
	if d.Now == nil {
		d.Now = time.Now
	}
	if d.Log == nil {
		d.Log = slog.New(slog.DiscardHandler)
	}
	if d.Sleep == nil {
		d.Sleep = func(ctx context.Context, dur time.Duration) error {
			t := time.NewTimer(dur)
			defer t.Stop()
			select {
			case <-t.C:
				return nil
			case <-ctx.Done():
				return ctx.Err()
			}
		}
	}
	return &RestartWatch{d: d}
}

// reading is what the files said this time.
type reading struct {
	watchState
	boot   time.Time // the host's boot time, zero when unknown
	reason string    // why the daemon identity is unknown ("" when known)
}

// readIdentity reads the identity from files. Every failure is "unknown".
func (rw *RestartWatch) readIdentity() reading {
	var r reading
	if b, err := rw.d.FS.ReadFile(pathBootID, 64); err == nil {
		if id := strings.TrimSpace(string(b)); restartPatterns().MatchString(id) {
			r.BootID = id
		}
	}
	if b, err := rw.d.FS.ReadFile(pathProcStat, 64<<10); err == nil {
		for _, line := range bytes.Split(b, []byte{'\n'}) {
			if rest, ok := bytes.CutPrefix(line, []byte("btime ")); ok {
				if n, err := strconv.ParseInt(strings.TrimSpace(string(rest)), 10, 64); err == nil && n > 0 {
					r.boot = time.Unix(n, 0).UTC()
				}
				break
			}
		}
	}
	b, err := rw.d.FS.ReadFile(pathDockerPID, 32)
	if err != nil {
		r.reason = "the Docker pidfile could not be read"
		return r
	}
	pid, err := strconv.ParseInt(strings.TrimSpace(string(b)), 10, 64)
	if err != nil || pid < 1 {
		r.reason = "the Docker pidfile does not hold a process number"
		return r
	}
	fi, err := rw.d.FS.Lstat(pathDockerPID)
	if err != nil || !fi.IsRegular() || fi.Ino == 0 || fi.ModTimeNS <= 0 {
		r.reason = "the Docker pidfile could not be looked at"
		return r
	}
	r.DockerPID, r.DockerIno, r.DockerMtimeNS = pid, fi.Ino, fi.ModTimeNS
	return r
}

// decision is what the table of D6 gives.
type decision struct {
	event *RestartEvent
	next  watchState
	write bool // next differs from the stored state
}

// decide applies the six rows of D6, in order.
func decide(stored *watchState, now reading, first, dockerEnded bool, clock time.Time) decision {
	if stored == nil { // 1: a new install, or the first start of this version
		return decision{next: now.watchState, write: true}
	}
	next := *stored
	var ev *RestartEvent
	// 2: a new boot replaces the whole identity, even with an unknown pidfile.
	if now.BootID != "" && stored.BootID != "" && now.BootID != stored.BootID {
		at := now.boot
		if at.IsZero() {
			at = clock
		}
		return decision{event: &RestartEvent{RestartServer, at}, next: now.watchState, write: true}
	}
	if now.BootID != "" {
		next.BootID = now.BootID
	}
	connection := func() {
		if !first && dockerEnded {
			ev = &RestartEvent{RestartConnection, clock}
		}
	}
	switch {
	case now.daemonKnown() && stored.daemonKnown():
		if now.daemon() != stored.daemon() { // 3
			ev = &RestartEvent{RestartDocker, time.Unix(0, now.DockerMtimeNS).UTC().Truncate(time.Second)}
			next.DockerPID, next.DockerIno, next.DockerMtimeNS = now.DockerPID, now.DockerIno, now.DockerMtimeNS
		} // 6: the same daemon
	case now.daemonKnown(): // 4: stored unknown, now known
		connection()
		next.DockerPID, next.DockerIno, next.DockerMtimeNS = now.DockerPID, now.DockerIno, now.DockerMtimeNS
	default: // 5: unknown now; an unknown reading never overwrites
		connection()
	}
	return decision{event: ev, next: next, write: next != *stored}
}

// clamp keeps an event time inside what system.restart_recorded accepts.
func clamp(t, now time.Time) time.Time {
	if t.Before(now.Add(-restartPastLimit)) || t.After(now.Add(restartFutureLimit)) {
		return now.UTC()
	}
	return t.UTC()
}

// OnConnected is ReconcilerConfig.OnConnected.
func (rw *RestartWatch) OnConnected(ctx context.Context, first, dockerEnded bool) {
	stored, err := rw.load(ctx)
	if err != nil {
		rw.d.Log.Warn("the restart watch could not read its stored state", "err", err.Error())
		return
	}
	now := rw.readIdentity()
	if now.reason != "" {
		rw.logOnce.Do(func() {
			rw.d.Log.Info("Docker restarts are detected only by the event stream on this system: " + now.reason)
		})
	}
	clock := rw.d.Now().UTC()
	d := decide(stored, now, first, dockerEnded, clock)
	if d.event == nil {
		if d.write {
			if err := rw.store(ctx, d.next); err != nil {
				rw.d.Log.Warn("the restart watch could not save its state", "err", err.Error())
			}
		}
		return
	}
	ev := *d.event
	ev.At = clamp(ev.At, clock)
	raw, _ := json.Marshal(RestartRecordedIn{What: ev.What, At: ev.At.Format(time.RFC3339)})
	rw.mu.Lock()
	rw.pending = &d.next
	rw.mu.Unlock()
	_, err = rw.d.Act.Invoke(ctx, ActionRestartRecorded, raw, actions.Options{})
	rw.mu.Lock()
	rw.pending = nil
	rw.mu.Unlock()
	if err != nil {
		rw.d.Log.Warn("a restart could not be recorded", "what", ev.What, "err", err.Error())
		return
	}
	rw.d.Log.Info("a restart was detected", "what", ev.What, "at", ev.At.Format(time.RFC3339))
	if rw.d.Queue != nil {
		if err := rw.d.Queue(ctx, ev); err != nil {
			rw.d.Log.Warn("the restart check could not be queued", "err", err.Error())
		}
	}
}

func (rw *RestartWatch) load(ctx context.Context) (*watchState, error) {
	var v string
	err := rw.d.DB.R.QueryRowContext(ctx, `SELECT value FROM meta WHERE key = ?`, MetaRestartWatch).Scan(&v)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var s watchState
	if json.Unmarshal([]byte(v), &s) != nil {
		return nil, nil // damaged: start again from this reading, silently
	}
	return &s, nil
}

func putWatchState(ctx context.Context, tx *sql.Tx, s watchState) error {
	b, _ := json.Marshal(s)
	_, err := tx.ExecContext(ctx, `INSERT INTO meta(key, value) VALUES (?, ?) ON CONFLICT(key) DO UPDATE SET value = excluded.value`, MetaRestartWatch, string(b))
	return err
}

func (rw *RestartWatch) store(ctx context.Context, s watchState) error {
	return rw.d.DB.WriteTx(ctx, func(tx *sql.Tx) error { return putWatchState(ctx, tx, s) })
}

// RestartRecordedIn is the input of system.restart_recorded.
type RestartRecordedIn struct {
	What string `json:"what" doc:"docker, server or docker_connection"`
	At   string `json:"at" doc:"when the restart happened, RFC 3339"`
}

// Validate implements actions.Validator.
func (in RestartRecordedIn) Validate() error {
	return validateRestartEvent(in.What, in.At)
}

func validateRestartEvent(what, at string) error {
	switch what {
	case RestartDocker, RestartServer, RestartConnection:
	default:
		return errors.New("what must be docker, server or docker_connection")
	}
	t, err := time.Parse(time.RFC3339, at)
	if err != nil {
		return errors.New("at must be an RFC 3339 time")
	}
	now := time.Now()
	if t.Before(now.Add(-restartPastLimit)) || t.After(now.Add(restartFutureLimit)) {
		return fmt.Errorf("at must be within the last %d days", int(restartPastLimit/(24*time.Hour)))
	}
	return nil
}

// RestartRecordedOut is the output of system.restart_recorded.
type RestartRecordedOut struct {
	Recorded bool `json:"recorded"`
}

// RegisterRestartActions registers the restart watch's system-only actions. ConsoleOnly
// with a System reason means every actor except the SystemInvoker is denied, and REST and
// OpenAPI do not show them.
func RegisterRestartActions(reg *actions.Registry, rw *RestartWatch) {
	registerRestartCheckAction(reg)
	actions.Register(reg, actions.Def[RestartRecordedIn, RestartRecordedOut]{
		Name: ActionRestartRecorded, Summary: "Record that Docker or the server restarted (only ServerDock itself can run this, as the system).",
		Risk: actions.RiskMutate, Scope: actions.ScopeAdmin, ConsoleOnly: true,
		System: "record a restart of Docker or of the host that the restart watch detected from files (plan 0023)",
		Target: func(in RestartRecordedIn) string { return in.What + " " + in.At },
		Execute: func(ctx context.Context, _ actions.Call, in RestartRecordedIn) (RestartRecordedOut, error) {
			rw.mu.Lock()
			p := rw.pending
			rw.mu.Unlock()
			if p == nil {
				return RestartRecordedOut{Recorded: true}, nil
			}
			err := rw.d.DB.WriteTx(ctx, func(tx *sql.Tx) error { return putWatchState(ctx, tx, *p) })
			return RestartRecordedOut{Recorded: err == nil}, err
		},
	})
}
