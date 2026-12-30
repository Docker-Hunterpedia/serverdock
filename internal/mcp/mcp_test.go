package mcp

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"

	"github.com/Docker-Hunterpedia/serverdock/internal/actions"
	"github.com/Docker-Hunterpedia/serverdock/internal/audit"
	"github.com/Docker-Hunterpedia/serverdock/internal/limits"
	"github.com/Docker-Hunterpedia/serverdock/internal/store"
	"github.com/Docker-Hunterpedia/serverdock/internal/store/storetest"
)

type svcIn struct {
	Service string `json:"service"`
}

func (i svcIn) Validate() error {
	if i.Service == "" {
		return errors.New("service is required")
	}
	return nil
}

type hostile struct {
	Text string `json:"text"`
}

type rig struct {
	t    *testing.T
	st   *store.Store
	srv  *Server
	down bool
	reg  *actions.Registry
}

type flakySink struct {
	*audit.Logger
	r *rig
}

func (f flakySink) Append(ctx context.Context, e audit.Entry) (int64, error) {
	if f.r.down {
		return 0, errors.New("disk full")
	}
	return f.Logger.Append(ctx, e)
}

func newRig(t *testing.T) *rig {
	t.Helper()
	dir := t.TempDir()
	os.Chmod(dir, 0o700)
	st := storetest.OpenIn(t, dir)
	log := slog.New(slog.DiscardHandler)
	al, err := audit.New(st, log)
	if err != nil {
		t.Fatal(err)
	}
	r := &rig{t: t, st: st}
	sink := flakySink{Logger: al, r: r}
	reg := actions.New(sink, log)
	actions.Register(reg, actions.Def[actions.None, hostile]{Name: "x.hostile", Summary: "Returns hostile text.", Risk: actions.RiskRead, Scope: actions.ScopeRead,
		Execute: func(context.Context, actions.Call, actions.None) (hostile, error) {
			return hostile{Text: "ok \x1b[31mred‮ sd_ABCDEFGHIJKLMNOP password=hunter2 -----BEGIN PRIVATE KEY-----\nabc\n-----END PRIVATE KEY-----"}, nil
		}})
	actions.Register(reg, actions.Def[svcIn, hostile]{Name: "x.get", Summary: "Needs a service.", Risk: actions.RiskRead, Scope: actions.ScopeRead,
		Execute: func(_ context.Context, _ actions.Call, in svcIn) (hostile, error) {
			if in.Service != "p/x" {
				return hostile{}, actions.NotFound("no service %s", in.Service)
			}
			return hostile{Text: "found"}, nil
		}})
	actions.Register(reg, actions.Def[actions.None, hostile]{Name: "x.write_scoped", Summary: "A read that needs write scope.", Risk: actions.RiskRead, Scope: actions.ScopeWrite,
		Execute: func(context.Context, actions.Call, actions.None) (hostile, error) { return hostile{}, nil }})
	actions.Register(reg, actions.Def[actions.None, hostile]{Name: "x.secret", Summary: "Sensitive.", Risk: actions.RiskRead, Scope: actions.ScopeAdmin, Sensitive: true,
		Target:  func(actions.None) string { return "s" },
		Execute: func(context.Context, actions.Call, actions.None) (hostile, error) { return hostile{}, nil }})
	actions.Register(reg, actions.Def[actions.None, hostile]{Name: "x.session", Summary: "Session only.", Risk: actions.RiskRead, Scope: actions.ScopeRead, SessionOnly: true,
		Execute: func(context.Context, actions.Call, actions.None) (hostile, error) { return hostile{}, nil }})
	actions.Register(reg, actions.Def[actions.None, hostile]{Name: "x.mutate", Summary: "A write.", Risk: actions.RiskMutate, Scope: actions.ScopeWrite,
		Target:  func(actions.None) string { return "m" },
		Execute: func(context.Context, actions.Call, actions.None) (hostile, error) { return hostile{}, nil }})
	r.reg = reg
	r.srv = New(Config{Actions: reg, Audit: sink, Version: "test", Log: log, Limiter: limits.NewKeyed(60, 100, 0, nil)})
	return r
}

type rpcResp struct {
	Status int
	Header http.Header
	Body   map[string]any
	Raw    string
}

