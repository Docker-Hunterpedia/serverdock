package appcli

import (
	"bytes"
	"crypto/tls"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/pki"
)

const goodToken = "sd_0123456789abcdef-secret"

// panel is a fake panel: answers per action, the last one repeated.
type panel struct {
	t   *testing.T
	srv *httptest.Server
	mu  sync.Mutex
	ans map[string][]any
	got []string // "action body"
	raw http.HandlerFunc
	put http.HandlerFunc // PUT /api/v1/uploads/{id}
}

// drop is an answer that never comes: the connection is cut.
type drop struct{}

type refuse struct {
	status        int
	code, message string
}

func newPanel(t *testing.T) *panel {
	p := &panel{t: t, ans: map[string][]any{"system.info": {m{"version": "x"}}}}
	p.srv = httptest.NewUnstartedServer(http.HandlerFunc(p.serve))
	p.srv.Config.ErrorLog = nil
	p.srv.StartTLS()
	t.Cleanup(p.srv.Close)
	return p
}

func (p *panel) pin() string { return pki.Fingerprint(p.srv.Certificate().Raw) }

// on sets the answers of an action. A request the CLI gave up on (Ctrl-C) may still be served.
func (p *panel) on(action string, answers ...any) *panel {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.ans[action] = answers
	return p
}

func (p *panel) serve(w http.ResponseWriter, r *http.Request) {
	if p.put != nil && r.Method == http.MethodPut {
		p.put(w, r)
		return
	}
	if p.raw != nil {
		p.raw(w, r)
		return
	}
	action := strings.TrimPrefix(r.URL.Path, "/api/v1/actions/")
	body, _ := io.ReadAll(r.Body)
	p.mu.Lock()
	defer p.mu.Unlock()
	p.got = append(p.got, action+" "+string(body))
	reply := func(status int, v any) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		_ = json.NewEncoder(w).Encode(v)
	}
	if r.Header.Get("Authorization") != "Bearer "+goodToken {
		reply(401, m{"error": m{"code": "unauthenticated", "message": "a valid API token is required"}})
		return
	}
	a := p.ans[action]
	if len(a) == 0 {
		reply(404, m{"error": m{"code": "unknown_action", "message": "no such action"}})
		return
	}
	if len(a) > 1 {
		p.ans[action] = a[1:]
	}
	if _, ok := a[0].(drop); ok {
		panic(http.ErrAbortHandler)
	}
	if f, ok := a[0].(refuse); ok {
		reply(f.status, m{"error": m{"code": f.code, "message": f.message}})
		return
	}
	reply(200, m{"data": a[0]})
}

func (p *panel) calls(action string) (n int, last string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	for _, g := range p.got {
		if a, b, _ := strings.Cut(g, " "); a == action {
			n, last = n+1, b
		}
	}
	return n, last
}

type rig struct {
	*cli
	stdout, stderr bytes.Buffer
}

func newRig(t *testing.T) *rig {
	r := &rig{}
	r.cli = &cli{in: strings.NewReader(""), out: &r.stdout, err: &r.stderr, path: filepath.Join(t.TempDir(), "serverdock", "cli.json"),
		poll: time.Millisecond, patience: 50 * time.Millisecond, signals: make(chan os.Signal, 2), listen: func() {},
		password: func() (string, error) { return goodToken, nil }}
	return r
}

// signedIn is a rig with a stored sign-in to p.
func signedIn(t *testing.T, p *panel) *rig {
	r := newRig(t)
	if err := saveProfile(r.path, profile{URL: p.srv.URL, Pin: p.pin(), Token: goodToken}); err != nil {
		t.Fatal(err)
	}
	return r
}

// does runs a command line and checks its exit code and what is printed.
func (r *rig) does(t *testing.T, code int, out, errText string, args ...string) {
	t.Helper()
	r.stdout.Reset()
	r.stderr.Reset()
	r.json = false
	if got := r.run(args); got != code || !strings.Contains(r.stdout.String(), out) || !strings.Contains(r.stderr.String(), errText) {
		t.Errorf("%v: exit %d, want %d\nstdout: %s\nstderr: %s", args, got, code, r.stdout.String(), r.stderr.String())
	}
	if all := r.stdout.String() + r.stderr.String(); strings.Contains(all, goodToken) {
		t.Errorf("%v printed the token", args)
	}
}

