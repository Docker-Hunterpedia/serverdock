package e2e

import (
	"encoding/json"
	"os"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/e2e/relset"
)

// The server buttons (plan 0049 step 1) on a real systemd: the two sockets, the helpers
// and the user they give up root to, the commands at the console and the way without SSH.
// The caller of the sockets is this test program, run again as the account in question.

const (
	jobClientPath = "/tmp/sd-e2e-client"
	readSocket    = "/run/serverdock-host-read.sock"
	jobSocket     = "/run/serverdock-host-job.sock"
	unitDir       = "/etc/systemd/system/"
	jobSockets    = "serverdock-host-read.socket serverdock-host-job.socket"
	jobRecordDir  = "/var/lib/serverdock-host/jobs"
	jobsOffMarker = etcDir + "/host-jobs.off"
	shellOff      = etcDir + "/host-shell.off"
	requestsDir   = dataDir + "/host-requests"
	checkService  = "serverdock-host-update-check.service"
	journalUser   = "serverdock-journal"
)

var jobUnits = []string{"serverdock-host-read.socket", "serverdock-host-job.socket", "serverdock-host-read@.service", "serverdock-host-job@.service"}

// helperAnswer is the last line a helper sent; the zero value says there was none.
type helperAnswer struct {
	Detail string          `json:"detail"`
	State  string          `json:"state"`
	Reason string          `json:"reason"`
	Output []string        `json:"output"`
	Data   json.RawMessage `json:"data"`
}

// jobID is the request id of the scenario's n-th request.
func jobID(n int) string { return strings.Repeat("0", 24) + strconv.FormatInt(int64(10000000+n), 10) }

// useSocketClient copies this test program to where the other accounts can run it.
func (h *host) useSocketClient() {
	h.t.Helper()
	exe, err := os.Executable()
	if err != nil {
		h.t.Fatal(err)
	}
	h.must(h.rootSh("install -m 0755 "+shq(exe)+" "+jobClientPath), "copying the socket client")
}

// send runs the client as user ("" is root) and returns what came back. silent keeps the
// answer (journal lines) out of the transcript.
func (h *host) send(user, socket, request string, silent bool, env ...string) (helperAnswer, string) {
	h.t.Helper()
	var args []string
	if user != "" {
		args = []string{"runuser", "-u", user, "--"}
	}
	args = append(args, "env", "SERVERDOCK_E2E_HELPER=sockclient", "SERVERDOCK_E2E_SOCKET="+socket, "SERVERDOCK_E2E_REQUEST="+request)
	args = append(append(args, env...), jobClientPath)
	r := h.sudoO(opts{Timeout: 5 * time.Minute, Silent: silent}, args...)
	var last helperAnswer
	for _, l := range strings.Split(r.Out, "\n") {
		var line struct {
			Result *helperAnswer `json:"result"`
		}
		if json.Unmarshal([]byte(l), &line) == nil && line.Result != nil {
			last = *line.Result
		}
	}
	return last, r.All()
}

