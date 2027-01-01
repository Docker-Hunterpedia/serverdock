package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/checks"
)

// `serverdock host-update run <kind>` (plan 0030 D2, ADR 0028): the root side of server
// updates from the panel. A static systemd unit starts it when the service has created the
// request file; the unit, never the file, decides which of the three fixed operations runs.
// Nothing in the request is read. Every effect goes through hostUpdateEnv (a root prefix, a
// program runner, a clock), so a test runs it on a temporary directory with fakes.

const (
	instStatusLock = "/run/serverdock-host-update-status.lock"
	hostEnvPath    = "/usr/sbin:/usr/bin:/sbin:/bin"

	hostLowDisk     = 500 << 20
	hostLowBoot     = 150 << 20
	hostStaleAge    = 120 * time.Second
	hostStaleFuture = 60 * time.Second
	hostRebootAfter = 600 * time.Second
	hostRebootDay   = 24 * time.Hour
	hostMaxReboots  = 3
	// hostLimitSlack: a SIGTERM this close to the unit's time limit counts as the limit.
	hostLimitSlack = 60 * time.Second
)

// hostProgEnv is exactly the environment every program gets.
var hostProgEnv = []string{
	"PATH=" + hostEnvPath, "LC_ALL=C", "HOME=/root", "DEBIAN_FRONTEND=noninteractive",
	"NEEDRESTART_MODE=l", "NEEDRESTART_SUSPEND=1", "UCF_FORCE_CONFFOLD=1",
	"APT_LISTCHANGES_FRONTEND=none", "APT_LISTBUGS_FRONTEND=none",
}

// The fixed argument vectors. Nothing from the panel, the request or the host's own files
// is ever added to them. No vector holds --allow-*, --force-yes or AllowUnauthenticated.
var (
	argvAptUpdate  = []string{"apt-get", "-o", "DPkg::Lock::Timeout=300", "update"}
	argvAptSim     = []string{"apt-get", "-s", "-o", "Debug::NoLocking=1", "--with-new-pkgs", "upgrade"}
	argvAptUpgrade = []string{"apt-get", "-y", "-o", "DPkg::Lock::Timeout=300", "-o", "Dpkg::Options::=--force-confdef",
		"-o", "Dpkg::Options::=--force-confold", "--with-new-pkgs", "upgrade"}
	argvReboot = []string{"systemctl", "reboot", "--check-inhibitors=yes"}
)

// hostProgRunner runs one program with a fixed argument vector and environment and stdin
// /dev/null. Its stdout and stderr go line by line to line (raw, bounded by checks.ReadAptLines).
type hostProgRunner interface {
	RunProg(ctx context.Context, argv, env []string, line func(raw, cutSum string)) (exit int, err error)
}

// hostUpdateEnv is everything the runner touches.
type hostUpdateEnv struct {
	Root     string // "" on a real host
	EUID     int
	OwnerUID uint32 // the owner the request directory must have (the service user)
	UID, GID int    // the owner of the updates directory: root and the service group
	FS       checks.FS
	Prog     hostProgRunner
	Now      func() time.Time
	// NotifyCtx returns a context that ends when SIGTERM or SIGINT arrives (nil: signal.NotifyContext).
	NotifyCtx func(parent context.Context) (context.Context, context.CancelFunc)
	// StatusLockWait bounds the wait for the status lock (0: 10 seconds).
	StatusLockWait time.Duration
	Armed          func() bool
	Out            io.Writer
	// The server buttons (plan 0049 D13), both called with the install lock held (nil:
	// nothing). RefreshJobUnits keeps their units as this version writes them; EnableJobs
	// turns them on when the panel asked.
	RefreshJobUnits func(ctx context.Context)
	EnableJobs      func(ctx context.Context)
}

// hostEnableRequest is the request file beside a check that asks for the server buttons.
const hostEnableRequest = "enable-jobs"

// hostJobs looks after the server buttons before anything of apt is asked, so a refused
// check does not prevent it. Only a check takes the request, removed without being read, and
// only a fresh one counts: an old file is not turned into units by a later plain check.
func (e *hostUpdateEnv) hostJobs(ctx context.Context, kind string) {
	ctx = context.WithoutCancel(ctx)
	if e.RefreshJobUnits != nil {
		e.RefreshJobUnits(ctx)
	}
	if kind != checks.UpdateCheck {
		return
	}
	res, ctime, _ := consumeRequest(e.p(instData), hostEnableRequest, e.OwnerUID)
	if age := e.now().Sub(ctime); res != reqFile || age > hostStaleAge || -age > hostStaleFuture {
		return
	}
	if e.EnableJobs != nil {
		e.EnableJobs(ctx)
	}
}

