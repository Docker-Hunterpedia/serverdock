package hostroot

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/hostbase"
	"github.com/Docker-Hunterpedia/serverdock/internal/hostjob"
)

const bootA = "11111111-1111-1111-1111-111111111111"

// served is a connected server with a level, and a helper on it.
type served struct {
	t    *testing.T
	h    *Helper
	put  func(string, string, os.FileMode)
	peer int
	drop [][2]int
	runs int
	fail error
	// steps are the step lines of the last answer.
	steps []string
}

func newServed(t *testing.T, level Level) *served {
	g, put := machine(t)
	s := &served{t: t, put: put, peer: os.Geteuid()}
	me, mine := os.Geteuid(), os.Getegid()
	// Under test the agent and the journal user are this user: root itself cannot be.
	if me == 0 {
		me, mine = 997, 996
		s.peer = me
	}
	put(passwdFile, "root:x:0:0::/root:/bin/sh\n"+
		"serverdock-agent:x:"+strconv.Itoa(me)+":"+strconv.Itoa(mine)+"::/var/lib/serverdock-agent:/usr/sbin/nologin\n"+
		"serverdock-journal:x:995:990:ServerDock journal reader:/nonexistent:/usr/sbin/nologin\n", 0o644)
	put(groupFile, "systemd-journal:x:990:\n", 0o644)
	put("/proc/sys/kernel/random/boot_id", bootA+"\n", 0o644)
	if level == "" {
		if err := os.Remove(g.p(LevelFile)); err != nil {
			t.Fatal(err)
		}
	} else {
		put(LevelFile, string(level)+" "+fpA+"\n", 0o644)
	}
	if err := os.MkdirAll(g.p("/run"), 0o755); err != nil {
		t.Fatal(err)
	}
	s.h = &Helper{Gate: g, Version: "0.7.0", Euid: g.RootUID, Log: io.Discard,
		Peer: func(net.Conn) (int, error) { return s.peer, nil },
		Drop: func(uid, gid int) error { s.drop = append(s.drop, [2]int{uid, gid}); return nil },
		Update: func(context.Context, uint32, uint32) error {
			s.runs++
			return s.fail
		}}
	// The record's group is the agent's; here it is the test's own, so that it can be read
	// back without root. The container test sees the agent's.
	group := os.Getegid()
	s.h.gid = &group
	return s
}

// ask sends one request to a helper of the job or the read socket.
func (s *served) ask(read bool, req hostjob.Request) (hostjob.Result, error) {
	s.t.Helper()
	path := s.t.TempDir() + "/s"
	l, err := net.Listen("unix", path)
	if err != nil {
		s.t.Fatal(err)
	}
	defer l.Close()
	done := make(chan struct{})
	go func() {
		defer close(done)
		c, err := l.Accept()
		if err != nil {
			return
		}
		if read {
			s.h.ServeRead(c)
		} else {
			s.h.ServeJob(context.Background(), c)
		}
	}()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	s.steps = nil
	res, err := hostjob.Call(ctx, path, req, func(step string) { s.steps = append(s.steps, step) })
	<-done
	return res, err
}

const reqID = "0123456789abcdef0123456789abcdef"

func request(job string, values map[string]string) hostjob.Request {
	return hostjob.Request{ID: reqID, Job: job, Values: hostjob.Values(values)}
}

func (s *served) record() *hostjob.Record {
	r, err := hostjob.ReadRecord(hostbase.OSFS{}, s.h.Gate.p(hostbase.HostJobsDir), uint32(s.h.Gate.RootUID), uint32(os.Getegid()))
	if err != nil {
		return nil
	}
	return r
}

