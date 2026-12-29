package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/checks"
	"github.com/Docker-Hunterpedia/serverdock/internal/front"
	"github.com/Docker-Hunterpedia/serverdock/internal/release"
	"github.com/Docker-Hunterpedia/serverdock/internal/store"
)

// What the installer finds on the host and the guards it applies (plan 0009 D5).

// Printed names of a run. They are only words for the output; there is one install path.
const (
	caseFresh    = "fresh"
	caseRepair   = "repair"
	caseUpgrade  = "upgrade"
	caseDowngr   = "downgrade"
	caseOverData = "install over existing DATA"
)

// Guard names (the rows of D5's table, plus "uncovered").
const (
	guardOwnership     = "ownership"
	guardVerification  = "verification"
	guardFloor         = "floor"
	guardCompatibility = "compatibility"
	guardConsent       = "consent"
	guardM7b           = "m7b"
	guardConcurrency   = "concurrency"
	guardUncovered     = "uncovered"
	guardChecks        = "checks"
)

// refusal is a guard that stopped the run before anything was changed.
type refusal struct {
	Guard string
	Msg   string
	Exit  int
}

func (r *refusal) Error() string { return r.Msg }

func refuseWith(guard, format string, a ...any) *refusal {
	return &refusal{Guard: guard, Msg: fmt.Sprintf(format, a...), Exit: 1}
}

// hostState is what the installer found before it changes anything.
type hostState struct {
	UnitExists  bool
	UnitKind    string // "", "file", "other" (a link, a directory ...)
	UnitOurs    bool
	UnitCurrent bool // our header and exactly the text this binary would write for its group
	UserExists  bool
	User        userInfo
	DataExists  bool
	DataKind    string // "", "dir", "link", "other"
	DataUID     int
	DataMode    fs.FileMode
	HasDB       bool
	// DataForeign: DATA holds something the installer does not make itself (anything but bin,
	// lifecycle.json and its own temp files), or could not be listed. With no database that
	// means the server ran (or someone else put files there), so it is not a fresh install.
	DataForeign bool
	BinKind     string // DATA/bin: "", "dir", "link", "other"
	BinFileKind string // DATA/bin/serverdock: "", "file", "other"
	Enabled     bool
	Active      bool
	Activating  bool // a first start from an earlier run is in flight (see startInFlight)

	Installed   *versionInfo // nil: no usable binary
	NoUsableWhy string
	// ViaWrapper: the version came through the root wrapper (the verified path), not
	// through the unprivileged setpriv probe.
	ViaWrapper     bool
	WrapperCurrent bool // the wrapper file holds exactly this binary's template
	KeysPresent    bool // this binary's non-retired key files are in /etc/serverdock/keys
	// LifecycleNewer: lifecycle.json has a format this installer does not rewrite.
	LifecycleNewer bool
	Pending        bool // lifecycle.json holds an event for the installed version
	FloorFile      string
	FloorBad       bool
	UpdatePhase    string
	UpdateBad      bool
	Compat         error // store.CheckCompatible on DATA (nil: compatible)
	HomeMismatch   bool
}

// target is what is being installed.
type target struct {
	Version     string
	VerifyErr   error
	ManifestFlr string

	// What verifyTarget verified; place uses these and never reads the files again.
	Manifest      *release.Manifest
	ManifestBytes []byte
	SigBytes      []byte
	Bin           release.File
}

// plan is what decide settled.
type plan struct {
	Case string
	Kind string // the lifecycle event's kind
	From string // a version or "unknown"
}

// isFresh is the one conservative fresh rule shared with install.sh (RV-L2): no unit
// file, no /var/lib/serverdock, no serverdock user.
func (s hostState) isFresh() bool { return !s.UnitExists && !s.DataExists && !s.UserExists }