func TestLogin(t *testing.T) {
	p := newPanel(t)
	r := newRig(t)
	stored := func() bool { _, err := os.Stat(r.path); return err == nil }

	// From a pipe an unknown certificate is refused, and its fingerprint is not offered.
	r.in = strings.NewReader(goodToken + "\n")
	r.does(t, exitFailed, "", "does not trust", "login", p.srv.URL)
	shown := pki.PanelFingerprint(p.srv.Certificate().Raw) // the form of the server's log
	if strings.Contains(r.stderr.String(), p.pin()) || strings.Contains(r.stderr.String(), shown) {
		t.Error("the unverified fingerprint was offered to a script")
	}
	for _, fp := range []string{"", "sha256:", "sha256:12", strings.Repeat("a", 64), "AB:CD", strings.Repeat("AB:", 32)} {
		r.does(t, exitUsage, "", "fingerprint", "login", p.srv.URL, "--fingerprint", fp)
	}
	r.in = strings.NewReader(goodToken + "\n")
	r.does(t, exitFailed, "", "not the one you accepted", "login", p.srv.URL, "--fingerprint", "sha256:"+strings.Repeat("a", 64))
	if n := len(p.got); n != 0 || stored() {
		t.Fatalf("%d requests before the certificate was right; stored %v", n, stored())
	}

	// At a terminal a person compares it; anything but yes is no.
	r.tty = true
	r.in = strings.NewReader("y\n")
	r.does(t, exitFailed, "", shown, "login", p.srv.URL)
	if len(p.got) != 0 || stored() {
		t.Fatal("signed in without a yes")
	}
	r.in = strings.NewReader("yes\n")
	r.does(t, exitOK, "Signed in", "", "login", p.srv.URL+"/")
	got, err := loadProfile(r.path)
	if err != nil || got != (profile{URL: p.srv.URL, Pin: p.pin(), Token: goodToken}) {
		t.Fatalf("%+v %v", got, err)
	}
	fi, _ := os.Stat(r.path)
	di, _ := os.Stat(filepath.Dir(r.path))
	if fi.Mode().Perm() != 0o600 || di.Mode().Perm() != 0o700 {
		t.Errorf("modes %v %v", fi.Mode(), di.Mode())
	}

	// A token that does not work is not stored.
	r.does(t, exitOK, "still works until you revoke it", "", "logout")
	r.tty = false
	r.in = strings.NewReader("sd_wrong\n")
	r.does(t, exitFailed, "", "did not accept the token", "login", p.srv.URL, "--fingerprint", shown)
	r.in = strings.NewReader("hunter2\n")
	r.does(t, exitFailed, "", "not an API token", "login", p.srv.URL, "--fingerprint", p.pin())
	if stored() || strings.Contains(r.stderr.String(), "hunter2") {
		t.Error("stored, or printed, a wrong token")
	}
	r.does(t, exitFailed, "", "not signed in", "list")
	r.does(t, exitFailed, "", "not signed in", "logout")
}

func TestPanelAddress(t *testing.T) {
	for _, bad := range []string{"", "panel.example.com", "http://panel.example.com", "https://", "https://u:p@h", "https://h/x", "https://h?x=1", "https://h#a", "ftp://h"} {
		if u, err := panelURL(bad); err == nil {
			t.Errorf("%q → %q", bad, u)
		}
	}
	for in, want := range map[string]string{"https://Panel.Example.com/": "https://panel.example.com", " https://203.0.113.7:8443": "https://203.0.113.7:8443", "https://[2001:db8::1]:8443": "https://[2001:db8::1]:8443"} {
		if u, err := panelURL(in); err != nil || u != want {
			t.Errorf("%q → %q, %v", in, u, err)
		}
	}
}

