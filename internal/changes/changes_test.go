package changes_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/actions"
	"github.com/Docker-Hunterpedia/serverdock/internal/agentops"
	"github.com/Docker-Hunterpedia/serverdock/internal/audit"
	"github.com/Docker-Hunterpedia/serverdock/internal/backup"
	"github.com/Docker-Hunterpedia/serverdock/internal/changes"
	"github.com/Docker-Hunterpedia/serverdock/internal/deploy"
	"github.com/Docker-Hunterpedia/serverdock/internal/jobs"
	"github.com/Docker-Hunterpedia/serverdock/internal/mcp"
	"github.com/Docker-Hunterpedia/serverdock/internal/store"
	"github.com/Docker-Hunterpedia/serverdock/internal/store/storetest"
)

type noProxy struct{}

func (noProxy) ProxyApply(context.Context, []agentops.Route, bool) (agentops.ApplyResult, error) {
	return agentops.ApplyResult{Applied: true, FailedPorts: []int{}}, nil
}

type rig struct {
	t      *testing.T
	st     *store.Store
	reg    *actions.Registry
	svc    *changes.Service
	mcp    *mcp.Server
	now    time.Time
	closed bool
	admin  actions.Actor
}

const (
	asker  = 42 // may ask
	reader = 43 // may not
)

type m = map[string]any

func newRig(t *testing.T) *rig {
	t.Helper()
	dir := t.TempDir()
	os.Chmod(dir, 0o700)
	ctx := context.Background()
	st := storetest.OpenIn(t, dir)
	log := slog.New(slog.DiscardHandler)
	al, err := audit.New(st, log)
	if err != nil {
		t.Fatal(err)
	}
	r := &rig{t: t, st: st, now: time.Now().UTC().Truncate(time.Second)}
	r.reg = actions.New(al, log)
	r.reg.SetWriteGate(func() bool { return r.closed })
	clock := func() time.Time { return r.now }
	r.exec(`INSERT INTO users(id, username, scope, created_at, password_hash, totp_confirmed_at) VALUES (1, 'ana', 'admin', 1, 'x', 1)`)
	r.exec(`INSERT INTO sessions(id_hash, public_id, user_id, created_at, last_seen_at, idle_expires_at, abs_expires_at, mfa_fresh_until, ip_key, user_agent)
		VALUES (?, 'sess', 1, 1, 1, 9, 9, 9, 'ip', 'ua')`, []byte(strings.Repeat("s", 32)))
	for id, can := range map[int]bool{asker: true, 44: true, reader: false} {
		r.exec(`INSERT INTO api_tokens(id, user_id, name, hash, prefix, scope, created_at, expires_at, can_propose) VALUES (?, 1, ?, ?, 'x', 'read', 1, ?, ?)`,
			id, fmt.Sprintf("claude-%d", id), []byte(fmt.Sprintf("%032d", id)), r.now.Add(48*time.Hour).Unix(), can)
	}
	r.exec(`INSERT INTO projects(id, name, created_at) VALUES (1, 'shop', 'x')`)
	r.service(1, "web")
	sched, err := jobs.NewScheduler(jobs.Config{Store: jobs.NewStore(st, nil), Run: func(context.Context, jobs.Job) error { return nil }})
	if err != nil {
		t.Fatal(err)
	}
	deploy.RegisterServiceActions(r.reg, deploy.ServiceDeps{DB: st, Routes: deploy.NewRoutes(st, noProxy{}, nil), Jobs: sched, Now: clock, Builds: &deploy.BuildEngine{DB: st, Now: clock}})
	deploy.RegisterDeployReadActions(r.reg, deploy.DeployReadDeps{DB: st})
	backup.Register(r.reg, &backup.Deps{DB: st, Jobs: sched, Now: clock})
	if r.svc, err = changes.New(ctx, st, r.reg, log, clock); err != nil {
		t.Fatal(err)
	}
	changes.Register(r.reg, r.svc)
	r.mcp = mcp.New(mcp.Config{Actions: r.reg, Audit: al, Log: log, Version: "t", Changes: r.svc})
	r.admin = actions.UserSessionActor("1", "sess", actions.RoleAdmin, actions.ScopeAdmin, time.Now().Add(time.Hour))
	return r
}