func (e *hostUpdateEnv) p(abs string) string { return filepath.Join(e.Root, abs) }
func (e *hostUpdateEnv) say(format string, a ...any) {
	if e.Out != nil {
		_, _ = fmt.Fprintf(e.Out, format+"\n", a...)
	}
}
func (e *hostUpdateEnv) now() time.Time {
	if e.Now != nil {
		return e.Now()
	}
	return time.Now()
}

func (e *hostUpdateEnv) writer() checks.HostUpdatesWriter {
	return checks.HostUpdatesWriter{Dir: e.p(checks.HostUpdatesDir), UID: e.UID, GID: e.GID}
}

// ---- locks ----

var errLockHeld = errors.New("the lock is held")

// lockFile takes an exclusive flock on path (root 0600, never through a link). With wait
// zero it fails at once with errLockHeld; otherwise it retries for up to wait.
func lockFile(path string, wait time.Duration) (func(), error) {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return nil, err
	}
	f, err := os.OpenFile(path, os.O_RDWR|os.O_CREATE|syscall.O_NOFOLLOW, 0o600)
	if err != nil {
		return nil, err
	}
	deadline := time.Now().Add(wait)
	for {
		err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB)
		if err == nil {
			return func() { _ = syscall.Flock(int(f.Fd()), syscall.LOCK_UN); f.Close() }, nil
		}
		if !errors.Is(err, syscall.EWOULDBLOCK) {
			f.Close()
			return nil, err
		}
		if time.Now().After(deadline) {
			f.Close()
			return nil, errLockHeld
		}
		time.Sleep(20 * time.Millisecond)
	}
}

func (e *hostUpdateEnv) lockStatus() (func(), error) {
	w := e.StatusLockWait
	if w <= 0 {
		w = 10 * time.Second
	}
	return lockFile(e.p(instStatusLock), w)
}

// ---- status ----

// load reads status.json. A missing file, and a file with the right owner and mode that does
// not decode, start a fresh state; a wrong owner or mode is an error (nothing is written).
func (e *hostUpdateEnv) load() (*checks.HostUpdates, error) {
	h, err := checks.ReadHostUpdatesAs(e.FS, checks.HostUpdatesDir, uint32(e.UID), uint32(e.GID))
	switch {
	case err == nil:
		return h, nil
	case errors.Is(err, checks.ErrNoHostUpdates), errors.Is(err, checks.ErrBadHostUpdates):
		return &checks.HostUpdates{Format: checks.HostUpdatesFormat}, nil
	}
	return nil, err
}

// update is one read-modify-write of status.json under the status lock.
func (e *hostUpdateEnv) update(f func(h *checks.HostUpdates)) error {
	unlock, err := e.lockStatus()
	if err != nil {
		return fmt.Errorf("the status lock: %w", err)
	}
	defer unlock()
	h, err := e.load()
	if err != nil {
		return err
	}
	f(h)
	return e.writer().WriteStatus(h)
}

// refuse records a refusal (never touching Run) and returns the exit code.
func (e *hostUpdateEnv) refuse(kind, reason string, ctime time.Time) int {
	e.say("serverdock host-update %s: refused (%s).", kind, reason)
	err := e.update(func(h *checks.HostUpdates) {
		h.LastRefusal = &checks.Refusal{Kind: kind, Reason: reason, At: e.now().UTC(), Seq: h.Seq, CTime: ctime.UTC()}
	})
	if err != nil {
		// The reason goes to the journal with the failure: the panel will not see it.
		e.say("serverdock host-update %s: refused (%s), and the status could not be written: %v", kind, reason, err)
		return 1
	}
	return 0
}

// refreshAllowed says whether an `apt-get update` may start now. A LastRefresh in the future
// (the clock stepped back) counts as expired.
func refreshAllowed(h *checks.HostUpdates, now time.Time) bool {
	if h.LastRefresh.IsZero() || h.LastRefresh.After(now) {
		return true
	}
	return now.Sub(h.LastRefresh) >= checks.RefreshLimit
}

