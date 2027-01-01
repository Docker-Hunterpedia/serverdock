package hostjob

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"
)

const testID = "0123456789abcdef0123456789abcdef"

// sockets gives the two ends of one unix connection, as systemd hands one to a helper.
func sockets(t *testing.T) (caller, helper *net.UnixConn) {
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

// wrongRequests are the kinds of research 10, and their neighbours. Every one is refused.
func wrongRequests() map[string]string {
	restart := func(values string) string {
		return `{"id":"` + testID + `","job":"unit.restart","values":` + values + `}`
	}
	good := restart(`{"unit":"serverdock.service"}`)
	return map[string]string{
		"nothing":                "",
		"not JSON":               "restart serverdock",
		"an array":               "[" + good + "]",
		"null":                   "null",
		"unknown job":            `{"id":"` + testID + `","job":"unit.kill"}`,
		"a command as a job":     `{"id":"` + testID + `","job":"sh -c reboot"}`,
		"no job":                 `{"id":"` + testID + `"}`,
		"unknown field":          `{"id":"` + testID + `","job":"unit.restart","values":{"unit":"serverdock.service"},"cmd":"id"}`,
		"a field in capitals":    `{"ID":"` + testID + `","job":"unit.restart","values":{"unit":"serverdock.service"}}`,
		"unknown value":          restart(`{"unit":"serverdock.service","force":"yes"}`),
		"no value":               restart(`{}`),
		"another kind of unit":   restart(`{"unit":"reboot.target"}`),
		"an allowance of ours":   restart(`{"unit":"docker.service","allow":"everything"}`),
		"shell text as a name":   restart(`{"unit":"serverdock.service; reboot"}`),
		"a substitution":         restart(`{"unit":"$(reboot).service"}`),
		"options as a name":      restart(`{"unit":"-H evil serverdock.service"}`),
		"a path as a name":       restart(`{"unit":"../x.service"}`),
		"text after a name":      restart(`{"unit":"serverdock.service 10.0.0.1 extra"}`),
		"a line break in a name": restart(`{"unit":"serverdock.service\nreboot.target"}`),
		"a number as a name":     restart(`{"unit":1}`),
		"a huge number":          restart(`{"unit":1e999}`),
		"a list as a name":       restart(`{"unit":["serverdock.service"]}`),
		"two requests in one":    good + good,
		"text after the request": good + " reboot",
		"a line after it":        good + "\n",
		"a short id":             `{"id":"abc","job":"unit.restart","values":{"unit":"serverdock.service"}}`,
		"an id with a path":      `{"id":"../../../../etc/passwd0000000000","job":"unit.restart","values":{"unit":"serverdock.service"}}`,
		"5000 bytes":             strings.Repeat("A", 5000),
		"5000 bytes of a name":   restart(`{"unit":"` + strings.Repeat("a", 5000) + `.service"}`),
		"over the limit":         restart(`{"unit":"` + strings.Repeat("a", MaxRequest) + `"}`),
		"not UTF-8":              "{\"id\":\"" + testID + "\",\"job\":\"unit.restart\xff\"}",
		"a read as a job":        `{"id":"` + testID + `","job":"ping"}`,
	}
}

func decide(b []byte) error {
	r, err := DecodeRequest(b)
	if err != nil {
		return err
	}
	_, _, err = CheckJob(r)
	return err
}

func TestWrongRequestsAreRefused(t *testing.T) {
	for name, s := range wrongRequests() {
		var r *Refusal
		if err := decide([]byte(s)); !errors.As(err, &r) {
			t.Errorf("%s: accepted (%v)", name, err)
		}
	}
	good := `{"id":"` + testID + `","job":"unit.restart","values":{"unit":"serverdock.service"}}`
	if err := decide([]byte(good)); err != nil {
		t.Fatalf("the good request: %v", err)
	}
}

func FuzzRequest(f *testing.F) {
	for _, s := range wrongRequests() {
		f.Add([]byte(s))
	}
	f.Add([]byte(`{"id":"` + testID + `","job":"unit.restart","values":{"unit":"serverdock.service"}}`))
	f.Fuzz(func(t *testing.T, b []byte) {
		r, err := DecodeRequest(b)
		if err != nil {
			return
		}
		if len(b) > MaxRequest || !ValidID(r.ID) {
			t.Fatalf("accepted %q", b)
		}
		if job, v, err := CheckJob(r); err == nil {
			// Whatever was sent, what a job gets is one of the compiled-in words.
			// Whatever was sent, a job's values are of a fixed list or a narrow alphabet.
			narrow := regexp.MustCompile(`^[A-Za-z0-9@_.:,\\/+-]+$`)
			for k, x := range v {
				if !narrow.MatchString(x) || len(x) > 1024 || strings.HasPrefix(x, "-") {
					t.Fatalf("%q gave %s %s=%q", b, job.Name, k, x)
				}
			}
		}
	})
}

// The list is pinned: a job is added only with a security review.
func TestListsArePinned(t *testing.T) {
	if got := Jobs(); !slices.Equal(got, []string{"unit.start", "unit.stop", "unit.restart", "timezone.set", "disk.clean",
		"swap.make", "swap.remove", "autoupdates.set", "updates.set", "sshkeys.add", "sshkeys.remove", "terminal.set",
		"folder.allow", "folder.remove", "repair.serverdock", "repair.packages", "firewall.set", "ssh.set"}) {
		t.Errorf("jobs %v", got)
	}
	if got := Reads(); !slices.Equal(got, []string{"ping", "services", "journal", "settings", "key_uses", "ssh.signins"}) {
		t.Errorf("reads %v", got)
	}
	if got := RootReads(); !slices.Equal(got, []string{"sshkeys.list", "check.run", "firewall.read"}) {
		t.Errorf("reads of root %v", got)
	}
	if got := Quicks(); !slices.Equal(got, []string{"firewall.keep", "firewall.back", "firewall.sync", "ssh.keep", "ssh.back"}) {
		t.Errorf("quick changes %v", got)
	}
	for _, j := range slices.Concat(jobTable, quickTable) {
		if j.Timeout <= 0 {
			t.Errorf("%s has no time limit", j.Name)
		}
	}
}

func reason(err error) string {
	var r *Refusal
	if errors.As(err, &r) {
		return r.Reason
	}
	return ""
}

// A request that is too large is read before the refusal, so the caller gets its answer.
func TestReadRequestTooLargeStillAnswers(t *testing.T) {
	c, s := sockets(t)
	sent := make(chan error, 1)
	go func() {
		_, err := c.Write([]byte(strings.Repeat("x", 300<<10)))
		_ = c.CloseWrite()
		sent <- err
	}()
	_, err := ReadRequest(s)
	if reason(err) != ReasonTooLarge {
		t.Fatalf("%v", err)
	}
	if err := <-sent; err != nil {
		t.Errorf("the caller could not send its request: %v", err)
	}
	NewAnswer(s).Result(Result{State: StateRefused, Reason: reason(err)})
	s.Close()
	res, rerr := ReadAnswer(c, nil)
	if rerr != nil || res.State != StateRefused || res.Reason != ReasonTooLarge {
		t.Errorf("%+v %v", res, rerr)
	}
}

func TestReadRequestSilentAndSlow(t *testing.T) {
	if testing.Short() {
		t.Skip("waits for the time limit")
	}
	for name, send := range map[string]func(c *net.UnixConn){
		"silent": func(*net.UnixConn) {},
		"slow": func(c *net.UnixConn) {
			for range 40 {
				if _, err := c.Write([]byte("{")); err != nil {
					return
				}
				time.Sleep(200 * time.Millisecond)
			}
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			c, s := sockets(t)
			go send(c)
			start := time.Now()
			_, err := ReadRequest(s)
			if reason(err) != ReasonTimeout {
				t.Fatalf("%v", err)
			}
			if d := time.Since(start); d < ReadTimeout-time.Second || d > ReadTimeout+2*time.Second {
				t.Errorf("ended after %v", d)
			}
		})
	}
}

