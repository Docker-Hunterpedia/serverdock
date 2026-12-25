package deploy

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/actions"
	"github.com/Docker-Hunterpedia/serverdock/internal/agent"
	"github.com/Docker-Hunterpedia/serverdock/internal/agent/proxy"
	"github.com/Docker-Hunterpedia/serverdock/internal/agentops"
	"github.com/Docker-Hunterpedia/serverdock/internal/audit"
	"github.com/Docker-Hunterpedia/serverdock/internal/edgepolicy"
	"github.com/Docker-Hunterpedia/serverdock/internal/guardops"
	"github.com/Docker-Hunterpedia/serverdock/internal/redact"
	"github.com/Docker-Hunterpedia/serverdock/internal/reqlog"
	"github.com/Docker-Hunterpedia/serverdock/internal/store"
)

// guardCalls is an agent behind the real guard handlers.
type guardCalls struct {
	ops  map[string]agent.Handler
	sent []string
	old  bool // an agent without the guard
	dead bool // no answer
}

func (c *guardCalls) Call(ctx context.Context, op string, args any, _ func(agent.Line)) (json.RawMessage, error) {
	b, err := json.Marshal(args)
	if err != nil {
		return nil, err
	}
	c.sent = append(c.sent, op+" "+string(b))
	switch {
	case c.dead:
		return nil, errors.New("gone")
	case c.old:
		return nil, &agent.OpError{Code: agent.CodeInvalid, Msg: `unknown op "` + op + `"`}
	}
	res, err := c.ops[op](ctx, b, nil)
	if err != nil {
		return nil, err
	}
	return json.Marshal(res)
}

type outputSrc string

func (o outputSrc) Logs(context.Context, string, int) (io.ReadCloser, error) {
	return io.NopCloser(strings.NewReader(string(o))), nil
}
func (o outputSrc) LogsOnce(ctx context.Context, c string, n int) (io.ReadCloser, error) {
	return o.Logs(ctx, c, n)
}

const logSecret = "s3cretValue"

type reqRig struct {
	t      *testing.T
	st     *store.Store
	reg    *actions.Registry
	g      *GuardDeps
	agent  *guardCalls
	logs   *reqlog.Store
	svc    int64
	live   *LiveLogs
	output outputSrc
}

func newReqRig(t *testing.T) *reqRig {
	t.Helper()
	st := openStore(t)
	svc := addService(t, st, "web")
	mustExec(t, st, `INSERT INTO app_guard(service_id, log_mode, log_days, created_at, updated_at) VALUES (?, 'all', 7, 1, 1)`, svc)
	d := addDeploy(t, st, svc, 1, "succeeded", "10.250.0.2")
	mustExec(t, st, `UPDATE services SET active_deploy_id = ? WHERE id = ?`, d, svc)
	data := t.TempDir()
	applier := proxy.NewApplier(proxy.Config{DataDir: data})
	t.Cleanup(proxy.CloseRequestLogs)
	r := &reqRig{t: t, st: st, svc: svc, agent: &guardCalls{ops: guardops.New(data, applier, nil).Handlers()}, logs: proxy.RequestLogs(data)}
	log := slog.New(slog.DiscardHandler)
	al, err := audit.New(st, log)
	if err != nil {
		t.Fatal(err)
	}
	r.reg = actions.New(al, log)
	routes := NewRoutes(st, &fakeProxy{}, nil)
	routes.Track(Container{ID: strings.Repeat("c", 64), Service: svc, Deploy: d, State: StateRunning, IP: "10.250.0.2"})
	r.live = &LiveLogs{DB: st, Routes: routes, Src: &funcSrc{r}, Secrets: func(context.Context, int64) (*redact.Redactor, error) { return redact.New(logSecret), nil }}
	r.g = &GuardDeps{DB: st, Ops: agentops.NewClient(r.agent), Live: r.live, Log: log}
	RegisterLogActions(r.reg, r.live)
	RegisterRequestActions(r.reg, r.g)
	return r
}

type funcSrc struct{ r *reqRig }