// complete is the complete-install rule (D5, Revision 6): our current unit, enabled and
// active; a usable binary whose version came through the wrapper (not the setpriv probe);
// the wrapper present with exactly the current template; a floor file at least the
// manifest's floor; this binary's non-retired key files present; and no pending
// lifecycle event for the installed version. Anything less is a repair.
func (s hostState) complete(t target) bool {
	if !(s.UnitOurs && s.UnitCurrent && s.Enabled && s.Active && s.Installed != nil && !s.Pending) {
		return false
	}
	if !s.ViaWrapper || !s.WrapperCurrent || !s.KeysPresent {
		return false
	}
	return s.FloorFile != "" && !versionOlder(s.FloorFile, t.ManifestFlr)
}

// versionNewer reports a > b; a non-SemVer reads as "not newer".
func versionNewer(a, b string) bool {
	c, err := release.CompareVersions(a, b)
	return err == nil && c > 0
}

func versionOlder(a, b string) bool { return versionNewer(b, a) }

// effectiveFloor is the highest of /etc/serverdock/floor and the installed binary's own floor.
func (s hostState) effectiveFloor() string {
	f := "0.0.0"
	for _, c := range []string{s.FloorFile, installedFloor(s.Installed)} {
		if c != "" && versionNewer(c, f) {
			f = c
		}
	}
	return f
}

func installedFloor(v *versionInfo) string {
	if v == nil {
		return ""
	}
	if _, err := release.ParseSemVer(v.Floor); err != nil {
		return ""
	}
	return v.Floor
}

