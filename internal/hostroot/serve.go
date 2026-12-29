package hostroot

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"runtime"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/hostbase"
	"github.com/Docker-Hunterpedia/serverdock/internal/hostjob"
	"github.com/Docker-Hunterpedia/serverdock/internal/release"
)

// One connection of the helper's sockets (plan 0062 D2 and D5): one process for each, started
// by systemd as root. The caller is checked before a byte is read. This version answers
// `ping` and runs `helper.update`; the other names of the list come with the move of the
// jobs out of the panel's program, and are refused as unsupported until then.

const (
	// AgentUser is the only account the sockets answer.
	AgentUser = "serverdock-agent"
	groupFile = "/etc/group"
	bootFile  = "/proc/sys/kernel/random/boot_id"
	// runLock lets one job run at a time.
	runLock = "/run/serverdock-host-job.lock"
)

// Helper answers connections. Nil functions are the real ones.
type Helper struct {
	Gate    Gate
	Version string
	Euid    int
	Log     io.Writer
	Peer    func(net.Conn) (int, error)
	Drop    func(uid, gid int) error
	Update  func(ctx context.Context, agentUID, agentGID uint32) error
	// gid replaces the agent's group as the record's owner (a test that is not root).
	gid *int
}

func (h *Helper) say(format string, a ...any) {
	fmt.Fprintf(h.Log, "serverdock-host: "+format+"\n", a...)
}

// account reads one line of /etc/passwd.
func (g Gate) account(name string) (f []string, err error) {
	b, err := os.ReadFile(g.p(passwdFile))
	if err != nil {
		return nil, err
	}
	for line := range strings.Lines(string(b)) {
		if f := strings.Split(strings.TrimSuffix(line, "\n"), ":"); len(f) == 7 && f[0] == name {
			return f, nil
		}
	}
	return nil, errors.New("the user " + name + " does not exist")
}

// AgentIDs are the agent's user and group. Root does not count as the agent.
func (g Gate) AgentIDs() (uid, gid int, err error) {
	f, err := g.account(AgentUser)
	if err != nil {
		return 0, 0, err
	}
	uid, uerr := strconv.Atoi(f[2])
	gid, gerr := strconv.Atoi(f[3])
	if uerr != nil || gerr != nil || uid <= 0 || gid <= 0 {
		return 0, 0, errors.New("the user " + AgentUser + " is not what the helper needs")
	}
	return uid, gid, nil
}

// journalIDs are the user and the only group the read helper becomes.
func (g Gate) journalIDs(agentUID int) (uid, gid int, err error) {
	bad := errors.New("the user " + hostbase.JournalUser + " or the group " + hostbase.JournalGroup + " is not what the helper needs")
	there, ours, err := g.journalUser()
	if err != nil || !there || !ours {
		return 0, 0, bad
	}
	f, err := g.account(hostbase.JournalUser)
	if err != nil {
		return 0, 0, err
	}
	b, err := os.ReadFile(g.p(groupFile))
	if err != nil {
		return 0, 0, err
	}
	journal := ""
	for line := range strings.Lines(string(b)) {
		if gr := strings.Split(line, ":"); len(gr) >= 3 && gr[0] == hostbase.JournalGroup {
			journal = gr[2]
		}
	}
	uid, uerr := strconv.Atoi(f[2])
	gid, gerr := strconv.Atoi(f[3])
	if uerr != nil || gerr != nil || uid <= 0 || gid <= 0 || uid == agentUID || f[3] != journal {
		return 0, 0, bad
	}
	return uid, gid, nil
}

// caller checks who started this process and who is at the other end.
func (h *Helper) caller(conn net.Conn) (uid, gid int, ok bool) {
	if h.Euid != h.Gate.RootUID {
		h.say("it must be started by systemd as root")
		return 0, 0, false
	}
	peer := h.Peer
	if peer == nil {
		peer = hostjob.PeerUID
	}
	uid, gid, err := h.Gate.AgentIDs()
	got, perr := peer(conn)
	if err != nil || perr != nil || got != uid {
		h.say("refused a caller that is not the user %s", AgentUser)
		return 0, 0, false
	}
	return uid, gid, true
}