func (r *rig) post(body string, hdr ...string) rpcResp {
	r.t.Helper()
	req := httptest.NewRequest("POST", "/mcp", strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	for i := 0; i+1 < len(hdr); i += 2 {
		req.Header.Set(hdr[i], hdr[i+1])
	}
	rec := httptest.NewRecorder()
	r.srv.ServeHTTP(rec, req, 42, actions.RoleAdmin)
	out := rpcResp{Status: rec.Code, Header: rec.Header(), Raw: rec.Body.String()}
	_ = json.Unmarshal(rec.Body.Bytes(), &out.Body)
	return out
}

func (r *rig) call(id int, tool string, args string) rpcResp {
	return r.post(`{"jsonrpc":"2.0","id":` + itoa(id) + `,"method":"tools/call","params":{"name":"` + tool + `","arguments":` + args + `}}`)
}

func itoa(i int) string { b, _ := json.Marshal(i); return string(b) }

func TestInitializeAndToolList(t *testing.T) {
	r := newRig(t)
	in := r.post(`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-03-26","capabilities":{},"clientInfo":{"name":"t","version":"1"}}}`)
	res, _ := in.Body["result"].(map[string]any)
	if in.Status != 200 || res["protocolVersion"] != "2025-03-26" || res["capabilities"].(map[string]any)["tools"] == nil {
		t.Fatalf("initialize: %d %s", in.Status, in.Raw)
	}
	if !strings.Contains(res["instructions"].(string), "untrusted") {
		t.Error("the instructions do not say results are untrusted")
	}
	if n := r.post(`{"jsonrpc":"2.0","method":"notifications/initialized"}`); n.Status != 202 || n.Raw != "" {
		t.Errorf("notification: %d %q", n.Status, n.Raw)
	}
	if p := r.post(`{"jsonrpc":"2.0","id":"p","method":"ping"}`); p.Status != 200 || p.Body["id"] != "p" {
		t.Errorf("ping: %s", p.Raw)
	}
	tl := r.post(`{"jsonrpc":"2.0","id":2,"method":"tools/list"}`)
	var names []string
	for _, x := range tl.Body["result"].(map[string]any)["tools"].([]any) {
		m := x.(map[string]any)
		names = append(names, m["name"].(string))
		if m["annotations"].(map[string]any)["readOnlyHint"] != true || m["inputSchema"].(map[string]any)["type"] != "object" {
			t.Errorf("tool %v", m)
		}
	}
	// Only plain read-scope reads: never write scope, sensitive, session-only or mutate.
	if strings.Join(names, ",") != "x_get,x_hostile" {
		t.Errorf("tools %v", names)
	}
}

func TestProtocolRefusals(t *testing.T) {
	r := newRig(t)
	for name, c := range map[string]struct {
		body   string
		hdr    []string
		status int
		code   float64
	}{
		"batch":            {`[{"jsonrpc":"2.0","id":1,"method":"ping"}]`, nil, 400, codeInvalidRequest},
		"not json":         {`hello`, nil, 400, codeParse},
		"not 2.0":          {`{"jsonrpc":"1.0","id":1,"method":"ping"}`, nil, 400, codeInvalidRequest},
		"unknown method":   {`{"jsonrpc":"2.0","id":1,"method":"resources/list"}`, nil, 200, codeMethodNotFound},
		"unknown tool":     {`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"x_mutate"}}`, nil, 200, codeInvalidParams},
		"hidden tool":      {`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"x_secret"}}`, nil, 200, codeInvalidParams},
		"bad version":      {`{"jsonrpc":"2.0","id":1,"method":"ping"}`, []string{"MCP-Protocol-Version", "1999-01-01"}, 400, codeInvalidRequest},
		"too large":        {`{"jsonrpc":"2.0","id":1,"method":"ping","params":{"x":"` + strings.Repeat("a", 70<<10) + `"}}`, nil, 413, codeInvalidRequest},
		"tools/call no ny": {`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{}}`, nil, 200, codeInvalidParams},
	} {
		res := r.post(c.body, c.hdr...)
		e, _ := res.Body["error"].(map[string]any)
		if res.Status != c.status || e == nil || e["code"] != c.code {
			t.Errorf("%s: %d %s", name, res.Status, res.Raw)
		}
	}
}

func TestToolCallIsCleanedRedactedFramedAndAudited(t *testing.T) {
	r := newRig(t)
	res := r.call(1, "x_hostile", `{}`)
	result, _ := res.Body["result"].(map[string]any)
	if res.Status != 200 || result == nil || result["isError"] == true {
		t.Fatalf("%d %s", res.Status, res.Raw)
	}
	text := result["content"].([]any)[0].(map[string]any)["text"].(string)
	if !strings.HasPrefix(text, UntrustedNote) {
		t.Error("the text does not start with the untrusted note")
	}
	for _, bad := range []string{"\x1b", "‮", "sd_ABCDEFGHIJKLMNOP", "hunter2", "abc\n", "BEGIN PRIVATE KEY-----\nabc"} {
		if strings.Contains(res.Raw, bad) || strings.Contains(text, bad) {
			t.Errorf("output carries %q: %s", bad, text)
		}
	}
	if result["_meta"].(map[string]any)["serverdock/untrusted"] != true || result["structuredContent"] == nil {
		t.Errorf("framing %v", result)
	}
	var kind, actor, action, phase string
	rows, _ := r.st.R.Query(`SELECT actor_kind, actor_id, action, phase FROM audit_log ORDER BY id`)
	defer rows.Close()
	n := 0
	for rows.Next() {
		rows.Scan(&kind, &actor, &action, &phase)
		if kind != "mcp" || actor != "token:42" || action != "x.hostile" {
			t.Errorf("audit row %s %s %s %s", kind, actor, action, phase)
		}
		n++
	}
	if n != 2 {
		t.Errorf("%d audit rows, want intent and outcome", n)
	}
}

func TestToolErrorsAreResultsNotLeaks(t *testing.T) {
	r := newRig(t)
	if res := r.call(1, "x_get", `{"service":"p/x"}`); !strings.Contains(res.Raw, "found") {
		t.Errorf("good call: %s", res.Raw)
	}
	res := r.call(2, "x_get", `{"service":"nope"}`)
	result := res.Body["result"].(map[string]any)
	if result["isError"] != true || !strings.Contains(res.Raw, "no service nope") {
		t.Errorf("not found: %s", res.Raw)
	}
	res = r.call(3, "x_get", `{"service":""}`)
	if res.Body["result"].(map[string]any)["isError"] != true || !strings.Contains(res.Raw, "service is required") {
		t.Errorf("invalid input: %s", res.Raw)
	}
	res = r.call(4, "x_get", `{"service":"p/x","extra":1}`)
	if res.Body["result"].(map[string]any)["isError"] != true {
		t.Errorf("unknown field accepted: %s", res.Raw)
	}
}

func TestAuditDownMeansNothingIsRead(t *testing.T) {
	r := newRig(t)
	r.down = true
	res := r.call(1, "x_hostile", `{}`)
	if res.Status != 503 || bytes.Contains([]byte(res.Raw), []byte("red")) {
		t.Errorf("audit down: %d %s", res.Status, res.Raw)
	}
}

func TestRateLimitPerToken(t *testing.T) {
	r := newRig(t)
	r.srv.cfg.Limiter = limits.NewKeyed(60, 3, 0, nil)
	for i := 0; i < 3; i++ {
		if res := r.call(i, "x_hostile", `{}`); res.Status != 200 {
			t.Fatalf("call %d: %d", i, res.Status)
		}
	}
	res := r.call(9, "x_hostile", `{}`)
	if res.Status != 429 || res.Header.Get("Retry-After") == "" {
		t.Errorf("over the limit: %d %s", res.Status, res.Raw)
	}
}

// TestMCPMarksRemoteServerStrings: an action whose output can carry a remote agent's text says
// so in the text and the metadata; an action that cannot does not.
func TestMCPMarksRemoteServerStrings(t *testing.T) {
	r := newRig(t)
	plain := r.call(1, "x_hostile", `{}`)
	if strings.Contains(plain.Raw, "remote server") {
		t.Fatalf("a local-only action is marked: %s", plain.Raw)
	}
	remoteTextActions["x.hostile"] = true
	t.Cleanup(func() { delete(remoteTextActions, "x.hostile") })
	res := r.call(2, "x_hostile", `{}`)
	result, _ := res.Body["result"].(map[string]any)
	if result == nil {
		t.Fatal(res.Raw)
	}
	text := result["content"].([]any)[0].(map[string]any)["text"].(string)
	if !strings.HasPrefix(text, UntrustedNote+"\n"+RemoteNote) {
		t.Errorf("the remote note is missing: %.200s", text)
	}
	if m := result["_meta"].(map[string]any); m["serverdock/remote_server_text"] != true || m["serverdock/untrusted"] != true {
		t.Errorf("meta %v", m)
	}
	for _, n := range []string{"servers.list", "servers.get", "servers.sync", "deploys.get", "deploys.list", "deploys.log", "logs.search", "environments.get"} {
		if !remoteTextActions[n] {
			t.Errorf("%s is not marked", n)
		}
	}
	if remoteTextActions["services.logs"] {
		t.Error("services.logs is not an action")
	}
}

// A preview's branch is named by whoever opened the pull request (plan 0045).
func TestPreviewListIsMarkedAsStrangersText(t *testing.T) {
	if !remoteTextActions["previews.list"] {
		t.Error("previews.list is not marked")
	}
}

// Plan 0053: no assistant tool for networks yet.
func TestNetworksReadIsNotATool(t *testing.T) {
	read := actions.Info{Name: "projects.networks", Risk: actions.RiskRead, Scope: actions.ScopeRead}
	if Exposed(read) {
		t.Error("projects.networks is offered to assistants")
	}
	read.Name = "projects.list"
	if !Exposed(read) {
		t.Error("the check itself is wrong")
	}
}