// decide applies the guards in D5's order and names the case. A refusal changes nothing.
func decide(s hostState, o installOpts, t target) (plan, *refusal) {
	// Things the guards below cannot reason about.
	switch {
	case s.UnitExists && s.UnitKind != "file":
		return plan{}, refuseWith(guardOwnership, "%s is not a plain file (a link or another kind of entry stands there). Move it away, then run the same command again.", instUnit)
	case s.UnitExists && !s.UnitOurs:
		return plan{}, refuseWith(guardOwnership, "%s exists and was not written by ServerDock (it does not start with our header line), so it is not replaced. If it is yours, move it away; put your changes in a drop-in or /etc/serverdock/server.env instead.", instUnit)
	case s.DataExists && s.DataKind != "dir":
		return plan{}, refuseWith(guardUncovered, "%s is %s, not a directory that ServerDock owns. Nothing is followed through a link. Make it a real directory, then run the same command again.", instData, kindWord(s.DataKind))
	case s.BinKind == "link" || s.BinKind == "other":
		return plan{}, refuseWith(guardUncovered, "%s/bin is %s. Nothing is followed through a link: move it away, then run the same command again.", instData, kindWord(s.BinKind))
	case s.BinFileKind == "other":
		return plan{}, refuseWith(guardUncovered, "%s/bin/serverdock is not a plain file (a link or another kind of entry). Nothing is followed through a link: move it away, then run the same command again.", instData)
	case s.UserExists && s.HomeMismatch:
		return plan{}, refuseWith(guardUncovered, "The user %s exists but its home directory is not %s. ServerDock needs that home, because systemd then sets HOME to the data directory. Fix with: sudo usermod --home %s %s (this was not run), then run the same command again.", serviceUser, instData, instData, serviceUser)
	case s.DataExists && !s.UserExists && s.HasDB:
		return plan{}, refuseWith(guardUncovered, "%s holds a ServerDock database but the user %s does not exist, so who owns the data cannot be told. Create the user with the data directory as its home (sudo useradd --system --user-group --home-dir %s --no-create-home --shell /usr/sbin/nologin %s), give it the data (sudo chown -R %s:%s %s), then run the same command again. Nothing was changed.", instData, serviceUser, instData, serviceUser, serviceUser, serviceUser, instData)
	case !s.HasDB && s.DataExists && (s.Active || s.DataForeign):
		return plan{}, refuseWith(guardUncovered, "%s holds ServerDock files but no serverdock.db. Restore the database from your copy (see docs/install.md), or move %s away to start over. Nothing was changed.", instData, instData)
	case s.FloorBad:
		return plan{}, refuseWith(guardUncovered, "%s does not hold a version, so the security floor cannot be applied. Look at it (it should hold one version such as 0.1.0); this installer does not guess. Nothing was changed.", instFloor)
	case s.UpdateBad:
		return plan{}, refuseWith(guardUncovered, "%s/update.json exists but could not be read, so it is not known whether an update is under way. Look at it, then run the same command again. Nothing was changed.", instData)
	}

	// ownership: DATA's owner and mode (the command is printed, never run).
	if s.DataExists && s.UserExists {
		if s.DataUID != s.User.UID || s.DataMode.Perm() != 0o700 {
			return plan{}, refuseWith(guardOwnership, "%s must belong to the user %s and have mode 0700, and it does not (owner id %d, mode %04o). Fix it yourself, then run the same command again:\n  sudo chown -R %s:%s %s && sudo chmod 0700 %s\nNothing was changed.", instData, serviceUser, s.DataUID, uint32(s.DataMode.Perm()), serviceUser, serviceUser, instData, instData)
		}
	}
	// verification
	if t.VerifyErr != nil {
		return plan{}, refuseWith(guardVerification, "This release could not be verified, so nothing was installed: %v. Nothing was changed.", t.VerifyErr)
	}
	// floor
	if !o.AllowBelowFloor {
		if fl := s.effectiveFloor(); versionOlder(t.Version, fl) {
			return plan{}, refuseWith(guardFloor, "Version %s is below the security floor %s (a floor protects against going back to a release with a known flaw). --allow-below-floor accepts it and is recorded. Nothing was changed.", t.Version, fl)
		}
	}
	// compatibility: the server's own check, read-only. "Unknown" is never a refusal.
	if s.HasDB && s.Compat != nil && !store.IsUnknown(s.Compat) {
		return plan{}, refuseWith(guardCompatibility, "The database in %s cannot be used by version %s: %v. Nothing was changed.", instData, t.Version, s.Compat)
	}
	// consent: only a usable installed binary that is newer counts.
	if s.Installed != nil && versionNewer(s.Installed.Version, t.Version) && o.DowngradeTo != t.Version {
		return plan{}, refuseWith(guardConsent, "ServerDock %s is installed and this is %s, an older release. If you mean to go back, say so: --downgrade-to %s. (After restoring a copy of the data, the older database makes the reconciler remove containers of apps it does not know.) Nothing was changed.", s.Installed.Version, t.Version, t.Version)
	}
	// M7b
	if s.UpdatePhase == "trial" || s.UpdatePhase == "rolling_back" {
		return plan{}, refuseWith(guardM7b, "An update is under way (%s/update.json says %q). Look at it with: sudo serverdock status. Nothing was changed.", instData, s.UpdatePhase)
	}
	if s.Installed != nil && hasCapability(s.Installed.Capabilities, "self-update") && versionNewer(t.Version, s.Installed.Version) {
		return plan{}, refuseWith(guardM7b, "The installed ServerDock can update itself. Use: sudo serverdock update. Nothing was changed.")
	}

	// An allowed below-floor install must be recorded; a lifecycle file of a newer format
	// is never rewritten, so the override could not be.
	if o.AllowBelowFloor && s.LifecycleNewer {
		return plan{}, refuseWith(guardFloor, "--allow-below-floor must be recorded in %s/%s, and that file has a newer format than this installer can rewrite, so the override could not be recorded. Nothing was changed.", instData, lifecycleFileName)
	}

	// The printed name. No database means the server never ran: a fresh install, whatever
	// a binary there answers (the consent guard above has already looked at that binary).
	switch {
	case !s.HasDB:
		return plan{Case: caseFresh, Kind: "install", From: "unknown"}, nil
	case s.Installed != nil:
		switch c, _ := release.CompareVersions(t.Version, s.Installed.Version); {
		case c == 0:
			return plan{Case: caseRepair, Kind: "repair", From: s.Installed.Version}, nil
		case c > 0:
			return plan{Case: caseUpgrade, Kind: "upgrade", From: s.Installed.Version}, nil
		default:
			return plan{Case: caseDowngr, Kind: "downgrade", From: s.Installed.Version}, nil
		}
	}
	return plan{Case: caseOverData, Kind: "install-over-data", From: "unknown"}, nil
}