func (h *Helper) bootID() string {
	b, err := os.ReadFile(h.Gate.p(bootFile))
	if err != nil || len(b) > 64 {
		return ""
	}
	return strings.TrimSpace(string(b))
}

func refuse(a *hostjob.Answer, err error) int {
	reason := hostjob.ReasonBadRequest
	if r := (*hostjob.Refusal)(nil); errors.As(err, &r) {
		reason = r.Reason
	}
	a.Result(hostjob.Result{State: hostjob.StateRefused, Reason: reason})
	return 1
}

func readRequest(conn net.Conn) (hostjob.Request, error) {
	b, err := hostjob.ReadRequest(conn)
	if err != nil {
		return hostjob.Request{}, err
	}
	return hostjob.DecodeRequest(b)
}

// ping answers what this helper is and allows. It takes no lock: helper.update holds the
// run lock while the new program is asked.
func (h *Helper) ping(a *hostjob.Answer, req hostjob.Request, allowed Allowance, boot string) int {
	if _, _, err := hostjob.CheckRead(req); err != nil {
		return refuse(a, err)
	}
	if err := allowed.Check(req.Job); err != nil {
		return refuse(a, err)
	}
	b, err := json.Marshal(hostjob.PingData{Version: h.Version, Level: string(allowed.level), Names: Allowed(allowed.level), BootID: boot})
	if err != nil {
		return refuse(a, err)
	}
	a.Result(hostjob.Result{State: hostjob.StateSucceeded, Data: b})
	return 0
}

// ServeRead answers one connection of the read socket. What root chose is read as root; then
// root is given up for good, and only then the request is read.
func (h *Helper) ServeRead(conn net.Conn) int {
	defer conn.Close()
	agent, _, ok := h.caller(conn)
	if !ok {
		return 1
	}
	allowed, boot := h.Gate.Allowance(), h.bootID()
	uid, gid, err := h.Gate.journalIDs(agent)
	if err != nil {
		h.say("%v", err)
		return 1
	}
	drop := h.Drop
	if drop == nil {
		drop = hostjob.DropToUser
	}
	if err := drop(uid, gid); err != nil {
		h.say("root could not be given up: %v", err)
		return 1
	}
	a := hostjob.NewAnswer(conn)
	req, err := readRequest(conn)
	if err != nil {
		return refuse(a, err)
	}
	if req.Job == hostjob.ReadPing {
		return h.ping(a, req, allowed, boot)
	}
	if _, _, err := hostjob.CheckRead(req); err != nil {
		return refuse(a, err)
	}
	if err := allowed.Check(req.Job); err != nil {
		return refuse(a, err)
	}
	return refuse(a, refusal(hostjob.ReasonUnsupported))
}

