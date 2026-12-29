package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/netip"
	"os"
	"os/signal"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/checks"
	"github.com/Docker-Hunterpedia/serverdock/internal/front"
	"github.com/Docker-Hunterpedia/serverdock/internal/installsteps"
	"github.com/Docker-Hunterpedia/serverdock/internal/pki"
)

// `serverdock install`, part 2 (plan 0009 step 6b): the prompts before anything is
// changed (D9, D10), the start (D5a step 7, D7a) and the printouts (D10, D13).

// ---- the jobs (D9) ----

// jobsView is what `status --json` said about jobs, or why it is not known.
type jobsView struct {
	Known   bool
	Why     string // when not known
	Running int
	Queued  int
	Stale   bool // running jobs left over from before the service stopped
	List    []checks.JobInfo
	// NotRunning: no usable program could be asked because the service is not running, so no job runs.
	NotRunning bool
}

// readJobs asks the installed program for `status --json`, through the verified wrapper
// and within 10 seconds. Anything but a clear answer is "unknown" and is asked about the same way.
func (e *installEnv) readJobs(ctx context.Context, st hostState) jobsView {
	switch {
	case st.Installed == nil && !st.Active:
		return jobsView{Known: true, NotRunning: true}
	case st.Installed == nil:
		return jobsView{Why: "the service is running but no usable installed program could be asked: " + st.NoUsableWhy}
	}
	if k, _, _ := lstatKind(e.p(instWrapper)); k != "file" {
		return jobsView{Why: "the root wrapper is missing, so the installed program was not asked"}
	}
	limit := e.ProbeTimeout
	if limit <= 0 {
		limit = limitBinary
	}
	ctx, cancel := context.WithTimeout(ctx, limit)
	defer cancel()
	e.logf("exec %s status --json", instWrapper)
	out, err := e.Exec(ctx, e.p(instWrapper), "status", "--json")
	// `status` exits 3 or 4 when the service is not running; the JSON is still on stdout.
	var rep checks.StatusReport
	if len(out) == 0 || json.Unmarshal(out, &rep) != nil || rep.Format < 1 {
		why := "`status --json` gave no answer"
		if ctx.Err() != nil {
			why = "`status --json` did not answer in time (the limit is 10 seconds)"
		} else if err != nil {
			why = "`status --json` failed or was refused by the wrapper"
		}
		return jobsView{Why: why}
	}
	if !rep.Jobs.Known {
		return jobsView{Why: "the database could not be read for the job list"}
	}
	v := jobsView{Known: true, Running: rep.Jobs.Running, Queued: rep.Jobs.Queued, Stale: rep.Jobs.Stale, List: rep.Jobs.List}
	if len(v.List) > 10 {
		v.List = v.List[:10]
	}
	return v
}

func (j jobsView) needsAnswer() bool {
	if !j.Known {
		return true
	}
	return !j.Stale && j.Running+j.Queued > 0
}

func (j jobsView) text() string {
	if !j.Known {
		return "Jobs right now: not known (" + j.Why + "). Wait for running jobs to finish if you can."
	}
	if j.Running+j.Queued == 0 {
		if j.NotRunning {
			return "Jobs right now: none. The service is not running, so no job is running."
		}
		return "Jobs right now: none."
	}
	var items []string
	for _, x := range j.List {
		items = append(items, fmt.Sprintf("%s, job %d", x.Kind, x.ID))
	}
	s := fmt.Sprintf("Jobs right now: %d running, %d queued", j.Running, j.Queued)
	if len(items) > 0 {
		s += " (" + strings.Join(items, "; ") + ")"
	}
	if j.Stale {
		return s + ". The service is not running, so these are left over from before it stopped; the next start settles them."
	}
	return s + ". Wait for them to finish if you can."
}

// ---- the printout and the prompts (D9, D10) ----

const copyCommand = `  umask 077
  ssh root@SERVER 'systemctl stop serverdock && tar -C /var/lib/serverdock --exclude=./bin -cf - .' \
    | age -r AGE_PUBLIC_KEY > "serverdock-data-$(date +%Y%m%d).tar.age"`

const copyCommandSudo = `  ssh you@SERVER 'sudo systemctl stop serverdock && sudo tar -C /var/lib/serverdock --exclude=./bin -cf - .' \
    | age -p > "serverdock-data-$(date +%Y%m%d).tar.age"`

func caseVerb(pl plan) string {
	switch pl.Case {
	case caseRepair:
		return "repair"
	case caseDowngr:
		return "downgrade"
	case caseOverData:
		return "install"
	}
	return "upgrade"
}