func kindWord(k string) string {
	switch k {
	case "link":
		return "a link"
	case "dir":
		return "a directory"
	}
	return "not a plain directory"
}

func hasCapability(c []string, want string) bool {
	for _, x := range c {
		if x == want {
			return true
		}
	}
	return false
}

func lstatKind(path string) (kind string, st os.FileInfo, err error) {
	st, err = os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		return "", nil, nil
	}
	if err != nil {
		return "other", nil, err
	}
	switch {
	case st.Mode()&os.ModeSymlink != 0:
		return "link", st, nil
	case st.IsDir():
		return "dir", st, nil
	case st.Mode().IsRegular():
		return "file", st, nil
	}
	return "other", st, nil
}

func statUID(st os.FileInfo) int {
	if sys, ok := st.Sys().(*syscall.Stat_t); ok {
		return int(sys.Uid)
	}
	return -1
}

var unitGroupRe = sync.OnceValue(func() *regexp.Regexp {
	return regexp.MustCompile(`(?m)^SupplementaryGroups=([a-z_][a-z0-9_-]{0,31})$`)
})

// gather looks at the host. It changes nothing and runs no installed program except
// through probeInstalled.
func (e *installEnv) gather(ctx context.Context, opts installOpts) (hostState, error) {
	var s hostState
	var err error
	s.UnitKind, _, err = lstatKind(e.p(instUnit))
	if err != nil {
		return s, err
	}
	s.UnitExists = s.UnitKind != ""
	if s.UnitKind == "file" {
		b, rerr := readCapped(e.p(instUnit), 64<<10)
		if rerr != nil {
			return s, rerr
		}
		s.UnitOurs = strings.HasPrefix(string(b), unitHeader+"\n")
		if m := unitGroupRe().FindSubmatch(b); m != nil && s.UnitOurs {
			s.UnitCurrent = string(b) == unitText(string(m[1]))
		}
	}
	u, ok, err := e.LookupUser(serviceUser)
	if err != nil {
		return s, err
	}
	s.UserExists, s.User = ok, u
	s.HomeMismatch = ok && filepath.Clean(u.Home) != instData

	var dst os.FileInfo
	s.DataKind, dst, err = lstatKind(e.p(instData))
	if err != nil {
		return s, err
	}
	s.DataExists = s.DataKind != ""
	if dst != nil {
		s.DataUID, s.DataMode = statUID(dst), dst.Mode()
	}
	if s.DataKind == "dir" {
		data := e.p(instData)
		if k, _, _ := lstatKind(filepath.Join(data, "serverdock.db")); k != "" {
			s.HasDB = true
		}
		if !s.HasDB {
			s.DataForeign = e.dataHoldsForeign()
		}
		s.BinKind, _, _ = lstatKind(filepath.Join(data, "bin"))
		if s.BinKind == "dir" {
			k, _, _ := lstatKind(filepath.Join(data, "bin", "serverdock"))
			if k == "file" {
				s.BinFileKind = "file"
			} else if k != "" {
				s.BinFileKind = "other"
			}
		}
		if s.HasDB && e.Compat != nil {
			s.Compat = e.Compat(data)
		}
		s.UpdatePhase, s.UpdateBad = readUpdatePhase(filepath.Join(data, "update.json"))
	}
	if b, rerr := readCapped(e.p(instFloor), 64); rerr == nil {
		f := strings.TrimSpace(string(b))
		if _, perr := release.ParseSemVer(f); perr != nil {
			s.FloorBad = true
		} else {
			s.FloorFile = f
		}
	} else if !errors.Is(rerr, os.ErrNotExist) {
		s.FloorBad = true
	}

	if s.UnitOurs {
		s.Enabled = strings.TrimSpace(e.systemctlOut(ctx, "is-enabled", "serverdock")) == "enabled"
		act := strings.TrimSpace(e.systemctlOut(ctx, "is-active", "serverdock"))
		s.Active = act == "active"
		s.Activating = e.startInFlight(ctx, act)
	}
	s.Installed, s.NoUsableWhy, s.ViaWrapper = e.probeInstalled(ctx, s)
	if b, rerr := readCapped(e.p(instWrapper), 64<<10); rerr == nil {
		s.WrapperCurrent = string(b) == wrapperScript
	}
	s.KeysPresent = e.keysPresent()
	if s.DataKind == "dir" {
		if b, rerr := readCapped(filepath.Join(e.p(instData), lifecycleFileName), lifecycleMaxBytes); rerr == nil {
			if doc, _, perr := parseLifecycle(b); perr == nil && doc.Format > lifecycleFormat {
				s.LifecycleNewer = true
			}
		}
	}
	if s.Installed != nil && s.DataKind == "dir" {
		s.Pending = pendingEventFor(filepath.Join(e.p(instData), lifecycleFileName), s.Installed.Version)
	}
	return s, nil
}

