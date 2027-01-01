package main

import (
	"bufio"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/agent"
	"github.com/Docker-Hunterpedia/serverdock/internal/build"
	"github.com/Docker-Hunterpedia/serverdock/internal/checks"
	"github.com/Docker-Hunterpedia/serverdock/internal/release"
)

// The write order (plan 0009 D5a, steps 2 to 6) and the files it writes.

func randHex(n int) string {
	b := make([]byte, n)
	if _, err := rand.Read(b); err != nil {
		panic("serverdock: no randomness: " + err.Error())
	}
	return hex.EncodeToString(b)
}

// dataRoot opens DATA as an os.Root: every path below it is resolved without leaving it.
func (e *installEnv) dataRoot() (*os.Root, error) {
	return os.OpenRoot(e.p(instData))
}

// writeInData writes DATA/rel atomically (a temp file in the same directory, fsync,
// rename, directory fsync), mode and owner set on the open descriptor. Nothing is
// followed out of DATA.
func (e *installEnv) writeInData(r *os.Root, rel string, data []byte, mode fs.FileMode) error {
	u, _, err := e.LookupUser(serviceUser)
	if err != nil {
		return err
	}
	dir := filepath.Dir(rel)
	tmp := filepath.Join(dir, instTempPrefix+randHex(6))
	f, err := r.OpenFile(tmp, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return err
	}
	ok := false
	defer func() {
		if !ok {
			f.Close()
			r.Remove(tmp)
		}
	}()
	if err := f.Chmod(mode); err != nil {
		return err
	}
	if err := f.Chown(u.UID, u.GID); err != nil {
		return err
	}
	if _, err := f.Write(data); err != nil {
		return err
	}
	if err := f.Sync(); err != nil {
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	if err := r.Rename(tmp, rel); err != nil {
		return err
	}
	ok = true
	return syncDir(r, dir)
}

func syncDir(r *os.Root, dir string) error {
	d, err := openDirIn(r, dir)
	if err != nil {
		return err
	}
	defer d.Close()
	return d.Sync()
}

// openDirIn opens a directory inside DATA. O_DIRECTORY makes anything else (a FIFO the
// service user put in its place) fail at once, and O_NONBLOCK keeps open() from waiting.
func openDirIn(r *os.Root, dir string) (*os.File, error) {
	return r.OpenFile(dir, os.O_RDONLY|syscall.O_DIRECTORY|syscall.O_NONBLOCK, 0)
}

// writeSystemFile writes a file outside DATA (the unit, the wrapper, keys, floor): the
// directories are root's, so a temp file, rename and directory fsync are enough.
func (e *installEnv) writeSystemFile(abs string, data []byte, mode fs.FileMode) error {
	path := e.p(abs)
	dir := filepath.Dir(path)
	tmp := filepath.Join(dir, instTempPrefix+randHex(6))
	f, err := os.OpenFile(tmp, os.O_WRONLY|os.O_CREATE|os.O_EXCL|syscall.O_NOFOLLOW, 0o600)
	if err != nil {
		return err
	}
	ok := false
	defer func() {
		if !ok {
			f.Close()
			os.Remove(tmp)
		}
	}()
	if err := f.Chmod(mode); err != nil {
		return err
	}
	if _, err := f.Write(data); err != nil {
		return err
	}
	if err := f.Sync(); err != nil {
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	if err := os.Rename(tmp, path); err != nil {
		return err
	}
	ok = true
	d, err := os.Open(dir)
	if err != nil {
		return err
	}
	defer d.Close()
	return d.Sync()
}

// ---- the lock ----

// acquireLock takes /run/serverdock-install.lock (flock). Another installer holding it is refused.
func (e *installEnv) acquireLock() (release func(), r *refusal) {
	path := e.p(instLock)
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return nil, refuseWith(guardConcurrency, "Could not prepare the install lock: %v", err)
	}
	f, err := os.OpenFile(path, os.O_RDWR|os.O_CREATE|syscall.O_NOFOLLOW, 0o600)
	if err != nil {
		return nil, refuseWith(guardConcurrency, "Could not open the install lock %s: %v", instLock, err)
	}
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		f.Close()
		if errors.Is(err, syscall.EWOULDBLOCK) {
			return nil, refuseWith(guardConcurrency, "Another ServerDock install, upgrade or uninstall is running, or a server update started from the panel (see `systemctl status 'serverdock-host-update-*'`); it holds %s. Wait for it to finish, then run this again. Nothing was changed.", instLock)
		}
		return nil, refuseWith(guardConcurrency, "Could not take the install lock: %v", err)
	}
	return func() { syscall.Flock(int(f.Fd()), syscall.LOCK_UN); f.Close() }, nil
}