func (f *funcSrc) Logs(ctx context.Context, c string, n int) (io.ReadCloser, error) {
	return f.r.output.Logs(ctx, c, n)
}
func (f *funcSrc) LogsOnce(ctx context.Context, c string, n int) (io.ReadCloser, error) {
	return f.r.output.Logs(ctx, c, n)
}

func (r *reqRig) write(service int64, e reqlog.Entry) {
	r.t.Helper()
	if !r.logs.Admit(service, reqlog.OK, 1, 7) {
		r.t.Fatal("not admitted")
	}
	if e.Time == 0 {
		e.Time = time.Now().UnixMilli()
	}
	r.logs.Append(service, e.AppendLine(nil))
	r.logs.Flush(service)
}

func (r *reqRig) call(a actions.Actor, name string, in, out any) error {
	r.t.Helper()
	raw, err := json.Marshal(in)
	if err != nil {
		r.t.Fatal(err)
	}
	res, err := r.reg.Invoke(context.Background(), a, name, raw, actions.Options{})
	if err != nil {
		return err
	}
	b, err := json.Marshal(res.Out)
	if err != nil {
		r.t.Fatal(err)
	}
	return json.Unmarshal(b, out)
}

var (
	reqSession = actions.UserSessionActor("1", "s", actions.RoleAdmin, actions.ScopeAdmin, time.Time{})
	reqMember  = actions.UserSessionActor("2", "m", actions.RoleMember, actions.ScopeWrite, time.Time{})
	reqToken   = actions.TokenActor("3", actions.RoleAdmin, actions.ScopeAdmin)
)

func TestRequestSearch(t *testing.T) {
	r := newReqRig(t)
	id := "0123456789abcdef0123456789abcdef"
	r.write(r.svc, reqlog.Entry{ID: id, Method: "GET", Domain: "shop.example.com", Status: 502, Path: "/a/" + logSecret, Address: "203.0.113.9", Via: "direct", Ray: "230b030023ae2822-SJC", Agent: "bad\x1b[31m\u202e"})
	r.write(r.svc, reqlog.Entry{ID: strings.Repeat("1", 32), Method: "POST", Status: 200, Path: "/b", Address: "203.0.113.10", Via: "direct", Decision: "watch"})

	var out RequestSearchOut
	if err := r.call(reqSession, "requests.search", RequestSearchIn{Service: "p/web"}, &out); err != nil {
		t.Fatal(err)
	}
	if len(out.Lines) != 2 || !out.Done || !out.Addresses || out.Logging != "all" || out.Lines[1].Address != "203.0.113.9" || out.Lines[0].Path != "/b" {
		t.Fatalf("%+v", out)
	}
	if l := out.Lines[1]; strings.Contains(l.Path, logSecret) || strings.ContainsAny(l.UserAgent, "\x1b\u202e") {
		t.Errorf("not cleaned: %+v", l)
	}
	for name, in := range map[string]RequestSearchIn{
		"status": {Status: "5xx"}, "errors": {Status: "errors"}, "id": {ID: id}, "address": {Address: "203.0.113.9"}, "ray": {Ray: "230b030023ae2822-FRA"},
		"method": {Method: "get"}, "path": {Path: "/A/"}, "query": {Query: "shop\\.example.* 502"}, "from and to": {From: "2000-01-01T00:00:00Z", To: "2100-01-01T00:00:00Z", Status: "502"},
	} {
		in.Service = "p/web"
		var got RequestSearchOut
		if err := r.call(reqSession, "requests.search", in, &got); err != nil {
			t.Fatal(name, err)
		}
		want := 1
		if len(got.Lines) != want || got.Lines[0].ID != id {
			t.Errorf("%s: %+v", name, got.Lines)
		}
	}
	// A search for a secret says the same as one for a text that is not there.
	var secret, absent RequestSearchOut
	for q, dst := range map[string]*RequestSearchOut{logSecret: &secret, "zzzzzzzzzzz": &absent} {
		if err := r.call(reqSession, "requests.search", RequestSearchIn{Service: "p/web", Query: q, Literal: true, Limit: 1}, dst); err != nil {
			t.Fatal(err)
		}
	}
	a, _ := json.Marshal(secret)
	b, _ := json.Marshal(absent)
	if !bytes.Equal(a, b) || len(secret.Lines) != 0 {
		t.Errorf("%s\n%s", a, b)
	}
}

