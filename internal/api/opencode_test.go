package api

import (
	"context"
	"io"
	"net"
	"net/http"
	"strconv"
	"testing"
	"testing/fstest"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/actions"
	"github.com/Docker-Hunterpedia/serverdock/internal/terminal"
)

// terminal.open_host takes a code itself: it is under the limiters of auth/reauth, and the
// fifth wrong code clears the cookie as there (plan 0047, security).
func TestOpenHostCodeIsLimited(t *testing.T) {
	f := newFlow(t)
	reg := actions.New(f.aud, slogDiscard(), actions.WithClock(f.clk.Now))
	terminal.RegisterActions(reg, terminal.New(terminal.Config{DB: f.st, Registry: &terminal.Registry{}, Now: f.clk.Now, Log: slogDiscard(),
		Sessions: f.as, Codes: f.as, HostLimits: terminal.DefaultHostLimits(),
		Host: &terminal.Host{Name: "box", State: func() (string, bool, bool) { return "deploy", false, true },
			Dial: func(context.Context) (io.ReadWriteCloser, error) {
				panel, _ := net.Pipe()
				return panel, nil
			}}}))
	f.srv = New(Config{SPA: fstest.MapFS{"index.html": {Data: []byte("x")}}, Sessions: f.as, Actions: reg,
		Auth: NewAuthHandlers(AuthDeps{Auth: f.as, Hasher: f.hasher, Audit: f.aud, Limits: f.lim})})
	f.h = f.srv.Handler()
	c := f.setup()
	acct := "user:" + strconv.FormatInt(f.userID, 10)
	open := func(code string) resp {
		return c.do("POST", "/api/v1/actions/terminal.open_host", map[string]string{"code": code}, func(r *http.Request) { r.Header.Set("SD-Confirm", "box") })
	}

	// The account's back-off, filled from elsewhere, holds this route too, before the code is looked at.
	for range 6 {
		f.lim.Account2FA.Fail(acct, false)
	}
	if r := open("000000"); r.Code != 429 {
		t.Fatalf("under back-off: %d %s", r.Code, r.Raw)
	}
	f.lim.Account2FA.Reset(acct)

	for i := 1; i <= 4; i++ {
		if r := open("000000"); r.Code != 403 || r.code() != "invalid_code" {
			t.Fatalf("wrong code %d: %d %s", i, r.Code, r.Raw)
		}
		f.clk.Add(time.Minute)
	}
	last := open("000000")
	if last.Code != 401 || last.code() != "revoked" || c.cookies[SessionCookie] != "" {
		t.Fatalf("5th wrong code: %d %s cookie %q", last.Code, last.Raw, c.cookies[SessionCookie])
	}
	// The five were counted for the account: the sixth, anywhere, makes it wait.
	f.lim.Account2FA.Fail(acct, false)
	if f.lim.Account2FA.Check(acct, false) == 0 {
		t.Error("the wrong codes were not counted for the account")
	}
}