// ---- the Docker group (security conditions C1 and C2) ----

var dockerGroupRe = sync.OnceValue(func() *regexp.Regexp {
	return regexp.MustCompile(`^[a-z_][a-z0-9_-]{0,31}$`)
})

// validDockerGroup is the group name the unit may carry: a plain name, and not a group
// that grants more than Docker access.
func validDockerGroup(g string) bool {
	switch g {
	case "root", "sudo", "wheel", "adm":
		return false
	}
	return dockerGroupRe().MatchString(g)
}

// groupFromChecks runs the install checks (again, each call) and returns the group the
// D1 check accepted. It never falls back to "docker": an empty or invalid group is an error.
func (e *installEnv) groupFromChecks(ctx context.Context) (string, *checks.Report, error) {
	rep := e.Checks(ctx)
	if rep == nil {
		return "", nil, errors.New("the checks gave no answer")
	}
	if rep.Exit != 0 {
		return "", rep, fmt.Errorf("the pre-flight checks do not pass (exit status %d)", rep.Exit)
	}
	if rep.DockerGroup == "" {
		return "", rep, errors.New("the Docker socket check did not name a group, so the unit cannot be written")
	}
	if !validDockerGroup(rep.DockerGroup) {
		return "", rep, errors.New("the Docker socket's group is not a name the unit may carry")
	}
	return rep.DockerGroup, rep, nil
}

// ---- the whole run ----

// runInstall is `serverdock install` without --check, up to the end of D5a step 6.
// Prompts, the start and the printout belong to step 6b. It returns the exit status.
func runInstall(ctx context.Context, e *installEnv, o installOpts) int {
	e.started = e.now()
	if e.EUID != e.RootUID {
		e.say("serverdock install: it must run as root (sudo). Nothing was changed.")
		return 1
	}
	// The Go side removes the staging directory when it finishes, on every way out (SEC L7).
	defer e.removeStage(o.Stage)
	if refusedInHostShell(e.Out, e.p("/proc"), "install") {
		return 1
	}
	if o.Data != "" && o.Data != instData {
		e.say("serverdock install: the service always uses %s; --data cannot name another directory. Nothing was changed.", instData)
		return 2
	}
	unlock, ref := e.acquireLock()
	if ref != nil {
		e.say("%s", ref.Msg)
		return ref.Exit
	}
	defer unlock()
	// Looked at again under the lock: a change may have begun during a download.
	if _, text := e.waitingChange(ctx, e.sshGuard()); text != "" {
		e.say("serverdock install: %s", text)
		return 1
	}

	tgt := e.verifyTarget(o)
	st, endCode, ended, err := e.gatherSettled(ctx, o)
	if err != nil {
		e.say("serverdock install: could not look at this host: %v. Nothing was changed.", err)
		return 1
	}
	if ended {
		return endCode
	}
	pl, ref := decide(st, o, tgt)
	if ref != nil {
		e.say("%s", ref.Msg)
		return ref.Exit
	}
	if st.complete(tgt) && pl.Case == caseRepair && !o.Reinstall {
		// Leftovers of an interrupted run are removed here too, under the lock held above, before
		// the run says that it is done.
		if err := e.sweep(); err != nil {
			e.say("Note: the leftovers of an earlier run could not be removed (%v); the install itself is complete.", err)
		}
		e.say("ServerDock %s is installed and complete (our unit, enabled and active; the wrapper, the keys and the floor in place; the installed program answered through the wrapper). Nothing was changed. To repair anyway: sudo serverdock upgrade --reinstall", tgt.Version)
		e.completeFirstRunPointer()
		return 0
	}
	e.say("ServerDock %s. This run is: %s.", tgt.Version, strings.ToUpper(pl.Case))
	if !st.isFresh() && pl.Case == caseFresh {
		e.say("Some parts of an earlier install were found, and there is no database, so the server never ran; it is finished as a fresh install, reusing what exists.")
	}

	// The pre-flight checks. Exit 10 (Docker missing or too old) and any refusal stop here.
	if _, rep, err := e.groupFromChecks(ctx); err != nil {
		if rep != nil {
			rep.WriteText(e.Out)
			e.say("Nothing was changed.")
			if rep.Exit != 0 {
				return rep.Exit
			}
		} else {
			e.say("serverdock install: %v. Nothing was changed.", err)
		}
		return 1
	}
	// The jobs, the operating rules and the DATA copy (D9, D10): before anything is changed.
	// A fresh install has no jobs and no data to lose.
	if pl.Case != caseFresh {
		if code, done := e.confirmUpdate(ctx, st, pl, o, tgt); done {
			return code
		}
	}

	// One signal mechanism. A signal that arrives before the stop ends the run with nothing
	// stopped; from the stop on it is only noted: placement finishes, then the run says
	// "stopped, re-run" before the restart, or "the start continues" after it.
	sig, stop := e.notify(ctx)
	defer stop()
	if code, done := e.place(ctx, sig, st, pl, o, tgt); done {
		return code
	}
	e.removeStage(o.Stage) // the staged copy is not needed any more; the wait can take minutes
	return e.start(ctx, sig, pl, tgt)
}