// Members and tokens see no address and cannot filter by one until an administrator switches
// it on; AI clients see nothing at all.
func TestRequestLogAddressesAndAIClients(t *testing.T) {
	r := newReqRig(t)
	r.write(r.svc, reqlog.Entry{ID: strings.Repeat("2", 32), Status: 200, Path: "/", Address: "203.0.113.9", Via: "direct"})
	for _, who := range []actions.Actor{reqMember, reqToken} {
		out, err := r.g.searchRequests(context.Background(), who, RequestSearchIn{Service: "p/web"})
		if err != nil || len(out.Lines) != 1 || out.Addresses || out.Lines[0].Address != "" {
			t.Fatalf("%+v %v", out, err)
		}
		if _, err := r.g.searchRequests(context.Background(), who, RequestSearchIn{Service: "p/web", Address: "203.0.113.9"}); !errors.Is(err, actions.ErrInvalidInput) {
			t.Error("filtered by address:", err)
		}
		if out, _ := r.g.searchRequests(context.Background(), who, RequestSearchIn{Service: "p/web", Query: "203.0.113"}); len(out.Lines) != 0 {
			t.Error("a pattern found the address")
		}
		var found SearchOut
		if found, err = r.live.search(context.Background(), who, SearchIn{Query: "ip=", Sources: []string{"requests"}}); err != nil || len(found.Matches) != 0 {
			t.Errorf("%+v %v", found, err)
		}
	}
	mustExec(t, r.st, `UPDATE guard_settings SET member_addresses = 1`)
	for _, who := range []actions.Actor{reqMember, reqToken} {
		if out, _ := r.g.searchRequests(context.Background(), who, RequestSearchIn{Service: "p/web"}); !out.Addresses || out.Lines[0].Address == "" {
			t.Error("switched on:", out)
		}
	}
	mcp := actions.MCPActor("m", actions.RoleAdmin)
	for _, name := range []string{"requests.search", "requests.trace", "requests.prune"} {
		var out any
		if err := r.call(mcp, name, map[string]string{}, &out); err == nil {
			t.Error("an AI client ran", name)
		}
	}
	var found SearchOut
	err := r.call(mcp, "logs.search", SearchIn{Query: ".", Sources: []string{"requests"}}, &found)
	if err == nil || len(found.Matches) != 0 {
		t.Error("an AI client read the request log", err)
	}
	for _, who := range []actions.Actor{reqSession, reqToken, mcp} {
		var out any
		if err := r.call(who, "requests.prune", struct{}{}, &out); !errors.Is(err, actions.ErrDenied) {
			t.Error("prune by hand:", err)
		}
	}
}

func TestLogsSearchSources(t *testing.T) {
	r := newReqRig(t)
	r.output = "the end of a longer line\nneedle in the output\n"
	r.write(r.svc, reqlog.Entry{ID: strings.Repeat("3", 32), Method: "GET", Status: 404, Path: "/needle", Via: "direct"})
	for name, c := range map[string]struct {
		sources []string
		want    string
	}{"default": {nil, "output"}, "output": {[]string{"output"}, "output"}, "requests": {[]string{"requests"}, "requests"}, "both": {[]string{"output", "requests"}, "requests output"}} {
		var out SearchOut
		if err := r.call(reqSession, "logs.search", SearchIn{Query: "needle", Sources: c.sources}, &out); err != nil {
			t.Fatal(err)
		}
		var got []string
		for _, m := range out.Matches {
			if m.Source == "" {
				got = append(got, "output")
			} else {
				got = append(got, m.Source)
			}
		}
		if strings.Join(got, " ") != c.want {
			t.Errorf("%s: %v %+v", name, got, out)
		}
	}
	if (SearchIn{Query: "x", Sources: []string{"audit"}}).Validate() == nil {
		t.Error("an unknown source")
	}
}