func TestEarlyCloseIsNotAnError(t *testing.T) {
	c, s := sockets(t)
	_, _ = c.Write([]byte(`{"id":`))
	c.Close()
	b, err := ReadRequest(s)
	if err == nil {
		if _, derr := DecodeRequest(b); derr == nil {
			t.Error("half a request was accepted")
		}
	}
	a := NewAnswer(s)
	a.Step(StepChecking)
	a.Step(StepRestarting)
	a.Result(Result{State: StateSucceeded}) // nobody is there; nothing fails
}

// A caller that reads nothing does not hold the job up for longer than one write's limit.
func TestAnswerToACallerThatDoesNotRead(t *testing.T) {
	if testing.Short() {
		t.Skip("waits for the time limit")
	}
	_, s := sockets(t)
	a := NewAnswer(s)
	start := time.Now()
	big := Result{State: StateSucceeded, Output: []string{strings.Repeat("x", 8<<20)}}
	a.Result(big)
	a.Result(big)
	if d := time.Since(start); d > writeTimeout+3*time.Second {
		t.Errorf("held for %v", d)
	}
}

func TestOutputIsCleanedAndCut(t *testing.T) {
	var o Output
	o.Add("\x1b[31mred\x1b[0m \u202eevil\u200b https://u:secret@host/x \x07")
	if len(o.Lines) != 1 || strings.ContainsAny(o.Lines[0], "\x1b\x07\u202e\u200b") || strings.Contains(o.Lines[0], "secret") {
		t.Fatalf("%q", o.Lines)
	}
	o = Output{}
	o.Add(strings.Repeat("é", 10000))
	if len(o.Lines[0]) > MaxLine || !strings.HasSuffix(o.Lines[0], "é") {
		t.Errorf("a line of %d bytes", len(o.Lines[0]))
	}
	for range 1000 {
		o.Add(strings.Repeat("y", MaxLine))
	}
	n := 0
	for _, l := range o.Lines {
		n += len(l)
	}
	if n > MaxOutput {
		t.Errorf("%d bytes in all", n)
	}
}