func (e *installEnv) intro(pl plan, tgt target) string {
	switch pl.Case {
	case caseRepair:
		return fmt.Sprintf("ServerDock %s is installed. This is the same release: a REPAIR (the files are put in place again).", tgt.Version)
	case caseDowngr:
		return fmt.Sprintf("ServerDock %s is installed. This release is %s, an older one: a DOWNGRADE.", pl.From, tgt.Version)
	case caseOverData:
		return fmt.Sprintf("No usable ServerDock program was found, but %s holds data. This installs %s over that data.", instData, tgt.Version)
	}
	return fmt.Sprintf("ServerDock %s is installed. This release is %s: an UPGRADE.", pl.From, tgt.Version)
}

func (e *installEnv) wayBack(pl plan) string {
	const restore = "To go back, stop the service, remove serverdock.db, serverdock.db-wal and serverdock.db-shm from " + instData + " (an old database must never be mixed with a newer -wal), restore your copy of DATA over it (the steps are in docs/install.md), then run"
	if pl.From != "" && pl.From != "unknown" {
		return fmt.Sprintf("There is no automatic way back. %s\n      sudo serverdock upgrade --version %s --downgrade-to %s", restore, pl.From, pl.From)
	}
	return "There is no automatic way back. " + restore + " the install of the older release with --downgrade-to."
}

// printUpdate writes the update printout: the jobs first, then the rules, then the copy
// instruction (RV-M5).
func (e *installEnv) printUpdate(pl plan, tgt target, jobs jobsView) {
	e.say("")
	e.say("%s", e.intro(pl, tgt))
	e.say("")
	e.say("%s", jobs.text())
	e.say("")
	e.say("  - DATA (%s) and %s are kept.", instData, instServerEnv)
	e.say("  - The service stops while it updates: apps' public ports and domains do not answer meanwhile")
	e.say("    (seconds, or up to 10 minutes if the database is migrated).")
	e.say("  - Before updating: check free space (df -h), and prune old images by hand (docker image prune) if the disk")
	e.say("    is filling, keeping the images of deploys you may roll back to.")
	if e.guest {
		e.say("  - Reach the panel over an SSH tunnel (ssh -L 8443:127.0.0.1:8443 you@SERVER), or allow port 8443 only from")
		e.say("    your own addresses.")
	} else {
		e.say("  - Until the panel has a domain with a trusted certificate, reach it over an SSH tunnel (ssh -L 8443:127.0.0.1:443 you@SERVER)")
		e.say("    or allow port 443 only from your own addresses.")
	}
	if pl.Case != caseRepair { // a repair puts the same release in place again: there is no way back to speak of
		e.say("  - %s", e.wayBack(pl))
		e.say("  - If you restore an older copy, ServerDock removes the containers of apps deployed after that copy was made;")
		e.say("    deploy them again.")
	}
	e.say("")
	e.say("Copy DATA off this server first (run it on your own machine). This command stops the service, so apps go offline")
	e.say("until ServerDock starts again. If you stop here and do not update, start it again with:")
	e.say("  ssh root@SERVER systemctl start serverdock")
	e.say("")
	e.say("%s", copyCommand)
	e.say("or, with sudo and a passphrase instead of a key:")
	e.say("%s", copyCommandSudo)
	e.say("")
	e.say("The copy holds the database, keys/master.key, pki/, caddy/ (certificate keys, unsealed), agent.token, pre-migrate")
	e.say("backups and deploy logs. Keep it like a password. Old copies stay live secrets. bin/ is left out on purpose:")
	e.say("an old program must never come back with a restore.")
	e.say("")
}

func isYes(a string) bool {
	switch strings.ToLower(strings.TrimSpace(a)) {
	case "y", "yes":
		return true
	}
	return false
}

// confirmUpdate shows the printout and asks (D9, D10). It runs before anything is
// changed. Both questions default to no; without a terminal it refuses unless --yes.
// done is true when the run ends here.
func (e *installEnv) confirmUpdate(ctx context.Context, st hostState, pl plan, o installOpts, tgt target) (code int, done bool) {
	jobs := e.readJobs(ctx, st)
	e.printUpdate(pl, tgt, jobs)
	if o.Yes {
		e.say("--yes was given: the questions are not asked. You are taking it that the jobs above are fine to interrupt and that DATA is copied.")
		return 0, false
	}
	ask := func(q string) bool {
		var a string
		ok := false
		if e.Ask != nil {
			a, ok = e.Ask(q)
		}
		if !ok {
			e.say("No terminal to ask on. Nothing was changed. Run this from a terminal, or add --yes once you have checked the jobs and copied DATA.")
			return false
		}
		if !isYes(a) {
			e.say("Not confirmed. Nothing was changed.")
			return false
		}
		return true
	}
	if jobs.needsAnswer() {
		if !ask("Stop the service now anyway, interrupting these jobs? [y/N]") {
			return 1, true
		}
	}
	if !ask(fmt.Sprintf("Have you copied DATA off this server, and do you want to %s now? [y/N]", caseVerb(pl))) {
		return 1, true
	}
	return 0, false
}