func TestStoredTokenIsPrivate(t *testing.T) {
	good := profile{URL: "https://h", Token: goodToken}
	dir := filepath.Join(t.TempDir(), "serverdock")
	path := filepath.Join(dir, "cli.json")
	if err := saveProfile(path, good); err != nil {
		t.Fatal(err)
	}
	refused := func(what string) {
		t.Helper()
		if _, err := loadProfile(path); err == nil || strings.Contains(err.Error(), goodToken) {
			t.Errorf("%s: %v", what, err)
		}
	}
	os.Chmod(path, 0o640)
	refused("a file the group reads")
	os.Chmod(path, 0o600)
	if _, err := loadProfile(path); err != nil {
		t.Fatal(err)
	}
	if os.Geteuid() == 0 {
		os.Chown(path, 12345, -1)
		refused("another user's file")
		os.Chown(path, 0, -1)
	}
	os.WriteFile(path, []byte(`{"url":"https://h","token":"`+goodToken), 0o600)
	refused("a broken file")
	os.WriteFile(path, []byte(`{"url":"http://h","token":"`+goodToken+`"}`), 0o600)
	refused("an http address")
	os.WriteFile(path, []byte(`{"url":"https://h","pin":"sha256:","token":"`+goodToken+`"}`), 0o600)
	refused("a broken pin")

	// A link is neither read nor written through.
	other := filepath.Join(t.TempDir(), "other")
	os.WriteFile(other, []byte("mine"), 0o600)
	os.Remove(path)
	os.Symlink(other, path)
	refused("a link")
	if err := saveProfile(path, good); err == nil {
		t.Error("wrote over a link")
	}
	if b, _ := os.ReadFile(other); string(b) != "mine" {
		t.Errorf("the link's target became %q", b)
	}
	os.Remove(path)
	os.Chmod(dir, 0o755)
	if err := saveProfile(path, good); err == nil {
		t.Error("wrote into a directory others can read")
	}
	if e, _ := os.ReadDir(dir); len(e) != 0 {
		t.Errorf("left %v", e)
	}
}

func TestThePinHoldsOnEveryConnection(t *testing.T) {
	p := newPanel(t).on("services.list", m{"services": []any{}})
	r := signedIn(t, p)
	r.does(t, exitOK, "no apps yet", "", "list")
	// Another certificate at the same address.
	addr := p.srv.Listener.Addr().String()
	p.srv.Close()
	cert, err := tls.X509KeyPair(otherCert(t))
	if err != nil {
		t.Fatal(err)
	}
	l, err := tls.Listen("tcp", addr, &tls.Config{Certificates: []tls.Certificate{cert}})
	if err != nil {
		t.Skip("the port was taken:", err)
	}
	sent := make(chan struct{}, 1)
	s := &http.Server{Handler: http.HandlerFunc(func(http.ResponseWriter, *http.Request) { sent <- struct{}{} })}
	go s.Serve(l)
	defer s.Close()
	r.does(t, exitFailed, "", "not the one you accepted", "list")
	select {
	case <-sent:
		t.Error("the token was sent to another certificate")
	default:
	}
	if _, err := tlsConfig("sha256:"); err == nil {
		t.Error("a broken pin was taken for none")
	}
}

func TestNoRedirectIsFollowed(t *testing.T) {
	var stolen string
	thief := httptest.NewTLSServer(http.HandlerFunc(func(_ http.ResponseWriter, q *http.Request) { stolen = q.Header.Get("Authorization") }))
	defer thief.Close()
	p := newPanel(t)
	r := signedIn(t, p)
	for _, code := range []int{301, 302, 307, 308} {
		p.raw = func(w http.ResponseWriter, q *http.Request) { http.Redirect(w, q, thief.URL, code) }
		r.does(t, exitFailed, "", "was not sent there", "list")
	}
	if stolen != "" {
		t.Error("the token followed a redirect")
	}
	p.raw = func(w http.ResponseWriter, _ *http.Request) { io.WriteString(w, "<html>hi") }
	r.does(t, exitFailed, "", "did not answer like a ServerDock panel", "list")
}