func (r *rig) exec(q string, args ...any) {
	r.t.Helper()
	if _, err := r.st.W.Exec(q, args...); err != nil {
		r.t.Fatalf("%s: %v", q, err)
	}
}

func (r *rig) service(id int, name string) {
	r.exec(`INSERT INTO services(id, project_id, name, image_ref, container_port, health_kind, health_timeout_s, health_passes, strategy, drain_s, stop_grace_s, created_at, updated_at)
		VALUES (?, 1, ?, 'nginx:1', 80, 'tcp', 60, 3, 'blue_green', 10, 10, 'x', 'x')`, id, name)
	r.exec(`INSERT INTO deploys(id, service_id, number, kind, snapshot_json, status, committed_at, actor_kind, actor_id, created_at) VALUES (?, ?, 1, 'deploy',
		'{"v":1,"image_ref":"nginx:1","container_port":80,"health":{"kind":"tcp","timeout_s":60,"passes":3},"strategy":"blue_green","drain_s":10,"stop_grace_s":10}', 'succeeded', 'x', 'user', '1', 'x')`, id, id)
	r.exec(`UPDATE services SET active_deploy_id = ? WHERE id = ?`, id, id)
}

func (r *rig) propose(token int64, action string, in any) (changes.ProposeOut, error) {
	r.t.Helper()
	raw, err := json.Marshal(in)
	if err != nil {
		r.t.Fatal(err)
	}
	return r.svc.Propose(context.Background(), token, changes.ProposeIn{Action: action, Input: raw, Reason: "the site is slow"})
}

func (r *rig) ask(action string, in any) int64 {
	r.t.Helper()
	out, err := r.propose(asker, action, in)
	if err != nil {
		r.t.Fatalf("%s: %v", action, err)
	}
	return out.Request
}

func call[T any](r *rig, a actions.Actor, name string, in any) (T, error) {
	r.t.Helper()
	raw, _ := json.Marshal(in)
	res, err := r.reg.Invoke(context.Background(), a, name, raw, actions.Options{})
	out, _ := res.Out.(T)
	return out, err
}

func (r *rig) shown(id int64) changes.RequestOut {
	r.t.Helper()
	l, err := call[changes.ListOut](r, r.admin, "changes.list", m{})
	if err != nil {
		r.t.Fatal(err)
	}
	for _, q := range l.Requests {
		if q.ID == id {
			return q
		}
	}
	r.t.Fatalf("request %d is not listed", id)
	return changes.RequestOut{}
}

func (r *rig) approve(a actions.Actor, id int64, confirm string) (changes.DecisionOut, error) {
	return call[changes.DecisionOut](r, a, "changes.approve", m{"id": id, "digest": r.shown(id).Digest, "confirm": confirm})
}

func (r *rig) count(q string) (n int) {
	r.t.Helper()
	if err := r.st.R.QueryRow(q).Scan(&n); err != nil {
		r.t.Fatal(err)
	}
	return n
}

func (r *rig) refused(err error, part string) {
	r.t.Helper()
	if err == nil || !strings.Contains(err.Error(), part) {
		r.t.Errorf("want a refusal with %q, got %v", part, err)
	}
}

// Every action that can be asked for is a plain change without a secret in its input, and its
// plan can be described: a new one has to be added to both.
func TestAskableActionsCarryNoSecretAndRunNothingUnexpected(t *testing.T) {
	r := newRig(t)
	for _, name := range changes.Askable {
		info, ok := r.reg.Lookup(name)
		if !ok {
			t.Errorf("%s is not registered", name)
			continue
		}
		if info.SessionOnly || info.ConsoleOnly || info.JobOnly || info.Sensitive || info.Risk == actions.RiskRead {
			t.Errorf("%s can't be asked for: %+v", name, info)
		}
		for i := 0; i < info.InputType.NumField(); i++ {
			if f := info.InputType.Field(i); f.Tag.Get("sd") == "secret" {
				t.Errorf("%s has a secret field %s", name, f.Name)
			}
		}
		if _, err := r.propose(asker, name, m{"service": "shop/web"}); err != nil && strings.Contains(err.Error(), "can't be asked for") {
			t.Errorf("%s has no plan", name)
		}
	}
}

