package main

import (
	"bytes"
	"crypto/rand"
	"crypto/tls"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/auth"
)

// adminSession is a first-run administrator driving a real server over its HTTPS API (plan 0036 D4), as
// sentinel_test.go and bench/drive do: setup/enroll and setup/complete with a TOTP code from the returned
// seed, which gives an MFA-fresh session for 5 minutes; later sensitive calls first step up with auth/reauth.
// Nothing it holds (password, TOTP seed, session cookie, CSRF token) is ever printed: a failure names the
// HTTP status and the key names of the answer only, never a value.
type adminSession struct {
	t       testing.TB
	addr    string // the server's HTTPS listen address
	hc      *http.Client
	cookies map[string]string
	csrf    string
	seed    []byte
	b32     string
	pass    string
	confirm string    // the SD-Confirm header of the next request (mustConfirm)
	lastCtr int64     // the last TOTP step used (a step is accepted once: replay protection)
	authed  time.Time // the last reauth
}

const adminSessionCookie = "__Host-sd_session"

// newAdminSession runs the first-run setup against the server whose data directory is data.
func newAdminSession(t testing.TB, httpsAddr, data string) *adminSession {
	t.Helper()
	a := &adminSession{t: t, addr: httpsAddr, cookies: map[string]string{}, hc: &http.Client{
		Transport:     &http.Transport{TLSClientConfig: &tls.Config{InsecureSkipVerify: true}, DisableKeepAlives: true},
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }, Timeout: 30 * time.Second}}
	raw := make([]byte, 12)
	if _, err := rand.Read(raw); err != nil {
		t.Fatal(err)
	}
	a.pass = "Aa1-" + hex.EncodeToString(raw)
	tokB, err := os.ReadFile(filepath.Join(data, "setup-token"))
	if err != nil {
		t.Fatalf("the setup token file: %v", err)
	}
	tok := strings.TrimSpace(string(tokB))
	code, en := a.post("/api/v1/setup/enroll", map[string]string{"token": tok, "username": "admin"})
	a.mustOK("setup/enroll", code, en)
	a.b32, _ = en["secret"].(string)
	eid, _ := en["enrollment_id"].(string)
	if a.seed, err = decodeB32(a.b32); err != nil || eid == "" {
		t.Fatalf("setup/enroll: no usable seed or enrollment id (keys: %v)", keysOf(en))
	}
	a.lastCtr = auth.TOTPCounter(time.Now())
	code, done := a.post("/api/v1/setup/complete", map[string]string{"token": tok, "enrollment_id": eid, "username": "admin", "password": a.pass,
		"code": auth.TOTPCode(a.seed, a.lastCtr)})
	a.mustOK("setup/complete", code, done)
	if a.cookies[adminSessionCookie] == "" || a.csrf == "" {
		t.Fatalf("setup/complete gave no session (keys: %v)", keysOf(done))
	}
	// A job queued in the same second as a password or authenticator change is refused at run time
	// (auth.RefreshJobActor fails closed on a tie), and the setup is such a change: let that second pass.
	time.Sleep(1100 * time.Millisecond)
	return a
}

// Secrets are the values a log, a saved file or an answer must never hold, by name.
func (a *adminSession) Secrets() map[string]string {
	return map[string]string{"admin password": a.pass, "TOTP seed": a.b32, "session cookie": a.cookies[adminSessionCookie], "CSRF token": a.csrf}
}

func keysOf(m map[string]any) []string {
	var k []string
	for n := range m {
		k = append(k, n)
	}
	sort.Strings(k)
	return k
}

func (a *adminSession) mustOK(what string, code int, out map[string]any) {
	a.t.Helper()
	if code != 200 {
		a.t.Fatalf("%s: HTTP %d (keys: %v)", what, code, keysOf(out))
	}
}