func TestReads(t *testing.T) {
	evil := "shop/web\x1b]0;owned\x07"
	p := newPanel(t).
		on("services.list", m{"services": []any{m{"service": evil, "state": "running", "active_deploy": 7, "server": "local", "image_ref": "nginx:1"}, m{"service": "shop/new", "state": "not_deployed", "maintenance": true}}}).
		on("services.get", m{"service": "shop/web", "state": "running", "domains": []any{m{"name": "shop.example.com"}}, "last_deploy": m{"number": 8, "status": "failed"}, "warnings": []any{m{"message": "look here"}}}).
		on("logs.search", m{"matches": []any{m{"line": "one\x1b[2J"}, m{"line": "two"}}, "services": []any{m{"service": "shop/web", "note": "searched in part"}}}).
		on("cron.list", m{"jobs": []any{m{"name": "clean", "schedule": "0 3 * * *", "timezone": "UTC", "command": []string{"rm", "x"}, "last": m{"state": "timed_out"}}}})
	r := signedIn(t, p)
	r.does(t, exitOK, "#7", "", "list")
	for _, want := range []string{"not deployed, maintenance", "nginx:1", "owned"} {
		if !strings.Contains(r.stdout.String(), want) {
			t.Errorf("no %q in %s", want, r.stdout.String())
		}
	}
	if strings.ContainsAny(r.stdout.String(), "\x1b\x07") {
		t.Errorf("a control character reached the terminal: %q", r.stdout.String())
	}
	r.does(t, exitOK, `\u001b]0;owned\u0007`, "", "list", "--json")
	if !json.Valid(r.stdout.Bytes()) {
		t.Error("--json is not JSON")
	}
	r.does(t, exitOK, "shop.example.com", "", "info", "shop/web")
	r.does(t, exitOK, "look here", "", "info", "shop/web")
	r.does(t, exitOK, "timed out", "", "jobs", "shop/web")
	r.does(t, exitOK, "two\n", "searched in part", "logs", "shop/web", "--tail", "50")
	if _, in := p.calls("logs.search"); in != `{"query":"^","services":["shop/web"],"tail":50}` {
		t.Error(in)
	}
	r.does(t, exitUsage, "", "at most 500", "logs", "shop/web", "--tail", "5000")
	r.does(t, exitOK, "", "", "logs", "--grep", "err", "shop/web", "--tail", "5000")
	r.does(t, exitUsage, "", "app help", "info")
	r.does(t, exitUsage, "", "app help", "info", "a", "b")
	r.does(t, exitUsage, "", "not defined", "list", "--insecure")
	r.does(t, exitUsage, "", "unknown command", "destroy")
	r.does(t, exitOK, "usage", "", "help")
	r.does(t, exitUsage, "", "usage")
}

func TestCall(t *testing.T) {
	p := newPanel(t).on("projects.create", m{"name": "x\u202e\U000e0041y"}).on("services.delete", refuse{403, "denied", "an API token can't run this"})
	r := signedIn(t, p)
	r.does(t, exitOK, `"name": "x\u202e\udb40\udc41y"`, "", "call", "projects.create", `{"name":"x"}`)
	r.in = strings.NewReader(`{"name":"piped"}`)
	r.does(t, exitOK, "", "", "call", "projects.create", "-")
	if _, in := p.calls("projects.create"); in != `{"name":"piped"}` {
		t.Error(in)
	}
	r.does(t, exitFailed, "", "an API token can't run this", "call", "services.delete", "{}")
	r.does(t, exitUsage, "", "not JSON", "call", "projects.create", `{"password":"hunter2"`)
	if strings.Contains(r.stderr.String(), "hunter2") {
		t.Error("a broken input was printed")
	}
	r.does(t, exitFailed, "", "no such action", "call", "../auth/login")
	r.does(t, exitUsage, "", "give an action", "call")
}