// ---- guards ----

func (e *hostUpdateEnv) lookPath(name string) bool {
	for _, d := range strings.Split(hostEnvPath, ":") {
		if st, err := e.FS.Lstat(d + "/" + name); err == nil && !st.IsDir() {
			return true
		}
	}
	return false
}

func (e *hostUpdateEnv) dpkgInterrupted() bool {
	names, err := e.FS.ReadDir("/var/lib/dpkg/updates")
	return err == nil && len(names) > 0
}

func (e *hostUpdateEnv) bootID() string {
	b, err := e.FS.ReadFile("/proc/sys/kernel/random/boot_id", 64)
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(b))
}

// guard returns the reason code of the first guard that fails, or "". No program has run.
func (e *hostUpdateEnv) guard(kind string, h *checks.HostUpdates, ctime time.Time, now time.Time) string {
	if checks.HostUpdatesAvailability(e.FS) == checks.HostUpdatesUnavailable || !e.lookPath("apt-get") ||
		kind == checks.UpdateReboot && !e.lookPath("systemctl") || e.bootID() == "" {
		return checks.ReasonUnsupported
	}
	armed := e.Armed
	if armed == nil {
		armed = func() bool { return checks.HostChangeArmed(e.FS) }
	}
	if armed() {
		return checks.ReasonDeadman
	}
	if age := now.Sub(ctime); age > hostStaleAge || -age > hostStaleFuture {
		return checks.ReasonStale
	}
	if e.dpkgInterrupted() {
		return checks.ReasonDpkgInterrupted
	}
	switch kind {
	case checks.UpdateCheck:
		if !refreshAllowed(h, now) {
			return checks.ReasonTooSoon
		}
	case checks.UpdateUpgrade:
		if free, _, err := e.FS.FreeSpace("/var"); err == nil && free < hostLowDisk {
			return checks.ReasonLowDisk
		}
		_, rootDev, rerr := e.FS.FreeSpace("/")
		if free, bootDev, err := e.FS.FreeSpace("/boot"); err == nil && rerr == nil && bootDev != rootDev && free < hostLowBoot {
			return checks.ReasonLowBoot
		}
	case checks.UpdateReboot:
		if up, ok := checks.Uptime(e.FS); !ok || up < hostRebootAfter {
			return checks.ReasonTooSoon
		}
		n := 0
		for _, t := range h.Reboots {
			if now.Sub(t) < hostRebootDay {
				n++
			}
		}
		if n >= hostMaxReboots {
			return checks.ReasonTooMany
		}
		// An upgrade that failed, or was cut short, blocks a restart until a later check succeeded.
		failedAt := h.LastUpgradeFailed
		if r := h.Run; r != nil && r.Kind == checks.UpdateUpgrade && r.State == checks.RunRunning && r.StartedAt.After(failedAt) {
			failedAt = r.StartedAt
		}
		if !failedAt.IsZero() && !(h.LastCheck != nil && h.LastCheck.At.After(failedAt)) {
			return checks.ReasonUpgradeFailed
		}
	}
	return ""
}

// ---- the run ----

// runHostUpdate is `serverdock host-update run <kind>`. It returns the process exit code: 0
// (also for a refusal, which is recorded), 1 when the status could not be written, 2 for a
// wrong call.
func runHostUpdate(ctx context.Context, e *hostUpdateEnv, kind string) int {
	if e.EUID != 0 || !checks.ValidUpdateKind(kind) {
		e.say("serverdock host-update: it runs as root, from its systemd unit, with one of check, upgrade or reboot.")
		return 2
	}
	res, ctime, _ := consumeRequest(e.p(instData), kind, e.OwnerUID)
	switch res {
	case reqMissing:
		return 0
	case reqBad:
		return e.refuse(kind, checks.ReasonBadRequest, ctime)
	}
	unlock, err := lockFile(e.p(instLock), 0)
	if err != nil {
		if errors.Is(err, errLockHeld) {
			return e.refuse(kind, checks.ReasonBusy, ctime)
		}
		e.say("serverdock host-update: the run lock could not be taken: %v", err)
		return 1
	}
	defer unlock()
	// The service asks whether a runner is alive through this lock. Without it nothing has run yet: refuse.
	dropAlive, aerr := holdAlive(e.p(checks.RunAlivePath), e.UID, e.GID)
	if aerr != nil {
		e.say("serverdock host-update %s: the alive lock could not be taken: %v", kind, aerr)
		return e.refuse(kind, checks.ReasonBusy, ctime)
	}
	defer dropAlive()
	e.hostJobs(ctx, kind)

	now := e.now().UTC()
	h, err := e.load()
	if err != nil {
		e.say("serverdock host-update: %v. Nothing was changed.", err)
		return 1
	}
	if reason := e.guard(kind, h, ctime, now); reason != "" {
		return e.refuse(kind, reason, ctime)
	}
	var releaseDpkg func()
	if kind == checks.UpdateReboot {
		// A write lock on dpkg's own lock, held until systemctl reboot returns: nothing can
		// start installing in between (F5).
		rel, derr := lockDpkg(e.p("/var/lib/dpkg/lock-frontend"))
		if derr != nil {
			return e.refuse(kind, checks.ReasonDpkgBusy, ctime)
		}
		releaseDpkg = rel
		defer releaseDpkg()
	}
	return e.run(ctx, kind, now)
}