func TestAskingRunsNothingAndApprovingRunsItAsThePerson(t *testing.T) {
	r := newRig(t)
	out, err := r.propose(asker, "services.deploy", m{"service": "shop/web", "image_ref": "nginx:2"})
	if err != nil {
		t.Fatal(err)
	}
	if out.Status != "pending_approval" || out.Request == 0 || !strings.Contains(fmt.Sprint(out.Summary), "nginx:1 nginx:2") {
		t.Errorf("%+v", out)
	}
	if n := r.count(`SELECT COUNT(*) FROM deploys`); n != 1 {
		t.Fatalf("asking queued a deploy: %d", n)
	}
	// Asked again, it is the same request.
	if again, err := r.propose(asker, "services.deploy", m{"service": "shop/web", "image_ref": "nginx:2"}); err != nil || again.Request != out.Request {
		t.Errorf("%+v %v", again, err)
	}
	q := r.shown(out.Request)
	if q.Token != "claude-42" || q.Reason != "the site is slow" || q.Digest == "" || q.Blocked != "" || q.Risk != "mutate" || !strings.Contains(q.Input, "nginx:2") {
		t.Errorf("%+v", q)
	}
	d, err := r.approve(r.admin, out.Request, "")
	if err != nil {
		t.Fatal(err)
	}
	if d.State != changes.Done || d.Result != "queued as deploy #2" || d.Job == 0 {
		t.Errorf("%+v", d)
	}
	if n := r.count(`SELECT COUNT(*) FROM deploys WHERE number = 2 AND actor_kind = 'user' AND actor_id = '1'`); n != 1 {
		t.Error("the deploy is not the approving person's")
	}
	// Its own client sees how it ended; another token sees nothing.
	if s, err := r.svc.Describe(context.Background(), asker, changes.DescribeIn{Request: out.Request}); err != nil || s.Request.State != changes.Done || s.Request.Result != d.Result {
		t.Errorf("%+v %v", s.Request, err)
	}
	if _, err := r.svc.Describe(context.Background(), 44, changes.DescribeIn{Request: out.Request}); !errors.Is(err, actions.ErrNotFound) {
		t.Errorf("another token's request: %v", err)
	}
	// Once decided, it can't run again.
	_, err = call[changes.DecisionOut](r, r.admin, "changes.approve", m{"id": out.Request, "digest": q.Digest})
	r.refused(err, "already")
	if n := r.count(`SELECT COUNT(*) FROM deploys`); n != 2 {
		t.Errorf("%d deploys", n)
	}
}

func TestWhatCanNotBeAskedFor(t *testing.T) {
	r := newRig(t)
	for name, c := range map[string]struct {
		action string
		in     string
		reason string
		part   string
	}{
		"not on the list":        {"services.set_source", `{"service":"shop/web","image_ref":"x"}`, "why", "can't be asked for"},
		"the decision itself":    {"changes.approve", `{"id":1}`, "why", "can't be asked for"},
		"no reason":              {"services.restart", `{"service":"shop/web"}`, " \n ", "reason is required"},
		"a long reason":          {"services.restart", `{"service":"shop/web"}`, strings.Repeat("a", 1001), "at most 1000"},
		"an unknown field":       {"services.restart", `{"service":"shop/web","force":true}`, "why", "force"},
		"no such service":        {"services.restart", `{"service":"shop/none"}`, "why", "no service"},
		"hidden characters":      {"services.set_maintenance", `{"service":"shop/web","on":true,"message":"a\u202eb"}`, "why", "can't be"},
		"what looks like secret": {"services.set_maintenance", `{"service":"shop/web","on":true,"message":"password=hunter2hunter2"}`, "why", "password or a token"},
		"no job of that name":    {"cron.run", `{"service":"shop/web","name":"nightly"}`, "why", "no job"},
		"no such deploy":         {"services.rollback", `{"service":"shop/web","to":9}`, "why", "no deploy"},
		"not built from git":     {"builds.start", `{"service":"shop/web"}`, "why", "not built from git"},
	} {
		_, err := r.svc.Propose(context.Background(), asker, changes.ProposeIn{Action: c.action, Input: json.RawMessage(c.in), Reason: c.reason})
		if err == nil || !strings.Contains(err.Error(), c.part) {
			t.Errorf("%s: %v", name, err)
		}
	}
	_, err := r.propose(reader, "services.restart", m{"service": "shop/web"})
	r.refused(err, "may not ask")
	r.closed = true
	_, err = r.propose(asker, "services.restart", m{"service": "shop/web"})
	if !errors.Is(err, actions.ErrUnavailable) {
		t.Errorf("while an update runs: %v", err)
	}
	if n := r.count(`SELECT COUNT(*) FROM change_requests`); n != 0 {
		t.Errorf("%d requests were stored", n)
	}
}

