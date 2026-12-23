package api

import (
	"context"
	"encoding/base32"
	"net/http"
	"strings"
	"testing"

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