// lockDpkg takes a non-blocking F_SETLK write lock on dpkg's frontend lock. A missing file
// means no dpkg has ever run, and nothing can hold it.
func lockDpkg(path string) (func(), error) {
	f, err := os.OpenFile(path, os.O_RDWR|syscall.O_NOFOLLOW, 0)
	if errors.Is(err, os.ErrNotExist) {
		return func() {}, nil
	}
	if err != nil {
		return nil, err
	}
	lk := syscall.Flock_t{Type: syscall.F_WRLCK, Whence: 0}
	if err := syscall.FcntlFlock(f.Fd(), syscall.F_SETLK, &lk); err != nil {
		f.Close()
		return nil, err
	}
	return func() { f.Close() }, nil // closing the descriptor drops the lock
}

func (e *hostUpdateEnv) run(parent context.Context, kind string, now time.Time) int {
	notify := e.NotifyCtx
	if notify == nil {
		notify = func(p context.Context) (context.Context, context.CancelFunc) {
			return signal.NotifyContext(p, syscall.SIGTERM, syscall.SIGINT)
		}
	}
	ctx, stop := notify(parent)
	defer stop()

	boot := e.bootID()
	var seq int64
	if err := e.update(func(h *checks.HostUpdates) {
		h.Seq++
		seq = h.Seq
		h.Run = &checks.UpdateRun{Seq: seq, Kind: kind, State: checks.RunRunning, BootID: boot, StartedAt: now}
	}); err != nil {
		e.say("serverdock host-update %s: the status could not be written: %v", kind, err)
		return 1
	}
	lf, err := e.writer().OpenLog(true)
	if err != nil {
		e.say("serverdock host-update %s: the log could not be opened: %v", kind, err)
		return e.end(seq, checks.RunFailed, checks.ReasonAptFailed, 0, false, nil, nil)
	}
	defer lf.Close()
	lg := checks.NewAptLog(lf)

	prog := func(sim *checks.SimParser, argv []string) (int, error) {
		return e.Prog.RunProg(ctx, argv, hostProgEnv, func(raw, cut string) {
			lg.Line(checks.SanitizeAptLine(raw))
			if sim != nil {
				sim.Line(raw, cut)
			}
		})
	}
	// failed ends the run: a signal means the unit timed out or was stopped.
	failed := func(exit int, reason string) int {
		if ctx.Err() != nil {
			reason = e.stopReason(kind, now)
		}
		_ = lg.Finish()
		return e.end(seq, checks.RunFailed, reason, exit, lg.Cut, nil, nil)
	}
	// simulate refreshes (unless the shared limit says the lists are fresh) and simulates.
	simulate := func(refresh bool) (*checks.CheckResult, int, error) {
		if refresh {
			if err := e.update(func(h *checks.HostUpdates) { h.LastRefresh = e.now().UTC() }); err != nil {
				return nil, 1, err
			}
			if exit, err := prog(nil, argvAptUpdate); err != nil || exit != 0 {
				return nil, exit, errors.New("apt-get update failed")
			}
		}
		var sp checks.SimParser
		if exit, err := prog(&sp, argvAptSim); err != nil || exit != 0 {
			return nil, exit, errors.New("apt-get -s upgrade failed")
		}
		r := sp.Result(e.now().UTC())
		return &r, 0, nil
	}

	switch kind {
	case checks.UpdateCheck:
		r, exit, err := simulate(true)
		if err != nil {
			return failed(exit, checks.ReasonAptFailed)
		}
		_ = lg.Finish()
		return e.end(seq, checks.RunSucceeded, "", 0, lg.Cut, r, nil)

	case checks.UpdateUpgrade:
		h, err := e.load()
		if err != nil {
			return failed(0, checks.ReasonAptFailed)
		}
		r, exit, err := simulate(refreshAllowed(h, e.now().UTC()))
		if err != nil {
			return failed(exit, checks.ReasonAptFailed)
		}
		if h.LastCheck == nil || h.LastCheck.ListSHA256 != r.ListSHA256 {
			lg.Line("The list of updates changed since it was checked. Nothing was installed.")
			_ = lg.Finish()
			return e.end(seq, checks.RunFailed, checks.ReasonChanged, 0, lg.Cut, r, nil)
		}
		exit, err = prog(nil, argvAptUpgrade)
		if err != nil || exit != 0 || e.dpkgInterrupted() {
			reason := checks.ReasonAptFailed
			if e.dpkgInterrupted() {
				reason = checks.ReasonDpkgInterrupted
			}
			return failed(exit, reason)
		}
		after, _, serr := simulate(false)
		if serr != nil {
			after = nil
		}
		rr := checks.RebootRequired(e.FS, false)
		_ = lg.Finish()
		return e.end(seq, checks.RunSucceeded, "", 0, lg.Cut, after, &rr.State)

	default: // reboot
		if err := e.update(func(h *checks.HostUpdates) {
			if h.Run != nil && h.Run.Seq == seq {
				h.Run.State = checks.RunRebooting
			}
			h.Reboots = append(h.Reboots, e.now().UTC())
			if len(h.Reboots) > hostMaxReboots {
				h.Reboots = h.Reboots[len(h.Reboots)-hostMaxReboots:]
			}
		}); err != nil {
			e.say("serverdock host-update reboot: the status could not be written: %v", err)
			return 1
		}
		exit, err := prog(nil, argvReboot)
		if ctx.Err() != nil {
			// The shutdown reached the runner: the state stays "rebooting" and the new boot settles it.
			_ = lg.Finish()
			return 0
		}
		if err != nil || exit != 0 {
			_ = lg.Finish()
			return e.end(seq, checks.RunFailed, checks.ReasonRebootFailed, exit, lg.Cut, nil, nil)
		}
		// The server is going down: the state stays "rebooting" and the new boot's id settles it.
		_ = lg.Finish()
		return 0
	}
}