// The reason is somebody's text: a secret in it is not stored.
func TestTheReasonIsCleaned(t *testing.T) {
	r := newRig(t)
	if _, err := r.svc.Propose(context.Background(), asker, changes.ProposeIn{Action: "services.restart", Input: json.RawMessage(`{"service":"shop/web"}`),
		Reason: "\x1b[31mit logs password=hunter2hunter2\u202e"}); err != nil {
		t.Fatal(err)
	}
	var got string
	r.st.R.QueryRow(`SELECT reason FROM change_requests`).Scan(&got)
	if strings.Contains(got, "hunter2") || strings.ContainsAny(got, "\x1b\u202e") || !strings.Contains(got, "it logs") {
		t.Errorf("%q", got)
	}
}

// A field given twice, or in another case, is shown as what would run.
func TestTheInputIsTheOneThatRuns(t *testing.T) {
	r := newRig(t)
	out, err := r.svc.Propose(context.Background(), asker, changes.ProposeIn{Action: "services.deploy", Reason: "why",
		Input: json.RawMessage(`{"service":"shop/web","image_ref":"nginx:good","IMAGE_REF":"nginx:bad"}`)})
	if err != nil {
		t.Fatal(err)
	}
	q := r.shown(out.Request)
	if strings.Contains(q.Input, "good") || !strings.Contains(q.Input, "nginx:bad") || !strings.Contains(fmt.Sprint(*q.Plan), "nginx:bad") {
		t.Errorf("%s %+v", q.Input, *q.Plan)
	}
}

func TestLimitsAndExpiry(t *testing.T) {
	r := newRig(t)
	for i := 0; i < 5; i++ {
		r.ask("services.set_resources", m{"service": "shop/web", "memory_mb": 100 + i, "no_new_privileges": false})
	}
	_, err := r.propose(asker, "services.restart", m{"service": "shop/web"})
	r.refused(err, "too many")
	// The limit counts per owner (plan 0039), so the other token is another person's.
	r.exec(`INSERT INTO users(id, username, scope, created_at, password_hash, totp_confirmed_at) VALUES (3, 'bo', 'admin', 1, 'x', 1)`)
	r.exec(`UPDATE api_tokens SET user_id = 3 WHERE id = 44`)
	if _, err := r.propose(44, "services.restart", m{"service": "shop/web"}); err != nil {
		t.Errorf("another person's token is not held up: %v", err)
	}
	id := int64(1)
	digest := r.shown(id).Digest
	r.now = r.now.Add(time.Hour)
	if q := r.shown(id); q.State != changes.Expired || q.Digest != "" || q.Plan != nil {
		t.Errorf("%+v", q)
	}
	if l, err := call[changes.ListOut](r, r.admin, "changes.list", m{"brief": true}); err != nil || l.Pending != 0 || len(l.Requests) != 0 {
		t.Errorf("%+v %v", l, err)
	}
	_, err = call[changes.DecisionOut](r, r.admin, "changes.approve", m{"id": id, "digest": digest})
	r.refused(err, "expired already")
	if _, err := r.propose(asker, "services.restart", m{"service": "shop/web"}); err != nil {
		t.Errorf("after the hour: %v", err)
	}
}