func TestE2EHostJobs(t *testing.T) {
	h := newHost(t)
	h.fresh(relset.New)
	h.useSocketClient()
	send := func(user, socket, request string, env ...string) (helperAnswer, string) {
		h.t.Helper()
		return h.send(user, socket, request, false, env...)
	}
	id := jobID
	restart := func(n int, unit string) string {
		return `{"id":"` + id(n) + `","job":"unit.restart","values":{"unit":"` + unit + `","allow":"important"}}`
	}
	ping := func(n int) string { return `{"id":"` + id(n) + `","job":"ping"}` }
	mainPID := func() string { return h.systemctlShow("MainPID")["MainPID"] }
	noHelper := func() {
		h.t.Helper()
		h.waitFor("no helper process", time.Minute, time.Second, func() bool {
			return h.rootSh(`for f in /proc/[0-9]*/cmdline; do tr '\0' ' ' <"$f" 2>/dev/null; echo; done | grep -E ' host-(read|job) $'`).Code != 0
		})
	}
	socketsActive := func() bool {
		r := h.rootSh("systemctl is-active " + jobSockets)
		return strings.TrimSpace(r.Out) == "active\nactive"
	}
	recorded := func(n int) string {
		var rec struct {
			Jobs []struct{ ID, State string } `json:"jobs"`
		}
		_ = json.Unmarshal([]byte(h.readRoot(jobRecordDir+"/last.json")), &rec)
		for _, j := range rec.Jobs {
			if j.ID == id(n) {
				return j.State
			}
		}
		return ""
	}
	nothingSetUp := func(what string) {
		h.t.Helper()
		for _, u := range jobUnits {
			if h.exists(unitDir + u) {
				h.t.Errorf("%s: %s is there", what, u)
			}
		}
		if h.exists(readSocket) || h.exists(jobSocket) || socketsActive() {
			h.t.Errorf("%s: a socket is left", what)
		}
	}
	// ask writes the request files as the panel does and waits for root's check to be over.
	ask := func(names ...string) {
		h.t.Helper()
		for _, n := range names {
			h.must(h.sudo("runuser", "-u", "serverdock", "--", "sh", "-c", ": > "+requestsDir+"/"+n), "writing the request "+n)
		}
		h.sudoO(opts{Timeout: 15 * time.Minute}, "systemctl", "start", checkService)
		h.waitFor("root's check to end", 15*time.Minute, 2*time.Second, func() bool {
			s := strings.TrimSpace(h.rootSh("systemctl is-active " + checkService).Out)
			return !h.exists(requestsDir+"/check") && s != "active" && s != "activating"
		})
	}

	h.sub("set-up-by-the-install", func() {
		if !socketsActive() {
			h.t.Fatal(h.rootSh("systemctl status --no-pager " + jobSockets).All())
		}
		if got := strings.TrimSpace(h.rootSh("id -Gn " + journalUser).Out); got != "systemd-journal" {
			h.t.Errorf("groups: %q", got)
		}
		noHelper()
	})
	h.sub("read-helper", func() {
		want := strings.TrimSpace(h.rootSh("id -u " + journalUser).Out)
		a, out := send("serverdock", readSocket, ping(1))
		var who struct {
			UID int `json:"uid"`
		}
		_ = json.Unmarshal(a.Data, &who)
		if a.State != "succeeded" || strconv.Itoa(who.UID) != want || who.UID == 0 {
			h.t.Errorf("ping: %+v, want the uid %s\n%s", a, want, out)
		}
		for _, user := range []string{"nobody", ""} {
			if a, out := send(user, readSocket, ping(2)); a.State != "" || strings.Contains(out, "{") {
				h.t.Errorf("user %q got an answer: %s", user, out)
			}
		}
		noHelper()
	})
	h.sub("restart-serverdock", func() {
		before := mainPID()
		a, out := send("serverdock", jobSocket, restart(3, "serverdock.service"))
		if a.State != "succeeded" {
			h.t.Fatalf("%+v\n%s", a, out)
		}
		if after := mainPID(); after == before || after == "0" {
			h.t.Errorf("MainPID %s, was %s", after, before)
		}
		if got := recorded(3); got != "succeeded" {
			h.t.Errorf("recorded %q", got)
		}
		// The caller goes away after the first line, as the panel does when it is restarted.
		before = mainPID()
		send("serverdock", jobSocket, restart(4, "serverdock.service"), "SERVERDOCK_E2E_HANGUP=1")
		h.waitFor("the job to finish without its caller", 3*time.Minute, time.Second, func() bool { return recorded(4) == "succeeded" })
		if mainPID() == before {
			h.t.Error("no restart")
		}
		noHelper()
	})
	h.sub("seven-restarts-in-a-row", func() {
		for n := range 7 {
			if a, out := send("serverdock", jobSocket, restart(10+n, "serverdock.service")); a.State != "succeeded" {
				h.t.Errorf("restart %d: %+v\n%s", n+1, a, out)
			}
			noHelper()
		}
		if h.active() != "active" {
			h.t.Fatal("ServerDock is not running: ", h.active())
		}
		h.waitReady(2 * time.Minute)
	})
	h.sub("wrong-requests", func() {
		before := mainPID()
		for _, c := range []struct {
			request, reason string
			env             []string
		}{
			{restart(20, "reboot.target"), "bad_value", nil},
			{`{"id":`, "bad_request", nil},
			{restart(21, "serverdock.service"), "too_large", []string{"SERVERDOCK_E2E_PAD=20000"}},
		} {
			if a, out := send("serverdock", jobSocket, c.request, c.env...); a.State != "refused" || a.Reason != c.reason {
				h.t.Errorf("want %s: %+v\n%s", c.reason, a, out)
			}
			noHelper()
		}
		if mainPID() != before {
			h.t.Error("ServerDock was restarted by a refused request")
		}
	})
	h.sub("a-changed-socket-unit-is-written-again-inside-a-job", func() {
		unit := unitDir + "serverdock-host-job.socket"
		before := h.readRoot(unit)
		h.must(h.rootSh("sed -i 's/jobs on the server/jobs on the servex/' "+unit+" && systemctl daemon-reload"), "changing the unit")
		if h.readRoot(unit) == before {
			h.t.Fatal("nothing was changed")
		}
		// The socket is restarted from inside one of its own connections.
		a, out := send("serverdock", jobSocket, restart(30, "serverdock.service"))
		if a.State != "succeeded" || recorded(30) != "succeeded" {
			h.t.Errorf("the running job: %+v (recorded %q)\n%s", a, recorded(30), out)
		}
		if h.readRoot(unit) != before {
			h.t.Error("the unit was not written again")
		}
		if !socketsActive() {
			h.t.Fatal(h.rootSh("systemctl status --no-pager " + jobSockets).All())
		}
		noHelper()
		if a, out := send("serverdock", jobSocket, restart(31, "serverdock.service")); a.State != "succeeded" {
			h.t.Errorf("the next connection: %+v\n%s", a, out)
		}
		if a, out := send("serverdock", readSocket, ping(32)); a.State != "succeeded" {
			h.t.Errorf("the read socket: %+v\n%s", a, out)
		}
	})
	h.sub("turned-off-at-the-console", func() {
		h.expectCode(h.sd("host-jobs", "disable"), 0, "disable")
		nothingSetUp("after disable")
		if !h.exists(jobsOffMarker) {
			h.t.Error("no marker")
		}
		ask("enable-jobs", "check")
		nothingSetUp("after the panel asked")
		if h.exists(requestsDir + "/enable-jobs") {
			h.t.Error("the request was left")
		}
		h.expectCode(h.sd("host-jobs", "enable"), 0, "enable")
		if !socketsActive() || h.exists(jobsOffMarker) {
			h.t.Error("not on again")
		}
		if a, out := send("serverdock", readSocket, ping(40)); a.State != "succeeded" {
			h.t.Errorf("ping: %+v\n%s", a, out)
		}
	})
	h.sub("set-up-without-ssh", func() {
		// A server of the version before has no units and no user.
		previous := "systemctl disable --now " + jobSockets + " && cd " + unitDir + " && rm -f " + strings.Join(jobUnits, " ") +
			" && systemctl daemon-reload && userdel " + journalUser
		noHelper()
		h.must(h.rootSh(previous), "making it a server of the previous version")
		ask("check")
		nothingSetUp("after a plain check")
		ask("enable-jobs", "check")
		if !socketsActive() {
			h.t.Fatal(h.rootSh("journalctl -u " + checkService + " --no-pager -n 60").All())
		}
		if a, out := send("serverdock", readSocket, ping(50)); a.State != "succeeded" {
			h.t.Errorf("ping: %+v\n%s", a, out)
		}
	})
	h.sub("uninstall", func() {
		h.expectCode(h.sd("host-shell", "disable"), 0, "host-shell disable")
		if !h.exists(shellOff) {
			h.t.Error("no marker of the shell")
		}
		noHelper()
		r := h.sd("uninstall", "--yes")
		h.expectCode(r, 0, "uninstall")
		h.expectText(r, "uninstall", jobRecordDir)
		nothingSetUp("after uninstall")
		for _, p := range []string{jobsOffMarker, shellOff} {
			if h.exists(p) {
				h.t.Errorf("%s is left", p)
			}
		}
		if h.rootSh("id "+journalUser).Code == 0 {
			h.t.Error("the user is left")
		}
		if !h.exists(jobRecordDir) {
			h.t.Error("the record directory is gone")
		}
	})
}