// verifySigned is the signature check both `install` and `upgrade` use: the signature
// against this binary's keys, the strict manifest, and a refusal of a manifest signed by
// a key on the retired list.
func (e *installEnv) verifySigned(mb, sb []byte) (*release.Manifest, error) {
	m, keyID, err := release.Check(mb, sb, e.Keys)
	if err != nil {
		return nil, err
	}
	retired, err := e.readRetired()
	if err != nil {
		return nil, fmt.Errorf("the list of retired release keys could not be read: %v", err)
	}
	if retired[keyID] {
		return nil, fmt.Errorf("the manifest was signed by release key %s, which is listed in %s as retired", keyID, instRetired)
	}
	return m, nil
}

// verifyTarget checks this release: the signature with this binary's keys (the second
// check, after the outer verifier's), the strict manifest, the version, and the bytes
// of the binary that is about to be placed.
func (e *installEnv) verifyTarget(o installOpts) target {
	t := target{Version: e.Version}
	fail := func(format string, a ...any) target {
		t.VerifyErr = fmt.Errorf(format, a...)
		return t
	}
	if o.Manifest == "" || o.Sig == "" {
		return fail("--manifest and --sig are required")
	}
	mb, err := readCapped(o.Manifest, release.MaxManifestSize)
	if err != nil {
		return fail("%v", err)
	}
	sb, err := readCapped(o.Sig, release.MaxSignatureSize)
	if err != nil {
		return fail("%v", err)
	}
	m, err := e.verifySigned(mb, sb)
	if err != nil {
		return fail("%v", err)
	}
	if m.Version != e.Version {
		return fail("the manifest is for version %s but this program is version %s", m.Version, e.Version)
	}
	bf, ok := m.FindBinary(e.GOOS, e.GOARCH)
	if !ok {
		return fail("the manifest has no binary for %s %s", e.GOOS, e.GOARCH)
	}
	sum, size, err := hashFileCapped(e.SelfPath, bf.Size)
	if err != nil {
		return fail("%v", err)
	}
	if sum != bf.SHA256 || size != bf.Size {
		return fail("this program's file does not match the manifest's hash and size")
	}
	t.ManifestFlr = m.Floor
	// Only these verified bytes and this parsed manifest are used from here on.
	t.Manifest, t.ManifestBytes, t.SigBytes, t.Bin = m, mb, sb, bf
	return t
}

func hashFileCapped(path string, limit int64) (string, int64, error) {
	f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return "", 0, err
	}
	defer f.Close()
	h := sha256.New()
	n, err := io.Copy(h, io.LimitReader(f, limit+1))
	if err != nil {
		return "", 0, err
	}
	return hex.EncodeToString(h.Sum(nil)), n, nil
}

// errStopUnknown is a stop that did not finish in its limit: it is not known whether
// the service stopped.
var errStopUnknown = errors.New("the stop did not finish in time")

// errStartInFlight: just before the stop, a start from an earlier run turned out to be on its way.
var errStartInFlight = errors.New("a start from an earlier run is in progress")

// preStopNote is what a signal before the stop says. "Still running" is said only when the
// unit is active: a service that was not running is not described as running.
func preStopNote(st hostState) string {
	if st.Active {
		return "Nothing was stopped; the service is still running. Re-run to finish."
	}
	return "Nothing was stopped. Re-run to finish."
}

