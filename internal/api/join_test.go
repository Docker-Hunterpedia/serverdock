package api

import (
	"context"
	"encoding/base32"
	"errors"
	"log/slog"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/auth"
)

// Plan 0039 C: joining by an invitation, over HTTP.

func (f *flow) invite(admin *client, name string) string {
	f.t.Helper()
	s := admin.do("GET", "/api/v1/auth/session", nil)
	var uid int64
	if err := f.st.R.QueryRow(`SELECT id FROM users WHERE scope = 'admin'`).Scan(&uid); err != nil {
		f.t.Fatal(err)
	}
	_, token, _, err := f.as.Invite(context.Background(), uid, s.Body["public_id"].(string), name)
	if err != nil {
		f.t.Fatal(err)
	}
	return token
}

func TestJoinOverHTTP(t *testing.T) {
	f := newFlow(t)
	token := f.invite(f.setup(), "mo")
	c := f.client("198.51.100.20")

	en := c.do("POST", "/api/v1/join/begin", map[string]string{"token": token})
	if en.Code != 200 || en.Body["username"] != "mo" {
		t.Fatalf("begin: %d %s", en.Code, en.Raw)
	}
	seed, err := base32.StdEncoding.WithPadding(base32.NoPadding).DecodeString(en.Body["secret"].(string))
	if err != nil {
		t.Fatal(err)
	}
	f.clk.Add(31_000_000_000)
	body := map[string]string{"token": token, "enrollment_id": en.Body["enrollment_id"].(string), "password": testPassword,
		"code": auth.TOTPCode(seed, auth.TOTPCounter(f.clk.Now()))}
	bad := map[string]string{"token": token, "enrollment_id": body["enrollment_id"], "password": "short", "code": body["code"]}
	if r := c.do("POST", "/api/v1/join/complete", bad); r.Code != 400 {
		t.Errorf("a weak password: %d %s", r.Code, r.Raw)
	}
	done := c.do("POST", "/api/v1/join/complete", body)
	if done.Code != 200 || done.Body["username"] != "mo" || len(done.Body["recovery_codes"].([]any)) != 10 || c.cookies[SessionCookie] == "" {
		t.Fatalf("complete: %d %s", done.Code, done.Raw)
	}
	if s := c.do("GET", "/api/v1/auth/session", nil); s.Body["role"] != "member" {
		t.Errorf("%s", s.Raw)
	}

	// Used and wrong give one and the same answer.
	used := c.do("POST", "/api/v1/join/begin", map[string]string{"token": token})
	wrong := c.do("POST", "/api/v1/join/begin", map[string]string{"token": "wrong"})
	if used.Code != http.StatusUnauthorized || used.code() != wrong.code() || used.message() != wrong.message() {
		t.Errorf("%d %s / %s", used.Code, used.Raw, wrong.Raw)
	}
	// No secret in the logs or the audit log.
	var audit string
	if err := f.st.R.QueryRow(`SELECT group_concat(args_json || target) FROM audit_log`).Scan(&audit); err != nil {
		t.Fatal(err)
	}
	for _, secret := range []string{token, body["password"], en.Body["secret"].(string), body["enrollment_id"]} {
		if strings.Contains(f.logs.String(), secret) || strings.Contains(audit, secret) {
			t.Errorf("a secret is recorded")
		}
	}
}

func TestJoinRefusesATokenInTheURLAndGuessing(t *testing.T) {
	f := newFlow(t)
	f.setup()
	c := f.client("198.51.100.21")
	for _, p := range []string{"/api/v1/join/begin?token=x", "/api/v1/join/complete?token=x"} {
		if r := c.do("POST", p, map[string]string{"token": "x"}); r.Code != 400 {
			t.Errorf("%s: %d", p, r.Code)
		}
	}
	for range 6 {
		c.do("POST", "/api/v1/join/begin", map[string]string{"token": "guess"})
	}
	if r := c.do("POST", "/api/v1/join/begin", map[string]string{"token": "guess"}); r.Code != 429 {
		t.Errorf("no back-off: %d %s", r.Code, r.Raw)
	}
}

func (r resp) message() string {
	e, _ := r.Body["error"].(map[string]any)
	s, _ := e["message"].(string)
	return s
}

