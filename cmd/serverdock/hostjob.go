package main

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"maps"
	"net"
	"os"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/checks"
	"github.com/Docker-Hunterpedia/serverdock/internal/hostjob"
	"github.com/Docker-Hunterpedia/serverdock/internal/hostpanel"
)

// `serverdock host-job` and `serverdock host-read` (plan 0049 D1 to D3, ADR 0054): one
// process for each connection, started by systemd as root. Both check the caller before a
// byte is read. host-job does one job of a compiled-in list and records it; host-read gives
// up root to the user serverdock-journal before it reads the request.

// hostJobEnv is everything the two helpers touch. A test fakes it.
type hostJobEnv struct {
	// Install gives the root prefix, the users, the lock and systemd.
	Install *installEnv
	Prog    hostProgRunner
	PeerUID func() (int, error)
	// Drop gives up root for good (host-read).
	Drop func(uid, gid int) error
	Geteuid,
	Getegid func() int
	// Statfs says the type of the file system at path and the bytes free for anyone.
	Statfs func(path string) (fsType int64, free uint64, err error)
	// AsUser does a task in an account's home as that account (nil: a child process).
	AsUser func(ctx context.Context, t keysTask) (keysAnswer, error)
	// Chown gives a backup folder its owner (nil: fchown).
	Chown func(f *os.File, uid, gid int) error
	// Pause waits (nil: a timer).
	Pause func(ctx context.Context, d time.Duration)
	// GiB is the unit of a swap file's size (0: a GiB; a test makes small files).
	GiB uint64
	// Doctor is `doctor` as root without the parts that read ServerDock's data (nil: the
	// real host).
	Doctor func(ctx context.Context) *checks.Report
	// releaseLock gives up the install lock of the job, for the installer a repair starts.
	releaseLock func()
	// note records what a repair found, before it changes it.
	// False: it could not be recorded, so nothing may be changed.
	note func(found []string) bool
	// Hook is called after each step of a job; an error ends the process there (a test's kill).
	Hook func(step string) error
	// requestID is the id of the job that runs: a change of SSH is named by it.
	requestID string
}

func (h *hostJobEnv) hook(step string) error {
	if h.Hook == nil {
		return nil
	}
	return h.Hook(step)
}

// bootID is this boot's id, "" when it cannot be read.
func (h *hostJobEnv) bootID() string {
	b, err := readCapped(h.Install.p("/proc/sys/kernel/random/boot_id"), 64)
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(b))
}

// caller is the peer check: only the user serverdock, never root. Nothing is read and not a
// byte goes back to anyone else.
func (h *hostJobEnv) caller() (userInfo, bool) {
	svc, ok, err := h.Install.LookupUser(serviceUser)
	peer, perr := h.PeerUID()
	if err != nil || !ok || perr != nil || peer != svc.UID || svc.UID == 0 {
		h.Install.say("refused a caller that is not the user %s (uid %d)", serviceUser, peer)
		return svc, false
	}
	return svc, true
}

// request reads and decodes one request. A refusal is answered, after the request was read.
func (h *hostJobEnv) request(conn net.Conn, check func(hostjob.Request) (hostjob.Job, map[string]string, error)) (hostjob.Request, hostjob.Job, map[string]string, bool) {
	b, err := hostjob.ReadRequest(conn)
	var (
		req    hostjob.Request
		job    hostjob.Job
		values map[string]string
	)
	if err == nil {
		req, err = hostjob.DecodeRequest(b)
	}
	if err == nil {
		job, values, err = check(req)
	}
	if err != nil {
		reason := hostjob.ReasonBadRequest
		if r := (*hostjob.Refusal)(nil); errors.As(err, &r) {
			reason = r.Reason
		}
		h.Install.say("refused a request (%s)", reason)
		hostjob.NewAnswer(conn).Result(hostjob.Result{State: hostjob.StateRefused, Reason: reason})
		return req, job, values, false
	}
	return req, job, values, true
}