// place runs D5a steps 2 to 6. It returns (exit status, true) when the run ends here.
// A signal (sig ends) before the stop ends the run with nothing stopped; from the stop on
// the work is finished first and the caller says "stopped, re-run" before the restart.
func (e *installEnv) place(ctx, sig context.Context, st hostState, pl plan, o installOpts, t target) (int, bool) {
	mb, sb, m, bf := t.ManifestBytes, t.SigBytes, t.Manifest, t.Bin

	stopped := false
	fail := func(step string, err error) (int, bool) {
		var k killedError
		if errors.As(err, &k) {
			e.say("%v.", err)
			return 1, true
		}
		if errors.Is(err, errStartInFlight) {
			e.say("A start or stop from an earlier run began while this run was preparing (the service is activating, stopping, or has a queued job), so the service was not stopped. The program, the unit and the service were not changed; only the preparation steps (user, directories, keys, the CLI cache, server.env if it was missing, leftovers) ran, and they are safe to repeat. Run the same command again once ServerDock has finished starting; check: sudo serverdock status. " + inFlightAdvice)
			return 4, true
		}
		if errors.Is(err, errStopUnknown) {
			e.say("serverdock install: the stop did not finish within %s. It is not known whether the service stopped; it may still be stopping. Check: sudo serverdock status, then re-run the same command.", e.stopLimit().Round(time.Second))
			return 1, true
		}
		e.say("serverdock install: %s failed: %v", step, err)
		if step == "stop" && sig.Err() != nil {
			// A signal arrived while the stop was under way: the outcome is not known.
			e.say("A signal arrived during the stop, so it is not known whether the service stopped. Check: sudo serverdock status, then re-run the same command.")
			return 1, true
		}
		if stopped {
			e.say("The service is stopped. Re-run the same command to finish.")
		} else {
			e.say("The service was not stopped.")
		}
		return 1, true
	}
	var u userInfo
	type step struct {
		name string
		fn   func() error
	}
	pre := []step{
		{"user", func() error { var err error; u, err = e.ensureUser(ctx); return err }},
		{"data-dirs", func() error { return e.ensureDataDirs(u) }},
		{"etc-dirs", func() error { return e.ensureEtcDirs() }},
		{"keys", func() error { return e.ensureKeys() }},
		{"cli-cache", func() error { return e.ensureCLICache() }},
		{"server-env", func() error { return e.ensureServerEnv() }},
		{"sweep", func() error { return e.sweep() }},
	}
	for _, s := range pre {
		if err := s.fn(); err != nil {
			return fail(s.name, err)
		}
		if err := e.done(s.name); err != nil {
			return fail(s.name, err)
		}
		if sig.Err() != nil {
			e.say("%s", preStopNote(st))
			return 1, true
		}
	}

	next, lowers := floorTarget(st, o, m)
	rest := []step{
		{"stop", func() error {
			if sig.Err() != nil {
				return errPreStopSignal
			}
			if st.UnitOurs {
				// A start from an earlier run may have begun since the host was looked at (the
				// old server was still stopping then). Stopping it would end that start half
				// done and write a second lifecycle event, so it is left alone.
				if act := strings.TrimSpace(e.systemctlOut(ctx, "is-active", "serverdock")); e.startInFlight(ctx, act) {
					return errStartInFlight
				}
				e.logf("systemctl stop serverdock")
				e.say("Stopping ServerDock (this can take up to about 2 minutes; Ctrl-C now waits until the files are in place).")
				if out, err := e.run(ctx, e.stopLimit(), "systemctl", "stop", "serverdock"); err != nil {
					if errors.Is(err, context.DeadlineExceeded) {
						return errStopUnknown
					}
					return fmt.Errorf("systemctl stop serverdock failed (%v %s)", err, strings.TrimSpace(string(out)))
				}
			}
			stopped = true
			return nil
		}},
		// The event is written after the stop: the read-modify-write of lifecycle.json is safe
		// only while the server is not running (D16). Placement still comes after it.
		{"lifecycle", func() error {
			return e.appendLifecycleEvent(pl, o, t.Version, e.Schema(e.p(instData)))
		}},
		// A floor that is being lowered (--allow-below-floor) is written before the binary: the
		// old binary is above it, so this is safe. A raised floor is written last.
		{"floor-lowered", func() error {
			if lowers {
				return e.writeFloorValue(next)
			}
			return nil
		}},
		{"manifest-pair", func() error { return e.placeManifestPair(t.Version, mb, sb) }},
		{"binary", func() error { return e.placeBinary(bf) }},
		{"old-pair-removed", func() error { return e.removeOldPairs(t.Version) }},
		{"unit", func() error {
			group, _, err := e.groupFromChecks(ctx) // C2: the D1 checks run again before the unit is written
			if err != nil {
				return err
			}
			return e.writeSystemFile(instUnit, []byte(unitText(group)), 0o644)
		}},
		{"wrapper", func() error { return e.writeSystemFile(instWrapper, []byte(wrapperScript), 0o755) }},
		{"host-units", func() error {
			if err := e.refreshHostShellUnits(); err != nil {
				return err
			}
			if err := e.placeHostUnits(u, o); err != nil {
				return err
			}
			return e.placeHostJobUnits(ctx, o)
		}},
		{"apparmor", func() error { return e.ensureBuildKitProfile(ctx) }},
		{"floor", func() error { return e.writeFloor(st, o, m) }},
	}
	for _, s := range rest {
		if err := s.fn(); err != nil {
			if errors.Is(err, errPreStopSignal) {
				e.say("%s", preStopNote(st))
				return 1, true
			}
			return fail(s.name, err)
		}
		if err := e.done(s.name); err != nil {
			return fail(s.name, err)
		}
	}
	return 0, false
}