// ---- the start (D5a step 7, D7a) ----

func (e *installEnv) notify(parent context.Context) (context.Context, context.CancelFunc) {
	if e.NotifyCtx != nil {
		return e.NotifyCtx(parent)
	}
	// A dead pipe on stdout (`| tee`) must not end the run between the stop and the restart.
	release := holdSIGPIPE()
	ctx, cancel := signal.NotifyContext(parent, syscall.SIGINT, syscall.SIGTERM, syscall.SIGHUP)
	return ctx, func() { cancel(); release() }
}

const rerunNote = "The service is stopped and was not started again. Re-run the same command to finish (it is safe to repeat)."

// start is D5a step 7: daemon-reload, enable, reset-failed, restart --no-block, then wait
// for this start's outcome. sig ends when SIGINT, SIGTERM or SIGHUP arrives.
func (e *installEnv) start(ctx, sig context.Context, pl plan, tgt target) int {
	if sig.Err() != nil {
		e.say("%s", rerunNote)
		return 1
	}
	for _, a := range [][]string{{"daemon-reload"}, {"enable", "serverdock"}} {
		e.logf("systemctl %s", strings.Join(a, " "))
		if out, err := e.run(ctx, limitProgram, "systemctl", a...); err != nil {
			e.say("serverdock install: systemctl %s failed (%v %s)", a[0], err, strings.TrimSpace(string(out)))
			e.say("%s", rerunNote)
			return 1
		}
		if sig.Err() != nil {
			e.say("%s", rerunNote)
			return 1
		}
	}
	// A failed unit would refuse the restart; reset-failed also clears the start-limit counter.
	e.logf("systemctl reset-failed serverdock")
	if out, err := e.run(ctx, limitProgram, "systemctl", "reset-failed", "serverdock"); err != nil {
		e.say("Note: systemctl reset-failed did not succeed (%v %s); going on.", err, strings.TrimSpace(string(out)))
	}
	if sig.Err() != nil {
		e.say("%s", rerunNote)
		return 1
	}
	// Server updates from the panel (plan 0030 D6): the path units are turned on (or off, with the
	// opt-out marker) here, after the daemon-reload above; the Place step only wrote files.
	e.hostUnitsStart(ctx)
	// The server buttons' sockets likewise (plan 0049 D13).
	buttonsOpen := e.hostJobsStart(ctx)
	if buttonsOpen != nil {
		e.say("The server buttons are NOT fully off: %v", buttonsOpen)
	}
	if sig.Err() != nil {
		e.say("%s", rerunNote)
		return 1
	}
	env := checks.Env{Run: e.Run, Now: e.Now, Sleep: e.Sleep}
	e.logf("restart")
	// The request itself runs on ctx (a signal cannot cut it short, so whether it was issued is
	// known, and it has its own time cap); only the wait ends with the signal.
	// The step "restart-issued" is reported (to the test hook only) the moment systemd has accepted the request,
	// before the wait: an install killed there has a start queued that nobody is waiting for.
	var issuedErr error
	code, issued := checks.ServiceRestartWaiting(ctx, sig, env, noClaimAfterSignal{w: e.Out, sig: sig}, func() error {
		issuedErr = e.done(installsteps.RestartIssued)
		return issuedErr
	})
	if issuedErr != nil {
		e.say("%v.", issuedErr)
		return 1
	}
	if !issued {
		if sig.Err() != nil {
			e.say("A signal arrived during the restart request, so it is not known whether the start was queued. Check: sudo serverdock status, then re-run the same command.")
			return max(code, 1)
		}
		e.say("The new files are in place, but the restart was not confirmed. If the service is stopped, re-run the same command to finish; check first with: sudo serverdock status")
		return max(code, 1)
	}
	if code != checks.ExitServiceOK {
		e.say("The files of version %s are in place, but ServerDock is not confirmed running. Check: sudo serverdock status", tgt.Version)
		return code
	}
	e.printSuccess(ctx, pl, tgt)
	if buttonsOpen != nil {
		e.say("ServerDock runs, but the server buttons are NOT fully off: %v. After fixing it, run: sudo serverdock host-jobs disable", buttonsOpen)
		return 1
	}
	return 0
}