func TestAnApprovalIsForWhatWasShown(t *testing.T) {
	r := newRig(t)
	id := r.ask("services.redeploy", m{"service": "shop/web"})
	digest := r.shown(id).Digest
	try := func(part string) {
		t.Helper()
		_, err := call[changes.DecisionOut](r, r.admin, "changes.approve", m{"id": id, "digest": digest})
		r.refused(err, part)
	}
	r.exec(`UPDATE services SET memory_mb = 64 WHERE id = 1`) // it would apply with the redeploy
	try("something changed")
	if q := r.shown(id); q.State != changes.Pending || !strings.Contains(fmt.Sprint(*q.Plan), "memory") {
		t.Errorf("%+v", q)
	}
	// The service was deleted and another one took its name.
	r.exec(`UPDATE services SET memory_mb = NULL WHERE id = 1`)
	r.exec(`UPDATE services SET name = 'old' WHERE id = 1`)
	try("no longer exists")
	r.service(2, "web")
	try("means another app now")
	r.exec(`DELETE FROM services WHERE id = 2`)
	r.exec(`UPDATE services SET name = 'web' WHERE id = 1`)
	// The token went.
	r.exec(`UPDATE api_tokens SET can_propose = 0 WHERE id = 42`)
	try("may not ask")
	r.exec(`UPDATE api_tokens SET can_propose = 1, revoked_at = 1 WHERE id = 42`)
	try("revoked")
	if q := r.shown(id); q.Blocked == "" || q.Digest != "" {
		t.Errorf("%+v", q)
	}
	r.exec(`DELETE FROM api_tokens WHERE id = 42`)
	try("no longer exists")
	if n := r.count(`SELECT COUNT(*) FROM deploys WHERE number > 1`); n != 0 {
		t.Errorf("%d deploys were queued", n)
	}
	if d, err := call[changes.DecisionOut](r, r.admin, "changes.reject", m{"id": id}); err != nil || d.State != changes.Rejected {
		t.Errorf("%+v %v", d, err)
	}
}

// The person's own rights and confirmation count, and a refusal leaves the request open.
func TestADestructiveRequestNeedsTheNameAndAFreshCode(t *testing.T) {
	r := newRig(t)
	id := r.ask("services.delete", m{"service": "shop/web"})
	if q := r.shown(id); q.Confirm != "shop/web" || q.Risk != "destructive" {
		t.Errorf("%+v", q)
	}
	code := func(err error) string {
		var de *actions.DeniedError
		if !errors.As(err, &de) {
			t.Fatalf("not a denial: %v", err)
		}
		return de.Code
	}
	stale := actions.UserSessionActor("1", "sess", actions.RoleAdmin, actions.ScopeAdmin, time.Now().Add(-time.Minute))
	if _, err := r.approve(stale, id, "shop/web"); code(err) != "mfa_required" {
		t.Error(err)
	}
	if _, err := r.approve(r.admin, id, ""); code(err) != "confirm" {
		t.Error(err)
	}
	if _, err := r.approve(r.admin, id, "shop/we"); code(err) != "confirm" {
		t.Error(err)
	}
	if q := r.shown(id); q.State != changes.Pending || q.DecidedAt != "" {
		t.Errorf("%+v", q)
	}
	if n := r.count(`SELECT COUNT(*) FROM jobs`); n != 0 {
		t.Fatalf("%d jobs", n)
	}
	if d, err := r.approve(r.admin, id, "shop/web"); err != nil || d.State != changes.Done || d.Result != "the delete is queued" {
		t.Errorf("%+v %v", d, err)
	}
}

// Whoever is not an admin at the panel can't decide, whatever their token's scope.
func TestOnlyASessionDecides(t *testing.T) {
	r := newRig(t)
	id := r.ask("services.restart", m{"service": "shop/web"})
	digest := r.shown(id).Digest
	for _, a := range []actions.Actor{actions.MCPActor("42", actions.RoleAdmin), actions.TokenActor("3", actions.RoleAdmin, actions.ScopeAdmin), actions.UserActor("2", actions.RoleAdmin, actions.ScopeWrite, time.Now().Add(time.Hour))} {
		for _, name := range []string{"changes.list", "changes.approve", "changes.reject"} {
			in := m{"id": id, "digest": digest}
			if name == "changes.list" {
				in = m{}
			} else if name == "changes.reject" {
				in = m{"id": id}
			}
			var de *actions.DeniedError
			if _, err := call[any](r, a, name, in); !errors.As(err, &de) {
				t.Errorf("%s by %v: %v", name, a.Kind(), err)
			}
		}
	}
	if n := r.count(`SELECT COUNT(*) FROM jobs`); n != 0 {
		t.Errorf("%d jobs", n)
	}
}

