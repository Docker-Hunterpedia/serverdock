package agentops

// app_password (plan 0044, E): an app that is published with a known password gets ours
// before it gets an address. The requests are fixed here, one recipe per app, and go to one
// of ServerDock's own static addresses; nothing of an answer is kept, returned or logged.

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/netip"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/agent"
)

// RecipeUmami signs in to Umami as admin. Its API is read from Umami 3.5.1:
// src/app/api/auth/login/route.ts and src/app/api/me/password/route.ts.
const RecipeUmami = "umami"

// The answers of app_password.
const (
	// PasswordOurs: ours signs in, and the published one gets "wrong password".
	PasswordOurs = "ours"
	// PasswordOther: neither ours nor the published one signs in.
	PasswordOther = "other"
	// PasswordUnclear: an answer was not one of the two exact ones. Nothing is proven.
	PasswordUnclear = "unclear"
)

// AppPasswordArgs is the app_password request.
type AppPasswordArgs struct {
	Target   string `json:"target"`
	Recipe   string `json:"recipe"`
	Password string `json:"password"`
}

// String leaves the password out, however the request is printed or logged.
func (a AppPasswordArgs) String() string             { return "app password: " + a.Recipe }
func (a AppPasswordArgs) GoString() string           { return a.String() }
func (a AppPasswordArgs) Format(f fmt.State, _ rune) { _, _ = io.WriteString(f, a.String()) }
func (a AppPasswordArgs) LogValue() slog.Value       { return slog.StringValue(a.String()) }

// AppPasswordResult is its answer. Err is a fixed short reason when State is not ours.
type AppPasswordResult struct {
	State string `json:"state"`
	Err   string `json:"err,omitempty"`
}

const (
	appPasswordBound = 30 * time.Second
	appRequestBound  = 8 * time.Second
	appReadCap       = 64 << 10
)

type signIn int

const (
	signInUnclear signIn = iota
	signInWorks
	signInWrong
)

func (h *handlers) appPassword(ctx context.Context, raw json.RawMessage, _ *agent.Out) (any, error) {
	var a AppPasswordArgs
	if err := decode(raw, &a); err != nil {
		return nil, err
	}
	ap, err := netip.ParseAddrPort(a.Target)
	if err != nil || ap.Port() == 0 || ap.String() != a.Target {
		return nil, opErr(agent.CodeInvalid, "target must be a canonical ip:port")
	}
	if a.Recipe != RecipeUmami {
		return nil, opErr(agent.CodeInvalid, "no such recipe")
	}
	if len(a.Password) < 12 || len(a.Password) > 128 || a.Password == "umami" {
		return nil, opErr(agent.CodeInvalid, "the password must be 12 to 128 characters")
	}
	n, err := h.ourNetwork(ctx, agent.OpAppPassword)
	if err != nil {
		return nil, err
	}
	if err := StaticAddr(n, ap.Addr()); err != nil {
		return nil, opErr(agent.CodePolicy, "target refused: %v", err)
	}
	ctx, cancel := context.WithTimeout(ctx, appPasswordBound)
	defer cancel()
	return h.umami(ctx, "http://"+ap.String(), a.Password), nil
}

// umami leaves the app with our password, and proves it: ours signs in, and then the
// published one is answered with exactly "wrong password".
func (h *handlers) umami(ctx context.Context, base, ours string) AppPasswordResult {
	const published = "umami"
	tr := &http.Transport{Proxy: nil, DialContext: h.dial, DisableKeepAlives: true, DisableCompression: true, MaxResponseHeaderBytes: 16 << 10}
	defer tr.CloseIdleConnections()
	cl := &http.Client{Transport: tr, Timeout: appRequestBound, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	// post returns the status (0: no answer) and the parts of the answer that are looked at.
	type answer struct {
		Token             string `json:"token"`
		RequiresTwoFactor bool   `json:"requiresTwoFactor"`
		Error             struct {
			Code string `json:"code"`
		} `json:"error"`
	}
	post := func(path, token string, body map[string]string) (int, answer) {
		var out answer
		raw, err := json.Marshal(body)
		if err != nil {
			return 0, out
		}
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, base+path, bytes.NewReader(raw))
		if err != nil {
			return 0, out
		}
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("User-Agent", "ServerDock")
		if token != "" {
			req.Header.Set("Authorization", "Bearer "+token)
		}
		resp, err := cl.Do(req)
		if err != nil {
			return 0, out
		}
		defer resp.Body.Close()
		data, err := io.ReadAll(io.LimitReader(resp.Body, appReadCap+1))
		if err != nil || len(data) > appReadCap || json.Unmarshal(data, &out) != nil {
			return resp.StatusCode, answer{}
		}
		return resp.StatusCode, out
	}
	login := func(password string) (signIn, string) {
		status, got := post("/api/auth/login", "", map[string]string{"username": "admin", "password": password})
		switch {
		case status == http.StatusOK && (got.Token != "" || got.RequiresTwoFactor):
			return signInWorks, got.Token
		case status == http.StatusUnauthorized && got.Error.Code == "incorrect-username-password":
			return signInWrong, ""
		}
		return signInUnclear, ""
	}
	unclear := func(why string) AppPasswordResult { return AppPasswordResult{State: PasswordUnclear, Err: why} }
	switch got, _ := login(ours); got {
	case signInUnclear:
		return unclear("the sign-in was not answered as Umami answers it")
	case signInWrong:
		got, token := login(published)
		switch {
		case got == signInWrong:
			return AppPasswordResult{State: PasswordOther, Err: "neither the stored password nor the published one signs in"}
		case got != signInWorks || token == "":
			return unclear("the sign-in with the published password was not answered as expected")
		}
		if status, _ := post("/api/me/password", token, map[string]string{"currentPassword": published, "newPassword": ours}); status != http.StatusOK {
			return unclear("the change of the password was refused")
		}
		if got, _ := login(ours); got != signInWorks {
			return unclear("the new password does not sign in")
		}
	}
	if got, _ := login(published); got != signInWrong {
		return unclear("the published password is not refused")
	}
	return AppPasswordResult{State: PasswordOurs}
}