// jobFunc does one job: it reports its steps and returns a reason when it failed.
type jobFunc func(ctx context.Context, h *hostJobEnv, values map[string]string, step func(string), out *hostjob.Output) string

// jobRuns is what each job of hostjob's table does; a test holds the two together.
var jobRuns = map[string]jobFunc{
	hostjob.JobUnitStart:   unitJob(hostjob.OpStart),
	hostjob.JobUnitStop:    unitJob(hostjob.OpStop),
	hostjob.JobUnitRestart: unitJob(hostjob.OpRestart),
	hostjob.JobTimeZone:    runTimeZone,
	hostjob.JobDiskClean:   runDiskClean,
	hostjob.JobSwapMake:    runSwapMake,
	hostjob.JobSwapRemove:  runSwapRemove,
	hostjob.JobAutoUpdates: runAutoUpdates,
	hostjob.JobUpdatesSet:  runUpdatesSet,
	hostjob.JobKeyAdd:      runKeyAdd,
	hostjob.JobKeyRemove:   runKeyRemove,
	hostjob.JobTerminalSet: runTerminalSet,
	hostjob.JobFolderAdd:   runFolderAllow,
	hostjob.JobFolderDrop:  runFolderRemove,
	hostjob.JobRepair:      runRepair,
	hostjob.JobPackages:    runRepairPackages,
	hostjob.JobSSHSet:      runSSHSet,
	hostjob.JobFirewallSet: runFirewallSet,
}

// quickRuns are the quick changes: under their own lock only, journal but no record.
var quickRuns = map[string]func(context.Context, *hostJobEnv, map[string]string) (any, string){
	hostjob.QuickKeep: func(ctx context.Context, h *hostJobEnv, v map[string]string) (any, string) {
		return struct{}{}, h.Install.firewall().Keep(ctx, v["id"], v["session"])
	},
	hostjob.QuickBack: func(ctx context.Context, h *hostJobEnv, v map[string]string) (any, string) {
		return struct{}{}, h.Install.firewall().Back(ctx, v["id"])
	},
	hostjob.QuickSync: func(ctx context.Context, h *hostJobEnv, _ map[string]string) (any, string) {
		return h.Install.firewall().Sync(ctx)
	},
	hostjob.QuickSSHKeep: func(ctx context.Context, h *hostJobEnv, v map[string]string) (any, string) {
		return struct{}{}, h.sshGuard().keep(ctx, v["id"], v["session"])
	},
	hostjob.QuickSSHBack: func(ctx context.Context, h *hostJobEnv, v map[string]string) (any, string) {
		return struct{}{}, h.sshGuard().back(ctx, v["id"])
	},
}

// rootReads is what each read of the job socket does; a test holds it to hostjob's table.
var rootReads = map[string]func(context.Context, *hostJobEnv) (any, string){
	hostjob.RootReadKeys:     sshKeys,
	hostjob.RootReadCheck:    rootCheck,
	hostjob.RootReadFirewall: firewallRead,
}

// checkRootRequest decides about a request of the job socket: a job, or a read.
func checkRootRequest(r hostjob.Request) (hostjob.Job, map[string]string, error) {
	if slices.Contains(hostjob.RootReads(), r.Job) {
		return hostjob.CheckRootRead(r)
	}
	if slices.Contains(hostjob.Quicks(), r.Job) {
		return hostjob.CheckQuick(r)
	}
	return hostjob.CheckJob(r)
}