func TestDeployFollows(t *testing.T) {
	queued := m{"service": "shop/web", "deploy": 9, "status": "queued"}
	at := func(status, stage string) m { return m{"deploy": m{"number": 9, "status": status, "stage": stage}} }
	image := m{"service": "shop/web"}
	p := newPanel(t).on("services.get", image).on("services.deploy", queued).
		on("deploys.get", at("queued", ""), at("running", "pull"), refuse{503, "starting", "starting"}, at("running", "switch"), at("succeeded", ""))
	r := signedIn(t, p)
	r.does(t, exitOK, "Deploy #9 of shop/web is live.", "pull", "deploy", "shop/web", "--image", "nginx:2")
	if _, in := p.calls("services.deploy"); in != `{"image_ref":"nginx:2","service":"shop/web"}` {
		t.Error(in)
	}
	n, _ := p.calls("deploys.get")
	r.does(t, exitOK, "is queued", "", "deploy", "shop/web", "--no-wait")
	if again, _ := p.calls("deploys.get"); again != n {
		t.Error("--no-wait waited")
	}
	p.on("deploys.get", m{"deploy": m{"number": 9, "status": "failed", "reason": "the health check failed", "app_safe": "yes"}})
	r.does(t, exitFailed, "", "the health check failed The version before it still runs.", "deploy", "shop/web")
	if strings.Contains(r.stdout.String(), "live") {
		t.Error("a failed deploy was called live")
	}
	p.on("services.redeploy", queued).on("services.rollback", queued).on("deploys.get", at("succeeded", ""))
	r.does(t, exitOK, "live", "", "redeploy", "shop/web")
	r.does(t, exitOK, "live", "", "rollback", "shop/web", "--to", "3")
	// What a rollback does not undo is said, before the waiting starts and also without it.
	const warning = "1 release after #3 ran a command that may have changed the database."
	p.on("services.rollback", m{"service": "shop/web", "deploy": 9, "status": "queued", "warning": warning + "\x1b[2J"})
	r.does(t, exitOK, "live", "Warning: "+warning, "rollback", "shop/web", "--to", "3")
	if strings.Contains(r.stderr.String(), "\x1b") {
		t.Error("control characters reached the terminal")
	}
	r.does(t, exitOK, "is queued", "Warning: "+warning, "rollback", "shop/web", "--to", "3", "--no-wait")
	p.on("services.rollback", queued)
	r.does(t, exitUsage, "", "--to N", "rollback", "shop/web")
	r.does(t, exitUsage, "", "--commit", "deploy", "shop/web", "--commit", "abc")
	p.on("services.restart", m{"status": "queued"})
	r.does(t, exitOK, "is queued", "", "restart", "shop/web")

	// Ctrl-C only stops the waiting, and that is said.
	p.on("deploys.get", at("running", "pull"))
	r.signals <- os.Interrupt
	r.does(t, exitStopped, "", "deploy #9 goes on", "deploy", "shop/web")
	// A panel that stays away ends the waiting: nothing is claimed.
	p.on("deploys.get", refuse{502, "bad_gateway", "the panel is away"})
	r.does(t, exitFailed, "", "the panel is away", "deploy", "shop/web")
}

func TestDeployBuildsAGitApp(t *testing.T) {
	p := newPanel(t).on("services.get", m{"service": "shop/web", "git": m{"branch": "main"}}).
		on("builds.start", m{"build": 4, "status": "queued"}).
		on("builds.get", m{"build": m{"status": "running", "stage": "build"}}, m{"build": m{"status": "succeeded", "deploy": 11}}).
		on("deploys.get", m{"deploy": m{"number": 11, "status": "succeeded"}})
	r := signedIn(t, p)
	r.does(t, exitOK, "Deploy #11 of shop/web is live.", "Build #4: build", "deploy", "shop/web")
	p.on("builds.get", m{"build": m{"status": "failed", "reason": "the Dockerfile is missing"}})
	r.does(t, exitFailed, "", "the Dockerfile is missing", "deploy", "shop/web")
	r.does(t, exitUsage, "", "--image", "deploy", "shop/web", "--image", "x")
}