// Refused before anything runs or is written.
func TestHelperRefuses(t *testing.T) {
	update := request(hostjob.JobHelperUpdate, nil)
	for name, c := range map[string]struct {
		level  Level
		spoil  func(s *served)
		req    hostjob.Request
		reason string
	}{
		"an unknown job":             {LevelCare, nil, request("shell", nil), hostjob.ReasonUnknownJob},
		"a job of the panel's own":   {LevelCare, nil, request(hostjob.JobKeyAdd, nil), hostjob.ReasonUnknownJob},
		"a root read of the panel's": {LevelCare, nil, request(hostjob.RootReadCheck, nil), hostjob.ReasonUnknownJob},
		"no level":                   {"", nil, update, hostjob.ReasonLevel},
		"another panel":              {LevelCare, func(s *served) { s.put(LevelFile, "care "+fpB+"\n", 0o644) }, update, hostjob.ReasonLevel},
		"above the level":            {LevelUpdates, nil, request(hostjob.JobTimeZone, map[string]string{"zone": "UTC"}), hostjob.ReasonLevel},
		"off":                        {LevelCare, func(s *served) { s.put(OffMarker, "x", 0o644) }, update, hostjob.ReasonConsoleOff},
		"a panel of its own":         {LevelCare, func(s *served) { s.put(PanelUnit, "x", 0o644) }, update, hostjob.ReasonOwnPanel},
		"a job not moved yet":        {LevelCare, nil, request(hostjob.JobTimeZone, map[string]string{"zone": "UTC"}), hostjob.ReasonUnsupported},
		"a value on a job of none":   {LevelCare, nil, request(hostjob.JobHelperUpdate, map[string]string{"url": "x"}), hostjob.ReasonBadValue},
	} {
		s := newServed(t, c.level)
		if c.spoil != nil {
			c.spoil(s)
		}
		res, err := s.ask(false, c.req)
		if err != nil || res.State != hostjob.StateRefused || res.Reason != c.reason {
			t.Errorf("%s: %+v %v", name, res, err)
		}
		if s.runs != 0 || s.record() != nil {
			t.Errorf("%s: something ran or was recorded", name)
		}
	}
}

// Nobody but the agent's user gets a byte, and root's helper needs root.
func TestHelperAnswersTheAgentOnly(t *testing.T) {
	for name, spoil := range map[string]func(s *served){
		"another user": func(s *served) { s.peer++ },
		"root":         func(s *served) { s.peer = 0 },
		"no agent":     func(s *served) { s.put(passwdFile, "root:x:0:0::/root:/bin/sh\n", 0o644) },
		"not as root":  func(s *served) { s.h.Euid++ },
	} {
		for _, read := range []bool{false, true} {
			s := newServed(t, LevelCare)
			spoil(s)
			if res, err := s.ask(read, request(hostjob.ReadPing, nil)); err == nil {
				t.Errorf("%s: %+v", name, res)
			}
		}
	}
}

func TestPing(t *testing.T) {
	for _, read := range []bool{false, true} {
		s := newServed(t, LevelUpdates)
		res, err := s.ask(read, request(hostjob.ReadPing, nil))
		if err != nil || res.State != hostjob.StateSucceeded {
			t.Fatalf("read %v: %+v %v", read, res, err)
		}
		p, err := hostjob.DecodePing(res.Data)
		if err != nil || p.Version != "0.7.0" || p.Level != "updates" || p.BootID != bootA ||
			!slices.Equal(p.Names, []string{hostjob.JobHelperUpdate, hostjob.ReadPing, hostjob.ReadServices}) {
			t.Errorf("%+v %v", p, err)
		}
		// The read helper has given up root for the journal user before it read a byte.
		if read && !slices.Equal(s.drop, [][2]int{{995, 990}}) || !read && len(s.drop) != 0 {
			t.Errorf("read %v: dropped to %v", read, s.drop)
		}
	}
}

// Without the user ServerDock made there is no answer from the read helper.
func TestReadNeedsTheJournalUser(t *testing.T) {
	for _, line := range []string{"", "serverdock-journal:x:0:990:ServerDock journal reader:/nonexistent:/usr/sbin/nologin\n",
		"serverdock-journal:x:995:27:ServerDock journal reader:/nonexistent:/usr/sbin/nologin\n"} {
		s := newServed(t, LevelCare)
		b, _ := os.ReadFile(s.h.Gate.p(passwdFile))
		keep := string(b)[:strings.Index(string(b), "serverdock-journal")]
		s.put(passwdFile, keep+line, 0o644)
		if res, err := s.ask(true, request(hostjob.ReadPing, nil)); err == nil || len(s.drop) != 0 {
			t.Errorf("%q: %+v", line, res)
		}
	}
}

// helper.update: recorded before it runs, its result kept, and the same id never runs twice.
func TestHelperUpdateIsRecorded(t *testing.T) {
	s := newServed(t, LevelUpdates)
	res, err := s.ask(false, request(hostjob.JobHelperUpdate, nil))
	if err != nil || res.State != hostjob.StateSucceeded || s.runs != 1 {
		t.Fatalf("%+v %v %d", res, err, s.runs)
	}
	r := s.record()
	if r == nil || len(r.Jobs) != 1 || r.Jobs[0].State != hostjob.StateSucceeded || r.Jobs[0].BootID != bootA ||
		r.Jobs[0].Hash != hostjob.RequestHash(hostjob.JobHelperUpdate, map[string]string{}) {
		t.Fatalf("%+v", r)
	}
	res, err = s.ask(false, request(hostjob.JobHelperUpdate, nil))
	if err != nil || res.State != hostjob.StateSucceeded || s.runs != 1 {
		t.Errorf("a repeat: %+v %v %d", res, err, s.runs)
	}
}