// answerQuick does a quick change (plans 0050 and 0060): the journal says it was asked and
// how it ended; there is no record and no install lock, so that Keep is not held up.
func (h *hostJobEnv) answerQuick(ctx context.Context, job hostjob.Job, id string, values map[string]string, answer *hostjob.Answer) int {
	e := h.Install
	ctx, cancel := context.WithTimeout(ctx, job.Timeout)
	defer cancel()
	run := quickRuns[job.Name]
	if run == nil {
		answer.Result(hostjob.Result{State: hostjob.StateRefused, Reason: hostjob.ReasonUnknownJob})
		return 1
	}
	data, reason := run(ctx, h, values)
	e.say("host-job: %s request %s: %s", job.Name, id, reason)
	b, err := json.Marshal(data)
	if err != nil && reason == "" {
		reason = hostjob.ReasonCommand
	}
	if reason != "" {
		answer.Result(hostjob.Result{State: hostjob.StateFailed, Reason: reason})
		return 1
	}
	answer.Result(hostjob.Result{State: hostjob.StateSucceeded, Data: b})
	return 0
}

// answerRootRead answers a read: nothing is recorded, nothing changes and nothing of what it
// found is written to the journal.
func (h *hostJobEnv) answerRootRead(ctx context.Context, job hostjob.Job, answer *hostjob.Answer) int {
	e := h.Install
	ctx, cancel := context.WithTimeout(ctx, job.Timeout)
	defer cancel()
	read := rootReads[job.Name]
	if read == nil {
		answer.Result(hostjob.Result{State: hostjob.StateRefused, Reason: hostjob.ReasonUnknownJob})
		return 1
	}
	data, reason := read(ctx, h)
	var b []byte
	if reason == "" {
		var err error
		if b, err = json.Marshal(data); err != nil {
			reason = hostjob.ReasonCommand
		}
	}
	if reason != "" {
		e.say("host-job: %s failed (%s)", job.Name, reason)
		answer.Result(hostjob.Result{State: hostjob.StateFailed, Reason: reason})
		return 1
	}
	answer.Result(hostjob.Result{State: hostjob.StateSucceeded, Data: b})
	return 0
}

func valuesText(v map[string]string) string {
	var s []string
	for _, k := range slices.Sorted(maps.Keys(v)) {
		s = append(s, k+"="+v[k])
	}
	return strings.Join(s, " ")
}

