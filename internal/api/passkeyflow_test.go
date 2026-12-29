package api

import (
	"context"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"regexp"
	"strings"
	"testing"

	"github.com/Docker-Hunterpedia/serverdock/internal/auth"
	"github.com/Docker-Hunterpedia/serverdock/internal/auth/webauthntest"
)

const pkHost = "panel.example.com"

// passkeyFlow is a set-up admin with one passkey registered on the panel domain.
func passkeyFlow(t *testing.T) (*flow, *webauthntest.Key) {
	f := newFlow(t)
	f.setup()
	f.panel = pkHost
	k := webauthntest.NewES256()
	ctx := context.Background()
	opts, err := f.as.PasskeyBeginRegister(ctx, f.userID, pkHost)
	if err != nil {
		t.Fatal(err)
	}
	// As a real authenticator does: it returns the handle it was sent.
	if k.UserHandle, err = base64.RawURLEncoding.DecodeString(opts.UserHandle); err != nil || len(k.UserHandle) == 0 {
		t.Fatalf("user handle %q: %v", opts.UserHandle, err)
	}
	r := k.Register(opts.Challenge, webauthntest.Opts{Origin: "https://" + pkHost, RPID: pkHost})
	var session string
	if err := f.st.R.QueryRow(`SELECT public_id FROM sessions WHERE user_id = ?`, f.userID).Scan(&session); err != nil {
		t.Fatal(err)
	}
	if _, err := f.as.RegisterPasskey(ctx, f.userID, session, pkHost, "https://"+pkHost, "laptop", auth.PasskeyRegistration{CredentialID: r.CredentialID,
		ClientDataJSON: r.ClientDataJSON, AuthenticatorData: r.AuthenticatorData, PublicKey: r.PublicKey, Algorithm: r.Algorithm}); err != nil {
		t.Fatal(err)
	}
	return f, k
}

func (c *client) passkeyLogin(k *webauthntest.Key, o webauthntest.Opts) resp {
	c.f.t.Helper()
	b := c.do("POST", "/api/v1/auth/passkey/begin", map[string]any{})
	if b.Code != 200 {
		c.f.t.Fatalf("begin: %d %s", b.Code, b.Raw)
	}
	return c.do("POST", "/api/v1/auth/passkey/login", map[string]any{"assertion": k.Assert(b.Body["challenge"].(string), o)})
}

func TestPasskeyOnlySignInOverHTTP(t *testing.T) {
	f, k := passkeyFlow(t)
	good := webauthntest.Opts{Origin: "https://" + pkHost, RPID: pkHost}
	c := f.client("198.51.100.9")
	c.host = pkHost
	if st := c.do("GET", "/api/v1/setup/status", nil); st.Body["passkey_sign_in"] != true {
		t.Fatalf("not offered on the panel domain: %s", st.Raw)
	}
	r := c.passkeyLogin(k, good)
	if r.Code != 200 || c.cookies[SessionCookie] == "" || r.Body["username"] != "admin" {
		t.Fatalf("passkey sign-in: %d %s", r.Code, r.Raw)
	}
	if s := c.do("GET", "/api/v1/auth/session", nil); s.Code != 200 {
		t.Fatalf("the new session does not work: %d", s.Code)
	}
	rows := f.auditRows("auth.login", "ok")
	if len(rows) == 0 || !strings.Contains(rows[len(rows)-1]["args"].(string), `"passkey_only"`) {
		t.Errorf("audit rows %v", rows)
	}
	// Wrong origin: refused, counted and recorded as a denial.
	c2 := f.client("198.51.100.10")
	c2.host = pkHost
	if r := c2.passkeyLogin(k, webauthntest.Opts{Origin: "https://evil.example.com", RPID: pkHost}); r.Code != 401 || r.code() != "passkey_invalid" || c2.cookies[SessionCookie] != "" {
		t.Errorf("wrong origin: %d %s", r.Code, r.Raw)
	}
	if n := len(f.auditRows("auth.login", "denied")); n == 0 {
		t.Error("no denied row for a refused passkey")
	}
	// Unknown credential: the shared <unknown> bucket, a denial with <unknown>.
	if r := c2.passkeyLogin(webauthntest.NewES256(), good); r.Code != 401 || r.code() != "passkey_invalid" {
		t.Errorf("unknown credential: %d %s", r.Code, r.Raw)
	}
}