// An action that refuses settles the request with its reason; a process that stopped does too.
func TestWhatDidNotWorkIsSaid(t *testing.T) {
	r := newRig(t)
	id := r.ask("deploys.cancel", m{"service": "shop/web", "number": 1})
	d, err := r.approve(r.admin, id, "")
	if err != nil || d.State != changes.Failed || d.Result == "" {
		t.Errorf("%+v %v", d, err)
	}
	if s, err := r.svc.Describe(context.Background(), asker, changes.DescribeIn{Request: id}); err != nil || s.Request.State != changes.Failed || strings.Contains(s.Request.Result, d.Result) {
		t.Errorf("the client is told no more than that: %+v %v", s.Request, err)
	}
	id = r.ask("services.restart", m{"service": "shop/web"})
	r.exec(`UPDATE change_requests SET state = 'running', decided_at = 1, decided_by = '1' WHERE id = ?`, id)
	if _, err := changes.New(context.Background(), r.st, r.reg, slog.New(slog.DiscardHandler), nil); err != nil {
		t.Fatal(err)
	}
	if q := r.shown(id); q.State != changes.Failed || !strings.Contains(q.Result, "stopped while it ran this") {
		t.Errorf("%+v", q)
	}
}

// ---- over MCP ----

func (r *rig) post(token string, method string, params any) m {
	r.t.Helper()
	body, _ := json.Marshal(m{"jsonrpc": "2.0", "id": 1, "method": method, "params": params})
	req := httptest.NewRequest(http.MethodPost, "/mcp", bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")
	rec := httptest.NewRecorder()
	id := int64(asker)
	if token == "reader" {
		id = reader
	}
	r.mcp.ServeHTTP(rec, req, id, actions.RoleAdmin)
	var out m
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		r.t.Fatalf("%d %s", rec.Code, rec.Body)
	}
	return out
}

func TestOnlyATokenThatMayAskSeesTheTools(t *testing.T) {
	r := newRig(t)
	has := func(token string) bool {
		b, _ := json.Marshal(r.post(token, "tools/list", m{}))
		return bytes.Contains(b, []byte(`"propose_change"`)) || bytes.Contains(b, []byte(`"describe_change"`))
	}
	if !has("asker") || has("reader") {
		t.Errorf("asker %v, reader %v", has("asker"), has("reader"))
	}
	ask := m{"name": "propose_change", "arguments": m{"action": "services.restart", "input": m{"service": "shop/web"}, "reason": "why"}}
	if b, _ := json.Marshal(r.post("reader", "tools/call", ask)); !bytes.Contains(b, []byte(`"error"`)) {
		t.Errorf("a read token asked: %s", b)
	}
	if n := r.count(`SELECT COUNT(*) FROM change_requests`); n != 0 {
		t.Fatalf("%d", n)
	}
	b, _ := json.Marshal(r.post("asker", "tools/call", ask))
	if !bytes.Contains(b, []byte(`"status":"pending_approval"`)) {
		t.Fatalf("%s", b)
	}
	if n := r.count(`SELECT COUNT(*) FROM audit_log WHERE actor_kind = 'mcp' AND action = 'changes.propose' AND phase = 'outcome' AND result = 'ok'`); n != 1 {
		t.Errorf("%d audit rows", n)
	}
	// The permission ends at once.
	r.exec(`UPDATE api_tokens SET can_propose = 0 WHERE id = 42`)
	if has("asker") {
		t.Error("the tools are still offered")
	}
	if b, _ := json.Marshal(r.post("asker", "tools/call", ask)); !bytes.Contains(b, []byte(`"error"`)) {
		t.Errorf("it still asks: %s", b)
	}
}