var errPreStopSignal = errors.New("a signal arrived before the stop")

func (e *installEnv) stopLimit() time.Duration {
	if e.StopLimit > 0 {
		return e.StopLimit
	}
	return limitStop
}

// ensureUser creates the service user with DATA as its home (F5), when it is missing.
func (e *installEnv) ensureUser(ctx context.Context) (userInfo, error) {
	u, ok, err := e.LookupUser(serviceUser)
	if err != nil {
		return u, err
	}
	if !ok {
		e.logf("useradd")
		out, err := e.run(ctx, limitProgram, "useradd", "--system", "--user-group", "--home-dir", instData,
			"--no-create-home", "--shell", "/usr/sbin/nologin", serviceUser)
		if err != nil {
			return u, fmt.Errorf("useradd failed: %v %s", err, strings.TrimSpace(string(out)))
		}
		if u, ok, err = e.LookupUser(serviceUser); err != nil || !ok {
			return u, errors.New("the user was created but could not be looked up")
		}
	}
	// DATA that was there before the user (an incomplete fresh install): its owner must be the user.
	if st, err := os.Lstat(e.p(instData)); err == nil {
		if statUID(st) != u.UID || st.Mode().Perm() != 0o700 {
			return u, fmt.Errorf("%s does not belong to %s with mode 0700 (fix it, then run the same command again: sudo chown -R %s:%s %s && sudo chmod 0700 %s)",
				instData, serviceUser, serviceUser, serviceUser, instData, instData)
		}
	}
	return u, nil
}

// ensureDataDirs creates DATA (0700) and DATA/bin, owned by the user. An existing
// directory is never chowned.
func (e *installEnv) ensureDataDirs(u userInfo) error {
	data := e.p(instData)
	if _, err := os.Lstat(data); errors.Is(err, os.ErrNotExist) {
		if err := os.Mkdir(data, 0o700); err != nil {
			return err
		}
		if err := os.Chmod(data, 0o700); err != nil {
			return err
		}
		if err := os.Chown(data, u.UID, u.GID); err != nil {
			return err
		}
	}
	r, err := e.dataRoot()
	if err != nil {
		return err
	}
	defer r.Close()
	if _, err := r.Lstat("bin"); errors.Is(err, os.ErrNotExist) {
		if err := r.Mkdir("bin", 0o755); err != nil {
			return err
		}
		if err := r.Chmod("bin", 0o755); err != nil {
			return err
		}
		return r.Chown("bin", u.UID, u.GID)
	}
	return nil
}

func (e *installEnv) mkdirRoot(abs string, mode fs.FileMode) error {
	p := e.p(abs)
	if k, _, _ := lstatKind(p); k == "link" || k == "file" || k == "other" {
		return fmt.Errorf("%s is not a directory", abs)
	}
	if err := os.MkdirAll(p, mode); err != nil {
		return err
	}
	return os.Chmod(p, mode)
}

func (e *installEnv) ensureEtcDirs() error {
	if err := e.mkdirRoot(instEtc, 0o755); err != nil {
		return err
	}
	return e.mkdirRoot(instKeys, 0o755)
}