// startInFlight says whether a start from an earlier run is still on its way, and is the
// first attempt: the unit is activating or deactivating (the old server is stopping before
// the start that follows), or has a queued job, and it has not restarted (SubState is not
// auto-restart, NRestarts is 0). A Result of timeout is not tested: it is redundant with
// those two and it also reads that way on a stop that timed out. The unit is Restart=always with
// TimeoutStartSec=120s, so a release that never gets ready reads activating/auto-restart for
// ever: that is a restart loop, not a start to wait for, and it goes to the normal decision.
// If systemd cannot be asked while the unit is activating, the start is taken as in flight
// (the wait then says it is unknown).
func (e *installEnv) startInFlight(ctx context.Context, act string) bool {
	if act == "active" {
		return false
	}
	out := e.systemctlOut(ctx, "show", "serverdock", "--property=ActiveState,SubState,Result,NRestarts,Job")
	show := checks.ParseShow([]byte(out))
	if len(show) == 0 {
		return act == "activating" || act == "deactivating"
	}
	n, _ := strconv.Atoi(strings.TrimSpace(show["NRestarts"]))
	if show["SubState"] == "auto-restart" || n != 0 {
		return false
	}
	switch act {
	case "activating", "deactivating":
		return true
	}
	return strings.TrimSpace(show["Job"]) != ""
}

const inFlightAdvice = "If it never finishes or keeps restarting, stop it first (sudo serverdock stop) and run this command again."

// gatherSettled is gather, except that a first start from an earlier run that is still in
// flight (the unit is activating, or deactivating or has a queued job on its way to a start;
// for instance the restart that a run cut at "restart-issued" queued) is waited for first,
// with the limit of `serverdock start`, and the host is looked at again. Stopping a starting
// server would end its start half done and write a second lifecycle event. It changes
// nothing and asks systemd for nothing. A restart loop is not waited for (see startInFlight).
// stop is true when the run must end here with code: the start's outcome is not known (limit,
// or systemd could not be asked), so nothing was changed. A start that ended failed, or that
// went to auto-restart, goes on to the normal decision, as for any failed unit; the wait has
// already said so.
func (e *installEnv) gatherSettled(ctx context.Context, opts installOpts) (st hostState, code int, stop bool, err error) {
	st, err = e.gather(ctx, opts)
	if err != nil || !st.Activating {
		return st, 0, false, err
	}
	e.say("A start or stop from an earlier run is still in progress (the service is activating, stopping, or has a queued job). Waiting for it to finish before looking at the install.")
	env := checks.Env{Run: e.Run, Now: e.Now, Sleep: e.Sleep}
	if c := checks.WaitInFlightStart(ctx, env, e.Out); c == checks.ExitServiceUnknown {
		e.say("Nothing was changed. Run the same command again once ServerDock has finished starting; check: sudo serverdock status. " + inFlightAdvice)
		return st, c, true, nil
	}
	st, err = e.gather(ctx, opts)
	if err == nil && st.Activating {
		e.say("The service is activating, stopping, or has a queued job again (a start or stop is still in progress). Nothing was changed. Run the same command again once ServerDock has finished starting; check: sudo serverdock status. " + inFlightAdvice)
		return st, checks.ExitServiceUnknown, true, nil
	}
	return st, 0, false, err
}

