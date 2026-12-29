package agentops

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/agent"
	"github.com/Docker-Hunterpedia/serverdock/internal/hostjob"
)

const hostID = "0123456789abcdef0123456789abcdef"

// hostSocket is a helper that counts what reaches it and answers as told.
func hostSocket(t *testing.T, answer func(req hostjob.Request, a *hostjob.Answer, c net.Conn)) (string, *int) {
	t.Helper()
	path := t.TempDir() + "/s"
	l, err := net.Listen("unix", path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { l.Close() })
	n := new(int)
	go func() {
		for {
			c, err := l.Accept()
			if err != nil {
				return
			}
			b, err := hostjob.ReadRequest(c)
			if req, derr := hostjob.DecodeRequest(b); err == nil && derr == nil {
				*n++
				answer(req, hostjob.NewAnswer(c), c)
			}
			c.Close()
		}
	}()
	return path, n
}

func hostCall(t *testing.T, f agent.Handler, args any) (json.RawMessage, error) {
	t.Helper()
	b, err := json.Marshal(args)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	res, err := f(ctx, b, nil)
	if err != nil {
		return nil, err
	}
	out, err := json.Marshal(res)
	if err != nil {
		t.Fatal(err)
	}
	return out, nil
}

// Only the names a connected server has are passed on: nothing of the panel's own server
// reaches the socket.
func TestHostOpsPassOnOnlyTheList(t *testing.T) {
	socket, asked := hostSocket(t, func(_ hostjob.Request, a *hostjob.Answer, _ net.Conn) {
		a.Result(hostjob.Result{State: hostjob.StateSucceeded})
	})
	h := &handlers{Deps: Deps{Remote: true, Host: HostPaths{JobSocket: socket, ReadSocket: socket}}}
	for _, c := range []HostJobArgs{
		{ID: hostID, Job: hostjob.JobKeyAdd}, {ID: hostID, Job: hostjob.JobTerminalSet}, {ID: hostID, Job: hostjob.JobRepair},
		{ID: hostID, Job: hostjob.RootReadKeys}, {ID: hostID, Job: hostjob.ReadServices}, {ID: hostID, Job: "sh"},
		{ID: "x", Job: hostjob.JobHelperUpdate}, {ID: hostID, Job: hostjob.JobUnitStop, Values: map[string]string{"unit": "../x"}},
		{ID: hostID, Job: hostjob.JobHelperUpdate, Values: map[string]string{"url": "http://x"}},
	} {
		if _, err := hostCall(t, h.hostJob, c); err == nil {
			t.Errorf("job %+v passed", c)
		}
	}
	for _, c := range []HostReadArgs{{Read: hostjob.ReadKeyUses}, {Read: hostjob.RootReadCheck}, {Read: hostjob.JobUnitStop}, {Read: "x"}} {
		if _, err := hostCall(t, h.hostRead, c); err == nil {
			t.Errorf("read %+v passed", c)
		}
	}
	if _, err := hostCall(t, h.hostRecord, HostRecordArgs{ID: "../../etc"}); err == nil {
		t.Error("a path as an id")
	}
	if *asked != 0 {
		t.Errorf("%d requests reached the socket", *asked)
	}
}

// host_job returns at the first step, which root sends after its record is written.
func TestHostJobReturnsAtTheFirstStep(t *testing.T) {
	release := make(chan struct{})
	defer close(release)
	socket, _ := hostSocket(t, func(_ hostjob.Request, a *hostjob.Answer, _ net.Conn) {
		a.Step(hostjob.StepChecking)
		<-release
	})
	h := &handlers{Deps: Deps{Remote: true, Host: HostPaths{JobSocket: socket}}}
	raw, err := hostCall(t, h.hostJob, HostJobArgs{ID: hostID, Job: hostjob.JobHelperUpdate})
	if err != nil || string(raw) != `{"accepted":true}` {
		t.Errorf("%s %v", raw, err)
	}
	// A refusal comes as it is, and a socket that is not there says so.
	refused, _ := hostSocket(t, func(_ hostjob.Request, a *hostjob.Answer, _ net.Conn) {
		a.Result(hostjob.Result{State: hostjob.StateRefused, Reason: hostjob.ReasonLevel})
	})
	for socket, want := range map[string]string{refused: `{"state":"refused","reason":"level"}`, refused + "x": `{"state":"unreached"}`} {
		h.Host.JobSocket = socket
		if raw, err := hostCall(t, h.hostJob, HostJobArgs{ID: hostID, Job: hostjob.JobHelperUpdate}); err != nil || string(raw) != want {
			t.Errorf("%s %v", raw, err)
		}
	}
}