func TestRequestTrace(t *testing.T) {
	r := newReqRig(t)
	at := time.Now().Add(-time.Minute)
	id := hexTime(at) + strings.Repeat("a", 24)
	r.write(r.svc, reqlog.Entry{ID: id, Method: "GET", Status: 500, Path: "/x", Via: "direct", Time: at.UnixMilli()})
	for range 300 {
		r.write(r.svc, reqlog.Entry{ID: strings.Repeat("4", 32), Status: 200, Path: "/later"})
	}
	r.output = outputSrc("started\nrequest " + id + " failed with " + logSecret + "\nother\n")
	mustExec(t, r.st, `UPDATE deploys SET started_at = ?`, time.Now().UTC().Format(time.RFC3339))
	for _, service := range []string{"", "p/web"} {
		var out TraceOut
		if err := r.call(reqSession, "requests.trace", TraceIn{ID: id, Service: service}, &out); err != nil {
			t.Fatal(err)
		}
		if out.Line == nil || out.Line.Status != 500 || out.Service != "p/web" || len(out.Output) != 1 || strings.Contains(out.Output[0].Line, logSecret) {
			t.Fatalf("%+v", out)
		}
		if notes := strings.Join(out.Notes, "|"); !strings.Contains(notes, "kept only since") || !strings.Contains(notes, "forwards") {
			t.Error(notes)
		}
	}
	var out TraceOut
	if err := r.call(reqSession, "requests.trace", TraceIn{ID: hexTime(at) + strings.Repeat("b", 24)}, &out); err != nil || out.Line != nil || len(out.Output) != 0 {
		t.Errorf("%+v %v", out, err)
	}
}

func hexTime(t time.Time) string {
	const d = "0123456789abcdef"
	v, out := uint32(t.Unix()), make([]byte, 8)
	for i := 7; i >= 0; i, v = i-1, v>>4 {
		out[i] = d[v&15]
	}
	return string(out)
}

func TestAServerThatCannotBeRead(t *testing.T) {
	r := newReqRig(t)
	var out RequestSearchOut
	r.agent.old = true
	if err := r.call(reqSession, "requests.search", RequestSearchIn{Service: "p/web"}, &out); !errors.Is(err, actions.ErrConflict) || !strings.Contains(err.Error(), "update") {
		t.Error("old agent:", err)
	}
	r.agent.old, r.agent.dead = false, true
	if err := r.call(reqSession, "requests.search", RequestSearchIn{Service: "p/web"}, &out); !errors.Is(err, actions.ErrUnavailable) {
		t.Error("away:", err)
	}
	r.live.Secrets = func(context.Context, int64) (*redact.Redactor, error) { return nil, errors.New("locked") }
	r.agent.dead = false
	if err := r.call(reqSession, "requests.search", RequestSearchIn{Service: "p/web"}, &out); err == nil {
		t.Error("read without the secrets")
	}
}

// The daily prune names everything that is kept; an agent that cannot be asked or has no
// guard does not end it.
func TestRequestPruneSendsTheKeepList(t *testing.T) {
	r := newReqRig(t)
	off := addService(t, r.st, "off")
	r.write(r.svc, reqlog.Entry{Status: 200, Path: "/"})
	r.write(off, reqlog.Entry{Status: 200, Path: "/"})
	h := &Housekeeping{DB: r.st, Guard: r.g, Run: r.reg.SystemInvoker()}
	msg, err := h.RequestLogsTask(context.Background())
	if err != nil || !strings.Contains(msg, "1 server") {
		t.Fatal(msg, err)
	}
	if want := agent.OpRequestsPrune + ` {"keep":[{"service":` + itoa(r.svc) + `,"days":7}]}`; len(r.agent.sent) != 1 || r.agent.sent[0] != want {
		t.Errorf("%v", r.agent.sent)
	}
	if page, _ := r.logs.Read(context.Background(), reqlog.ReadArgs{Service: off}); len(page.Lines) != 0 {
		t.Error("the log of an app that keeps none stayed")
	}
	r.agent.old = true
	if _, err := h.RequestLogsTask(context.Background()); err == nil || err.Error() == "" {
		t.Log("skipped:", err)
	}
	r.agent.old, r.agent.dead = false, true
	if msg, err := h.RequestLogsTask(context.Background()); err != nil || !strings.Contains(msg, "could not be asked") {
		t.Error(msg, err)
	}
}