// dataHoldsForeign lists DATA (through os.Root, opened so a FIFO cannot hold it) and says
// whether anything is there that the installer does not write before the server first
// runs: its own names are bin, lifecycle.json, the .serverdock.new.* temp files and the
// EMPTY host-requests directory of the "host-units" step (only a server that has run writes
// into it, so anything inside counts). A directory that cannot be listed counts as foreign
// (the safe answer).
func (e *installEnv) dataHoldsForeign() bool {
	r, err := e.dataRoot()
	if err != nil {
		return true
	}
	defer r.Close()
	d, err := openDirIn(r, ".")
	if err != nil {
		return true
	}
	defer d.Close()
	for {
		names, err := d.Readdirnames(64)
		for _, n := range names {
			// DATA/front is the installer's own: a guest install that stopped before the first
			// start is finished like any fresh one.
			if n == "bin" || n == front.Name || n == lifecycleFileName || strings.HasPrefix(n, instTempPrefix) {
				continue
			}
			if n == hostRequestsName && emptyDirIn(r, n) {
				continue
			}
			return true
		}
		if err != nil {
			return err != io.EOF
		}
	}
}

// hostRequestsName is the directory the "host-units" step makes in DATA.
var hostRequestsName = filepath.Base(checks.HostRequestsDir)

// emptyDirIn says whether name is a real directory (not a link) in r that holds nothing.
// Any error is "no".
func emptyDirIn(r *os.Root, name string) bool {
	if st, err := r.Lstat(name); err != nil || !st.IsDir() {
		return false
	}
	d, err := openDirIn(r, name)
	if err != nil {
		return false
	}
	defer d.Close()
	_, err = d.Readdirnames(1)
	return err == io.EOF
}

// systemctlOut runs systemctl and returns what it printed, whatever the exit status
// (is-active exits 3 for "inactive").
func (e *installEnv) systemctlOut(ctx context.Context, args ...string) string {
	e.logf("systemctl %s", strings.Join(args, " "))
	out, _ := e.run(ctx, limitShow, "systemctl", args...)
	return string(out)
}

func readUpdatePhase(path string) (phase string, bad bool) {
	b, err := readCapped(path, 16<<10)
	if errors.Is(err, os.ErrNotExist) {
		return "", false
	}
	if err != nil {
		return "", true
	}
	var d struct {
		Phase string `json:"phase"`
	}
	if json.Unmarshal(b, &d) != nil {
		return "", true
	}
	return d.Phase, false
}

func pendingEventFor(path, ver string) bool {
	b, err := readCapped(path, lifecycleMaxBytes)
	if err != nil {
		return false
	}
	doc, _, err := parseLifecycle(b)
	if err != nil {
		return false
	}
	for _, ev := range doc.Events {
		if ev.To == ver {
			return true
		}
	}
	return false
}