// runHostJob serves one connection of the job socket and returns the exit status. It goes on
// when the caller goes away: restarting ServerDock ends the caller.
func runHostJob(ctx context.Context, h *hostJobEnv, conn net.Conn) int {
	defer conn.Close()
	e := h.Install
	if e.EUID != e.RootUID {
		e.say("host-job: it must be started by systemd as root")
		return 1
	}
	svc, ok := h.caller()
	if !ok {
		return 1
	}
	req, job, values, ok := h.request(conn, checkRootRequest)
	if !ok {
		return 1
	}
	answer := hostjob.NewAnswer(conn)
	refuse := func(reason string, err error) int {
		e.say("host-job: %s request %s refused (%s) %v", job.Name, req.ID, reason, err)
		answer.Result(hostjob.Result{State: hostjob.StateRefused, Reason: reason})
		return 1
	}
	if slices.Contains(hostjob.RootReads(), job.Name) {
		if e.hostJobsMarker() {
			return refuse(hostjob.ReasonConsoleOff, nil)
		}
		return h.answerRootRead(context.WithoutCancel(ctx), job, answer)
	}
	if slices.Contains(hostjob.Quicks(), job.Name) {
		if e.hostJobsMarker() {
			return refuse(hostjob.ReasonConsoleOff, nil)
		}
		return h.answerQuick(context.WithoutCancel(ctx), job, req.ID, values, answer)
	}
	run := jobRuns[job.Name]
	if run == nil {
		return refuse(hostjob.ReasonUnknownJob, nil)
	}
	unlock, ref := e.acquireLock()
	if ref != nil {
		return refuse(hostjob.ReasonBusy, nil)
	}
	unlock = sync.OnceFunc(unlock)
	h.releaseLock = unlock
	defer unlock()
	// Root reads the marker itself: a socket that could not be closed does nothing.
	if e.hostJobsMarker() {
		return refuse(hostjob.ReasonConsoleOff, nil)
	}
	// A change past its time goes back first; while one waits, SSH's or the firewall's, no
	// job runs (plan 0050 D5, plan 0060 D3).
	if reason, _ := e.waitingChange(context.WithoutCancel(ctx), h.sshGuard()); reason != "" {
		return refuse(reason, nil)
	}
	dropAlive, err := holdAlive(e.p(checks.HostJobAlivePath), e.RootUID, svc.GID)
	if err != nil {
		return refuse(hostjob.ReasonBusy, err)
	}
	defer dropAlive()
	if h.hook("locked") != nil {
		return 1
	}
	ctx = context.WithoutCancel(ctx)

	// The record first: "running" is on disk before anything changes.
	rec := hostjob.Writer{Dir: e.p(checks.HostJobsDir), UID: e.RootUID, GID: svc.GID}
	boot := h.bootID()
	if boot == "" {
		return refuse(hostjob.ReasonUnsupported, errors.New("no boot id"))
	}
	if rec.Has(req.ID) {
		return refuse(hostjob.ReasonBadRequest, errors.New("that request id was used"))
	}
	err = rec.Begin(hostjob.Entry{ID: req.ID, Job: job.Name, BootID: boot, StartedAt: e.now().UTC()})
	switch {
	case err != nil && job.Name != hostjob.JobDiskClean:
		return refuse(hostjob.ReasonNoRecord, err)
	case err != nil:
		// Cleaning is the way out of a full disk, so it runs without its record (D3). The
		// caller gets the result; a caller that is gone finds nothing and says "unknown".
		e.say("host-job: %s request %s: no record could be written, going on: %v", job.Name, req.ID, err)
	}
	if h.hook("recorded") != nil {
		return 1
	}
	// Every program that could run here keeps our units as this version writes them. A repair
	// does not: it says what differs first, and the installer writes them.
	if job.Name != hostjob.JobRepair {
		if err := e.refreshHostJobUnits(ctx); err != nil {
			e.say("host-job: the units could not be written again: %v", err)
		}
		e.refreshFirewallUnits(ctx)
		e.refreshSSHUnits(ctx)
	}
	h.requestID = req.ID
	h.note = func(found []string) bool {
		err := rec.Found(req.ID, found)
		if err != nil {
			e.say("host-job: %s request %s: what was found could not be recorded: %v", job.Name, req.ID, err)
		}
		return err == nil
	}

	// A key to add is named by its fingerprint: its text and name stay out of the journal.
	e.say("host-job: %s %s request %s: started", job.Name, valuesText(hostpanel.Recorded(job.Name, values)), req.ID)
	answer.Step(hostjob.StepChecking)
	var out hostjob.Output
	jctx, cancel := context.WithTimeout(ctx, job.Timeout)
	defer cancel()
	reason := run(jctx, h, values, answer.Step, &out)
	if h.hook("ran") != nil {
		return 1
	}
	state := hostjob.StateSucceeded
	if reason != "" {
		state = hostjob.StateFailed
	}
	if err := rec.End(req.ID, state, reason, e.now().UTC(), out.Detail); err != nil {
		e.say("host-job: %s request %s: the end could not be recorded: %v", job.Name, req.ID, err)
	}
	if h.hook("ended") != nil {
		return 1
	}
	e.say("host-job: %s request %s: %s %s", job.Name, req.ID, state, reason)
	answer.Result(hostjob.Result{State: state, Reason: reason, Detail: out.Detail, Output: out.Lines})
	return 0
}

// journalIDs are the user and the only group the read helper becomes.
func (h *hostJobEnv) journalIDs() (uid, gid int, err error) {
	u, ok, err := h.Install.LookupUser(checks.JournalUser)
	if err != nil || !ok {
		return 0, 0, errors.New("the user " + checks.JournalUser + " does not exist")
	}
	if !h.Install.journalUserOurs() {
		return 0, 0, errors.New("the user " + checks.JournalUser + " is not the one ServerDock makes")
	}
	groups, err := h.Install.groups()
	if err != nil {
		return 0, 0, err
	}
	g, ok := groups[checks.JournalGroup]
	svc, sok, serr := h.Install.LookupUser(serviceUser)
	if !ok || g.gid == 0 || u.UID == 0 || serr != nil || !sok || u.UID == svc.UID {
		return 0, 0, errors.New("the user " + checks.JournalUser + " or the group " + checks.JournalGroup + " is not what the helper needs")
	}
	return u.UID, g.gid, nil
}