// A guard_put that switches the log off stops the lines at once, and one for a new policy
// starts them again.
func TestGuardPutTellsTheLog(t *testing.T) {
	r := newReqRig(t)
	on := &edgepolicy.Policy{Version: 1, Log: &edgepolicy.Log{Mode: edgepolicy.LogAll, Sample: 1, Days: 7, Address: edgepolicy.AddressFull}}
	for i, p := range []*edgepolicy.Policy{on, nil, on} {
		var res edgepolicy.PutResult
		if err := r.g.Ops.GuardCall(context.Background(), agent.OpGuardPut, edgepolicy.PutArgs{Service: r.svc, Version: 1, Policy: p}, &res); err != nil {
			t.Fatal(err)
		}
		if got := r.logs.Admit(r.svc, reqlog.OK, 1, 7); got != (p != nil) {
			t.Errorf("step %d: %v", i, got)
		}
	}
}

// A visitor's text cannot pass for a field of the line that logs.search matches.
func TestALineCannotBeForged(t *testing.T) {
	for name, l := range map[string]RequestLine{
		"path":   {Path: "/a ip=9.9.9.9/ guard=blocked"},
		"quote":  {Path: `/a" ip=9.9.9.9`},
		"method": {Method: "GET ip=9.9.9.9"},
		"domain": {Domain: "h.example guard=blocked"},
		"agent":  {UserAgent: `x" ip=9.9.9.9 "`},
		"ray":    {Ray: "r id=9.9.9.9"},
	} {
		text := l.text()
		// What is left outside the quoted values has no forged field.
		rest := regexp.MustCompile(`"(\\.|[^"\\])*"`).ReplaceAllString(text, "Q")
		if strings.Contains(rest, "9.9.9.9") || strings.Contains(rest, "blocked") {
			t.Errorf("%s: %s", name, text)
		}
	}
	if got := (RequestLine{Path: "/shop/item-4", Method: "GET"}).text(); strings.Contains(got, `"`) {
		t.Errorf("an ordinary line is quoted: %s", got)
	}
}

// One search a person at a time; two people search at once without an error.
func TestOneSearchAUserAtATime(t *testing.T) {
	r := newReqRig(t)
	release, err := r.live.oneSearch(reqSession)
	if err != nil {
		t.Fatal(err)
	}
	var out RequestSearchOut
	if err := r.call(reqSession, "requests.search", RequestSearchIn{Service: "p/web"}, &out); err == nil || !strings.Contains(err.Error(), "search running") {
		t.Error("requests.search:", err)
	}
	var trace TraceOut
	if err := r.call(reqSession, "requests.trace", TraceIn{ID: strings.Repeat("1", 32)}, &trace); err == nil {
		t.Error("requests.trace ran beside a search")
	}
	var lines SearchServiceOut
	if _, err := r.live.search(context.Background(), reqSession, SearchIn{Services: []string{"p/web"}, Query: "x", Sources: []string{"requests"}}); err == nil {
		t.Error("logs.search ran beside a search", lines)
	}
	if err := r.call(reqToken, "requests.search", RequestSearchIn{Service: "p/web"}, &out); err != nil {
		t.Error("another caller:", err)
	}
	release()
	if err := r.call(reqSession, "requests.search", RequestSearchIn{Service: "p/web"}, &out); err != nil {
		t.Error(err)
	}
}

// A search whose caller has left stops, and does not count the page as read.
func TestASearchStopsWithItsCaller(t *testing.T) {
	r := newReqRig(t)
	for range 3 {
		r.write(r.svc, reqlog.Entry{Status: 200, Path: "/x"})
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	asked := 0
	sc, err := r.g.scanLog(ctx, requestApp{id: r.svc, days: 7}, reqlog.ReadArgs{}, false, 10, 5, func(*RequestLine) bool {
		asked++
		cancel()
		return true
	})
	if err != nil || asked != 1 || len(sc.lines) != 0 || sc.examined != 0 || !sc.stoppedEarly {
		t.Fatalf("%v asked %d, %d lines, %d examined", err, asked, len(sc.lines), sc.examined)
	}
}