// An answer that does not fit is refused, not passed on and not held in memory without end.
func TestHostReadIsBounded(t *testing.T) {
	big := `"` + strings.Repeat("a", maxHostData) + `"`
	socket, _ := hostSocket(t, func(req hostjob.Request, a *hostjob.Answer, _ net.Conn) {
		data := json.RawMessage(`{"services":[]}`)
		if req.Job == hostjob.ReadJournal {
			data = json.RawMessage(big)
		}
		a.Result(hostjob.Result{State: hostjob.StateSucceeded, Data: data})
	})
	h := &handlers{Deps: Deps{Remote: true, Host: HostPaths{ReadSocket: socket}}}
	raw, err := hostCall(t, h.hostRead, HostReadArgs{Read: hostjob.ReadServices})
	if err != nil || string(raw) != `{"state":"succeeded","data":{"services":[]}}` {
		t.Errorf("%s %v", raw, err)
	}
	raw, err = hostCall(t, h.hostRead, HostReadArgs{Read: hostjob.ReadJournal,
		Values: map[string]string{"source": "docker", "range": "1h", "level": "all"}})
	if err != nil || string(raw) != `{"state":"failed","reason":"too_large"}` {
		t.Errorf("%.100s %v", raw, err)
	}
}

func TestHostRecord(t *testing.T) {
	dir := t.TempDir() + "/serverdock-host/jobs"
	w := hostjob.Writer{Dir: dir, UID: os.Geteuid(), GID: os.Getegid()}
	boot := t.TempDir() + "/boot_id"
	if err := os.WriteFile(boot, []byte("11111111-1111-1111-1111-111111111111\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	alive := false
	h := &handlers{Deps: Deps{Remote: true, Host: HostPaths{Dir: dir, BootID: boot, UID: uint32(os.Geteuid()), GID: uint32(os.Getegid()),
		Alive: func() bool { return alive }}}}
	read := func() hostjob.RecordAnswer {
		t.Helper()
		raw, err := hostCall(t, h.hostRecord, HostRecordArgs{ID: hostID})
		if err != nil {
			t.Fatal(err)
		}
		a, err := hostjob.DecodeRecordAnswer(raw, hostID, hostjob.JobHelperUpdate)
		if err != nil {
			t.Fatalf("%s: %v", raw, err)
		}
		return a
	}
	if a := read(); a.Entry != nil || a.State(hostID) != hostjob.StateUnknown {
		t.Errorf("without a record: %+v", a)
	}
	e := hostjob.Entry{ID: hostID, Job: hostjob.JobHelperUpdate, BootID: "11111111-1111-1111-1111-111111111111", Hash: "secret-of-root", StartedAt: time.Now()}
	if err := w.Begin(e); err != nil {
		t.Fatal(err)
	}
	// A helper that was killed is unknown, not running for ever.
	if a := read(); a.State(hostID) != hostjob.StateUnknown || a.Entry.Hash != "" {
		t.Errorf("%+v", a)
	}
	alive = true
	if a := read(); a.State(hostID) != hostjob.StateRunning {
		t.Errorf("%+v", a)
	}
	if err := errors.Join(w.WriteResult(hostID, json.RawMessage(`{"n":1}`), []string{"done"}), w.End(hostID, hostjob.StateSucceeded, "", time.Now())); err != nil {
		t.Fatal(err)
	}
	if a := read(); a.State(hostID) != hostjob.StateSucceeded || string(a.Data) != `{"n":1}` || len(a.Output) != 1 {
		t.Errorf("%+v", a)
	}
}

func TestOnlyAnEnrolledAgentServesTheHelper(t *testing.T) {
	x := remoteRig(t)
	ops, err := Handlers(x.deps)
	if err != nil {
		t.Fatal(err)
	}
	for _, op := range []string{agent.OpHostJob, agent.OpHostRead, agent.OpHostRecord} {
		if ops[op] == nil {
			t.Errorf("%s is not served", op)
		}
	}
	// The panel's own agent is not an enrolled one.
	x.deps.Remote = false
	if ops, err = Handlers(x.deps); err != nil {
		t.Fatal(err)
	}
	for _, op := range []string{agent.OpHostJob, agent.OpHostRead, agent.OpHostRecord} {
		if ops[op] != nil {
			t.Errorf("the panel's own agent serves %s", op)
		}
	}
}