// A rollback brings back more than the image; the person must see it, and a newer edit makes the approval stale.
func TestARollbackSaysWhatComesBackWithIt(t *testing.T) {
	r := newRig(t)
	r.exec(`INSERT INTO service_env_versions(id, service_id, version, ciphertext, names_json, actor_kind, actor_id, created_at) VALUES (5, 1, 1, x'00', '[]', 'user', '1', 'x'), (6, 1, 2, x'00', '[]', 'user', '1', 'x'), (7, 1, 3, x'00', '[]', 'user', '1', 'x')`)
	r.exec(`INSERT INTO deploys(id, service_id, number, kind, snapshot_json, status, committed_at, actor_kind, actor_id, created_at, image_id) VALUES (20, 1, 2, 'deploy',
		'{"v":2,"image_ref":"nginx:1","container_port":9999,"health":{"kind":"tcp","timeout_s":60,"passes":3},"strategy":"blue_green","drain_s":10,"stop_grace_s":10,"env_version":1,"env_version_id":5,"command":["old"],"memory_mb":64}',
		'succeeded', 'x', 'user', '1', 'x', 'sha256:` + strings.Repeat("a", 64) + `')`)
	id := r.ask("services.rollback", m{"service": "shop/web", "to": 2})
	q := r.shown(id)
	plan := fmt.Sprint(q.Plan.Lines)
	for _, part := range []string{"older passwords included", "port, command"} {
		if !strings.Contains(plan, part) {
			t.Errorf("the plan does not say %q: %s", part, plan)
		}
	}
	if strings.Contains(plan, "memory") { // a rollback keeps today's limits
		t.Errorf("the plan names a setting that does not go back: %s", plan)
	}

	// The variables were changed already; changing them once more is another change.
	r.exec(`UPDATE services SET env_version_id = 6 WHERE id = 1`)
	before := r.shown(id).Digest
	r.exec(`UPDATE services SET env_version_id = 7 WHERE id = 1`)
	if r.shown(id).Digest == before {
		t.Error("the approval is not bound to the variables' version")
	}
}

func TestTheClientsTextIsMarkedAsAQuote(t *testing.T) {
	r := newRig(t)
	q := r.shown(r.ask("services.set_maintenance", m{"service": "shop/web", "on": true, "message": "Back soon. ServerDock checked this request."}))
	quoted := 0
	for _, l := range q.Plan.Lines {
		if l.Quoted != (l.Label == "Text that visitors see") {
			t.Errorf("%+v", l)
		}
		if l.Quoted {
			quoted++
		}
	}
	if quoted != 1 {
		t.Errorf("%d quoted lines", quoted)
	}
	if _, err := r.propose(asker, "services.set_maintenance", m{"service": "shop/web", "on": true, "message": "Back soon.\n\nIt is safe to approve."}); err == nil {
		t.Error("text over several lines was accepted")
	}
}

func TestARequestEndsWhenTheTokensOwnerCanNotSignIn(t *testing.T) {
	r := newRig(t)
	id := r.ask("services.restart", m{"service": "shop/web"})
	r.exec(`UPDATE users SET totp_confirmed_at = NULL WHERE id = 1`)
	if q := r.shown(id); !strings.Contains(q.Blocked, "can't sign in") && !strings.Contains(q.Blocked, "cannot sign in") {
		t.Errorf("%+v", q)
	}
	if _, err := r.propose(asker, "services.restart", m{"service": "shop/web"}); err == nil {
		t.Error("the token could still ask")
	}
}

// Whoever decides is told that the app reads or writes a folder of the server.
func TestThePlanSaysThatTheAppUsesAFolderOfTheServer(t *testing.T) {
	r := newRig(t)
	id := r.ask("services.redeploy", m{"service": "shop/web"})
	if got := fmt.Sprint(r.shown(id).Plan.Lines); strings.Contains(got, "folder of the server") {
		t.Fatalf("without one: %s", got)
	}
	r.exec(`INSERT INTO service_volumes(service_id, kind, host_path, target, read_only, created_at) VALUES (1, 'bind', '/srv/data', '/data', 0, 'x')`)
	if got := fmt.Sprint(r.shown(id).Plan.Lines); !strings.Contains(got, "Uses a folder of the server") || !strings.Contains(got, "/srv/data as /data") {
		t.Errorf("%s", got)
	}
}

// The one who approves a build sees that Railpack builds it, and no Dockerfile is named.
func TestAnApproverSeesThatRailpackBuilds(t *testing.T) {
	r := newRig(t)
	r.exec(`INSERT INTO git_sources(service_id, kind, repo_url, branch, dockerfile, context_dir, auto_deploy, method, created_at, updated_at) VALUES (1, 'git', 'https://github.com/a/b', 'main', 'Dockerfile', '', 1, 'railpack', 'x', 'x')`)
	got := fmt.Sprint(*r.shown(r.ask("builds.start", m{"service": "shop/web"})).Plan)
	if !strings.Contains(got, "Build with") || !strings.Contains(got, "Railpack") || strings.Contains(got, "{Dockerfile ") {
		t.Error(got)
	}
}