// end writes the run's end under the status lock. A run that a signal stopped while
// "rebooting" is left as it is. check, when not nil, replaces LastCheck (a failed upgrade
// that stopped at "changed" writes the new list too). A nil check on a succeeded upgrade
// clears it: the lists changed under it.
func (e *hostUpdateEnv) end(seq int64, state, reason string, exit int, cut bool, check *checks.CheckResult, restart *checks.Tri) int {
	err := e.update(func(h *checks.HostUpdates) {
		r := h.Run
		if r == nil || r.Seq != seq {
			return
		}
		r.State, r.Reason, r.ExitCode, r.LogCut = state, reason, exit, cut
		r.FinishedAt = e.now().UTC()
		if restart != nil {
			r.RestartNeeded = *restart
		}
		if r.Kind == checks.UpdateUpgrade && state == checks.RunFailed && reason != checks.ReasonChanged {
			h.LastUpgradeFailed = r.FinishedAt
		}
		switch {
		case check != nil:
			h.LastCheck = check
		case r.Kind == checks.UpdateUpgrade && state == checks.RunSucceeded:
			h.LastCheck = nil
		}
	})
	if err != nil {
		e.say("serverdock host-update: the status could not be written: %v", err)
		return 1
	}
	e.say("serverdock host-update: the run ended (%s).", state)
	return 0
}

// ---- the real host ----

type execHostProg struct {
	// maxLine bounds one line (0: as apt's output).
	maxLine int
}

