package main

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/Docker-Hunterpedia/serverdock/internal/checks"
	"github.com/Docker-Hunterpedia/serverdock/internal/hostjob"
)

const (
	jobID      = "0123456789abcdef0123456789abcdef"
	jobSvcUID  = 4242
	jobReadUID = 4243
	restartReq = `{"id":"` + jobID + `","job":"unit.restart","values":{"unit":"serverdock.service","allow":"important"}}`
	showCmd    = "systemctl show --no-pager --property=" + hostjob.ShowProperties + " -- serverdock.service"
	failedCmd  = "systemctl is-failed -- serverdock.service"
	restartCmd = "systemctl restart -- serverdock.service"
	resetCmd   = "systemctl reset-failed -- serverdock.service"
)

type jobRig struct {
	*fakeHost
	env  *hostJobEnv
	prog *fakeProg
	peer int
}

func newJobRig(t *testing.T) *jobRig {
	t.Helper()
	h := newHost(t)
	h.users[serviceUser] = userInfo{UID: jobSvcUID, GID: os.Getegid()}
	h.users[checks.JournalUser] = userInfo{UID: jobReadUID, GID: 190}
	for abs, text := range map[string]string{
		"/proc/sys/kernel/random/boot_id": rigBoot + "\n",
		"/etc/group":                      "root:x:0:\nsystemd-journal:x:190:\n",
		"/etc/passwd":                     journalLine(journalComment),
	} {
		if err := os.MkdirAll(filepath.Dir(h.p(abs)), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(h.p(abs), []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	r := &jobRig{fakeHost: h, prog: &fakeProg{out: map[string][]string{}, exit: map[string]int{}}, peer: jobSvcUID}
	r.env = &hostJobEnv{Install: h.env, Prog: r.prog, PeerUID: func() (int, error) { return r.peer, nil },
		Geteuid: os.Geteuid, Getegid: os.Getegid}
	r.unit("serverdock.service", "active", "enabled")
	return r
}

func journalLine(comment string) string {
	return checks.JournalUser + ":x:4243:190:" + comment + ":/nonexistent:/usr/sbin/nologin\n"
}

// unixPair is the connection systemd hands to a helper, and the caller's end of it.
func unixPair(t *testing.T) (caller, helper *net.UnixConn) {
	t.Helper()
	dir, err := os.MkdirTemp("", "hj")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	l, err := net.Listen("unix", filepath.Join(dir, "s"))
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	c, err := net.Dial("unix", l.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	s, err := l.Accept()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { c.Close(); s.Close() })
	return c.(*net.UnixConn), s.(*net.UnixConn)
}

func send(t *testing.T, c *net.UnixConn, req string) {
	t.Helper()
	if _, err := c.Write([]byte(req)); err != nil {
		t.Fatal(err)
	}
	if err := c.CloseWrite(); err != nil {
		t.Fatal(err)
	}
}

// run serves one request and returns the exit status and what came back.
func (r *jobRig) run(req string) (int, hostjob.Result, error) {
	r.t.Helper()
	c, s := unixPair(r.t)
	// A long request does not fit the socket's buffer: it is sent while the helper reads.
	go func() {
		_, _ = c.Write([]byte(req))
		_ = c.CloseWrite()
	}()
	code := runHostJob(context.Background(), r.env, s)
	res, err := hostjob.ReadAnswer(c, nil)
	return code, res, err
}

func (r *jobRig) record() *hostjob.Record {
	rec, err := hostjob.ReadRecord(checks.OSFS{Root: r.root}, checks.HostJobsDir, uint32(os.Geteuid()), uint32(os.Getegid()))
	if err != nil {
		return nil
	}
	return rec
}

func (r *jobRig) restarts() int {
	n := 0
	for _, c := range r.prog.joined() {
		if c == restartCmd {
			n++
		}
	}
	return n
}

func TestHostJobRunsAndRecords(t *testing.T) {
	r := newJobRig(t)
	r.prog.during = func([]string) {
		// "running" is on disk, and the lock held, before anything changes.
		if st, _ := hostjob.Decide(r.record(), jobID, rigBoot, true); st != hostjob.StateRunning {
			t.Errorf("while the program runs: %s", st)
		}
		if _, ref := r.env.Install.acquireLock(); ref == nil {
			t.Error("the install lock is not held")
		}
	}
	code, res, err := r.run(restartReq)
	if code != 0 || err != nil || res.State != hostjob.StateSucceeded {
		t.Fatalf("%d %+v %v\n%s", code, res, err, r.out.String())
	}
	// The start limit is cleared before the restart.
	if got := r.prog.joined(); !slices.Equal(got, []string{showCmd, resetCmd, restartCmd, failedCmd}) {
		t.Errorf("ran %v", got)
	}
	if !slices.Equal(r.prog.calls[0].env, hostProgEnv) {
		t.Errorf("environment %v", r.prog.calls[0].env)
	}
	if st, e := hostjob.Decide(r.record(), jobID, rigBoot, false); st != hostjob.StateSucceeded || e.FinishedAt.IsZero() {
		t.Errorf("%s %+v", st, e)
	}
	if out := r.out.String(); !strings.Contains(out, "unit.restart allow=important unit=serverdock.service request "+jobID+": started") {
		t.Errorf("the journal:\n%s", out)
	}
	// The same id again does nothing.
	if _, res, _ := r.run(restartReq); res.State != hostjob.StateRefused || r.restarts() != 1 {
		t.Errorf("replayed: %+v", res)
	}
}

func TestHostJobFailedCommand(t *testing.T) {
	r := newJobRig(t)
	r.prog.exit[resetCmd] = 1
	r.prog.exit[restartCmd] = 1
	r.prog.out[restartCmd] = []string{"\x1b[31mJob failed.\x1b[0m"}
	_, res, err := r.run(restartReq)
	if err != nil || res.State != hostjob.StateFailed || res.Reason != hostjob.ReasonCommand || !slices.Equal(res.Output, []string{"Job failed."}) {
		t.Fatalf("%+v %v", res, err)
	}
	if st, _ := hostjob.Decide(r.record(), jobID, rigBoot, false); st != hostjob.StateFailed {
		t.Errorf("%s", st)
	}
}

func TestHostJobRefusals(t *testing.T) {
	for name, c := range map[string]struct {
		set    func(r *jobRig)
		req    string
		reason string
	}{
		"unknown job": {func(*jobRig) {}, `{"id":"` + jobID + `","job":"unit.kill"}`, hostjob.ReasonUnknownJob},
		"not a unit":  {func(*jobRig) {}, strings.Replace(restartReq, "serverdock.service", "reboot.target", 1), hostjob.ReasonBadValue},
		"two objects": {func(*jobRig) {}, restartReq + restartReq, hostjob.ReasonBadRequest},
		"too large":   {func(*jobRig) {}, strings.Repeat("x", 20000), hostjob.ReasonTooLarge},
		"an install runs": {func(r *jobRig) {
			unlock, ref := r.env.Install.acquireLock()
			if ref != nil {
				r.t.Fatal(ref.Msg)
			}
			r.t.Cleanup(unlock)
		}, restartReq, hostjob.ReasonBusy},
		// The record cannot be written, as on a full disk.
		"no record": {func(r *jobRig) {
			if err := os.MkdirAll(r.p(checks.HostStateDir), 0o755); err != nil {
				r.t.Fatal(err)
			}
			if err := os.WriteFile(r.p(checks.HostJobsDir), nil, 0o644); err != nil {
				r.t.Fatal(err)
			}
		}, restartReq, hostjob.ReasonNoRecord},
		"turned off at the console": {func(r *jobRig) {
			if err := r.env.Install.writeMarker(checks.HostJobsOffMarker, hostJobsOffText); err != nil {
				r.t.Fatal(err)
			}
		}, restartReq, hostjob.ReasonConsoleOff},
		"no boot id": {func(r *jobRig) { _ = os.Remove(r.p("/proc/sys/kernel/random/boot_id")) }, restartReq, hostjob.ReasonUnsupported},
	} {
		r := newJobRig(t)
		c.set(r)
		code, res, err := r.run(c.req)
		if code != 1 || err != nil || res.State != hostjob.StateRefused || res.Reason != c.reason {
			t.Errorf("%s: %d %+v %v", name, code, res, err)
		}
		if len(r.prog.calls) != 0 {
			t.Errorf("%s: ran %v", name, r.prog.joined())
		}
	}
}

// Another caller gets not a byte, and nothing of its request is read.
func TestHelpersRefuseAForeignCaller(t *testing.T) {
	for _, peer := range []int{0, 1000, jobReadUID} {
		for _, read := range []bool{false, true} {
			r := newJobRig(t)
			r.peer = peer
			r.env.Drop = func(int, int) error { t.Error("dropped for a foreign caller"); return nil }
			c, s := unixPair(t)
			send(t, c, restartReq)
			conn := &watchedConn{UnixConn: s}
			var code int
			if read {
				code = runHostRead(r.env, conn)
			} else {
				code = runHostJob(context.Background(), r.env, conn)
			}
			b, _ := io.ReadAll(c)
			if code != 1 || len(b) != 0 || conn.reads != 0 || len(r.prog.calls) != 0 || r.record() != nil {
				t.Errorf("uid %d read %v: %d %q, %d reads", peer, read, code, b, conn.reads)
			}
		}
	}
}

type watchedConn struct {
	*net.UnixConn
	reads int
}

func (w *watchedConn) Read(p []byte) (int, error) {
	w.reads++
	return w.UnixConn.Read(p)
}

// Killed at each step, the record never claims more than happened: succeeded only once the
// end was written.
func TestHostJobKilledAtEachStep(t *testing.T) {
	for step, want := range map[string]string{
		"locked":   hostjob.StateUnknown,
		"recorded": hostjob.StateUnknown,
		"ran":      hostjob.StateUnknown,
		"ended":    hostjob.StateSucceeded,
	} {
		r := newJobRig(t)
		r.env.Hook = func(s string) error {
			if s == step {
				return errors.New("killed")
			}
			return nil
		}
		_, _, err := r.run(restartReq)
		if err == nil {
			t.Errorf("%s: a killed helper answered", step)
		}
		if got, _ := hostjob.Decide(r.record(), jobID, rigBoot, false); got != want {
			t.Errorf("killed at %s: %s, want %s", step, got, want)
		}
		if got, _ := hostjob.Decide(r.record(), jobID, "99999999-9999-9999-9999-999999999999", false); got == hostjob.StateSucceeded && step != "ended" {
			t.Errorf("killed at %s, after a restart of the server: %s", step, got)
		}
	}
}

// The caller going away (a restart of ServerDock) does not stop the job.
func TestHostJobFinishesWithoutItsCaller(t *testing.T) {
	r := newJobRig(t)
	c, s := unixPair(t)
	send(t, c, restartReq)
	r.prog.during = func([]string) { c.Close() }
	if code := runHostJob(context.Background(), r.env, s); code != 0 {
		t.Fatalf("%d", code)
	}
	if got, _ := hostjob.Decide(r.record(), jobID, rigBoot, false); got != hostjob.StateSucceeded || r.restarts() != 1 {
		t.Errorf("%s", got)
	}
}

func TestEveryJobOfTheTableRuns(t *testing.T) {
	if len(jobRuns) != len(hostjob.Jobs()) {
		t.Errorf("%d and %d", len(jobRuns), len(hostjob.Jobs()))
	}
	for _, n := range hostjob.Jobs() {
		if jobRuns[n] == nil {
			t.Errorf("%s does nothing", n)
		}
	}
}

func TestHostReadGivesUpRootBeforeItReads(t *testing.T) {
	r := newJobRig(t)
	c, s := unixPair(t)
	send(t, c, `{"id":"`+jobID+`","job":"ping"}`)
	conn := &watchedConn{UnixConn: s}
	dropped := false
	uid, gid := os.Geteuid(), os.Getegid()
	r.env.Geteuid, r.env.Getegid = func() int { return uid }, func() int { return gid }
	r.env.Drop = func(u, g int) error {
		if conn.reads != 0 {
			t.Error("read as root")
		}
		if u != jobReadUID || g != 190 {
			t.Errorf("dropped to %d:%d", u, g)
		}
		dropped, uid, gid = true, u, g
		return nil
	}
	if code := runHostRead(r.env, conn); code != 0 || !dropped {
		t.Fatalf("%d\n%s", code, r.out.String())
	}
	res, err := hostjob.ReadAnswer(c, nil)
	var data struct{ UID int }
	if err != nil || json.Unmarshal(res.Data, &data) != nil || data.UID != jobReadUID {
		t.Errorf("%+v %v", res, err)
	}
}

// Where root cannot be given up, nothing is read and nothing answered.
func TestHostReadStaysSilentWhenItCannotGiveUpRoot(t *testing.T) {
	for name, set := range map[string]func(r *jobRig){
		"the drop fails": func(r *jobRig) { r.env.Drop = func(int, int) error { return errors.New("no") } },
		"the ids stay":   func(r *jobRig) { r.env.Drop = func(int, int) error { return nil } },
		"no user":        func(r *jobRig) { delete(r.users, checks.JournalUser) },
		"the user is root": func(r *jobRig) {
			r.users[checks.JournalUser] = userInfo{}
		},
		"the user is serverdock": func(r *jobRig) { r.users[checks.JournalUser] = userInfo{UID: jobSvcUID} },
		"the user is not ours": func(r *jobRig) {
			_ = os.WriteFile(r.p("/etc/passwd"), []byte(journalLine("someone else")), 0o644)
		},
		"no journal group": func(r *jobRig) {
			_ = os.WriteFile(r.p("/etc/group"), []byte("root:x:0:\n"), 0o644)
		},
	} {
		r := newJobRig(t)
		r.env.Drop = func(int, int) error { t.Errorf("%s: dropped", name); return nil }
		set(r)
		c, s := unixPair(t)
		send(t, c, `{"id":"`+jobID+`","job":"ping"}`)
		conn := &watchedConn{UnixConn: s}
		code := runHostRead(r.env, conn)
		b, _ := io.ReadAll(c)
		if code != 1 || len(b) != 0 || conn.reads != 0 {
			t.Errorf("%s: %d %q %d", name, code, b, conn.reads)
		}
	}
}

// A job is not a read and a read is not a job.
func TestHostReadRunsNoJob(t *testing.T) {
	r := newJobRig(t)
	uid, gid := 0, 0
	r.env.Geteuid, r.env.Getegid = func() int { return uid }, func() int { return gid }
	r.env.Drop = func(u, g int) error { uid, gid = u, g; return nil }
	c, s := unixPair(t)
	send(t, c, restartReq)
	runHostRead(r.env, s)
	res, err := hostjob.ReadAnswer(c, nil)
	if err != nil || res.State != hostjob.StateRefused || len(r.prog.calls) != 0 {
		t.Errorf("%+v %v", res, err)
	}
}

func TestHostReadRefusesAfterTheConsoleTurnedItOff(t *testing.T) {
	r := newJobRig(t)
	if err := r.env.Install.writeMarker(checks.HostJobsOffMarker, hostJobsOffText); err != nil {
		t.Fatal(err)
	}
	uid, gid := 0, 0
	r.env.Geteuid, r.env.Getegid = func() int { return uid }, func() int { return gid }
	r.env.Drop = func(u, g int) error { uid, gid = u, g; return nil }
	c, s := unixPair(t)
	send(t, c, `{"id":"`+jobID+`","job":"ping"}`)
	code := runHostRead(r.env, s)
	res, err := hostjob.ReadAnswer(c, nil)
	if code != 1 || err != nil || res.State != hostjob.StateRefused || res.Reason != hostjob.ReasonConsoleOff || len(res.Data) != 0 {
		t.Errorf("%d %+v %v", code, res, err)
	}
}