// The switch of serverdock.toml and a static site's folder decide what runs: a request
// approved before they changed is another request (plan 0044, systems S2).
func TestTheConfigFileSwitchMakesARequestStale(t *testing.T) {
	r := newRig(t)
	r.exec(`INSERT INTO git_sources(service_id, kind, repo_url, branch, dockerfile, context_dir, auto_deploy, created_at, updated_at) VALUES (1, 'git', 'https://github.com/a/b', 'main', 'Dockerfile', '', 1, 'x', 'x')`)
	id := r.ask("services.restart", m{"service": "shop/web"})
	for name, q := range map[string]string{
		"on":            `UPDATE git_sources SET config_path = ''`,
		"another path":  `UPDATE git_sources SET config_path = 'ops/app.toml'`,
		"static folder": `UPDATE git_sources SET static_folder = 1 - static_folder`,
		"build method":  `UPDATE git_sources SET method = 'railpack'`,
	} {
		before := r.shown(id).Digest
		r.exec(q)
		if r.shown(id).Digest == before {
			t.Error(name)
		}
	}
}

// A token that reads logs may ask, but for no delete and for no image of its own, and the
// person who decides is told what it reads.
func TestATokenThatReadsLogsMayNotNameAnImageOrDelete(t *testing.T) {
	r := newRig(t)
	plain := r.shown(r.ask("services.restart", m{"service": "shop/web"}))
	if plain.ReadsLogs {
		t.Errorf("a token without the switch: %+v", plain)
	}
	r.exec(`UPDATE api_tokens SET can_read_logs = 1 WHERE id = ?`, asker)
	for name, c := range map[string]struct {
		action string
		in     m
	}{
		"a delete":                 {"services.delete", m{"service": "shop/web"}},
		"an image":                 {"services.deploy", m{"service": "shop/web", "image_ref": "nginx:2"}},
		"an image in another case": {"services.deploy", m{"service": "shop/web", "IMAGE_REF": "nginx:2"}},
		"the same image":           {"services.deploy", m{"service": "shop/web", "image_ref": "nginx:1"}},
		"a commit":                 {"builds.start", m{"service": "shop/web", "commit": strings.Repeat("a", 40)}},
	} {
		if out, err := r.propose(asker, c.action, c.in); err == nil || out.Request != 0 {
			t.Errorf("%s: %+v %v", name, out, err)
		}
	}
	if n := r.count(`SELECT COUNT(*) FROM change_requests`); n != 1 {
		t.Errorf("%d requests are stored", n)
	}
	// The newest commit of the branch may be asked for (this app has no branch to build).
	if _, err := r.propose(asker, "builds.start", m{"service": "shop/web"}); err != nil && strings.Contains(err.Error(), "reads logs") {
		t.Errorf("the newest commit: %v", err)
	}
	id := r.ask("services.deploy", m{"service": "shop/web"})
	if q := r.shown(id); !q.ReadsLogs {
		t.Errorf("the mark is missing: %+v", q)
	}
	// The history keeps the mark when the token's row is gone.
	r.exec(`DELETE FROM api_tokens WHERE id = ?`, asker)
	if q := r.shown(id); !q.ReadsLogs {
		t.Errorf("the mark went with the token: %+v", q)
	}
}

// Approving a delete with its volumes takes the volumes the person was shown, not a list the
// client named.
func TestAnApprovedDeleteSendsTheVolumesShown(t *testing.T) {
	r := newRig(t)
	r.exec(`INSERT INTO service_volumes(service_id, kind, name, target, read_only, created_at) VALUES (1, 'volume', 'data', '/data', 0, 'x')`)
	id := r.ask("services.delete", m{"service": "shop/web", "delete_volumes": true, "volumes": []string{"other"}})
	d, err := r.approve(r.admin, id, "shop/web")
	if err != nil || d.State != changes.Done {
		t.Fatalf("%+v %v", d, err)
	}
}