// Plan 0055 D11: the new login with a reset code, over HTTP. Waiting requests are applied
// before the limits, and the command's empty request counts as no attempt.
func TestNewLoginWithAResetCode(t *testing.T) {
	f := newFlow(t)
	f.setup()
	code, hash, err := auth.NewResetCode()
	if err != nil {
		t.Fatal(err)
	}
	var name string
	if err := f.st.R.QueryRow(`SELECT username FROM users WHERE id = ?`, f.userID).Scan(&name); err != nil {
		t.Fatal(err)
	}
	var applies int
	var done []string
	f.reset.Apply = func(ctx context.Context) {
		applies++
		if _, err := f.as.ResetLogin(ctx, auth.LoginResetArgs{Username: name, CodeHash: hash, RequestedAt: f.clk.Now().UnixNano()}, auth.LoginResetHooks{}); err != nil {
			t.Error(err)
		}
	}
	f.reset.Done = func(_ int64, n string) { done = append(done, n) }
	c := f.client("198.51.100.9")
	for range 40 {
		if r := c.do("POST", "/api/v1/reset/begin", map[string]string{"token": ""}); r.Code != 401 {
			t.Fatal("an empty code is limited:", r.Code, r.Raw)
		}
	}
	if applies != 40 {
		t.Fatal("applied", applies)
	}
	for _, p := range []string{"/api/v1/reset/begin?token=x", "/api/v1/reset/complete?code=x"} {
		if r := c.do("POST", p, map[string]string{"token": "x"}); r.Code != 400 {
			t.Error(p, r.Code)
		}
	}
	begin := c.do("POST", "/api/v1/reset/begin", map[string]string{"token": code})
	if begin.Code != 200 || begin.Body["username"] != name {
		t.Fatal(begin.Code, begin.Raw)
	}
	seed, err := base32.StdEncoding.WithPadding(base32.NoPadding).DecodeString(begin.Body["secret"].(string))
	if err != nil {
		t.Fatal(err)
	}
	body := map[string]any{"token": code, "enrollment_id": begin.Body["enrollment_id"], "password": "another long battery staple",
		"code": auth.TOTPCode(seed, auth.TOTPCounter(f.clk.Now()))}
	res := c.do("POST", "/api/v1/reset/complete", body)
	if res.Code != 200 || res.Body["username"] != name || len(res.Body["recovery_codes"].([]any)) != 10 || res.Body["csrf"] == "" {
		t.Fatal(res.Code, res.Raw)
	}
	if len(done) != 1 {
		t.Error("told", done)
	}
	used := c.do("POST", "/api/v1/reset/begin", map[string]string{"token": code})
	wrong := c.do("POST", "/api/v1/reset/begin", map[string]string{"token": auth.ResetCodePrefix + "wrong"})
	if used.Code != 401 || used.code() != wrong.code() || used.Body["error"].(map[string]any)["message"] != wrong.Body["error"].(map[string]any)["message"] {
		t.Error("a used and a wrong code answer differently:", used.Raw, wrong.Raw)
	}
	limited := false
	for range 40 {
		limited = limited || c.do("POST", "/api/v1/reset/begin", map[string]string{"token": "guess"}).Code == 429
	}
	if !limited {
		t.Error("guesses are not limited")
	}
	if strings.Contains(f.logs.String(), code) {
		t.Error("the code is in the log")
	}
	var leaked int
	if err := f.st.R.QueryRow(`SELECT count(*) FROM audit_log WHERE args_json LIKE '%' || ? || '%' OR args_json LIKE '%' || ? || '%'`, code, hash).Scan(&leaked); err != nil || leaked != 0 {
		t.Error("the code or its hash is in the audit log", leaked, err)
	}
}

// A request that could not be applied is not a wrong code: the right code is tried again
// without the one-second throttle, and while the request still waits the answer says so
// and counts nothing against the address.
func TestResetCodeWhoseRequestStillWaits(t *testing.T) {
	f := newFlow(t)
	f.setup()
	var name string
	if err := f.st.R.QueryRow(`SELECT username FROM users WHERE id = ?`, f.userID).Scan(&name); err != nil {
		t.Fatal(err)
	}
	code, hash, err := auth.NewResetCode()
	if err != nil {
		t.Fatal(err)
	}
	data := t.TempDir()
	fails := 1
	ap := &auth.LoginApplier{Data: data, Auth: f.as, Now: f.clk.Now, Log: slog.New(slog.DiscardHandler)}
	ap.Run = func(ctx context.Context, in auth.LoginResetArgs) error {
		if fails > 0 {
			fails--
			return errors.New("the writer is busy")
		}
		_, err := f.as.ResetLogin(ctx, in, auth.LoginResetHooks{})
		return err
	}
	f.reset.Apply, f.reset.Retry = ap.ApplyThrottled, ap.Retry
	req, err := auth.WriteLoginRequest(data, auth.LoginResetArgs{Username: name, CodeHash: hash, RequestedAt: f.clk.Now().UnixNano()})
	if err != nil {
		t.Fatal(err)
	}
	c := f.client("198.51.100.9")
	begin := func(token string) resp {
		return c.do("POST", "/api/v1/reset/begin", map[string]string{"token": token})
	}
	// The first apply fails inside the wrong code's request; the right code comes at once.
	if r := begin(auth.ResetCodePrefix + "wrong"); r.Code != 401 {
		t.Fatal(r.Code, r.Raw)
	}
	if r := begin(code); r.Code != 200 || req.Waiting() {
		t.Fatal("right code just after a failed apply:", r.Code, r.Raw)
	}

	// Every apply fails.
	code, hash, err = auth.NewResetCode()
	if err != nil {
		t.Fatal(err)
	}
	f.clk.Add(2 * time.Second)
	fails = 1 << 20
	if req, err = auth.WriteLoginRequest(data, auth.LoginResetArgs{Username: name, CodeHash: hash, RequestedAt: f.clk.Now().UnixNano()}); err != nil {
		t.Fatal(err)
	}
	for range 40 {
		for _, path := range []string{"/api/v1/reset/begin", "/api/v1/reset/complete"} {
			body := map[string]string{"token": code}
			if strings.HasSuffix(path, "complete") {
				body["enrollment_id"], body["password"], body["code"] = "x", "a long enough password", "000000"
			}
			r := c.do("POST", path, body)
			if r.Code != 503 || r.code() != "reset_not_applied" {
				t.Fatal("a waiting request:", path, r.Code, r.Raw)
			}
		}
	}
	if !req.Waiting() {
		t.Error("the request is gone")
	}
	if r := begin(auth.ResetCodePrefix + "wrong"); r.Code != 401 || r.code() != "invalid_token" {
		t.Error("a wrong code meanwhile:", r.Code, r.Raw)
	}
}