// noClaimAfterSignal passes the restart's lines through, but once a signal has arrived it
// drops the line that claims the service "was not started" or "was not restarted": after a
// signal that is not known, and the installer says so itself.
type noClaimAfterSignal struct {
	w   io.Writer
	sig context.Context
}

func (n noClaimAfterSignal) Write(b []byte) (int, error) {
	if n.sig.Err() != nil && (bytes.Contains(b, []byte("was not started")) || bytes.Contains(b, []byte("was not restarted"))) {
		return len(b), nil
	}
	return n.w.Write(b)
}

func (e *installEnv) printSuccess(ctx context.Context, pl plan, tgt target) {
	e.say("")
	switch pl.Case {
	case caseFresh:
		e.say("ServerDock %s is installed and running.", tgt.Version)
		if !e.started.IsZero() {
			e.say("%s", elapsedLine(e.now().Sub(e.started)))
		}
		e.firstRun()
	case caseRepair:
		e.say("ServerDock %s is repaired and running.", tgt.Version)
	case caseDowngr:
		e.say("ServerDock is downgraded from %s to %s and running.", pl.From, tgt.Version)
	case caseOverData:
		e.say("ServerDock %s is installed over the existing data and running.", tgt.Version)
	default:
		e.say("ServerDock is upgraded from %s to %s and running.", pl.From, tgt.Version)
	}
	if pl.Case != caseFresh {
		e.say("Check it any time with: sudo serverdock status")
	}
}

// ---- the first-run hand-off (D13) ----

// panelURLs are the panel's URLs on this server's own public addresses, read from the
// interfaces. No outside service is asked what this server's address is.
var cgnat = netip.MustParsePrefix("100.64.0.0/10")

func (e *installEnv) panelURLs() []string {
	if e.LocalAddrs == nil {
		return nil
	}
	as, err := e.LocalAddrs()
	if err != nil {
		return nil
	}
	var urls []string
	seen := map[netip.Addr]bool{}
	for _, a := range as {
		if seen[a] || !a.IsGlobalUnicast() || a.IsPrivate() || cgnat.Contains(a) {
			continue
		}
		seen[a] = true
		host := a.String()
		if a.Is6() {
			host = "[" + host + "]"
		}
		if e.guest {
			host += ":" + strconv.Itoa(front.GuestPanelPort)
		}
		urls = append(urls, "https://"+host+"/setup")
		if len(urls) == 4 {
			break
		}
	}
	return urls
}

var fingerprintRe = sync.OnceValue(func() *regexp.Regexp {
	return regexp.MustCompile(`^[0-9A-Fa-f]{2}(:[0-9A-Fa-f]{2}){31}$`)
})

// panelFingerprint reads the public fingerprint file the server keeps beside the panel
// certificate, through os.Root (nothing is followed out of DATA). Only the exact format
// (32 hex pairs joined by colons) is printed; anything else prints nothing.
func (e *installEnv) panelFingerprint() string {
	r, err := e.dataRoot()
	if err != nil {
		return ""
	}
	defer r.Close()
	// O_NONBLOCK: a FIFO in its place must not hold root's install open for ever.
	f, err := r.OpenFile(filepath.Join("pki", pki.PanelFingerprintFile), os.O_RDONLY|syscall.O_NONBLOCK, 0)
	if err != nil {
		return ""
	}
	defer f.Close()
	if st, err := f.Stat(); err != nil || !st.Mode().IsRegular() {
		return ""
	}
	b, err := io.ReadAll(io.LimitReader(f, 257))
	if err != nil || len(b) > 256 {
		return ""
	}
	fp := strings.TrimSpace(string(b))
	if !fingerprintRe().MatchString(fp) {
		return ""
	}
	return fp
}

// setupTokenFile is the name of the file the server writes its setup token to. Only its
// existence is ever looked at here; it is never opened.
const setupTokenFile = "setup-token"