// ensureKeys writes this binary's keys to /etc/serverdock/keys/<id>.pem. A key id on
// keys/retired is never added, and a file of a retired key is removed: a downgrade to a
// binary that still embeds a retired key does not bring it back.
func (e *installEnv) ensureKeys() error {
	retired, err := e.readRetired()
	if err != nil {
		return err
	}
	for id := range retired {
		if !keyIDRe().MatchString(id) {
			continue
		}
		if err := os.Remove(e.p(filepath.Join(instKeys, id+".pem"))); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
	}
	for _, k := range e.Keys.Keys {
		if retired[k.ID] {
			e.say("Note: release key %s is retired and is not added.", k.ID)
			continue
		}
		b, err := keyPEM(k.Pub)
		if err != nil {
			return err
		}
		path := filepath.Join(instKeys, k.ID+".pem")
		if old, rerr := os.ReadFile(e.p(path)); rerr == nil && string(old) == string(b) {
			continue
		}
		if err := e.writeSystemFile(path, b, 0o644); err != nil {
			return err
		}
	}
	return nil
}

var keyIDRe = sync.OnceValue(func() *regexp.Regexp {
	return regexp.MustCompile(`^[0-9a-f]{16}$`)
})

// retiredStrip removes every space, tab and CR from a line of keys/retired. install.sh and the root
// wrapper do the same (tr -d ' \t\r'), so all three read the file alike.
var retiredStrip = strings.NewReplacer(" ", "", "\t", "", "\r", "")

// readRetired reads /etc/serverdock/keys/retired: one key id per line, with spaces, tabs and CRs
// removed and empty lines ignored. A missing file is an empty list.
func (e *installEnv) readRetired() (map[string]bool, error) {
	return readRetiredFile(e.p(instRetired))
}

// readRetiredFile reads a retired-keys list. Every line is normalised the same way
// everywhere: spaces, tabs and CRs are stripped, and empty lines are ignored.
func readRetiredFile(path string) (map[string]bool, error) {
	retired := map[string]bool{}
	f, err := os.Open(path)
	if errors.Is(err, os.ErrNotExist) {
		return retired, nil
	}
	if err != nil {
		return nil, err
	}
	defer f.Close()
	sc := bufio.NewScanner(io.LimitReader(f, 16<<10))
	for sc.Scan() {
		if l := retiredStrip.Replace(sc.Text()); l != "" {
			retired[l] = true
		}
	}
	return retired, nil
}

// keysPresent: every key this binary trusts, and that is not retired, has its file in /etc/serverdock/keys.
func (e *installEnv) keysPresent() bool {
	retired, err := e.readRetired()
	if err != nil {
		return false
	}
	for _, k := range e.Keys.Keys {
		if retired[k.ID] {
			continue
		}
		if kind, _, _ := lstatKind(e.p(filepath.Join(instKeys, k.ID+".pem"))); kind != "file" {
			return false
		}
	}
	return true
}

// ensureCLICache makes /var/lib/serverdock-cli: root only, 0700, outside DATA, not a link.
func (e *installEnv) ensureCLICache() error {
	p := e.p(instCLI)
	k, st, err := lstatKind(p)
	if err != nil {
		return err
	}
	switch k {
	case "":
		if err := os.Mkdir(p, 0o700); err != nil {
			return err
		}
		return os.Chmod(p, 0o700)
	case "dir":
		if statUID(st) != e.RootUID {
			return fmt.Errorf("%s is not owned by root", instCLI)
		}
		if st.Mode().Perm() != 0o700 {
			return os.Chmod(p, 0o700)
		}
		return nil
	}
	return fmt.Errorf("%s is not a directory (a link or a file stands there); nothing is followed through it", instCLI)
}