// The activity log says which check refused a passkey; the browser gets the same answer for
// all of them, and no handle, key or credential id is written down.
func TestPasskeyRefusalReasonIsOnlyInTheAuditLog(t *testing.T) {
	f, k := passkeyFlow(t)
	good := webauthntest.Opts{Origin: "https://" + pkHost, RPID: pkHost}
	reason := func() string {
		t.Helper()
		rows := f.auditRows("auth.login", "denied")
		if len(rows) == 0 {
			t.Fatal("no denied row")
		}
		raw := rows[len(rows)-1]["args"].(string)
		b := func(x []byte) string { return base64.RawURLEncoding.EncodeToString(x) }
		for _, secret := range []string{b(k.UserHandle), b(k.CredID), hex.EncodeToString(k.UserHandle), hex.EncodeToString(k.CredID)} {
			if strings.Contains(raw, secret) {
				t.Errorf("the row holds a handle or a credential id: %s", raw)
			}
		}
		var a struct{ Reason string }
		_ = json.Unmarshal([]byte(raw), &a)
		return a.Reason
	}
	answers := map[string]bool{}
	id := regexp.MustCompile(`"request_id":"[^"]*"`)
	for i, c := range []struct {
		want   string
		change func(*webauthntest.Assertion)
	}{
		{"user_handle", func(a *webauthntest.Assertion) {
			a.UserHandle = base64.RawURLEncoding.EncodeToString([]byte("someone-else-123"))
		}},
		{"signature", func(a *webauthntest.Assertion) { a.Signature = a.Signature[:len(a.Signature)-4] + "AAAA" }},
	} {
		c1 := f.client(fmt.Sprintf("198.51.100.%d", 30+i))
		c1.host = pkHost
		b := c1.do("POST", "/api/v1/auth/passkey/begin", map[string]any{})
		a := k.Assert(b.Body["challenge"].(string), good)
		c.change(&a)
		r := c1.do("POST", "/api/v1/auth/passkey/login", map[string]any{"assertion": a})
		answers[id.ReplaceAllString(fmt.Sprint(r.Code, " ", r.Raw), "")] = true
		if got := reason(); got != c.want {
			t.Errorf("passkey-only: reason %q, want %q", got, c.want)
		}
		if l := c1.do("POST", "/api/v1/auth/login", map[string]string{"username": "admin", "password": testPassword}); l.Code != 200 {
			t.Fatalf("login: %d %s", l.Code, l.Raw)
		}
		b = c1.do("POST", "/api/v1/auth/2fa/passkey/begin", map[string]any{})
		a = k.Assert(b.Body["challenge"].(string), good)
		c.change(&a)
		r = c1.do("POST", "/api/v1/auth/2fa", map[string]any{"passkey": a})
		answers[id.ReplaceAllString(fmt.Sprint(r.Code, " ", r.Raw), "")] = true
		if got := reason(); got != c.want {
			t.Errorf("second factor: reason %q, want %q", got, c.want)
		}
		if !strings.Contains(r.Raw, "That passkey was not accepted") {
			t.Errorf("the second factor speaks of a code: %s", r.Raw)
		}
	}
	if len(answers) != 2 { // one text for each way to sign in
		t.Errorf("the browser can tell the reasons apart: %v", answers)
	}
}