// ServeJob answers one connection of the job socket. A job goes on when the caller goes away.
func (h *Helper) ServeJob(ctx context.Context, conn net.Conn) int {
	defer conn.Close()
	agentUID, agentGID, ok := h.caller(conn)
	if !ok {
		return 1
	}
	a := hostjob.NewAnswer(conn)
	req, err := readRequest(conn)
	if err != nil {
		return refuse(a, err)
	}
	if req.Job == hostjob.ReadPing {
		return h.ping(a, req, h.Gate.Allowance(), h.bootID())
	}
	job, values, err := h.Gate.Parse(req)
	if err != nil {
		h.say("refused a request: %v", err)
		return refuse(a, err)
	}
	if job.Name != hostjob.JobHelperUpdate {
		return refuse(a, refusal(hostjob.ReasonUnsupported))
	}

	gid := agentGID
	if h.gid != nil {
		gid = *h.gid
	}
	w := hostjob.Writer{Dir: h.Gate.p(hostbase.HostJobsDir), UID: h.Gate.RootUID, GID: gid}
	// repeat answers from the record when the id is in it, and nothing starts. An answer can
	// only say how a job ended: for one that has not ended, a step says "recorded", and the
	// caller asks the record, where Decide tells a running job from a killed helper.
	repeat := func() (int, bool) {
		e, found, err := w.Repeat(req.ID, job.Name, values)
		switch {
		case err != nil:
			return refuse(a, err), true
		case !found:
			return 0, false
		case e.State == hostjob.StateSucceeded || e.State == hostjob.StateFailed:
			a.Result(hostjob.Result{State: e.State, Reason: e.Reason, Detail: e.Detail})
		default:
			a.Step(hostjob.StepChecking)
		}
		return 0, true
	}
	if code, done := repeat(); done {
		return code
	}
	lock, err := os.OpenFile(h.Gate.p(runLock), os.O_RDWR|os.O_CREATE|syscall.O_NOFOLLOW, 0o600)
	if err != nil {
		return refuse(a, refusal(hostjob.ReasonBusy))
	}
	defer lock.Close()
	if err := syscall.Flock(int(lock.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		return refuse(a, refusal(hostjob.ReasonBusy))
	}
	// Once more under the lock: the first copy of this request may just have ended.
	if code, done := repeat(); done {
		return code
	}
	drop, err := hostjob.HoldAlive(h.Gate.p(hostbase.HostJobAlivePath), h.Gate.RootUID, gid)
	if err != nil {
		h.say("the alive lock: %v", err)
		return refuse(a, refusal(hostjob.ReasonBusy))
	}
	defer drop()

	boot := h.bootID()
	if boot == "" {
		return refuse(a, refusal(hostjob.ReasonUnsupported))
	}
	// The record first: "running" is on disk before anything changes.
	if err := w.Begin(hostjob.Entry{ID: req.ID, Job: job.Name, BootID: boot, Hash: hostjob.RequestHash(job.Name, values), StartedAt: time.Now().UTC()}); err != nil {
		h.say("no record could be written: %v", err)
		return refuse(a, refusal(hostjob.ReasonNoRecord))
	}
	h.say("%s request %s: started", job.Name, req.ID)
	a.Step(hostjob.StepChecking)

	jctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), job.Timeout)
	defer cancel()
	update := h.Update
	if update == nil {
		update = h.update
	}
	var out hostjob.Output
	state, reason := hostjob.StateSucceeded, ""
	if err := update(jctx, uint32(agentUID), uint32(agentGID)); err != nil {
		state, reason = hostjob.StateFailed, hostjob.ReasonCommand
		var r *hostjob.Refusal
		switch {
		case errors.As(err, &r):
			reason = r.Reason
		case errors.Is(err, ErrBusy):
			reason = hostjob.ReasonBusy
		}
		out.Add(err.Error())
	}
	// A result that cannot be written does not keep the end from the record.
	if err := w.WriteResult(req.ID, nil, out.Lines); err != nil {
		h.say("%s request %s: the result could not be written: %v", job.Name, req.ID, err)
	}
	if err := w.End(req.ID, state, reason, time.Now().UTC()); err != nil {
		h.say("%s request %s: the end could not be recorded: %v", job.Name, req.ID, err)
	}
	h.say("%s request %s: %s %s", job.Name, req.ID, state, reason)
	a.Result(hostjob.Result{State: state, Reason: reason, Output: out.Lines})
	return 0
}

// update is helper.update on a real server. The new program is asked as the agent's user.
func (h *Helper) update(ctx context.Context, agentUID, agentGID uint32) error {
	u := &Updater{Gate: h.Gate, GOOS: runtime.GOOS, GOARCH: runtime.GOARCH, Fetch: release.Fetcher{UserAgent: "serverdock-host"},
		MinVersion: h.Version, SelfCheck: SelfCheck, Ping: PingAs(h.Gate.p(ProgramPath), agentUID, agentGID)}
	return u.Update(ctx, time.Now())
}