// ensureServerEnv writes server.env once, when it is missing, and never touches it again.
func (e *installEnv) ensureServerEnv() error {
	if _, err := os.Lstat(e.p(instServerEnv)); err == nil {
		return nil
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return e.writeSystemFile(instServerEnv, []byte(serverEnvTemplate), 0o600)
}

// sweep removes the leftovers of an interrupted M7a run, and only those: DATA/.serverdock.new.*
// and DATA/bin/.serverdock.new.* (through os.Root, so nothing is followed out of DATA),
// staging directories /var/lib/.serverdock-install.* older than an hour (never this run's own),
// and stale temp entries of the system files. M7b's names (serverdock.new, serverdock.prev)
// are reserved and never touched.
func (e *installEnv) sweep() error {
	if r, err := e.dataRoot(); err == nil {
		defer r.Close()
		for _, dir := range []string{".", "bin"} {
			d, err := openDirIn(r, dir)
			if errors.Is(err, os.ErrNotExist) {
				continue
			}
			if err != nil {
				return err
			}
			names, err := d.Readdirnames(-1)
			d.Close()
			if err != nil {
				return err
			}
			for _, n := range names {
				if !strings.HasPrefix(n, instTempPrefix) {
					continue
				}
				rel := filepath.Join(dir, n)
				e.logf("sweep %s", filepath.Join(instData, rel))
				if err := r.RemoveAll(rel); err != nil {
					return err
				}
			}
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	rm := func(dir, prefix string, minAge time.Duration, keep string) error {
		ents, err := os.ReadDir(e.p(dir))
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		if err != nil {
			return err
		}
		for _, en := range ents {
			if !strings.HasPrefix(en.Name(), prefix) {
				continue
			}
			full := filepath.Join(e.p(dir), en.Name())
			if keep != "" && full == filepath.Clean(keep) {
				continue
			}
			if minAge > 0 {
				info, ierr := en.Info()
				if ierr != nil || e.now().Sub(info.ModTime()) < minAge {
					continue
				}
			}
			e.logf("sweep %s", filepath.Join(dir, en.Name()))
			if err := os.RemoveAll(full); err != nil {
				return err
			}
		}
		return nil
	}
	for _, j := range []struct {
		dir, prefix string
		age         time.Duration
		keep        string
	}{
		{instVarLib, instStagePrefix, time.Hour, e.stageDir()},
		{instCLI, "tmp.", time.Hour, ""},
		{instEtc, instTempPrefix, 0, ""},
		{filepath.Dir(instUnit), instTempPrefix, 0, ""},
		{filepath.Dir(instWrapper), instTempPrefix, 0, ""},
		{instKeys, instTempPrefix, 0, ""},
	} {
		if err := rm(j.dir, j.prefix, j.age, j.keep); err != nil {
			return err
		}
	}
	return nil
}

// stageDir is this run's staging directory (the directory of the staged binary), never swept.
func (e *installEnv) stageDir() string { return filepath.Dir(e.SelfPath) }

// placeManifestPair writes serverdock-release-<V>.txt and .sig into DATA/bin before the binary.
func (e *installEnv) placeManifestPair(ver string, mb, sb []byte) error {
	r, err := e.dataRoot()
	if err != nil {
		return err
	}
	defer r.Close()
	base := filepath.Join("bin", "serverdock-release-"+ver+".txt")
	if err := e.writeInData(r, base, mb, 0o644); err != nil {
		return err
	}
	e.logf("write %s", base)
	if err := e.writeInData(r, base+".sig", sb, 0o644); err != nil {
		return err
	}
	e.logf("write %s.sig", base)
	return nil
}

// placeBinary copies the verified program into a temp file in DATA/bin, sets mode and
// owner on the open descriptor, hashes the bytes through that descriptor against the
// manifest, fsyncs, renames it to bin/serverdock (the commit point) and syncs the directory.
func (e *installEnv) placeBinary(bf release.File) error {
	r, err := e.dataRoot()
	if err != nil {
		return err
	}
	defer r.Close()
	u, _, err := e.LookupUser(serviceUser)
	if err != nil {
		return err
	}
	src, err := os.OpenFile(e.SelfPath, os.O_RDONLY|syscall.O_NOFOLLOW, 0)
	if err != nil {
		return err
	}
	defer src.Close()
	tmp := filepath.Join("bin", instTempPrefix+randHex(6))
	f, err := r.OpenFile(tmp, os.O_RDWR|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return err
	}
	ok := false
	defer func() {
		if !ok {
			f.Close()
			r.Remove(tmp)
		}
	}()
	if err := f.Chmod(0o755); err != nil {
		return err
	}
	if err := f.Chown(u.UID, u.GID); err != nil {
		return err
	}
	if n, err := io.Copy(f, io.LimitReader(src, bf.Size+1)); err != nil {
		return err
	} else if n != bf.Size {
		return fmt.Errorf("the program is %d bytes, the manifest says %d", n, bf.Size)
	}
	if err := f.Sync(); err != nil {
		return err
	}
	if e.AfterCopy != nil {
		e.AfterCopy(filepath.Join(e.p(instData), tmp))
	}
	h := sha256.New()
	if n, err := io.Copy(h, io.NewSectionReader(f, 0, bf.Size+1)); err != nil {
		return err
	} else if n != bf.Size {
		return errors.New("the copied program does not match the manifest (its size changed after it was copied); it was not placed")
	}
	if hex.EncodeToString(h.Sum(nil)) != bf.SHA256 {
		return errors.New("the copied program does not match the manifest (hash); it was not placed")
	}
	if err := f.Close(); err != nil {
		return err
	}
	if err := r.Rename(tmp, filepath.Join("bin", "serverdock")); err != nil {
		return err
	}
	ok = true
	e.logf("rename bin/serverdock")
	return syncDir(r, "bin")
}

var pairRe = sync.OnceValue(func() *regexp.Regexp {
	return regexp.MustCompile(`^serverdock-release-(.+)\.txt(\.sig)?$`)
})

// removeOldPairs removes every manifest pair but the new one, after the binary's rename.
func (e *installEnv) removeOldPairs(keep string) error {
	r, err := e.dataRoot()
	if err != nil {
		return err
	}
	defer r.Close()
	d, err := openDirIn(r, "bin")
	if err != nil {
		return err
	}
	names, err := d.Readdirnames(-1)
	d.Close()
	if err != nil {
		return err
	}
	for _, n := range names {
		if m := pairRe().FindStringSubmatch(n); m != nil && m[1] != keep {
			e.logf("remove bin/%s", n)
			if err := r.Remove(filepath.Join("bin", n)); err != nil {
				return err
			}
		}
	}
	return nil
}

// floorTarget is the floor this run leaves: max(the file's value, the manifest's floor);
// only an explicit --allow-below-floor for a target below the file's floor lowers it, to
// the manifest's floor. lowers says that the result is below the file's current value.
func floorTarget(st hostState, o installOpts, m *release.Manifest) (next string, lowers bool) {
	next = m.Floor
	if st.FloorFile != "" && versionNewer(st.FloorFile, m.Floor) && !(o.AllowBelowFloor && versionOlder(m.Version, st.FloorFile)) {
		next = st.FloorFile
	}
	return next, st.FloorFile != "" && versionOlder(next, st.FloorFile)
}

// writeFloor sets /etc/serverdock/floor to floorTarget (the last step; a lowered floor
// was written before the binary, so this finds it in place).
func (e *installEnv) writeFloor(st hostState, o installOpts, m *release.Manifest) error {
	next, _ := floorTarget(st, o, m)
	return e.writeFloorValue(next)
}

func (e *installEnv) writeFloorValue(next string) error {
	if b, err := os.ReadFile(e.p(instFloor)); err == nil && strings.TrimSpace(string(b)) == next {
		return nil
	}
	e.logf("write floor %s", next)
	return e.writeSystemFile(instFloor, []byte(next+"\n"), 0o644)
}

// buildKitProfileNote is said when the profile is loaded: what it means for local users.
const buildKitProfileNote = "Loaded the BuildKit AppArmor profile " + build.AppArmorProfile + " (user namespaces for rootless builds). Any local user can enter it with aa-exec, as with Ubuntu's own user-namespace profiles; to enforce the restriction on local users, set kernel.apparmor_restrict_unconfined=1."

// ensureBuildKitProfile writes and loads the BuildKit container's AppArmor profile
// (internal/build/apparmor.go) on a kernel that can restrict unprivileged user
// namespaces (Ubuntu 23.10 and later have the sysctl; elsewhere nothing is written).
// A load that fails does not fail the install: builds then say what to run.
func (e *installEnv) ensureBuildKitProfile(ctx context.Context) error {
	if _, err := os.Stat(e.p(build.UserNSRestrictSysctl)); err != nil {
		return nil
	}
	if fi, err := os.Stat(e.p(filepath.Dir(build.AppArmorProfilePath))); err != nil || !fi.IsDir() {
		e.say("This kernel can restrict user namespaces but has no %s, so the BuildKit AppArmor profile was not installed; builds from Git may not start.", filepath.Dir(build.AppArmorProfilePath))
		return nil
	}
	if k, _, _ := lstatKind(e.p(build.AppArmorProfilePath)); k != "" && k != "file" {
		e.say("%s is not a plain file, so it was not replaced; builds from Git may not start.", build.AppArmorProfilePath)
		return nil
	}
	if err := e.writeSystemFile(build.AppArmorProfilePath, []byte(build.AppArmorProfileText), 0o644); err != nil {
		return err
	}
	e.logf("apparmor_parser -r %s", build.AppArmorProfilePath)
	if out, err := e.run(ctx, limitProgram, "apparmor_parser", "-r", e.p(build.AppArmorProfilePath)); err != nil {
		e.say("The BuildKit AppArmor profile could not be loaded (%v %s); builds from Git may not start until it is: sudo apparmor_parser -r %s", err, agent.CleanText(string(out), 300), build.AppArmorProfilePath)
		return nil
	}
	e.say("%s", buildKitProfileNote)
	return nil
}