func TestHelperUpdateFails(t *testing.T) {
	s := newServed(t, LevelUpdates)
	s.fail = errors.New("fetching https://user:secret@releases.example.test/x failed")
	res, err := s.ask(false, request(hostjob.JobHelperUpdate, nil))
	if err != nil || res.State != hostjob.StateFailed || res.Reason != hostjob.ReasonCommand || len(res.Output) != 1 || strings.Contains(res.Output[0], "secret") {
		t.Fatalf("%+v %v", res, err)
	}
	got, err := hostjob.ReadResult(hostbase.OSFS{}, s.h.Gate.p(hostbase.HostJobsDir), reqID, uint32(s.h.Gate.RootUID), uint32(os.Getegid()))
	if err != nil || len(got.Output) != 1 {
		t.Errorf("%+v %v", got, err)
	}
	s = newServed(t, LevelUpdates)
	s.fail = refusal(hostjob.ReasonTooSoon)
	if res, _ := s.ask(false, request(hostjob.JobHelperUpdate, nil)); res.Reason != hostjob.ReasonTooSoon {
		t.Errorf("%+v", res)
	}
	s = newServed(t, LevelUpdates)
	s.fail = fmt.Errorf("%w (/usr/bin/curl: gone)", ErrNoCurl)
	if res, _ := s.ask(false, request(hostjob.JobHelperUpdate, nil)); res.Reason != hostjob.ReasonNoCurl {
		t.Errorf("%+v", res)
	}
}

// A helper that was killed left "running" behind: a repeat does not start it again and does
// not say running; it sends the caller to the record.
func TestRepeatOfAKilledHelper(t *testing.T) {
	s := newServed(t, LevelUpdates)
	w := hostjob.Writer{Dir: s.h.Gate.p(hostbase.HostJobsDir), UID: s.h.Gate.RootUID, GID: os.Getegid()}
	if err := w.Begin(hostjob.Entry{ID: reqID, Job: hostjob.JobHelperUpdate, BootID: bootA,
		Hash: hostjob.RequestHash(hostjob.JobHelperUpdate, map[string]string{}), StartedAt: time.Now()}); err != nil {
		t.Fatal(err)
	}
	res, err := s.ask(false, request(hostjob.JobHelperUpdate, nil))
	if err == nil || res.State != "" || !slices.Equal(s.steps, []string{hostjob.StepChecking}) || s.runs != 0 {
		t.Errorf("%+v %v %v %d", res, err, s.steps, s.runs)
	}
}

// One job at a time; ping is answered while one runs, or every update would be put back.
func TestPingWhileAJobRuns(t *testing.T) {
	s := newServed(t, LevelUpdates)
	inside, release := make(chan struct{}), make(chan struct{})
	s.h.Update = func(context.Context, uint32, uint32) error { close(inside); <-release; return nil }
	other := *s.h
	first := make(chan struct{})
	go func() {
		defer close(first)
		_, _ = s.ask(false, request(hostjob.JobHelperUpdate, nil))
	}()
	<-inside
	s2 := *s
	s2.h = &other
	if res, err := s2.ask(false, request(hostjob.ReadPing, nil)); err != nil || res.State != hostjob.StateSucceeded {
		t.Errorf("ping: %+v %v", res, err)
	}
	second := request(hostjob.JobHelperUpdate, nil)
	second.ID = strings.Repeat("b", 32)
	if res, err := s2.ask(false, second); err != nil || res.Reason != hostjob.ReasonBusy {
		t.Errorf("a second job: %+v %v", res, err)
	}
	close(release)
	<-first
}

func TestDecodePingBelievesNothing(t *testing.T) {
	b, _ := json.Marshal(hostjob.PingData{Version: "1\u202e", Level: "root", Names: []string{"keys.add", "ping", "x"}, BootID: "x"})
	p, err := hostjob.DecodePing(b)
	if err != nil || p.Version != "" || p.Level != "" || p.BootID != "" || !slices.Equal(p.Names, []string{"ping"}) {
		t.Errorf("%+v %v", p, err)
	}
}