func (a *adminSession) post(path string, body any) (int, map[string]any) {
	a.t.Helper()
	raw, _ := json.Marshal(body)
	var names []string
	for n := range a.cookies {
		names = append(names, n)
	}
	sort.Strings(names)
	var parts []string
	for _, n := range names {
		parts = append(parts, n+"="+a.cookies[n])
	}
	var resp *http.Response
	var err error
	for i := 0; i < 50; i++ { // Caddy may need a moment after start
		req, rerr := http.NewRequest("POST", "https://"+a.addr+path, bytes.NewReader(raw))
		if rerr != nil {
			a.t.Fatal(rerr)
		}
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Origin", "https://"+a.addr)
		if a.cookies[adminSessionCookie] != "" && a.csrf != "" {
			req.Header.Set("X-SD-CSRF", a.csrf)
		}
		if a.confirm != "" {
			req.Header.Set("SD-Confirm", a.confirm)
		}
		if len(parts) > 0 {
			req.Header.Set("Cookie", strings.Join(parts, "; "))
		}
		if resp, err = a.hc.Do(req); err == nil {
			break
		}
		time.Sleep(100 * time.Millisecond)
	}
	if err != nil {
		a.t.Fatalf("POST %s: %v", path, redactErr(err))
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
	for _, sc := range resp.Cookies() {
		if sc.MaxAge < 0 {
			delete(a.cookies, sc.Name)
		} else {
			a.cookies[sc.Name] = sc.Value
		}
	}
	out := map[string]any{}
	_ = json.Unmarshal(b, &out)
	if v, ok := out["csrf"].(string); ok {
		a.csrf = v
	}
	return resp.StatusCode, out
}

func redactErr(err error) string { return fmt.Sprintf("%T", err) }

// reauth steps the session up with a TOTP code from a step later than any used before, waiting for the
// clock when that step is not yet acceptable (the server takes the previous, current and next step).
func (a *adminSession) reauth() {
	a.t.Helper()
	next := max(a.lastCtr+1, auth.TOTPCounter(time.Now())) // a long quiet test: that step is over
	for auth.TOTPCounter(time.Now()) < next-1 {
		time.Sleep(250 * time.Millisecond)
	}
	code, out := a.post("/api/v1/auth/reauth", map[string]string{"code": auth.TOTPCode(a.seed, next)})
	a.lastCtr = next
	a.mustOK("auth/reauth", code, out)
	a.authed = time.Now()
}

// stepUpFor is how long one code is relied on: the server takes a step-up for auth.MFAFresh, five
// minutes, and every new code waits for the next 30 s of the clock.
const stepUpFor = 3 * time.Minute

// fresh steps the session up unless that was done a moment ago.
func (a *adminSession) fresh() {
	a.t.Helper()
	if time.Since(a.authed) > stepUpFor {
		a.reauth()
	}
}

// action runs one action and returns the HTTP status and the answer's data object (empty for an error answer).
func (a *adminSession) action(name string, in any) (int, map[string]any) {
	a.t.Helper()
	code, out := a.post("/api/v1/actions/"+name, in)
	data, _ := out["data"].(map[string]any)
	if data == nil {
		data = map[string]any{}
	}
	if code != 200 {
		if e, ok := out["error"].(map[string]any); ok {
			data["error_code"], _ = e["code"].(string)
			data["error_message"], _ = e["message"].(string)
		}
		data["status"] = code
	}
	return code, data
}

// mustConfirm is must for a destructive action: target is typed to confirm it, as in the panel.
func (a *adminSession) mustConfirm(name, target string, in any) map[string]any {
	a.t.Helper()
	a.confirm = target
	defer func() { a.confirm = "" }()
	return a.must(name, in)
}

// must runs an action that must answer 200; a failure shows the status and the key names, not a value.
func (a *adminSession) must(name string, in any) map[string]any {
	a.t.Helper()
	code, data := a.action(name, in)
	if code != 200 {
		a.t.Fatalf("%s: HTTP %d, error code %v (keys: %v)", name, code, data["error_code"], keysOf(data))
	}
	return data
}