// RunProg starts the program by its absolute path in the fixed PATH, with stdin /dev/null,
// one pipe for stdout and stderr, and the pipe always drained.
func (p execHostProg) RunProg(ctx context.Context, argv, env []string, line func(raw, cutSum string)) (int, error) {
	max := p.maxLine
	if max == 0 {
		max = checks.MaxAptLine
	}
	var path string
	for _, d := range strings.Split(hostEnvPath, ":") {
		p := d + "/" + argv[0]
		if st, err := os.Stat(p); err == nil && st.Mode().IsRegular() && st.Mode().Perm()&0o111 != 0 {
			path = p
			break
		}
	}
	if path == "" {
		return -1, checks.ErrNotFound
	}
	pr, pw, err := os.Pipe()
	if err != nil {
		return -1, err
	}
	cmd := exec.CommandContext(ctx, path, argv[1:]...)
	cmd.Env, cmd.Dir = env, "/"
	cmd.Stdout, cmd.Stderr = pw, pw
	// A stop asks the program to end (SIGTERM) and kills it only after WaitDelay.
	cmd.Cancel = func() error { return cmd.Process.Signal(syscall.SIGTERM) }
	cmd.WaitDelay = 10 * time.Second
	if err := cmd.Start(); err != nil {
		pr.Close()
		pw.Close()
		return -1, err
	}
	pw.Close()
	done := make(chan struct{})
	go func() {
		defer close(done)
		_ = checks.ReadLines(pr, max, line)
	}()
	werr := cmd.Wait()
	select {
	case <-done:
	case <-time.After(5 * time.Second): // a daemon the program started still holds the pipe
		pr.Close()
		<-done
	}
	pr.Close()
	var ee *exec.ExitError
	switch {
	case werr == nil:
		return 0, nil
	case errors.As(werr, &ee):
		return ee.ExitCode(), nil
	}
	return -1, werr
}

func realHostUpdateEnv(out io.Writer) (*hostUpdateEnv, error) {
	u, ok, err := lookupOSUser(serviceUser)
	if err != nil || !ok {
		return nil, errors.New("the service user " + serviceUser + " does not exist")
	}
	fsys := checks.OSFS{}
	e := &hostUpdateEnv{EUID: os.Geteuid(), OwnerUID: uint32(u.UID), UID: 0, GID: u.GID, FS: fsys, Prog: execHostProg{}, Out: out}
	install := func(f func(ie *installEnv)) {
		ie, err := realInstallEnv(out, installOpts{})
		if err != nil {
			e.say("serverdock host-update: the server buttons were not looked at: %v", err)
			return
		}
		f(ie)
	}
	e.RefreshJobUnits = func(ctx context.Context) {
		install(func(ie *installEnv) {
			if err := ie.refreshHostJobUnits(ctx); err != nil {
				e.say("serverdock host-update: the units of the server buttons could not be written again: %v", err)
			}
		})
	}
	e.EnableJobs = func(ctx context.Context) { install(func(ie *installEnv) { ie.hostJobsFromPanel(ctx) }) }
	return e, nil
}

// hostUpdateMain is `serverdock host-update run <kind>`; the units are its only caller.
func hostUpdateMain(args []string, stdout, stderr io.Writer) int {
	if len(args) != 2 || args[0] != "run" || !checks.ValidUpdateKind(args[1]) {
		fmt.Fprintln(stderr, "usage: serverdock host-update run check|upgrade|reboot (run by the serverdock-host-update-* units)")
		return 2
	}
	if os.Geteuid() != 0 {
		fmt.Fprintln(stderr, "serverdock host-update: it must run as root, from its systemd unit.")
		return 2
	}
	e, err := realHostUpdateEnv(stdout)
	if err != nil {
		fmt.Fprintln(stderr, "serverdock host-update:", err)
		return 1
	}
	return runHostUpdate(context.Background(), e, args[1])
}

// hostRunLimit is the unit's TimeoutStartSec for a kind, as a duration.
func hostRunLimit(kind string) time.Duration {
	d, err := time.ParseDuration(strings.NewReplacer("min", "m").Replace(hostUnitTimeouts[kind]))
	if err != nil {
		return 0
	}
	return d
}

// stopReason says why a signal ended the run: systemd sends SIGTERM at the unit's time
// limit (a real overrun is `timeout`); a signal well before it is a stop (`stopped`).
func (e *hostUpdateEnv) stopReason(kind string, started time.Time) string {
	if limit := hostRunLimit(kind); limit > 0 && e.now().Sub(started) >= limit-hostLimitSlack {
		return checks.ReasonTimeout
	}
	return checks.ReasonStopped
}