func TestRunEndsWithTheCommandsCode(t *testing.T) {
	run := func(state string, code any) m {
		return m{"runs": []any{m{"id": 5, "state": state, "exit_code": code, "reason": "because"}}}
	}
	p := newPanel(t).on("services.run_command", m{"run": m{"id": 5, "state": "running"}}).
		on("services.command_output", m{"text": "hello\x1b[31m\nthere\n"}).on("services.command_stop", m{})
	r := signedIn(t, p)
	do := func(code int, out, errText string, runs ...any) {
		t.Helper()
		p.on("services.command_runs", runs...)
		r.does(t, code, out, errText, "run", "shop/web", "--timeout", "10m", "--", "sh", "-c", "--timeout", "--")
	}
	do(0, "hello", "", run("running", nil), run("succeeded", 0))
	if _, in := p.calls("services.run_command"); in != `{"command":["sh","-c","--timeout","--"],"service":"shop/web","timeout_s":600}` {
		t.Error(in)
	}
	if strings.Contains(r.stdout.String(), "\x1b") {
		t.Error("an escape sequence reached the terminal")
	}
	do(3, "there", "", run("failed", 3))
	for _, bad := range []string{"0", "500ms", "-1m", "9s", "10500ms"} {
		r.does(t, exitUsage, "", "whole seconds", "run", "shop/web", "--timeout", bad, "--", "true")
	}
	do(exitTimedOut, "", "because", run("timed_out", nil))
	do(exitStopped, "", "because", run("cancelled", 137))
	do(exitNotRun, "", "because", run("failed", nil))
	do(exitNotRun, "", "may still be going", refuse{404, "not_found", "gone"})

	// Ctrl-C stops the run and waits for its end; a second one leaves it, and says so.
	p.on("services.command_runs", run("running", nil))
	r.signals <- os.Interrupt
	r.signals <- os.Interrupt
	r.does(t, exitStopped, "", "run 5 was left running", "run", "shop/web", "--", "a")
	if n, in := p.calls("services.command_stop"); n != 1 || in != `{"run":5,"service":"shop/web"}` {
		t.Errorf("%d %s", n, in)
	}

	p.on("services.run_command", refuse{409, "conflict", "a one-off command is already running"})
	r.does(t, exitNotRun, "", "already running", "run", "shop/web", "--", "a")
	r.does(t, exitUsage, "", "after --", "run", "shop/web", "npm")
	p.srv.Close()
	r.does(t, exitNotRun, "", "may have started all the same", "run", "shop/web", "--", "a")
}

func otherCert(t *testing.T) ([]byte, []byte) {
	t.Helper()
	cert, key, err := selfSigned()
	if err != nil {
		t.Fatal(err)
	}
	return cert, key
}

func TestErrorsAreCleaned(t *testing.T) {
	if got := plain(errors.New("x\x1b[1m")); strings.Contains(got, "\x1b") {
		t.Error(got)
	}
}

// Plan 0052: --start is what starts a stopped app; without it nothing is said about it.
func TestStartIsSentOnlyWhenAsked(t *testing.T) {
	queued := m{"service": "shop/web", "deploy": 9, "status": "queued"}
	p := newPanel(t).on("services.get", m{"service": "shop/web"}).on("services.deploy", queued).
		on("services.redeploy", queued).on("services.rollback", queued).on("services.promote", queued)
	r := signedIn(t, p)
	for action, args := range map[string][]string{
		"services.deploy":   {"deploy", "shop/web"},
		"services.redeploy": {"redeploy", "shop/web"},
		"services.rollback": {"rollback", "shop/web", "--to", "3"},
		"services.promote":  {"promote", "shop-staging/web", "--to", "shop/web"},
	} {
		r.does(t, exitOK, "is queued", "", append(args, "--no-wait")...)
		if _, in := p.calls(action); strings.Contains(in, "start") {
			t.Error(action, in)
		}
		r.does(t, exitOK, "is queued", "", append(args, "--no-wait", "--start")...)
		if _, in := p.calls(action); !strings.Contains(in, `"start":true`) {
			t.Error(action, in)
		}
	}
	p.on("services.get", m{"service": "shop/web", "git": m{}}).on("builds.start", m{"build": 3, "status": "queued"})
	r.does(t, exitOK, "is queued", "", "deploy", "shop/web", "--start", "--no-wait")
	if _, in := p.calls("builds.start"); !strings.Contains(in, `"start":true`) {
		t.Error("builds.start", in)
	}
}