// completeFirstRunPointer follows the "complete" message: a fresh install that was cut
// off while it waited can be complete before anyone has signed in. While the setup token
// file exists (a stat only), say how to read it and where the first-run steps are.
func (e *installEnv) completeFirstRunPointer() {
	r, err := e.dataRoot()
	if err != nil {
		return
	}
	defer r.Close()
	if _, err := r.Lstat(setupTokenFile); err != nil {
		return
	}
	e.say("")
	e.say("The first sign-in may not be done yet: the setup token is in a file, and is not printed here:")
	e.say("  sudo cat %s/%s", instData, setupTokenFile)
	e.say("It lasts one hour; a restart writes a new one while no administrator exists. The first-run steps (the SSH tunnel, the panel's fingerprint) are at %s", installPageURL)
}

func (e *installEnv) sayFingerprint() {
	if fp := e.panelFingerprint(); fp != "" {
		e.say("    %s", fp)
	} else {
		e.say("    (not available yet; it is in the log: sudo journalctl -u serverdock | grep 'panel certificate')")
	}
}

// firstRun is what a person needs after a fresh install. It never contains the setup
// token; it says where the file is.
func (e *installEnv) firstRun() {
	if e.guest {
		e.firstRunGuest()
		return
	}
	e.say("")
	e.say("First run")
	e.say("  Safest: an SSH tunnel from your own computer:")
	e.say("    ssh -L 8443:127.0.0.1:443 you@this-server")
	e.say("  then open https://localhost:8443/setup")
	urls := e.panelURLs()
	if len(urls) > 0 {
		e.say("  Or on this server's own public address:")
		for _, u := range urls {
			e.say("    %s", u)
		}
		e.say("  Behind NAT or a provider firewall? Use the server's public address instead, and allow port 443.")
	} else {
		e.say("  This server shows no public address on its network interfaces (it may be behind NAT). Use the public address your provider gave it, with https://ADDRESS/setup, and allow port 443.")
	}
	e.say("  Until the panel has a domain with a trusted certificate, prefer the tunnel or allow port 443 only from your own addresses.")
	e.say("  The panel's own certificate is not trusted by browsers yet, so they will warn. Compare the SHA-256 fingerprint they show with:")
	e.sayFingerprint()
	e.say("  The setup token is in a file, and is not printed here:")
	e.say("    sudo cat %s/setup-token", instData)
	e.say("  It lasts one hour; a restart writes a new one while no administrator exists.")
	e.say("")
	e.say("To give the panel a domain: point an A or AAAA record at this server, keep ports 80 and 443 open, then use Settings > Panel address after you sign in.")
	e.say("")
	e.say("Back up: set a backup passphrase in Settings > Backups, and ServerDock backs up its own state every day. Database backups need an S3 target (the same page).")
	e.say("Early use: keep apps whose data is disposable or backed up elsewhere until your backups are set.")
	e.say("More: %s", installPageURL)
	e.say("")
	e.say("Next:")
	if len(urls) > 0 {
		e.say("  1. Open %s (or the tunnel address above)", urls[0])
	} else {
		e.say("  1. Open https://<your server's public address>/setup (or the tunnel address above)")
	}
	e.say("  2. Paste the setup token: sudo cat %s/setup-token (valid for one hour)", instData)
	e.say("  3. Check that the browser's certificate fingerprint matches the one above")
}

// installPageURL is the page a person can open from anywhere; a repository path is no use
// on a server's terminal.
const installPageURL = "https://serverdock.oday-bakkour.com/install/"

// elapsedLine says how long a fresh install took, rounded down to 10 seconds.
func elapsedLine(d time.Duration) string {
	sec := int(d.Seconds()) / 10 * 10
	switch {
	case sec < 10:
		return "Done in under 10 s."
	case sec < 60:
		return fmt.Sprintf("Done in %d s.", sec)
	case sec%60 == 0:
		return fmt.Sprintf("Done in %d min.", sec/60)
	}
	return fmt.Sprintf("Done in %d min %d s.", sec/60, sec%60)
}

// ---- the staging directory (SEC L7) ----

// removeStage removes the staging directory this run was started from: only a directory
// under /var/lib named .serverdock-install.*, owned by root and not a link.
func (e *installEnv) removeStage(stage string) {
	if stage == "" {
		return
	}
	clean := filepath.Clean(stage)
	if filepath.Dir(clean) != e.p(instVarLib) || !strings.HasPrefix(filepath.Base(clean), instStagePrefix) {
		return
	}
	k, st, err := lstatKind(clean)
	if err != nil || k != "dir" || statUID(st) != e.RootUID {
		return
	}
	e.logf("remove stage")
	if err := os.RemoveAll(clean); err != nil {
		e.say("Note: the staging directory %s could not be removed (%v); remove it by hand.", stage, err)
	}
}