// probeInstalled asks the installed binary for `version --json`. For root this goes
// through the verified wrapper only (SEC C4). When there is no wrapper yet, a version
// probe runs as the service user with no capabilities and its answer is untrusted: it
// is used only to pick the printed name and the consent rule. A failure, a timeout, a
// refusal by the wrapper or no binary all mean "no usable binary".
func (e *installEnv) probeInstalled(ctx context.Context, s hostState) (*versionInfo, string, bool) {
	if s.BinFileKind != "file" {
		return nil, "there is no installed binary", false
	}
	limit := e.ProbeTimeout
	if limit <= 0 {
		limit = 10 * time.Second
	}
	ctx, cancel := context.WithTimeout(ctx, limit)
	defer cancel()
	var out []byte
	var err error
	wk, _, _ := lstatKind(e.p(instWrapper))
	viaWrapper := wk == "file"
	switch {
	case viaWrapper:
		e.logf("exec %s version --json", instWrapper)
		out, err = e.Exec(ctx, e.p(instWrapper), "version", "--json")
	case s.UserExists:
		// The program is a file the service user can replace: run it in a new session with
		// no controlling terminal, and kill its whole process group at the limit (SEC C4).
		e.logf("setpriv probe")
		out, err = e.runDetached(ctx, limitBinary, "setpriv", "--reuid="+serviceUser, "--regid="+serviceUser, "--clear-groups",
			"--inh-caps=-all", "--bounding-set=-all", "--no-new-privs",
			filepath.Join(e.p(instData), "bin", "serverdock"), "version", "--json")
	default:
		return nil, "the wrapper is missing and there is no service user to probe as", false
	}
	if err != nil {
		if errors.Is(ctx.Err(), context.DeadlineExceeded) {
			return nil, "the installed binary did not answer `version --json` in time (limit 10 seconds)", false
		}
		return nil, "the installed binary's `version --json` failed or was refused by the wrapper", false
	}
	var v versionInfo
	if json.Unmarshal(out, &v) != nil || v.Format < 1 {
		return nil, "the installed binary's `version --json` was not understood", false
	}
	if _, perr := release.ParseSemVer(v.Version); perr != nil {
		return nil, "the installed binary's version is not a release version", false
	}
	return &v, "", viaWrapper
}

// ---- the lifecycle event, written before placement (D5a step 4) ----

// appendLifecycleEvent adds the event of this run to DATA/lifecycle.json. An unfinished
// event for the same target version is reused, so a re-run adds none. A file of a newer
// format is never rewritten (and then --allow-below-floor is refused: it could not be
// recorded). The file stays within lifecycleMaxBytes: the oldest events are dropped, and
// every dropped or unreadable event is counted in `dropped`.
func (e *installEnv) appendLifecycleEvent(pl plan, o installOpts, to string, schema int) error {
	dataRoot, err := e.dataRoot()
	if err != nil {
		return err
	}
	defer dataRoot.Close()
	var doc lifecycleDoc
	b, rerr := readCapped(filepath.Join(e.p(instData), lifecycleFileName), lifecycleMaxBytes)
	switch {
	case rerr == nil:
		d, skipped, perr := parseLifecycle(b)
		if perr == nil {
			doc = d
			doc.Dropped += skipped // events that did not parse (or were beyond the newest eight) are dropped
		} else {
			e.say("Note: lifecycle.json could not be read (%v); it is replaced.", perr)
		}
	case !errors.Is(rerr, os.ErrNotExist):
		e.say("Note: lifecycle.json could not be read (%v); it is replaced.", rerr)
	}
	if doc.Format > lifecycleFormat {
		if o.AllowBelowFloor {
			return errors.New("lifecycle.json has a newer format than this installer can rewrite, so --allow-below-floor could not be recorded")
		}
		e.say("Note: lifecycle.json has a newer format than this installer knows; it is left as it is and this run is not recorded in it.")
		return nil
	}
	for _, ev := range doc.Events {
		if ev.To == to {
			return nil
		}
	}
	ev := lifecycleEvent{ID: randHex(16), Kind: pl.Kind, From: pl.From, To: to, Schema: schema,
		Time: e.now().UTC().Format(time.RFC3339), SkipChecks: o.Skip, AllowBelowFloor: o.AllowBelowFloor}
	if err := ev.validate(); err != nil {
		return fmt.Errorf("the lifecycle event is not valid: %w", err)
	}
	doc.Format = lifecycleFormat
	doc.Events = append(doc.Events, ev)
	if over := len(doc.Events) - lifecycleMaxEvents; over > 0 {
		doc.Events, doc.Dropped = doc.Events[over:], doc.Dropped+over
	}
	for {
		out, err := json.Marshal(doc)
		if err != nil {
			return err
		}
		out = append(out, '\n')
		if len(out) <= lifecycleMaxBytes {
			return e.writeInData(dataRoot, lifecycleFileName, out, 0o600)
		}
		if len(doc.Events) <= 1 {
			return fmt.Errorf("the lifecycle event does not fit in %d bytes", lifecycleMaxBytes)
		}
		doc.Events, doc.Dropped = doc.Events[1:], doc.Dropped+1
	}
}