// runHostRead serves one connection of the read socket. Root is given up before the first
// byte is read: the journal and the request are parsed by a user that can do nothing else.
func runHostRead(h *hostJobEnv, conn net.Conn) int {
	defer conn.Close()
	e := h.Install
	if e.EUID != e.RootUID {
		e.say("host-read: it must be started by systemd as root")
		return 1
	}
	if _, ok := h.caller(); !ok {
		return 1
	}
	// Looked at as root, before it is given up.
	off := e.hostJobsMarker()
	uid, gid, err := h.journalIDs()
	if err == nil {
		err = h.Drop(uid, gid)
	}
	if err == nil && (h.Geteuid() != uid || h.Getegid() != gid) {
		err = errors.New("root was not given up")
	}
	if err != nil {
		// Nothing is read as root: the caller gets no answer.
		e.say("host-read: %v", err)
		return 1
	}
	_, job, values, ok := h.request(conn, hostjob.CheckRead)
	if !ok {
		return 1
	}
	answer := hostjob.NewAnswer(conn)
	if off {
		e.say("host-read: %s refused (%s)", job.Name, hostjob.ReasonConsoleOff)
		answer.Result(hostjob.Result{State: hostjob.StateRefused, Reason: hostjob.ReasonConsoleOff})
		return 1
	}
	read := hostReads[job.Name]
	if read == nil {
		answer.Result(hostjob.Result{State: hostjob.StateRefused, Reason: hostjob.ReasonUnknownJob})
		return 1
	}
	ctx, cancel := context.WithTimeout(context.Background(), job.Timeout)
	defer cancel()
	data, reason := read(ctx, h, values)
	var b []byte
	if reason == "" {
		if b, err = json.Marshal(data); err != nil {
			reason = hostjob.ReasonCommand
		}
	}
	if reason != "" {
		// The reason only: never a value of the request, never a line of the journal.
		e.say("host-read: %s failed (%s)", job.Name, reason)
		answer.Result(hostjob.Result{State: hostjob.StateFailed, Reason: reason})
		return 1
	}
	answer.Result(hostjob.Result{State: hostjob.StateSucceeded, Data: b})
	return 0
}

// hostHelperMain serves "host-job" and "host-read"; only their units call them.
func hostHelperMain(name string, args []string, stderr io.Writer) int {
	say := func(s string) { _, _ = io.WriteString(stderr, "serverdock "+name+": "+s+"\n") }
	if len(args) != 0 {
		say("usage: serverdock " + name + " (only systemd runs it)")
		return 2
	}
	nc, err := net.FileConn(os.NewFile(0, name+" socket"))
	conn, ok := nc.(*net.UnixConn)
	if err != nil || !ok {
		say("standard input is not the socket; only systemd runs this")
		return 2
	}
	env, err := realInstallEnv(stderr, installOpts{})
	if err != nil {
		say(err.Error())
		return 1
	}
	h := &hostJobEnv{Install: env, Prog: execHostProg{}, PeerUID: func() (int, error) { return peerUID(conn) }, Drop: dropToUser,
		Geteuid: os.Geteuid, Getegid: os.Getegid, Statfs: statfs}
	if name == "host-read" {
		// A line of `journalctl -o json` is longer than one of apt.
		h.Prog = execHostProg{maxLine: maxJournalLine}
	}
	// The helper's own time limit; the unit's RuntimeMaxSec is the same or less.
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Hour)
	defer cancel()
	if name == "host-read" {
		return runHostRead(h, conn)
	}
	return runHostJob(ctx, h, conn)
}