func TestReadAnswer(t *testing.T) {
	read := func(s string) (Result, []string, error) {
		var got []string
		r, err := ReadAnswer(strings.NewReader(s), func(x string) { got = append(got, x) })
		return r, got, err
	}
	res, st, err := read(`{"step":"checking"}` + "\n" + `{"step":"made up"}` + "\n" + `{"result":{"state":"failed","reason":"command_failed"}}` + "\n")
	if err != nil || res.State != StateFailed || res.Reason != ReasonCommand || !slices.Equal(st, []string{StepChecking}) {
		t.Errorf("%+v %v %v", res, st, err)
	}
	for _, bad := range []string{"", `{"step":"checking"}`, `{"result":{"state":"running"}}`, `{"result":{"state":"done"}}`, `{"result":{"state":"succ`, `garbage`} {
		if _, _, err := read(bad); err == nil {
			t.Errorf("%q: a result", bad)
		}
	}
}

func TestCallNotReachedAndCancel(t *testing.T) {
	if _, err := Call(context.Background(), "/nonexistent/s", Request{ID: testID, Job: JobUnitRestart}, nil); !errors.Is(err, ErrNotReached) {
		t.Errorf("%v", err)
	}
	dir, _ := os.MkdirTemp("", "hj")
	defer os.RemoveAll(dir)
	l, err := net.Listen("unix", filepath.Join(dir, "s"))
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	got := make(chan Request, 1)
	go func() {
		c, err := l.Accept()
		if err != nil {
			return
		}
		defer c.Close()
		b, _ := io.ReadAll(c)
		var r Request
		_ = json.Unmarshal(b, &r)
		got <- r
		time.Sleep(time.Second)
	}()
	ctx, cancel := context.WithCancel(context.Background())
	go func() { <-got; cancel() }()
	start := time.Now()
	if _, err := Call(ctx, l.Addr().String(), Request{ID: testID, Job: JobUnitRestart, Values: Values(map[string]string{"unit": UnitServerDock})}, nil); err == nil {
		t.Error("a result from nobody")
	}
	if time.Since(start) > 900*time.Millisecond {
		t.Error("a cancelled call did not end")
	}
}