func TestPasskeyNotOfferedOrAcceptedOffThePanelDomain(t *testing.T) {
	f, k := passkeyFlow(t)
	for _, host := range []string{"127.0.0.1:8443", "localhost", "[2001:db8::1]"} {
		c := f.client("198.51.100.9")
		c.host = host
		if st := c.do("GET", "/api/v1/setup/status", nil); st.Body["passkey_sign_in"] != false {
			t.Errorf("%s: offered: %s", host, st.Raw)
		}
		for _, path := range []string{"/api/v1/auth/passkey/begin", "/api/v1/auth/passkey/login"} {
			if r := c.do("POST", path, map[string]any{}); r.Code != 409 || r.code() != "passkey_unavailable" {
				t.Errorf("%s %s: %d %s", host, path, r.Code, r.Raw)
			}
		}
	}
	// An assertion made for the panel domain but sent to the IP is refused before any check.
	c := f.client("198.51.100.9")
	c.host = pkHost
	b := c.do("POST", "/api/v1/auth/passkey/begin", map[string]any{})
	ip := f.client("198.51.100.9")
	a := k.Assert(b.Body["challenge"].(string), webauthntest.Opts{Origin: "https://" + pkHost, RPID: pkHost})
	if r := ip.do("POST", "/api/v1/auth/passkey/login", map[string]any{"assertion": a}); r.Code != 409 {
		t.Errorf("on the IP: %d %s", r.Code, r.Raw)
	}
}

func TestPasskeyAsSecondFactorOverHTTP(t *testing.T) {
	f, k := passkeyFlow(t)
	c := f.client("198.51.100.9")
	c.host = pkHost
	if l := c.do("POST", "/api/v1/auth/login", map[string]string{"username": "admin", "password": testPassword}); l.Code != 200 {
		t.Fatalf("login: %d %s", l.Code, l.Raw)
	}
	b := c.do("POST", "/api/v1/auth/2fa/passkey/begin", map[string]any{})
	if b.Code != 200 || len(b.Body["allow_credentials"].([]any)) != 1 {
		t.Fatalf("2fa begin: %d %s", b.Code, b.Raw)
	}
	a := k.Assert(b.Body["challenge"].(string), webauthntest.Opts{Origin: "https://" + pkHost, RPID: pkHost, Flags: webauthntest.UP})
	if r := c.do("POST", "/api/v1/auth/2fa", map[string]any{"passkey": a, "code": "123456"}); r.Code != 400 {
		t.Errorf("two second factors at once: %d", r.Code)
	}
	r := c.do("POST", "/api/v1/auth/2fa", map[string]any{"passkey": a})
	if r.Code != 200 || c.cookies[SessionCookie] == "" {
		t.Fatalf("2fa passkey: %d %s", r.Code, r.Raw)
	}
	// TOTP on the IP still works for the same account.
	ip, res := f.signIn("198.51.100.20")
	if res.Code != 200 || ip.cookies[SessionCookie] == "" {
		t.Errorf("TOTP fallback: %d %s", res.Code, res.Raw)
	}
}

func TestPasskeyBeginCountsAgainstTheIPLimit(t *testing.T) {
	f, k := passkeyFlow(t)
	good := webauthntest.Opts{Origin: "https://" + pkHost, RPID: pkHost}
	c := f.client("198.51.100.77")
	c.host = pkHost
	got := 0
	for i := 0; i < 40; i++ {
		b := c.do("POST", "/api/v1/auth/passkey/begin", map[string]any{})
		if b.Code == 429 {
			got = i
			break
		}
		if b.Code != 200 && b.Code != 503 {
			t.Fatalf("begin %d: %d %s", i, b.Code, b.Raw)
		}
	}
	if got == 0 {
		t.Fatal("opening many passkey requests from one address was never slowed down")
	}
	// Another address is not affected, and a sign-in that works is not counted against its own address.
	other := f.client("198.51.100.78")
	other.host = pkHost
	if r := other.passkeyLogin(k, good); r.Code != 200 {
		t.Fatalf("another address: %d %s", r.Code, r.Raw)
	}
}
